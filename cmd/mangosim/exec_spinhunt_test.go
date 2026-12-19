package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// End-to-end cases of the pre-merge bug hunt on 3277c2ed8 (scratch
// spinhunt-1208), against real wasip1 fixtures. Each names the bug it pins:
//   - H1 (bug 1): a faulted run whose own ending (a real out-of-bounds wasm
//     trap after a stall, not the memory cap) attribute overwrote with the
//     faults-off baseline's verdict still emits the hint.
//   - H2, H3teardown, H6 (bug 2): no hint once the test has its own verdict
//     (a passing parent behind a child's memory-cap hit, a teardown trap
//     after --- PASS, a t.Error before a trap).
//   - H3, H4, H5, H11 (bug 3): no hint without stall evidence - an immediate
//     trap, an OOM substring only in t.Log output, a finite CPU phase under a
//     tight timeout, a work loop whose short sleeps keep firing.
//   - H7 (bug 4): the hint names the failing stall, not an earlier excused
//     inconclusive record.
//   - H8, H9 (bug 5): TestMain setup and MANGOSIM_SPIN_YIELD must not push a
//     still-stalled run past the hint's reach.
//   - H10, H12 (bug 6): under MANGOSIM_WHOLE=1 the hint is empty and stays
//     empty across -shuffle orders: a whole-binary run has no per-test start
//     that would tell TestMain's reads from the test's, so the clock-read
//     evidence never fires there (review pr77-gemini-r2 claim 2). The
//     per-test H8 keeps the clock-read hint.
//   - H13 (review 4472 item 1): no hint for a test that is only slow - a
//     file-write loop, a log loop and a time.Now loop, each stopped by a
//     tight wall timeout at virtual 0s with no timer pending.
//   - H14 (review 4479 item 1): a time.Since loop reads the monotonic clock
//     with no timer pending, so its hint is the conditional text, never
//     "with a pending timer".
func TestExecSpinHunt(t *testing.T) {
	// The four fixture builds are independent go invocations, so run them
	// together (buildTestWasms); the std one is built alongside them in its
	// own goroutine, its error failing in this goroutine like the others'.
	// The overlay env resolves here (stdOverlayEnv must skip on the test
	// goroutine), then the build runs alone on the goroutine.
	kvs := stdOverlayEnv(t, defaultStd, t.TempDir())
	stdErr := make(chan error, 1)
	procTrapWasm := filepath.Join(t.TempDir(), "pkg.test.wasm")
	go func() {
		stdErr <- buildStdWasmFile(filepath.Join(testWd, spintrapDir), defaultStd, kvs, procTrapWasm)
	}()
	built := buildTestWasms(t,
		filepath.Join(testWd, spintrapDir),
		filepath.Join(testWd, spinsetupDir),
		filepath.Join(testWd, spinteardownDir),
		filepath.Join(testWd, spinfaultDir),
	)
	trapWasm, setupWasm, teardownWasm, faultWasm := built[0], built[1], built[2], built[3]
	// H2 and H7 need a child process that really reaches the memory cap:
	// os/exec runs a child only under the stdlib overlay (eval "$(mangosim
	// env)", as the hunt built it); a plain wasip1 build's cmd.Run fails at
	// once, the parent passes, and both rows would hold vacuously.
	if err := <-stdErr; err != nil {
		t.Fatalf("%v", err)
	}

	t.Run("H1_faulted_spin_hint", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "30s",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
			"MANGOSIM_FAULTS":          "disk",
		}
		rc, out, rep := runExec(t, spinfaultDir, faultWasm, env, "-test.run=^TestFaultedSpinTrap$")
		tt := testByName(rep, "TestFaultedSpinTrap")
		if rc != 1 || tt == nil || tt.Rollup != rollStableFail || len(tt.Seeds) != 1 {
			t.Fatalf("H1: rc=%d %+v, want rc=1 %s\n%s", rc, tt, rollStableFail, out)
		}
		t.Logf("H1: rc=%d rollup=%s class=%s reason=%q baseline=%s faults=%d hint=%q", rc, tt.Rollup, tt.Seeds[0].Class, tt.Seeds[0].Reason, tt.Seeds[0].Baseline, tt.Seeds[0].FaultsInjected, rep.Hint)
		// attribute overwrote the record's own trap reason with the
		// baseline's, so the hint can come only from the faulted run's own
		// ending (bug 1); the trap is a real out-of-bounds store, not the
		// guest memory cap.
		if sr := tt.Seeds[0].Reason; !strings.HasPrefix(sr, "fails with faults off too: "+trapReason) || !strings.Contains(sr, "out of bounds memory access") {
			t.Fatalf("H1: reason = %q, want the baseline's out-of-bounds wasm trap after \"fails with faults off too: \"\n%s", sr, out)
		}
		if tt.Seeds[0].Class != clsFail || tt.Seeds[0].FaultsInjected == 0 {
			t.Fatalf("H1: class=%s faults=%d, want %s with faults injected\n%s", tt.Seeds[0].Class, tt.Seeds[0].FaultsInjected, clsFail, out)
		}
		if !strings.Contains(rep.Hint, "TestFaultedSpinTrap") || !spinStallCause(rep.Hint, "a wasm trap") {
			t.Fatalf("H1: hint = %q, want the faulted run's own wasm trap named\n%s", rep.Hint, out)
		}
	})

	t.Run("H2_child_memcap_pass_no_hint", func(t *testing.T) {
		// The child really fills its guest to the memory cap; the test's small
		// cap (setExecTestMemCapPages) keeps that cheap: the row reads the
		// refusal, never the cap's size.
		setExecTestMemCapPages(t, execTestMemCapPages)
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "30s",
			"MANGOSIM_INCONCLUSIVE_OK": "1",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spintrapDir, procTrapWasm, env, "-test.run=^TestChildMemCap$")
		tt := testByName(rep, "TestChildMemCap")
		if rc != 0 || tt == nil || tt.Rollup != rollInconclusive || len(tt.Seeds) != 1 || !strings.HasPrefix(tt.Seeds[0].Reason, "memory cap: ") {
			t.Fatalf("H2: rc=%d %+v, want rc=0 inconclusive on the child's memory cap (excused)\n%s", rc, tt, out)
		}
		if rep.Hint != "" {
			t.Fatalf("H2: hint = %q, want empty behind the parent's --- PASS\n%s", rep.Hint, out)
		}
	})

	t.Run("H3_immediate_traps_no_hint", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "30s",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spintrapDir, trapWasm, env, "-test.run=^(TestUnsafeOOBTrap|TestBreakpointTrap)$")
		if rc != 1 || len(rep.Tests) != 2 {
			t.Fatalf("H3: rc=%d tests=%d, want rc=1 with 2 stable-fails\n%s", rc, len(rep.Tests), out)
		}
		for _, tt := range rep.Tests {
			if tt.Rollup != rollStableFail {
				t.Errorf("H3: %s = %s, want %s", tt.Name, tt.Rollup, rollStableFail)
			}
		}
		if rep.Hint != "" {
			t.Fatalf("H3: hint = %q, want empty for traps with no pending wait\n%s", rep.Hint, out)
		}
	})

	t.Run("H3teardown_trap_after_pass_no_hint", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "30s",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spinteardownDir, teardownWasm, env, "-test.run=^TestPass$")
		tt := testByName(rep, "TestPass")
		if rc != 1 || tt == nil || tt.Rollup != rollStableFail {
			t.Fatalf("H3teardown: rc=%d %+v, want rc=1 %s (the teardown trap fails the package)\n%s", rc, tt, rollStableFail, out)
		}
		if rep.Hint != "" {
			t.Fatalf("H3teardown: hint = %q, want empty behind the test's --- PASS\n%s", rep.Hint, out)
		}
	})

	t.Run("H4_log_oom_no_hint", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "30s",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spintrapDir, trapWasm, env, "-test.run=^TestLogOOMThenFatal$")
		tt := testByName(rep, "TestLogOOMThenFatal")
		if rc != 1 || tt == nil || tt.Rollup != rollStableFail {
			t.Fatalf("H4: rc=%d %+v, want rc=1 %s\n%s", rc, tt, rollStableFail, out)
		}
		if rep.Hint != "" {
			t.Fatalf("H4: hint = %q, want empty: the OOM text is a t.Log line, not the ending\n%s", rep.Hint, out)
		}
	})

	t.Run("H5_finite_busy_no_hint", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "100ms",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spintrapDir, trapWasm, env, "-test.run=^TestFiniteBusyThenSleep$")
		tt := testByName(rep, "TestFiniteBusyThenSleep")
		if tt == nil || (rc != 0 && rc != 1) {
			t.Fatalf("H5: rc=%d %+v, want rc 0 (passed) or 1 (tight timeout)\n%s", rc, tt, out)
		}
		if rep.Hint != "" {
			t.Fatalf("H5: hint = %q, want empty: a finite t=0 CPU phase is not a stall\n%s", rep.Hint, out)
		}
	})

	t.Run("H6_err_then_trap_no_hint", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "30s",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spintrapDir, trapWasm, env, "-test.run=^TestErrThenTrap$")
		tt := testByName(rep, "TestErrThenTrap")
		if rc != 1 || tt == nil || tt.Rollup != rollStableFail {
			t.Fatalf("H6: rc=%d %+v, want rc=1 %s\n%s", rc, tt, rollStableFail, out)
		}
		if rep.Hint != "" {
			t.Fatalf("H6: hint = %q, want empty: the test already logged a failure\n%s", rep.Hint, out)
		}
	})

	t.Run("H7_excused_first_stall_named", func(t *testing.T) {
		// As H2: the child really fills its guest to the memory cap, at the
		// test's small cap.
		setExecTestMemCapPages(t, execTestMemCapPages)
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "10s", // TestSpinStall runs all 10s; the child's cap ends well inside that
			"MANGOSIM_INCONCLUSIVE_OK": "1",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spintrapDir, procTrapWasm, env, "-test.run=^(TestChildMemCap|TestSpinStall)$")
		if rc != 1 || len(rep.Tests) != 2 {
			t.Fatalf("H7: rc=%d tests=%d, want rc=1 with both tests\n%s", rc, len(rep.Tests), out)
		}
		if tt := testByName(rep, "TestChildMemCap"); tt == nil || tt.Rollup != rollInconclusive {
			t.Fatalf("H7: TestChildMemCap = %+v, want the excused inconclusive record the hint must pass over\n%s", tt, out)
		}
		if !strings.Contains(rep.Hint, "TestSpinStall") {
			t.Fatalf("H7: hint = %q, want the failing stall named, not the excused record\n%s", rep.Hint, out)
		}
	})

	t.Run("H8_setup_then_stall_hint", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "500ms",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spinsetupDir, setupWasm, env, "-test.run=^TestSleepSpinAfterSetup$")
		tt := testByName(rep, "TestSleepSpinAfterSetup")
		if rc != 1 || tt == nil || tt.Rollup != rollTimeout {
			t.Fatalf("H8: rc=%d %+v, want rc=1 %s\n%s", rc, tt, rollTimeout, out)
		}
		if !strings.Contains(rep.Hint, "TestSleepSpinAfterSetup") || !spinStallCause(rep.Hint, "wall timeout") {
			t.Fatalf("H8: hint = %q, want the stall named despite TestMain's 20ms setup\n%s", rep.Hint, out)
		}
	})

	t.Run("H9_spinyield_still_hinted", func(t *testing.T) {
		wasm := buildTestWasm(t, filepath.Join(testWd, spinstallDir))
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "30s",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
			"MANGOSIM_SPIN_YIELD":      "1ms",
		}
		rc, out, rep := runExec(t, spinstallDir, wasm, env, "-test.run=^TestSleepSpinAlloc$")
		tt := testByName(rep, "TestSleepSpinAlloc")
		if rc != 1 || tt == nil || tt.Rollup != rollStableFail {
			t.Fatalf("H9: rc=%d %+v, want rc=1 %s\n%s", rc, tt, rollStableFail, out)
		}
		t.Logf("H9: rc=%d rollup=%s reason=%q hint=%q", rc, tt.Rollup, tt.Reason, rep.Hint)
		if !strings.Contains(rep.Hint, "TestSleepSpinAlloc") || !strings.Contains(rep.Hint, "MANGOSIM_CLOCK_CHARGE=1us") || strings.Contains(rep.Hint, "MANGOSIM_SPIN_YIELD") || !strings.Contains(rep.Hint, "advanced only by the spin waits") {
			t.Fatalf("H9: hint = %q, want TestSleepSpinAlloc offered MANGOSIM_CLOCK_CHARGE only\n%s", rep.Hint, out)
		}
	})

	t.Run("H10_whole_shuffle_deterministic", func(t *testing.T) {
		hints := map[string]string{}
		for _, shuffle := range []string{"1", "3"} {
			env := map[string]string{
				"MANGOSIM_SEEDS":           "1:1",
				"MANGOSIM_TIMEOUT":         "500ms",
				"MANGOSIM_TIMEOUT_PREEMPT": "1",
				"MANGOSIM_WHOLE":           "1",
			}
			_, out, rep := runExec(t, spinsetupDir, setupWasm, env, "-test.run=^(TestSleepSpinAfterSetup|TestSleepSpinAgain)$", "-test.shuffle="+shuffle)
			if rep.Hint != "" {
				t.Fatalf("H10: shuffle=%s: hint = %q, want empty: a whole-binary run has no per-test start, so the clock-read evidence never fires (review pr77-gemini-r2 claim 2)\n%s", shuffle, rep.Hint, out)
			}
			hints[shuffle] = rep.Hint
		}
		if hints["1"] != hints["3"] {
			t.Fatalf("H10: hint differs across shuffle orders:\n%q\n%q", hints["1"], hints["3"])
		}
	})

	t.Run("H11_sleep_work_loop_no_hint", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "200ms",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		for run := range 2 {
			rc, out, rep := runExec(t, spintrapDir, trapWasm, env, "-test.run=^TestSleepWorkLoop$")
			tt := testByName(rep, "TestSleepWorkLoop")
			if tt == nil || (rc != 0 && rc != 1) {
				t.Fatalf("H11: run %d: rc=%d %+v, want rc 0 or 1\n%s", run, rc, tt, out)
			}
			if rep.Hint != "" {
				t.Fatalf("H11: run %d: hint = %q, want empty: the 2ms sleeps keep firing\n%s", run, rep.Hint, out)
			}
		}
	})

	t.Run("H12_repeat_run_identical_hint", func(t *testing.T) {
		wasm := buildTestWasm(t, filepath.Join(testWd, spinstallDir))
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "500ms",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		var hint string
		for run := range 2 {
			_, out, rep := runExec(t, spinstallDir, wasm, env, "-test.run=^TestSleepSpin$")
			if run == 0 {
				hint = rep.Hint
				continue
			}
			if rep.Hint != hint {
				t.Fatalf("H12: hint differs across runs of one seed:\n%q\n%q\n%s", hint, rep.Hint, out)
			}
		}
		if hint == "" {
			t.Fatal("H12: hint empty in both runs, want the stall named")
		}
	})

	t.Run("H14_since_loop_conditional_hint", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "150ms",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spintrapDir, trapWasm, env, "-test.run=^TestProbeSince$")
		tt := testByName(rep, "TestProbeSince")
		if rc != 1 || tt == nil || tt.Rollup != rollTimeout {
			t.Fatalf("H14: rc=%d %+v, want rc=1 %s (the loop outlasts 150ms of wall)\n%s", rc, tt, rollTimeout, out)
		}
		if !strings.Contains(rep.Hint, "TestProbeSince stopped on wall timeout while reading the clock without blocking") || strings.Contains(rep.Hint, "pending timer") {
			t.Fatalf("H14: hint = %q, want the conditional clock-read text, no pending timer claimed\n%s", rep.Hint, out)
		}
	})

	t.Run("H13_slow_not_stalled_no_hint", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "150ms",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		for _, name := range []string{"TestProbeSlowIO", "TestProbeSlowLog", "TestProbeTimeNow"} {
			rc, out, rep := runExec(t, spintrapDir, trapWasm, env, "-test.run=^"+name+"$")
			tt := testByName(rep, name)
			if rc != 1 || tt == nil || tt.Rollup != rollTimeout {
				t.Fatalf("H13: %s: rc=%d %+v, want rc=1 %s (the loop outlasts 150ms of wall)\n%s", name, rc, tt, rollTimeout, out)
			}
			if rep.Hint != "" {
				t.Fatalf("H13: %s: hint = %q, want empty: a slow loop with no timer pending is not a stall\n%s", name, rep.Hint, out)
			}
		}
	})
}

// spintrapDir, spinsetupDir, spinteardownDir and spinfaultDir name the hunt
// fixtures this file runs.
const (
	spintrapDir     = "testdata/exec/spintrap"
	spinsetupDir    = "testdata/exec/spinsetup"
	spinteardownDir = "testdata/exec/spinteardown"
	spinfaultDir    = "testdata/exec/spinfault"
)
