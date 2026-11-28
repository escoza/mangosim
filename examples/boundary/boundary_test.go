package boundary

import (
	"testing"
	"time"
)

// TestSleepOvershoots is the stable-fail caveat of docs/troubleshooting.md: a test can
// pass natively and stable-fail under mangosim without being broken. Natively
// time.Sleep(d) returns a little after its deadline (scheduler overshoot), so
// time.Now() is strictly After(start.Add(d)) and the test passes. Under mangosim
// the virtual clock sits exactly on the sleep's deadline when it returns:
// Now() is exactly start+d, the strict After is false, and every seed fails
// (stable-fail, so `go test -exec 'mangosim exec' ./examples/boundary` reports
// this test as a failure; that failure is the demo). TestSleepDeadlineMet
// beside it is the fixed form and passes in both places.
func TestSleepOvershoots(t *testing.T) {
	const d = 100 * time.Millisecond
	start := time.Now()
	time.Sleep(d)
	if !time.Now().After(start.Add(d)) {
		t.Fatalf("time.Sleep(%s) returned at exactly start+%s", d, d)
	}
}

// TestSleepDeadlineMet is TestSleepOvershoots with the inclusive comparison:
// now is not before the deadline (now >= start+d), which holds when the clock
// is exactly on the deadline (mangosim) and when the sleep overshot (native). It
// passes natively and on every seed under mangosim.
func TestSleepDeadlineMet(t *testing.T) {
	const d = 100 * time.Millisecond
	start := time.Now()
	time.Sleep(d)
	if now := time.Now(); now.Before(start.Add(d)) {
		t.Fatalf("time.Sleep(%s) returned at start+%v, before the deadline", d, now.Sub(start))
	}
}
