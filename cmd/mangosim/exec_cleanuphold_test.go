package main

// Tests of the TempDir-cleanup hold under mangosim exec (fixture
// testdata/exec/cleanhold): a binary built with the stdoverlay cleanup set
// holds the window closed while the testing package removes its t.TempDir,
// so a test whose own work all succeeded passes; without the set — what
// every binary before this change was — the removal takes an injected error
// and fails the test after the fact. A test that never calls t.TempDir
// traces identically either way. Every disk run sets MANGOSIM_FAULT_RATE=1:
// the counts asserted here are the full rate's, whatever an unset rate
// means. MANGOSIM_J stays 8 on purpose: a same-box A/B (st2-ab-before vs
// st2-ab-after-vm, vm) ran the 200-seed runs at J=16 and they were not
// faster than at J=8 (21.97 s vs 18.92 s, 11.39 s vs 10.90 s) — the seed
// wall is not J-bound past 8, so the tests keep J=8 and the fixture builds
// are what this file's speedup memoizes (cleanholdWasm).

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/stdoverlay"
)

// cleanholdDir is the TempDir-cleanup fixture package, its own directory so
// the shared fixtures' mounts stay as pinned.
const cleanholdDir = "testdata/exec/cleanhold"

// cleanholdOverlayKey is the fixtureWasm key of this file's overlay build:
// the fixture dir (abs, the spelling buildTestWasm's key uses), the sets
// (the overlay's bytes are a function of the sets, H3: stdoverlay pins the
// sources it patches per Go version), and the build env the overlay go
// invocation gets (the process env, the overlay's own env, GOOS/GOARCH).
// TestCleanholdOverlayKeyCoversSets pins the sets and the env parts.
func cleanholdOverlayKey(dir string, bEnv []string, sets ...stdoverlay.Set) string {
	return "overlay\x00" + dir + "\x00" + fmt.Sprint(sets) + "\x00" + fixtureEnvSum(append(append([]string{}, bEnv...), "GOOS=wasip1", "GOARCH=wasm")...)
}

// TestCleanholdOverlayKeyCoversSets: two sets make two keys (two builds —
// the second set must not get the first set's bytes), one set makes one key
// (one build), a second build env makes a second key. The mutant kill for a
// key that drops the sets or the env. Key-level on purpose: a second real
// overlay build would cost the seconds this file's memo exists to save; the
// builds themselves are pinned by this file's run tests.
func TestCleanholdOverlayKeyCoversSets(t *testing.T) {
	dir := filepath.Join(testWd, cleanholdDir)
	one := cleanholdOverlayKey(dir, nil, stdoverlay.Cleanup)
	if one == cleanholdOverlayKey(dir, nil, stdoverlay.Exec) {
		t.Fatal("two different sets share one overlay memo key: the second build would reuse the first set's bytes")
	}
	if one != cleanholdOverlayKey(dir, nil, stdoverlay.Cleanup) {
		t.Fatal("the same set made two overlay keys: the memo would rebuild it")
	}
	if one == cleanholdOverlayKey(dir, []string{"MANGOSIM_TESTENV=1"}, stdoverlay.Cleanup) {
		t.Fatal("two build envs share one overlay memo key")
	}
}

// cleanholdWasm builds the fixture's test binary with sets (none: a plain
// build — what every binary before the cleanup set was, origin/main
// included). A toolchain no set pins refuses the overlay and the test skips
// for exactly that refusal (skipNoOverlay), never for any other failure.
// Both builds go through fixtureWasm, keyed by the abs dir and (for the
// overlay build) the sets and the overlay's build env (cleanholdOverlayKey),
// and the tests of this file build the same two binaries up to four times
// between them. The overlay is still written per call, so a memo hit skips
// only the build — the toolchain refusal skips on its own, as before.
func cleanholdWasm(t *testing.T, sets ...stdoverlay.Set) string {
	t.Helper()
	dir := filepath.Join(testWd, cleanholdDir)
	if len(sets) == 0 {
		return buildTestWasm(t, dir)
	}
	gocmd, err := goenv.Tool()
	if err != nil {
		t.Fatal(err)
	}
	b, err := stdoverlay.Write(stdoverlay.Options{Go: gocmd}, filepath.Join(t.TempDir(), "ov"), sets...)
	if err != nil {
		skipNoOverlay(t, err) // skips only on the unknown-toolchain refusal, fails otherwise
	}
	return fixtureWasm(t, cleanholdOverlayKey(dir, b.Env, sets...), func(out string) error {
		args := append([]string{"test", "-c", "-o", out}, b.Flags()...)
		args = append(args, ".")
		cmd := exec.Command(b.Go, args...)
		cmd.Dir = dir
		cmd.Env = append(append(os.Environ(), b.Env...), "GOOS=wasip1", "GOARCH=wasm")
		if o, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("go test -c in %s: %v\n%s", dir, err, o)
		}
		return nil
	})
}

// TestExecCleanupHoldTempDirSurvives: with the cleanup set, the removal
// never fails a seed: the failing seeds, if any, are the ones whose t.TempDir
// CREATION testing itself could not retry (its own `TempDir: mkdir ...` line
// — the hold covers only the removal, a pre-existing gap), and no failing
// seed's trace names the RemoveAll cleanup. At least 185 of 200 pass, the
// rest of the body's faults fire (the retries drew them), and the run is not
// a crash run. Mutants: the hold not lifting (the removal faults, seeds
// fail naming the cleanup), a hold that counts as a Setup call (setup fields
// set), a hold leaking past the verdict.
func TestExecCleanupHoldTempDirSurvives(t *testing.T) {
	wasm := cleanholdWasm(t, stdoverlay.Cleanup)
	const run = "-test.run=^TestTempDirWork$"
	_, out, rep := runExec(t, cleanholdDir, wasm, map[string]string{
		"MANGOSIM_OUT": t.TempDir(), "MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULT_RATE": "1", "MANGOSIM_SEEDS": "1:200", "MANGOSIM_J": "8",
	}, run)
	tt := testByName(rep, "TestTempDirWork")
	if tt == nil {
		t.Fatalf("no TestTempDirWork row\n%s", out)
	}
	if rep.Faults != "disk" {
		t.Errorf("faults label %q, want \"disk\": the cleanup set alone must not make the run a crash run", rep.Faults)
	}
	if tt.SetupNote != "" {
		t.Errorf("setup line %q, want none (no seed calls crashtest.Setup)", tt.SetupNote)
	}
	faulted, failed := 0, 0
	for i := range tt.Seeds {
		r := &tt.Seeds[i]
		if r.Setup || r.SetupEnd || r.SetupBreak {
			t.Errorf("seed %d: setup %v end %v break %v, want all false: a cleanup hold is no crashtest.Setup call", r.Seed, r.Setup, r.SetupEnd, r.SetupBreak)
		}
		if r.FaultsInjected > 0 {
			faulted++
		}
		if r.Class == clsPass {
			continue
		}
		failed++
		if r.Trace == "" {
			t.Errorf("seed %d: class %s with no trace", r.Seed, r.Class)
			continue
		}
		if strings.Contains(string(traceBody(t, r.Trace)), "TempDir RemoveAll cleanup") {
			t.Errorf("seed %d: the held removal failed it anyway", r.Seed)
		}
	}
	if failed > 0 && !bytes.Contains([]byte(out), []byte("TempDir: mkdir")) {
		t.Errorf("%d failing seeds and no shown creation line: a failure the fixture's retries should have absorbed\n%s", failed, out)
	}
	if faulted < 185 {
		t.Errorf("%d of %d seeds took a fault, want at least 185: the body's draws must fire", faulted, len(tt.Seeds))
	}
	if passed := len(tt.Seeds) - failed; passed < 185 {
		t.Errorf("%d of %d seeds pass, want at least 185 (the rest being testing's own unretied TempDir creation)", passed, len(tt.Seeds))
	}
}

// TestExecCleanupHoldMainFailed: the same fixture built without the set —
// what origin/main builds — fails most of seeds 1:200 after the fact: the
// failure's one block names the testing package's own TempDir RemoveAll
// cleanup error, so the seeds are fault-fail tagged fault-surfaced. Mutants:
// a hold that lifted nothing here would keep this run green too, so this
// test is what separates the fixture from a no-op build.
func TestExecCleanupHoldMainFailed(t *testing.T) {
	wasm := cleanholdWasm(t) // no sets: the pre-change binary
	const run = "-test.run=^TestTempDirWork$"
	_, out, rep := runExec(t, cleanholdDir, wasm, map[string]string{
		"MANGOSIM_OUT": t.TempDir(), "MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULT_RATE": "1", "MANGOSIM_SEEDS": "1:200", "MANGOSIM_J": "8",
	}, run)
	tt := testByName(rep, "TestTempDirWork")
	if tt == nil {
		t.Fatalf("no TestTempDirWork row\n%s", out)
	}
	failed := 0
	for _, r := range tt.Seeds {
		if r.Class != clsPass {
			failed++
		}
	}
	if failed < 100 {
		t.Fatalf("only %d of %d seeds failed on the unheld removal; the fixture's %d files must draw one on most seeds\n%s", failed, len(tt.Seeds), len(tt.Seeds), out)
	}
	// The failure's block is the testing package's own RemoveAll cleanup
	// error: the shown seed's output names it.
	if !strings.Contains(out, "TempDir RemoveAll cleanup") {
		t.Errorf("no shown seed names the RemoveAll cleanup error\n%s", out)
	}
	if tt.Tag != tagFaultSurfaced {
		t.Errorf("tag %q, want fault-surfaced: the one failing block names the injected error", tt.Tag)
	}
	// The summary's second line is what this change exists for: a test that
	// never calls Setup, most of whose seeds stopped on an injected error.
	if !strings.Contains(tt.SetupNote, "stopped on an injected error") {
		t.Errorf("setup line %q, want the injected-error line", tt.SetupNote)
	}
}

// TestExecCleanupHoldSameOps: the body's faults fire at the same ops as
// before the change. TestTempDirFaultFail runs on both binaries (its body is
// identical, the writers' ops end at cleanholdLastBodyOp); on the plain
// binary the held-span faults join them, so its plan is the with-set plan's
// body events plus the removal's own. Every faulted seed's with-set events
// must equal the plain plan's events at body ops — kind and op index, the
// draws being per op in order — and at least one plain plan must hold a
// fault past the body (the removal faulted unheld). A faulted seed of the
// with-set run replays identically, from its trace and from its fault plan.
func TestExecCleanupHoldSameOps(t *testing.T) {
	hold := cleanholdWasm(t, stdoverlay.Cleanup)
	plain := cleanholdWasm(t)
	const run = "-test.run=^TestTempDirFaultFail$"
	env := func() map[string]string {
		return map[string]string{"MANGOSIM_OUT": t.TempDir(), "MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULT_RATE": "1", "MANGOSIM_SEEDS": "1:10", "MANGOSIM_J": "4"}
	}
	_, outH, repH := runExec(t, cleanholdDir, hold, env(), run)
	_, outP, repP := runExec(t, cleanholdDir, plain, env(), run)
	ttH, ttP := testByName(repH, "TestTempDirFaultFail"), testByName(repP, "TestTempDirFaultFail")
	if ttH == nil || ttP == nil {
		t.Fatalf("no TestTempDirFaultFail row\n%s\n%s", outH, outP)
	}
	bySeed := func(tt *execTest) map[uint64]*execRecord {
		m := map[uint64]*execRecord{}
		for i := range tt.Seeds {
			m[tt.Seeds[i].Seed] = &tt.Seeds[i]
		}
		return m
	}
	H, P := bySeed(ttH), bySeed(ttP)
	opFaults := func(planPath string) map[int]string {
		t.Helper()
		if planPath == "" {
			t.Fatal("no fault plan to read")
		}
		b, err := os.ReadFile(planPath)
		if err != nil {
			t.Fatal(err)
		}
		plan, _, err := host.ParsePlan(b)
		if err != nil {
			t.Fatal(err)
		}
		m := map[int]string{}
		for _, e := range plan.Faults {
			if host.IsOpFault(e.Kind) {
				m[e.Op] = e.Kind
			}
		}
		return m
	}
	pastBody := 0
	for seed, hp := range H {
		pp, ok := P[seed]
		if !ok || pp.FaultPlan == "" || hp.FaultPlan == "" {
			continue // a seed the plain binary timed out on, or no plan: skip
		}
		ph, ppop := opFaults(hp.FaultPlan), opFaults(pp.FaultPlan)
		// The with-set run's faults all lie in the body (the held removal drew
		// nothing), so its highest op is the shared body's last faulted op:
		// the plain plan's events at and below it must be exactly these, and
		// anything above it on the plain plan is the removal faulting unheld.
		maxHeld := -1
		for op := range ph {
			if op > maxHeld {
				maxHeld = op
			}
		}
		for op, kind := range ph {
			if ppop[op] != kind {
				t.Errorf("seed %d: op %d is %q on the with-set run, %q on the plain run's plan: the body's draws moved", seed, op, kind, ppop[op])
			}
		}
		for op, kind := range ppop {
			if op <= maxHeld {
				if ph[op] != kind {
					t.Errorf("seed %d: op %d is %q on the plain run's plan but %q on the with-set run: the body's draws moved", seed, op, kind, ph[op])
				}
				continue
			}
			pastBody++
		}
	}
	if pastBody == 0 {
		t.Errorf("no plain plan holds a fault past the with-set run's last op: the removal was never faulted unheld\n%s", outP)
	}
	// One faulted seed replays identically, from its trace and its plan.
	var rec *execRecord
	for _, r := range ttH.Seeds {
		if r.Class == clsFaultFail && r.Trace != "" {
			rec = &r
			break
		}
	}
	if rec == nil {
		t.Fatalf("no fault-fail seed to replay\n%s", outH)
	}
	replayIdentical(t, cleanholdDir, hold, rec, "TestTempDirFaultFail")
}

// TestExecCleanupHoldOwnRemoves: the fixture's own removes (in the body and
// in a t.Cleanup) stay window ops beside the hold: with
// MANGOSIM_FAULTS_MIN=1 the forced fault falls on the body's first op, the
// first remove, and the fixture fails the seed if it did not. The seed
// passes and carries the forced fault; it calls crashtest.Setup, so setup is
// true (and no summary line fires on a passing test).
func TestExecCleanupHoldOwnRemoves(t *testing.T) {
	wasm := cleanholdWasm(t, stdoverlay.Cleanup)
	const run = "-test.run=^TestTempDirOwnRemoves$"
	_, out, rep := runExec(t, cleanholdDir, wasm, map[string]string{
		"MANGOSIM_OUT": t.TempDir(), "MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULT_RATE": "1", "MANGOSIM_SEEDS": "1:5", "MANGOSIM_FAULTS_MIN": "1",
	}, run)
	tt := testByName(rep, "TestTempDirOwnRemoves")
	if tt == nil {
		t.Fatalf("no TestTempDirOwnRemoves row\n%s", out)
	}
	if tt.Rollup != rollStablePass {
		t.Errorf("roll-up %s (%s), want stable-pass\n%s", tt.Rollup, tt.Reason, out)
	}
	for _, r := range tt.Seeds {
		if r.Class != clsPass {
			t.Errorf("seed %d: class %s (%s), want pass", r.Seed, r.Class, r.Reason)
		}
		if r.FaultsInjected < 1 {
			t.Errorf("seed %d: %d faults injected, want the forced fault on the test's own remove", r.Seed, r.FaultsInjected)
		}
		if !r.Setup {
			t.Errorf("seed %d: setup %v, want true (the fixture calls crashtest.Setup)", r.Seed, r.Setup)
		}
	}
}

// TestExecCleanupHoldOverlap: the clean-up hold and a crashtest.Setup hold
// open together across parallel subtests. The overlap test's strict writes
// run while both holds are open, so the whole run draws nothing — any window
// a wrongly-timed release opened would fault them. The parallel test's
// subtests hold their own TempDirs and still draw the body's faults.
func TestExecCleanupHoldOverlap(t *testing.T) {
	wasm := cleanholdWasm(t, stdoverlay.Cleanup)
	const run = "-test.run=^TestCleanupDuringSetup$|^TestTempDirParallel$"
	_, out, rep := runExec(t, cleanholdDir, wasm, map[string]string{
		"MANGOSIM_OUT": t.TempDir(), "MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULT_RATE": "1", "MANGOSIM_SEEDS": "1:3", "MANGOSIM_J": "2",
	}, run)
	tt := testByName(rep, "TestCleanupDuringSetup")
	if tt == nil {
		t.Fatalf("no TestCleanupDuringSetup row\n%s", out)
	}
	for _, r := range tt.Seeds {
		if r.Class != clsPass {
			t.Errorf("overlap seed %d: class %s (%s), want pass", r.Seed, r.Class, r.Reason)
		}
		if r.FaultsInjected != 0 {
			t.Errorf("overlap seed %d: %d faults injected, want 0: both holds kept the window closed to the end", r.Seed, r.FaultsInjected)
		}
		if !r.Setup {
			t.Errorf("overlap seed %d: setup %v, want true", r.Seed, r.Setup)
		}
	}
	tp := testByName(rep, "TestTempDirParallel")
	if tp == nil {
		t.Fatalf("no TestTempDirParallel row\n%s", out)
	}
	for _, r := range tp.Seeds {
		if r.Class == clsPass {
			if r.FaultsInjected == 0 {
				t.Errorf("parallel seed %d: no fault injected, want the body's draws", r.Seed)
			}
			continue
		}
		// A failing parallel seed can only be testing's own unretied TempDir
		// creation (the hold covers the removal): its trace must name that
		// and never the RemoveAll cleanup.
		if r.Trace == "" {
			t.Errorf("parallel seed %d: class %s with no trace", r.Seed, r.Class)
			continue
		}
		body := traceBody(t, r.Trace)
		if !strings.Contains(string(body), "TempDir: mkdir") || strings.Contains(string(body), "TempDir RemoveAll cleanup") {
			t.Errorf("parallel seed %d: class %s, want testing's TempDir creation and not the held removal", r.Seed, r.Class)
		}
	}
}

// TestExecCleanupHoldNoTempDirAB: a test that never calls t.TempDir gives
// the same classes and the same trace bodies on a plain build and on a build
// with the set — seeds 1:20 under the disk profile, and a seed with faults
// off (no new trace line). Mutants: the hold firing without a TempDir, or
// the marker import moving anything, moves a body here.
func TestExecCleanupHoldNoTempDirAB(t *testing.T) {
	hold := cleanholdWasm(t, stdoverlay.Cleanup)
	plain := cleanholdWasm(t)
	const run = "-test.run=^TestNoTempDirFail$"
	compare := func(env map[string]string, seeds string) {
		t.Helper()
		_, outH, repH := runExec(t, cleanholdDir, hold, withSeeds(env, seeds), run)
		_, outP, repP := runExec(t, cleanholdDir, plain, withSeeds(env, seeds), run)
		tH, tP := testByName(repH, "TestNoTempDirFail"), testByName(repP, "TestNoTempDirFail")
		if tH == nil || tP == nil {
			t.Fatalf("no TestNoTempDirFail row\n%s\n%s", outH, outP)
		}
		body := func(rec *execRecord) []byte {
			t.Helper()
			if rec.Trace == "" {
				t.Fatalf("seed %d (%s): no trace recorded", rec.Seed, rec.Class)
			}
			b, err := os.ReadFile(rec.Trace)
			if err != nil {
				t.Fatal(err)
			}
			_, body, err := host.ReadTraceFile(b, host.TraceForView)
			if err != nil {
				t.Fatal(err)
			}
			return body
		}
		for i := range tH.Seeds {
			h, p := &tH.Seeds[i], &tP.Seeds[i]
			if h.Class != p.Class {
				t.Errorf("seed %d: class %s with the set, %s without", h.Seed, h.Class, p.Class)
			}
			hb, pb := body(h), body(p)
			if !bytes.Equal(hb, pb) {
				t.Errorf("seed %d: the trace body differs between the builds (%d vs %d bytes)", h.Seed, len(hb), len(pb))
			}
		}
	}
	compare(map[string]string{"MANGOSIM_OUT": t.TempDir(), "MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULT_RATE": "1", "MANGOSIM_J": "8"}, "1:20")
	compare(map[string]string{"MANGOSIM_OUT": t.TempDir(), "MANGOSIM_FAULTS": "none"}, "1:1")
}

func withSeeds(env map[string]string, seeds string) map[string]string {
	e := map[string]string{}
	for k, v := range env {
		e[k] = v
	}
	e["MANGOSIM_SEEDS"] = seeds
	return e
}
