package host

import (
	"fmt"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
)

// Guest linear memory (Config.MemPages; the plan document
// B2, B3). Every guest instance gets its own capAlloc, the
// experimental.MemoryAllocator wazero calls to create and grow the
// instance's linear memory. It enforces the cap, which wazero's own limit
// (WithMemoryLimitPages) cannot report: wazero's Grow fails silently past
// Max, so the runtime is configured without a limit and the allocator
// refuses instead, marking the incarnation (node.memCapHit; instantiate
// marks it too when the module's minimum is already past the cap). A refusal
// returns nil, which wazero turns into the same failed memory.grow (-1)
// its own Max check gives, so no guest-visible value changes. wazero's Max
// (65536 pages for a Go module, which declares none) still refuses a grow
// past 4 GiB before the allocator sees it; the watched runtime.growMemory
// records that one too (memgrow.go).

// maxPages is wazero's default and largest memory limit (4 GiB): the cap
// when Config.MemPages is 0.
const maxPages = 65536

// engineMaxPages is the largest memory the compiler engine runs, one wasm
// page under wazero's limit. wazevo loads a local memory's length as 32
// bits (wazero v1.12.0, internal/engine/wazevo/frontend/lower.go,
// getMemoryLenValue), so a memory of exactly 2^32 bytes reads as empty and
// every access traps "out of bounds memory access". A Go guest that runs
// out of memory grows its last pages one at a time (runtime.sbrk) and so
// reaches 65536 pages exactly: the store of growMemory's result traps
// before the runtime can report its own out of memory, and the run reads as
// a crash. Refused one page early, memory.grow returns -1 there as well,
// with the runtime's report. The interpreter reads the length in 64 bits
// and keeps the whole limit.
const engineMaxPages = maxPages - 1

// memCapBytes is the cap in bytes of one guest instance under cfg:
// Config.MemPages pages, or wazero's limit when 0, and never a memory the
// engine cannot run (engineMaxPages).
func memCapBytes(cfg Config) uint64 {
	cap := uint64(maxPages) << 16
	if cfg.MemPages > 0 {
		cap = uint64(cfg.MemPages) << 16
	}
	if !cfg.Interpreter {
		cap = min(cap, uint64(engineMaxPages)<<16)
	}
	return cap
}

// capAlloc is the experimental.MemoryAllocator of one guest instance.
type capAlloc struct {
	n   *node  // the incarnation (or child process) the instance belongs to; never nil
	cap uint64 // bytes the memory may grow to: memCapBytes of the run's Config
}

// Allocate implements experimental.MemoryAllocator. wazero calls it once
// per instance with capacity = the memory's declared minimum (no
// WithMemoryCapacityFromMax) and then Reallocate(minimum).
func (a *capAlloc) Allocate(capacity, _ uint64) experimental.LinearMemory {
	return &capMem{a: a, buf: make([]byte, 0, capacity)}
}

// capMem is the linear memory of one instance: a Go slice whose capacity
// at least doubles when a grow outruns it (bounded by the cap), so a guest
// that grows page by page costs a logarithmic number of copies. Only the
// instance's MemoryInstance holds it.
type capMem struct {
	a   *capAlloc // the allocator that made it: its cap, and the node whose hit and peak it records
	buf []byte    // the memory; len is the guest's memory.size, cap is host headroom no guest sees
}

// Reallocate implements experimental.LinearMemory: buf grown to size bytes
// (zeroed past the old length, as wasm requires), or nil when size is past
// the cap, one of the two places a cap hit is recorded (the other is
// instantiate's refusal of a module whose minimum is past the cap). The
// cap, the hit and the peak read size, never the headroom.
//
// The headroom is zero: it comes from make, and wazero only grows a memory
// (Grow refuses a negative delta), so no byte past len was handed out. A
// shorter size is zeroed past it anyway, so no later reslice can expose a
// stale byte even if a caller ever shrinks.
func (m *capMem) Reallocate(size uint64) []byte {
	if size > m.a.cap {
		m.a.n.memCapHit = true
		// The clock-read streak up to the refusal (node.capMonoReads): Go's
		// runtime parks in poll_oneoff after a refused grow, resetting
		// node.monoReads before it throws out of memory, so exec's spin-stall
		// hint must read the streak from here.
		m.a.n.recordCapMonoReads()
		return nil
	}
	if n := m.a.n; !n.growMonoSeen || n.monoReads == n.growMonoReads {
		// No grow since the last block, or no clock read since the previous
		// grow: this grow is not inside a clock-read run, so it starts a new
		// baseline. A finished loop's reads are excluded once the allocation
		// work continues without reads (review pr77-gemini-r3 claim 1).
		n.monoBase = n.monoReads
	}
	m.a.n.growMonoReads = m.a.n.monoReads
	m.a.n.growMonoSeen = true
	if size < uint64(len(m.buf)) {
		clear(m.buf[size:])
	}
	if size > uint64(cap(m.buf)) {
		nb := make([]byte, size, min(max(size, 2*uint64(cap(m.buf))), m.a.cap))
		copy(nb, m.buf)
		m.buf = nb
	}
	m.buf = m.buf[:size]
	m.a.n.memPeak = max(m.a.n.memPeak, size)
	return m.buf
}

// Free implements experimental.LinearMemory. wazero calls it when the
// module closes. It does nothing: the module's MemoryInstance keeps its
// own reference to the same bytes and is the only holder of m, so dropping
// buf here would free nothing (TestExitedIncarnationReleased passes
// either way). The bytes become garbage when the closed module does,
// which is why exited drops the node's references to it (B3).
func (m *capMem) Free() {}

// recordCapMonoReads records the clock reads that belong to the stall at the
// refusal: the reads since the last successful grow that was not itself inside
// a clock-read run (monoBase), or since the last real block when no grow
// followed it. A finite clock-read loop that ended before the allocation work
// that reached the cap is excluded as soon as the allocation work continues
// without reads, so its reads are no evidence of a stall at the bound even
// when one read during the allocation work would pass a mere freshness check;
// a spin that keeps reading between the grows (the badger shape) keeps
// counting from before its first read (review pr77-gemini-r3 claim 1). A
// refusal with no clock read since the last successful grow records nothing
// (review pr77-gemini-r4). Both
// places a refusal is seen call this (capMem.Reallocate and node.exited's
// watched grow).
func (n *node) recordCapMonoReads() {
	base := 0
	if n.growMonoSeen {
		if n.monoReads == n.growMonoReads {
			// No clock read since the last successful grow: the guest is
			// not reading the clock at the refusal, so nothing it read
			// before is evidence of a stall here, even when that grow was
			// still inside an earlier read run (review pr77-gemini-r4).
			return
		}
		base = n.monoBase
	}
	if n.monoReads > base {
		n.capMonoReads = max(n.capMonoReads, n.monoReads-base)
	}
}

// instantiate instantiates cm for n with n's own capAlloc. A module whose
// declared minimum is already past the cap is refused here, as wazero's
// own limit refused it at compile time: the allocator could not satisfy
// its first Reallocate. The refusal marks n (node.memCapHit) like a refused
// grow, so Result.MemCapHit names an incarnation the cap ended before it
// ran.
func (s *Sim) instantiate(n *node, cm wazero.CompiledModule, mc wazero.ModuleConfig) (api.Module, error) {
	a := &capAlloc{n: n, cap: memCapBytes(s.cfg)}
	for name, d := range cm.ExportedMemories() {
		if uint64(d.Min())<<16 > a.cap {
			n.memCapHit = true
			return nil, fmt.Errorf("host: memory %q needs %d pages at start, over Config.MemPages %d", name, d.Min(), s.cfg.MemPages)
		}
	}
	return s.rt.InstantiateModule(experimental.WithMemoryAllocator(s.ctx, a), cm, mc)
}
