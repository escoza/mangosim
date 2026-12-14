// Package spinprobesetup is the round-2 probe fixture for the spin-stall
// hint's TestMain attribution (review pr77-gemini-r2): TestMain spins on
// monotonic clock reads with no blocking call after them, so the streak is
// carried into the test. A test that only allocates to the cap (claim 1) or
// only does non-spinning work to the wall timeout under MANGOSIM_WHOLE=1
// (claim 2) must get no hint. Built for wasip1 only.
package spinprobesetup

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

// TestMain spins on monotonic clock reads with no blocking call after them
// before m.Run, and blocks in its teardown after m.Run returns: the setup
// streak is package setup, not the test's, and the teardown sleep must not
// erase it from the listing run's carried streak (review pr77-gemini-r3
// claim 2).
func TestMain(m *testing.M) {
	t0 := time.Now()
	for range 3000 {
		sink += time.Since(t0)
	}
	code := m.Run()
	time.Sleep(time.Millisecond)
	os.Exit(code)
}

// memcapJump allocates 1 MiB blocks until linear memory outgrows wasm32's 4 GiB
// limit; capMem.Reallocate sees the refusal at the exact 65536-page request.
func memcapJump() {
	for {
		b := make([]byte, 1<<20)
		b[len(b)-1] = 1
		held = append(held, b)
	}
}

// TestAllocAfterSpinMain is claim 1's TestMain half in per-test mode: it only
// allocates to the cap, so TestMain's reads must not trigger the hint.
func TestAllocAfterSpinMain(t *testing.T) {
	memcapJump()
}

// TestTimeoutAfterSpinMain is claim 2: under MANGOSIM_WHOLE=1 TestMain's
// streak is carried into a test that does non-spinning work until the wall
// timeout; with no per-test start to attribute reads from, no hint.
func TestTimeoutAfterSpinMain(t *testing.T) {
	for {
		sink += time.Duration(time.Now().UnixNano())
	}
}
