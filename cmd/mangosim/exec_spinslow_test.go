package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestExecSpinSlowHandoff pins that the clock-read streak alone also tells a
// test that only runs long to raise MANGOSIM_TIMEOUT, and that the controls
// stay silent, against real wasip1 fixtures:
//   - TestProbeSlowIO (file writes, one goroutine) is only slow: rc 1, wall
//     timeout, no hint.
//   - TestProbeAllocChurn (a 1 MiB allocation per iteration) is also only
//     slow, but its GC workers switch goroutines, so on a fast host its
//     clock-read streak can cross spinStallReads in 150 ms of wall. It must
//     never get the pending-timer text; it may get the conditional streak
//     text, which also says to raise MANGOSIM_TIMEOUT (review 2131 round 1,
//     non-blocking alloc-churn item).
//   - TestProbeChanPingPong hands an int between two goroutines over
//     unbuffered channels for longer than the wall timeout: no sleep, timer
//     or clock call of its own, but its scheduling rounds read the monotonic
//     clock, so it earns the clock-read streak. The hint must be the streak
//     text and end by naming MANGOSIM_TIMEOUT, since it only runs long.
func TestExecSpinSlowHandoff(t *testing.T) {
	trapWasm := buildTestWasm(t, filepath.Join(testWd, spintrapDir))
	env := map[string]string{
		"MANGOSIM_SEEDS":           "1:1",
		"MANGOSIM_TIMEOUT":         "150ms",
		"MANGOSIM_TIMEOUT_PREEMPT": "1",
	}
	const pingPongHint = "TestProbeChanPingPong stopped on wall timeout while reading the clock without blocking, so virtual time never advanced; if it waits on a time.Sleep or timer, that never fired: a loop that polls without blocking stalls the clock (MANGOSIM_CLOCK_CHARGE=1us advances it per clock read, MANGOSIM_SPIN_YIELD=1ms per 1024 host calls); if it only runs long, handing work between goroutines, raise MANGOSIM_TIMEOUT"
	// The allocation loop's GC workers can grow the streak, so it may also
	// end with the same conditional text under its own name.
	allocChurnStreak := strings.Replace(pingPongHint, "TestProbeChanPingPong", "TestProbeAllocChurn", 1)
	for _, tc := range []struct {
		name     string
		wantHint string
		mayHint  string // a second accepted hint; "" = only wantHint
	}{
		{"TestProbeAllocChurn", "", allocChurnStreak},
		{"TestProbeSlowIO", "", ""},
		{"TestProbeChanPingPong", pingPongHint, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rc, out, rep := runExec(t, spintrapDir, trapWasm, env, "-test.run=^"+tc.name+"$")
			tt := testByName(rep, tc.name)
			if rc != 1 || tt == nil || tt.Rollup != rollTimeout {
				t.Fatalf("%s: rc=%d %+v, want rc=1 %s (the test outlasts 150ms of wall)\n%s", tc.name, rc, tt, rollTimeout, out)
			}
			if rep.Hint != tc.wantHint && rep.Hint != tc.mayHint {
				t.Errorf("%s: hint =\n%q\nwant\n%q\nor\n%q\n%s", tc.name, rep.Hint, tc.wantHint, tc.mayHint, out)
			}
		})
	}
}

// TestSpinStallHintStreakText pins the whole spin-stall hint text over every
// knob state and each stall evidence: the clock-read streak alone (monoReads,
// no pending wait), a pending clock wait alone, and both at once. The streak
// rows end by naming MANGOSIM_TIMEOUT, because a test handing work between
// goroutines can run long with no timer pending; the pending-wait rows and
// the both-evidence rows do not, since a real stalled timer is what they
// describe. The both rows also pin the precedence between the two checks: a
// pending wait wins over the streak, because raising MANGOSIM_TIMEOUT does
// not free a stalled timer (review 2131 round 1, blocking item 1).
func TestSpinStallHintStreakText(t *testing.T) {
	base := execRecord{
		Test:   "TestA",
		Seed:   1,
		Class:  clsTimeout,
		Reason: "wall timeout 500ms (MANGOSIM_TIMEOUT): the guest did not finish",
	}
	knobs := []struct {
		name        string
		clockCharge time.Duration
		spinYield   time.Duration
		advanced    string
		knobText    string
	}{
		{"neither", 0, 0,
			"virtual time never advanced",
			"MANGOSIM_CLOCK_CHARGE=1us advances it per clock read, MANGOSIM_SPIN_YIELD=1ms per 1024 host calls"},
		{"clock_charge_only", time.Microsecond, 0,
			"virtual time never advanced",
			"MANGOSIM_SPIN_YIELD=1ms advances it per 1024 host calls"},
		{"spin_yield_only", 0, time.Millisecond,
			"virtual time advanced only by the spin waits",
			"MANGOSIM_CLOCK_CHARGE=1us advances it per clock read"},
		{"both", time.Microsecond, time.Millisecond,
			"virtual time advanced only by the spin waits",
			"both MANGOSIM_CLOCK_CHARGE and MANGOSIM_SPIN_YIELD were already on"},
	}
	evidences := []struct {
		name string
		set  func(*execRecord)
		want func(advanced, knobs string) string
	}{
		{"streak", func(r *execRecord) {
			r.monoReads = spinStallReads
			r.pendWait = 0
		}, func(advanced, knobs string) string {
			return "TestA stopped on wall timeout while reading the clock without blocking, so " + advanced +
				"; if it waits on a time.Sleep or timer, that never fired: a loop that polls without blocking stalls the clock (" +
				knobs + "); if it only runs long, handing work between goroutines, raise MANGOSIM_TIMEOUT"
		}},
		{"pending_wait", func(r *execRecord) {
			r.pendWait = spinStallMax + time.Millisecond
		}, func(advanced, knobs string) string {
			return "TestA stopped on wall timeout with a pending timer the virtual clock never reached: its goroutines stayed runnable, so " +
				advanced + " and a time.Sleep or timer it waits on never fired; a loop that polls without blocking stalls the clock (" +
				knobs + ")"
		}},
		{"both", func(r *execRecord) {
			r.pendWait = spinStallMax + time.Millisecond
			r.monoReads = spinStallReads
		}, func(advanced, knobs string) string {
			return "TestA stopped on wall timeout with a pending timer the virtual clock never reached: its goroutines stayed runnable, so " +
				advanced + " and a time.Sleep or timer it waits on never fired; a loop that polls without blocking stalls the clock (" +
				knobs + ")"
		}},
	}
	for _, k := range knobs {
		for _, e := range evidences {
			t.Run(k.name+"_"+e.name, func(t *testing.T) {
				rec := base
				e.set(&rec)
				got := spinStallHint(rec, &execOpts{clockCharge: k.clockCharge, spinYield: k.spinYield})
				want := e.want(k.advanced, k.knobText)
				if got != want {
					t.Errorf("hint =\n%q\nwant\n%q", got, want)
				}
			})
		}
	}
}
