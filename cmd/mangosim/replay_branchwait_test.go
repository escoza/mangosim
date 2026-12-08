package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/internal/raftcmd"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/stdoverlay"
	"go.escoza.com/mangosim/targets/raft"
)

// The branch point of `mangosim replay -from -at D` waits for a node in a host
// wait (host.Branch, PR 1); these tests pin what the command does about it:
// the note N1, the bound (R1, R2), the "nothing left" reason E1 and the fork
// header's point, rows C1 to C11 of the plan's test plan
// (the replay-branch-host-wait plan).

// takeAt is the snapshot the command would take: the prefix of wasm under o
// (base seed base) asked for at at, with Keep, as replayFrom does
// (scenario.Snapshot). The run has a wall deadline, so a livelock fails here
// and not at the test timeout.
func takeAt(t *testing.T, wasm []byte, o sim.RaftOptions, base uint64, at time.Duration) (*host.Snapshot, error) {
	t.Helper()
	oo := o
	oo.Branch, oo.BaseSeed = &host.Branch{At: at, Keep: true}, base
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	oo.Ctx = ctx
	return scenario.Snapshot(wasm, oo)
}

// waitFor is the first instant of the 50 ms grid (50 ms, 100 ms, ...) at which
// a host wait moved the branch point of the prefix by at least min, with the
// snapshot it gave. It fails when no instant of the grid up to o.StopAt has
// one: the rows that need a moved point then prove nothing.
func waitFor(t *testing.T, wasm []byte, o sim.RaftOptions, base uint64, min time.Duration) (time.Duration, *host.Snapshot) {
	t.Helper()
	for at := 50 * time.Millisecond; at <= o.StopAt; at += 50 * time.Millisecond {
		sn, err := takeAt(t, wasm, o, base, at)
		if err != nil {
			t.Fatalf("snapshot of seed %d asked at %v: %v", base, at, err)
		}
		if w := sn.Waited; w != nil && sn.At-w.From >= min {
			return at, sn
		}
	}
	t.Fatalf("no instant on the 50 ms grid up to %v moves the branch point by %v: the fixture has no host wait at a scheduler point", o.StopAt, min)
	return 0, nil
}

// runFresh is `raftsim -branch AT -base BASE -seed S`, the fresh run a fork
// must equal, with a wall deadline.
func runFresh(t *testing.T, wasm []byte, seed uint64, o sim.RaftOptions) *scenario.Outcome {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	oo := o
	oo.Ctx = ctx
	out, err := scenario.Run(wasm, seed, oo)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// n1 is the note the command prints for a point moved by a host wait, built
// here rather than through scenario.BranchWaitNote so a wrong sentence there
// fails these rows.
func n1(at time.Duration, sn *host.Snapshot) string {
	return fmt.Sprintf("mangosim replay: -at %v: %s; using the next branch point with no node in a host wait, %v (%v later)\n", at, sn.Waited.Wait(), sn.At, sn.At-sn.Waited.From)
}

// readFork reads a fork trace file.
func readFork(t *testing.T, name string) (host.Header, []byte) {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	return h, body
}

// TestReplayFromAcrossFsync (C2): a resume asked for inside a host wait
// succeeds: N1 once on stderr, naming the waiter and the point, `resumed at
// <point> (asked <D>)`, and the trace matches.
func TestReplayFromAcrossFsync(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	trace, o := seedTraceModel(t, wasm, 2, 3, 6*time.Second, disk.DefaultModel())
	at, sn := waitFor(t, wasm, o, 2, 1)
	t.Logf("-at %v: %s's wait from %v moves the point to %v (%v later)", at, sn.Waited.Node, sn.Waited.From, sn.At, sn.At-sn.Waited.From)
	rc, so, se := replayArgs(t, wasmPath, "-from", trace, "-at", at.String())
	if rc != 0 && rc != 1 {
		t.Fatalf("-at %v: rc=%d\n%s\n%s", at, rc, so, se)
	}
	if want := n1(at, sn); strings.Count(se, want) != 1 || strings.Count(se, "is waiting") != 1 {
		t.Fatalf("stderr: want N1 exactly once,\n%sgot:\n%s", want, se)
	}
	if !strings.Contains(so, fmt.Sprintf("resumed at %v (asked %v); trace matches %s", sn.At, at, trace)) {
		t.Fatalf("stdout lacks the resume line at the moved point %v:\n%s", sn.At, so)
	}
}

// TestReplayBranchAcrossFsync (C1): `-branch` at an instant inside a host
// wait: exit 0 or 1, N1 exactly once, the fork files named by D, fork.point
// the point, each fork equal to a fresh `raftsim -branch` run, and `replay
// <fork>` identical with nothing on stderr.
func TestReplayBranchAcrossFsync(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	trace, o := seedTraceModel(t, wasm, 2, 3, 6*time.Second, disk.DefaultModel())
	at, sn := waitFor(t, wasm, o, 2, 1)
	dir := t.TempDir()
	rc, so, se := replayArgs(t, wasmPath, "-from", trace, "-at", at.String(), "-branch", "1:3", "-out", dir)
	if rc != 0 && rc != 1 {
		t.Fatalf("-branch at %v: rc=%d\n%s\n%s", at, rc, so, se)
	}
	if want := n1(at, sn); strings.Count(se, want) != 1 || strings.Count(se, "is waiting") != 1 {
		t.Fatalf("stderr: want N1 exactly once,\n%sgot:\n%s", want, se)
	}
	if !strings.Contains(so, fmt.Sprintf("3 forks of seed 2 at %v: ", at)) {
		t.Fatalf("summary names another -at:\n%s", so)
	}
	bo := o
	bo.Branch, bo.BaseSeed = &host.Branch{At: at}, 2
	for s := uint64(1); s <= 3; s++ {
		name := filepath.Join(dir, fmt.Sprintf("fork-2-%v-%d.trace", at, s))
		h, body := readFork(t, name)
		if h.Fork == nil || h.Fork.At != at.String() || h.Fork.Point != sn.At.String() || h.Fork.Base != 2 || h.Fork.Seed != s {
			t.Fatalf("fork %d header: at %q point %q, want at %v and point %v", s, h.Fork.At, h.Fork.Point, at, sn.At)
		}
		fresh := runFresh(t, wasm, s, bo)
		if h.TraceSHA256 != fresh.Result.TraceHash || !bytes.Equal(body, fresh.Result.Trace) {
			t.Fatalf("fork %d differs from a fresh raftsim -branch %v run: %s vs %s", s, at, h.TraceSHA256, fresh.Result.TraceHash)
		}
		if !strings.Contains(string(body), fmt.Sprintf("branch seed=%d", s)) {
			t.Fatalf("fork %d was never re-seeded", s)
		}
		rc, so, se := replayArgs(t, wasmPath, name)
		if (rc != 0 && rc != 1) || se != "" || !strings.Contains(so, fmt.Sprintf("trace identical to %s (fork of seed 2 at %v, branch seed %d)", name, at, s)) {
			t.Fatalf("replay of fork %d: rc=%d\n%s\n%s", s, rc, so, se)
		}
	}
}

// TestReplayChainedWaits: waits on different nodes chain, so with 40 ms fsyncs
// the point moves far past the first waiter; the move N1 reports, and the
// bound judges, is counted from the first point the branch point waited at
// (Waited.From), which is after -at, never from -at itself.
func TestReplayChainedWaits(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	trace, o := seedTraceLat(t, wasm, 2, 0, 6*time.Second, 40*time.Millisecond)
	// 100 ms is at least three chained waits (each 20 to 60 ms).
	at, sn := waitFor(t, wasm, o, 2, 100*time.Millisecond)
	moved := sn.At - sn.Waited.From
	t.Logf("-at %v: waits from %v chain to move the point to %v (%v later)", at, sn.Waited.From, sn.At, moved)
	if sn.Waited.From <= at || moved > branchWaitMax {
		t.Fatalf("-at %v: waited from %v, point %v; want the first wait after -at, and a move within the bound", at, sn.Waited.From, sn.At)
	}
	rc, so, se := replayArgs(t, wasmPath, "-from", trace, "-at", at.String())
	if rc != 0 && rc != 1 {
		t.Fatalf("resume: rc=%d\n%s\n%s", rc, so, se)
	}
	if want := n1(at, sn); strings.Count(se, want) != 1 {
		t.Fatalf("stderr: want N1 naming the move from the first wait,\n%sgot:\n%s", want, se)
	}
	if fromD := fmt.Sprintf("(%v later)", sn.At-at); strings.Contains(se, fromD) {
		t.Fatalf("N1 counts the move from -at (%v), not from the first wait (%v):\n%s", sn.At-at, moved, se)
	}
	dir := t.TempDir()
	rc, so, se = replayArgs(t, wasmPath, "-from", trace, "-at", at.String(), "-branch", "1:2", "-out", dir)
	if (rc != 0 && rc != 1) || strings.Count(se, n1(at, sn)) != 1 {
		t.Fatalf("-branch: rc=%d\n%s\n%s", rc, so, se)
	}
	for s := uint64(1); s <= 2; s++ {
		h, _ := readFork(t, filepath.Join(dir, fmt.Sprintf("fork-2-%v-%d.trace", at, s)))
		if h.Fork == nil || h.Fork.Point != sn.At.String() {
			t.Fatalf("fork %d: point %q, want %v", s, h.Fork.Point, sn.At)
		}
	}
}

// TestReplayBoundRoundTrip (C4): a move past the bound is refused with R1 and
// exit 2 on both paths (a resume and a -branch), nothing is written, and the
// -at R1 names takes the same point with no note. The bound here is 1 ns, so
// the row needs no fixture that waits for a second; the real bound is driven
// by TestReplayBoundReal.
func TestReplayBoundRoundTrip(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	trace, o := seedTraceModel(t, wasm, 2, 3, 6*time.Second, disk.DefaultModel())
	at, sn := waitFor(t, wasm, o, 2, 1)
	r1 := fmt.Sprintf("mangosim replay: -at %v: %s, and no branch point with no node in a host wait comes within 1ns; the next one is at %v: rerun with -at %v\n", at, sn.Waited.Wait(), sn.At, sn.At)
	for _, row := range []struct {
		name string
		rf   replayFromFlags
	}{
		{"resume", replayFromFlags{from: trace, at: at, waitMax: time.Nanosecond}},
		{"branch", replayFromFlags{from: trace, at: at, branch: "1:2", out: filepath.Join(t.TempDir(), "forks"), waitMax: time.Nanosecond}},
	} {
		var so, se bytes.Buffer
		rc := replayFrom(row.rf, wasmPath, nightlyCache(), &so, &se)
		if rc != 2 || so.Len() != 0 || se.String() != r1 {
			t.Fatalf("%s: rc=%d\nstdout:\n%sstderr:\n%s\nwant rc 2, no stdout and\n%s", row.name, rc, so.String(), se.String(), r1)
		}
		if row.rf.out != "" {
			if _, err := os.Stat(row.rf.out); !os.IsNotExist(err) {
				t.Fatalf("%s: -out %s exists after a refusal (stat err %v)", row.name, row.rf.out, err)
			}
		}
	}
	// The point R1 names is the point: no note, the same resume.
	rc, so, se := replayArgs(t, wasmPath, "-from", trace, "-at", sn.At.String())
	if (rc != 0 && rc != 1) || se != "" || !strings.Contains(so, fmt.Sprintf("resumed at %v (asked %v); trace matches %s", sn.At, sn.At, trace)) {
		t.Fatalf("the real command at the point R1 names: rc=%d\n%s\n%s", rc, so, se)
	}
	// The real bound accepts the original -at with N1.
	rc, so, se = replayArgs(t, wasmPath, "-from", trace, "-at", at.String())
	if (rc != 0 && rc != 1) || strings.Count(se, n1(at, sn)) != 1 {
		t.Fatalf("the real command under its own bound: rc=%d\n%s\n%s", rc, so, se)
	}
}

// TestReplayBoundReal: the real 1 s bound, no injected waitMax, on a trace
// whose fsyncs take 40 to 120 ms (mean 80 ms) and chain: a point moved past
// it is refused with R1 naming the point on both paths (nothing written, no
// -out), asking for that point takes it with no note, and a point moved
// within it is N1 and resumes.
func TestReplayBoundReal(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	trace, o := seedTraceLat(t, wasm, 2, 0, 10*time.Second, 80*time.Millisecond)
	var refused, moved *struct {
		at time.Duration
		sn *host.Snapshot
	}
	for at := 100 * time.Millisecond; at <= o.StopAt && (refused == nil || moved == nil); at += 100 * time.Millisecond {
		sn, err := takeAt(t, wasm, o, 2, at)
		if errors.Is(err, host.ErrNoBranchPoint) {
			continue // the run ends while waiting: TestReplayWaitToEnd's rows
		}
		if err != nil {
			t.Fatalf("-at %v: %v", at, err)
		}
		if w := sn.Waited; w != nil {
			if sn.At-w.From > branchWaitMax && refused == nil {
				refused = &struct {
					at time.Duration
					sn *host.Snapshot
				}{at, sn}
			}
			if sn.At-w.From > 0 && sn.At-w.From <= branchWaitMax && moved == nil {
				moved = &struct {
					at time.Duration
					sn *host.Snapshot
				}{at, sn}
			}
		}
	}
	if refused == nil || moved == nil {
		t.Fatalf("the 100 ms grid up to %v gives no point moved past the bound (%v) or none moved within it (%v): the real-bound rows have no fixture", o.StopAt, refused != nil, moved != nil)
	}
	t.Logf("-at %v: moved %v past the bound to %v; -at %v: moved %v within it", refused.at, refused.sn.At-refused.sn.Waited.From, refused.sn.At, moved.at, moved.sn.At-moved.sn.Waited.From)
	r1 := fmt.Sprintf("mangosim replay: -at %v: %s, and no branch point with no node in a host wait comes within 1s; the next one is at %v: rerun with -at %v\n", refused.at, refused.sn.Waited.Wait(), refused.sn.At, refused.sn.At)
	out := filepath.Join(t.TempDir(), "forks")
	for _, args := range [][]string{{"-from", trace, "-at", refused.at.String()}, {"-from", trace, "-at", refused.at.String(), "-branch", "1:2", "-out", out}} {
		var so, se bytes.Buffer
		rc := replayCmd(append([]string{"-wasm", wasmPath}, args...), &so, &se)
		if rc != 2 || so.Len() != 0 || se.String() != r1 {
			t.Fatalf("%v: rc=%d\nstdout:\n%sstderr:\n%s\nwant rc 2 and\n%s", args, rc, so.String(), se.String(), r1)
		}
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("-out exists after the refusal (stat err %v)", err)
	}
	// The -at R1 names is the point: no note, and the same point.
	rc, so, se := replayArgs(t, wasmPath, "-from", trace, "-at", refused.sn.At.String())
	if (rc != 0 && rc != 1) || se != "" || !strings.Contains(so, fmt.Sprintf("resumed at %v (asked %v); trace matches %s", refused.sn.At, refused.sn.At, trace)) {
		t.Fatalf("the -at R1 names: rc=%d\n%s\n%s", rc, so, se)
	}
	// Within the bound, a moved point is N1 and the resume succeeds.
	rc, so, se = replayArgs(t, wasmPath, "-from", trace, "-at", moved.at.String())
	if (rc != 0 && rc != 1) || strings.Count(se, n1(moved.at, moved.sn)) != 1 || !strings.Contains(so, fmt.Sprintf("resumed at %v (asked %v); trace matches %s", moved.sn.At, moved.at, trace)) {
		t.Fatalf("-at %v, moved %v within the bound: rc=%d\n%s\n%s", moved.at, moved.sn.At-moved.sn.Waited.From, rc, so, se)
	}
}

// TestReplayBranchPastEnd (C5): `-at` past the end of the run prints today's
// "nothing left to branch" line, byte for byte, exits 0, and creates no -out:
// nothing is created when nothing is written.
func TestReplayBranchPastEnd(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	trace, _ := seedTrace(t, wasm, 2, 0, 3*time.Second)
	out := filepath.Join(t.TempDir(), "forks")
	rc, so, se := replayArgs(t, wasmPath, "-from", trace, "-at", "1h", "-branch", "1:2", "-out", out)
	if want := fmt.Sprintf("nothing left to branch: the run of %s ends before a branch point at or after 1h0m0s\n", trace); rc != 0 || so != want || se != "" {
		t.Fatalf("rc=%d\nstdout:\n%s\nstderr:\n%s\nwant rc 0, that stdout byte for byte and no stderr:\n%s", rc, so, se, want)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("-out %s exists after a run with nothing to branch (stat err %v)", out, err)
	}
}

// TestReplayWaitToEnd (C9): a run that ends while the branch point waits for
// a host wait, on a trace whose fsyncs take 1.5 to 4.5 s (mean 3 s): a node
// is still waiting when the run ends at every -at from 1 s to 5.99 s. The
// instants are found by stepping back from the stop time until the snapshot
// waits to the end. Through the command with its own bound: within 1 s of the
// end, E1 (the "nothing left" line plus the reason) on stdout, exit 0, no
// fork file, -out not created; earlier, R2 and exit 2. Through replayFrom
// with waitMax 1 ns: R2 at the E1 instant too, exit 2.
func TestReplayWaitToEnd(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	trace, o := seedTraceLat(t, wasm, 2, 0, 6*time.Second, 3*time.Second)
	type wait struct {
		at time.Duration
		w  *host.HostWaitError
	}
	var e1, r2 *wait
	for a := o.StopAt - 50*time.Millisecond; a > 0 && r2 == nil; a -= 50 * time.Millisecond {
		_, err := takeAt(t, wasm, o, 2, a)
		var hw *host.HostWaitError
		if !errors.As(err, &hw) || !errors.Is(err, host.ErrNoBranchPoint) {
			if err != nil {
				t.Fatalf("-at %v: %v", a, err)
			}
			continue
		}
		row := &wait{a, hw}
		if hw.End-hw.From <= branchWaitMax {
			if e1 == nil {
				e1 = row
			}
			continue
		}
		r2 = row
	}
	if e1 == nil || r2 == nil {
		t.Fatalf("stepping back from %v finds no wait to the end within 1 s of it (E1: %v) and none past it (R2: %v): the rows have no fixture", o.StopAt, e1 != nil, r2 != nil)
	}
	t.Logf("-at %v: %s from %v to the end (%v); -at %v: from %v to the end", e1.at, e1.w.Wait(), e1.w.From, e1.w.End, r2.at, r2.w.From)
	// E1, the command's own bound: resume and -branch, exit 0, nothing written.
	e1line := fmt.Sprintf("nothing left to resume: the run of %s ends before a branch point at or after %v (%s from %v to the end)\n", trace, e1.at, e1.w.Wait(), e1.w.From)
	rc, so, se := replayArgs(t, wasmPath, "-from", trace, "-at", e1.at.String())
	if rc != 0 || so != e1line || se != "" {
		t.Fatalf("E1 resume: rc=%d\nstdout:\n%s\nstderr:\n%s\nwant rc 0, that stdout byte for byte and no stderr", rc, so, se)
	}
	out := filepath.Join(t.TempDir(), "forks")
	rc, so, se = replayArgs(t, wasmPath, "-from", trace, "-at", e1.at.String(), "-branch", "1:2", "-out", out)
	if want := strings.Replace(e1line, "nothing left to resume", "nothing left to branch", 1); rc != 0 || so != want || se != "" {
		t.Fatalf("E1 -branch: rc=%d\nstdout:\n%s\nstderr:\n%s\nwant rc 0, that stdout byte for byte and no stderr:\n%s", rc, so, se, want)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("-out %s exists after a run with nothing to branch (stat err %v)", out, err)
	}
	// R2, the command's own bound: resume and -branch, exit 2, nothing written.
	r2line := fmt.Sprintf("mangosim replay: -at %v: %s, and a node is in a host wait from there to the end of the run (%v), more than 1s: no branch point\n", r2.at, r2.w.Wait(), r2.w.End)
	rc, so, se = replayArgs(t, wasmPath, "-from", trace, "-at", r2.at.String())
	if rc != 2 || so != "" || se != r2line {
		t.Fatalf("R2 resume: rc=%d\nstdout:\n%s\nstderr:\n%s\nwant rc 2, no stdout and\n%s", rc, so, se, r2line)
	}
	rc, so, se = replayArgs(t, wasmPath, "-from", trace, "-at", r2.at.String(), "-branch", "1:2", "-out", out)
	if rc != 2 || so != "" || se != r2line {
		t.Fatalf("R2 -branch: rc=%d\nstdout:\n%s\nstderr:\n%s\nwant rc 2, no stdout and\n%s", rc, so, se, r2line)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("-out %s exists after the refusal (stat err %v)", out, err)
	}
	// Through replayFrom with a 1 ns bound, the E1 instant is R2 on both paths.
	one := fmt.Sprintf("mangosim replay: -at %v: %s, and a node is in a host wait from there to the end of the run (%v), more than 1ns: no branch point\n", e1.at, e1.w.Wait(), e1.w.End)
	for _, row := range []struct {
		name string
		rf   replayFromFlags
	}{
		{"resume", replayFromFlags{from: trace, at: e1.at, waitMax: time.Nanosecond}},
		{"branch", replayFromFlags{from: trace, at: e1.at, branch: "1:2", out: filepath.Join(t.TempDir(), "forks"), waitMax: time.Nanosecond}},
	} {
		var so, se bytes.Buffer
		rc := replayFrom(row.rf, wasmPath, nightlyCache(), &so, &se)
		if rc != 2 || so.Len() != 0 || se.String() != one {
			t.Fatalf("R2 (1 ns bound) %s: rc=%d\nstdout:\n%sstderr:\n%s\nwant rc 2, no stdout and\n%s", row.name, rc, so.String(), se.String(), one)
		}
		if row.rf.out != "" {
			if _, err := os.Stat(row.rf.out); !os.IsNotExist(err) {
				t.Fatalf("R2 (1 ns bound) %s: -out exists after the refusal (stat err %v)", row.name, err)
			}
		}
	}
}

// TestReplayRestartThenWait (C11): the restart-heavy trace of
// TestReplayDiskFaultListing, at the stamp of a supervisor restart line where
// a host wait moved the point: a resume and a -branch both succeed with N1,
// each fork equals a fresh run, and the fork replays identical.
func TestReplayRestartThenWait(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	trace, o, base, body := restartHeavy(t, wasm)
	var at time.Duration
	var sn *host.Snapshot
	for _, l := range strings.Split(string(body), "\n") {
		if !strings.Contains(l, "SUPERVISOR restart") {
			continue
		}
		f := strings.Fields(l)
		stamp, ok := parseTraceTime([]byte(f[0]))
		if !ok {
			t.Fatalf("stamp %q", f[0])
		}
		s, err := takeAt(t, wasm, o, base, stamp)
		if err != nil {
			t.Fatalf("-at a restart line's stamp %v: %v", stamp, err)
		}
		if s.Waited != nil {
			at, sn = stamp, s
			break
		}
	}
	if sn == nil {
		t.Fatal("no supervisor restart line's stamp has a node in a host wait at its branch point: the row has no fixture")
	}
	t.Logf("restart line at %v: %s from %v moves the point to %v", at, sn.Waited.Node, sn.Waited.From, sn.At)
	rc, so, se := replayArgs(t, wasmPath, "-from", trace, "-at", at.String())
	if (rc != 0 && rc != 1) || strings.Count(se, n1(at, sn)) != 1 || !strings.Contains(so, fmt.Sprintf("resumed at %v (asked %v); trace matches %s", sn.At, at, trace)) {
		t.Fatalf("resume: rc=%d\n%s\n%s", rc, so, se)
	}
	dir := t.TempDir()
	rc, so, se = replayArgs(t, wasmPath, "-from", trace, "-at", at.String(), "-branch", "1:2", "-out", dir)
	if (rc != 0 && rc != 1) || strings.Count(se, n1(at, sn)) != 1 {
		t.Fatalf("-branch: rc=%d\n%s\n%s", rc, so, se)
	}
	bo := o
	bo.Branch, bo.BaseSeed = &host.Branch{At: at}, base
	for s := uint64(1); s <= 2; s++ {
		name := filepath.Join(dir, fmt.Sprintf("fork-%d-%v-%d.trace", base, at, s))
		h, body := readFork(t, name)
		if h.Fork == nil || h.Fork.Point != sn.At.String() {
			t.Fatalf("fork %d: point %q, want %v", s, h.Fork.Point, sn.At)
		}
		fresh := runFresh(t, wasm, s, bo)
		if h.TraceSHA256 != fresh.Result.TraceHash || !bytes.Equal(body, fresh.Result.Trace) {
			t.Fatalf("fork %d differs from a fresh run: %s vs %s", s, h.TraceSHA256, fresh.Result.TraceHash)
		}
		rc, so, se := replayArgs(t, wasmPath, name)
		if (rc != 0 && rc != 1) || se != "" || !strings.Contains(so, "trace identical to "+name) {
			t.Fatalf("replay of fork %d: rc=%d\n%s\n%s", s, rc, so, se)
		}
	}
}

// restartHeavy is the restart-heavy trace of TestReplayDiskFaultListing
// (diskFaultTrace's inconclusive row: -eio 0.3, 21 faults, supervisor
// restarts, no client ops), with the options and the seed its header names
// and its body.
func restartHeavy(t *testing.T, wasm []byte) (trace string, o sim.RaftOptions, base uint64, body []byte) {
	t.Helper()
	trace, _ = diskFaultTrace(t, wasm, 0.3, 21, false, true, true)
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	ho, err := optionsFromHeader(h, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	return trace, *ho.o, ho.seed, body
}

// TestReplayForkPointMismatch (C8a, the command side): a fork trace whose
// recorded fork.point is not the point this build takes is said on stderr
// before the verdict, and the verdict and the exit code stay the
// comparison's: identical stays identical, DIFFERS stays DIFFERS.
func TestReplayForkPointMismatch(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	trace, o := seedTraceModel(t, wasm, 2, 3, 6*time.Second, disk.DefaultModel())
	at, sn := waitFor(t, wasm, o, 2, 1)
	dir := t.TempDir()
	if rc, so, se := replayArgs(t, wasmPath, "-from", trace, "-at", at.String(), "-branch", "1:1", "-out", dir); rc != 0 && rc != 1 {
		t.Fatalf("-branch: rc=%d\n%s\n%s", rc, so, se)
	}
	name := filepath.Join(dir, fmt.Sprintf("fork-2-%v-1.trace", at))
	h, body := readFork(t, name)
	warn := fmt.Sprintf("mangosim replay: %%s is a fork taken at 2.5s (fork.point in its header); this build takes the branch point at %v, so the traces may differ\n", sn.At)
	// Control: the fork as written replays with nothing on stderr.
	if rc, so, se := replayArgs(t, wasmPath, name); (rc != 0 && rc != 1) || se != "" || !strings.Contains(so, "trace identical to "+name) {
		t.Fatalf("the fork as written: rc=%d\n%s\n%s", rc, so, se)
	}
	// A recorded point this build does not take: said on stderr, the trace
	// still identical, the exit code unchanged.
	other := h
	other.Fork = &host.ForkInfo{Base: h.Fork.Base, At: h.Fork.At, Seed: h.Fork.Seed, Point: "2.5s"}
	moved := filepath.Join(t.TempDir(), "moved.trace")
	if err := os.WriteFile(moved, other.Marshal(body), 0o644); err != nil {
		t.Fatal(err)
	}
	rc, so, se := replayArgs(t, wasmPath, moved)
	if (rc != 0 && rc != 1) || se != fmt.Sprintf(warn, moved) || !strings.Contains(so, "trace identical to "+moved) {
		t.Fatalf("a recorded point the build does not take: rc=%d\n%s\n%s", rc, so, se)
	}
	// ... and on a DIFFERS replay, said first, with DIFFERS (exit 3) unchanged.
	tampered := filepath.Join(t.TempDir(), "tampered.trace")
	if err := os.WriteFile(tampered, other.Marshal(append([]byte("0.000000000 sim tampered\n"), body...)), 0o644); err != nil {
		t.Fatal(err)
	}
	rc, so, se = replayArgs(t, wasmPath, tampered)
	if rc != 3 || se != fmt.Sprintf(warn, tampered) || !strings.Contains(so, "DIFFERS") {
		t.Fatalf("a recorded point the build does not take on a differing trace: rc=%d\n%s\n%s", rc, so, se)
	}
	// A fork written before the key (no point) replays with nothing on stderr.
	old := h
	old.Fork = &host.ForkInfo{Base: h.Fork.Base, At: h.Fork.At, Seed: h.Fork.Seed}
	legacy := filepath.Join(t.TempDir(), "legacy.trace")
	if err := os.WriteFile(legacy, old.Marshal(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if rc, so, se := replayArgs(t, wasmPath, legacy); (rc != 0 && rc != 1) || se != "" || !strings.Contains(so, "trace identical to "+legacy) {
		t.Fatalf("a fork header without a point: rc=%d\n%s\n%s", rc, so, se)
	}
}

// snapshotCalls is every non-test call of the branch point's snapshot outside
// host (scenario.Snapshot, host.TakeSnapshot), per file, with the bound
// decision its callers made: a new caller fails TestBranchPointCallers until
// it is added here with its decision.
var snapshotCalls = map[string]int{
	"cmd/mangosim/replay_fork.go":    2, // branchSnapshot (replayFrom and replayBranch: the bound, rf.waitMax) and replayForkTrace (no bound)
	"internal/raftcmd/raftcmd.go":    1, // sweep -branch -fork: no bound, it must equal sweep -branch; N1 once
	"raftguest/scenario/scenario.go": 1, // Snapshot: the seam the others call
}

var snapshotCallRE = regexp.MustCompile(`\b(scenario\.Snapshot|host\.TakeSnapshot)\(`)

// TestBranchPointCallers (C7): the callers of the branch point take the same
// point on one fixture (a resume, a -branch, the fork's replay, a fresh
// -branch run and the sweep's -fork); replayForkTrace replays a fork whose
// move is past the bound without refusing; and the source guard: the snapshot
// calls outside tests are the ones listed, each with its bound decision.
func TestBranchPointCallers(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	trace, o := seedTraceModel(t, wasm, 2, 3, 6*time.Second, disk.DefaultModel())
	at, sn := waitFor(t, wasm, o, 2, 1)
	// A resume takes it.
	rc, so, se := replayArgs(t, wasmPath, "-from", trace, "-at", at.String())
	if (rc != 0 && rc != 1) || !strings.Contains(so, fmt.Sprintf("resumed at %v (asked %v)", sn.At, at)) {
		t.Fatalf("resume: rc=%d\n%s\n%s", rc, so, se)
	}
	// A -branch takes it (fork.point), and the fork replays identical.
	dir := t.TempDir()
	if rc, so, se = replayArgs(t, wasmPath, "-from", trace, "-at", at.String(), "-branch", "1:1", "-out", dir); rc != 0 && rc != 1 {
		t.Fatalf("-branch: rc=%d\n%s\n%s", rc, so, se)
	}
	fork := filepath.Join(dir, fmt.Sprintf("fork-2-%v-1.trace", at))
	if h, _ := readFork(t, fork); h.Fork == nil || h.Fork.Point != sn.At.String() {
		t.Fatalf("fork.point %q, want the point %v", h.Fork.Point, sn.At)
	}
	if rc, so, se = replayArgs(t, wasmPath, fork); (rc != 0 && rc != 1) || se != "" || !strings.Contains(so, "trace identical to "+fork) {
		t.Fatalf("replay of the fork: rc=%d\n%s\n%s", rc, so, se)
	}
	// A fresh -branch run (scenario.Run with o.Branch) takes it.
	bo := o
	bo.Branch, bo.BaseSeed = &host.Branch{At: at}, 2
	fresh := runFresh(t, wasm, 1, bo)
	h, body := readFork(t, fork)
	if h.TraceSHA256 != fresh.Result.TraceHash || !bytes.Equal(body, fresh.Result.Trace) {
		t.Fatalf("the fork and the fresh -branch run differ: %s vs %s", h.TraceSHA256, fresh.Result.TraceHash)
	}
	// The sweep's -fork takes it (raftcmd.Main, in process): one N1.
	var rso, rse bytes.Buffer
	if rc := raftcmd.Main(append([]string{"-wasm", wasmPath}, append(sim.Args(o), "-sweep", "1:2", "-j", "1", "-branch", at.String(), "-base", "2", "-fork")...), &rso, &rse); rc != 0 {
		t.Fatalf("sweep -fork: rc=%d\n%s\n%s", rc, rso.String(), rse.String())
	}
	if want := fmt.Sprintf("raftsim: -branch %v: %s; using the next branch point with no node in a host wait, %v (%v later)\n", at, sn.Waited.Wait(), sn.At, sn.At-sn.Waited.From); rse.String() != want {
		t.Fatalf("sweep -fork stderr: want exactly\n%sgot:\n%s", want, rse.String())
	}
	if !strings.Contains(rso.String(), fmt.Sprintf("snapshot at %v (base seed 2): ", sn.At)) {
		t.Fatalf("sweep -fork took another point:\n%s", rso.String())
	}
	// replayForkTrace has no bound: a fork whose move is past branchWaitMax
	// (written under a bound of its own, replayFrom's rf.waitMax) replays
	// without a refusal.
	lat, lo := seedTraceLat(t, wasm, 2, 0, 10*time.Second, 80*time.Millisecond)
	var far *replayFromFlags
	for a := 100 * time.Millisecond; a <= lo.StopAt && far == nil; a += 100 * time.Millisecond {
		s, err := takeAt(t, wasm, lo, 2, a)
		if errors.Is(err, host.ErrNoBranchPoint) {
			continue
		}
		if err != nil {
			t.Fatalf("-at %v: %v", a, err)
		}
		if w := s.Waited; w != nil && s.At-w.From > branchWaitMax {
			far = &replayFromFlags{from: lat, at: a, branch: "1:1", out: filepath.Join(t.TempDir(), "far"), waitMax: time.Hour}
		}
	}
	if far == nil {
		t.Fatal("no -at of the 100 ms grid moves the 80 ms-fsync trace's point past the bound: the no-bound replay row has no fixture")
	}
	var fso, fse bytes.Buffer
	if rc := replayFrom(*far, wasmPath, nightlyCache(), &fso, &fse); rc != 0 && rc != 1 {
		t.Fatalf("-branch under a bound of 1h: rc=%d\n%s\n%s", rc, fso.String(), fse.String())
	}
	farFork := filepath.Join(far.out, fmt.Sprintf("fork-2-%v-1.trace", far.at))
	if h, _ := readFork(t, farFork); h.Fork == nil || h.Fork.Point == "" || h.Fork.Point == far.at.String() {
		t.Fatalf("the far fork: point %q", h.Fork.Point)
	}
	if rc, so, se = replayArgs(t, wasmPath, farFork); (rc != 0 && rc != 1) || se != "" || !strings.Contains(so, "trace identical to "+farFork) {
		t.Fatalf("replay of a fork moved past the bound: rc=%d\n%s\n%s", rc, so, se)
	}
	// The same -at under the command's own bound is refused: the replay's
	// acceptance above is the absence of a bound there, not a short move.
	var bso, bse bytes.Buffer
	if rc := replayCmd([]string{"-wasm", wasmPath, "-from", lat, "-at", far.at.String(), "-branch", "1:1", "-out", filepath.Join(t.TempDir(), "x")}, &bso, &bse); rc != 2 || !strings.Contains(bse.String(), "no branch point with no node in a host wait comes within 1s") {
		t.Fatalf("-branch under the command's bound at %v: rc=%d\n%s\n%s", far.at, rc, bso.String(), bse.String())
	}

	// The source guard.
	got := map[string]int{}
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			// Other modules, and generated or overlay sources.
			if rel == "adapters" || strings.HasSuffix(rel, "/_overlay") || strings.HasSuffix(rel, "/testdata") || d.Name() == "testdata" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || strings.HasPrefix(rel, "host/") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, l := range strings.Split(string(b), "\n") {
			tl := strings.TrimSpace(l)
			if strings.HasPrefix(tl, "//") || strings.HasPrefix(tl, "func ") {
				continue
			}
			if snapshotCallRE.MatchString(l) {
				got[rel]++
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for f, n := range snapshotCalls {
		if got[f] != n {
			t.Errorf("%s: %d snapshot calls, want %d (the table's bound decision no longer matches the code)", f, got[f], n)
		}
		delete(got, f)
	}
	for f, n := range got {
		t.Errorf("%s: %d snapshot call(s) outside tests, not in snapshotCalls: add it with its bound decision (the bound through rf.waitMax, or none and why)", f, n)
	}
}

// seedTraceLat is seedTrace under the default model with -fsynclat lat: fsyncs
// take lat/2 to 3lat/2 of virtual time each.
func seedTraceLat(t *testing.T, wasm []byte, seed uint64, faults int, stop, lat time.Duration) (path string, o sim.RaftOptions) {
	t.Helper()
	d := sim.Defaults()
	d.Faults, d.StopAt, d.FsyncLat = faults, stop, lat
	scenario.ApplyModel(&d, disk.DefaultModel())
	args := append([]string{"-seed", fmt.Sprint(seed)}, sim.Args(d)...)
	op := parseRaftArgs(t, args)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	op.Ctx = ctx
	out, err := scenario.Run(wasm, seed, *op)
	if err != nil {
		t.Fatal(err)
	}
	h := host.NewHeader(wasm, seed, args, op.Model())
	h.Target = "raft"
	path = filepath.Join(t.TempDir(), "trace.txt")
	if err := os.WriteFile(path, h.Marshal(out.Result.Trace), 0o644); err != nil {
		t.Fatal(err)
	}
	return path, *op
}

// parseRaftArgs parses raftsim's flags as the target's own Flags do.
func parseRaftArgs(t *testing.T, args []string) *sim.RaftOptions {
	t.Helper()
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	op, resolve := raft.Target.Flags(fs)
	fs.Uint64("seed", 0, "")
	fs.BoolVar(&op.Fast, "fast", true, "")
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	if err := resolve(); err != nil {
		t.Fatal(err)
	}
	return op
}

// --- the small guest: the pure verdict table ---

// spinwriteWasm builds host's spinwrite guest (host/testdata/spinwrite) with
// the stdoverlay exec set, as host's own tests build it
// (host/spinyield_test.go, spinwriteWasm), once per process: its waits reach
// the branch point in milliseconds, and a run that ends while waiting can
// only be had from a real run (HostWaitError's ended flag cannot be set
// outside host).
var (
	swOnce sync.Once
	swWasm []byte
	swErr  error
)

func spinwriteWasm(t *testing.T) []byte {
	t.Helper()
	swOnce.Do(func() {
		dir, err := os.MkdirTemp("", "mangosim-spinwrite")
		if err != nil {
			swErr = err
			return
		}
		defer os.RemoveAll(dir)
		gocmd, err := goenv.Tool()
		if err != nil {
			swErr = err
			return
		}
		b, err := stdoverlay.Write(stdoverlay.Options{Go: gocmd}, filepath.Join(dir, "ov"), stdoverlay.Exec)
		if err != nil {
			swErr = err
			return
		}
		out := filepath.Join(dir, "spinwrite.wasm")
		cmd := exec.Command(b.Go, append(append([]string{"build", "-trimpath", "-buildvcs=false", "-o", out}, b.Flags()...), "./host/testdata/spinwrite")...)
		cmd.Dir = "../.."
		cmd.Env = append(append(os.Environ(), b.Env...), "GOOS=wasip1", "GOARCH=wasm")
		if o, err := cmd.CombinedOutput(); err != nil {
			swErr = fmt.Errorf("build spinwrite: %v\n%s", err, o)
			return
		}
		swWasm, swErr = os.ReadFile(out)
	})
	if swErr != nil {
		t.Fatal(swErr)
	}
	return swWasm
}

// swConfig is host's swCfg: a one-node spinwrite run with args, the knob at
// y, stopping at stop, Fast, with a 30 s wall deadline.
func swConfig(t *testing.T, y, stop time.Duration, args ...string) host.Config {
	t.Helper()
	spinwriteWasm(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return host.Config{
		RunSpec: host.RunSpec{
			Seed:      1,
			Nodes:     1,
			StopAt:    stop,
			Net:       host.DefaultNet(),
			SpinYield: y,
			Args:      func(int) []string { return args },
		},
		Harness: host.Harness{Fast: true, Ctx: ctx},
	}
}

// waitToEnd is the error of a run asked for at at that ends with the branch
// point still waiting for a host wait: a *host.HostWaitError that Is
// ErrNoBranchPoint, as TakeSnapshot returns it.
func waitToEnd(t *testing.T, wasm []byte, c host.Config, at time.Duration) *host.HostWaitError {
	t.Helper()
	c.Branch = &host.Branch{At: at}
	_, err := host.TakeSnapshot(wasm, c)
	var w *host.HostWaitError
	if !errors.Is(err, host.ErrNoBranchPoint) || !errors.As(err, &w) {
		t.Fatalf("asked at %v: %v, want ErrNoBranchPoint and a *host.HostWaitError", at, err)
	}
	return w
}

// TestBranchVerdictTable (C3): branchVerdictOf, a pure function of -at, the
// snapshot call's result and the bound, over every row of the behaviour
// table, with the move at exactly the bound (accepted) and one nanosecond
// over (R1), the bound counted from the first wait and never from -at, and
// both wait texts (an fsync, a spin wait). The records come from real runs
// of the small guest: the tags are host's, and only a run sets ended.
func TestBranchVerdictTable(t *testing.T) {
	wasm := spinwriteWasm(t)
	fsyncEnd := waitToEnd(t, wasm, func() host.Config {
		c := swConfig(t, 10*time.Millisecond, time.Second, "-mode", "fsync", "-every", "1000000000")
		c.Disk = disk.Mode{FsyncLat: 400 * time.Millisecond}
		return c
	}(), 50*time.Millisecond)
	spinEnd := waitToEnd(t, wasm, swConfig(t, 10*time.Millisecond, 200*time.Millisecond), 50*time.Millisecond)
	if fsyncEnd.Wait() != "n0.0 is waiting on an fsync" || spinEnd.Wait() != "n0.0 is waiting in a host wait (spinyield)" || fsyncEnd.End != time.Second || spinEnd.End != 200*time.Millisecond {
		t.Fatalf("records: fsync %+v, spin %+v", fsyncEnd, spinEnd)
	}
	rec := func(w *host.HostWaitError, from, end time.Duration) *host.HostWaitError {
		return &host.HostWaitError{Node: w.Node, Tag: w.Tag, From: from, End: end}
	}
	snap := func(at, from time.Duration, w *host.HostWaitError) *host.Snapshot {
		if from < 0 {
			return &host.Snapshot{At: at}
		}
		return &host.Snapshot{At: at, Waited: rec(w, from, at)}
	}
	fs, sp := fsyncEnd, spinEnd
	const n1 = "mangosim replay: -at 2s: n0.0 is waiting on an fsync; using the next branch point with no node in a host wait, %v (%v later)"
	const n1s = "mangosim replay: -at 2s: n0.0 is waiting in a host wait (spinyield); using the next branch point with no node in a host wait, %v (%v later)"
	const r1 = "mangosim replay: -at 2s: n0.0 is waiting on an fsync, and no branch point with no node in a host wait comes within %v; the next one is at %v: rerun with -at %v"
	for _, row := range []struct {
		name string
		at   time.Duration
		sn   *host.Snapshot
		err  error
		max  time.Duration
		want branchVerdict
	}{
		{"no node waiting", 2 * time.Second, snap(2*time.Second, -1, nil), nil, time.Second, branchVerdict{}},
		{"the wait ended in the same instant", 2 * time.Second, snap(2*time.Second, 2*time.Second, fs), nil, time.Second, branchVerdict{}},
		{"nothing left, no waiter", 2 * time.Second, nil, host.ErrNoBranchPoint, time.Second, branchVerdict{}},
		{"moved 300µs", 2 * time.Second, snap(2*time.Second+300*time.Microsecond, 2*time.Second, fs), nil, time.Second, branchVerdict{note: fmt.Sprintf(n1, "2.0003s", "300µs")}},
		{"moved, spin text", 2 * time.Second, snap(2*time.Second+300*time.Microsecond, 2*time.Second, sp), nil, time.Second, branchVerdict{note: fmt.Sprintf(n1s, "2.0003s", "300µs")}},
		{"moved exactly the bound", 2 * time.Second, snap(3*time.Second, 2*time.Second, fs), nil, time.Second, branchVerdict{note: fmt.Sprintf(n1, "3s", "1s")}},
		{"moved 1ns over the bound", 2 * time.Second, snap(3*time.Second+time.Nanosecond, 2*time.Second, fs), nil, time.Second, branchVerdict{rc: 2, refuse: fmt.Sprintf(r1, "1s", "3.000000001s", "3.000000001s")}},
		{"counted from the first wait, not -at: accepted", 0, snap(3*time.Second, 2*time.Second, fs), nil, time.Second, branchVerdict{note: fmt.Sprintf("mangosim replay: -at 0s: n0.0 is waiting on an fsync; using the next branch point with no node in a host wait, 3s (1s later)")}},
		{"counted from the first wait, not -at: 1ns over", 0, snap(3*time.Second+time.Nanosecond, 2*time.Second, fs), nil, time.Second, branchVerdict{rc: 2, refuse: fmt.Sprintf("mangosim replay: -at 0s: n0.0 is waiting on an fsync, and no branch point with no node in a host wait comes within 1s; the next one is at 3.000000001s: rerun with -at 3.000000001s")}},
		{"the zero bound refuses every move", 2 * time.Second, snap(2*time.Second+300*time.Microsecond, 2*time.Second, fs), nil, 0, branchVerdict{rc: 2, refuse: fmt.Sprintf(r1, "0s", "2.0003s", "2.0003s")}},
		{"the zero bound, no move", 2 * time.Second, snap(2*time.Second, -1, nil), nil, 0, branchVerdict{}},
		{"the zero bound, the wait ended in the same instant", 2 * time.Second, snap(2*time.Second, 2*time.Second, fs), nil, 0, branchVerdict{}},
		{"ended within the bound", 2 * time.Second, nil, fs, fs.End - fs.From, branchVerdict{reason: fmt.Sprintf(" (n0.0 is waiting on an fsync from %v to the end)", fs.From)}},
		{"ended exactly at the bound", 2 * time.Second, nil, fs, fs.End - fs.From, branchVerdict{reason: fmt.Sprintf(" (n0.0 is waiting on an fsync from %v to the end)", fs.From)}},
		{"ended 1ns past the bound", 2 * time.Second, nil, fs, fs.End - fs.From - time.Nanosecond, branchVerdict{rc: 2, refuse: fmt.Sprintf("mangosim replay: -at 2s: n0.0 is waiting on an fsync, and a node is in a host wait from there to the end of the run (1s), more than %v: no branch point", fs.End-fs.From-time.Nanosecond)}},
		{"ended, spin text, the zero bound", 2 * time.Second, nil, sp, 0, branchVerdict{rc: 2, refuse: fmt.Sprintf("mangosim replay: -at 2s: n0.0 is waiting in a host wait (spinyield), and a node is in a host wait from there to the end of the run (200ms), more than 0s: no branch point")}},
		{"the guard's bare error is the caller's", 2 * time.Second, nil, &host.HostWaitError{Node: fs.Node, Tag: fs.Tag}, time.Second, branchVerdict{}},
	} {
		got := branchVerdictOf(row.at, row.sn, row.err, row.max)
		if got != row.want {
			t.Errorf("%s: %+v, want %+v", row.name, got, row.want)
		}
	}
}
