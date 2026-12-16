// Package spinmonosetup is the mangosim exec fixture for the spin-stall hint's
// TestMain setup (exec_spinmemcap_test.go): TestMain sleeps 20ms and reads the
// monotonic clock 2000 times before m.Run, so every test starts with
// virtBase > spinStallMax. A test that only allocates to the guest memory cap
// without spinning must get no hint (TestMain's reads end in its sleep, which
// resets the clock-read streak), while a test that spins on clock reads with
// no blocking call between the reads until the cap still gets the hint.
// Built for wasip1 only.
package spinmonosetup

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

// TestMain sleeps 20ms and makes 2000 monotonic clock reads before m.Run.
func TestMain(m *testing.M) {
	t0 := time.Now()
	for range 2000 {
		sink += time.Since(t0)
	}
	time.Sleep(20 * time.Millisecond)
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

// TestAllocAfterSetupMemCap allocates to the memory cap without spinning:
// TestMain's 2000 clock reads must not trigger the spin-stall hint.
func TestAllocAfterSetupMemCap(t *testing.T) {
	memcapJump()
}

// TestSpinAfterSetupMemCap spins on clock reads with no blocking call between
// them, interleaved with the allocations that reach the memory cap after
// TestMain's setup, so the unbroken streak is still growing at the refusal
// while virtual time stays at 0s: the spin-stall hint must fire.
func TestSpinAfterSetupMemCap(t *testing.T) {
	t0 := time.Now()
	for {
		for range 100 {
			sink += time.Since(t0)
		}
		b := make([]byte, 1<<20)
		b[len(b)-1] = 1
		held = append(held, b)
	}
}
