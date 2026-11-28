// Added to package runtime by mangosim's "yield" overlay set
// (stdoverlay/yield.go); not part of the Go distribution.

//go:build wasip1

package runtime

import "unsafe"

// mangosimYieldRefresh is how many yield decisions share one host seed. The
// guest asks the host again every mangosimYieldRefresh decisions and folds the
// answer into its state, so a forked run (whose host stream was re-seeded)
// diverges within that many decisions.
const mangosimYieldRefresh = 4096

// mangosimYieldState is the set's own random state. It is not cheaprand, so
// its draws shift no select, map iteration or rand draw of the guest, and
// not the sched set's state either; it is seeded only by the host's yield
// stream.
var mangosimYieldState struct {
	rng   uint64 // wyrand state
	n     uint64 // decisions so far
	pct   uint32 // from the host: yield probability in percent, 0 = off
	asked bool   // the host has been asked at least once
}

// mangosim_yield_seed writes 16 bytes at out: seed uint64, percent uint32,
// reserved uint32 (little endian). Returns 0.
//
//go:wasmimport mangosim yield_seed
//go:noescape
func mangosim_yield_seed(out unsafe.Pointer) int32

// mangosimYield is the set's yield point, the first statement of chansend,
// chanrecv, selectgo, sync.Mutex.Lock and Unlock, the four sync.RWMutex
// lock methods and time.Now. With the host's percent p > 0 it calls Gosched
// with probability p/100, drawn from the set's own state, so a goroutine
// that would have run on without blocking lets the others run first.
//
// It decides nothing (and draws nothing) where Gosched is not allowed or
// would not be a user goroutine's preemption point: on the g0 or signal
// stack (a timer firing in the scheduler sends on its channel through
// chansend), with runtime locks held (a timer channel's sendLock), while
// allocating, with preemption off, or before runtime.main has started.
// These conditions are a function of the guest's own execution, so the
// decisions stay a function of the seed.
func mangosimYield() {
	gp := getg()
	mp := gp.m
	if gp != mp.curg || mp.locks != 0 || mp.mallocing != 0 || mp.preemptoff != "" || mp.p == 0 || mp.p.ptr().status != _Prunning || !mainStarted {
		return
	}
	st := &mangosimYieldState
	if st.asked && st.pct == 0 {
		return
	}
	if st.n%mangosimYieldRefresh == 0 {
		var b struct {
			seed     uint64
			pct, res uint32
		}
		mangosim_yield_seed(unsafe.Pointer(&b))
		st.asked = true
		st.rng ^= b.seed
		st.pct = b.pct
		if st.pct == 0 {
			return
		}
	}
	st.n++
	if mangosimYieldRand()%100 < uint64(st.pct) {
		Gosched()
	}
}

// mangosimYieldRand is wyrand (as runtime.cheaprand on 64-bit), on the set's
// own state. Integer only.
func mangosimYieldRand() uint64 {
	st := &mangosimYieldState
	st.rng += 0xa0761d6478bd642f
	hi, lo := mangosimYieldMul64(st.rng, st.rng^0xe7037ed1a0b428db)
	return hi ^ lo
}

// mangosimYieldMul64 is math/bits.Mul64 (package runtime cannot import it; the
// sched set's mangosimMul64 is not here when the set is built alone).
func mangosimYieldMul64(x, y uint64) (hi, lo uint64) {
	const mask32 = 1<<32 - 1
	x0, x1 := x&mask32, x>>32
	y0, y1 := y&mask32, y>>32
	w0 := x0 * y0
	t := x1*y0 + w0>>32
	w1, w2 := t&mask32, t>>32
	w1 += x0 * y1
	hi = x1*y1 + w2 + w1>>32
	lo = x * y
	return
}
