//go:build unix

package main

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestLoadBundleFifo (BH4): each bundle file replaced by a FIFO is refused as
// not a regular file, without waiting for a writer. A reader that blocks is
// unblocked after 5 s by opening the FIFO for writing (the test then fails).
func TestLoadBundleFifo(t *testing.T) {
	for _, f := range bundleFiles {
		t.Run(f.name, func(t *testing.T) {
			dir, _ := synthBundle(t, synthHeader(), []byte("a\n"), []byte("PK zone database"))
			p := filepath.Join(dir, f.name)
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(p, 0o644); err != nil {
				t.Fatal(err)
			}
			err := watchLoad(t, dir, func() {
				if w, err := os.OpenFile(p, os.O_WRONLY, 0); err == nil {
					w.Close()
				}
			})
			if want := "bundle file " + f.name + " is not a regular file"; err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("loadBundle error %v, want %q", err, want)
			}
		})
	}
}

// TestLoadBundleSocket (BH4): each bundle file replaced by a unix socket (a
// non-regular file that is none of symlink, directory or FIFO) is refused as
// not a regular file. The socket is bound under a short path (the sockaddr
// limit is about 108 bytes) and then renamed into the bundle directory. Both
// are made under /tmp, never TMPDIR: a long TMPDIR makes the listen fail, and
// the rename cannot cross filesystems. A listen that fails there is a failure,
// not a skip.
func TestLoadBundleSocket(t *testing.T) {
	for _, f := range bundleFiles {
		t.Run(f.name, func(t *testing.T) {
			short, err := os.MkdirTemp("/tmp", "bs")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(short) })
			t.Setenv("TMPDIR", short) // the bundle goes under /tmp too, beside the socket
			dir, _ := synthBundle(t, synthHeader(), []byte("a\n"), []byte("PK zone database"))
			sp := filepath.Join(short, "s")
			l, err := net.Listen("unix", sp)
			if err != nil {
				t.Fatalf("unix socket under /tmp: %v", err)
			}
			l.(*net.UnixListener).SetUnlinkOnClose(false)
			t.Cleanup(func() { l.Close() })
			p := filepath.Join(dir, f.name)
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(sp, p); err != nil {
				t.Fatal(err)
			}
			if fi, err := os.Lstat(p); err != nil || fi.Mode()&os.ModeSocket == 0 {
				t.Fatalf("setup: %s is %v (err %v), want a socket", p, fi, err)
			}
			err = watchLoad(t, dir, nil)
			if want := "bundle file " + f.name + " is not a regular file"; err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("loadBundle error %v, want %q", err, want)
			}
		})
	}
}
