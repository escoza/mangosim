// Package spinwrite is the mangosim exec fixture for MANGOSIM_SPIN_YIELD
// (exec_spinyield_test.go): tests that loop on fd_write (a log line to
// stderr per iteration) and never block, so virtual time moves only if the
// host's spin waits move it. Built for wasip1 only.
package spinwrite

import (
	"fmt"
	"os"
	"testing"
	"time"
)

// TestSpinUntil spins until 5ms of virtual time have passed: it passes with
// MANGOSIM_SPIN_YIELD on and runs into MANGOSIM_TIMEOUT with it off.
func TestSpinUntil(t *testing.T) {
	start := time.Now()
	for i := 0; time.Since(start) < 5*time.Millisecond; i++ {
		fmt.Fprintf(os.Stderr, "e%d\n", i)
	}
}

// TestSpin spins for 5ms of virtual time, capped at 20000 writes, then
// sleeps for a time that depends on how the spin ended (the clock with the
// knob on, the cap with it off), so the traces differ. It always fails, so
// the run records a trace.
func TestSpin(t *testing.T) {
	start := time.Now()
	n := 0
	for ; n < 20000 && time.Since(start) < 5*time.Millisecond; n++ {
		fmt.Fprintf(os.Stderr, "e%d\n", n)
	}
	if n < 20000 {
		time.Sleep(10 * time.Millisecond) // time moved: spin waits on
	} else {
		time.Sleep(20 * time.Millisecond) // the cap ended the spin: off
	}
	t.Fatalf("spun %d writes", n)
}
