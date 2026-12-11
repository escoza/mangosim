// Package spinteardown is the mangosim exec fixture for hunt bug 2: a TestMain
// whose teardown, after every test has passed, yields 5000 times with a timer
// pending (each scheduler round reads the clock, a host call that never
// blocks: the spin-stall hint's unblocked-call streak) and then traps. The
// run's record carries the test's own --- PASS verdict, a wasm trap, and the
// streak - every shape the spin-stall hint used to fire on - and the hint
// must stay silent, because the test already reached its verdict
// (exec_spinhunt_test.go, case H3teardown). The yields are bounded, so the
// run reaches its trap (a sleep beside an unbounded spinner would stall the
// clock and end on the wall timeout instead). The teardown exits before any
// of that on a -test.list run, which must still list. Built for wasip1 only.
package spinteardown

import (
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestMain runs the tests, then - on a run that ran them, never on
// -test.list - yields 5000 times with an hour-long timer pending, and traps.
func TestMain(m *testing.M) {
	code := m.Run()
	for _, a := range os.Args {
		if strings.HasPrefix(a, "-test.list") {
			os.Exit(code)
		}
	}
	tm := time.AfterFunc(time.Hour, func() {})
	for range 5000 {
		runtime.Gosched()
	}
	tm.Stop()
	runtime.Breakpoint()
	os.Exit(code)
}

// TestPass passes at once; its verdict is printed long before the teardown
// traps.
func TestPass(t *testing.T) {}
