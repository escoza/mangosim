// reachlock_mmap_test.go is the guest tests of the mmap-go v1.2.0 route
// (mmap_wasm.go) under the host. TestReachFixCMmapGoFlush copies it into a
// probe module and runs the first two in a node that loses power at 500 ms and
// restarts at 600 ms. The first incarnation creates /seg, two pages of zeros,
// and syncs it and /, maps it shared read-write, stores a line through the
// mapping and, in the flushed test, calls Flush; it then sleeps until the power
// loss. The second incarnation finds /seg and prints its length and whether it
// holds the store (host/MMAP.md: a store reaches the page cache at the next
// pull, here the node's death, as a dirty sector, and is durable only through
// fsync or msync). Output goes to stdout at once: the log of a test that is
// killed is never written. TestReachFixCMmapGoFlushErr runs TestReachMmapFlushErr
// with the node's disk failing the fsync of Flush, and TestReachFixCMmapGoCycle
// TestReachMmapCycle, 200 map/unmap cycles of a 1 MiB file.

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/blevesearch/mmap-go"
)

const reachSeg = "/seg"

var reachStore = []byte("stored through the mapping")

// reachMmapFile is the first incarnation's file: /seg, size zero bytes, synced.
func reachMmapFile(t *testing.T, size int) *os.File {
	t.Helper()
	f, err := os.OpenFile(reachSeg, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(make([]byte, size)); err != nil {
		t.Fatal(err)
	}
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	return f
}

// reachMmapMap maps f shared read-write from offset 0.
func reachMmapMap(t *testing.T, f *os.File) mmap.MMap {
	t.Helper()
	m, err := mmap.Map(f, mmap.RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// reachMmapStore is the first incarnation's work; flush says whether the
// store is flushed through the mapping before the power loss.
func reachMmapStore(t *testing.T, flush bool) {
	if b, err := os.ReadFile(reachSeg); err == nil {
		fmt.Printf("REACH GOT %d bytes store=%v\n", len(b), bytes.HasPrefix(b, reachStore))
		return
	}
	m := reachMmapMap(t, reachMmapFile(t, 2*os.Getpagesize()))
	copy(m, reachStore)
	if flush {
		if err := m.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	d, err := os.Open("/")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Sync(); err != nil {
		t.Fatal(err)
	}
	d.Close()
	fmt.Println("REACH READY")
	time.Sleep(time.Second) // until the power loss
	runtime.KeepAlive(m)
}

func TestReachMmapFlushed(t *testing.T) { reachMmapStore(t, true) }

func TestReachMmapUnflushed(t *testing.T) { reachMmapStore(t, false) }

// TestReachMmapFlushErr maps the synced file, stores through the mapping and
// calls Flush while the node's disk fails that fsync (TestReachFixCMmapGoFlushErr's
// pick): Flush must return the error; the line says whether it was nil, and its errno.
func TestReachMmapFlushErr(t *testing.T) {
	m := reachMmapMap(t, reachMmapFile(t, 2*os.Getpagesize()))
	copy(m, reachStore)
	err := m.Flush()
	var errno syscall.Errno
	errors.As(err, &errno)
	fmt.Printf("REACH FLUSH nil=%v errno=%d\n", err == nil, errno)
}

// TestReachMmapCycle maps and unmaps a 1 MiB file 200 times, then stores
// through the last, unmapped slice and reads the file: the file keeps the last
// cycle's byte only if Unmap released the mapping (a live one is pulled into
// the page cache by the read). Unmap nils the caller's slice (upstream
// releases the reference), so the alias taken before it keeps the range. An
// Unmap of a slice off the mapping's start is an error, as on Linux.
func TestReachMmapCycle(t *testing.T) {
	const cycles, size = 200, 1 << 20
	f := reachMmapFile(t, size)
	var stale mmap.MMap
	for i := 0; i < cycles; i++ {
		m := reachMmapMap(t, f)
		m[0] = byte(i)
		stale = m
		if err := m.Unmap(); err != nil {
			t.Fatal(err)
		}
	}
	off := mmap.MMap(stale[1:]) // off the mapping's start: EINVAL, as on Linux
	if err := off.Unmap(); err == nil {
		t.Fatal("Unmap of a slice off the mapping's start: want an error")
	}
	stale[0] = 0xff // through the unmapped slice
	b, err := os.ReadFile(reachSeg)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("REACH CYCLE first=%d\n", b[0]) // cycles-1: the store did not reach the file
}
