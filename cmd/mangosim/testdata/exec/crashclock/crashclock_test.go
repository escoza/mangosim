// Package crashclock is the fixture of TestExecClockEpochCrashHelper: a
// crash-helper test whose verdict depends on the simulated wall clock. Its
// recover step fails only while time.Now() is on 2026-12-01 (UTC), which is
// where MANGOSIM_CLOCK_EPOCH=2026-12-01T00:00:00Z puts the guest, and passes
// at the simulated clock's default start (2026-01-01) and at any other
// epoch. It also sleeps by the wall-clock second, so two epochs that differ
// modulo 7 give different traces. Its failure needs no crash, and it keys
// the same with or without one (see TestClockAtEpoch), so mangosim shrink
// -exec of a failing run at 2026-12-01 reaches 0 faults: a plan with no
// crash-point, under which the helper runs the scope with no crash and no
// log line. Built for wasip1 only.
package crashclock

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

// TestClockAtEpoch writes a file, crashes (or not), and in its recover step
// fails if and only if the wall clock is on 2026-12-01. Its one failure
// location is the t.Errorf's line, and it is the same with and without the
// crash: under a plan with no crash-point for the scope the helper prints no
// log line (crashtest's crashRecover, the host's k == 0, #1887), so shrink
// -exec's fail key (exec_shrink.go failKey, the sorted file:line locations)
// is "fail (crashclock_test.go:E)" for the recorded run and for the 0-fault
// candidate alike, and the shrink drops the crash-point. Before #1887 the
// no-crash run logged that line here, and recover was a t.Helper so that the
// log and the failure shared one location.
func TestClockAtEpoch(t *testing.T) {
	crashtest.CrashRecover(t,
		func(c *crashtest.Crash) {
			if err := os.WriteFile(filepath.Join(c.Dir, "a"), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			c.Ack("a")
		},
		func(c *crashtest.Crash) {
			now := time.Now()
			time.Sleep(10*time.Millisecond + time.Duration(now.Unix()%7)*time.Millisecond)
			if y, m, d := now.UTC().Date(); y == 2026 && m == time.December && d == 1 {
				t.Errorf("the clock is on 2026-12-01 now=%d (crashed: %v)", now.UnixNano(), c.Crashed())
			}
		})
}
