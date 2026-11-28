// Package clockphase is the mangosim exec fixture for MANGOSIM_CLOCK_PHASE
// (TestExecClockPhaseHeader): a test that writes a file and compares its
// mtime with the time.Now of the write (consistent=true when both are in the
// same second), then sleeps for a time that depends on whether the realtime
// clock is in the first minute of 2026 (phase off) or later (phase on), so
// the trace differs between the two. It always fails, so the run records a
// trace. Built for wasip1 only.
package clockphase

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPhase(t *testing.T) {
	now := time.Now()
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	consistent := fi.ModTime().Unix() == now.Unix()
	off := now.Unix()-1767225600 < 60
	if off {
		time.Sleep(10 * time.Millisecond)
	} else {
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("consistent=%v off=%v now=%d mtime=%d", consistent, off, now.UnixNano(), fi.ModTime().UnixNano())
}
