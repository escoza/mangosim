// Package clocksleep is the exec fixture for the clock step's body question:
// a test that only sleeps and fails with fixed text, so its trace body holds
// nothing derived from a clock reading — no read count, no wall time — and
// what the step does to it is the sleep's wake time alone. Built for wasip1
// only.
package clocksleep

import (
	"testing"
	"time"
)

func TestSleeps(t *testing.T) {
	time.Sleep(5 * time.Millisecond)
	t.Fatal("slept and woke")
}
