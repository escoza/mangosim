package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	spinmonosetupDir        = "testdata/exec/spinmonosetup"
	spinwholemainDir        = "testdata/exec/spinwholemain"
	spinwholemainnosleepDir = "testdata/exec/spinwholemainnosleep"
)

// TestExecSpinMemCapFixture checks the refused-memory-grow extension of the
// spin-stall report hint end-to-end against real wasip1 fixtures:
//   - badger_shape_spin_memcap: a guest that spins on monotonic clock reads
//     with no blocking call between them, between the allocations that reach
//     the guest memory cap, gets the hint in report.json, report.md and
//     stdout, with exit 3 and class inconclusive unchanged (the fresh streak
//     at the refusal is the evidence; the runtime parks after it, as it did
//     for badger TestCloseDBWhileReading).
//   - spin_memcap_wall_timeout: the same unbroken clock-read spin ending on a
//     wall timeout gets the hint, with exit 1 and class timeout unchanged.
//   - healthy_sleeps_memcap_no_hint: 1100 sleeps that all fire, then the
//     memory cap: no hint (review 5222 B1). Fails on c63ad21a.
//   - healthy_sleeps_timeout_no_hint: the same healthy shape ending on a wall
//     timeout: no hint (review 5222 B1). Fails on c63ad21a.
//   - alloc_memcap_no_spin: a guest that allocates until the guest memory cap
//     without spinning gets no hint.
//   - advance_virt_then_memcap: a guest that reads the clock while advancing
//     virtual time normally past spinStallMax and then hits the guest memory
//     cap gets no hint.
//   - setup_mono_alloc_no_hint: TestMain setup reads the clock 2000 times and
//     sleeps 20ms, then the test only allocates to the cap: no hint.
//   - setup_mono_spin_memcap: after the same TestMain setup, the test itself
//     spins on clock reads with no block between them until the cap: the hint
//     fires.
//   - whole_main_alloc_no_hint and whole_main_nosleep_alloc_no_hint: under
//     MANGOSIM_WHOLE=1 a clock-heavy TestMain (with and without a blocking
//     sleep) then an allocate-only test gets no hint: a whole-binary run has
//     no per-test start that would tell TestMain's reads from the test's
//     (review 5222 B2). Both fail on c63ad21a.
//
// The rows end on the guest memory cap the test sets (setExecTestMemCapPages,
// a small one: none of them reads the cap's size), not exec's 4 GiB default —
// the real 4 GiB limit is TestExecGrowToLimitIsMemoryCap's and
// TestExecMemCapCreep's (MANGOSIM_MEMCAP_BIG=1).
func TestExecSpinMemCapFixture(t *testing.T) {
	setExecTestMemCapPages(t, execTestMemCapPages)
	wasm := buildTestWasm(t, filepath.Join(testWd, spinstallDir))
	setupWasm := buildTestWasm(t, filepath.Join(testWd, spinmonosetupDir))
	wholeWasm := buildTestWasm(t, filepath.Join(testWd, spinwholemainDir))
	wholeNoSleepWasm := buildTestWasm(t, filepath.Join(testWd, spinwholemainnosleepDir))

	t.Run("badger_shape_spin_memcap", func(t *testing.T) {
		outDir := t.TempDir()
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "30s",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
			"MANGOSIM_OUT":             outDir,
		}
		rc, out, rep := runExec(t, spinstallDir, wasm, env, "-test.run=^TestSpinToMemCap$")
		tt := testByName(rep, "TestSpinToMemCap")
		if rc != 3 || tt == nil || tt.Rollup != rollInconclusive || len(tt.Seeds) != 1 || tt.Seeds[0].Class != clsInconclusive {
			t.Fatalf("badger shape: rc=%d %+v, want rc=3 %s\n%s", rc, tt, rollInconclusive, out)
		}
		if tt.Seeds[0].VirtualNS > int64(spinStallMax) {
			t.Fatalf("badger shape: virtual_ns=%d, want <= %d", tt.Seeds[0].VirtualNS, spinStallMax)
		}
		if !strings.Contains(rep.Hint, "TestSpinToMemCap") || !spinStallCause(rep.Hint, "the guest memory cap") ||
			!strings.Contains(rep.Hint, "MANGOSIM_CLOCK_CHARGE=1us") || !strings.Contains(rep.Hint, "MANGOSIM_SPIN_YIELD=1ms") {
			t.Fatalf("badger shape: hint = %q, want spin-stall hint naming TestSpinToMemCap on the guest memory cap\n%s", rep.Hint, out)
		}
		if !strings.Contains(out, "mangosim exec: hint: "+rep.Hint) {
			t.Errorf("badger shape: stdout lacks hint line:\n%s", out)
		}
		if md, err := os.ReadFile(filepath.Join(execPkgOut(t, outDir, spinstallDir), "report.md")); err != nil || !strings.Contains(string(md), "hint: "+rep.Hint) {
			t.Errorf("badger shape: report.md lacks hint line (err=%v):\n%s", err, md)
		}
	})

	t.Run("spin_memcap_wall_timeout", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "500ms",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spinstallDir, wasm, env, "-test.run=^TestSpinThenTimeout$")
		tt := testByName(rep, "TestSpinThenTimeout")
		if rc != 1 || tt == nil || tt.Rollup != rollTimeout || len(tt.Seeds) != 1 || tt.Seeds[0].Class != clsTimeout {
			t.Fatalf("wall timeout: rc=%d %+v, want rc=1 %s\n%s", rc, tt, rollTimeout, out)
		}
		if !strings.Contains(rep.Hint, "TestSpinThenTimeout") || !spinStallCause(rep.Hint, "wall timeout") {
			t.Fatalf("wall timeout: hint = %q, want spin-stall hint naming TestSpinThenTimeout on wall timeout\n%s", rep.Hint, out)
		}
	})

	t.Run("healthy_sleeps_memcap_no_hint", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "30s",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spinstallDir, wasm, env, "-test.run=^TestTimedSleepsMemCap$")
		tt := testByName(rep, "TestTimedSleepsMemCap")
		if rc != 3 || tt == nil || tt.Rollup != rollInconclusive || len(tt.Seeds) != 1 || tt.Seeds[0].Class != clsInconclusive {
			t.Fatalf("healthy sleeps cap: rc=%d %+v, want rc=3 %s\n%s", rc, tt, rollInconclusive, out)
		}
		if tt.Seeds[0].VirtualNS > int64(spinStallMax) {
			t.Fatalf("healthy sleeps cap: virtual_ns=%d, want <= %d (every sleep fired, so the run is near its start)", tt.Seeds[0].VirtualNS, spinStallMax)
		}
		if rep.Hint != "" {
			t.Fatalf("healthy sleeps cap: hint = %q, want empty: the 1100 sleeps fired, so no clock-read streak reached the cap\n%s", rep.Hint, out)
		}
	})

	t.Run("healthy_sleeps_timeout_no_hint", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "500ms",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spinstallDir, wasm, env, "-test.run=^TestTimedSleepsTimeout$")
		tt := testByName(rep, "TestTimedSleepsTimeout")
		if rc != 1 || tt == nil || tt.Rollup != rollTimeout || len(tt.Seeds) != 1 || tt.Seeds[0].Class != clsTimeout {
			t.Fatalf("healthy sleeps timeout: rc=%d %+v, want rc=1 %s\n%s", rc, tt, rollTimeout, out)
		}
		if rep.Hint != "" {
			t.Fatalf("healthy sleeps timeout: hint = %q, want empty: the 1100 sleeps fired, so no clock-read streak reached the wall limit\n%s", rep.Hint, out)
		}
	})

	t.Run("alloc_memcap_no_spin", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "30s",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spinstallDir, wasm, env, "-test.run=^TestAllocMemCapNoSpin$")
		tt := testByName(rep, "TestAllocMemCapNoSpin")
		if rc != 3 || tt == nil || tt.Rollup != rollInconclusive || len(tt.Seeds) != 1 || tt.Seeds[0].Class != clsInconclusive {
			t.Fatalf("alloc no spin: rc=%d %+v, want rc=3 %s\n%s", rc, tt, rollInconclusive, out)
		}
		if tt.Seeds[0].VirtualNS > int64(spinStallMax) {
			t.Fatalf("alloc no spin: virtual_ns=%d, want <= %d", tt.Seeds[0].VirtualNS, spinStallMax)
		}
		if rep.Hint != "" {
			t.Fatalf("alloc no spin: hint = %q, want empty\n%s", rep.Hint, out)
		}
	})

	t.Run("advance_virt_then_memcap", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "30s",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spinstallDir, wasm, env, "-test.run=^TestAdvanceVirtThenMemCap$")
		tt := testByName(rep, "TestAdvanceVirtThenMemCap")
		if rc != 3 || tt == nil || tt.Rollup != rollInconclusive || len(tt.Seeds) != 1 || tt.Seeds[0].Class != clsInconclusive {
			t.Fatalf("advance virt: rc=%d %+v, want rc=3 %s\n%s", rc, tt, rollInconclusive, out)
		}
		if tt.Seeds[0].VirtualNS <= int64(spinStallMax) {
			t.Fatalf("advance virt: virtual_ns=%v, want > %v", time.Duration(tt.Seeds[0].VirtualNS), spinStallMax)
		}
		if rep.Hint != "" {
			t.Fatalf("advance virt: hint = %q, want empty\n%s", rep.Hint, out)
		}
	})

	t.Run("setup_mono_alloc_no_hint", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "30s",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spinmonosetupDir, setupWasm, env, "-test.run=^TestAllocAfterSetupMemCap$")
		tt := testByName(rep, "TestAllocAfterSetupMemCap")
		if rc != 3 || tt == nil || tt.Rollup != rollInconclusive || len(tt.Seeds) != 1 || tt.Seeds[0].Class != clsInconclusive {
			t.Fatalf("setup alloc: rc=%d %+v, want rc=3 %s\n%s", rc, tt, rollInconclusive, out)
		}
		if rep.Hint != "" {
			t.Fatalf("setup alloc: hint = %q, want empty (TestMain's reads end in its 20ms sleep)\n%s", rep.Hint, out)
		}
	})

	t.Run("setup_mono_spin_memcap", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "30s",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spinmonosetupDir, setupWasm, env, "-test.run=^TestSpinAfterSetupMemCap$")
		tt := testByName(rep, "TestSpinAfterSetupMemCap")
		if rc != 3 || tt == nil || tt.Rollup != rollInconclusive || len(tt.Seeds) != 1 || tt.Seeds[0].Class != clsInconclusive {
			t.Fatalf("setup spin: rc=%d %+v, want rc=3 %s\n%s", rc, tt, rollInconclusive, out)
		}
		if !strings.Contains(rep.Hint, "TestSpinAfterSetupMemCap") || !spinStallCause(rep.Hint, "the guest memory cap") {
			t.Fatalf("setup spin: hint = %q, want spin-stall hint naming TestSpinAfterSetupMemCap on the guest memory cap\n%s", rep.Hint, out)
		}
	})

	t.Run("whole_main_alloc_no_hint", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "30s",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
			"MANGOSIM_WHOLE":           "1",
		}
		rc, out, rep := runExec(t, spinwholemainDir, wholeWasm, env, "-test.run=^TestAllocOnly$")
		if rc != 3 {
			t.Fatalf("whole main: rc=%d, want rc=3 (inconclusive on the memory cap)\n%s", rc, out)
		}
		if rep.Hint != "" {
			t.Fatalf("whole main: hint = %q, want empty: TestMain's reads are not the test's, and a whole-binary run has no per-test start\n%s", rep.Hint, out)
		}
	})

	t.Run("whole_main_nosleep_alloc_no_hint", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "30s",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
			"MANGOSIM_WHOLE":           "1",
		}
		rc, out, rep := runExec(t, spinwholemainnosleepDir, wholeNoSleepWasm, env, "-test.run=^TestAllocOnly$")
		if rc != 3 {
			t.Fatalf("whole main no sleep: rc=%d, want rc=3 (inconclusive on the memory cap)\n%s", rc, out)
		}
		if rep.Hint != "" {
			t.Fatalf("whole main no sleep: hint = %q, want empty: TestMain's reads are not the test's, and a whole-binary run has no per-test start\n%s", rep.Hint, out)
		}
	})
}
