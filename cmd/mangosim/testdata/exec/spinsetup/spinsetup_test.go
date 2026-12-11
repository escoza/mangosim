// Package spinsetup is the mangosim exec fixture for hunt bug 5: a TestMain
// whose setup sleeps 20ms before m.Run, so every test starts at virtual
// 20ms - more than the hint's whole run used to be allowed. The stall tests
// then freeze the clock exactly there, and the hint must still fire, naming
// the position from the test's own start (exec_spinhunt_test.go, cases H8
// and H10). Built for wasip1 only.
package spinsetup

import (
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestMain sleeps 20ms of virtual time before the tests run.
func TestMain(m *testing.M) {
	time.Sleep(20 * time.Millisecond)
	os.Exit(m.Run())
}

// spin freezes the clock with 4 runnable goroutines for as long as the
// caller's main goroutine waits on its sleep.
func spin() (stop *atomic.Bool, wg *sync.WaitGroup) {
	var mu sync.Mutex
	n := 0
	stop = new(atomic.Bool)
	wg = new(sync.WaitGroup)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				mu.Lock()
				n++
				mu.Unlock()
				runtime.Gosched()
			}
		}()
	}
	return stop, wg
}

// TestSleepSpinAfterSetup stalls exactly as TestSleepSpin does, but from
// virtual 20ms: its goroutines keep the clock frozen there while main's 1s
// sleep stays pending, and the run ends on the wall timeout. The hint must
// fire despite the 20ms of TestMain setup (hunt bug 5).
func TestSleepSpinAfterSetup(t *testing.T) {
	stop, wg := spin()
	time.Sleep(time.Second)
	stop.Store(true)
	wg.Wait()
}

// TestSleepSpinAgain is a second stall of the same shape, so a MANGOSIM_WHOLE
// run has two of them and -shuffle runs them in either order (hunt bug 6:
// the hint must not depend on the order).
func TestSleepSpinAgain(t *testing.T) {
	stop, wg := spin()
	time.Sleep(time.Second)
	stop.Store(true)
	wg.Wait()
}
