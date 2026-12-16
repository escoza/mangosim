package main

// Tests of crashtest.Setup under mangosim exec: the fault window the setup
// holds closed (fixture testdata/exec/setuphold), the per-seed record, the
// two summary lines and their boundaries, and that a Setup-only import does
// not make the run a crash run (the posix disk stays).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// setupholdDir is the crashtest.Setup fixture package, its own directory so
// the shared fixtures' mounts stay as pinned.
const setupholdDir = "testdata/exec/setuphold"

// TestExecSetupHoldSetupSurvives: the setup holds the faults off: 20 of 20
// seeds pass it (no seed's reason names a setup write), the work after it
// takes a fault on at least 15 of them, and the run is not a crash run (the
// Setup import alone keeps the posix disk, so the faults label names no
// MANGOSIM_FS). Mutants: the hold not lifting (every seed unfaulted), the
// defer removed (faults inside the setup fail it), and Setup's import
// triggering the ext4 default.
func TestExecSetupHoldSetupSurvives(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, setupholdDir))
	const run = "-test.run=^TestSetupWork$"
	_, out, rep := runExec(t, setupholdDir, wasm, map[string]string{
		"MANGOSIM_OUT": t.TempDir(), "MANGOSIM_FAULTS": "disk", "MANGOSIM_SEEDS": "1:20", "MANGOSIM_J": "8",
	}, run)
	tt := testByName(rep, "TestSetupWork")
	if tt == nil {
		t.Fatalf("no TestSetupWork row\n%s", out)
	}
	if rep.Faults != "disk" {
		t.Errorf("faults label %q, want \"disk\": the Setup import alone must not make the run a crash run (no [MANGOSIM_FS=...])", rep.Faults)
	}
	faulted := 0
	for _, r := range tt.Seeds {
		if !r.Setup {
			t.Errorf("seed %d: setup %v, want true (the fixture calls crashtest.Setup)", r.Seed, r.Setup)
		}
		if r.SetupEnd {
			t.Errorf("seed %d: setup_end, want false (the setup returned)", r.Seed)
		}
		if strings.Contains(r.Reason, "setup write") {
			t.Errorf("seed %d: %s (%s): the setup took a fault the hold should have kept off", r.Seed, r.Class, r.Reason)
		}
		if r.Class != clsPass {
			t.Errorf("seed %d: class %s (%s), want pass (the setup holds the faults off and the work absorbs them)", r.Seed, r.Class, r.Reason)
		}
		if r.FaultsInjected > 0 {
			faulted++
		}
	}
	if faulted < 15 {
		t.Errorf("%d of %d seeds took a fault after the setup, want at least 15", faulted, len(tt.Seeds))
	}
	if tt.SetupNote != "" {
		t.Errorf("setup line %q, want none (no seed ended inside Setup)", tt.SetupNote)
	}
}

// TestExecSetupHoldNoSetupDies: the same fixture shape with no Setup: most
// seeds' setup dies on an injected error the test's own check reports (the
// fault-surfaced tag), which is what the second setup line names. A faulted
// seed replays identically, from its trace and from its fault plan. Mutants:
// the half-of-seeds comparison off by one (the boundary tests), and the tag
// or the skip reading the wrong field.
func TestExecSetupHoldNoSetupDies(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, setupholdDir))
	const run = "-test.run=^TestNoSetupWork$"
	outDir := t.TempDir()
	_, out, rep := runExec(t, setupholdDir, wasm, map[string]string{
		"MANGOSIM_OUT": outDir, "MANGOSIM_FAULTS": "disk", "MANGOSIM_SEEDS": "1:20", "MANGOSIM_J": "8",
	}, run)
	tt := testByName(rep, "TestNoSetupWork")
	if tt == nil {
		t.Fatalf("no TestNoSetupWork row\n%s", out)
	}
	if tt.Rollup != rollFaultFail || tt.Tag != tagFaultSurfaced {
		t.Errorf("roll-up %s tag %q, want fault-fail (fault-surfaced)", tt.Rollup, tt.Tag)
	}
	if tt.SetupNote == "" {
		t.Fatalf("no setup line for a test most of whose seeds died on an injected error\n%s", out)
	}
	if !strings.Contains(out, tt.SetupNote+"\n") {
		t.Errorf("the summary lacks the setup line %q\n%s", tt.SetupNote, out)
	}
	// The line is in report.md too, and in report.json as the test's field.
	b, err := os.ReadFile(filepath.Join(execPkgOut(t, outDir, setupholdDir), "report.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), tt.SetupNote) {
		t.Error("report.md lacks the setup line")
	}
	if rep.Tests[0].SetupNote == "" {
		t.Error("report.json lacks the test's setup_note")
	}
	for _, r := range tt.Seeds {
		if r.Setup {
			t.Errorf("seed %d: setup, want false (the fixture calls no Setup)", r.Seed)
		}
	}
	// A faulted seed (one with a trace: only non-pass runs write one) replays
	// identically, from its trace and from its fault plan.
	rec := firstSeed(tt, clsFaultFail)
	if rec == nil {
		t.Fatalf("no fault-fail seed to replay\n%s", out)
	}
	replayIdentical(t, setupholdDir, wasm, rec, "TestNoSetupWork")
}

// TestExecSetupHoldEndings: the endings a hold can end a seed with (t.Fatal,
// t.Skip, a panic, a timeout inside the setup), five seeds each: each test's
// line fires, each seed's flags say so, and a setup that returned (nested,
// parallel) fires no line and carries no end flag. The timeout seed is a run
// the host stopped inside the hold (MANGOSIM_VIRTUAL_LIMIT), whose flags come
// from the StoppedError. Mutants: SetupBreak read off the wrong field (die,
// skip, panic), SetupEnd off a stopped run (timeout), the hold not lifting on
// a Goexit (the die and skip seeds would read setup_end).
func TestExecSetupHoldEndings(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, setupholdDir))
	const run = "-test.run=^TestSetup(Die|Skip|Panic|Timeout|Nested|Parallel)$|^TestPanicNoSetup$"
	_, out, rep := runExec(t, setupholdDir, wasm, map[string]string{
		"MANGOSIM_OUT": t.TempDir(), "MANGOSIM_FAULTS": "disk", "MANGOSIM_SEEDS": "1:5", "MANGOSIM_VIRTUAL_LIMIT": "5s",
	}, run)
	for name, want := range map[string]struct {
		class  string
		end    bool
		brk    bool
		skip   bool
		note   bool
		reason string
		setup  bool
	}{
		"TestSetupDie":      {class: clsFail, brk: true, note: true, reason: "setup died", setup: true},
		"TestSetupSkip":     {class: clsInconclusive, brk: true, skip: true, note: true, setup: true},
		"TestSetupPanic":    {class: clsFail, brk: true, note: true, reason: "boom in setup", setup: true},
		"TestSetupTimeout":  {class: clsTimeout, end: true, note: true, setup: true},
		"TestSetupNested":   {class: clsPass, setup: true},
		"TestSetupParallel": {class: clsPass, setup: true},
		"TestPanicNoSetup":  {class: clsFail, setup: false},
	} {
		tt := testByName(rep, name)
		if tt == nil {
			t.Errorf("no %s row\n%s", name, out)
			continue
		}
		for _, r := range tt.Seeds {
			if r.Class != want.class {
				t.Errorf("%s seed %d: class %s (%s), want %s", name, r.Seed, r.Class, r.Reason, want.class)
			}
			if r.SetupEnd != want.end {
				t.Errorf("%s seed %d: setup_end %v, want %v", name, r.Seed, r.SetupEnd, want.end)
			}
			if r.SetupBreak != want.brk {
				t.Errorf("%s seed %d: setup_break %v, want %v", name, r.Seed, r.SetupBreak, want.brk)
			}
			if r.Skipped != want.skip {
				t.Errorf("%s seed %d: skipped %v, want %v", name, r.Seed, r.Skipped, want.skip)
			}
			if r.Setup != want.setup {
				t.Errorf("%s seed %d: setup %v, want %v", name, r.Seed, r.Setup, want.setup)
			}
		}
		if want.note != (tt.SetupNote != "") {
			t.Errorf("%s: setup line %q, want one: %v", name, tt.SetupNote, want.note)
		}
	}
	// The fired lines are on stdout, once per test, never per seed.
	if got := strings.Count(out, "ended inside crashtest.Setup"); got != 4 {
		t.Errorf("%d setup lines on stdout, want 4 (die, skip, panic, timeout):\n%s", got, out)
	}
	// B3: a panic out of Setup reads like the same panic with no Setup. Each
	// test's shown output (exec prints one shown seed per test) carries one
	// panic line, and the two lines are the same — testing's own
	// "[recovered, repanicked]" marker included: tRunner adds it to any
	// panicking test, Setup or not; Setup recovers nothing.
	var panicLines []string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimLeft(l, " "), "panic: boom in setup") {
			panicLines = append(panicLines, strings.TrimLeft(l, " "))
		}
	}
	if len(panicLines) != 2 || panicLines[0] != panicLines[1] {
		t.Errorf("the two panics' shown lines %q, want the same line twice: Setup changed the failure text", panicLines)
	}
}

// TestExecSetupHoldNoFaultsNoLine: the second line needs a fault profile: a
// run with none prints none, whatever the seeds did (adversarial: the same
// fixture, faults none, the unheld test passing).
func TestExecSetupHoldNoFaultsNoLine(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, setupholdDir))
	_, out, rep := runExec(t, setupholdDir, wasm, map[string]string{
		"MANGOSIM_OUT": t.TempDir(), "MANGOSIM_FAULTS": "none", "MANGOSIM_SEEDS": "1:5",
	}, "-test.run=^TestSetupWork$")
	if tt := testByName(rep, "TestSetupWork"); tt == nil || tt.SetupNote != "" {
		t.Errorf("faults none: setup line %q, want none\n%s", ttSetupNote(tt), out)
	}
	if strings.Contains(out, "crashtest.Setup") && strings.Contains(out, "seeds of") {
		t.Errorf("faults none: a setup line on stdout:\n%s", out)
	}
}

func ttSetupNote(tt *execTest) string {
	if tt == nil {
		return "<no test>"
	}
	return tt.SetupNote
}

// setupcrashDir is the crash-order fixture, its own package so the setuphold
// binary imports no crash_arm.
const setupcrashDir = "testdata/exec/setupcrash"

// TestExecSetupCrashOrders: a CrashRecover on both sides of a Setup keeps
// its power loss under MANGOSIM_FAULTS=none (rule 7: the hold does not stop
// what the helper asks for); the run crashes at every seed.
func TestExecSetupCrashOrders(t *testing.T) {
	wasmCrash := buildTestWasm(t, filepath.Join(testWd, setupcrashDir))
	_, out, rep := runExec(t, setupcrashDir, wasmCrash, map[string]string{
		"MANGOSIM_OUT": t.TempDir(), "MANGOSIM_FAULTS": "none", "MANGOSIM_SEEDS": "1:3",
	}, "-test.run=^TestSetupAroundCrash$|^TestCrashAroundSetup$")
	for _, name := range []string{"TestSetupAroundCrash", "TestCrashAroundSetup"} {
		tt := testByName(rep, name)
		if tt == nil {
			t.Fatalf("no %s row\n%s", name, out)
		}
		for _, r := range tt.Seeds {
			if !strings.Contains(r.FaultKinds, host.FCrashPoint) {
				t.Errorf("%s seed %d: fault kinds %q, want a crash-point: the hold stopped the helper's power loss", name, r.Seed, r.FaultKinds)
			}
			if r.Class != clsPass {
				t.Errorf("%s seed %d: class %s (%s), want pass (the store syncs its acks)", name, r.Seed, r.Class, r.Reason)
			}
		}
	}
}

// TestSetupImportIsNotCrashImport: the fixture imports mangosim.setup_hold
// and none of the crash scope: a Setup-only binary is not a crash test, so
// its disk stays posix (execCrashFSDefault keys on crash_arm alone).
func TestSetupImportIsNotCrashImport(t *testing.T) {
	wasmBytes, err := readWasm(buildTestWasm(t, filepath.Join(testWd, setupholdDir)))
	if err != nil {
		t.Fatal(err)
	}
	imp, err := fastImportNames(wasmBytes)
	if err != nil {
		t.Fatal(err)
	}
	if !imp["mangosim.setup_hold"] {
		t.Fatal("the fixture imports no setup_hold; it must call crashtest.Setup")
	}
	if hasCrashHelper(imp) {
		t.Error("a Setup-only binary reads as a crash helper: its disk would follow ext4")
	}
}

// TestSetupNoteBoundaries: both lines' thresholds, at the exact boundary and
// one past it, and their guards (a Setup-calling test never earns line two;
// a profile-off run earns none; four seeds earn none however they end).
// Mutants: each half-of-seeds comparison off by one.
func TestSetupNoteBoundaries(t *testing.T) {
	pass := execRecord{Class: clsPass}
	inSetup := execRecord{Class: clsFail, Setup: true, SetupBreak: true}
	surfaced := execRecord{Class: clsFaultFail, Tag: tagFaultSurfaced, FaultsInjected: 1}
	skipFaulted := execRecord{Class: clsInconclusive, Skipped: true, FaultsInjected: 1}
	mk := func(n int, r execRecord) []execRecord {
		recs := make([]execRecord, n)
		for i := range recs {
			recs[i] = r
		}
		return recs
	}
	line1 := "ended inside crashtest.Setup"
	line2 := "stopped on an injected error"
	for _, c := range []struct {
		name string
		tt   execTest
		on   bool // a fault profile is on
		want string
	}{
		{"4 seeds all in setup, no line", execTest{Name: "T", Seeds: mk(4, inSetup)}, true, ""},
		{"5 seeds 2 in setup, no line", execTest{Name: "T", Seeds: append(mk(2, inSetup), mk(3, pass)...)}, true, ""},
		{"5 seeds 3 in setup, line one", execTest{Name: "T", Seeds: append(mk(3, inSetup), mk(2, pass)...)}, true, line1},
		{"20 seeds 10 in setup, no line", execTest{Name: "T", Seeds: append(mk(10, inSetup), mk(10, pass)...)}, true, ""},
		{"20 seeds 11 in setup, line one", execTest{Name: "T", Seeds: append(mk(11, inSetup), mk(9, pass)...)}, true, line1},
		{"setup returned, no line", execTest{Name: "T", Seeds: mk(5, execRecord{Class: clsFail, Setup: true})}, true, ""},
		{"end-only counts, even passing", execTest{Name: "T", Seeds: append(mk(3, execRecord{Class: clsFail, Setup: true, SetupEnd: true}), mk(2, pass)...)}, true, line1},
		{"5 surfaced of 5, line two", execTest{Name: "T", Seeds: mk(5, surfaced)}, true, line2},
		{"2 surfaced of 5, no line", execTest{Name: "T", Seeds: append(mk(2, surfaced), mk(3, pass)...)}, true, ""},
		{"3 surfaced of 5, line two", execTest{Name: "T", Seeds: append(mk(3, surfaced), mk(2, pass)...)}, true, line2},
		{"6 seeds 3 surfaced, no line", execTest{Name: "T", Seeds: append(mk(3, surfaced), mk(3, pass)...)}, true, ""},
		{"skips count for line two", execTest{Name: "T", Seeds: append(mk(3, skipFaulted), mk(2, pass)...)}, true, line2},
		{"a skip with no fault does not", execTest{Name: "T", Seeds: append(mk(3, execRecord{Class: clsInconclusive, Skipped: true}), mk(2, pass)...)}, true, ""},
		{"profile off, no line two", execTest{Name: "T", Seeds: mk(5, surfaced)}, false, ""},
		{"setup calls, never line two", execTest{Name: "T", Seeds: append(mk(3, inSetup), mk(2, surfaced)...)}, true, line1},
	} {
		got := setupNote(&c.tt, c.on)
		switch {
		case c.want == "" && got != "":
			t.Errorf("%s: line %q, want none", c.name, got)
		case c.want != "" && !strings.Contains(got, c.want):
			t.Errorf("%s: line %q, want one naming %q", c.name, got, c.want)
		}
	}
}
