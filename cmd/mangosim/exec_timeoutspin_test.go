package main

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// spinyieldExecDir is the exec fixture for the wall-timeout spin reason
// (testdata/exec/spinyield): a guest that spin-waits with a 20us sleep a
// turn (many steps, the clock barely moving) and a control that sleeps 2ms a
// turn (only slow).
const spinyieldExecDir = "testdata/exec/spinyield"

// spinReasonRe is the whole reason of a yield-spin seed under
// MANGOSIM_TIMEOUT=500ms: the measured window (virtual advance over the step
// count and the wall span), both hypotheses, and the most-run node. The
// fixture's steps are 20us sleeps, so its window always advanced (20us a
// step) and the reason must spell the advance, never "did not advance"; the
// guest's function is never named, because a stopped wasm guest exposes no
// stack (host/spinwatch.go), and the node is named as a node.
var spinReasonRe = regexp.MustCompile(`^wall timeout 500ms \(MANGOSIM_TIMEOUT\): virtual time advanced (\d+(\.\d+)?(ns|µs|ms|s)) over the last (\d+) steps \((\d+(\.\d+)?(ns|µs|ms|s)) of wall\): a spin-wait, or work that never waits on a timer; the most-run node was (n\d+\.\d+)$`)

// busyReasonRe is the whole reason the busy fixture (TestBusyHandoff, run
// with MANGOSIM_SPIN_YIELD=20us so the host's forced wait makes it
// stoppable in many steps) must produce: the measured window - virtual
// advance (or none) over the last spinWinSteps steps, and their wall span -
// then both hypotheses, and the most-run node. No verdict word: the host
// sees nodes' steps, not guest goroutines or channels, so it cannot tell a
// spin-wait from CPU-bound work that never waits on a timer, and the reason
// must not claim one (exec_classify.go wallTimeoutReason).
var busyReasonRe = regexp.MustCompile(`^wall timeout 15s \(MANGOSIM_TIMEOUT\): virtual time (?:(?:advanced) (\d+(\.\d+)?(ns|µs|ms|s))|(?:did not advance)) over the last 1024 steps \((\d+(\.\d+)?(ns|µs|ms|s)) of wall\): a spin-wait, or work that never waits on a timer; the most-run node was (n\d+\.\d+)$`)

// TestExecWallTimeoutSpinReason pins the wall-timeout reason of a guest
// whose window measures flat and of a slow but progressing one, at the same
// class and exit code as before (only the reason text changed): the flat
// window's reason carries the measured parts and both hypotheses, the
// sleeper's stays today's "the guest did not finish", and the CPU-bound
// counter-case is never called spinning.
func TestExecWallTimeoutSpinReason(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, spinyieldExecDir))
	env := map[string]string{
		"MANGOSIM_SEEDS":           "1:1",
		"MANGOSIM_TIMEOUT":         "500ms",
		"MANGOSIM_TIMEOUT_PREEMPT": "1",
	}
	t.Run("spin", func(t *testing.T) {
		rc, out, rep := runExec(t, spinyieldExecDir, wasm, env, "-test.run=^TestYieldSpin$")
		tt := testByName(rep, "TestYieldSpin")
		if rc != 1 || tt == nil || tt.Rollup != rollTimeout || len(tt.Seeds) != 1 || tt.Seeds[0].Class != clsTimeout {
			t.Fatalf("rc=%d %+v, want rc=1 and a timeout seed\n%s", rc, tt, out)
		}
		reason := tt.Seeds[0].Reason
		if !spinReasonRe.MatchString(reason) {
			t.Fatalf("reason %q does not match the measured-facts shape\n%s", reason, out)
		}
		for _, part := range []string{
			"virtual time advanced ",
			" over the last 1024 steps (",
			" of wall): a spin-wait, or work that never waits on a timer",
			"the most-run node was n0.0",
		} {
			if !strings.Contains(reason, part) {
				t.Errorf("reason %q does not name %q", reason, part)
			}
		}
		if strings.Contains(reason, "spinning") {
			t.Errorf("reason %q claims spinning; a flat window is a measurement, not a verdict", reason)
		}
	})
	t.Run("progress", func(t *testing.T) {
		rc, out, rep := runExec(t, spinyieldExecDir, wasm, env, "-test.run=^TestSleepProgress$")
		tt := testByName(rep, "TestSleepProgress")
		if rc != 1 || tt == nil || tt.Rollup != rollTimeout || len(tt.Seeds) != 1 || tt.Seeds[0].Class != clsTimeout {
			t.Fatalf("rc=%d %+v, want rc=1 and a timeout seed\n%s", rc, tt, out)
		}
		// Same class, same text as before the spin report: its waits are
		// real milliseconds, so the progress check keeps it out of the
		// spinning text.
		want := "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish"
		if got := tt.Seeds[0].Reason; got != want {
			t.Errorf("reason %q, want %q", got, want)
		}
	})
	// The counter-case (round 2, review item 1): CPU-bound work with
	// goroutine handoffs and no timers, stopped by the timeout, must not be
	// called spinning. Its window is full and its clock barely moved, so the
	// report fires - as the measured facts and both hypotheses, never the
	// verdict word.
	t.Run("busy", func(t *testing.T) {
		benv := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "15s",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
			"MANGOSIM_SPIN_YIELD":      "20us",
		}
		rc, out, rep := runExec(t, spinyieldExecDir, wasm, benv, "-test.run=^TestBusyHandoff$")
		tt := testByName(rep, "TestBusyHandoff")
		if rc != 1 || tt == nil || tt.Rollup != rollTimeout || len(tt.Seeds) != 1 || tt.Seeds[0].Class != clsTimeout {
			t.Fatalf("rc=%d %+v, want rc=1 and a timeout seed\n%s", rc, tt, out)
		}
		reason := tt.Seeds[0].Reason
		if !busyReasonRe.MatchString(reason) {
			t.Fatalf("reason %q does not match the measured-facts shape\n%s", reason, out)
		}
		if strings.Contains(reason, "spinning") {
			t.Errorf("reason %q claims spinning; the host cannot tell a spin-wait from work that never waits on a timer", reason)
		}
		for _, part := range []string{
			"over the last 1024 steps",
			"a spin-wait, or work that never waits on a timer",
			"the most-run node was n0.0",
		} {
			if !strings.Contains(reason, part) {
				t.Errorf("reason %q does not name %q", reason, part)
			}
		}
	})
}
