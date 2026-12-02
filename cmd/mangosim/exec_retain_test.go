package main

import (
	"io"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"weak"

	"go.escoza.com/mangosim/host"
)

// TestExecRunsReleased: the records runTests returns hold no run's host
// state, the faults-off baseline re-runs' included. A user run on
// golang.org/x/time/rate (37 tests) peaked at 1.58 GB RSS for 3 seeds and
// was killed at 20: each execRecord kept its *host.Result, whose Disks'
// Clock (a method value on the run's *host.Sim) kept that run's decoded
// wasm module, larger than the binary, alive until the report. The check is
// structural, not a heap measurement (the live heap moves by a decoded
// module between iterations of one process): execRunHook hands weak
// pointers to every run's *host.Result — a faulted run's and, when one is
// made, its faults-off baseline's — and once runTests has returned — its
// records still alive — collections must have cleared them all: nothing
// runTests keeps may reach a run's host state. Both host paths: a pooled
// runtime (host.CanFast) and a runtime per run, which the x/time/rate
// binary took and where every retained Sim is a distinct one.
func TestExecRunsReleased(t *testing.T) {
	wasm := buildTestWasm(t, "testdata/exec/retain")
	t.Chdir(filepath.Join(testWd, "testdata/exec/retain"))
	for _, fast := range []bool{false, true} {
		name := map[bool]string{false: "runtime-per-run", true: "pooled"}[fast]
		t.Run(name, func(t *testing.T) { execRunsReleased(t, wasm, fast) })
		t.Run(name+"-faults", func(t *testing.T) { execRunsReleasedFaulted(t, wasm, fast) })
	}
}

// execRunsReleased is the faults-off case: TestOK always passes, no run is
// re-run, so every run is a stable pass that writes no trace.
func execRunsReleased(t *testing.T, wasm string, fast bool) {
	const runs = 8
	env := map[string]string{"MANGOSIM_SEEDS": "1:8", "MANGOSIM_J": "1", "MANGOSIM_OUT": t.TempDir()}
	x, err := execPrepare([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s", "-test.run=^TestOK$"}, func(k string) string { return env[k] }, &heldWarn{w: io.Discard}, host.DefaultCompiler())
	if err != nil {
		t.Fatal(err)
	}
	if fast && !x.fast {
		t.Fatal("DefaultCompiler().CanFast is false for the fixture: the pooled path is not tested")
	}
	x.fast = fast
	tests, err := x.listTests(io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(tests) != 1 {
		t.Fatalf("tests = %q, want [TestOK]", tests)
	}
	// Every run's *host.Result goes to a weak pointer (runOne calls the
	// hook once a run, from its worker), so the check below sees exactly
	// what runTests and its records keep reachable.
	var mu sync.Mutex
	var weaks []weak.Pointer[host.Result]
	hooked := 0
	execRunHook = func(r *host.Result) {
		mu.Lock()
		defer mu.Unlock()
		hooked++
		if r != nil {
			weaks = append(weaks, weak.Make(r))
		}
	}
	t.Cleanup(func() { execRunHook = nil })
	recs, err := x.runTests(tests)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if hooked != runs {
		t.Fatalf("execRunHook ran %d times in the measured pass, want %d: the hook never saw the runs this check is about", hooked, runs)
	}
	if len(weaks) != runs {
		t.Fatalf("%d non-nil Results hooked, want %d", len(weaks), runs)
	}
	if len(recs[0]) != runs {
		t.Fatalf("%d records, want %d", len(recs[0]), runs)
	}
	for _, r := range recs[0] {
		if r.Class != clsPass {
			t.Fatalf("seed %d: class %s (%s), want pass", r.Seed, r.Class, r.Reason)
		}
	}
	for i := 0; i < 3; i++ {
		runtime.GC()
	}
	held := 0
	for _, w := range weaks {
		if w.Value() != nil {
			held++
		}
	}
	if held > 0 {
		t.Errorf("%d of %d runs' *host.Result still reachable after runTests returned: a record keeps its run's host state", held, len(weaks))
	}
	runtime.KeepAlive(recs)
}

// execRunsReleasedFaulted is the faults-on case: MANGOSIM_FAULTS_MIN=1 forces
// a fault (EIO or ENOSPC) on the first fault-eligible disk op of every
// armed run that does one, and TestWriteSync fatals on any disk error, so
// each of its seeds fails under faults and runOne re-runs each one with
// faults off (attribute). Those baselines pass, so every record is
// fault-fail on a pass baseline — and the hook must have seen them too:
// hooked is the runs (one per seed) plus one baseline per record, 8 + 8 =
// 16. Nothing runTests keeps may reach any of them.
func execRunsReleasedFaulted(t *testing.T, wasm string, fast bool) {
	const runs = 8
	env := map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULTS_MIN": "1", "MANGOSIM_SEEDS": "1:8", "MANGOSIM_J": "1", "MANGOSIM_OUT": t.TempDir()}
	x, err := execPrepare([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s", "-test.run=^TestWriteSync$"}, func(k string) string { return env[k] }, &heldWarn{w: io.Discard}, host.DefaultCompiler())
	if err != nil {
		t.Fatal(err)
	}
	if fast && !x.fast {
		t.Fatal("DefaultCompiler().CanFast is false for the fixture: the pooled path is not tested")
	}
	x.fast = fast
	tests, err := x.listTests(io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(tests) != 1 {
		t.Fatalf("tests = %q, want [TestWriteSync]", tests)
	}
	// Same hook as the faults-off case: one weak pointer per run, the
	// faulted run's and its baseline re-run's alike.
	var mu sync.Mutex
	var weaks []weak.Pointer[host.Result]
	hooked := 0
	execRunHook = func(r *host.Result) {
		mu.Lock()
		defer mu.Unlock()
		hooked++
		if r != nil {
			weaks = append(weaks, weak.Make(r))
		}
	}
	t.Cleanup(func() { execRunHook = nil })
	recs, err := x.runTests(tests)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(recs[0]) != runs {
		t.Fatalf("%d records, want %d", len(recs[0]), runs)
	}
	baselines := 0
	for _, r := range recs[0] {
		if r.Class != clsFaultFail || r.Baseline != clsPass {
			t.Fatalf("seed %d: class %s (baseline %q, %s), want fault-fail on a pass baseline", r.Seed, r.Class, r.Baseline, r.Reason)
		}
		baselines++
	}
	if hooked != runs+baselines {
		t.Fatalf("execRunHook ran %d times, want %d (%d faulted + %d baseline re-runs): the hook never saw the baseline re-runs", hooked, runs+baselines, runs, baselines)
	}
	if len(weaks) != runs+baselines {
		t.Fatalf("%d non-nil Results hooked, want %d", len(weaks), runs+baselines)
	}
	for i := 0; i < 3; i++ {
		runtime.GC()
	}
	held := 0
	for _, w := range weaks {
		if w.Value() != nil {
			held++
		}
	}
	if held > 0 {
		t.Errorf("%d of %d runs' *host.Result still reachable after runTests returned (faulted and baseline alike): a record keeps its run's host state", held, len(weaks))
	}
	runtime.KeepAlive(recs)
}
