package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
)

// P5: fork as a search and replay tool.
//
//	mangosim replay -from T -at 2s                   resume T from a mid-run state
//	mangosim replay -from T -at 2s -branch 1:50 -out DIR   fork seeds 1..50 from it
//	mangosim replay DIR/fork-<base>-<at>-<seed>.trace      replay one fork
//
// A snapshot is not a file. The run of the trace's seed up to -at is
// deterministic, so (trace header, -at) identifies the snapshot, and taking it
// again is the price of one prefix run per process. Several resumed runs or
// forks reuse the in-memory snapshot. Everything here wires host.TakeSnapshot
// and Snapshot.Fork; it adds no simulation state, so no trace changes.
//
// The branch point is the first scheduler point at or after -at with every
// node booted and no node in a host wait (an fsync or a spin wait, which a
// snapshot cannot hold). When a wait moves it, the command says so on stderr
// (N1), refuses a move past branchWaitMax (R1, R2) and records the point it
// took in the fork's header (host.ForkInfo.Point).
//
// Forks are not seeds. A fork's prefix is another seed's run, and the guest
// runtime's RNG state (map iteration order, select, math/rand) is shared
// across forks, so forks are less diverse than fresh seeds. A fork trace
// carries Header.Fork, and every consumer that counts seeds skips it.

type replayFromFlags struct {
	from   string        // -from: the raft trace to resume or fork
	at     time.Duration // -at: the resume/fork point in virtual time
	branch string        // -branch A:B: fork seed range; "" = a plain resume, not forks
	out    string        // -out DIR: where the fork traces are written (-branch only)
	rate   bool          // -rate: also time the forks and print the fork rate (-branch only)
	sched  bool          // -sched: run the resume with the scheduler's run lines traced
	stop   time.Duration // -stop: virtual time to stop a resume at; 0 = run to the end

	// waitMax is the most virtual time the branch point may move for a node
	// in a host wait (branchWaitMax, which replay.go's parser sets; not a
	// flag). The move is counted from the first scheduler point the branch
	// point waited at, not from -at. 0 refuses every move, so a caller or a
	// parser that forgets it fails closed.
	waitMax time.Duration

	strictHost bool // -strict-host: refuse a different host or Go toolchain
}

// branchWaitMax is the most virtual time `replay -from -at D` lets the
// branch point move for a node in a host wait (an fsync or a spin wait),
// which a snapshot cannot hold: the point is the first scheduler point at
// or after D with no node in one, and when it lies more than this past the
// first point that waited, the command refuses and names the point to ask
// for instead (R1), or says the wait lasted to the end of the run (R2). A
// disk wait clears within the default model's 1 ms and a spin wait within
// host.SpinYieldMax; a longer move needs a chain of waits or a restart
// inside the window. A policy of this command only, never part of a run's
// identity: a fork written under one bound replays under any other.
const branchWaitMax = time.Second

// branchVerdict is what branchVerdictOf decides about a snapshot call.
type branchVerdict struct {
	rc     int    // the exit code: 2 refused (refuse set), else 0
	note   string // N1 on stderr: the point moved within the bound, and the command goes on; "" when it did not move
	refuse string // R1 or R2 on stderr: the move, or the wait to the end of the run, passed the bound; "" when not refused
	reason string // E1: what the "nothing left" line adds on stdout; "" when the run simply had nothing left
}

// branchVerdictOf is a pure function of D (at), the result of the snapshot
// call and the bound (waitMax): the rows of the behaviour table for a branch
// point that a host wait moved (docs/concepts.md, Resume). A point that moved
// within the bound is N1; past it, R1, naming the point to ask for instead. A
// run that ended with the point still waiting is E1's reason within the
// bound, R2 past it. A wait that ended in the instant it was recorded moved
// nothing, so nothing is reported; any other error is the caller's to print.
func branchVerdictOf(at time.Duration, sn *host.Snapshot, err error, waitMax time.Duration) branchVerdict {
	var w *host.HostWaitError
	if errors.As(err, &w) && errors.Is(err, host.ErrNoBranchPoint) {
		if w.End-w.From > waitMax {
			return branchVerdict{rc: 2, refuse: fmt.Sprintf("mangosim replay: -at %v: %s, and a node is in a host wait from there to the end of the run (%v), more than %v: no branch point", at, w.Wait(), w.End, waitMax)}
		}
		return branchVerdict{reason: fmt.Sprintf(" (%s from %v to the end)", w.Wait(), w.From)}
	}
	if note := scenario.BranchWaitNote(sn); note != "" {
		if sn.At-sn.Waited.From > waitMax {
			return branchVerdict{rc: 2, refuse: fmt.Sprintf("mangosim replay: -at %v: %s, and no branch point with no node in a host wait comes within %v; the next one is at %v: rerun with -at %v", at, sn.Waited.Wait(), waitMax, sn.At, sn.At)}
		}
		return branchVerdict{note: fmt.Sprintf("mangosim replay: -at %v: %s", at, note)}
	}
	return branchVerdict{}
}

// branchSnapshot is the snapshot of `replay -from -at D` for replayFrom and
// replayBranch: scenario.Snapshot under rf.waitMax, with the command's
// report (N1, R1, R2, E1) printed from branchVerdictOf. verb is the "nothing
// left" line's, resume or branch. It returns the snapshot, or nil and the
// exit code when the command ends here: refused (2), nothing left (0) or the
// snapshot's error (2).
func branchSnapshot(rf replayFromFlags, verb string, wasm []byte, o sim.RaftOptions, stdout, stderr io.Writer) (*host.Snapshot, int) {
	sn, err := scenario.Snapshot(wasm, o)
	v := branchVerdictOf(rf.at, sn, err, rf.waitMax)
	if v.refuse != "" {
		fmt.Fprintln(stderr, v.refuse)
		return nil, v.rc
	}
	switch {
	case err == nil:
	case errors.Is(err, host.ErrNoBranchPoint):
		fmt.Fprintf(stdout, "nothing left to %s: the run of %s ends before a branch point at or after %v%s\n", verb, rf.from, rf.at, v.reason)
		return nil, 0
	default:
		fmt.Fprintln(stderr, err)
		return nil, 2
	}
	if v.note != "" {
		fmt.Fprintln(stderr, v.note)
	}
	return sn, 0
}

// loadFrom reads the raft trace of -from and everything a resume needs.
func loadFrom(rf replayFromFlags, wasmPath, cacheDir string, stderr io.Writer) (want host.Header, wantBody, wasm []byte, ho *headerOpts, rc int) {
	raw, err := os.ReadFile(rf.from)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return want, nil, nil, nil, 2
	}
	want, wantBody, err = parseTraceChecked(raw, host.TraceForRerun)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return want, nil, nil, nil, 2
	}
	if strings.HasPrefix(want.Target, "sim:") || strings.HasPrefix(want.Target, "exec:") {
		fmt.Fprintf(stderr, "mangosim replay -from: %s is a %s trace; -from resumes raft traces only (sim: and exec: traces are replayed by their own commands, and have no snapshot yet)\n", rf.from, want.Target)
		return want, nil, nil, nil, 2
	}
	var change string
	var comp *host.Compiler
	if ho, err = optionsFromHeader(want, stderr); err != nil {
		fmt.Fprintln(stderr, err)
		return want, nil, nil, nil, 2
	}
	wasm, change, comp, rc = prepareRaft(rf.from, want, ho.o.Model(), wasmPath, cacheDir, rf.strictHost, stderr)
	if rc != 0 {
		return want, nil, nil, nil, rc
	}
	if want.Fork != nil || ho.branch >= 0 {
		fmt.Fprintf(stderr, "mangosim replay -from: %s is a fork trace; use the fork's own header: mangosim replay %s\n", rf.from, shellQuotePath(rf.from))
		return want, nil, nil, nil, 2
	}
	if !ho.o.Fast {
		fmt.Fprintln(stderr, "mangosim replay -from: snapshots need the fast instantiation path; the trace was made with -fast=false")
		return want, nil, nil, nil, 2
	}
	ho.hostChange = change
	ho.o.Compiler = comp
	return want, wantBody, wasm, ho, 0
}

// replayFrom is `mangosim replay -from T -at D [...]`.
func replayFrom(rf replayFromFlags, wasmPath, cacheDir string, stdout, stderr io.Writer) int {
	if rf.at < 0 {
		fmt.Fprintln(stderr, "mangosim replay: -at must not be negative")
		return 2
	}
	if rf.branch != "" {
		return replayBranch(rf, wasmPath, cacheDir, stdout, stderr)
	}
	if rf.out != "" || rf.rate {
		fmt.Fprintln(stderr, "mangosim replay: -out and -rate go with -branch")
		return 2
	}
	if rf.stop > 0 && rf.stop <= rf.at {
		fmt.Fprintf(stderr, "mangosim replay: -stop %v is not after -at %v: the comparison covers only the trace before -stop, so nothing after the resume point would be compared\n", rf.stop, rf.at)
		return 2
	}
	want, wantBody, wasm, ho, rc := loadFrom(rf, wasmPath, cacheDir, stderr)
	if rc != 0 {
		return rc
	}
	o := ho.o
	if baseStop := o.StopAt; rf.stop > 0 && baseStop > 0 && rf.stop > baseStop {
		fmt.Fprintf(stderr, "mangosim replay: -stop %v is past the end of %s (it stops at %v); -stop only cuts a resume short\n", rf.stop, rf.from, baseStop)
		return 2
	}
	o.Branch, o.BaseSeed = &host.Branch{At: rf.at, Keep: true}, ho.seed
	snap, rc := branchSnapshot(rf, "resume", wasm, *o, stdout, stderr)
	if snap == nil {
		return rc
	}
	var adjust func(*host.Config)
	if rf.sched || rf.stop > 0 {
		adjust = func(c *host.Config) {
			if rf.sched {
				c.TraceSched = true
			}
			if rf.stop > 0 {
				c.StopAt = rf.stop
			}
		}
	}
	out, err := scenario.RunForkWith(snap, 0, *o, adjust)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	got, wantT := out.Result.Trace, wantBody
	note := ""
	if rf.sched {
		got, wantT = dropRunLines(got), dropRunLines(wantT)
		note += " (compared without the scheduler 'run' lines)"
	}
	if rf.stop > 0 {
		got, wantT = traceBefore(got, rf.stop), traceBefore(wantT, rf.stop)
		note += fmt.Sprintf(" (compared only up to virtual time %v: the resumed run was stopped there)", rf.stop)
	}
	if nothingCompared(got, wantT, snap.At) {
		fmt.Fprintf(stderr, "mangosim replay: nothing was compared: neither %s nor the resumed run has an event after the resume point %v%s\n", rf.from, snap.At, note)
		return 2
	}
	same := fmt.Sprintf("resumed at %v (asked %v); trace matches %s%s", snap.At, rf.at, rf.from, note)
	return reportReplay(out, ho.seed, rf.from, want.TraceSHA256, got, wantT, same, ho.hostChange, stdout)
}

// dropRunLines removes the scheduler's "<time> <node> run" lines that -sched
// adds, so a -sched resume can be compared to a trace made without it.
func dropRunLines(b []byte) []byte {
	var out bytes.Buffer
	for len(b) > 0 {
		line, rest, _ := bytes.Cut(b, []byte("\n"))
		hadNL := len(b) > len(line)
		b = rest
		if f := bytes.Fields(line); len(f) == 3 && string(f[2]) == "run" {
			continue
		}
		out.Write(line)
		if hadNL {
			out.WriteByte('\n')
		}
	}
	return out.Bytes()
}

// traceBefore keeps the trace lines stamped strictly before t.
func traceBefore(b []byte, t time.Duration) []byte {
	var out bytes.Buffer
	for len(b) > 0 {
		line, rest, _ := bytes.Cut(b, []byte("\n"))
		hadNL := len(b) > len(line)
		b = rest
		sp := bytes.IndexByte(line, ' ')
		if sp < 0 {
			continue
		}
		if ts, ok := parseTraceTime(line[:sp]); ok && ts >= t {
			continue
		}
		out.Write(line)
		if hadNL {
			out.WriteByte('\n')
		}
	}
	return out.Bytes()
}

// nothingCompared reports whether neither the resumed trace got nor the
// recorded trace want has an event after the resume point at. Both must lack
// one: an event after at on one side only is a divergence (DIFFERS), not an
// empty comparison.
func nothingCompared(got, want []byte, at time.Duration) bool {
	return !eventAfter(got, at) && !eventAfter(want, at)
}

// eventAfter reports whether b has a line stamped after t: an event the
// resumed run produced, not the prefix the snapshot restored.
func eventAfter(b []byte, t time.Duration) bool {
	for l := range bytes.Lines(b) {
		if sp := bytes.IndexByte(l, ' '); sp >= 0 {
			if ts, ok := parseTraceTime(l[:sp]); ok && ts > t {
				return true
			}
		}
	}
	return false
}

// parseTraceTime parses the "S.NNNNNNNNN" virtual-time stamp of a trace line.
func parseTraceTime(b []byte) (time.Duration, bool) {
	sec, frac, ok := bytes.Cut(b, []byte("."))
	if !ok || len(frac) != 9 {
		return 0, false
	}
	var s, f int64
	for _, c := range sec {
		if c < '0' || c > '9' {
			return 0, false
		}
		s = s*10 + int64(c-'0')
	}
	for _, c := range frac {
		if c < '0' || c > '9' {
			return 0, false
		}
		f = f*10 + int64(c-'0')
	}
	return time.Duration(s)*time.Second + time.Duration(f), true
}

// forkFileName is the fork trace's file name in -out DIR.
func forkFileName(base uint64, at time.Duration, seed uint64) string {
	return fmt.Sprintf("fork-%d-%v-%d.trace", base, at, seed)
}

// replayBranch is `mangosim replay -from T -at D -branch A:B -out DIR`: it forks
// each seed of A:B from the snapshot, checks it, and writes it as a fork trace.
// Exit 0 when no fork violates, 1 when some do (they are listed), 2 on error.
func replayBranch(rf replayFromFlags, wasmPath, cacheDir string, stdout, stderr io.Writer) int {
	sr, err := shard.ParseSeedRange(rf.branch)
	if err != nil || sr.Last < sr.First {
		fmt.Fprintln(stderr, "mangosim replay: bad -branch (want A:B):", rf.branch)
		return 2
	}
	a, b := sr.First, sr.Last
	if rf.out == "" {
		fmt.Fprintln(stderr, "mangosim replay: -branch needs -out DIR for the fork traces")
		return 2
	}
	if rf.sched || rf.stop > 0 {
		fmt.Fprintln(stderr, "mangosim replay: -sched and -stop apply to a plain resume, not to -branch")
		return 2
	}
	_, _, wasm, ho, rc := loadFrom(rf, wasmPath, cacheDir, stderr)
	if rc != 0 {
		return rc
	}
	if ho.o.Plan != nil {
		fmt.Fprintln(stderr, "mangosim replay: -branch re-seeds the fault plan, so a trace made from a fault plan (-plan) cannot be forked")
		return 2
	}
	o, base := ho.o, ho.seed
	o.Branch, o.BaseSeed = &host.Branch{At: rf.at}, base
	if rf.rate {
		// compile once before timing, as raftsim -sweep does
		if err := host.Warm(wasm, true, o.Compiler); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	}
	// -out is created only once there is a snapshot to fork from: nothing is
	// created when nothing is written (a refusal, a run with nothing left).
	snap, rc := branchSnapshot(rf, "branch", wasm, *o, stdout, stderr)
	if snap == nil {
		return rc
	}
	if err := os.MkdirAll(rf.out, 0o755); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	// sim.Args omits -sched, but the forks run with the base trace's
	// setting, so the header must say so or `mangosim replay` of the fork
	// re-runs without the scheduler lines and reports DIFFERS.
	optArgs := sim.Args(*o)
	if o.TraceSched {
		optArgs = append(optArgs, "-sched")
	}
	var viol, bad int
	var forkWall time.Duration
	// s == b ends the loop from inside: `s <= b; s++` never ends at b = MaxUint64.
	for s := a; ; s++ {
		t0 := time.Now()
		out, err := scenario.RunFork(snap, s, *o)
		forkWall += time.Since(t0)
		if err != nil {
			fmt.Fprintf(stderr, "fork seed %d: %v\n", s, err)
			return 2
		}
		args := append(append([]string{"-seed", fmt.Sprint(s)}, optArgs...), "-branch", rf.at.String(), "-base", fmt.Sprint(base))
		h := host.NewForkHeader(wasm, base, rf.at, snap.At, s, args, o.Model())
		h.Target = ho.target
		name := forkFileName(base, rf.at, s)
		h.Replay = "mangosim replay " + shellQuotePath(filepath.Join(rf.out, name))
		if err := os.WriteFile(filepath.Join(rf.out, name), h.Marshal(out.Result.Trace), 0o644); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		v := len(out.Report.Violations)
		fmt.Fprintf(stdout, "fork seed=%d trace_sha256=%s violations=%d %s\n", s, out.Result.TraceHash, v, out.Report.Summary())
		if v > 0 {
			viol += v
			bad++
		}
		if s == b {
			break
		}
	}
	n := int(b - a + 1)
	fmt.Fprintf(stdout, "%d forks of seed %d at %v: %d violations in %d forks (forks are not seeds)\n", n, base, rf.at, viol, bad)
	if rf.rate {
		printForkRate(stdout, wasm, snap, *o, a, b, forkWall)
	}
	if bad > 0 {
		return 1
	}
	return 0
}

// printForkRate prints the timing line for -rate: the snapshot cost, the
// fork rate, and (from a short second pass with the wall-time accounting on,
// so the rate itself is measured without it) how much of a fork is restore.
func printForkRate(w io.Writer, wasm []byte, snap *host.Snapshot, o sim.RaftOptions, a, b uint64, forkWall time.Duration) {
	n := int(b - a + 1)
	ms := func(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
	per := forkWall / time.Duration(n)
	fmt.Fprintf(w, "snapshot %.0f ms (%d MiB), forks/s %.2f, wall per fork %.1f ms\n", ms(snap.Take), snap.Bytes>>20, float64(n)/forkWall.Seconds(), ms(per))
	k := min(n, 10)
	o.Prof = &host.Prof{}
	var wall time.Duration
	for s := a; s < a+uint64(k); s++ {
		t0 := time.Now()
		if _, err := scenario.RunFork(snap, s, o); err != nil {
			fmt.Fprintf(w, "split: fork seed %d: %v\n", s, err)
			return
		}
		wall += time.Since(t0)
	}
	var acc time.Duration
	for _, d := range o.Prof.D {
		acc += d
	}
	restore := o.Prof.D[host.CatRestore] / time.Duration(k)
	perP := wall / time.Duration(k)
	other := perP - acc/time.Duration(k) - o.Prof.Check/time.Duration(k) // the Sim copy before the run starts
	fmt.Fprintf(w, "split (%d forks, accounting on): wall per fork %.1f ms = restore %.1f ms (%.0f%%) + Sim copy %.1f ms (%.0f%%) + run, check %.1f ms\n",
		k, ms(perP), ms(restore), 100*float64(restore)/float64(perP), ms(other), 100*float64(other)/float64(perP), ms(perP-restore-other))
}

// replayForkTrace replays a fork trace (Header.Fork, or raftsim's -branch in
// the args): it takes the snapshot of (base seed, branch point), forks it with
// the recorded branch seed and compares the trace.
func replayForkTrace(file string, want host.Header, wantBody, wasm []byte, ho *headerOpts, stdout, stderr io.Writer) (int, *scenario.Outcome) {
	fail := func(a ...any) (int, *scenario.Outcome) { fmt.Fprintln(stderr, a...); return 2, nil }
	base, at, seed := ho.base, ho.branch, ho.seed
	if f := want.Fork; f != nil {
		d, err := time.ParseDuration(f.At)
		if err != nil {
			return fail("bad fork point in the trace header:", err)
		}
		if ho.branch >= 0 && (ho.branch != d || ho.base != f.Base || ho.seed != f.Seed) {
			return fail("the trace header's fork field and its args disagree:", f, "vs", ho.branch, ho.base, ho.seed)
		}
		base, at, seed = f.Base, d, f.Seed
	}
	o := ho.o
	if o.Plan != nil {
		return fail("a fork re-seeds the fault plan, so a trace made from a fault plan (-plan) cannot be a fork")
	}
	if !o.Fast {
		return fail("a fork needs the fast instantiation path; the trace was made with -fast=false")
	}
	o.Branch, o.BaseSeed = &host.Branch{At: at}, base
	snap, err := scenario.Snapshot(wasm, *o)
	if err != nil {
		return fail(err)
	}
	// No bound here: a fork written under one bound must replay under any
	// later one. A recorded point this build does not take (another rule for
	// the branch point) is said on stderr before the verdict; the verdict and
	// the exit code stay the comparison's.
	if f := want.Fork; f != nil && f.Point != "" && f.Point != snap.At.String() {
		fmt.Fprintf(stderr, "mangosim replay: %s is a fork taken at %s (fork.point in its header); this build takes the branch point at %v, so the traces may differ\n", file, f.Point, snap.At)
	}
	out, err := scenario.RunFork(snap, seed, *o)
	if err != nil {
		return fail(err)
	}
	same := fmt.Sprintf("trace identical to %s (fork of seed %d at %v, branch seed %d)", file, base, at, seed)
	return reportReplay(out, seed, file, want.TraceSHA256, out.Result.Trace, wantBody, same, ho.hostChange, stdout), out
}
