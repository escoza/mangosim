// Fixture for TestExecSchedPingPong (cmd/mangosim/exec_sched_test.go): a correct
// program that must terminate under every scheduling order. Two goroutines
// ping-pong until a third sets a flag. Under the sched set's pct mode, a
// goroutine demoted at a change point used to stay demoted for the rest of
// the run, so when C was the one demoted, A and B (always runnable) kept it
// from ever running and the test hung until its timeout.
package pingpong

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestPingPong(t *testing.T) {
	var done atomic.Bool
	ping, pong := make(chan int), make(chan int)
	kick := make(chan int, 1) // A wakes C through it; C needs many kicks
	go func() {               // A
		for !done.Load() {
			select {
			case ping <- 1:
			case <-pong:
			}
			select {
			case kick <- 1:
			default:
			}
		}
	}()
	go func() { // B
		for !done.Load() {
			select {
			case <-ping:
			case pong <- 1:
			}
		}
	}()
	finished := make(chan struct{})
	go func() { // C
		for i := 0; i < 5000; i++ {
			<-kick
		}
		done.Store(true)
		close(finished)
	}()
	// A virtual-time bound: it fires only if everything is idle, so a
	// starved C shows as the wall timeout of mangosim exec (MANGOSIM_TIMEOUT).
	select {
	case <-finished:
	case <-time.After(30 * time.Second):
		t.Fatal("goroutine C never set the flag")
	}
}
