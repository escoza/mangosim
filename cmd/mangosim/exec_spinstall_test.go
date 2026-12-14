package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

const spinstallDir = "testdata/exec/spinstall"

// TestExecSpinStallFixture checks R1-R7 end-to-end against real wasip1
// fixtures (testdata/exec/spinstall and testdata/exec/spin):
//   - R1: TestSleepSpin times out at virtual 0s and emits the spin-stall hint
//     in report.json, report.md and stdout.
//   - R2: TestSleepSpinAlloc hits a wasm trap at virtual 0s (a deliberate
//     out-of-bounds store, not the guest memory cap) and emits the
//     spin-stall hint with its class unchanged (clsFail / stable-fail).
//   - R3: TestSleepIdle passes with no hint.
//   - R4: TestFailAtZero fails with a verdict at t=0 and emits no hint.
//   - R5: TestSpinLate times out at virtual 1s (past spinStallMax) with no hint.
//   - R6: TestSleepSpin with MANGOSIM_CLOCK_CHARGE=1us does not offer
//     MANGOSIM_CLOCK_CHARGE again (or passes).
//   - R7: the existing spin fixture's no-host-call TestSpin times out at
//     virtual 0s and emits no hint: it makes no host call and waits on no
//     timer, so it carries neither stall evidence (no pending clock
//     subscription, no clock-read streak) and stays indistinguishable
//     from a finite CPU phase under a tight timeout (hunt bug 3).
func TestExecSpinStallFixture(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, spinstallDir))

	t.Run("R1_sleep_spin_timeout", func(t *testing.T) {
		outDir := t.TempDir()
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "500ms",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
			"MANGOSIM_OUT":             outDir,
		}
		rc, out, rep := runExec(t, spinstallDir, wasm, env, "-test.run=^TestSleepSpin$")
		tt := testByName(rep, "TestSleepSpin")
		if rc != 1 || tt == nil || tt.Rollup != rollTimeout || len(tt.Seeds) != 1 {
			t.Fatalf("R1: rc=%d %+v, want rc=1 %s\n%s", rc, tt, rollTimeout, out)
		}
		if tt.Seeds[0].VirtualNS != 0 {
			t.Fatalf("R1: virtual_ns = %d, want 0", tt.Seeds[0].VirtualNS)
		}
		if !strings.Contains(rep.Hint, "TestSleepSpin") || !spinStallCause(rep.Hint, "wall timeout") ||
			!strings.Contains(rep.Hint, "MANGOSIM_CLOCK_CHARGE=1us") || !strings.Contains(rep.Hint, "MANGOSIM_SPIN_YIELD=1ms") {
			t.Fatalf("R1: hint = %q, want TestSleepSpin on wall timeout naming both knobs\n%s", rep.Hint, out)
		}
		if !strings.Contains(out, "mangosim exec: hint: "+rep.Hint) {
			t.Errorf("R1: stdout lacks hint line:\n%s", out)
		}
		if md, err := os.ReadFile(filepath.Join(execPkgOut(t, outDir, spinstallDir), "report.md")); err != nil || !strings.Contains(string(md), "hint: "+rep.Hint) {
			t.Errorf("R1: report.md lacks hint line (err=%v):\n%s", err, md)
		}
	})

	t.Run("R2_sleep_spin_alloc", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "30s",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spinstallDir, wasm, env, "-test.run=^TestSleepSpinAlloc$")
		tt := testByName(rep, "TestSleepSpinAlloc")
		if rc != 1 || tt == nil || len(tt.Seeds) != 1 {
			t.Fatalf("R2: rc=%d %+v, want rc=1 with 1 seed\n%s", rc, tt, out)
		}
		t.Logf("R2 class=%s rollup=%s virtual_ns=%d reason=%q hint=%q", tt.Seeds[0].Class, tt.Rollup, tt.Seeds[0].VirtualNS, tt.Seeds[0].Reason, rep.Hint)
		if tt.Seeds[0].Class != clsFail || tt.Rollup != rollStableFail {
			t.Fatalf("R2: class=%s rollup=%s, want %s/%s (unchanged from main)\n%s", tt.Seeds[0].Class, tt.Rollup, clsFail, rollStableFail, out)
		}
		if sr := tt.Seeds[0].Reason; !strings.HasPrefix(sr, trapReason) || !strings.Contains(sr, "out of bounds memory access") {
			t.Fatalf("R2: reason = %q, want the fixture's own out-of-bounds wasm trap, not the guest memory cap\n%s", sr, out)
		}
		if tt.Seeds[0].VirtualNS > int64(spinStallMax) {
			t.Fatalf("R2: virtual_ns = %d, want <= %d", tt.Seeds[0].VirtualNS, spinStallMax)
		}
		if !strings.Contains(rep.Hint, "TestSleepSpinAlloc") || !spinStallCause(rep.Hint, "a wasm trap") {
			t.Fatalf("R2: hint = %q, want spin-stall hint naming TestSleepSpinAlloc on a wasm trap\n%s", rep.Hint, out)
		}
	})

	t.Run("R3_sleep_idle_pass", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":   "1:1",
			"MANGOSIM_TIMEOUT": "5s",
		}
		rc, out, rep := runExec(t, spinstallDir, wasm, env, "-test.run=^TestSleepIdle$")
		tt := testByName(rep, "TestSleepIdle")
		if rc != 0 || tt == nil || tt.Rollup != rollStablePass || rep.Hint != "" {
			t.Fatalf("R3: rc=%d %+v hint=%q, want rc=0 %s and empty hint\n%s", rc, tt, rep.Hint, rollStablePass, out)
		}
	})

	t.Run("R4_fail_at_zero", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":   "1:1",
			"MANGOSIM_TIMEOUT": "5s",
		}
		rc, out, rep := runExec(t, spinstallDir, wasm, env, "-test.run=^TestFailAtZero$")
		tt := testByName(rep, "TestFailAtZero")
		if rc != 1 || tt == nil || tt.Rollup != rollStableFail || len(tt.Seeds) != 1 || tt.Seeds[0].VirtualNS != 0 || rep.Hint != "" {
			t.Fatalf("R4: rc=%d %+v hint=%q, want rc=1 %s at virtual 0s and empty hint\n%s", rc, tt, rep.Hint, rollStableFail, out)
		}
	})

	t.Run("R5_spin_late", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "500ms",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spinstallDir, wasm, env, "-test.run=^TestSpinLate$")
		tt := testByName(rep, "TestSpinLate")
		if rc != 1 || tt == nil || tt.Rollup != rollTimeout || len(tt.Seeds) != 1 {
			t.Fatalf("R5: rc=%d %+v, want rc=1 %s\n%s", rc, tt, rollTimeout, out)
		}
		if tt.Seeds[0].VirtualNS != 0 {
			t.Fatalf("R5: virtual_ns = %d, want 0 (a stopped run records no clock)", tt.Seeds[0].VirtualNS)
		}
		if rep.Hint != "" {
			t.Fatalf("R5: hint = %q, want empty at virtual 1s\n%s", rep.Hint, out)
		}
	})

	t.Run("R6_clock_charge_set", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "500ms",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
			"MANGOSIM_CLOCK_CHARGE":    "1us",
		}
		rc, out, rep := runExec(t, spinstallDir, wasm, env, "-test.run=^TestSleepSpin$")
		tt := testByName(rep, "TestSleepSpin")
		if tt == nil {
			t.Fatalf("R6: missing TestSleepSpin in report\n%s", out)
		}
		t.Logf("R6 rc=%d rollup=%s hint=%q", rc, tt.Rollup, rep.Hint)
		if tt.Rollup == rollStablePass {
			if rep.Hint != "" {
				t.Fatalf("R6: passed but got hint %q", rep.Hint)
			}
			return
		}
		if strings.Contains(rep.Hint, "MANGOSIM_CLOCK_CHARGE") {
			t.Fatalf("R6: hint %q offered MANGOSIM_CLOCK_CHARGE again", rep.Hint)
		}
		if !strings.Contains(rep.Hint, "MANGOSIM_SPIN_YIELD=1ms") {
			t.Fatalf("R6: hint %q did not offer MANGOSIM_SPIN_YIELD=1ms", rep.Hint)
		}
	})

	t.Run("R7_spin_no_host_call", func(t *testing.T) {
		spinWasm := buildTestWasm(t, filepath.Join(testWd, spinDir))
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "500ms",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spinDir, spinWasm, env, "-test.run=^TestSpin$")
		tt := testByName(rep, "TestSpin")
		if rc != 1 || tt == nil || tt.Rollup != rollTimeout || len(tt.Seeds) != 1 || tt.Seeds[0].VirtualNS != 0 {
			t.Fatalf("R7: rc=%d %+v, want rc=1 %s at virtual 0s\n%s", rc, tt, rollTimeout, out)
		}
		if rep.Hint != "" {
			t.Fatalf("R7: hint = %q, want empty: a no-host-call spin waits on no timer and carries no stall evidence\n%s", rep.Hint, out)
		}
	})
}

// TestExecSpinStallHint checks spinStallHint against the resource bounds, the
// pending-wait and position gates, verdict evidence, attribute's overwrite of
// a faulted run's own ending, knob suppression, and priority order against
// noExecHint and epochHint. A record fires the hint only when its pending
// clock wait is past spinStallMax, it ended without a verdict on an
// allowlisted bound, and it sits at its test's own virtual start.
func TestExecSpinStallHint(t *testing.T) {
	withExecSet := map[string]bool{host.ImportModule + ".proc_spawn": true}
	defStart := host.DefaultEpoch()
	defStartStr := defStart.Format(clockEpochForm)
	sampleNB := defStart.Add(host.ClockPhaseMax).Add(16 * 24 * time.Hour)
	sampleNBStr := sampleNB.Format(clockEpochForm)
	notBeforeLine := fmt.Sprintf("x509: certificate has expired or is not yet valid: current time %s is before %s", defStartStr, sampleNBStr)
	stall := time.Second // a pending wait past spinStallMax, as a stalled 1s sleep leaves one

	t.Run("bounds_and_threshold", func(t *testing.T) {
		for _, tc := range []struct {
			name      string     // subtest label
			rec       execRecord // synthetic seed record
			wantBound string     // expected bound phrase; "" = no hint
		}{
			{
				name:      "wall_timeout_stall",
				rec:       execRecord{Test: "TestA", Seed: 1, Class: clsTimeout, Reason: "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish", pendWait: stall},
				wantBound: "wall timeout",
			},
			{
				// A stall whose runtime never idled into poll_oneoff: the
				// streak of monotonic clock reads is the evidence (R1, R2).
				name:      "wall_timeout_spin_calls_stall",
				rec:       execRecord{Test: "TestA", Seed: 1, Class: clsTimeout, Reason: "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish", pendWait: 0, monoReads: spinStallReads},
				wantBound: "wall timeout",
			},
			{
				name:      "wall_timeout_spin_calls_below",
				rec:       execRecord{Test: "TestA", Seed: 1, Class: clsTimeout, Reason: "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish", pendWait: 0, monoReads: spinStallReads - 1},
				wantBound: "",
			},
			{
				// A spin-call streak alone never beats the record's own
				// ending (hunt bug 2).
				name:      "spin_calls_verdict_ignored",
				rec:       execRecord{Test: "TestB", Seed: 1, Class: clsInconclusive, Reason: memCapReason([]string{"n0.0"}), pendWait: 0, monoReads: spinStallReads, verdict: "PASS"},
				wantBound: "",
			},
			{
				name:      "trap_spin_calls_stall",
				rec:       execRecord{Test: "TestC", Seed: 1, Class: clsFail, Reason: trapReason + "(exit 255): host: wasm error: out of bounds memory access", pendWait: 0, monoReads: 100 * spinStallReads},
				wantBound: "a wasm trap",
			},
			{
				name:      "wall_timeout_stopped_clock_past_start",
				rec:       execRecord{Test: "TestA", Seed: 1, Class: clsTimeout, Reason: "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish", pendWait: stall, virtBase: int64(20 * time.Millisecond), stopVirt: int64(20 * time.Millisecond)},
				wantBound: "wall timeout",
			},
			{
				name:      "wall_timeout_past_start",
				rec:       execRecord{Test: "TestA", Seed: 1, Class: clsTimeout, Reason: "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish", pendWait: stall, virtBase: 0, stopVirt: int64(time.Second)},
				wantBound: "",
			},
			{
				// The position gate's boundary: a stop exactly spinStallMax
				// past the test's start is still near it (C7b).
				name:      "wall_timeout_stopped_at_window_edge",
				rec:       execRecord{Test: "TestA", Seed: 1, Class: clsTimeout, Reason: "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish", pendWait: stall, virtBase: int64(time.Millisecond), stopVirt: int64(time.Millisecond + spinStallMax)},
				wantBound: "wall timeout",
			},
			{
				// 1023 reads, as a literal: the threshold itself is pinned,
				// not only its relation to spinStallReads (C17).
				name:      "wall_timeout_reads_1023",
				rec:       execRecord{Test: "TestA", Seed: 1, Class: clsTimeout, Reason: "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish", monoReads: 1023},
				wantBound: "",
			},
			{
				name:      "wall_timeout_pend_at_max",
				rec:       execRecord{Test: "TestA", Seed: 1, Class: clsTimeout, Reason: "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish", pendWait: spinStallMax},
				wantBound: "",
			},
			{
				name:      "wall_timeout_no_pend",
				rec:       execRecord{Test: "TestA", Seed: 1, Class: clsTimeout, Reason: "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish", pendWait: 0},
				wantBound: "",
			},
			{
				name:      "pend_past_max",
				rec:       execRecord{Test: "TestA", Seed: 1, Class: clsTimeout, Reason: "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish", pendWait: spinStallMax + 1},
				wantBound: "wall timeout",
			},
			{
				name:      "virtual_limit_timeout_ignored",
				rec:       execRecord{Test: "TestVL", Seed: 1, Class: clsTimeout, Reason: "virtual time reached MANGOSIM_VIRTUAL_LIMIT (1ms) with the test still running", pendWait: stall},
				wantBound: "",
			},
			{
				name:      "go_test_timeout_ignored",
				rec:       execRecord{Test: "TestGT", Seed: 1, Class: clsTimeout, Reason: "-test.timeout fired in virtual time", pendWait: stall},
				wantBound: "",
			},
			{
				name:      "memcap_stall",
				rec:       execRecord{Test: "TestB", Seed: 1, Class: clsInconclusive, Reason: memCapReason([]string{"n0.0"}), pendWait: stall},
				wantBound: "the guest memory cap",
			},
			{
				name:      "memcap_no_pend",
				rec:       execRecord{Test: "TestB", Seed: 1, Class: clsInconclusive, Reason: memCapReason([]string{"n0.0"}), pendWait: 0},
				wantBound: "",
			},
			{
				// A cap ending is decided by the refusal-time streak alone:
				// the end-of-run streak can still carry a clock-read loop that
				// ended before the allocation work (review pr77-gemini-r3
				// claim 1).
				name:      "memcap_end_streak_ignored",
				rec:       execRecord{Test: "TestB", Seed: 1, Class: clsInconclusive, Reason: memCapReason([]string{"n0.0"}), pendWait: 0, monoReads: spinStallReads, capMonoReads: 0},
				wantBound: "",
			},
			{
				// Badger shape: the runtime parks after the refused grow and
				// resets monoReads below spinStallReads, while the streak at
				// the refusal (capMonoReads) crossed it and virtual time
				// stayed within spinStallMax (2ms).
				name:      "memcap_cap_streak_stall",
				rec:       execRecord{Test: "TestB", Seed: 1, Class: clsInconclusive, Reason: memCapReason([]string{"n0.0"}), pendWait: 0, monoReads: 6, capMonoReads: spinStallReads, VirtualNS: int64(2 * time.Millisecond)},
				wantBound: "the guest memory cap",
			},
			{
				name:      "memcap_cap_streak_below",
				rec:       execRecord{Test: "TestB", Seed: 1, Class: clsInconclusive, Reason: memCapReason([]string{"n0.0"}), pendWait: 0, monoReads: 6, capMonoReads: spinStallReads - 1, VirtualNS: int64(2 * time.Millisecond)},
				wantBound: "",
			},
			{
				// 1023 reads at the refusal, as a literal: pins the threshold
				// itself.
				name:      "memcap_cap_streak_1023",
				rec:       execRecord{Test: "TestB", Seed: 1, Class: clsInconclusive, Reason: memCapReason([]string{"n0.0"}), capMonoReads: 1023, VirtualNS: int64(2 * time.Millisecond)},
				wantBound: "",
			},
			{
				// A cap refusal some other ending followed (a wall timeout,
				// or a child that exited on its own cap) is not this test's
				// stall: the refusal-time streak is evidence only for a run
				// the cap ended (review pr77-gemini-r2 claim 4).
				name:      "wall_timeout_cap_streak_ignored",
				rec:       execRecord{Test: "TestA", Seed: 1, Class: clsTimeout, Reason: "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish", pendWait: 0, monoReads: 0, capMonoReads: spinStallReads, stopVirt: int64(2 * time.Millisecond)},
				wantBound: "",
			},
			{
				// The same restriction on the wasm-trap bound.
				name:      "trap_cap_streak_ignored",
				rec:       execRecord{Test: "TestC", Seed: 1, Class: clsFail, Reason: trapReason + "(exit 255): host: wasm error: out of bounds memory access", pendWait: 0, capMonoReads: spinStallReads},
				wantBound: "",
			},
			{
				// The TestMain baseline is subtracted: a streak the listing
				// run already carried is not the test's own (claim 1's
				// TestMain half, per-test mode).
				name:      "mono_testmain_baseline_ignored",
				rec:       execRecord{Test: "TestA", Seed: 1, Class: clsTimeout, Reason: "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish", monoReads: spinStallReads, listMono: spinStallReads},
				wantBound: "",
			},
			{
				name:      "mono_testmain_residual_fires",
				rec:       execRecord{Test: "TestA", Seed: 1, Class: clsTimeout, Reason: "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish", monoReads: 2 * spinStallReads, listMono: spinStallReads},
				wantBound: "wall timeout",
			},
			{
				name:      "memcap_cap_testmain_baseline_ignored",
				rec:       execRecord{Test: "TestB", Seed: 1, Class: clsInconclusive, Reason: memCapReason([]string{"n0.0"}), capMonoReads: spinStallReads, listMono: spinStallReads, VirtualNS: int64(2 * time.Millisecond)},
				wantBound: "",
			},
			{
				name:      "memcap_cap_testmain_residual_fires",
				rec:       execRecord{Test: "TestB", Seed: 1, Class: clsInconclusive, Reason: memCapReason([]string{"n0.0"}), capMonoReads: 2 * spinStallReads, listMono: spinStallReads, VirtualNS: int64(2 * time.Millisecond)},
				wantBound: "the guest memory cap",
			},
			{
				// MANGOSIM_WHOLE (virtBase < 0): the end-of-run streak is
				// TestMain's too, and no per-test start exists to tell them
				// apart, so the clock-read evidence never fires (claim 2).
				name:      "whole_mono_streak_ignored",
				rec:       execRecord{Test: "(whole binary)", Seed: 1, Class: clsTimeout, Reason: "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish", monoReads: 10 * spinStallReads, virtBase: -1},
				wantBound: "",
			},
			{
				// The pending-timer evidence still fires under MANGOSIM_WHOLE.
				name:      "whole_pendwait_fires",
				rec:       execRecord{Test: "(whole binary)", Seed: 1, Class: clsTimeout, Reason: "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish", pendWait: stall, virtBase: -1},
				wantBound: "wall timeout",
			},
			{
				name:      "memcap_cap_streak_at_window_edge",
				rec:       execRecord{Test: "TestB", Seed: 1, Class: clsInconclusive, Reason: memCapReason([]string{"n0.0"}), capMonoReads: spinStallReads, virtBase: int64(time.Millisecond), VirtualNS: int64(time.Millisecond + spinStallMax)},
				wantBound: "the guest memory cap",
			},
			{
				name:      "memcap_cap_streak_past_window",
				rec:       execRecord{Test: "TestB", Seed: 1, Class: clsInconclusive, Reason: memCapReason([]string{"n0.0"}), capMonoReads: spinStallReads, virtBase: int64(time.Millisecond), VirtualNS: int64(time.Millisecond + spinStallMax + 1)},
				wantBound: "",
			},
			{
				// A streak of exactly spinStallReads fires (the boundary is
				// >=, not >): the threshold itself is pinned.
				name:      "memcap_cap_streak_at_threshold",
				rec:       execRecord{Test: "TestB", Seed: 1, Class: clsInconclusive, Reason: memCapReason([]string{"n0.0"}), capMonoReads: spinStallReads, VirtualNS: int64(2 * time.Millisecond)},
				wantBound: "the guest memory cap",
			},
			{
				name:      "memcap_cap_streak_verdict_pass_ignored",
				rec:       execRecord{Test: "TestB", Seed: 1, Class: clsInconclusive, Reason: memCapReason([]string{"n0.0"}), capMonoReads: 10 * spinStallReads, VirtualNS: int64(2 * time.Millisecond), verdict: "PASS"},
				wantBound: "",
			},
			{
				// MANGOSIM_WHOLE (virtBase < 0): no per-test start exists to
				// tell TestMain's reads from the test's, so the clock-read
				// evidence never fires there, however close the run ended to
				// virtual 0.
				name:      "memcap_cap_streak_whole_ignored",
				rec:       execRecord{Test: "TestB", Seed: 1, Class: clsInconclusive, Reason: memCapReason([]string{"n0.0"}), capMonoReads: spinStallReads, virtBase: -1, VirtualNS: int64(spinStallMax)},
				wantBound: "",
			},
			{
				name:      "memcap_cap_streak_whole_past_window",
				rec:       execRecord{Test: "TestB", Seed: 1, Class: clsInconclusive, Reason: memCapReason([]string{"n0.0"}), capMonoReads: spinStallReads, virtBase: -1, VirtualNS: int64(spinStallMax + 1)},
				wantBound: "",
			},
			{
				name:      "wall_timeout_cap_streak_whole_ignored",
				rec:       execRecord{Test: "TestA", Seed: 1, Class: clsTimeout, Reason: "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish", capMonoReads: spinStallReads, virtBase: -1, stopVirt: int64(time.Second)},
				wantBound: "",
			},
			{
				name:      "verdict_pass_memcap_ignored",
				rec:       execRecord{Test: "TestB", Seed: 1, Class: clsInconclusive, Reason: memCapReason([]string{"n0.0"}), pendWait: stall, verdict: "PASS"},
				wantBound: "",
			},
			{
				name:      "tskip_spoofing_memcap_ignored",
				rec:       execRecord{Test: "TestB", Seed: 1, Class: clsInconclusive, Reason: "t.Skip: memory cap: n0.0", Skipped: true, pendWait: stall},
				wantBound: "",
			},
			{
				name:      "memcap_after_fail_ignored",
				rec:       execRecord{Test: "TestB", Seed: 1, Class: clsFail, Reason: "a failure (...), then " + memCapReason([]string{"n0.0"}), pendWait: stall},
				wantBound: "",
			},
			{
				name:      "wasm_trap_stall",
				rec:       execRecord{Test: "TestC", Seed: 1, Class: clsFail, Reason: trapReason + "(exit 255): host: wasm error: out of bounds memory access", pendWait: stall},
				wantBound: "a wasm trap",
			},
			{
				name:      "trap_no_pend_ignored",
				rec:       execRecord{Test: "TestC", Seed: 1, Class: clsFail, Reason: trapReason + "(exit 255): host: wasm error: out of bounds memory access", pendWait: 0},
				wantBound: "",
			},
			{
				name:      "fault_wasm_trap_at_0",
				rec:       execRecord{Test: "TestC", Seed: 1, Class: clsFail, Reason: "fault: a fault was injected before the failure; " + trapReason + "(exit 255): host: wasm error: out of bounds memory access", pendWait: stall},
				wantBound: "a wasm trap",
			},
			{
				name:      "fault_off_baseline_fail_trap",
				rec:       execRecord{Test: "TestC", Seed: 1, Class: clsFail, Reason: "fails with faults off too: " + trapReason + "(exit 255): host: wasm error: out of bounds memory access", faultCls: clsFail, faultReason: trapReason + "(exit 255): host: wasm error: out of bounds memory access", pendWait: stall},
				wantBound: "a wasm trap",
			},
			{
				name:      "fault_off_baseline_timeout_trap",
				rec:       execRecord{Test: "TestC", Seed: 1, Class: clsFail, Reason: "fails under faults (1 disk-eio injected); the faults-off baseline was timeout (wall timeout 30s)", faultCls: clsFail, faultReason: trapReason + "(exit 255): host: wasm error: unreachable", pendWait: stall},
				wantBound: "a wasm trap",
			},
			{
				name:      "fault_fail_trap_ignored",
				rec:       execRecord{Test: "TestC", Seed: 1, Class: clsFaultFail, Reason: "fails under faults (1 disk-eio injected), passes with faults off at this seed", faultCls: clsFail, faultReason: trapReason + "(exit 255): host: wasm error: unreachable", pendWait: stall},
				wantBound: "",
			},
			{
				name:      "fault_trap_verdict_ignored",
				rec:       execRecord{Test: "TestC", Seed: 1, Class: clsFail, Reason: "fault: a fault was injected before the failure; " + trapReason + "(exit 255): host: wasm error: unreachable", pendWait: stall, verdict: "FAIL"},
				wantBound: "",
			},
			{
				name:      "failed_early_trap_ignored",
				rec:       execRecord{Test: "TestC", Seed: 1, Class: clsFail, Reason: trapReason + "(exit 255): host: wasm error: unreachable", pendWait: stall, failedEarly: true},
				wantBound: "",
			},
			{
				name:      "unsupported_spoofing_trap_ignored",
				rec:       execRecord{Test: "TestC", Seed: 1, Class: clsFail, Reason: "failure output before the host ended the guest on unsupported fs: " + trapReason, pendWait: stall},
				wantBound: "",
			},
			{
				name:      "oom_exit_runtime",
				rec:       execRecord{Test: "TestD", Seed: 1, Class: clsFail, Reason: "exit 2 without a verdict for the test", pendWait: stall, out: []string{"runtime: out of memory: cannot allocate 524288-byte block"}},
				wantBound: "out of memory",
			},
			{
				name:      "oom_exit_fatal",
				rec:       execRecord{Test: "TestD", Seed: 1, Class: clsFail, Reason: "exit 2 without a verdict for the test", pendWait: stall, out: []string{"fatal error: out of memory"}},
				wantBound: "out of memory",
			},
			{
				name:      "oom_exit_with_panic_suffix",
				rec:       execRecord{Test: "TestD", Seed: 1, Class: clsFail, Reason: "exit 2 without a verdict for the test: panic: runtime: out of memory", pendWait: stall, out: []string{"runtime: out of memory: cannot allocate"}},
				wantBound: "out of memory",
			},
			{
				name:      "oom_in_tlog_ignored",
				rec:       execRecord{Test: "TestD", Seed: 1, Class: clsFail, Reason: "exit 1 without a verdict for the test", pendWait: stall, out: []string{"    x_test.go:70: fixture line: fatal error: out of memory"}},
				wantBound: "",
			},
			{
				name:      "oom_no_pend_ignored",
				rec:       execRecord{Test: "TestD", Seed: 1, Class: clsFail, Reason: "exit 2 without a verdict for the test", pendWait: 0, out: []string{"runtime: out of memory: cannot allocate"}},
				wantBound: "",
			},
			{
				name:      "pass_exit_spoofing_oom_ignored",
				rec:       execRecord{Test: "TestD", Seed: 1, Class: clsFail, Reason: "exit 2 after --- PASS: panic: without a verdict for the test", pendWait: stall, out: []string{"runtime: out of memory"}},
				wantBound: "",
			},
			{
				name:      "exit_without_verdict_not_oom",
				rec:       execRecord{Test: "TestD", Seed: 1, Class: clsFail, Reason: "exit 2 without a verdict for the test", pendWait: stall, out: []string{"panic: nil pointer dereference"}},
				wantBound: "",
			},
			{
				name:      "watchdog_ignored",
				rec:       execRecord{Test: "TestW", Seed: 1, Class: clsWatchdog, Reason: "a busy loop, or one step that computes longer than MANGOSIM_WATCHDOG=5s", pendWait: stall},
				wantBound: "",
			},
			{
				name:      "pass_ignored",
				rec:       execRecord{Test: "TestP", Seed: 1, Class: clsPass, pendWait: stall},
				wantBound: "",
			},
			{
				name:      "fail_with_verdict_at_0_ignored",
				rec:       execRecord{Test: "TestF", Seed: 1, Class: clsFail, pendWait: stall},
				wantBound: "",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, _, rep := reportWith(t, withExecSet, nil, []string{tc.rec.Test}, [][]execRecord{{tc.rec}})
				if tc.wantBound == "" {
					if rep.Hint != "" {
						t.Errorf("got hint %q, want empty", rep.Hint)
					}
					return
				}
				// A pending clock wait shows a timer; the clock-read streak
				// alone does not (review 4479 item 1).
				cause := "while reading the clock without blocking"
				if tc.rec.pendWait > spinStallMax {
					cause = "with a pending timer"
				}
				if !strings.Contains(rep.Hint, tc.rec.Test) || !strings.Contains(rep.Hint, "on "+tc.wantBound+" "+cause) {
					t.Errorf("hint = %q, want test %q and bound %q %s", rep.Hint, tc.rec.Test, tc.wantBound, cause)
				}
			})
		}
	})

	t.Run("hint_text_is_fixed", func(t *testing.T) {
		rec := execRecord{Test: "TestA", Seed: 1, Class: clsTimeout, Reason: "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish", pendWait: stall}
		_, _, rep := reportWith(t, withExecSet, nil, []string{"TestA"}, [][]execRecord{{rec}})
		want := "TestA stopped on wall timeout with a pending timer the virtual clock never reached: its goroutines stayed runnable, so virtual time never advanced and a time.Sleep or timer it waits on never fired; a loop that polls without blocking stalls the clock (MANGOSIM_CLOCK_CHARGE=1us advances it per clock read, MANGOSIM_SPIN_YIELD=1ms per 1024 host calls)"
		if rep.Hint != want {
			t.Errorf("hint =\n%q\nwant\n%q", rep.Hint, want)
		}
	})

	t.Run("hint_text_reads_only", func(t *testing.T) {
		rec := execRecord{Test: "TestA", Seed: 1, Class: clsTimeout, Reason: "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish", monoReads: spinStallReads}
		_, _, rep := reportWith(t, withExecSet, nil, []string{"TestA"}, [][]execRecord{{rec}})
		want := "TestA stopped on wall timeout while reading the clock without blocking, so virtual time never advanced; if it waits on a time.Sleep or timer, that never fired: a loop that polls without blocking stalls the clock (MANGOSIM_CLOCK_CHARGE=1us advances it per clock read, MANGOSIM_SPIN_YIELD=1ms per 1024 host calls); if it only runs long, handing work between goroutines, raise MANGOSIM_TIMEOUT"
		if rep.Hint != want {
			t.Errorf("hint =\n%q\nwant\n%q", rep.Hint, want)
		}
	})

	t.Run("knob_suppression", func(t *testing.T) {
		rec := execRecord{Test: "TestK", Seed: 1, Class: clsTimeout, Reason: "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish", pendWait: stall}
		for _, tc := range []struct {
			name        string        // subtest label
			clockCharge time.Duration // MANGOSIM_CLOCK_CHARGE
			spinYield   time.Duration // MANGOSIM_SPIN_YIELD
			wantSub     string        // substring that must appear
			forbidSub   string        // substring that must not appear
		}{
			{"neither", 0, 0, "MANGOSIM_CLOCK_CHARGE=1us advances it per clock read, MANGOSIM_SPIN_YIELD=1ms per 1024 host calls", ""},
			{"clock_charge_only", time.Microsecond, 0, "MANGOSIM_SPIN_YIELD=1ms advances it per 1024 host calls", "MANGOSIM_CLOCK_CHARGE"},
			{"spin_yield_only", 0, time.Millisecond, "MANGOSIM_CLOCK_CHARGE=1us advances it per clock read", "MANGOSIM_SPIN_YIELD"},
			{"both", time.Microsecond, time.Millisecond, "both MANGOSIM_CLOCK_CHARGE and MANGOSIM_SPIN_YIELD were already on", "=1"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				o := &execOpts{vlimit: time.Hour, clockCharge: tc.clockCharge, spinYield: tc.spinYield}
				_, _, rep := reportWith(t, withExecSet, o, []string{"TestK"}, [][]execRecord{{rec}})
				if !strings.Contains(rep.Hint, tc.wantSub) {
					t.Errorf("hint = %q, want %q", rep.Hint, tc.wantSub)
				}
				if tc.forbidSub != "" && strings.Contains(rep.Hint, tc.forbidSub) {
					t.Errorf("hint = %q, must not contain %q", rep.Hint, tc.forbidSub)
				}
			})
		}
	})

	t.Run("spin_yield_past_start_fires", func(t *testing.T) {
		// Hunt bug 5: with MANGOSIM_SPIN_YIELD set, the knob's own advance
		// carries the clock past the test's start (96ms here); the hint must
		// still fire and offer the other knob.
		rec := execRecord{Test: "TestY", Seed: 1, Class: clsFail, Reason: trapReason + "(exit 255): host: wasm error: out of bounds memory access", pendWait: stall, virtBase: 0, stopVirt: int64(96 * time.Millisecond)}
		o := &execOpts{vlimit: time.Hour, spinYield: time.Millisecond}
		_, _, rep := reportWith(t, withExecSet, o, []string{"TestY"}, [][]execRecord{{rec}})
		if !strings.Contains(rep.Hint, "TestY") || !strings.Contains(rep.Hint, "MANGOSIM_CLOCK_CHARGE=1us") || strings.Contains(rep.Hint, "MANGOSIM_SPIN_YIELD") {
			t.Errorf("hint = %q, want TestY offered MANGOSIM_CLOCK_CHARGE only", rep.Hint)
		}
		// Review 4472 item 1: the spin waits do advance virtual time.
		if !strings.Contains(rep.Hint, "virtual time advanced only by the spin waits") || strings.Contains(rep.Hint, "never advanced") {
			t.Errorf("hint = %q, want the spin waits' advance, not \"never advanced\"", rep.Hint)
		}
	})

	t.Run("R8_epoch_hint_priority", func(t *testing.T) {
		spinRec := execRecord{Test: "TestSpin", Seed: 1, Class: clsTimeout, Reason: "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish", pendWait: stall}
		certRec := execRecord{Test: "TestCert", Seed: 1, Class: clsFail, out: []string{notBeforeLine}}
		execRec := execRecord{Test: "TestExec", Seed: 1, Class: clsFail, out: []string{"exec.Command: fork/exec /bin/sh: function not implemented"}}
		for _, tc := range []struct {
			name    string          // subtest label
			imp     map[string]bool // binary import map
			tests   []string        // test names
			recs    [][]execRecord  // records per test
			wantSub string          // expected hint substring
		}{
			{"spin_then_epoch", withExecSet, []string{"TestSpin", "TestCert"}, [][]execRecord{{spinRec}, {certRec}}, "MANGOSIM_CLOCK_EPOCH="},
			{"epoch_then_spin", withExecSet, []string{"TestCert", "TestSpin"}, [][]execRecord{{certRec}, {spinRec}}, "MANGOSIM_CLOCK_EPOCH="},
			{"spin_then_noexec", nil, []string{"TestSpin", "TestExec"}, [][]execRecord{{spinRec}, {execRec}}, noExecHint},
			{"noexec_then_spin", nil, []string{"TestExec", "TestSpin"}, [][]execRecord{{execRec}, {spinRec}}, noExecHint},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, _, rep := reportWith(t, tc.imp, nil, tc.tests, tc.recs)
				if !strings.Contains(rep.Hint, tc.wantSub) {
					t.Errorf("hint = %q, want substring %q", rep.Hint, tc.wantSub)
				}
			})
		}
	})

	t.Run("stall_beats_excused_inconclusive", func(t *testing.T) {
		// Hunt bug 4: the first record's stall must not take the hint from the
		// failing record's stall; an inconclusive stall only backs one up.
		memcap := execRecord{Test: "TestFirst", Seed: 1, Class: clsInconclusive, Reason: memCapReason([]string{"n0.0"}), pendWait: stall}
		timeout := execRecord{Test: "TestSecond", Seed: 1, Class: clsTimeout, Reason: "wall timeout 4s (MANGOSIM_TIMEOUT): the guest did not finish", pendWait: stall}
		for _, tc := range []struct {
			name    string         // subtest label
			tests   []string       // test names, report order
			recs    [][]execRecord // records per test
			wantSub string         // expected hint substring
		}{
			{"memcap_first", []string{"TestFirst", "TestSecond"}, [][]execRecord{{memcap}, {timeout}}, "TestSecond"},
			{"memcap_last", []string{"TestSecond", "TestFirst"}, [][]execRecord{{timeout}, {memcap}}, "TestSecond"},
			{"memcap_only", []string{"TestFirst"}, [][]execRecord{{memcap}}, "TestFirst"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, _, rep := reportWith(t, withExecSet, nil, tc.tests, tc.recs)
				if !strings.Contains(rep.Hint, tc.wantSub) {
					t.Errorf("hint = %q, want substring %q", rep.Hint, tc.wantSub)
				}
			})
		}
	})

	t.Run("report_preserves_verdict", func(t *testing.T) {
		late := execRecord{Test: "TestV", Seed: 1, Class: clsTimeout, Reason: "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish", virtBase: 0, stopVirt: int64(time.Second)}
		stallRec := execRecord{Test: "TestV", Seed: 1, Class: clsTimeout, Reason: "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish", pendWait: stall}
		rcPlain, _, repPlain := reportWith(t, withExecSet, nil, []string{"TestV"}, [][]execRecord{{late}})
		rcHint, _, repHint := reportWith(t, withExecSet, nil, []string{"TestV"}, [][]execRecord{{stallRec}})
		if rcHint != rcPlain || repHint.Exit != repPlain.Exit {
			t.Errorf("exit changed: plain %d/%d vs hint %d/%d", rcPlain, repPlain.Exit, rcHint, repHint.Exit)
		}
		if repHint.Tests[0].Rollup != repPlain.Tests[0].Rollup || repHint.Tests[0].Seeds[0].Class != repPlain.Tests[0].Seeds[0].Class {
			t.Errorf("verdict changed: plain %s/%s vs hint %s/%s",
				repPlain.Tests[0].Rollup, repPlain.Tests[0].Seeds[0].Class,
				repHint.Tests[0].Rollup, repHint.Tests[0].Seeds[0].Class)
		}
		if repPlain.Hint != "" || !strings.Contains(repHint.Hint, "TestV stopped on wall timeout with a pending timer") {
			t.Errorf("hints: plain %q, hint %q", repPlain.Hint, repHint.Hint)
		}
	})

	t.Run("cap_streak_spinyield_past_window_ignored", func(t *testing.T) {
		// Under a remedy knob (where spinStallNearStart is exempt), a normal run
		// that advanced 1s of virtual time must not fire via capMonoReads.
		rec := execRecord{Test: "TestN", Seed: 1, Class: clsInconclusive, Reason: memCapReason([]string{"n0.0"}), capMonoReads: 10 * spinStallReads, VirtualNS: int64(time.Second)}
		o := &execOpts{vlimit: time.Hour, spinYield: time.Millisecond}
		_, _, rep := reportWith(t, withExecSet, o, []string{"TestN"}, [][]execRecord{{rec}})
		if rep.Hint != "" {
			t.Errorf("hint = %q, want empty at 1s virtual time under SpinYield", rep.Hint)
		}
	})

	t.Run("report_preserves_verdict_memcap", func(t *testing.T) {
		plain := execRecord{Test: "TestM", Seed: 1, Class: clsInconclusive, Reason: memCapReason([]string{"n0.0"}), VirtualNS: int64(2 * time.Millisecond)}
		stallRec := execRecord{Test: "TestM", Seed: 1, Class: clsInconclusive, Reason: memCapReason([]string{"n0.0"}), capMonoReads: spinStallReads, VirtualNS: int64(2 * time.Millisecond)}
		rcPlain, _, repPlain := reportWith(t, withExecSet, nil, []string{"TestM"}, [][]execRecord{{plain}})
		rcHint, _, repHint := reportWith(t, withExecSet, nil, []string{"TestM"}, [][]execRecord{{stallRec}})
		if rcHint != 3 || rcHint != rcPlain || repHint.Exit != repPlain.Exit {
			t.Errorf("exit changed: plain %d/%d vs hint %d/%d", rcPlain, repPlain.Exit, rcHint, repHint.Exit)
		}
		if repHint.Tests[0].Rollup != repPlain.Tests[0].Rollup || repHint.Tests[0].Seeds[0].Class != repPlain.Tests[0].Seeds[0].Class {
			t.Errorf("verdict changed: plain %s/%s vs hint %s/%s",
				repPlain.Tests[0].Rollup, repPlain.Tests[0].Seeds[0].Class,
				repHint.Tests[0].Rollup, repHint.Tests[0].Seeds[0].Class)
		}
		if repPlain.Hint != "" || !strings.Contains(repHint.Hint, "TestM stopped on the guest memory cap while reading the clock without blocking") {
			t.Errorf("hints: plain %q, hint %q", repPlain.Hint, repHint.Hint)
		}
	})
}

// spinStallCause reports whether hint is a spin-stall hint on bound, in
// either form: the pending-timer text (a clock wait was pending) or the
// conditional clock-read text (the streak alone). Which one an end-to-end
// row gets depends on whether its runtime idled into poll_oneoff; the unit
// rows of TestExecSpinStallHint pin which evidence gives which text.
func spinStallCause(hint, bound string) bool {
	return strings.Contains(hint, "on "+bound+" with a pending timer") || strings.Contains(hint, "on "+bound+" while reading the clock without blocking")
}
