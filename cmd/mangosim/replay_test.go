package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets/raft"
)

// A trace written by `mangosim sweep --shard` replays from mangosim itself: the seed
// and options come from the header, the wasm is found near the trace, and the
// result is byte-identical: exit 1, since the run violates as recorded. A
// changed body is reported as a difference (exit 3) and a changed header is
// refused (exit 2).
func TestReplayOfShardTrace(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	dir := t.TempDir()
	rc, so, se := sweep(t, wasmPath, dir, "8:10", planted)
	if rc != 0 {
		t.Fatalf("sweep: %d %s %s", rc, so, se)
	}
	sd := shardDirs(t, dir)
	if len(sd) != 1 {
		t.Fatalf("shard dirs: %v", sd)
	}
	seeds := failSeeds(t, sd[0])
	if len(seeds) == 0 {
		t.Fatalf("planted bug found nothing in seeds 8:10: %s", so)
	}
	trace := filepath.Join(sd[0], "fail", seeds[0], "trace.txt")
	// Put the guest where findWasm looks: three directories above the trace.
	if err := os.WriteFile(filepath.Join(filepath.Dir(sd[0]), "raft.wasm"), wasm, 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errb bytes.Buffer
	if rc := replayCmd([]string{trace}, &out, &errb); rc != 1 || !strings.Contains(out.String(), "replay: trace identical") || !strings.Contains(out.String(), "VIOLATION") || !strings.Contains(out.String(), "the failure is reproduced") {
		t.Fatalf("replay: rc=%d\n%s\n%s", rc, out.String(), errb.String())
	}

	// A body that is not what the run produces: exit 3.
	raw, _ := os.ReadFile(trace)
	h, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	altered := filepath.Join(t.TempDir(), "trace.txt")
	os.WriteFile(altered, h.Marshal(append([]byte("0.000000000 sim tampered\n"), body...)), 0o644)
	out.Reset()
	errb.Reset()
	if rc := replayCmd([]string{"-wasm", wasmPath, altered}, &out, &errb); rc != 3 || !strings.Contains(out.String(), "DIFFERS") {
		t.Fatalf("tampered body: rc=%d\n%s\n%s", rc, out.String(), errb.String())
	}

	// A header from another host build, with -strict-host: refused (exit 2),
	// nothing run.
	h.Host = "exe:000000000000"
	other := filepath.Join(t.TempDir(), "trace.txt")
	os.WriteFile(other, h.Marshal(body), 0o644)
	out.Reset()
	errb.Reset()
	if rc := replayCmd([]string{"-wasm", wasmPath, "-strict-host", other}, &out, &errb); rc != 2 || !strings.Contains(errb.String(), "host: trace has exe:000000000000") || out.Len() != 0 {
		t.Fatalf("other host, strict: rc=%d\n%s\n%s", rc, out.String(), errb.String())
	}

	// The same without it: a host change that changes nothing in the trace (a
	// rebuilt mangosim) is a warning, the replay runs and is identical, and the
	// failure is reproduced (exit 1).
	out.Reset()
	errb.Reset()
	if rc := replayCmd([]string{"-wasm", wasmPath, other}, &out, &errb); rc != 1 ||
		!strings.Contains(errb.String(), "warning: this mangosim differs") || !strings.Contains(errb.String(), "host changed from exe:000000000000 to ") ||
		!strings.Contains(out.String(), "replay: trace identical to "+other+" despite the change (host changed from exe:000000000000 to ") ||
		!strings.Contains(out.String(), host.ReplayChecksNote) ||
		strings.Contains(out.String(), "the failure is reproduced") || strings.Contains(out.String(), "as recorded") || strings.Contains(out.String(), "NOT REPRODUCED") {
		t.Fatalf("other host, identical: rc=%d\n%s\n%s", rc, out.String(), errb.String())
	}

	// A host change that does change the trace (what a mangosim behaviour change
	// looks like: an old mangosim wrote a body this one does not produce): exit 3,
	// the host change is named, the report says NOT REPRODUCED and that this
	// may be mangosim's doing, and the violations of this run are labelled as
	// not the recorded ones. It must not read as a reproduced bug.
	changed := filepath.Join(t.TempDir(), "trace.txt")
	os.WriteFile(changed, h.Marshal(append([]byte("0.000000000 sim written by an older mangosim\n"), body...)), 0o644)
	out.Reset()
	errb.Reset()
	if rc := replayCmd([]string{"-wasm", wasmPath, changed}, &out, &errb); rc != 3 ||
		!strings.Contains(errb.String(), "warning: this mangosim differs") ||
		!strings.Contains(out.String(), "trace DIFFERS from "+changed+", and host changed from exe:000000000000 to ") ||
		!strings.Contains(out.String(), "so this may be a mangosim behaviour change, not your bug") ||
		!strings.Contains(out.String(), "NOT REPRODUCED") ||
		!strings.Contains(out.String(), "VIOLATION (in this run, not the recorded one)") ||
		strings.Contains(out.String(), "the failure is reproduced") {
		t.Fatalf("other host, differs: rc=%d\n%s\n%s", rc, out.String(), errb.String())
	}

	// A Go toolchain change is handled the same way.
	h.Host = host.HostVersion()
	h.Go = "go1.0"
	gover := filepath.Join(t.TempDir(), "trace.txt")
	os.WriteFile(gover, h.Marshal(body), 0o644)
	out.Reset()
	errb.Reset()
	if rc := replayCmd([]string{"-wasm", wasmPath, gover}, &out, &errb); rc != 1 || !strings.Contains(out.String(), "despite the change (Go toolchain changed from go1.0 to ") {
		t.Fatalf("other go: rc=%d\n%s\n%s", rc, out.String(), errb.String())
	}

	// A different guest is still refused, host change or not.
	h.GuestSHA256 = strings.Repeat("0", 64)
	h.Host = "exe:000000000000"
	g := filepath.Join(t.TempDir(), "trace.txt")
	os.WriteFile(g, h.Marshal(body), 0o644)
	out.Reset()
	errb.Reset()
	if rc := replayCmd([]string{"-wasm", wasmPath, g}, &out, &errb); rc != 2 || !strings.Contains(errb.String(), "guest_sha256: trace has") || out.Len() != 0 {
		t.Fatalf("other guest: rc=%d\n%s\n%s", rc, out.String(), errb.String())
	}

	// raftsim -replay behaves the same way. The built mangosim is another host
	// than the one that wrote `other` and `changed`; its raftsim word is
	// prepended, the one raftsim body since step 16.
	rs := filepath.Join(t.TempDir(), "mangosim")
	gocmd, err := goenv.Tool()
	if err != nil {
		t.Fatal(err)
	}
	build := exec.Command(gocmd, "build", "-o", rs, "./cmd/mangosim")
	build.Dir = "../.."
	if b, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building mangosim: %v\n%s", err, b)
	}
	raftsim := func(args ...string) (int, string, string) {
		var o, e bytes.Buffer
		c := exec.Command(rs, append([]string{"raftsim", "-wasm", wasmPath}, args...)...)
		c.Stdout, c.Stderr = &o, &e
		err := c.Run()
		rc := 0
		if ee, ok := err.(*exec.ExitError); ok {
			rc = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return rc, o.String(), e.String()
	}
	// Identical trace, host changed: exit 1 (it violates), not called reproduced.
	if rc, o, e := raftsim("-replay", other); rc != 1 ||
		!strings.Contains(e, "warning: this mangosim differs") ||
		!strings.Contains(o, "replay: trace identical to "+other+" despite the change (host changed from exe:000000000000 to ") ||
		strings.Contains(o, "NOT REPRODUCED") {
		t.Fatalf("raftsim, other host, identical: rc=%d\n%s\n%s", rc, o, e)
	}
	// Trace differs and the host changed: exit 3 (not 1: nothing reproduced),
	// violations labelled as this run's.
	if rc, o, e := raftsim("-replay", changed); rc != 3 ||
		!strings.Contains(o, "NOT REPRODUCED") ||
		!strings.Contains(o, "so this may be a mangosim behaviour change, not your bug") ||
		!strings.Contains(o, "VIOLATION (in this run, not the recorded one)") {
		t.Fatalf("raftsim, other host, differs: rc=%d\n%s\n%s", rc, o, e)
	}
	// -strict-host refuses (exit 2).
	if rc, o, e := raftsim("-replay", other, "-strict-host"); rc != 2 || !strings.Contains(e, "host: trace has exe:000000000000") || o != "" {
		t.Fatalf("raftsim, other host, strict: rc=%d\n%s\n%s", rc, o, e)
	}
}

// cleanTrace writes the trace of a clean raft run (a sweep keeps only failing
// traces): the header's args come from sim.Args and are parsed
// back through the same flags replayCmd uses, so the replay runs the same
// options.
func cleanTrace(t *testing.T, wasm []byte) string {
	t.Helper()
	d := sim.Defaults()
	d.Faults, d.StopAt = 0, 3*time.Second
	args := append([]string{"-seed", "2"}, sim.Args(d)...)
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	o, resolve := raft.Target.Flags(fs)
	fs.Uint64("seed", 0, "")
	fs.BoolVar(&o.Fast, "fast", true, "")
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	if err := resolve(); err != nil {
		t.Fatal(err)
	}
	out, err := scenario.Run(wasm, 2, *o)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Report.Violations) != 0 || len(out.Report.Inconclusive()) != 0 {
		t.Fatalf("seed 2 %v is not clean: %v %v", args, checker.Texts(out.Report.Violations), out.Report.Inconclusive())
	}
	h := host.NewHeader(wasm, 2, args, o.Model())
	h.Target = "raft"
	h.TraceSHA256 = out.Result.TraceHash
	p := filepath.Join(t.TempDir(), "trace.txt")
	os.WriteFile(p, h.Marshal(out.Result.Trace), 0o644)
	return p
}

// A clean run's trace replays with exit 0.
func TestReplayCleanExitsZero(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	p := cleanTrace(t, wasm)
	var so, se bytes.Buffer
	if rc := replayCmd([]string{"-wasm", wasmPath, p}, &so, &se); rc != 0 || !strings.Contains(so.String(), "no violations") {
		t.Fatalf("clean replay: rc=%d\n%s\n%s", rc, so.String(), se.String())
	}
}

// TestReplayTargetDispatch pins the step 7 dispatch: a trace whose header
// names the raft target and the same trace with an empty Target (one written
// before the writers set the field) replay the same run the same way — the
// same exit code and byte-identical stdout — while a name the registry does
// not know, and a known target with no replay path of its own, are refused
// (exit 2, nothing runs) naming it, never judged with the raft checker.
func TestReplayTargetDispatch(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	p := cleanTrace(t, wasm)
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if h.Target != "raft" {
		t.Fatalf("cleanTrace header Target %q, want the registry name raft", h.Target)
	}
	old := h
	old.Target = "" // a trace from before the writers set the field
	oldP := filepath.Join(t.TempDir(), "old.txt")
	if err := os.WriteFile(oldP, old.Marshal(body), 0o644); err != nil {
		t.Fatal(err)
	}
	var nOut, nErr, eOut, eErr bytes.Buffer
	rcNamed := replayCmd([]string{"-wasm", wasmPath, p}, &nOut, &nErr)
	rcEmpty := replayCmd([]string{"-wasm", wasmPath, oldP}, &eOut, &eErr)
	if rcNamed != 0 || rcEmpty != 0 {
		t.Fatalf("replay: named Target rc=%d, empty Target rc=%d\n%s\n%s\n%s\n%s", rcNamed, rcEmpty, nOut.String(), nErr.String(), eOut.String(), eErr.String())
	}
	if !strings.Contains(eOut.String(), "trace identical") {
		t.Fatalf("empty-Target replay is not identical:\n%s\n%s", eOut.String(), eErr.String())
	}
	// The two outputs differ only in what is not the run: the trace's file
	// name (each replay names its own file) and the wall time.
	norm := func(s, path string) string {
		s = strings.ReplaceAll(s, path, "<trace>")
		return regexp.MustCompile(`wall=\S+`).ReplaceAllString(s, "wall=W")
	}
	if norm(nOut.String(), p) != norm(eOut.String(), oldP) {
		t.Fatalf("an empty Target changed the replay output:\nnamed %q:\n%s\nempty %q:\n%s", h.Target, norm(nOut.String(), p), old.Target, norm(eOut.String(), oldP))
	}

	// An unknown name: the registry's refusal, nothing run.
	unk := h
	unk.Target = "nosuchtarget"
	unkP := filepath.Join(t.TempDir(), "unk.txt")
	if err := os.WriteFile(unkP, unk.Marshal(body), 0o644); err != nil {
		t.Fatal(err)
	}
	var ro, re bytes.Buffer
	if rc := replayCmd([]string{"-wasm", wasmPath, unkP}, &ro, &re); rc != 2 || ro.Len() != 0 ||
		!strings.Contains(re.String(), `unknown target "nosuchtarget"`) || !strings.Contains(re.String(), "memberlist") {
		t.Fatalf("unknown target: rc=%d\n%s\n%s", rc, ro.String(), re.String())
	}
	// A known non-raft registry target: refused naming it, nothing run.
	nr := h
	nr.Target = "memberlist"
	nrP := filepath.Join(t.TempDir(), "nr.txt")
	if err := os.WriteFile(nrP, nr.Marshal(body), 0o644); err != nil {
		t.Fatal(err)
	}
	ro.Reset()
	re.Reset()
	if rc := replayCmd([]string{"-wasm", wasmPath, nrP}, &ro, &re); rc != 2 || ro.Len() != 0 ||
		!strings.Contains(re.String(), `the trace's target "memberlist" is known but has no mangosim replay`) {
		t.Fatalf("non-raft target: rc=%d\n%s\n%s", rc, ro.String(), re.String())
	}
}

// An identical replay whose linearizability check runs out of time
// (porcupine Unknown, forced with a tiny LinTimeout) is inconclusive: exit 1,
// never 0, as on a slow machine with the 20 s budget.
func TestReplayInconclusiveExitsOne(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	p := cleanTrace(t, wasm)
	defer func(d time.Duration) { checker.LinTimeout = d }(checker.LinTimeout)
	checker.LinTimeout = time.Nanosecond
	for try := 0; try < 10; try++ {
		var so, se bytes.Buffer
		rc := replayCmd([]string{"-wasm", wasmPath, p}, &so, &se)
		if !strings.Contains(so.String(), "lin=Unknown") {
			continue // porcupine finished inside 1ns of scheduling; try again
		}
		if rc != 1 || !strings.Contains(so.String(), "INCONCLUSIVE linearizability check timed out") || !strings.Contains(so.String(), "not a pass (exit 1)") {
			t.Fatalf("inconclusive replay: rc=%d\n%s\n%s", rc, so.String(), se.String())
		}
		return
	}
	t.Fatal("porcupine never timed out with LinTimeout=1ns")
}

// diskFaultTrace writes the trace of the first of seeds 1..12 that ran with
// the wanted disk faults (cleanTrace's shape, so the header's args replay):
// the first run that injected at least min (a -eio rate, so the draws come
// from the run's streams and the replay reproduces them); with bad, the
// first run that also violates (the planted nosync bug under power loss, as
// `planted`: the replay of such a trace is the reproducing one, exit 1);
// with restart, -restart-on-exit: an EIO makes the raft guest exit, so each
// node injects at most one fault without it, and the restarts let the run
// inject many (the capped listing); with inc, the first run that is also
// INCONCLUSIVE (no violations, a check could not decide: its replay exits 1
// without being a reproduction): -client-start past -stop leaves the client
// 0 ops of any kind, so the vacuous-no-ops reason makes the run
// inconclusive — the arm checker vacuousReasons always keeps (an exit 2 at
// boot that an injected disk error on the same incarnation preceded is a
// judged fail-stop, not a vacuous run, so the exit-2 reasons cannot serve).
// It returns the trace's path and the run's injected faults.
func diskFaultTrace(t *testing.T, wasm []byte, eio float64, min int, bad, restart, inc bool) (string, []host.InjectedFault) {
	t.Helper()
	o := sim.Defaults()
	o.Faults, o.StopAt, o.EIO = 0, 3*time.Second, eio
	if bad {
		o.Bugs = "nosync"
		o.Faults, o.StopAt = 4, 8*time.Second
		o.MixSpec = "power=1,powerall=2,kill=1"
		if err := host.ParseMix(o.MixSpec, &o.Mix); err != nil {
			t.Fatal(err)
		}
	}
	if restart {
		o.StopAt = 8 * time.Second
		o.RestartOnExit, o.RestartDelay, o.RestartMax = true, 100*time.Millisecond, 30
	}
	if inc {
		// The run's INCONCLUSIVE verdict comes from the vacuous-no-ops
		// reason: -client-start past -stop leaves the client with 0 ops of
		// any kind, so no check had a workload to judge. The exit-2 reasons
		// the row used before PR 641 (an exit at boot, before the first
		// client op) no longer count: an exit 2 that an injected disk error
		// on the same incarnation preceded is a judged fail-stop now
		// (checker vacuousReasons), and with -eio every incarnation that
		// exits 2 does follow one, so no mix of eio rate, stop time or
		// restart settings yields an inconclusive run that way (measured:
		// seeds 1..12 at -eio 0.3/0.5/0.7/0.9, with and without power-loss
		// and lost-fsync faults, are all judged). -client-start is an
		// -args extra, so the header's args replay it.
		o.ExtraArgs = append(o.ExtraArgs, "-client-start", "1m")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	o.Ctx = ctx
	for seed := uint64(1); seed <= 12; seed++ {
		out, err := scenario.Run(wasm, seed, o)
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Result.DiskFaults) >= min && (!bad || out.Bad()) &&
			(!inc || (len(out.Report.Violations) == 0 && len(out.Report.Inconclusive()) > 0)) {
			args := append([]string{"-seed", fmt.Sprint(seed)}, sim.Args(o)...)
			h := host.NewHeader(wasm, seed, args, o.Model())
			h.Target = "raft"
			h.TraceSHA256 = out.Result.TraceHash
			p := filepath.Join(t.TempDir(), "trace.txt")
			if err := os.WriteFile(p, h.Marshal(out.Result.Trace), 0o644); err != nil {
				t.Fatal(err)
			}
			return p, out.Result.DiskFaults
		}
	}
	t.Fatalf("seeds 1..12, -eio %v: no run with at least %d injected disk faults, bad=%v restart=%v inconclusive=%v", eio, min, bad, restart, inc)
	return "", nil
}

// checkDiskFaultTail fails unless a replay output ends with exactly the
// run's injected disk faults, capped at 20 with a count of the rest, the
// same listing raftsim prints (host.DiskFaultLines): the listing is the tail
// of stdout — every line after the "  replay: " verdict (and after the
// "  relax-check: " line, which wantRelax says must be there) is a fault
// line or the count line, and nothing else follows. It returns the tail.
func checkDiskFaultTail(t *testing.T, got string, faults []host.InjectedFault, wantRelax bool) []string {
	t.Helper()
	var want []string
	for i, f := range faults {
		if i == 20 {
			want = append(want, fmt.Sprintf("  disk faults: %d more", len(faults)-20))
			break
		}
		want = append(want, fmt.Sprintf("  disk fault %v (suppress: -faultpick %v)", f, f.Pick()))
	}
	lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
	v := -1
	for i, l := range lines {
		if strings.HasPrefix(l, "  replay: ") {
			v = i
		}
	}
	if v < 0 {
		t.Fatalf("no verdict line in the replay output:\n%s", got)
	}
	start := v + 1
	if wantRelax {
		if start >= len(lines) || !strings.HasPrefix(lines[start], "  relax-check: ") {
			t.Fatalf("no relax-check line after the verdict:\n%s", got)
		}
		start++
	} else if strings.Contains(got, "\n  relax-check: ") {
		t.Fatalf("unexpected relax-check line:\n%s", got)
	}
	tail := lines[start:]
	if strings.Join(tail, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the disk fault listing is not the tail of the replay output:\ngot tail:\n%s\nwant:\n%s\nreplay output:\n%s", strings.Join(tail, "\n"), strings.Join(want, "\n"), got)
	}
	// The spelling, checked independently of the String methods: an EIO (the
	// only errno injected here) on op n<node>:<op>, suppressed by a
	// -faultpick that names the same op with outcome ok.
	re := regexp.MustCompile(`^  disk fault n([0-9]+):([0-9]+) EIO .*\(suppress: -faultpick n([0-9]+):([0-9]+)=ok\)$`)
	for i, l := range tail {
		if i == 20 {
			break
		}
		m := re.FindStringSubmatch(l)
		if m == nil || m[1] != m[3] || m[2] != m[4] {
			t.Errorf("disk fault line %q: want \"  disk fault n<node>:<op> EIO ... (suppress: -faultpick n<node>:<op>=ok)\" naming the same op", l)
		}
	}
	return tail
}

// TestReplayDiskFaultListing walks every exit path of `mangosim replay` on
// traces whose runs injected disk faults. Every row that runs a raft replay
// (replayCmd's one call of replayFileRelax, and the fork trace through
// replay_fork.go) asserts the fault listing is exactly the tail of stdout —
// after the verdict, and after the relax-check line when one is printed —
// with the expected count line when the run injected more than 20; every row
// that does not run one (refusals, -from, sim and exec traces, and the
// nightly's replayFile) asserts no "disk fault" line is printed at all.
func TestReplayDiskFaultListing(t *testing.T) {
	wasmPath, wasm := buildRaft(t)

	// Three raft traces: a clean run (exit 0), a violating one (exit 1, the
	// planted nosync bug; its replay also prints a relax-check line), and a
	// restart-heavy INCONCLUSIVE one with more than 20 faults (exit 1, no
	// violations: the capped listing, and the INCONCLUSIVE verdict).
	cleanT, cleanF := diskFaultTrace(t, wasm, 0.01, 1, false, false, false)
	badT, badF := diskFaultTrace(t, wasm, 0.01, 1, true, false, false)
	incT, incF := diskFaultTrace(t, wasm, 0.3, 21, false, true, true)
	if len(incF) <= 20 {
		t.Fatalf("the inconclusive trace has only %d faults; the capped listing needs more than 20", len(incF))
	}

	// Edited copies of the clean trace: a tampered body is DIFFERS (exit 3),
	// and with a changed host on top it is the NOT REPRODUCED arm of exit 3.
	// The replay still runs the same seed and options, so it still injects
	// the same faults.
	raw, _ := os.ReadFile(cleanT)
	ch, cbody, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	writeHeaderTrace := func(h host.Header, body []byte) string {
		p := filepath.Join(t.TempDir(), "trace.txt")
		if err := os.WriteFile(p, h.Marshal(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	tampered := append([]byte("0.000000000 sim tampered\n"), cbody...)
	differsT := writeHeaderTrace(ch, tampered)
	dh := ch
	dh.Host = "exe:000000000000"
	differsHostT := writeHeaderTrace(dh, tampered)

	// A refusal (exit 2, nothing runs): a guest that differs.
	ref := ch
	ref.GuestSHA256 = strings.Repeat("0", 64)
	refusalT := writeHeaderTrace(ref, cbody)

	// Header-only refusals that never reach a run: a missing file, a
	// headerless one, an unknown target, and args that do not parse.
	missingT := filepath.Join(t.TempDir(), "not-there.txt")
	headerlessT := filepath.Join(t.TempDir(), "old.txt")
	os.WriteFile(headerlessT, []byte("0.000000000 sim x\n"), 0o644)
	unk := ch
	unk.Target = "kv"
	unknownT := writeHeaderTrace(unk, cbody)
	// A known non-raft registry target: refused naming it (the dispatch
	// resolves the name through the registry, and the replay path below it
	// is the raft scenario only).
	nr := ch
	nr.Target = "pebble"
	nonRaftT := writeHeaderTrace(nr, cbody)
	badArgs := ch
	badArgs.Args = []string{"-seed", "1", "-nosuchflag"}
	badArgsT := writeHeaderTrace(badArgs, cbody)

	// A sim.Run trace (replayed by its go test command; this malformed replay
	// line is refused, nothing runs) and a mangosim exec trace (refused too: no
	// test binary in its header).
	simh := host.NewHeader(wasm, 3, []string{"-seed", "3"}, disk.Strict)
	simh.Target, simh.Replay = "sim:kv", "MANGOSIM_REPLAY=x go test ./sim -run '^TestKV$' -count=1; touch pwned"
	simT := writeHeaderTrace(simh, []byte("0.000000000 sim x\n"))
	exech := host.NewHeader(wasm, 3, []string{"-seed", "3"}, disk.Strict)
	exech.Target = "exec:svc"
	execT := writeHeaderTrace(exech, []byte("0.000000000 sim x\n"))

	// A fork trace (replay_fork.go): branch the restart-heavy trace and take
	// the first fork whose own run injected faults; re-running the fork
	// independently (a fresh Run with the branch options, as
	// TestBranchEqualsFreshBranch) gives the expected listing.
	//
	// The branch point is the first of a few times at which no node is in a
	// host wait: since the fsync cost, a node can be mid-fsync at any given
	// instant, and the snapshot refuses that (HostWaitError).
	forkDir, forkAt := "", ""
	var ats []string
	for ms := 250; ms <= 12000; ms += 250 {
		ats = append(ats, (time.Duration(ms) * time.Millisecond).String())
	}
	for _, at := range ats {
		dir := t.TempDir()
		var so, se bytes.Buffer
		rc := replayCmd([]string{"-wasm", wasmPath, "-from", incT, "-at", at, "-branch", "1:3", "-out", dir}, &so, &se)
		if rc == 0 || rc == 1 {
			forkDir, forkAt = dir, at
			break
		}
		t.Logf("-branch at %s refused: %s", at, strings.TrimSpace(se.String()+so.String()))
		if !strings.Contains(se.String()+so.String(), "is waiting") {
			t.Fatalf("-branch at %s: rc=%d\n%s\n%s", at, rc, so.String(), se.String())
		}
	}
	if forkDir == "" {
		t.Fatal("-branch: every candidate branch point has a node in a host wait")
	}
	var forkT string
	var forkF []host.InjectedFault
	var forkOut *scenario.Outcome
	for s := uint64(1); s <= 3; s++ {
		name := filepath.Join(forkDir, fmt.Sprintf("fork-*-%s-%d.trace", forkAt, s))
		g, err := filepath.Glob(name)
		if err != nil || len(g) != 1 {
			t.Fatalf("fork glob %s: %v %v", name, g, err)
		}
		fraw, err := os.ReadFile(g[0])
		if err != nil {
			t.Fatal(err)
		}
		fh, _, err := host.ReadTraceFile(fraw, host.TraceForView)
		if err != nil {
			t.Fatal(err)
		}
		ho, err := optionsFromHeader(fh, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		ho.o.Branch, ho.o.BaseSeed = &host.Branch{At: ho.branch}, ho.base
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		ho.o.Ctx = ctx
		fo, err := scenario.Run(wasm, ho.seed, *ho.o)
		if err != nil {
			t.Fatal(err)
		}
		if len(fo.Result.DiskFaults) >= 5 {
			forkT, forkF, forkOut = g[0], fo.Result.DiskFaults, fo
			break
		}
	}
	if forkT == "" {
		t.Fatal("no fork of seeds 1..3 injected at least 5 disk faults")
	}
	// A fork trace whose header's fork field and args disagree: refused.
	fraw, _ := os.ReadFile(forkT)
	fh, fbody, _ := host.ReadTraceFile(fraw, host.TraceForView)
	badFork := fh
	badFork.Args = []string{"-seed", "9", "-branch", "2s", "-base", "1"}
	forkDisagreeT := writeHeaderTrace(badFork, fbody)

	rows := []struct {
		name      string
		invoke    func(t *testing.T) (int, string, string) // nil: replayCmd on args
		args      []string
		wantRC    []int
		faults    []host.InjectedFault // nil: no "disk fault" line may be printed
		wantRelax bool
		mustHave  string // a marker of what the path did (ran, or refused how)
	}{
		{name: "clean", args: []string{"-wasm", wasmPath, cleanT}, wantRC: []int{0}, faults: cleanF, mustHave: "no violations"},
		{name: "violating", args: []string{"-wasm", wasmPath, badT}, wantRC: []int{1}, faults: badF, wantRelax: true, mustHave: "the failure is reproduced"},
		{name: "inconclusive", args: []string{"-wasm", wasmPath, incT}, wantRC: []int{1}, faults: incF, mustHave: "  INCONCLUSIVE "},
		{name: "differs", args: []string{"-wasm", wasmPath, differsT}, wantRC: []int{3}, faults: cleanF, mustHave: "DIFFERS"},
		{name: "differs-host", args: []string{"-wasm", wasmPath, differsHostT}, wantRC: []int{3}, faults: cleanF, mustHave: "NOT REPRODUCED"},
		{name: "fork", args: []string{"-wasm", wasmPath, forkT}, wantRC: []int{0, 1}, faults: forkF, wantRelax: forkOut.Bad(), mustHave: "fork of seed"},
		{name: "fork-disagreement", args: []string{"-wasm", wasmPath, forkDisagreeT}, wantRC: []int{2}, mustHave: "the trace header's fork field and its args disagree"},
		{name: "refusal", args: []string{"-wasm", wasmPath, refusalT}, wantRC: []int{2}, mustHave: "refusing to replay"},
		{name: "missing-file", args: []string{"-wasm", wasmPath, missingT}, wantRC: []int{2}, mustHave: "not-there.txt"},
		{name: "headerless", args: []string{"-wasm", wasmPath, headerlessT}, wantRC: []int{2}, mustHave: "no \"# mangosim-trace-header\" header"},
		{name: "unknown-target", args: []string{"-wasm", wasmPath, unknownT}, wantRC: []int{2}, mustHave: `unknown target "kv"`},
		{name: "non-raft-target", args: []string{"-wasm", wasmPath, nonRaftT}, wantRC: []int{2}, mustHave: `the trace's target "pebble" is known but has no mangosim replay`},
		{name: "bad-args", args: []string{"-wasm", wasmPath, badArgsT}, wantRC: []int{2}, mustHave: "cannot parse the trace header's args"},
		{name: "from", args: []string{"-wasm", wasmPath, "-from", cleanT, "-at", "1s"}, wantRC: []int{0}, mustHave: "resumed at "},
		{name: "sim", args: []string{"-wasm", wasmPath, simT}, wantRC: []int{2}, mustHave: "unsupported shell syntax"},
		{name: "exec", args: []string{execT}, wantRC: []int{2}, mustHave: "pass -wasm"},
		{name: "replayFile", invoke: func(t *testing.T) (int, string, string) {
			// The nightly's path (nightly.go confirmOutcome, the MANGOSIM_REPLAY
			// exec path): replayFile, not replayCmd, and no listing.
			var so, se bytes.Buffer
			rc, _ := replayFile(cleanT, wasmPath, "", &so, &se)
			return rc, so.String(), se.String()
		}, wantRC: []int{0}, mustHave: "no violations"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			rc, so, se := 0, "", ""
			if row.invoke != nil {
				rc, so, se = row.invoke(t)
			} else {
				var o, e bytes.Buffer
				rc = replayCmd(row.args, &o, &e)
				so, se = o.String(), e.String()
			}
			okRC := false
			for _, w := range row.wantRC {
				if rc == w {
					okRC = true
				}
			}
			if !okRC {
				t.Fatalf("replay: rc=%d, want %v\n%s\n%s", rc, row.wantRC, so, se)
			}
			if !strings.Contains(so+se, row.mustHave) {
				t.Fatalf("replay output lacks %q:\n%s\n%s", row.mustHave, so, se)
			}
			if row.faults == nil {
				// A listing line is "  disk fault ..." (or "  disk faults: N
				// more"); stderr may still say "disk fault" inside a flag's
				// help text (PickFlagUsage), which is not a listing.
				for _, l := range strings.Split(so+"\n"+se, "\n") {
					if strings.HasPrefix(l, "  disk fault") {
						t.Fatalf("a path that runs no raft replay printed a disk fault line:\n%s\n%s", so, se)
					}
				}
				return
			}
			tail := checkDiskFaultTail(t, so, row.faults, row.wantRelax)
			if row.name == "inconclusive" && (len(tail) != 21 || tail[20] != fmt.Sprintf("  disk faults: %d more", len(incF)-20)) {
				t.Fatalf("capped listing: %d tail lines, last %q, want 20 fault lines and \"  disk faults: %d more\"", len(tail), tail[len(tail)-1], len(incF)-20)
			}
		})
	}
}

// A replay of a trace whose run injected no disk fault (cleanTrace: no fault
// source at all, so no injected EIO or ENOSPC) prints no "disk fault" line:
// replay outputs without disk faults, the goldens included, stay as they
// were.
func TestReplayNoDiskFaultLine(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	p := cleanTrace(t, wasm)
	var so, se bytes.Buffer
	if rc := replayCmd([]string{"-wasm", wasmPath, p}, &so, &se); rc != 0 {
		t.Fatalf("clean replay: rc=%d\n%s\n%s", rc, so.String(), se.String())
	}
	if strings.Contains(so.String(), "disk fault") || strings.Contains(se.String(), "disk fault") {
		t.Fatalf("clean replay printed a disk fault line:\n%s\n%s", so.String(), se.String())
	}
}
