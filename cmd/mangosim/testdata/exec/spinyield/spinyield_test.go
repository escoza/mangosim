// Package spinyield is the mangosim exec fixture for the wall-timeout spin
// report (exec_timeoutspin_test.go): a guest that spin-waits on a condition
// no other goroutine ever sets, yielding with a short time.Sleep each turn.
// Each sleep is a poll_oneoff whose deadline the virtual clock reaches at
// once, so every turn ends a scheduler step while virtual time advances by
// only the sleep: many steps, a nearly frozen clock, the watchdog
// (MANGOSIM_WATCHDOG, one step that never yields) never sees it. The control
// sleeps 2ms a turn: its waits are milliseconds each, so virtual time
// advances with them and the run is only slow. TestBusyHandoff is the
// counter-case: CPU-bound work with goroutine handoffs and no timers, which
// steps only through MANGOSIM_SPIN_YIELD's forced waits and must be reported
// as the measured facts, never "spinning". Built for wasip1 only.
package spinyield

import (
	"sync/atomic"
	"testing"
	"time"
)

// stop is never set: both tests wait on it until the wall timeout stops the
// run, like a caller whose condition never arrives.
var stop atomic.Bool

// TestYieldSpin spin-waits on stop with a 20us sleep a turn: the sleep's
// poll_oneoff ends a scheduler step every turn and advances the clock 20us,
// so the wall timeout stops it mid-spin with the clock barely moved.
func TestYieldSpin(t *testing.T) {
	for !stop.Load() {
		time.Sleep(20 * time.Microsecond)
	}
}

// TestSleepProgress sleeps 2ms a turn: its waits are real, milliseconds
// each, so virtual time advances 2ms a step and the run is only slow when
// the wall timeout stops it (MANGOSIM_VIRTUAL_LIMIT, 1h, stays far above
// what it reaches).
func TestSleepProgress(t *testing.T) {
	for !stop.Load() {
		time.Sleep(2 * time.Millisecond)
	}
}

// TestBusyHandoff is CPU-bound work with goroutine handoffs and no timers:
// two goroutines hand values over unbuffered channels and read the clock a
// turn (clock_time_get, a host call that neither waits nor moves the
// clock). It takes scheduler steps only when MANGOSIM_SPIN_YIELD arms the
// host's forced wait (a wait of the host's making, not a guest timer), so
// the run is stoppable in many steps while its own clock stays frozen: the
// counter-case for the wall-timeout reason, which must report the measured
// window and name both hypotheses, never "spinning" (exec_timeoutspin_test).
func TestBusyHandoff(t *testing.T) {
	in, out := make(chan int), make(chan int)
	go func() {
		for v := range in {
			_ = time.Now().UnixNano() // a host call a turn, no timer
			out <- v
		}
	}()
	for i := 0; ; i++ {
		in <- i
		<-out
	}
}
