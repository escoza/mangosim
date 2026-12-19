// Package unixsockfile is the mangosim exec fixture for the file a Unix
// socket bound to a path has (TestExecUnixSocketFile): the net overlay makes
// it on bind, as Linux does, so a test that waits for it or checks it runs as
// natively. The same tests pass natively.
package unixsockfile

import (
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestBindMakesFile: the path exists while the listener is open and is gone
// after Close (UnixListener unlinks what it created).
func TestBindMakesFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s")
	l, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("stat while listening: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stat after Close: %v, want not exist", err)
	}
}

// TestBindExistingPath: a path that exists is EADDRINUSE, whatever is there.
func TestBindExistingPath(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s")
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", p)
	if err == nil {
		l.Close()
		t.Fatal("listen on an existing path: no error")
	}
	if !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("listen on an existing path: %v, want EADDRINUSE", err)
	}
	// The file that was there is left as it was.
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("stat after the refused listen: %v", err)
	}
}

// TestKeepOnClose: SetUnlinkOnClose(false) leaves the file, and a second
// listen on it is then EADDRINUSE until it is removed.
func TestKeepOnClose(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: p, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	l.SetUnlinkOnClose(false)
	l.Close()
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("stat after Close without unlink: %v", err)
	}
	if l2, err := net.Listen("unix", p); !errors.Is(err, syscall.EADDRINUSE) {
		if l2 != nil {
			l2.Close()
		}
		t.Fatalf("listen on the kept file: %v, want EADDRINUSE", err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	l3, err := net.Listen("unix", p)
	if err != nil {
		t.Fatalf("listen after remove: %v", err)
	}
	l3.Close()
}

// TestWaitForSocket: the readiness check a test often has, polling for the
// socket's file and then dialing it.
func TestWaitForSocket(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s")
	ready := make(chan net.Listener, 1)
	go func() {
		time.Sleep(10 * time.Millisecond)
		l, err := net.Listen("unix", p)
		if err != nil {
			t.Error(err)
			close(ready)
			return
		}
		ready <- l
		if c, err := l.Accept(); err == nil {
			c.Write([]byte("ok"))
			c.Close()
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(p); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the socket's file never appeared")
		}
		time.Sleep(time.Millisecond)
	}
	c, err := net.Dial("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 2)
	if _, err := c.Read(b); err != nil || string(b) != "ok" {
		t.Fatalf("read %q, %v", b, err)
	}
	c.Close()
	if l, ok := <-ready; ok {
		l.Close()
	}
}

// TestUnixgramLeavesFile: a unixgram socket's file is not unlinked on Close.
func TestUnixgramLeavesFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "g")
	c, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: p, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("stat while bound: %v", err)
	}
	c.Close()
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("stat after Close: %v, want the file left", err)
	}
}

// TestRebindAfterRemove: a listen on a path whose file was removed while its
// socket is still bound either succeeds (Linux) or fails; when it fails it
// leaves no file behind.
func TestRebindAfterRemove(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s")
	l, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	l2, err := net.Listen("unix", p)
	if err == nil {
		l2.Close()
		return
	}
	if _, serr := os.Stat(p); !errors.Is(serr, fs.ErrNotExist) {
		t.Fatalf("the refused listen (%v) left a file: stat %v", err, serr)
	}
}

// TestBindUnderFile: a path whose directory is a regular file fails with
// that error (ENOTDIR on Linux), not EADDRINUSE, and makes nothing.
func TestBindUnderFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(f, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", filepath.Join(f, "s"))
	if err == nil {
		l.Close()
		t.Fatal("listen under a regular file: no error")
	}
	if errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("listen under a regular file: %v, want not EADDRINUSE", err)
	}
	if fi, serr := os.Stat(f); serr != nil || !fi.Mode().IsRegular() {
		t.Fatalf("the file is no longer a regular file: %v", serr)
	}
}

// TestAutobind: a listen with an empty name binds no path and makes no
// file. Not closed: closing an autobound listener panics in Go's in-process
// fake network (its name is empty), which is not this fixture's subject.
func TestAutobind(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadDir(wd)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := net.Listen("unix", ""); err != nil {
		t.Fatalf("autobind: %v", err)
	}
	after, err := os.ReadDir(wd)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("autobind made a file in %s: %d entries, then %d", wd, len(before), len(after))
	}
}
