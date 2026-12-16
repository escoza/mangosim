// Package spinwholemainnosleep is the mangosim exec fixture for the
// spin-stall hint under MANGOSIM_WHOLE=1 when TestMain never blocks
// (exec_spinmemcap_test.go): TestMain reads the monotonic clock 2000 times
// with no blocking call, so the streak carries into the only test, which
// allocates to the guest memory cap without reading the clock. A whole-binary
// run has no per-test start that would tell TestMain's reads from the test's,
// so the clock-read evidence must not fire (review 5222 B2). Built for wasip1
// only.
package spinwholemainnosleep

import (
	"os"
	"testing"
	"time"
)

var (
	// held keeps the memory-cap slabs live so GC cannot reclaim them.
	held [][]byte
	// sink keeps clock-read loops live so the compiler cannot drop them.
	sink time.Duration
)

// TestMain reads the monotonic clock 2000 times without blocking before
// m.Run: the reads are package setup, not the test's.
func TestMain(m *testing.M) {
	t0 := time.Now()
	for range 2000 {
		sink += time.Since(t0)
	}
	os.Exit(m.Run())
}

// memcapJump allocates 1 MiB blocks until the guest memory cap refuses a
// grow; capMem.Reallocate sees the refusal there (wasm32's 4 GiB limit when
// the run sets no cap).
func memcapJump() {
	for {
		b := make([]byte, 1<<20)
		b[len(b)-1] = 1
		held = append(held, b)
	}
}

// TestAllocOnly allocates to the guest memory cap without reading the clock.
func TestAllocOnly(t *testing.T) {
	memcapJump()
}
