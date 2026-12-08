// Package spin is the mangosim exec fixture for the worker's wall limit
// (exec_super_test.go): a passing test, a guest that spins without a host
// call (only the supervisor's kill stops it in the worker), one that spins on
// a host call (the worker stops it at the first call past the limit), and one
// that spins only when no fault came (the faults-off baseline re-run of a
// test that failed under faults). Built for wasip1 only.
package spin

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestPass also proves the package directory mount and TMPDIR.
func TestPass(t *testing.T) {
	if err := os.WriteFile(filepath.Join(t.TempDir(), "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

var sink int

// TestSpin spins without a host call: nothing in the worker's process can
// stop it, and the checked run stops it at a loop header.
func TestSpin(t *testing.T) {
	for i := 0; ; i++ {
		sink += i
	}
}

// TestCallSpin spins on time.Now (wasi clock_time_get): the worker's
// host-call wall check stops it at its first call past MANGOSIM_TIMEOUT.
func TestCallSpin(t *testing.T) {
	for {
		_ = time.Now()
	}
}

// TestBaselineSpin fails when its write is faulted, and spins when nothing
// was: under MANGOSIM_FAULTS with MANGOSIM_FAULTS_MIN=1 the first run fails
// (an injected error) and the faults-off baseline re-run it triggers spins.
func TestBaselineSpin(t *testing.T) {
	if err := os.WriteFile(filepath.Join(t.TempDir(), "data"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	for i := 0; ; i++ {
		sink += i
	}
}
