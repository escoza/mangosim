// Package spinstall is the mangosim exec fixture for the virtual-time spin-stall
// report hint (exec_spinstall_test.go): tests whose goroutines stay runnable
// while main sleeps, stalling virtual time at t=0 until a resource bound (a
// wall timeout, or a deliberate out-of-bounds wasm trap, never the guest
// memory cap) ends the run, alongside controls that pass, fail with a verdict at t=0, or spin
// only after virtual time has advanced. Built for wasip1 only.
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
