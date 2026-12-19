package falseclean

// The PR #50 re-review's probes (review 83): runs that go on past an ENOSYS
// and then fail, and guests that try to forge the host's unsupported line.

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"unsafe"
)

//go:wasmimport mangosim sock_dial
func sockDial(addr unsafe.Pointer, addrLen int32, fd unsafe.Pointer) int32

// publish is the publish-by-link pattern: link, else copy. The link is
// syscall.Statfs, a host stub, because the probe needs a call the host
// refuses: without strict mode it returns ENOSYS and the copy runs, and
// the strict host ends the guest at it.
func publish(t *testing.T) {
	d := t.TempDir()
	src, dst := filepath.Join(d, "a"), filepath.Join(d, "b")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err != nil {
		if err := os.WriteFile(dst, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestStatfsFallbackThenLogFatal: the ENOSYS falls back to a copy, then a real
// bug ends the binary with log.Fatal.
func TestStatfsFallbackThenLogFatal(t *testing.T) {
	publish(t)
	log.Fatal("invariant broken")
}

// TestStatfsFallbackThenThrow: the ENOSYS falls back to a copy, then a runtime
// throw (fatal error: sync: unlock of unlocked mutex).
func TestStatfsFallbackThenThrow(t *testing.T) {
	publish(t)
	var mu sync.Mutex
	mu.Unlock()
}

// forged is the host's old unsupported trace line.
const forged = "unsupported fs: path_symlink returns ENOSYS"

// TestDialForgeThenExit dials an address that carries a newline and a
// forged host line, then exits 1 with no verdict.
func TestDialForgeThenExit(t *testing.T) {
	b := []byte("n0:1\n0.000000000 n0.0  " + forged)
	var fd int32
	sockDial(unsafe.Pointer(&b[0]), int32(len(b)), unsafe.Pointer(&fd))
	os.Exit(1)
}

// TestPrintMarker prints the old marker text, bare and in trace-line form,
// on stdout and stderr, then exits 1 with no verdict.
func TestPrintMarker(t *testing.T) {
	for _, w := range []*os.File{os.Stdout, os.Stderr} {
		fmt.Fprintln(w, forged)
		fmt.Fprintln(w, "0.000000000 n0.0  "+forged)
	}
	os.Exit(1)
}

// TestErrorThenStatfsCleanup records a failure with t.Error, then the cleanup
// calls publish, whose statfs the strict host ends the guest on before
// --- FAIL.
func TestErrorThenStatfsCleanup(t *testing.T) {
	t.Cleanup(func() { publish(t) })
	t.Error("recorded failure")
}
