package main

// MANGOSIM_CLOCK_STEP (host.Config.ClockStep): the option and its default
// (execClockStepDefault, 1ns, on), the one builder, the header key
// exec.clock_step written when on, the replay read-back (an absent key is the
// recorded off, so a trace recorded before the default replays to its own
// hash), and the replay line (the knob named only when the recorded step
// differs from the default). The fixture is clockspin: TestSpin spins on the
// clock for 1ms of its own time, capped at 200000 reads, then sleeps 10ms
// when the clock ended the spin and 20ms when the cap did, so a step big
// enough to end the spin earlier moves the trace, and a replay that ignored
// the header would run the other branch and not be the identical trace.

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

// clocksleepDir is the pure-sleep fixture of the body measurement below.
const clocksleepDir = "testdata/exec/clocksleep"

// TestExecClockStepOptions: MANGOSIM_CLOCK_STEP is a duration >= 0; unset is
// the default (1ns, on) and 0 is off; anything else is refused at the edge,
// naming the variable (R3). The one builder (R1) carries it into
// host.Config.ClockStep, and the plan's spec carries the option into that
// builder.
func TestExecClockStepOptions(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == "MANGOSIM_CLOCK_STEP" {
				return v
			}
			return ""
		}
	}
	for v, want := range map[string]time.Duration{
		"":     time.Nanosecond, // unset is the default, on
		"0":    0,
		"0s":   0,
		"1ns":  time.Nanosecond,
		"10ns": 10 * time.Nanosecond,
		"5us":  5 * time.Microsecond,
	} {
		o, err := execOptions(env(v))
		if err != nil || o.clockStep != want {
			t.Errorf("%q: %v, %v; want %v", v, o.clockStep, err, want)
		}
	}
	for _, v := range []string{"-1ns", "-1us", "fast", "5", "1"} {
		if _, err := execOptions(env(v)); err == nil || !strings.Contains(err.Error(), "MANGOSIM_CLOCK_STEP") {
			t.Errorf("%q: %v, want a MANGOSIM_CLOCK_STEP error", v, err)
		}
	}
	// the one builder (R1) carries the step into host.Config, and the plan's
	// spec (what the checked and the worker's config are built from) carries
	// the option into it
	for _, d := range []time.Duration{0, time.Nanosecond, 10 * time.Nanosecond} {
		if cfg := execHostConfig(context.Background(), host.DefaultCompiler(), false, execHostSpec{clockStep: d, crash: host.CrashSeeded}, 1, nil, "", nil, nil, nil, nil); cfg.ClockStep != d {
			t.Errorf("execHostConfig: ClockStep %v, want %v", cfg.ClockStep, d)
		}
	}
	if sp := (&execPlan{o: &execOpts{clockStep: 10 * time.Nanosecond}}).spec(host.CrashSeeded); sp.clockStep != 10*time.Nanosecond {
		t.Errorf("execPlan.spec: clockStep %v, want 10ns", sp.clockStep)
	}
}

// TestExecClockStepHeader: the trace header records clock_step only when the
// step is on (so a header without the key is the recorded off, exactly what
// every trace recorded before the default has), and a replay reads it back:
// the fixture sleeps by a branch on its own spin, so a replay that ignored
// the header would run the other branch and not be the identical trace. The
// default (unset) records 1ns, and the guest saw the step: 10ns per read
// ends the 1ms spin near 100000 reads, the cap ends it at 200000.
func TestExecClockStepHeader(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a test binary")
	}
	wasm := buildTestWasm(t, filepath.Join(testWd, clockspinDir))
	spinBody := map[string]string{}
	for _, cs := range []string{"", "0", "10ns"} {
		env := map[string]string{"MANGOSIM_SEEDS": "1:3", "MANGOSIM_J": "2"}
		if cs != "" {
			env["MANGOSIM_CLOCK_STEP"] = cs
		}
		_, out, rep := runExec(t, clockspinDir, wasm, env)
		tt := testByName(rep, "TestSpin")
		if tt == nil || tt.Rollup != rollStableFail || tt.Seeds[0].Trace == "" {
			t.Fatalf("step %q: %+v\n%s", cs, tt, out)
		}
		rec := tt.Seeds[0]
		b, err := os.ReadFile(rec.Trace)
		if err != nil {
			t.Fatal(err)
		}
		hdr, _, _ := bytes.Cut(b, []byte("\n"))
		wantKey := map[string]string{"": `"clock_step":"1ns"`, "0": "", "10ns": `"clock_step":"10ns"`}[cs]
		if got := strings.Contains(string(hdr), "clock_step"); got != (wantKey != "") {
			t.Fatalf("step %q: header has clock_step = %v, want %v:\n%s", cs, got, wantKey != "", hdr)
		}
		if wantKey != "" && !strings.Contains(string(hdr), wantKey) {
			t.Fatalf("step %q: header lacks %s:\n%s", cs, wantKey, hdr)
		}
		if n := spunReads(t, string(b)); (cs == "10ns") != (n < 200000) {
			t.Errorf("step %q: the spin ended at %d reads, want the cap 200000 except at 10ns, where the clock ends it earlier", cs, n)
		}
		// the replay, with the knob absent from the environment, is the
		// identical trace; for cs "0" the header holds no clock_step key, so
		// this is a trace recorded before the default, replaying to its own
		// hash (the absent key reads as the recorded off)
		var so, se bytes.Buffer
		if _, _ = replayFile(rec.Trace, "", "", &so, &se); !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
			t.Fatalf("step %q: replay is not the identical trace:\n%s%s", cs, so.String(), se.String())
		}
		spinBody[cs] = rec.TraceSHA256
	}
	// The step's effect on a pure sleeper's body (review round 1, Blocking
	// 2): clocksleep's TestSleeps sleeps 5ms and fails with fixed text, so
	// its trace holds nothing read-derived — no read count, no wall time —
	// and what the step does to it is the sleep's wake time alone. The
	// bodies differ (measured: the wake time shifts, see the hashes in the
	// job log and the clockspin replay above), which is why a header without
	// the key must read as the recorded off: replaying a pre-default trace
	// at 1ns would not reproduce it.
	wasm2 := buildTestWasm(t, filepath.Join(testWd, clocksleepDir))
	sleepBody := map[string]string{}
	for _, cs := range []string{"0", ""} {
		env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_J": "1"}
		if cs != "" {
			env["MANGOSIM_CLOCK_STEP"] = cs
		}
		_, out, rep := runExec(t, clocksleepDir, wasm2, env)
		tt := testByName(rep, "TestSleeps")
		if tt == nil || tt.Rollup != rollStableFail || tt.Seeds[0].Trace == "" {
			t.Fatalf("clocksleep step %q: %+v\n%s", cs, tt, out)
		}
		sleepBody[cs] = tt.Seeds[0].TraceSHA256
	}
	t.Logf("clocksleep trace_sha256: step 0 = %s, default 1ns = %s", sleepBody["0"], sleepBody[""])
	t.Logf("clockspin  trace_sha256: step 0 = %s, default 1ns = %s", spinBody["0"], spinBody[""])
	if sleepBody["0"] == sleepBody[""] {
		t.Errorf("clocksleep: the pure sleeper's body is the same at step 0 (%s) and at the 1ns default (%s); the wake time did not move", sleepBody["0"], sleepBody[""])
	}
	if spinBody["0"] == spinBody[""] {
		t.Errorf("clockspin: the spinning sleeper's body is the same at step 0 (%s) and at the 1ns default (%s)", spinBody["0"], spinBody[""])
	}
}

// spunRE matches the spun N reads TestSpin fails with.
var spunRE = regexp.MustCompile(`spun (\d+) reads`)

// spunReads is the read count TestSpin reached, from the trace (the guest's
// failure line is in it; a record's own output is not in report.json).
func spunReads(t *testing.T, trace string) int {
	t.Helper()
	m := spunRE.FindStringSubmatch(trace)
	if m == nil {
		t.Fatalf("no spun N reads in the trace:\n%s", tailLines([]byte(trace), 15))
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		t.Fatalf("spun %q: %v", m[1], err)
	}
	return n
}

// TestExecClockStepHeaderReader: headerClockStep's split, without a run and
// without a nanosecond shift to hinge on: absent is 0 (the recorded off — a
// trace recorded before the default, or with the step off, replays with the
// frozen clock), the writer's spelling parses to the duration, and every
// other present value is refused (0, a negative one, garbage).
func TestExecClockStepHeaderReader(t *testing.T) {
	if d, err := headerClockStep(host.Header{}); err != nil || d != 0 {
		t.Errorf("absent: %v, %v; want 0", d, err)
	}
	if d, err := headerClockStep(host.Header{Exec: map[string]string{"clock_step": "10ns"}}); err != nil || d != 10*time.Nanosecond {
		t.Errorf("clock_step=10ns: %v, %v; want 10ns", d, err)
	}
	// an explicit empty value reads as absent, as headerWatchdog's does (the
	// writer never writes one)
	if d, err := headerClockStep(host.Header{Exec: map[string]string{"clock_step": ""}}); err != nil || d != 0 {
		t.Errorf("clock_step empty: %v, %v; want 0", d, err)
	}
	for _, v := range []string{"0s", "0", "-1ns", "-5us", "fast", "5", "1ns ", " 1ns", "1nsx"} {
		if d, err := headerClockStep(host.Header{Exec: map[string]string{"clock_step": v}}); err == nil || d != 0 || !strings.Contains(err.Error(), "clock_step") {
			t.Errorf("clock_step=%q: %v, %v; want a refusal naming the key and 0", v, d, err)
		}
	}
	// an unrelated key is not the knob's
	if d, err := headerClockStep(host.Header{Exec: map[string]string{"clock_charge": "1us"}}); err != nil || d != 0 {
		t.Errorf("clock_charge only: %v, %v; want 0", d, err)
	}
}

// TestExecClockStepReplayLine: the replay line a failing seed prints sets
// MANGOSIM_CLOCK_STEP exactly when the recorded step differs from the
// default, which a pasted command runs anyway: a trace recorded at the
// default omits it, a trace recorded with the step off (no header key, as
// every trace recorded before the default) names 0s, and a trace recorded
// with another step names it.
func TestExecClockStepReplayLine(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a test binary and shrinks three traces")
	}
	wasm := buildTestWasm(t, filepath.Join(testWd, faultsDir))
	for _, cs := range []string{"", "0", "10ns"} {
		env := map[string]string{"MANGOSIM_SEEDS": "1:6", "MANGOSIM_J": "2", "MANGOSIM_FAULTS": "net", "MANGOSIM_FAULT_RATE": "1"}
		if cs != "" {
			env["MANGOSIM_CLOCK_STEP"] = cs
		}
		_, out, rep := runExec(t, faultsDir, wasm, env, "-test.run=^TestTCPEcho$")
		tt := testByName(rep, "TestTCPEcho")
		if tt == nil {
			t.Fatalf("step %q: no TestTCPEcho:\n%s", cs, out)
		}
		var rec *execRecord
		for i := range tt.Seeds {
			if s := &tt.Seeds[i]; s.Class == clsFaultFail && s.FaultsInjected >= 2 && s.FaultPlan != "" {
				rec = s
				break
			}
		}
		if rec == nil {
			t.Fatalf("step %q: no fault-fail seed with 2+ faults:\n%s", cs, out)
		}
		var so, se bytes.Buffer
		if rc := shrinkCmd([]string{"-exec", rec.Trace, "-o", filepath.Join(t.TempDir(), "s.json"), "-budget", "40", "-q"}, &so, &se); rc != 0 {
			t.Fatalf("step %q: shrink -exec: rc %d\n%s%s", cs, rc, so.String(), se.String())
		}
		line := so.String()
		want := map[string]string{"": "", "0": " MANGOSIM_CLOCK_STEP=0s ", "10ns": " MANGOSIM_CLOCK_STEP=10ns "}[cs]
		if got := strings.Contains(line, " MANGOSIM_CLOCK_STEP="); got != (want != "") || (want != "" && !strings.Contains(line, want)) {
			t.Errorf("step %q: the replay line sets the step = %v, want %q:\n%s", cs, got, want, line)
		}
	}
}

// boundaryClockTests is examples/boundary's whole test set: the two Sleep
// tests the stable-fail caveat quotes and the three clock fixtures. The
// boundary test below pins the package's roll-ups at the default and at the
// step off by name, and both halves also pin the report's test set to this
// exact list (exec lists the binary's tests before it runs them), so a
// fixture added there, dropped or renamed fails here by name, not only as a
// missing stable-pass.
var boundaryClockTests = []string{
	"TestSleepOvershoots", "TestSleepDeadlineMet", "TestReadsAdvance", "TestMtimeAfterRewrite", "TestEqualSpans",
}

// checkBoundaryTestSet is the set half of the boundary pin: the report's test
// set must be exactly boundaryClockTests. A sixth fixture that passes at both
// steps would otherwise leave every roll-up pin green and the pin would not
// notice the package it pins has grown (review round 1, Blocking 2).
func checkBoundaryTestSet(t *testing.T, rep *execReport, half string) {
	t.Helper()
	got := make([]string, 0, len(rep.Tests))
	for i := range rep.Tests {
		got = append(got, rep.Tests[i].Name)
	}
	want := slices.Clone(boundaryClockTests)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s: the report's test set is %v, want exactly %v (a fixture added to examples/boundary, dropped or renamed)", half, got, want)
	}
}

// TestExecClockStepBoundary: the strict comparisons examples/boundary
// documents pass on every seed at the default step (one read is later than
// the one before, as natively) and fail on every seed with the step off and
// the disk frozen (two reads equal) — the package is the exec-side fixture
// of the default, its README quotes both runs. The disk is frozen with the
// step in the step-off half because the mtime fixture's rewrite is a write:
// the default 8us of write latency would move the clock across it and the
// strict mtime comparison would pass without any step. The step-off half is
// also what keeps the fixtures honest: a fixture relaxed to an inclusive
// comparison (`now.Before(...)` for TestReadsAdvance, `!After` the other way
// for the mtime) passes with the step off too and stops demonstrating
// anything, and this test fails on it. Both halves pin the package's whole
// test set (checkBoundaryTestSet), so a fixture added to examples/boundary
// fails here by name even when it passes at both steps.
func TestExecClockStepBoundary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a test binary")
	}
	wasm := buildTestWasm(t, boundaryDir)
	rc, out, rep := runExec(t, boundaryDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1"})
	if rc != 0 {
		t.Fatalf("exit %d at the default step, want 0:\n%s", rc, out)
	}
	for _, name := range boundaryClockTests {
		if tt := testByName(rep, name); tt == nil || tt.Rollup != rollStablePass {
			t.Errorf("%s: %+v, want stable-pass at the default step\n%s", name, tt, out)
		}
	}
	checkBoundaryTestSet(t, rep, "default step")
	// The step off is the frozen clock: the strict comparisons fail on every
	// seed and the inclusive one holds, as the docs' stable-fail example says.
	// The disk is frozen too (MANGOSIM_WRITE_LAT, MANGOSIM_OP_LAT; the docs'
	// frozen-disk spelling): the mtime fixture's rewrite is a write, and the
	// default 8us of write latency would move the clock across it, so with the
	// disk left at its default that fixture passes at the step off and stops
	// demonstrating the frozen clock.
	rc, out, rep = runExec(t, boundaryDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_CLOCK_STEP": "0",
		"MANGOSIM_WRITE_LAT": "0", "MANGOSIM_OP_LAT": "0"})
	if rc != 1 {
		t.Fatalf("exit %d with MANGOSIM_CLOCK_STEP=0 and the disk frozen, want 1:\n%s", rc, out)
	}
	for _, name := range []string{"TestSleepOvershoots", "TestReadsAdvance", "TestMtimeAfterRewrite", "TestEqualSpans"} {
		if tt := testByName(rep, name); tt == nil || tt.Rollup != rollStableFail {
			t.Errorf("%s: %+v, want stable-fail with the step off", name, tt)
		}
	}
	if tt := testByName(rep, "TestSleepDeadlineMet"); tt == nil || tt.Rollup != rollStablePass {
		t.Errorf("TestSleepDeadlineMet: %+v, want stable-pass with the step off (the inclusive comparison holds on the frozen clock too)", tt)
	}
	checkBoundaryTestSet(t, rep, "step 0")
}
