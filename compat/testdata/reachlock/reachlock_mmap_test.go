// reachlock_mmap_test.go is the guest test of the mmap-go v1.2.0 route's
// durability (mmap_wasm.go, flush on the host's msync): TestReachFixCMmapGoFlush
// copies it into a probe module and runs each test in a node that loses power
// at 500 ms and restarts at 600 ms. The first incarnation creates /seg, two
// pages of zeros, and syncs it and /, maps it shared read-write, stores a line
// through the mapping and, in the flushed test, calls Flush; it then sleeps
// until the power loss. The second incarnation finds /seg and prints its
// length and whether it holds the store (host/MMAP.md: a store reaches the
// page cache at the next pull, here the node's death, as a dirty sector, and
// is durable only through fsync or msync). Output goes to stdout at once: the
// log of a test that is killed is never written.

package main

import (
	"bytes"
	"fmt"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/blevesearch/mmap-go"
)

const reachSeg = "/seg"

var reachStore = []byte("stored through the mapping")

// reachMmapStore is the first incarnation's work; flush says whether the
// store is flushed through the mapping before the power loss.
func reachMmapStore(t *testing.T, flush bool) {
	if b, err := os.ReadFile(reachSeg); err == nil {
		fmt.Printf("REACH GOT %d bytes store=%v\n", len(b), bytes.HasPrefix(b, reachStore))
		return
	}
	f, err := os.OpenFile(reachSeg, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(make([]byte, 2*os.Getpagesize())); err != nil {
		t.Fatal(err)
	}
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	m, err := mmap.Map(f, mmap.RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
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
