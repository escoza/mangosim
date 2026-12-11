package main

// Tests for a test that hangs only under an injected fault: attribute decides
// it against its faults-off baseline (fault-fail), while a wall timeout (load
// dependent) and a hang with no fault stay `timeout` and run no baseline.
//
// The hanging tests live in their own fixture package (testdata/exec/hang),
// never in testdata/exec/faults: an always-hanging test or a wall spin there
// moves the shared fixture's pinned trace hashes and goldens and makes its
// whole-binary runs time out. TestExecFaultsUnsetUnchanged, TestGoldenCLI and
// TestExecReplayLineHeaderKeys read that shared fixture and stay unchanged.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"go.escoza.com/mangosim/host"
)

// hangDir is the hang fixture package, kept out of the shared faults fixture
// so the latter stays byte-identical to main (see the package comment).
const hangDir = "testdata/exec/hang"

// TestBaselineWanted: the gate's err == nil arm. A stopped run has no
// host.Result, so a wall timeout's class never reaches the baseline block;
// this pins the rule itself: only a virtual-time timeout (runErr == nil)
// under faults or a plan is decided by a faults-off baseline.
func TestBaselineWanted(t *testing.T) {
	stopped := errors.New("host: run stopped before it finished")
	for _, c := range []struct {
		name  string
		class string
		err   error
		fault int
		plan  bool
		want  bool
	}{
		{"fail under faults", clsFail, nil, 1, false, true},
		{"virtual timeout under faults", clsTimeout, nil, 1, false, true},
		{"wall timeout under faults", clsTimeout, stopped, 1, false, false},
		{"virtual timeout with no fault", clsTimeout, nil, 0, false, false},
		{"fail under a plan", clsFail, nil, 0, true, true},
		{"virtual timeout under a plan", clsTimeout, nil, 0, true, true},
		{"pass under faults", clsPass, nil, 1, false, false},
		{"watchdog under faults", clsWatchdog, stopped, 1, false, false},
	} {
		if got := baselineWanted(c.class, c.err, c.fault, c.plan); got != c.want {
			t.Errorf("%s: baselineWanted(%s, err=%v, faults=%d, plan=%v) = %v, want %v",
				c.name, c.class, c.err, c.fault, c.plan, got, c.want)
		}
	}
}

// TestExecHangBaselineGate is the runOne gate: a faulted virtual-time timeout
// gets one faults-off baseline (execRunHook counts two runs) and the record
// is fault-fail; a faulted wall timeout and a virtual timeout with no fault
// and no plan run no baseline (one run) and stay timeout.
func TestExecHangBaselineGate(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, hangDir))
	for _, c := range []struct {
		name, test, run, class, reason, baseline string
		env                                      map[string]string
		runs                                     int64
		faulted                                  bool
	}{
		{
			name: "virtual timeout under a fault", test: "TestHangOnReadError",
			run:  "-test.run=^TestHangOnReadError$",
			env:  map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULTS_MIN": "1", "MANGOSIM_SEEDS": "1:1", "MANGOSIM_J": "1"},
			runs: 2, faulted: true, class: clsFaultFail, baseline: clsPass,
			reason: "hangs under faults (1 disk-eio injected): -test.timeout fired in virtual time; passes with faults off at this seed",
		},
		{
			// A stopped run has no host.Result, so its record cannot carry
			// the fault count; the fault was still injected by the test's own
			// write before the wall limit. The predicate test decides the
			// err == nil arm.
			name: "wall timeout under a fault", test: "TestWallSpinAfterFault",
			run:  "-test.run=^TestWallSpinAfterFault$",
			env:  map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULTS_MIN": "1", "MANGOSIM_SEEDS": "1:1", "MANGOSIM_TIMEOUT": "3s", "MANGOSIM_J": "1"},
			runs: 1, class: clsTimeout,
			reason: "wall timeout 3s (MANGOSIM_TIMEOUT): the guest did not finish",
		},
		{
			name: "virtual timeout with no fault", test: "TestHangAlways",
			run:  "-test.run=^TestHangAlways$",
			env:  map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_J": "1"},
			runs: 1, class: clsTimeout, reason: "-test.timeout fired in virtual time",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			var hooked atomic.Int64
			execRunHook = func(*host.Result) { hooked.Add(1) }
			t.Cleanup(func() { execRunHook = nil })
			rc, out, rep := runExec(t, hangDir, wasm, c.env, c.run)
			if n := hooked.Load(); n != c.runs {
				t.Errorf("execRunHook ran %d times, want %d (the baseline re-run is %s)\n%s", n, c.runs, map[bool]string{true: "made", false: "not made"}[c.runs == 2], out)
			}
			tt := testByName(rep, c.test)
			if tt == nil || len(tt.Seeds) != 1 {
				t.Fatalf("no single record for %s: %+v\n%s", c.test, tt, out)
			}
			rec := tt.Seeds[0]
			if rec.Class != c.class || rec.Reason != c.reason || rec.Baseline != c.baseline || rec.Tag != "" {
				t.Errorf("record %+v; want class %q reason %q baseline %q tag \"\"", rec, c.class, c.reason, c.baseline)
			}
			if c.faulted && rec.FaultsInjected == 0 {
				t.Errorf("record injected no fault: %+v", rec)
			}
			if rc != 1 {
				t.Errorf("exit %d, want 1\n%s", rc, out)
			}
		})
	}
}

// TestExecFaultHangUserPath is the user's path, eval "$(mangosim env)" then go
// test -exec 'mangosim exec': a test that blocks on a channel when a disk read
// returns an error. Under MANGOSIM_FAULTS=disk with MANGOSIM_FAULTS_MIN=1 the
// read is faulted, the test hangs to its virtual -test.timeout, and its
// record is fault-fail (the faults-off baseline passes); with faults off it
// is stable-pass.
func TestExecFaultHangUserPath(t *testing.T) {
	if testing.Short() {
		t.Skip("builds mangosim and runs go test -exec twice")
	}
	dir := filepath.Join(testWd, hangDir)
	t.Setenv("XDG_CACHE_HOME", t.TempDir()) // mangosim env's overlay cache, not the user's
	bin := buildMangosim(t)
	rc, envOut, se := runEnv(t, dir)
	if rc != 0 {
		t.Fatalf("mangosim env: exit %d\n%s", rc, se)
	}
	run := func(env map[string]string, args ...string) (bool, *execReport) {
		t.Helper()
		out := t.TempDir()
		for k, v := range env {
			t.Setenv(k, v)
		}
		output, ok := evalGoTest(t, dir, envOut, bin, out, args...)
		b, err := os.ReadFile(filepath.Join(execPkgOut(t, out, hangDir), "report.json"))
		if err != nil {
			t.Fatalf("report.json: %v\ngo test output:\n%s", err, output)
		}
		var rep execReport
		if err := json.Unmarshal(b, &rep); err != nil {
			t.Fatal(err)
		}
		return ok, &rep
	}
	faulted := map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULTS_MIN": "1"}
	ok, rep := run(faulted, "-run", "^TestHangOnReadError$", ".")
	if tt := testByName(rep, "TestHangOnReadError"); tt != nil {
		t.Logf("faulted: rollup %s, seeds %+v", tt.Rollup, tt.Seeds)
	}
	if ok || rep.Exit != 1 {
		t.Errorf("faulted: go test ok=%v, report exit %d; want a failure (exit 1)\n%+v", ok, rep.Exit, rep)
	}
	tt := testByName(rep, "TestHangOnReadError")
	if tt == nil || tt.Rollup != rollFaultFail {
		t.Fatalf("faulted: want fault-fail, got %+v", tt)
	}
	rec := firstSeed(tt, clsFaultFail)
	if rec == nil || !strings.HasPrefix(rec.Reason, "hangs under faults") || !strings.Contains(rec.Reason, "-test.timeout fired in virtual time") || rec.Baseline != clsPass || rec.Tag != "" {
		t.Errorf("faulted: seed record %+v, want a hang attributed to the fault", rec)
	}
	clean := map[string]string{"MANGOSIM_FAULTS": "", "MANGOSIM_FAULTS_MIN": ""}
	ok, rep = run(clean, "-run", "^TestHangOnReadError$", ".")
	if !ok || rep.Exit != 0 {
		t.Errorf("faults off: go test ok=%v, report exit %d; want a pass (exit 0)\n%+v", ok, rep.Exit, rep)
	}
	if tt := testByName(rep, "TestHangOnReadError"); tt == nil || tt.Rollup != rollStablePass {
		t.Errorf("faults off: want stable-pass, got %+v", tt)
	}
}
