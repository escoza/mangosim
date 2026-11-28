// Package falseclean is the PR #50 reviews' false-clean probes
// (TestExecFalseClean): every test here fails natively and must never be
// classified pass, unsupported or inconclusive, except the ones that call
// os.Symlink, an unimplemented WASI call (path_symlink) that the host (in
// mangosim exec's strict mode) ends the guest on. Built for wasip1 only.
package falseclean

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestMain keeps the binary running after the tests return, so a goroutine a
// test leaked can panic after its --- PASS.
func TestMain(m *testing.M) {
	code := m.Run()
	time.Sleep(time.Second) // virtual
	os.Exit(code)
}

// TestLookupFail: an assertion message that looks like a DNS error.
func TestLookupFail(t *testing.T) { t.Fatalf("lookup key1: got 3, want 4") }

// TestDialLogThenFail: a dial error the test expected and handled, then a
// real assertion failure.
func TestDialLogThenFail(t *testing.T) {
	if _, err := net.DialTimeout("tcp", "192.0.2.3:80", time.Second); err != nil {
		t.Logf("expected: %v", err)
	}
	t.Fatal("real assertion: got 1, want 2")
}

// TestPanicAfterPass passes, then its leaked goroutine panics.
func TestPanicAfterPass(t *testing.T) {
	go func() {
		time.Sleep(100 * time.Millisecond)
		panic("boom after test")
	}()
}

// TestSymlinkFatal: without strict mode the host returns ENOSYS and the
// test reports --- FAIL (a fail); in strict mode the host ends the guest at
// os.Symlink (unsupported).
func TestSymlinkFatal(t *testing.T) {
	d := t.TempDir()
	if err := os.Symlink("x", filepath.Join(d, "l")); err != nil {
		t.Fatal(err)
	}
}

// TestSymlinkExit: without strict mode the host returns ENOSYS and the test
// exits 1 with no verdict (a fail); in strict mode it is unsupported.
func TestSymlinkExit(t *testing.T) {
	d := t.TempDir()
	if err := os.Symlink("x", filepath.Join(d, "l")); err != nil {
		os.Exit(1)
	}
}
