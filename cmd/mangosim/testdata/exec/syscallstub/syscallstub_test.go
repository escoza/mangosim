// Package syscallstub is the mangosim exec fixture for the syscall set (X8,
// TestExecSyscallStub): it compiles only with the set (syscall.Flock,
// Statfs, UnixRights, SetsockoptLinger, Getrusage and Stat_t.Rdev are
// undefined on stock wasip1), which is in the
// default -std. Flock is real; Statfs and UnixRights are stubs the host
// sees, so mangosim exec classifies their tests unsupported, not fail. Built
// for wasip1 only.
package syscallstub

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestFlock passes: two descriptions of one file conflict as on Linux.
func TestFlock(t *testing.T) {
	p := filepath.Join(t.TempDir(), "lock")
	a, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if err := syscall.Flock(int(a.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(b.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != syscall.EWOULDBLOCK {
		t.Fatalf("second LOCK_EX: %v, want EWOULDBLOCK", err)
	}
	if err := syscall.Flock(int(a.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(b.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("after unlock: %v", err)
	}
}

// TestStatfs succeeds on Linux; under mangosim exec the host ends the guest at
// the call (unsupported: syscall: statfs).
func TestStatfs(t *testing.T) {
	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err != nil {
		t.Fatal(err)
	}
}

// TestUnixRights returns a control message on Linux; under mangosim exec the
// host ends the guest at the call (unsupported: syscall: unixrights).
func TestUnixRights(t *testing.T) {
	if b := syscall.UnixRights(1); len(b) == 0 {
		t.Fatal("no control message")
	}
}

// TestRdev passes: Stat_t has Rdev (syscall-cov2), 0 for a file and a
// directory, as on Linux for anything that is not a device node.
func TestRdev(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "f")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{p, d} {
		fi, err := os.Lstat(q)
		if err != nil {
			t.Fatal(err)
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); !ok || st.Rdev != 0 {
			t.Fatalf("%s: Sys %#v, want a *syscall.Stat_t with Rdev 0", q, fi.Sys())
		}
	}
}

// TestSetsockoptLinger sets SO_LINGER on Linux; under mangosim exec the host
// ends the guest at the call (unsupported: syscall: setsockopt_linger).
func TestSetsockoptLinger(t *testing.T) {
	l := syscall.Linger{Onoff: 1}
	if err := syscall.SetsockoptLinger(3, syscall.SOL_SOCKET, syscall.SO_LINGER, &l); err != nil {
		t.Fatal(err)
	}
}

// TestGetrusage reads the process's usage on Linux; under mangosim exec the
// host ends the guest at the call (unsupported: syscall: getrusage).
func TestGetrusage(t *testing.T) {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		t.Fatal(err)
	}
}
