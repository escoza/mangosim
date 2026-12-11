// Added to package runtime by mangosim's "sched" overlay set
// (stdoverlay/sched.go); not part of the Go distribution.

//go:build wasip1

package runtime

import "unsafe"

// mangosimSched turns on the hook the sched set inserts into runqget: when the
// local run queue holds more than one G, mangosimSchedPick chooses which one
// runs next. Safe only on wasm: one P, no stealing, so nothing else reads
// pp.runq between runqget's load of the head and its CAS.
const mangosimSched = true

// mangosimSchedRefresh is how many picks share one host seed. The guest asks
// the host again every mangosimSchedRefresh picks and folds the answer into
// its state, so a forked run (whose host stream was re-seeded) diverges
// within that many picks.
const mangosimSchedRefresh = 4096

// Modes, as mangosim.sched_seed reports them (host/sched.go).
const (
	mangosimSchedFIFO   = 0
	mangosimSchedRandom = 1
	mangosimSchedPCT    = 2
)

// mangosimSchedMaxDepth bounds PCT's change points (the host refuses a larger
// depth; the guest clamps anyway).
const mangosimSchedMaxDepth = 16

// mangosimSchedCPSpan is 2^20: PCT's change points are spread log-uniformly
// over picks [1, span], where span is mangosim_sched_span's answer, or this
// when the mode names no span (the run's length is not known).
const mangosimSchedCPSpan = 1 << 20

// mangosimSchedState is the set's own random state. It is not cheaprand, so
// its draws shift no select, map iteration or rand draw of the guest; it is
// seeded only by the host's sched stream.
var mangosimSchedState struct {
	rng   uint64 // wyrand state
	picks uint64 // picks so far (with more than one runnable G)
	mode  uint32 // from the host: 0 fifo, 1 uniform random, 2 pct
	depth uint32 // from the host: PCT depth (change points)

	// PCT (mode 2). key is the priority key of the current refresh epoch:
	// a G's priority is a hash of key and its goid, so there is no per-G
	// storage. cps are the change points (pick numbers, ascending), drawn
	// once; next is the first not yet reached. dem holds the goids demoted
	// at change points since the epoch began, in order: the k-th demoted G
	// has priority k, below every undemoted G (PCT: the k-th change point
	// lowers the running thread's priority to k). A new epoch clears dem,
	// so a demotion lasts at most mangosimSchedRefresh picks: otherwise a
	// demoted G would starve behind goroutines that keep each other
	// runnable (two that ping-pong) for the rest of the run.
	key     uint64
	cpDrawn bool
	ncp     uint32
	next    uint32
	cps     [mangosimSchedMaxDepth]uint64
	ndem    uint32
	dem     [mangosimSchedMaxDepth]uint64
}

// mangosim_sched_seed writes 16 bytes at out: seed uint64, mode uint32, depth
// uint32 (little endian). Returns 0.
//
//go:wasmimport mangosim sched_seed
//go:noescape
func mangosim_sched_seed(out unsafe.Pointer) int32

// mangosim_sched_span returns the pick span PCT's change points are spread
// over: Config.Sched's H, or 2^20 when the mode names none. It draws
// nothing and advances no time.
//
//go:wasmimport mangosim sched_span
//go:noescape
func mangosim_sched_span() int32

// mangosimSchedPick returns the ring index in [h, t) of the G that runqget
// runs next (t-h > 1). Mode 0 and unknown modes keep FIFO order (h).
func mangosimSchedPick(pp *p, h, t uint32) uint32 {
	st := &mangosimSchedState
	if st.picks%mangosimSchedRefresh == 0 {
		var b struct {
			seed        uint64
			mode, depth uint32
		}
		mangosim_sched_seed(unsafe.Pointer(&b))
		st.rng ^= b.seed
		st.mode, st.depth = b.mode, b.depth
		if st.mode == mangosimSchedPCT {
			mangosimSchedEpoch()
		}
	}
	st.picks++
	switch st.mode {
	case mangosimSchedRandom:
		return h + uint32(mangosimSchedRand()%uint64(t-h))
	case mangosimSchedPCT:
		return mangosimSchedPickPCT(pp, h, t)
	}
	return h
}

// mangosimSchedEpoch starts a PCT refresh epoch: a new priority key and no
// demoted Gs, so every G's priority is redrawn every mangosimSchedRefresh picks
// (which bounds how long Gs that never all block can keep a lower-priority
// or demoted G from running), and on the first epoch the change points.
func mangosimSchedEpoch() {
	st := &mangosimSchedState
	st.key = mangosimSchedRand()
	st.ndem = 0
	if st.cpDrawn {
		return
	}
	st.cpDrawn = true
	span := uint64(mangosim_sched_span())
	if span == 0 || span > mangosimSchedCPSpan {
		span = mangosimSchedCPSpan
	}
	buckets := mangosimSchedBitlen(span) // log2(span)+1; 21 for 2^20
	st.ncp = min(st.depth, mangosimSchedMaxDepth)
	for i := uint32(0); i < st.ncp; i++ {
		e := mangosimSchedRand() % buckets // 2^e in [1, 2^(buckets-1)]
		cp := uint64(1)<<e + mangosimSchedRand()%(uint64(1)<<e)
		if cp > span {
			cp = span
		}
		j := i // insertion sort, ascending
		for j > 0 && st.cps[j-1] > cp {
			st.cps[j] = st.cps[j-1]
			j--
		}
		st.cps[j] = cp
	}
}

// mangosimSchedPickPCT demotes the G it would run at each change point this
// pick reaches, then returns the index of the runnable G with the highest
// priority (ties: the earlier in the queue, FIFO).
func mangosimSchedPickPCT(pp *p, h, t uint32) uint32 {
	st := &mangosimSchedState
	for st.next < st.ncp && st.cps[st.next] <= st.picks {
		st.next++
		j := mangosimSchedTop(pp, h, t)
		if st.ndem < mangosimSchedMaxDepth {
			st.dem[st.ndem] = pp.runq[j%uint32(len(pp.runq))].ptr().goid
			st.ndem++
		}
	}
	return mangosimSchedTop(pp, h, t)
}

// mangosimSchedTop scans pp.runq[h, t) (at most 256 Gs) for the highest
// priority. It does not allocate.
func mangosimSchedTop(pp *p, h, t uint32) uint32 {
	best, bestPrio := h, uint64(0)
	for i := h; i != t; i++ {
		if pr := mangosimSchedPrio(pp.runq[i%uint32(len(pp.runq))].ptr().goid); i == h || pr > bestPrio {
			best, bestPrio = i, pr
		}
	}
	return best
}

// mangosimSchedPrio is a G's PCT priority: k if it was the k-th G demoted (its
// latest demotion counts), else a hash of the epoch key and the goid with
// the top bit set, so above every demoted G.
func mangosimSchedPrio(goid uint64) uint64 {
	st := &mangosimSchedState
	for k := st.ndem; k > 0; k-- {
		if st.dem[k-1] == goid {
			return uint64(k)
		}
	}
	x := st.key ^ goid*0x9e3779b97f4a7c15
	hi, lo := mangosimMul64(x, x^0xe7037ed1a0b428db)
	return (hi ^ lo) | 1<<63
}

// mangosimSchedRand is wyrand (as runtime.cheaprand on 64-bit), on the set's
// own state. Integer only.
func mangosimSchedRand() uint64 {
	st := &mangosimSchedState
	st.rng += 0xa0761d6478bd642f
	hi, lo := mangosimMul64(st.rng, st.rng^0xe7037ed1a0b428db)
	return hi ^ lo
}

// mangosimSchedBitlen is math/bits.Len64 (package runtime cannot import
// it): the number of bits needed to represent x, and 0 for 0. bitlen(2^20)
// is 21, the constant the pre-span draw used.
func mangosimSchedBitlen(x uint64) uint64 {
	n := uint64(0)
	for x != 0 {
		n++
		x >>= 1
	}
	return n
}

// mangosimMul64 is math/bits.Mul64 (package runtime cannot import it): the
// 128-bit product of x and y.
func mangosimMul64(x, y uint64) (hi, lo uint64) {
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
