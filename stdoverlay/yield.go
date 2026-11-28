package stdoverlay

import (
	"bytes"
	"fmt"
)

// Yield adds seeded goroutine-level yield points to a guest (EXPERIMENTAL). On wasm a goroutine runs
// until it blocks, so two goroutines that each lock, check and unlock never
// interleave between those steps unless one of them blocks; the sched set
// randomises only which runnable goroutine runs next when one does. The
// yield set makes each of these a point where the running goroutine may
// call runtime.Gosched, with a per-run probability the host supplies:
//
//   - runtime/chan.go: chansend, chanrecv (channel send, receive, and the
//     one-case select forms);
//   - runtime/select.go: selectgo (every other select);
//   - sync/mutex.go: Mutex.Lock, Mutex.Unlock;
//   - sync/rwmutex.go: RWMutex.RLock, RUnlock, Lock, Unlock;
//   - time/time.go: Now.
//
// Fix inserts the one-line snippet _overlay/yield/<file> (a call of
// mangosimYield) as the first statement of each of those functions; the files
// are otherwise upstream's. The added files: runtime/mangosim_yield_wasip1.go
// (mangosimYield: the guard, the set's own wyrand state, seeded through
// mangosim.yield_seed on the first decision and every 4096 after),
// runtime/mangosim_yield_other.go (a no-op off wasip1), runtime/mangosim_yield.go
// (the linknames that give sync and time the yield point) and the bodyless
// declarations sync/mangosim_yield.go and time/mangosim_yield.go.
//
// Not covered: sync/atomic (the compiler intrinsifies the calls, so there
// is no function body to patch), sync.WaitGroup, sync.Once and sync.Cond
// beyond the Mutex they use, and plain memory accesses: a race with no
// synchronisation call between the read and the write cannot be split.
//
// mangosim.yield_seed is the set's only import and nothing else calls it, so it
// identifies the set.
var Yield = Set{
	Name: "yield",
	Desc: yieldDesc,
	Files: []File{
		{Rel: "runtime/chan.go", Pins: []Pin{
			pin("bea8a142d8854649cb5c9f7302e041fcfe170c9d5b4978d32cc217a08ece4989", "go1.24.4"),
			pin("47568261430380afaea01a9972d87bd1c6cdb260594211b996fe528f434340a3", "go1.25.0"),
			pin("65b95334e2688452efaa5ebf0dde2b94052d383ed0f281658a9a8bc20a948838", "go1.26.10"),
			pin("dbe8d02ebb1b554b28263c8f34747c0b6d796b3e7040a2f6a625c472e9ce9a42", "go1.27.0", "go1.27.3"),
		}},
		{Rel: "runtime/select.go", Pins: []Pin{
			pin("9ea08e79c365e568c041d199b97e9dc79499a5fd63d50d9902299cea871c094e", "go1.24.4"),
			pin("a934bd4633fb94e3eb99ba3e0f0ff10e9257e60ce83dbc37394448072a1ad6f5", "go1.25.0"),
			pin("93977178a5c507d2bd0bbd990613fa0c8a1d6d18b974fcbcd6c9edce6bd8b5bf", "go1.26.10", "go1.27.0", "go1.27.3"),
		}},
		{Rel: "sync/mutex.go", Pins: []Pin{
			pin("3dec4264678744c4ce15a05ba0cc88e5e8b155f071b71d74eb7ed229ca72c114", "go1.24.4", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3"),
		}},
		{Rel: "sync/rwmutex.go", Pins: []Pin{
			pin("4ecc9b2fa7771cbe37e1670e4caefd7a28939683bfe1614fcf5e9d545261d17f", "go1.24.4", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3"),
		}},
		{Rel: "time/time.go", Pins: []Pin{
			pin("6c158a68bc4ffa3f4777acfcef23fb7dedbadddbe2431a7df103ec18d9e558eb", "go1.24.4"),
			pin("ab61194d541aee6a83f9f45400bec8a78426377a7c4f59d7d807fa4f6e6a18f0", "go1.25.0"),
			pin("e8b6ea9e6e7cb890aeed1d24ee7163a2237b6fa78ffc564efb8688dba717f02a", "go1.26.10"),
			pin("7d992810b162f65e02cea4d60fd0d90af59b3cafa2c8926ca08083d5c73451dc", "go1.27.0", "go1.27.3"),
		}},
		{Rel: "runtime/mangosim_yield.go"},        // added
		{Rel: "runtime/mangosim_yield_wasip1.go"}, // added
		{Rel: "runtime/mangosim_yield_other.go"},  // added
		{Rel: "sync/mangosim_yield.go"},           // added
		{Rel: "time/mangosim_yield.go"},           // added
	},
	Imports: []string{"mangosim.yield_seed"},
	Detect:  []string{"mangosim.yield_seed"},
	Fix:     fixYield,
}

const yieldDesc = "yield set"

// yieldFuncs are, per patched file, the opening lines of the functions
// whose first statement becomes the yield point. Each must be a whole line
// of the upstream file exactly once.
var yieldFuncs = map[string][]string{
	"runtime/chan.go": {
		"func chansend(c *hchan, ep unsafe.Pointer, block bool, callerpc uintptr) bool {",
		"func chanrecv(c *hchan, ep unsafe.Pointer, block bool) (selected, received bool) {",
	},
	"runtime/select.go": {
		"func selectgo(cas0 *scase, order0 *uint16, pc0 *uintptr, nsends, nrecvs int, block bool) (int, bool) {",
	},
	"sync/mutex.go": {
		"func (m *Mutex) Lock() {",
		"func (m *Mutex) Unlock() {",
	},
	"sync/rwmutex.go": {
		"func (rw *RWMutex) RLock() {",
		"func (rw *RWMutex) RUnlock() {",
		"func (rw *RWMutex) Lock() {",
		"func (rw *RWMutex) Unlock() {",
	},
	"time/time.go": {
		"func Now() Time {",
	},
}

// fixYield returns upstream with src (the one-line snippet) inserted after
// the opening line of each of rel's yieldFuncs. It fails closed: an opening
// line that is missing or appears more than once is an error, never a
// guess. A file without yieldFuncs (an added one) passes through.
func fixYield(rel string, upstream, src []byte) ([]byte, error) {
	heads, ok := yieldFuncs[rel]
	if !ok {
		return src, nil
	}
	fail := func(format string, a ...any) error {
		return fmt.Errorf("stdoverlay: %s: %s; build without the %s", rel, fmt.Sprintf(format, a...), yieldDesc)
	}
	if len(src) == 0 || src[len(src)-1] != '\n' || bytes.Count(src, []byte("\n")) != 1 {
		return nil, fail("yield snippet is not one line ending in a newline")
	}
	lines := bytes.SplitAfter(upstream, []byte("\n"))
	count := map[string]int{}
	for _, l := range lines {
		count[string(l)]++
	}
	want := map[string]bool{}
	for _, h := range heads {
		if n := count[h+"\n"]; n != 1 {
			return nil, fail("%d lines %q, want 1", n, h)
		}
		want[h+"\n"] = true
	}
	out := make([]byte, 0, len(upstream)+len(heads)*len(src))
	for _, l := range lines {
		out = append(out, l...)
		if want[string(l)] {
			out = append(out, src...)
		}
	}
	return out, nil
}
