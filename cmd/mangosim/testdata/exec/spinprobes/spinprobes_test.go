// Package spinprobes is the round-2 probe fixture for the spin-stall hint
// (review pr77-gemini-r2): a finite clock-read loop that ends before pure
// allocations to the guest memory cap (a stale streak), a faithful badger
// shape whose clock reads run between the memory grows that reach the cap,
// and a healthy busy loop whose sleeps fire before the cap. Built for wasip1
// only.
package spinprobes

import (
	"testing"
	"time"
)

var (
	// held keeps the memory-cap slabs live so GC cannot reclaim them.
	held [][]byte
	// sink keeps clock-read loops live so the compiler cannot drop them.
	sink time.Duration
)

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

// TestStaleLoopThenAlloc is claim 1: a finite clock-read loop that ends, then
// pure allocations to the cap. The clock reads all precede the allocation
// work, so they are no evidence of a stall at the bound and the hint must
// stay silent.
func TestStaleLoopThenAlloc(t *testing.T) {
	t0 := time.Now()
	for range 3000 {
		sink += time.Since(t0)
	}
	memcapJump()
}

// TestStaleLoopThenAllocReads is claim 1 of review pr77-gemini-r3: a finite
// 2000-read clock loop that ends, then retained 1 MiB allocations to the cap
// with fewer than 1024 clock reads after the loop (one per allocation over
// the last stretch, so the last successful grow has a read after it). The
// loop's reads all precede the allocation work, so they are no evidence of a
// stall at the bound and the hint must stay silent.
func TestStaleLoopThenAllocReads(t *testing.T) {
	t0 := time.Now()
	for range 2000 {
		sink += time.Since(t0)
	}
	// Silent allocation work past the loop: 128 retained MiB, so at least one
	// grow happens inside the silent stretch (the first grow after the loop is
	// the baseline a correct rule counts from) and the stretch ends low enough
	// under the cap that the read-per-allocation loop reaches the refusal.
	for range 128 {
		b := make([]byte, 1<<20)
		b[len(b)-1] = 1
		held = append(held, b)
	}
	for {
		b := make([]byte, 1<<20)
		b[len(b)-1] = 1
		held = append(held, b)
		sink += time.Since(t0)
	}
}

// TestSpinDuringAlloc is the faithful badger shape: the clock reads run
// between the memory grows that reach the cap, so the streak at the refusal
// is fresh (a read since the previous successful grow). The hint must fire.
func TestSpinDuringAlloc(t *testing.T) {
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

// TestHealthyBusyLoop is claim 3: 1200 iterations that each read the clock,
// allocate 128 KiB and sleep 100us; every sleep fires (virtual time advances
// 120ms), then the cap is hit. The slabs are 128 KiB (1200 rounds retain
// 150 MiB) so every round runs under the capped test rows' 256 MiB cap and
// the 1200 reads pass spinStallReads in total — only the sleeps keep the
// streak at the refusal short. The hint must stay silent.
func TestHealthyBusyLoop(t *testing.T) {
	t0 := time.Now()
	for range 1200 {
		sink += time.Since(t0)
		b := make([]byte, 1<<17)
		b[len(b)-1] = 1
		held = append(held, b)
		time.Sleep(100 * time.Microsecond)
	}
	memcapJump()
}
