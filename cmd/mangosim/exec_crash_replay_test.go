package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// crashTraceUnder runs the buggy store at seeds 1:12 under env and returns a
// fault-fail record with a crash-point.
func crashTraceUnder(t *testing.T, env map[string]string) *execRecord {
	t.Helper()
	wasm := buildTestWasm(t, crashstoreDir)
	env["MANGOSIM_DEMO_BUG"], env["MANGOSIM_SEEDS"], env["MANGOSIM_J"] = "1", "1:12", "4"
	_, out, rep := runExec(t, crashstoreDir, wasm, env, crashRun)
	if tt := testByName(rep, "TestStoreSurvivesPowerLoss"); tt != nil {
		for i := range tt.Seeds {
			if s := &tt.Seeds[i]; s.Class == clsFaultFail && strings.Contains(s.FaultKinds, host.FCrashPoint) {
				return s
			}
		}
	}
	t.Fatalf("no fault-fail seed with a crash-point\n%s", out)
	return nil
}

// TestExecCrashReplayUnderProfile (#1868 review 1, fails on 456602413): a
// crash-point trace recorded under MANGOSIM_FAULTS=disk has a plan in its
// header and ran CrashSeeded; mangosim replay, replay -keep-disk and
// MANGOSIM_REPLAY with MANGOSIM_KEEP_DISK re-run it in that mode and get the
// identical trace (exit 1, reproduced, the tree kept), not a CrashPlan run
// that differs.
func TestExecCrashReplayUnderProfile(t *testing.T) {
	rec := crashTraceUnder(t, map[string]string{"MANGOSIM_FAULTS": "disk"})
	h, _, err := host.ReadTraceFile([]byte(mustRead(t, rec.Trace)), host.TraceForRerun)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := h.Exec["crash"]; ok || h.Plan == nil {
		t.Fatalf("setup: header crash %q, plan %v; want a seeded run with a plan", h.Exec["crash"], h.Plan != nil)
	}
	identical := "identical trace " + rec.TraceSHA256
	var so, se bytes.Buffer
	if rc, _ := replayFile(rec.Trace, "", "", &so, &se); rc != 1 || !strings.Contains(so.String(), identical) {
		t.Errorf("mangosim replay: rc %d, want 1 and %q\n%s%s", rc, identical, so.String(), se.String())
	}
	for _, f := range []keepFront{keepFlag, keepEnv} {
		dir := filepath.Join(t.TempDir(), "keep")
		rc, kso, kse := f.run(rec.Trace, dir)
		if rc != 1 || !strings.Contains(kso, identical) {
			t.Errorf("%s: rc %d, want 1 and %q\n%s%s", f.origin, rc, identical, kso, kse)
			continue
		}
		readKeepManifest(t, dir) // written only for a reproduced run
	}
}

// TestExecCrashShrinkNone (#1868 review 2): under no fault profile a
// crash-point failure's trace keeps no plan, and mangosim shrink -exec
// starts from its faults.json: it reproduces and ends with the one
// crash-point (the plan's acceptance step 1), at the recorded op.
func TestExecCrashShrinkNone(t *testing.T) {
	rec := crashTraceUnder(t, map[string]string{})
	_, cps := crashPoints(t, rec.FaultPlan)
	shrunk := filepath.Join(t.TempDir(), "shrunk.json")
	var so, se bytes.Buffer
	if rc := shrinkCmd([]string{"-exec", rec.Trace, "-o", shrunk, "-q"}, &so, &se); rc != 0 {
		t.Fatalf("mangosim shrink -exec: rc %d, want 0\n%s%s", rc, so.String(), se.String())
	}
	p, scps := crashPoints(t, shrunk)
	if len(p.Faults) != 1 || len(scps) != 1 || scps[0].Op != cps[0].Op || !strings.Contains(so.String(), "1 -> 1 faults") {
		t.Errorf("shrunk plan %+v, want the one crash-point at op %d\n%s", p.Faults, cps[0].Op, so.String())
	}
}

// TestExecCrashShrinkPlanNote (#1868 fix round 4, the unit gate's
// TestParsePlanNoteHandled): a faults.json that is a version 1 plan (it
// carries host.PlanNoteV1) given to shrink -exec makes the note appear on
// stderr, before the run's result lines; shrinkStartPlan returns it.
func TestExecCrashShrinkPlanNote(t *testing.T) {
	rec := crashTraceUnder(t, map[string]string{})
	b, err := os.ReadFile(rec.FaultPlan)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(b)
	if err != nil {
		t.Fatal(err)
	}
	// A version 1 plan carries no MANGOSIM_FS entry (host.checkPlanFS refuses
	// versions 1 to 3 with one).
	p.Version = 1
	p.Args = slices.DeleteFunc(slices.Clone(p.Args), func(a string) bool { return strings.HasPrefix(a, execFSEnv+"=") })
	if err := os.WriteFile(rec.FaultPlan, p.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	h, _, err := host.ReadTraceFile([]byte(mustRead(t, rec.Trace)), host.TraceForRerun)
	if err != nil {
		t.Fatal(err)
	}
	if _, note, err := shrinkStartPlan(rec.Trace, h); err != nil || note != host.PlanNoteV1 {
		t.Errorf("shrinkStartPlan note %q, err %v; want PlanNoteV1", note, err)
	}
	want := "mangosim shrink: warning: " + string(host.PlanNoteV1) + "\n"
	// The run is refused (no such test binary) after the plan is read and
	// before any run: the one note on stderr is the start plan's, printed
	// before the plan runs.
	var so, se bytes.Buffer
	rc := shrinkCmd([]string{"-exec", rec.Trace, "-wasm", filepath.Join(t.TempDir(), "absent.wasm"), "-o", filepath.Join(t.TempDir(), "shrunk.json"), "-q"}, &so, &se)
	if rc != 2 || strings.Count(se.String(), want) != 1 {
		t.Errorf("shrink -exec with no test binary: rc %d, want 2 and the plan note %q once on stderr\n%s%s", rc, want, so.String(), se.String())
	}
}

// TestShrinkStartPlan: the plan shrink -exec starts from, per input class:
// the header's plan; under no profile the faults.json beside the trace when
// it is this run's and holds only crash-points; refused (fail closed)
// otherwise, and "nothing to shrink" without one.
func TestShrinkStartPlan(t *testing.T) {
	cp := host.FaultEvent{Kind: host.FCrashPoint, Op: 3, Nodes: []int{0}}
	good := func() *host.Plan {
		return &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Target: "exec:T", Seed: 7, Args: []string{"MANGOSIM_FAULTS=none"}, Faults: []host.FaultEvent{cp}}
	}
	edit := func(f func(*host.Plan)) func() []byte {
		return func() []byte { p := good(); f(p); return p.Marshal() }
	}
	for _, c := range []struct {
		name string
		hp   *host.Plan
		file func() []byte // nil: no faults.json
		want string        // "" = the one crash-point plan is returned
	}{
		{"header plan", good(), nil, ""},
		{"none, crash-point file", nil, edit(func(*host.Plan) {}), ""},
		{"none, no file", nil, nil, "no faults.json beside it): nothing to shrink"},
		{"other target", nil, edit(func(p *host.Plan) { p.Target = "exec:U" }), "is not the plan of"},
		{"other seed", nil, edit(func(p *host.Plan) { p.Seed = 8 }), "is not the plan of"},
		{"other profile", nil, edit(func(p *host.Plan) { p.Args = []string{"MANGOSIM_FAULTS=disk"} }), "is not the plan of"},
		{"other kind first", nil, edit(func(p *host.Plan) {
			p.Faults = []host.FaultEvent{{Kind: host.FDiskEIO, Op: 2, Nodes: []int{0}}, {ID: 1, Kind: host.FCrashPoint, Op: 3, Nodes: []int{0}}}
		}), "holds a disk-eio event"},
		{"other kind last", nil, edit(func(p *host.Plan) {
			p.Faults = append(p.Faults, host.FaultEvent{ID: 1, Kind: host.FDiskEIO, Op: 4, Nodes: []int{0}})
		}), "holds a disk-eio event"},
		{"no fault", nil, edit(func(p *host.Plan) { p.Faults = nil }), "holds no fault"},
		{"malformed", nil, func() []byte { return []byte("{") }, "faults.json: "},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if c.file != nil {
				if err := os.WriteFile(filepath.Join(dir, "faults.json"), c.file(), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			p, _, err := shrinkStartPlan(filepath.Join(dir, "trace.txt"), host.Header{Target: "exec:T", Seed: 7, Plan: c.hp})
			if c.want == "" {
				if err != nil || p == nil || len(p.Faults) != 1 || p.Faults[0].Kind != host.FCrashPoint {
					t.Errorf("got %+v, %v; want the one crash-point plan", p, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %+v, %v; want an error with %q", p, err, c.want)
			}
		})
	}
}

// TestExecCrashPlainFail (#1868 review 4): under no fault profile a failure
// that never called the helper injects nothing: no faults.json and no plan
// file path, no baseline, no fault kinds; and MANGOSIM_DEMO_BUG unset or
// empty does not reach the guest's environment (the header's env).
func TestExecCrashPlainFail(t *testing.T) {
	wasm := buildTestWasm(t, crashHelperDir)
	for _, env := range []map[string]string{{"MANGOSIM_SEEDS": "1:1"}, {"MANGOSIM_SEEDS": "1:1", "MANGOSIM_DEMO_BUG": ""}} {
		_, demo := env["MANGOSIM_DEMO_BUG"]
		rc, out, rep := runExec(t, crashHelperDir, wasm, env, "-test.run=^TestPlainFail$")
		tt := testByName(rep, "TestPlainFail")
		if rc != 1 || tt == nil || len(tt.Seeds) != 1 {
			t.Fatalf("demo set %v: exit %d, %+v, want exit 1 and one seed\n%s", demo, rc, tt, out)
		}
		s := tt.Seeds[0]
		if s.Class != clsFail || s.FaultPlan != "" || s.Baseline != "" || s.FaultKinds != "" || s.FaultsInjected != 0 || s.PlanReplay != "" {
			t.Errorf("demo set %v: %+v, want a plain fail with no plan file and no baseline", demo, s)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(s.Trace), "faults.json")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("demo set %v: faults.json beside the trace: %v", demo, err)
		}
		h, _, err := host.ReadTraceFile([]byte(mustRead(t, s.Trace)), host.TraceForRerun)
		if err != nil {
			t.Fatal(err)
		}
		for _, kv := range h.Env {
			if strings.HasPrefix(kv, "MANGOSIM_DEMO_BUG") {
				t.Errorf("demo set %v: the guest env holds %q: %v", demo, kv, h.Env)
			}
		}
		if strings.Contains(out, "crash helper") {
			t.Errorf("demo set %v: the summary names the crash helper:\n%s", demo, out)
		}
	}
}

// TestExecCrashListingOff (#1868 review 4): the listing run is CrashOff. A
// TestMain may open a scope under -test.list (crashmain does, and exits 3
// when it crashed); the listing must not crash it, so the package lists
// and its test passes.
func TestExecCrashListingOff(t *testing.T) {
	const dir = "testdata/exec/crashmain"
	wasm := buildTestWasm(t, dir)
	rc, out, rep := runExec(t, dir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:2"})
	if tt := testByName(rep, "TestOK"); rc != 0 || tt == nil || tt.Rollup != rollStablePass {
		t.Errorf("exit %d, %+v, want 0 and TestOK stable-pass\n%s", rc, tt, out)
	}
}
