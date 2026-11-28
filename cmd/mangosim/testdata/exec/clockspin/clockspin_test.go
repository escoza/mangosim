// Package clockspin is the mangosim exec fixture for MANGOSIM_CLOCK_CHARGE
// (TestExecClockChargeHeader): a test that spins on the clock for 1ms of
// virtual time (capped at 200000 reads) and then sleeps for a time that
// depends on whether the spin ended by the clock (charge on) or by the cap
// (charge off), so the trace differs between the two. It always fails, so
// the run records a trace. Built for wasip1 only.
package clockspin

import (
	"testing"
	"time"
)

func TestSpin(t *testing.T) {
	start := time.Now()
	n := 0
	for ; n < 200000 && time.Since(start) < time.Millisecond; n++ {
	}
	if n < 200000 {
		time.Sleep(10 * time.Millisecond) // the clock moved: charge on
	} else {
		time.Sleep(20 * time.Millisecond) // the cap ended the spin: charge off
	}
	t.Fatalf("spun %d reads", n)
}
