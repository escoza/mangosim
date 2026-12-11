package hang

// The hang fixture: tests that hang only under an injected fault, that hang
// with no fault at all, and that spin on the wall clock. They live in their
// own package so the shared faults fixture (testdata/exec/faults) stays
// byte-identical to main: its pinned trace hashes, goldens and whole-binary
// runs never reach an always-hanging test or a wall spin.

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// hangFile is the file TestHangOnReadError reads. Its first 4096 bytes are a
// hole: a write past EOF leaves no page-cache sector behind, so a disk read
// of them is fault-eligible (an injected EIO) even though the file is made
// outside any test's window.
func hangFile() string { return filepath.Join(os.TempDir(), "hang-read-error") }

// makeHangFile writes hangFile before any test runs (TestMain).
func makeHangFile() error {
	f, err := os.OpenFile(hangFile(), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteAt([]byte("mango"), 4096); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// TestHangOnReadError blocks forever on a channel when a disk read returns an
// error, and passes otherwise: a test that hangs only because of an injected
// fault is `fault-fail`, attributed against its faults-off baseline.
func TestHangOnReadError(t *testing.T) {
	if _, err := os.ReadFile(hangFile()); err != nil {
		select {} // the virtual clock reaches -test.timeout with the test still running
	}
}

// TestHangAlways blocks forever with no disk I/O: a virtual -test.timeout
// with no fault injected, so no baseline is run.
func TestHangAlways(t *testing.T) {
	select {}
}

// TestWallSpinAfterFault makes one fault-eligible disk op and then spins on
// the host clock, which no virtual clock advance can end: MANGOSIM_TIMEOUT
// stops it at a host call. It is a wall timeout (load dependent), so it runs
// no faults-off baseline and stays `timeout`.
func TestWallSpinAfterFault(t *testing.T) {
	_ = os.WriteFile(filepath.Join(os.TempDir(), "wall-spin"), []byte("x"), 0o644)
	for {
		_ = time.Now()
	}
}
