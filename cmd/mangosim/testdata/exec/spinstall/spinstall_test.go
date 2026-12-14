// Package spinstall is the mangosim exec fixture for the virtual-time spin-stall
// report hint (exec_spinstall_test.go, exec_spinmemcap_test.go): tests whose
// goroutines stay runnable while main sleeps, stalling virtual time at t=0
// until a resource bound (a wall timeout, a deliberate out-of-bounds wasm trap,
// or the 4 GiB guest memory cap via memcapJump) ends the run, alongside tests
// whose sleeps fire between clock reads (no stall), and controls that pass,
// fail with a verdict at t=0, allocate to the cap without spinning, or advance
// virtual time before hitting the bound. Built for wasip1 only.
package spinstall

import (
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
)

// TestSleepSpin starts 4 goroutines that stay runnable in a tight mutex+Gosched
// loop while main sleeps 1s. Virtual time never advances, so the run ends on
// the wall timeout at virtual time 0s.
func TestSleepSpin(t *testing.T) {
	var (
		mu   sync.Mutex
		n    int
		stop atomic.Bool
		wg   sync.WaitGroup
	)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				mu.Lock()
				n++
				mu.Unlock()
				runtime.Gosched()
			}
		}()
	}
	time.Sleep(time.Second)
	stop.Store(true)
	wg.Wait()
	_ = n
}

// spinAllocTrapAfter is how many iterations TestSleepSpinAlloc's goroutine 0
// runs before its out-of-bounds store: enough for the stall evidence (a
// pending sleep or a clock-read streak) and far short of main's 1s sleep,
// with or without MANGOSIM_SPIN_YIELD.
const spinAllocTrapAfter = 4096

// oob is an address far past the guest's linear memory (a few MiB here,
// well under 4 GiB), so a store to it is a wasm "out of bounds memory
// access" trap; a nil store would not do, Go checks it and panics instead.
var oob = uintptr(0xFFFF_FFF0)

// TestSleepSpinAlloc is like TestSleepSpin, except each iteration allocates
// 64 KiB into a 16-slot ring (memory stays bounded, far under the guest
// memory cap) and goroutine 0 stores to oob after spinAllocTrapAfter
// iterations: the run ends on a real wasm trap at virtual time 0s.
func TestSleepSpinAlloc(t *testing.T) {
	const ring = 16 // buffers kept; the rest are garbage
	var (
		mu   sync.Mutex
		bufs [ring][]byte
		n    int
		stop atomic.Bool
		wg   sync.WaitGroup
	)
	for g := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; !stop.Load(); i++ {
				b := make([]byte, 64<<10)
				mu.Lock()
				bufs[n%ring] = b
				n++
				mu.Unlock()
				if g == 0 && i == spinAllocTrapAfter {
					*(*byte)(unsafe.Pointer(oob)) = 1
				}
				runtime.Gosched()
			}
		}()
	}
	time.Sleep(time.Second)
	stop.Store(true)
	wg.Wait()
	_ = bufs
}

// TestSleepIdle starts 4 idle goroutines blocked on a channel while main sleeps
// 1s. Every goroutine blocks, so virtual time advances and the test passes.
func TestSleepIdle(t *testing.T) {
	done := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-done
		}()
	}
	time.Sleep(time.Second)
	close(done)
	wg.Wait()
}

// TestFailAtZero fails immediately with t.Fatal at virtual time 0s.
func TestFailAtZero(t *testing.T) {
	t.Fatal("boom at t=0")
}

// TestSpinLate sleeps 1s with idle goroutines first, then spins the same way
// as TestSleepSpin: it times out at virtual time 1s, past spinStallMax.
func TestSpinLate(t *testing.T) {
	done := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-done
		}()
	}
	time.Sleep(time.Second)
	close(done)
	wg.Wait()

	var (
		mu   sync.Mutex
		n    int
		stop atomic.Bool
	)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				mu.Lock()
				n++
				mu.Unlock()
				runtime.Gosched()
			}
		}()
	}
	time.Sleep(time.Second)
	stop.Store(true)
	wg.Wait()
	_ = n
}

var (
	// memcapHeld keeps the memory-cap fixture's slabs live so GC cannot reclaim them.
	memcapHeld [][]byte
	// spinSink keeps clock-read loops live so the compiler cannot drop them.
	spinSink time.Duration
)

// memcapJump allocates 1 MiB blocks until linear memory outgrows wasm32's 4 GiB
// limit. The growing heap reaches the exact 65536-page maximum, a request
// wazero's own limit allows but the simulator's cap (one page below) refuses,
// so capMem.Reallocate records the refusal, as it did for badger.
func memcapJump() {
	for {
		b := make([]byte, 1<<20)
		b[len(b)-1] = 1
		memcapHeld = append(memcapHeld, b)
	}
}

// TestSpinToMemCap is the badger shape: it spins on reads of monotonic time
// (time.Since) with no blocking call between them, interleaved with the
// allocations that reach the 4 GiB guest memory cap, so the unbroken streak
// is still growing at the refusal while virtual time stays at 0s. Go's
// runtime parks after the refusal and resets the end-of-run streak, as it
// did for dgraph-io/badger TestCloseDBWhileReading.
func TestSpinToMemCap(t *testing.T) {
	t0 := time.Now()
	for {
		for range 100 {
			spinSink += time.Since(t0)
		}
		b := make([]byte, 1<<20)
		b[len(b)-1] = 1
		memcapHeld = append(memcapHeld, b)
	}
}

// TestSpinThenTimeout spins on reads of monotonic time with no blocking call
// between them, so the unbroken streak grows while virtual time stays at 0s,
// until the wall timeout stops the run.
func TestSpinThenTimeout(t *testing.T) {
	t0 := time.Now()
	for {
		spinSink += time.Since(t0)
	}
}

// TestTimedSleepsMemCap is a healthy run, not a stall: each of 1100 iterations
// sleeps 1us, so every sleep fires and advances virtual time, and only the
// reads since the last sleep are in the streak when the guest memory cap
// refuses the grow. The spin-stall hint must stay silent.
func TestTimedSleepsMemCap(t *testing.T) {
	for range 1100 {
		s := time.Now()
		time.Sleep(time.Microsecond)
		spinSink += time.Since(s)
	}
	memcapJump()
}

// TestTimedSleepsTimeout is the same healthy shape ending on a wall timeout:
// 1100 sleeps fire (virtual time advances), then a time.Now loop (which reads
// no monotonic clock) runs until the wall limit. The hint must stay silent.
func TestTimedSleepsTimeout(t *testing.T) {
	for range 1100 {
		s := time.Now()
		time.Sleep(time.Microsecond)
		spinSink += time.Since(s)
	}
	for {
		spinSink += time.Duration(time.Now().UnixNano())
	}
}

// TestAllocMemCapNoSpin allocates retained memory until the 4 GiB guest memory
// cap without spinning or reading the clock: virtual time stays near zero, and
// the spin-stall hint must stay silent.
func TestAllocMemCapNoSpin(t *testing.T) {
	for range 64 {
		b := make([]byte, 1<<20)
		b[len(b)-1] = 1
		memcapHeld = append(memcapHeld, b)
	}
	memcapJump()
}

// TestAdvanceVirtThenMemCap reads the clock across sleeps that advance virtual
// time well past spinStallMax (100ms) and then hits the guest memory cap:
// normal virtual-time progress, so the spin-stall hint must stay silent even
// though total monotonic clock reads exceed spinStallReads.
func TestAdvanceVirtThenMemCap(t *testing.T) {
	t0 := time.Now()
	for range 20 {
		for range 100 {
			spinSink += time.Since(t0)
		}
		time.Sleep(5 * time.Millisecond)
	}
	memcapJump()
}
