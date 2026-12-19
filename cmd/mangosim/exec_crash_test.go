package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/trace"
)

// crashstoreDir is the crash helper's example, the fixture of these tests:
// MANGOSIM_DEMO_BUG=1 tests its store without fsync.
const crashstoreDir = "../../examples/crashstore"

// crashHelperDir is the fixture of a recover that always fails and of an
// overlapping scope.
const crashHelperDir = "testdata/exec/crashhelper"

const crashRun = "-test.run=^TestStoreSurvivesPowerLoss$"

// crashPoints is the crash-point events of plan file f.
func crashPoints(t *testing.T, f string) (*host.Plan, []host.FaultEvent) {
	t.Helper()
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(b)
	if err != nil {
		t.Fatal(err)
	}
	var cps []host.FaultEvent
	for _, e := range p.Faults {
		if e.Kind == host.FCrashPoint {
			cps = append(cps, e)
		}
	}
	return p, cps
}

// TestExecCrashRecover (crash-helper PR 3's failing-on-old test): under
// mangosim exec with no fault profile, the buggy store
// (MANGOSIM_DEMO_BUG=1, which reaches the guest) is fault-fail: a run
// crashes at a seeded crash-point, its faults-off baseline passes, its
// faults.json holds the point under profile none, the summary names the
// helper and the op, `mangosim replay` reproduces the trace, and the plan
// replay (MANGOSIM_PLAN, its line repeating MANGOSIM_DEMO_BUG) fails the same
// way under CrashPlan, recorded in its header. The fixed store is
// stable-pass on the same seeds. Before PR 3 every exec run was CrashOff,
// so the buggy store was stable-pass.
func TestExecCrashRecover(t *testing.T) {
	wasm := buildTestWasm(t, crashstoreDir)
	rc, out, rep := runExec(t, crashstoreDir, wasm, map[string]string{"MANGOSIM_DEMO_BUG": "1", "MANGOSIM_SEEDS": "1:8", "MANGOSIM_J": "4"}, crashRun)
	tt := testByName(rep, "TestStoreSurvivesPowerLoss")
	if rc != 1 || tt == nil || tt.Rollup != rollFaultFail {
		t.Fatalf("buggy store: exit %d, %+v, want exit 1 and fault-fail\n%s", rc, tt, out)
	}
	rec := firstSeed(tt, clsFaultFail)
	if rec.Baseline != clsPass || rec.FaultKinds != "1 "+host.FCrashPoint || rec.FaultPlan == "" {
		t.Fatalf("seed %d: %+v, want baseline pass, one crash-point and a plan file", rec.Seed, rec)
	}
	p, cps := crashPoints(t, rec.FaultPlan)
	if len(cps) != 1 || len(p.Faults) != 1 || !slices.Contains(p.Args, "MANGOSIM_FAULTS=none") || cps[0].Op < 1 {
		t.Fatalf("faults.json: %+v, want the one crash-point under MANGOSIM_FAULTS=none", p)
	}
	for _, want := range []string{"(faults none + crash helper)", "1 crash-point; crash-point: power loss after disk op ", "plan replay: ", "MANGOSIM_DEMO_BUG=1 ",
		"faults: 0 of 1 tests had no fault injected"} {
		if !strings.Contains(out, want) {
			t.Errorf("summary lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "shrink: mangosim shrink -exec") {
		t.Errorf("a shrink line under profile none for a one-point plan:\n%s", out)
	}
	h, _, err := host.ReadTraceFile([]byte(mustRead(t, rec.Trace)), host.TraceForRerun)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := h.Exec["crash"]; ok || h.Plan != nil || !slices.Contains(h.Env, "MANGOSIM_DEMO_BUG=1") {
		t.Errorf("seeded trace header: crash %q, plan %v, env %v; want no crash key, no plan, the demo switch", h.Exec["crash"], h.Plan, h.Env)
	}
	// Replay from the trace: identical, the failure reproduced.
	var so, se bytes.Buffer
	if rc, _ := replayFile(rec.Trace, "", "", &so, &se); rc != 1 || !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
		t.Errorf("mangosim replay %s: rc %d\n%s%s", rec.Trace, rc, so.String(), se.String())
	}
	// The plan replay: the one crash-point, fault-fail again, and the
	// header records the plan mode.
	prc, pout, prep := runExec(t, crashstoreDir, wasm, map[string]string{"MANGOSIM_DEMO_BUG": "1", "MANGOSIM_PLAN": rec.FaultPlan}, crashRun)
	pt := testByName(prep, "TestStoreSurvivesPowerLoss")
	if prc != 1 || pt == nil || len(pt.Seeds) != 1 || pt.Seeds[0].Class != clsFaultFail || pt.Seeds[0].FaultKinds != "1 "+host.FCrashPoint {
		t.Fatalf("plan replay: exit %d, %+v\n%s", prc, pt, pout)
	}
	ph, _, err := host.ReadTraceFile([]byte(mustRead(t, pt.Seeds[0].Trace)), host.TraceForRerun)
	if err != nil {
		t.Fatal(err)
	}
	if ph.Exec["crash"] != host.CrashPlan.String() {
		t.Errorf("plan replay header crash = %q, want %q", ph.Exec["crash"], host.CrashPlan)
	}
	if _, pcps := crashPoints(t, pt.Seeds[0].FaultPlan); len(pcps) != 1 || pcps[0].Op != cps[0].Op {
		t.Errorf("plan replay crashed at %+v, want op %d", pcps, cps[0].Op)
	}
	// The fixed store on the same seeds.
	frc, fout, frep := runExec(t, crashstoreDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:8", "MANGOSIM_J": "4"}, crashRun)
	if ft := testByName(frep, "TestStoreSurvivesPowerLoss"); frc != 0 || ft == nil || ft.Rollup != rollStablePass {
		t.Errorf("fixed store: exit %d, %+v, want 0 and stable-pass\n%s", frc, ft, fout)
	}
}

// TestExecCrashBaselineOff: every test run of the buggy store opens its
// scope under CrashSeeded, and every faults-off baseline runs CrashOff (no
// scope is armed, so its trace has no "crash scope: armed" line): one
// baseline per fault-fail seed.
func TestExecCrashBaselineOff(t *testing.T) {
	wasm := buildTestWasm(t, crashstoreDir)
	var mu sync.Mutex
	var seeded, off int
	execRunHook = func(r *host.Result) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r == nil:
		case bytes.Contains(r.Trace, []byte("crash scope: armed")) && bytes.Contains(r.Trace, []byte("mode=seeded")):
			seeded++
		case !bytes.Contains(r.Trace, []byte("crash scope: ")):
			off++
		}
	}
	t.Cleanup(func() { execRunHook = nil })
	rc, out, rep := runExec(t, crashstoreDir, wasm, map[string]string{"MANGOSIM_DEMO_BUG": "1", "MANGOSIM_SEEDS": "1:6", "MANGOSIM_TIMEOUT_PREEMPT": "1", "MANGOSIM_J": "2"}, crashRun)
	tt := testByName(rep, "TestStoreSurvivesPowerLoss")
	if rc != 1 || tt == nil {
		t.Fatalf("exit %d, %+v\n%s", rc, tt, out)
	}
	ff := 0
	for _, s := range tt.Seeds {
		if s.Class == clsFaultFail {
			ff++
		}
	}
	if seeded != 6 || off != ff || ff == 0 {
		t.Errorf("%d seeded runs, %d crash-off runs, %d fault-fail seeds; want 6 seeded and one crash-off baseline per fault-fail seed", seeded, off, ff)
	}
}

// TestExecCrashBrokenAssertionIsFail: a recover that fails with and
// without the crash is fail, not fault-fail ("fails with faults off too").
func TestExecCrashBrokenAssertionIsFail(t *testing.T) {
	wasm := buildTestWasm(t, crashHelperDir)
	rc, out, rep := runExec(t, crashHelperDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:3"}, "-test.run=^TestRecoverAlwaysFails$")
	tt := testByName(rep, "TestRecoverAlwaysFails")
	if rc != 1 || tt == nil || tt.Rollup != rollStableFail {
		t.Fatalf("exit %d, %+v, want stable-fail\n%s", rc, tt, out)
	}
	for _, s := range tt.Seeds {
		if s.Class != clsFail || s.Baseline != clsFail || s.FaultKinds != "1 "+host.FCrashPoint || !strings.HasPrefix(s.Reason, "fails with faults off too") {
			t.Errorf("seed %d: %+v, want fail with a failing baseline after one crash-point", s.Seed, s)
		}
	}
}

// TestExecCrashOverlap (#1861 review W1): a CrashRecover inside another's
// write is refused by the real host (EBUSY), and the helper fails the test
// naming the cause; a helper that dropped the refusal would let the inner
// call end the outer scope and pass.
func TestExecCrashOverlap(t *testing.T) {
	wasm := buildTestWasm(t, crashHelperDir)
	rc, out, rep := runExec(t, crashHelperDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:2"}, "-test.run=^TestNestedScope$", "-test.v")
	tt := testByName(rep, "TestNestedScope")
	if rc != 1 || tt == nil || tt.Rollup == rollStablePass {
		t.Fatalf("exit %d, %+v, want a failure\n%s", rc, tt, out)
	}
	if !strings.Contains(out, "another CrashRecover is running (EBUSY)") {
		t.Errorf("the failure does not name the refusal:\n%s", out)
	}
	tr := mustRead(t, firstSeed(tt, tt.Seeds[0].Class).Trace)
	if !strings.Contains(tr, "crash scope: refused dir=") || !strings.Contains(tr, "a scope is open (EBUSY)") {
		t.Errorf("trace has no refusal line")
	}
}

// TestExecCrashShrink: under the disk profile, mangosim shrink -exec of a
// buggy-store failure that lost an acked key keeps the crash-point (the
// failure needs it) and ends with a plan of that one event, which replays
// to the same failure.
func TestExecCrashShrink(t *testing.T) {
	wasm := buildTestWasm(t, crashstoreDir)
	_, out, rep := runExec(t, crashstoreDir, wasm, map[string]string{"MANGOSIM_DEMO_BUG": "1", "MANGOSIM_FAULTS": "disk", "MANGOSIM_SEEDS": "1:12", "MANGOSIM_J": "4"}, crashRun)
	tt := testByName(rep, "TestStoreSurvivesPowerLoss")
	if tt == nil {
		t.Fatalf("no record\n%s", out)
	}
	var rec *execRecord
	for i := range tt.Seeds {
		s := &tt.Seeds[i]
		if s.Class != clsFaultFail || !strings.Contains(s.FaultKinds, host.FCrashPoint) || !strings.Contains(mustRead(t, s.Trace), "lost acked key") {
			continue
		}
		if rec == nil || s.FaultsInjected > rec.FaultsInjected {
			rec = s
		}
	}
	if rec == nil {
		t.Fatalf("no fault-fail seed that lost an acked key after a crash-point\n%s", out)
	}
	shrunk := filepath.Join(t.TempDir(), "shrunk.json")
	var so, se bytes.Buffer
	if rc := shrinkCmd([]string{"-exec", rec.Trace, "-o", shrunk, "-budget", "40", "-q"}, &so, &se); rc != 0 {
		t.Fatalf("mangosim shrink -exec: rc %d\n%s%s", rc, so.String(), se.String())
	}
	p, cps := crashPoints(t, shrunk)
	if len(p.Faults) != 1 || len(cps) != 1 {
		t.Fatalf("shrunk plan of seed %d (%s): %+v, want the one crash-point\n%s", rec.Seed, rec.FaultKinds, p.Faults, so.String())
	}
	rc, pout, prep := runExec(t, crashstoreDir, wasm, map[string]string{"MANGOSIM_DEMO_BUG": "1", "MANGOSIM_PLAN": shrunk}, crashRun)
	if pt := testByName(prep, "TestStoreSurvivesPowerLoss"); rc != 1 || pt == nil || pt.Seeds[0].Class != clsFaultFail {
		t.Errorf("shrunk plan replay: exit %d, %+v\n%s", rc, pt, pout)
	}
}

// TestExecCrashModeTable is the mode table of the crash helper under exec
// (execCrashMode, headerCrashMode, replayRun, execHostConfig): a test run
// is CrashSeeded, CrashPlan under MANGOSIM_PLAN; a replay runs the
// recorded mode with the header's plan, whether or not it has one (absent =
// seeded; an unknown name is refused, and runs nothing); the spec's mode is
// the config's, and an unset mode panics. A shrink run is CrashPlan
// (TestExecCrashShrink, TestExecCrashShrinkNone).
func TestExecCrashModeTable(t *testing.T) {
	if m := execCrashMode(&execOpts{}); m != host.CrashSeeded {
		t.Errorf("no plan: %v, want seeded", m)
	}
	if m := execCrashMode(&execOpts{fullPlan: &host.Plan{}}); m != host.CrashPlan {
		t.Errorf("MANGOSIM_PLAN: %v, want plan", m)
	}
	for _, c := range []struct {
		exec map[string]string
		want host.CrashMode
		err  bool
	}{
		{nil, host.CrashSeeded, false},
		{map[string]string{"crash": "off"}, host.CrashOff, false},
		{map[string]string{"crash": "seeded"}, host.CrashSeeded, false},
		{map[string]string{"crash": "plan"}, host.CrashPlan, false},
		{map[string]string{"crash": ""}, host.CrashUnset, true},
		{map[string]string{"crash": "unset"}, host.CrashUnset, true},
		{map[string]string{"crash": "Off"}, host.CrashUnset, true},
	} {
		m, err := headerCrashMode(host.Header{Exec: c.exec})
		if m != c.want || (err != nil) != c.err {
			t.Errorf("headerCrashMode(%v) = %v, %v; want %v, error %v", c.exec, m, err, c.want, c.err)
		}
	}
	// A replay runs the header's own plan in the header's own mode, plan
	// or no plan (#1868 review 1: a run under a fault profile records a
	// plan and ran CrashSeeded); a bad mode runs nothing and is exit 2.
	plan := &host.Plan{}
	for _, c := range []struct {
		exec map[string]string
		plan *host.Plan
		want host.CrashMode
	}{
		{nil, nil, host.CrashSeeded},
		{nil, plan, host.CrashSeeded},
		{map[string]string{"crash": "off"}, nil, host.CrashOff},
		{map[string]string{"crash": "off"}, plan, host.CrashOff},
		{map[string]string{"crash": "seeded"}, plan, host.CrashSeeded},
		{map[string]string{"crash": "plan"}, plan, host.CrashPlan},
		{map[string]string{"crash": "bogus"}, plan, host.CrashUnset},
	} {
		got, ran := host.CrashUnset, false
		var gotPlan *host.Plan
		run := func(_ context.Context, m host.CrashMode, p *host.Plan) (*host.Result, outcome) {
			got, gotPlan, ran = m, p, true
			return nil, outcome{Class: clsFail}
		}
		var so bytes.Buffer
		rc, _ := replayRun(host.Header{Target: "exec:T", Exec: c.exec, Plan: c.plan}, nil, "", "", run, &so)
		if c.want == host.CrashUnset {
			if ran || rc != 2 || !strings.Contains(so.String(), "bad exec header") {
				t.Errorf("replayRun, header %v: ran %v, rc %d, %q; want no run, exit 2", c.exec, ran, rc, so.String())
			}
			continue
		}
		if !ran || got != c.want || gotPlan != c.plan {
			t.Errorf("replayRun, header %v, plan %v: ran %v in mode %v with plan %v; want mode %v with the header's plan", c.exec, c.plan != nil, ran, got, gotPlan, c.want)
		}
	}
	for _, rec := range []host.CrashMode{host.CrashOff, host.CrashSeeded, host.CrashPlan} {
		cfg := execHostConfig(context.Background(), host.DefaultCompiler(), false, execHostSpec{crash: rec}, 1, nil, "", nil, nil, nil, nil)
		if cfg.Crash != rec {
			t.Errorf("execHostConfig carried %v, want %v", cfg.Crash, rec)
		}
		if c := (&execPlan{o: &execOpts{}, comp: host.DefaultCompiler()}).hostConfig(context.Background(), rec, 1, nil, nil, nil); c.Crash != rec {
			t.Errorf("execPlan.hostConfig carried %v, want %v", c.Crash, rec)
		}
	}
	defer func() {
		if r := recover(); r == nil || !errors.Is(r.(error), errNoCrashMode) {
			t.Errorf("execHostConfig with no crash mode: recover() = %v, want errNoCrashMode", r)
		}
	}()
	execHostConfig(context.Background(), host.DefaultCompiler(), false, execHostSpec{}, 1, nil, "", nil, nil, nil, nil)
}

// TestCrashNote: the seed line's text of a run's crash-points, the op from
// the injected event and the count from its trace line; "" with none.
func TestCrashNote(t *testing.T) {
	tr := []byte("0s n0 crash scope: armed dir=/tmp/x mode=seeded\n1ms n0 crash scope: power loss after disk op 3 of 9\n")
	cp := func(op int) host.FaultEvent { return host.FaultEvent{Kind: host.FCrashPoint, Op: op} }
	for _, c := range []struct {
		faults []host.FaultEvent
		trace  []byte
		want   string
	}{
		{nil, tr, ""},
		{[]host.FaultEvent{{Kind: host.FDiskEIO, Op: 3}}, tr, ""},
		{[]host.FaultEvent{cp(3)}, tr, "power loss after disk op 3 of 9"},
		{[]host.FaultEvent{cp(3)}, nil, "power loss after disk op 3"},
		{[]host.FaultEvent{cp(4)}, tr, "power loss after disk op 4"},
		{[]host.FaultEvent{{Kind: host.FDiskEIO}, cp(3), cp(12)}, append(tr, "2ms n0 crash scope: power loss after disk op 12 of 20\n"...), "power loss after disk op 3 of 9, power loss after disk op 12 of 20"},
	} {
		if got := crashNote(&host.Result{OpFaults: c.faults, Trace: c.trace}); got != c.want {
			t.Errorf("crashNote(%v) = %q, want %q", c.faults, got, c.want)
		}
	}
}

// TestReplayEnvPrefixGuestEnv: a plan replay line repeats the recorded
// value of each execGuestEnv variable, and no other variable of the
// recorded environment. The header records no disk model, so the line's
// other assignments are the knobs whose default is on (execReplayDefaultOn:
// the step and the two disk-call latencies; each absent: the recorded off,
// named 0s because the default is on) and the posix profile its replay runs.
func TestReplayEnvPrefixGuestEnv(t *testing.T) {
	h := host.Header{Env: []string{"PWD=/p", "TMPDIR=/tmp", "MANGOSIM_DEMO_BUG=1"}}
	if got := replayEnvPrefix(h, nil); got != " MANGOSIM_CLOCK_STEP=0s MANGOSIM_WRITE_LAT=0s MANGOSIM_OP_LAT=0s MANGOSIM_FS=posix MANGOSIM_DEMO_BUG=1" {
		t.Errorf("replayEnvPrefix = %q", got)
	}
	if got := replayEnvPrefix(host.Header{Env: []string{"PWD=/p", "TMPDIR=/tmp"}}, nil); got != " MANGOSIM_CLOCK_STEP=0s MANGOSIM_WRITE_LAT=0s MANGOSIM_OP_LAT=0s MANGOSIM_FS=posix" {
		t.Errorf("replayEnvPrefix without the switch = %q", got)
	}
}

// TestExecCrashShrinkDropsUnneededPoint (bug hunt #2): a recover that fails
// whether or not the power loss happened (whose recover is not a t.Helper)
// does not need its crash-point, so mangosim shrink -exec reaches 0 faults,
// both for a multi-candidate write (TestRecoverAlwaysFails) and for a
// one-candidate write (TestRecoverAlwaysFailsOneOp, pinning the
// c.ops > c.first boundary). Dropping the point makes crash_end return 0
// (noCrashPlan) and the helper stays silent, so failKey matches the seeded
// run.
func TestExecCrashShrinkDropsUnneededPoint(t *testing.T) {
	wasm := buildTestWasm(t, crashHelperDir)
	cases := []struct {
		name      string // guest test name in testdata/exec/crashhelper
		wantTrace string // optional substring the seeded trace must contain
	}{
		{"TestRecoverAlwaysFails", ""},
		{"TestRecoverAlwaysFailsOneOp", "crash scope: power loss after disk op 1 of 1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rc, out, rep := runExec(t, crashHelperDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1"}, "-test.run=^"+tc.name+"$")
			tt := testByName(rep, tc.name)
			if rc != 1 || tt == nil || len(tt.Seeds) != 1 || !strings.Contains(tt.Seeds[0].FaultKinds, host.FCrashPoint) {
				t.Fatalf("exit %d, %+v, want one failing seed with a crash-point\n%s", rc, tt, out)
			}
			if tc.wantTrace != "" {
				tr := mustRead(t, tt.Seeds[0].Trace)
				if !strings.Contains(tr, tc.wantTrace) {
					t.Fatalf("seeded trace lacks %q:\n%s", tc.wantTrace, tr)
				}
			}
			var so, se bytes.Buffer
			if rc := shrinkCmd([]string{"-exec", tt.Seeds[0].Trace, "-o", filepath.Join(t.TempDir(), "s.json"), "-budget", "12", "-q"}, &so, &se); rc != 0 {
				t.Fatalf("shrink -exec: rc %d\n%s%s", rc, so.String(), se.String())
			}
			if !strings.Contains(so.String(), " -> 0 faults in ") {
				t.Errorf("shrink kept the crash-point of a failure that does not need it:\n%s", so.String())
			}
		})
	}
}

// TestExecCrashTwoScopes (bug hunt #3a, #3b, #3c): a test with two
// CrashRecover calls has two crash-points in its faults.json under profile
// none. (a) The summary prints the shrink line when the plan holds more
// than one event. (b) Plan replay reproduces. (c) A seed where only one
// scope lost its key shrinks to the one crash-point that seed needs.
func TestExecCrashTwoScopes(t *testing.T) {
	wasm := buildTestWasm(t, crashHelperDir)
	rc, out, rep := runExec(t, crashHelperDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:16", "MANGOSIM_J": "4"}, "-test.run=^TestTwoScopes$")
	tt := testByName(rep, "TestTwoScopes")
	if rc != 1 || tt == nil || tt.Rollup != rollFaultFail {
		t.Fatalf("exit %d, %+v, want fault-fail\n%s", rc, tt, out)
	}
	var one *execRecord
	for i := range tt.Seeds {
		s := &tt.Seeds[i]
		if s.Class != clsFaultFail {
			continue
		}
		if _, cps := crashPoints(t, s.FaultPlan); len(cps) != 2 {
			t.Errorf("seed %d: %d crash-points in %s, want 2", s.Seed, len(cps), s.FaultPlan)
		}
		if one == nil && strings.Count(mustRead(t, s.Trace), "lost acked key") == 1 {
			one = s
		}
	}
	if !strings.Contains(out, "shrink: mangosim shrink -exec") {
		t.Errorf("(a) no shrink line for a plan of two crash-points:\n%s", out)
	}
	if one == nil {
		t.Fatalf("no fault-fail seed lost exactly one key\n%s", out)
	}
	prc, pout, prep := runExec(t, crashHelperDir, wasm, map[string]string{"MANGOSIM_PLAN": one.FaultPlan}, "-test.run=^TestTwoScopes$")
	if pt := testByName(prep, "TestTwoScopes"); prc != 1 || pt == nil || pt.Seeds[0].Class != clsFaultFail {
		t.Errorf("(b) plan replay of seed %d: exit %d, %+v\n%s", one.Seed, prc, pt, pout)
	}
	var so, se bytes.Buffer
	if rc := shrinkCmd([]string{"-exec", one.Trace, "-o", filepath.Join(t.TempDir(), "s.json"), "-budget", "12", "-q"}, &so, &se); rc != 0 {
		t.Fatalf("shrink -exec: rc %d\n%s%s", rc, so.String(), se.String())
	}
	if !strings.Contains(so.String(), "2 -> 1 faults in ") {
		t.Errorf("(c) seed %d lost one key, and shrink did not end with its one crash-point:\n%s", one.Seed, so.String())
	}
}

// TestExecCrashSeededNoCrashLogs: when write changes nothing on disk under
// CrashSeeded, crash_end answers -2, apart from CrashOff's -1 and from the
// plan mode's 0 (TestCrashScopeEmptySeeded). CrashRecover itself passes and
// keeps its "no crash was injected" log line, which now says why: this
// scope counted no disk operation.
func TestExecCrashSeededNoCrashLogs(t *testing.T) {
	wasm := buildTestWasm(t, crashHelperDir)
	rc, out, rep := runExec(t, crashHelperDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1"}, "-test.run=^TestNoDiskOps$", "-test.v")
	tt := testByName(rep, "TestNoDiskOps")
	if rc != 0 || tt == nil || tt.Rollup != rollStablePass {
		t.Fatalf("exit %d, %+v, want 0 and stable-pass\n%s", rc, tt, out)
	}
	if !strings.Contains(out, "crashtest: no crash was injected (the run crashes at a seeded disk operation, but this scope counted none: write changed nothing on the disk)") {
		t.Errorf("seeded no-crash run did not log the no-crash message with its cause:\n%s", out)
	}
}

// TestExecCrashSummaryShrinkLine: printExecSummary prints the shrink line
// under a fault profile (o.arm != nil) or under profile none when the plan
// holds more than one event (FaultsInjected > 1), and leaves it out under
// profile none for a one-point plan.
func TestExecCrashSummaryShrinkLine(t *testing.T) {
	cases := []struct {
		name   string    // case label
		arm    *host.Arm // non-nil under a fault profile or MANGOSIM_PLAN
		faults int       // FaultsInjected on the fault-fail record
		want   bool      // whether the summary must print the shrink: line
	}{
		{"none, 1 fault", nil, 1, false},
		{"none, 2 faults", nil, 2, true},
		{"profile, 1 fault", &host.Arm{}, 1, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := execRecord{Seed: 1, Class: clsFaultFail, FaultsInjected: c.faults, FaultKinds: "1 crash-point", FaultPlan: "/p/faults.json", Trace: "/p/trace.txt", PlanReplay: "cmd", crash: "power loss after disk op 1 of 2"}
			rep := &execReport{Package: "example.com/p", Seeds: "1:1", Faults: "none", Tests: []execTest{rollTest("TestX", []execRecord{rec})}}
			var b bytes.Buffer
			printExecSummary(&b, rep, &execOpts{arm: c.arm, out: "/p"})
			got := strings.Contains(b.String(), "shrink: mangosim shrink -exec")
			if got != c.want {
				t.Errorf("shrink line present = %v, want %v:\n%s", got, c.want, b.String())
			}
		})
	}
}

// TestUnreachedPoints: unreachedPoints names each crash-point of the plan
// the run injected none at (same op, same node), in plan order, once the run
// opened a crash scope, and nothing for a run with no plan, no host result,
// a plan whose points were all reached, or a run that opened no scope. A
// fault of another kind at the point's op and node is not the point, for
// every op-indexed kind of the plan format (the loop after the table).
func TestUnreachedPoints(t *testing.T) {
	cp := func(id, op int, nodes ...int) host.FaultEvent {
		return host.FaultEvent{ID: id, Kind: host.FCrashPoint, Op: op, Nodes: nodes}
	}
	plan := &host.Plan{Faults: []host.FaultEvent{{ID: 5, Kind: host.FDiskEIO, Op: 2}, cp(0, 3, 0), cp(1, 17, 0)}}
	armed := fmt.Sprintf("0.000000000 n0.0  "+trace.FmtCrashScopeArmed+"\n", "/tmp/x", host.CrashPlan)
	plain := "0.000000000 n0.0  guest exits\n"
	cases := []struct {
		name string       // case label
		o    *execOpts    // fullPlan nil = no plan replay
		r    *host.Result // the run's host result; nil = the run made none
		want []string     // the lines, in plan order; nil = none
	}{
		{"no plan replay", &execOpts{}, &host.Result{Trace: []byte(armed)}, nil},
		{"no host result", &execOpts{fullPlan: plan}, nil, nil},
		{"no scope opened", &execOpts{fullPlan: plan}, &host.Result{Trace: []byte(plain)}, nil},
		{"both reached", &execOpts{fullPlan: plan}, &host.Result{Trace: []byte(armed), OpFaults: []host.FaultEvent{cp(0, 3, 0), cp(1, 17, 0)}}, nil},
		{"first not reached", &execOpts{fullPlan: plan}, &host.Result{Trace: []byte(armed), OpFaults: []host.FaultEvent{cp(1, 17, 0)}}, []string{"plan event 0 (crash-point at disk op 3)"}},
		{"second not reached", &execOpts{fullPlan: plan}, &host.Result{Trace: []byte(armed), OpFaults: []host.FaultEvent{cp(0, 3, 0)}}, []string{"plan event 1 (crash-point at disk op 17)"}},
		{"neither reached", &execOpts{fullPlan: plan}, &host.Result{Trace: []byte(armed)}, []string{"plan event 0 (crash-point at disk op 3)", "plan event 1 (crash-point at disk op 17)"}},
		{"another node's point is not this one", &execOpts{fullPlan: plan}, &host.Result{Trace: []byte(armed), OpFaults: []host.FaultEvent{cp(0, 3, 0), cp(1, 17, 1)}}, []string{"plan event 1 (crash-point at disk op 17)"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := unreachedPoints(c.o, c.r); !slices.Equal(got, c.want) {
				t.Errorf("unreachedPoints = %q, want %q", got, c.want)
			}
		})
	}
	// A fault of another kind at the point's op and node is not the
	// crash-point: the replay took that fault again, and the plan holds it at
	// the same op and node as a crash-point the run did not reach (a disk-eio,
	// as under MANGOSIM_FAULTS=disk; a net fault, whose ops are numbered apart
	// from the disk ops). The loop is over every op-indexed kind of the plan
	// format but the crash-point, and it pins the kind conjunct of
	// crashInjected's line (exec_crash.go)
	//   if f.Kind == host.FCrashPoint && f.Op == e.Op && slices.Equal(f.Nodes, e.Nodes)
	// as "is a crash-point", not as "is not this one kind": a conjunct that
	// is dropped, reversed or narrowed to any one kind passes the subtests of
	// the kinds it still refuses and fails the rest (#1912 reviews 1 and 2:
	// round 1's one disk-eio case let a guard narrowed to it survive).
	// otherKinds is the host's op-kind table (host/opkinds.go: the F*
	// constants of host/arm.go's "Op fault kinds" block, in its table order)
	// without its crash-point row, plus the disk pick (host/pick.go), which is
	// no row. A new op-indexed kind is added here: the host's table tests
	// cannot see this list, and IsOpFault refuses a name that is not one.
	otherKinds := []string{
		host.FDiskEIO, host.FDiskENOSPC,
		host.FNetDrop, host.FNetReset, host.FNetLoss,
		host.FUDPLoss, host.FUDPReorder, host.FUDPDup,
		host.FSYNDrop, host.FFINDrop, host.FNetProbe,
		host.FDiskPick,
	}
	want := []string{"plan event 0 (crash-point at disk op 3)"}
	for _, k := range otherKinds {
		t.Run("a "+k+" fault at the point's op and node is not the point", func(t *testing.T) {
			if k == host.FCrashPoint || !(host.IsOpFault(k) || k == host.FDiskPick) {
				t.Fatalf("%q is the crash-point, or not an op-indexed kind of the plan format", k)
			}
			other := host.FaultEvent{ID: 5, Kind: k, Op: 3, Nodes: []int{0}}
			o := &execOpts{fullPlan: &host.Plan{Faults: []host.FaultEvent{other, cp(0, 3, 0), cp(1, 17, 0)}}}
			r := &host.Result{Trace: []byte(armed), OpFaults: []host.FaultEvent{other, cp(1, 17, 0)}}
			if got := unreachedPoints(o, r); !slices.Equal(got, want) {
				t.Errorf("unreachedPoints with a %s at the point's op and node = %q, want %q", k, got, want)
			}
		})
	}
}

// TestExecSummaryUnreachedLine: printExecSummary prints, after the rows, one
// line per unreached plan event of each seed, whether the test has a row or
// is a stable pass, and nothing for a seed with none.
func TestExecSummaryUnreachedLine(t *testing.T) {
	made := execRecord{Seed: 3, Class: clsPass, unreached: []string{"plan event 1 (crash-point at disk op 17)"}}
	line := func(seed int, u string) string {
		return fmt.Sprintf("mangosim exec:   TestX seed %d: %s"+unreachedLine, seed, u)
	}
	cases := []struct {
		name  string       // case label
		seeds []execRecord // the test's seeds, in order
		want  []string     // the warning lines the summary must hold, in order; nil = none
	}{
		{"no unreached point", []execRecord{{Seed: 3, Class: clsPass}}, nil},
		{"a stable pass that never crashed", []execRecord{made}, []string{line(3, "plan event 1 (crash-point at disk op 17)")}},
		{"two seeds", []execRecord{made, {Seed: 4, Class: clsFaultFail, FaultPlan: "/p/faults.json", PlanReplay: "cmd", Trace: "/p/trace.txt", unreached: []string{"plan event 0 (crash-point at disk op 3)", "plan event 1 (crash-point at disk op 17)"}}},
			[]string{line(3, "plan event 1 (crash-point at disk op 17)"), line(4, "plan event 0 (crash-point at disk op 3)"), line(4, "plan event 1 (crash-point at disk op 17)")}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tt := rollTest("TestX", slices.Clone(c.seeds))
			rep := &execReport{Package: "example.com/p", Seeds: "3:4", Faults: "none (plan /p/faults.json)", Tests: []execTest{tt}}
			rep.Counts = append(rep.Counts, [2]any{tt.Rollup, 1})
			var b bytes.Buffer
			printExecSummary(&b, rep, &execOpts{arm: &host.Arm{}, out: "/p"})
			var got []string
			for _, l := range strings.Split(b.String(), "\n") {
				if strings.Contains(l, " not reached:") {
					got = append(got, l+"\n")
				}
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("warning lines = %q, want %q:\n%s", got, c.want, b.String())
			}
			// The lines come after the test's row (its shrink line; none for a
			// stable pass) and before the unsupported line.
			if len(c.want) > 0 {
				out := b.String()
				row, first, uns := strings.Index(out, "mangosim exec:     shrink: "), strings.Index(out, c.want[0]), strings.Index(out, "mangosim exec: unsupported: ")
				if first <= row || first > uns || uns < 0 {
					t.Errorf("first warning line at %d; the row's shrink line at %d, the unsupported line at %d:\n%s", first, row, uns, out)
				}
			}
		})
	}
}

// crashHuntDir is the fixture of the unsynced torn tail (crashhunt's
// TestTornTail).
const crashHuntDir = "testdata/exec/crashhunt"

// huntLogLen is crashhunt's "HUNT log len=" line: the bytes its recover
// read after the power loss, and whether the scope crashed.
var huntLogLen = regexp.MustCompile(`HUNT log len=(\d+) crashed=(true|false)`)

// crashKeptSectors is the kept and dirty sectors of a scope trace's
// "disk crash:" line (the image's power loss).
func crashKeptSectors(t *testing.T, tr string) (kept, dirty int) {
	t.Helper()
	i := strings.Index(tr, "disk crash: sectors kept ")
	if i < 0 {
		t.Fatalf("no disk crash line in the trace")
	}
	if n, err := fmt.Sscanf(tr[i:], "disk crash: sectors kept %d/%d", &kept, &dirty); err != nil || n != 2 {
		t.Fatalf("disk crash line %q: %d fields, %v", tr[i:min(i+60, len(tr))], n, err)
	}
	return kept, dirty
}

// TestExecCrashTornTail (crash-torn plan T1; the crash helper bug hunt's
// failing-on-main test): the scope's power loss tears under mangosim exec.
// docs/exec.md "Crash and recover" says torn writes come from the disk
// model, but exec's disk has Torn off, so before disk.FS.CrashImage tore
// its copy the image dropped every unsynced byte whole on every seed, and
// crashhunt's TestTornTail was stable-pass. Over 30 seeds it is fault-fail:
// a seed whose image was taken after an unsynced append fails in recover
// when the power loss kept a byte of the tail (its "disk crash:" line
// counts a kept sector), a seed whose image kept the old size passes, so
// the log comes back at 512 and torn; no seed fails without a torn tail.
// Which seeds fail is the image's stream's choice (crashImageAt); the test
// pins no seed. The tear at any instant is the posix profile's
// (MANGOSIM_FS=posix, which the test asks for): under the ext4 default a
// fault-fail comes from the profile's commit timing instead
// (TestExecCrashSizeAhead), not from a torn tail.
func TestExecCrashTornTail(t *testing.T) {
	wasm := buildTestWasm(t, crashHuntDir)
	var mu sync.Mutex
	runs, norecover := 0, 0
	lens := map[string]int{}             // the log's byte lengths recover read in the seeded runs: how many seeds
	execRunHook = func(r *host.Result) { // every run's trace: a passing seed keeps no trace file
		if r == nil || !bytes.Contains(r.Trace, []byte("mode=seeded")) {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		runs++
		if ms := huntLogLen.FindAllSubmatch(r.Trace, -1); len(ms) > 0 {
			lens[string(ms[0][1])]++
		} else if bytes.Contains(r.Trace, []byte("HUNT log missing")) {
			lens["missing"]++ // the image was taken before the log's fsync and its torn journal kept no op: no log
		} else {
			norecover++
		}
	}
	t.Cleanup(func() { execRunHook = nil })
	rc, out, rep := runExec(t, crashHuntDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:30", "MANGOSIM_J": "4", execFSEnv: "posix"}, "-test.run=^TestTornTail$", "-test.v")
	tt := testByName(rep, "TestTornTail")
	if tt == nil || len(tt.Seeds) != 30 {
		t.Fatalf("exit %d, %+v\n%s", rc, tt, out)
	}
	mu.Lock()
	defer mu.Unlock()
	total := 0
	for _, n := range lens {
		total += n
	}
	if runs != 30 || norecover != 0 || total != 30 {
		t.Fatalf("%d seeded runs, %d where recover did not read the log and %d log lines over 30 seeds; want recover to have run in every seeded run\n%s", runs, norecover, total, out)
	}
	if rc != 1 || tt.Rollup != rollFaultFail {
		t.Fatalf("exit %d, %s over 30 seeds, log lengths %v (bytes: seeds; missing: the torn journal kept no create); want exit 1 and fault-fail: no seed kept any byte of the 32769-byte unsynced tail, so the scope's power loss never tore\n%s", rc, tt.Rollup, lens, out)
	}
	if lens["512"] == 0 || len(lens) < 2 {
		t.Errorf("the log came back at %v (bytes: seeds) over 30 seeds, want its old length 512 on some seed and a torn tail on another", lens)
	}
	for _, s := range tt.Seeds {
		if s.Trace == "" { // a passing seed keeps no trace
			if s.Class != clsPass {
				t.Errorf("seed %d: class %s with no trace", s.Seed, s.Class)
			}
			continue
		}
		tr := mustRead(t, s.Trace)
		kept, _ := crashKeptSectors(t, tr)
		switch {
		case s.Class == clsFaultFail && (kept == 0 || !strings.Contains(tr, "TORN")):
			t.Errorf("seed %d is fault-fail with %d sectors kept and no torn tail in its trace", s.Seed, kept)
		case s.Class == clsPass && strings.Contains(tr, "TORN"):
			t.Errorf("seed %d passed with a torn tail in its trace", s.Seed)
		case s.Class != clsFaultFail && s.Class != clsPass:
			t.Errorf("seed %d: class %s (%s), want pass or fault-fail", s.Seed, s.Class, s.Reason)
		}
	}
}

// huntPage is crashhunt's TestOverwritePage "HUNT page" line: whether
// recover read sector 0 and sector 1 of the rewritten page as new.
var huntPage = regexp.MustCompile(`HUNT page s0=(true|false) s1=(true|false) crashed=(true|false)`)

// TestExecCrashOverwritePage (page-grain PR 1, test 11: the user's path):
// under mangosim exec the scope's power loss tears its image under the
// ordered rule, and an unsynced rewrite of two sectors of one 4 KiB page
// comes back whole or old (disk overGrain), never one new sector and one
// old. Over seeds 1..200 the recover never fails, and both the new and
// the old page appear among the crashed runs, so the tear is not vacuous.
// Before the page grain some seed kept one sector of the page and failed
// with SUBPAGE.
func TestExecCrashOverwritePage(t *testing.T) {
	wasm := buildTestWasm(t, crashHuntDir)
	var mu sync.Mutex
	seen := map[string]int{} // "s0,s1" of the crashed seeded runs
	execRunHook = func(r *host.Result) {
		if r == nil || !bytes.Contains(r.Trace, []byte("mode=seeded")) {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		for _, m := range huntPage.FindAllSubmatch(r.Trace, -1) {
			if string(m[3]) == "true" {
				seen[string(m[1])+","+string(m[2])]++
			}
		}
	}
	t.Cleanup(func() { execRunHook = nil })
	rc, out, rep := runExec(t, crashHuntDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:200", "MANGOSIM_J": "4"}, "-test.run=^TestOverwritePage$", "-test.v")
	tt := testByName(rep, "TestOverwritePage")
	if tt == nil || len(tt.Seeds) != 200 {
		t.Fatalf("exit %d, %+v\n%s", rc, tt, out)
	}
	mu.Lock()
	defer mu.Unlock()
	if rc != 0 || tt.Rollup != rollStablePass || seen["true,false"]+seen["false,true"] != 0 {
		t.Fatalf("exit %d, %s over 200 seeds, crashed pages (s0,s1 new): %v; want exit 0, stable-pass and no page torn inside\n%s", rc, tt.Rollup, seen, out)
	}
	if seen["true,true"] == 0 || seen["false,false"] == 0 {
		t.Errorf("crashed pages (s0,s1 new) over 200 seeds: %v; want the new page and the old page both", seen)
	}
}

// lostKeySites is where a trace's "lost acked key" lines were raised (the
// fail key's locations, exec_shrink.go failKey).
func lostKeySites(tr string) []string {
	var sites []string
	for _, m := range lostKeyLine.FindAllStringSubmatch(tr, -1) {
		sites = append(sites, m[1])
	}
	slices.Sort(sites)
	return slices.Compact(sites)
}

var lostKeyLine = regexp.MustCompile(`(\S+_test\.go:\d+): lost acked key`)

// TestExecCrashTwoScopesShrinkTorn (crash-torn plan T5): with the image torn,
// a TestTwoScopes seed that lost one key keeps a crash-point it does not
// need. Each such seed of 16 replays to its trace hash. At least one
// shrinks 2 -> 1 faults (the candidate that drops the lost key's point
// crashes the other scope, whose image then keeps its key: one coin for the
// name and one for the data), and that shrunk plan's replay is fault-fail
// with the recorded run's "lost acked key" location. The rest keep both
// points: their candidate's image lost the other key too (2 of 3 journal
// prefixes drop it), which is the tear, not a shrink fault.
func TestExecCrashTwoScopesShrinkTorn(t *testing.T) {
	wasm := buildTestWasm(t, crashHelperDir)
	rc, out, rep := runExec(t, crashHelperDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:16", "MANGOSIM_J": "4"}, "-test.run=^TestTwoScopes$")
	tt := testByName(rep, "TestTwoScopes")
	if rc != 1 || tt == nil || tt.Rollup != rollFaultFail {
		t.Fatalf("exit %d, %+v, want fault-fail\n%s", rc, tt, out)
	}
	one, shrunk := 0, 0
	for i := range tt.Seeds {
		s := &tt.Seeds[i]
		if s.Class != clsFaultFail || len(lostKeySites(mustRead(t, s.Trace))) != 1 {
			continue
		}
		one++
		var ro, re, so, se bytes.Buffer
		if prc, _ := replayFile(s.Trace, "", "", &ro, &re); prc != 1 || !strings.Contains(ro.String(), "identical trace "+s.TraceSHA256) {
			t.Errorf("seed %d: mangosim replay: rc %d\n%s%s", s.Seed, prc, ro.String(), re.String())
			continue
		}
		plan := filepath.Join(t.TempDir(), "shrunk.json")
		if src := shrinkCmd([]string{"-exec", s.Trace, "-o", plan, "-budget", "12", "-q"}, &so, &se); src != 0 {
			t.Fatalf("seed %d: shrink -exec: rc %d\n%s%s", s.Seed, src, so.String(), se.String())
		}
		if !strings.Contains(so.String(), "2 -> 1 faults in ") {
			t.Logf("seed %d lost one key and kept both crash-points:\n%s", s.Seed, so.String())
			continue
		}
		if _, cps := crashPoints(t, plan); len(cps) != 1 {
			t.Errorf("seed %d: shrunk plan %s holds %d crash-points, want 1", s.Seed, plan, len(cps))
		}
		prc, pout, prep := runExec(t, crashHelperDir, wasm, map[string]string{"MANGOSIM_PLAN": plan}, "-test.run=^TestTwoScopes$")
		pt := testByName(prep, "TestTwoScopes")
		if prc != 1 || pt == nil || len(pt.Seeds) != 1 || pt.Seeds[0].Class != clsFaultFail {
			t.Errorf("seed %d: the shrunk plan's replay: exit %d, %+v\n%s", s.Seed, prc, pt, pout)
			continue
		}
		if a, b := lostKeySites(mustRead(t, s.Trace)), lostKeySites(mustRead(t, pt.Seeds[0].Trace)); !slices.Equal(a, b) {
			t.Errorf("seed %d: the shrunk plan's replay lost keys at %v, the recorded run at %v", s.Seed, b, a)
		}
		shrunk++
	}
	if one == 0 {
		t.Fatalf("no fault-fail seed lost exactly one key\n%s", out)
	}
	if shrunk == 0 {
		t.Errorf("of %d seeds that lost one key, none shrank 2 -> 1 faults", one)
	}
}
