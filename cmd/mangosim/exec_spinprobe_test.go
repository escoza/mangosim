package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	spinprobesDir     = "testdata/exec/spinprobes"
	spinprobesetupDir = "testdata/exec/spinprobesetup"
	spinchildDir      = "testdata/exec/spinchild"
)

// TestExecSpinProbeRows is the round-2 and round-3 review's probe set
// (reviews pr77-gemini-r2 and pr77-gemini-r3). Each row is one claim's
// scenario, built as a real wasip1 fixture under testdata/exec/spinprobes and
// spinprobesetup:
//   - stale_loop_then_alloc (claim 1): a finite clock-read loop that ends,
//     then pure allocations to the cap. The reads all precede the allocation
//     work, so they are no evidence of a stall at the bound: no hint. Fails on
//     17f68552, where the refusal-time streak is 3218 with no read since the
//     last successful grow.
//   - stale_loop_then_alloc_reads (round-3 claim 1): the same 2000-read loop,
//     then a silent 128-allocation stretch (at least one grow happens inside
//     it, and it ends low enough under the test's cap that the next phase
//     reaches the refusal), then one clock read per allocation to the cap, so
//     the freshness check passes on one read but the recorded streak still
//     carries fewer than 1024 reads from after the finished loop: no hint.
//     Fails on 656e89a6.
//   - setup_spin_timeout_no_hint also covers round-3 claim 2: TestMain now
//     sleeps in its teardown, so the listing run's end streak is 0 while the
//     test run is stopped before the teardown; the subtraction must use the
//     setup streak, not the listing run's end. Fails on 656e89a6.
//   - child_cap_not_parent_evidence (round-3 claim 3): a parent starts an
//     un-waited child that spins to its own cap and exits, reads EOF, sleeps
//     5 ms, then allocates cleanly to its own cap; the child's refusal-time
//     streak is not the parent's, so no hint. Fails on 656e89a6, where
//     maxCapMonoReads takes the max over the dead child too.
//   - spin_during_alloc (claim 1's positive control): the same cap, but the
//     clock reads run between the memory grows, so the streak is still growing
//     at the refusal: the hint fires.
//   - healthy_busy_loop (claim 3): 1200 iterations that each read the clock,
//     allocate 128 KiB and sleep 100us; every sleep fires (virtual time
//     advances 120ms), then the cap: no hint. The slabs are 128 KiB so all
//     1200 rounds run under the capped test rows' 256 MiB cap (150 MiB
//     retained) and the 1200 reads pass spinStallReads in total — only the
//     sleeps keep the streak at the refusal short.
//   - setup_spin_alloc_no_hint (claim 1, TestMain half): TestMain spins with no
//     block after it, then the test only allocates to the cap: no hint. Fails
//     on 17f68552.
//   - setup_spin_timeout_no_hint (claim 1's TestMain half on a wall timeout):
//     the same TestMain, then non-spinning work to the timeout: the listing
//     run's carried streak (listMono) is subtracted, no hint. Fails on
//     17f68552.
//   - whole_setup_spin_timeout_no_hint (claim 2): MANGOSIM_WHOLE=1, TestMain
//     spins, then a non-spinning test hits the wall timeout: a whole-binary run
//     has no per-test start, so the clock-read evidence never fires. Fails on
//     17f68552.
//
// Claim 4's dead child is covered by the unit rows of TestExecSpinStallHint
// (a stopped record carrying a cap refusal some other ending followed) and by
// host's TestCapMonoReads (maxCapMonoReads over child procs): a child that
// allocates 4 GiB takes long enough that an end-to-end row would have to hold
// the parent's wall timeout past it, and the reap removes a waited child
// anyway.
//
// The rows that end on the cap do so on the guest memory cap the test sets
// (setExecTestMemCapPages, a small one: none of them reads the cap's size),
// not exec's 4 GiB default.
func TestExecSpinProbeRows(t *testing.T) {
	setExecTestMemCapPages(t, execTestMemCapPages)
	probes := buildTestWasm(t, filepath.Join(testWd, spinprobesDir))
	setup := buildTestWasm(t, filepath.Join(testWd, spinprobesetupDir))
	child := buildStdWasm(t, filepath.Join(testWd, spinchildDir), defaultStd)

	t.Run("stale_loop_then_alloc", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "30s",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spinprobesDir, probes, env, "-test.run=^TestStaleLoopThenAlloc$")
		tt := testByName(rep, "TestStaleLoopThenAlloc")
		if rc != 3 || tt == nil || tt.Rollup != rollInconclusive || len(tt.Seeds) != 1 || tt.Seeds[0].Class != clsInconclusive {
			t.Fatalf("stale loop: rc=%d %+v, want rc=3 %s\n%s", rc, tt, rollInconclusive, out)
		}
		if rep.Hint != "" {
			t.Fatalf("stale loop: hint = %q, want empty: the clock-read loop ended before the allocations that hit the cap, so the streak is stale\n%s", rep.Hint, out)
		}
	})

	t.Run("stale_loop_then_alloc_reads", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "30s",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spinprobesDir, probes, env, "-test.run=^TestStaleLoopThenAllocReads$")
		tt := testByName(rep, "TestStaleLoopThenAllocReads")
		if rc != 3 || tt == nil || tt.Rollup != rollInconclusive || len(tt.Seeds) != 1 || tt.Seeds[0].Class != clsInconclusive {
			t.Fatalf("stale loop reads: rc=%d %+v, want rc=3 %s\n%s", rc, tt, rollInconclusive, out)
		}
		if rep.Hint != "" {
			t.Fatalf("stale loop reads: hint = %q, want empty: the 2000-read loop ended before the allocation work that hit the cap, and fewer than 1024 reads followed it\n%s", rep.Hint, out)
		}
	})

	t.Run("spin_during_alloc", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "30s",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spinprobesDir, probes, env, "-test.run=^TestSpinDuringAlloc$")
		tt := testByName(rep, "TestSpinDuringAlloc")
		if rc != 3 || tt == nil || tt.Rollup != rollInconclusive || len(tt.Seeds) != 1 || tt.Seeds[0].Class != clsInconclusive {
			t.Fatalf("spin during alloc: rc=%d %+v, want rc=3 %s\n%s", rc, tt, rollInconclusive, out)
		}
		if !strings.Contains(rep.Hint, "TestSpinDuringAlloc") || !spinStallCause(rep.Hint, "the guest memory cap") {
			t.Fatalf("spin during alloc: hint = %q, want spin-stall hint naming TestSpinDuringAlloc on the guest memory cap\n%s", rep.Hint, out)
		}
	})

	t.Run("healthy_busy_loop", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "30s",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spinprobesDir, probes, env, "-test.run=^TestHealthyBusyLoop$")
		tt := testByName(rep, "TestHealthyBusyLoop")
		if rc != 3 || tt == nil || tt.Rollup != rollInconclusive || len(tt.Seeds) != 1 || tt.Seeds[0].Class != clsInconclusive {
			t.Fatalf("healthy busy loop: rc=%d %+v, want rc=3 %s\n%s", rc, tt, rollInconclusive, out)
		}
		if tt.Seeds[0].VirtualNS <= int64(spinStallMax) {
			t.Fatalf("healthy busy loop: virtual_ns=%v, want > %v (the 1200 sleeps fired)", tt.Seeds[0].VirtualNS, spinStallMax)
		}
		// All 1200 rounds must run: 1200 sleeps of 100us are at least 120ms of
		// virtual time. A round the cap cut off would leave the 1200 reads
		// under spinStallReads and the row would no longer test claim 3.
		if tt.Seeds[0].VirtualNS < int64(120*time.Millisecond) {
			t.Fatalf("healthy busy loop: virtual_ns=%v, want >= 120ms (all 1200 rounds must run; the 128 KiB slabs keep the loop under the test's cap)", time.Duration(tt.Seeds[0].VirtualNS))
		}
		if rep.Hint != "" {
			t.Fatalf("healthy busy loop: hint = %q, want empty: every sleep fired between the clock reads\n%s", rep.Hint, out)
		}
	})

	t.Run("setup_spin_alloc_no_hint", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "30s",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spinprobesetupDir, setup, env, "-test.run=^TestAllocAfterSpinMain$")
		tt := testByName(rep, "TestAllocAfterSpinMain")
		if rc != 3 || tt == nil || tt.Rollup != rollInconclusive || len(tt.Seeds) != 1 || tt.Seeds[0].Class != clsInconclusive {
			t.Fatalf("setup spin alloc: rc=%d %+v, want rc=3 %s\n%s", rc, tt, rollInconclusive, out)
		}
		if rep.Hint != "" {
			t.Fatalf("setup spin alloc: hint = %q, want empty: TestMain's reads are not the test's\n%s", rep.Hint, out)
		}
	})

	t.Run("setup_spin_timeout_no_hint", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "500ms",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spinprobesetupDir, setup, env, "-test.run=^TestTimeoutAfterSpinMain$")
		if rc != 1 {
			t.Fatalf("setup spin timeout: rc=%d, want rc=1 (wall timeout)\n%s", rc, out)
		}
		if rep.Hint != "" {
			t.Fatalf("setup spin timeout: hint = %q, want empty: the listing run carries TestMain's 3000 reads, so the test's own streak is below the threshold\n%s", rep.Hint, out)
		}
	})

	t.Run("child_cap_not_parent_evidence", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "120s",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
		}
		rc, out, rep := runExec(t, spinchildDir, child, env, "-test.run=^TestParentAfterChildCap$")
		tt := testByName(rep, "TestParentAfterChildCap")
		if rc != 3 || tt == nil || tt.Rollup != rollInconclusive || len(tt.Seeds) != 1 || tt.Seeds[0].Class != clsInconclusive {
			t.Fatalf("child cap: rc=%d %+v, want rc=3 %s\n%s", rc, tt, rollInconclusive, out)
		}
		if rep.Hint != "" {
			t.Fatalf("child cap: hint = %q, want empty: the un-waited child's streak is not the parent's\n%s", rep.Hint, out)
		}
	})

	t.Run("whole_setup_spin_timeout_no_hint", func(t *testing.T) {
		env := map[string]string{
			"MANGOSIM_SEEDS":           "1:1",
			"MANGOSIM_TIMEOUT":         "500ms",
			"MANGOSIM_TIMEOUT_PREEMPT": "1",
			"MANGOSIM_WHOLE":           "1",
		}
		rc, out, rep := runExec(t, spinprobesetupDir, setup, env, "-test.run=^TestTimeoutAfterSpinMain$")
		if rc != 1 {
			t.Fatalf("whole setup timeout: rc=%d, want rc=1 (wall timeout)\n%s", rc, out)
		}
		if rep.Hint != "" {
			t.Fatalf("whole setup timeout: hint = %q, want empty: a whole-binary run has no per-test start that would tell TestMain's reads from the test's\n%s", rep.Hint, out)
		}
	})
}
