// Package disklat is the mangosim exec fixture for MANGOSIM_READ_LAT,
// MANGOSIM_WRITE_LAT and MANGOSIM_OP_LAT (TestExecCallLatHeader): a test that
// creates, writes, reads back and stats a file, and fails with the virtual
// time those calls took, so the trace depends on the knobs (zero with them
// off). It always fails, so the run records a trace. Built for wasip1 only.
package disklat

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDiskLat(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	start := time.Now()
	if err := os.WriteFile(p, []byte("disk latency"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(p); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal(err)
	}
	t.Fatalf("disk calls took %v", time.Since(start))
}
