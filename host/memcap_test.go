package host

import (
	"bytes"
	"context"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/tetratelabs/wazero"
)

// Tests of Config.MemPages.

var (
	memhogOnce sync.Once
	memhogW    []byte
)

// memhogWasm is testdata/memhog, built once.
func memhogWasm(t *testing.T) []byte {
	t.Helper()
	memhogOnce.Do(func() { memhogW = buildWasm(t, "./testdata/memhog") })
	if memhogW == nil {
		t.Fatal("testdata/memhog did not build")
	}
	return memhogW
}

// memhogCfg runs nodes memhog guests, the first servers of them servers,
// each with args.
func memhogCfg(nodes, servers int, args ...string) Config {
	return Config{
		RunSpec: RunSpec{
			Seed:    1,
			Nodes:   nodes,
			Servers: servers,
			StopAt:  10 * time.Second,
			Net:     DefaultNet(),
			Args:    func(id int) []string { return append([]string{"-id", fmt.Sprint(id)}, args...) },
		},
		Harness: Harness{
			Fast: true,
		},
	}
}

// heapPeak runs f while sampling HeapInuse every millisecond and returns
// the largest sample minus the sample before f.
func heapPeak(f func()) uint64 {
	read := func() uint64 {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		return ms.HeapInuse
	}
	runtime.GC()
	base := read()
	var peak uint64
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		tk := time.NewTicker(time.Millisecond)
		defer tk.Stop()
		for {
			peak = max(peak, read())
			select {
			case <-done:
				return
			case <-tk.C:
			}
		}
	}()
	f()
	close(done)
	wg.Wait()
	if peak < base {
		return 0
	}
	return peak - base
}

// TestMemPagesNoPrealloc (B1): a cap allocates nothing up front. Eight idle
// guests under a 1 GiB cap grow the host heap by what they use (a few MiB
// each), not 8 GiB; with WithMemoryCapacityFromMax back in runtimeConfig
// every instantiation makes a 1 GiB buffer and the test fails.
func TestMemPagesNoPrealloc(t *testing.T) {
	w := memhogWasm(t)
	c := memhogCfg(8, 8, "-code", "-1")
	c.StopAt, c.MemPages = 2*time.Second, MiBToPages(1024)
	var r *Result
	var err error
	grew := heapPeak(func() { r, err = Run(w, c) })
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(r.Trace, []byte("| TOUCHED 0\n")); n != 8 {
		t.Fatalf("%d of 8 guests booted\n%s", n, tail(r.Trace, 20))
	}
	t.Logf("8 guests at a 1 GiB cap: host heap grew %d MiB (guest memory %d MiB each)", grew>>20, r.GuestMem>>20)
	if grew >= 256<<20 {
		t.Fatalf("host heap grew %d MiB for 8 idle guests under a 1 GiB cap: the cap preallocates", grew>>20)
	}
}

// memMatrixCaps are the MemPages legs of TestMemPagesTraceInvariant: none,
// and two caps no guest of the matrix reaches.
var memMatrixCaps = []uint32{0, MiBToPages(256), MiBToPages(1024)}

// TestMemPagesTraceInvariant (B1, B2): a cap the guest never reaches
// changes no trace byte. Every cell compares a capped run's trace hash
// with the uncapped run of the same leg and engine. Legs: supervisor
// restarts of a self-exiting guest (a new instance per incarnation), a
// Branch that re-seeds mid-run, and a Snapshot forked into fresh
// instances (the restore path's InstantiateModule). Engines: the fast
// path and the reference one (Fast false); a snapshot needs Fast, so the
// fork leg has no reference cell.
func TestMemPagesTraceInvariant(t *testing.T) {
	type leg struct {
		name string
		ref  bool // has a reference-engine cell
		run  func(t *testing.T, fast bool, pages uint32) *Result
	}
	legs := []leg{
		{"restart", true, func(t *testing.T, fast bool, pages uint32) *Result {
			c := supOn(memhogCfg(2, 1, "-touch", "8", "-after", "300ms", "-code", "2"), 200*time.Millisecond, 4)
			c.Fast, c.MemPages = fast, pages
			r, err := Run(memhogWasm(t), c)
			if err != nil {
				t.Fatal(err)
			}
			if !hasSpawn(r, "n0.4") {
				t.Fatalf("the supervisor did not restart n0 four times: %v", spawns(r))
			}
			return r
		}},
		{"branch", true, func(t *testing.T, fast bool, pages uint32) *Result {
			c := cfg(3, false, true)
			c.Fast, c.MemPages, c.Branch = fast, pages, &Branch{At: 800 * time.Millisecond, Seed: 7}
			return run(t, c)
		}},
		{"fork", false, func(t *testing.T, fast bool, pages uint32) *Result {
			c := cfg(3, false, true)
			c.Fast, c.MemPages, c.Branch = true, pages, &Branch{At: 800 * time.Millisecond}
			sn, err := TakeSnapshot(guestWasm, c)
			if err != nil {
				t.Fatal(err)
			}
			r, err := sn.Fork(7, nil)
			if err != nil {
				t.Fatal(err)
			}
			return r
		}},
	}
	for _, l := range legs {
		for _, fast := range []bool{true, false} {
			if !fast && !l.ref {
				continue
			}
			var want string
			for _, pages := range memMatrixCaps {
				t.Run(fmt.Sprintf("%s/fast=%v/pages=%d", l.name, fast, pages), func(t *testing.T) {
					r := l.run(t, fast, pages)
					if pages == 0 {
						want = r.TraceHash
						return
					}
					if want == "" {
						t.Fatal("no uncapped run to compare with")
					}
					if r.TraceHash != want {
						t.Fatalf("MemPages %d changed the trace: %s, uncapped %s", pages, r.TraceHash, want)
					}
				})
			}
		}
	}
}

// memCapRun runs one memhog guest (no supervisor) under c's engine and cap.
func memCapRun(t *testing.T, fast bool, pages uint32, args ...string) *Result {
	t.Helper()
	c := memhogCfg(1, 1, args...)
	c.Fast, c.MemPages = fast, pages
	r, err := Run(memhogWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestMemCapHitExact (B2): Result.MemCapHit names exactly the incarnations
// whose memory.grow the cap refused, on both engines. A guest that asks
// past a 32 MiB cap dies (exit 2) and is named; a guest under the cap that
// exits 2 by itself is not (the class is not read off the exit code); an
// uncapped run of the same hog is not, and PeakMemPages shows what it
// reached.
func TestMemCapHitExact(t *testing.T) {
	for _, fast := range []bool{true, false} {
		t.Run(fmt.Sprintf("fast=%v", fast), func(t *testing.T) {
			hog := memCapRun(t, fast, MiBToPages(32), "-touch", "64", "-code", "-1")
			if !bytes.Contains(hog.Trace, []byte("n0.0  exit 2\n")) || bytes.Contains(hog.Trace, []byte("TOUCHED")) {
				t.Fatalf("the hog did not die of the cap:\n%s", tail(hog.Trace, 10))
			}
			if fmt.Sprint(hog.MemCapHit) != "[n0.0]" {
				t.Fatalf("MemCapHit %q after the hog died of a 32 MiB cap, want [n0.0]", hog.MemCapHit)
			}
			if hog.PeakMemPages > MiBToPages(32) {
				t.Fatalf("PeakMemPages %d past the 32 MiB cap", hog.PeakMemPages)
			}
			self := memCapRun(t, fast, MiBToPages(256), "-touch", "1", "-after", "100ms", "-code", "2")
			if !bytes.Contains(self.Trace, []byte("n0.0  | EXIT 2\n")) || !bytes.Contains(self.Trace, []byte("n0.0  exit 2\n")) {
				t.Fatalf("the guest did not exit 2 by itself:\n%s", tail(self.Trace, 10))
			}
			if self.MemCapHit != nil {
				t.Fatalf("MemCapHit %q for a guest that exited 2 under the cap", self.MemCapHit)
			}
			free := memCapRun(t, fast, 0, "-touch", "64", "-code", "-1")
			if !bytes.Contains(free.Trace, []byte("| TOUCHED 64\n")) || free.MemCapHit != nil {
				t.Fatalf("uncapped hog: MemCapHit %q\n%s", free.MemCapHit, tail(free.Trace, 10))
			}
			if free.PeakMemPages < MiBToPages(64) {
				t.Fatalf("PeakMemPages %d (%d MiB) for a guest that touched 64 MiB", free.PeakMemPages, free.PeakMemPages>>4)
			}
		})
	}
}

// TestMemCapHitFork (B2): an instance restored from a snapshot gets the
// cap too. The hog allocates past the cap only after the branch point,
// so only the fork's restored instance (snapshot.go restoreAndRun) can
// refuse it.
func TestMemCapHitFork(t *testing.T) {
	c := memhogCfg(1, 1, "-wait", "1s", "-touch", "64", "-code", "-1")
	c.MemPages, c.Branch = MiBToPages(32), &Branch{At: 500 * time.Millisecond}
	sn, err := TakeSnapshot(memhogWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	r, err := sn.Fork(7, nil)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(r.MemCapHit) != "[n0.0]" || bytes.Contains(r.Trace, []byte("TOUCHED")) {
		t.Fatalf("fork: MemCapHit %q, want [n0.0] and no TOUCHED\n%s", r.MemCapHit, tail(r.Trace, 10))
	}
}

// TestExitedIncarnationReleased (B3): an exited incarnation's linear
// memory is garbage once it exits. The node of a dead incarnation stays
// in Sim.byName for the rest of the run, so exited drops the node's
// references to the closed module (node.mod) and to the memory of its
// last mangosim.mmap call (node.mmem); with either kept, every incarnation's
// memory stays live until the run ends. Seven incarnations of a guest
// that touches 64 MiB each. Config.Args runs at the start of each
// incarnation, in its goroutine while the scheduler waits on it, so the
// test reads the live heap there (liveHeap) with nothing else
// allocating: the incarnations before it have exited, so their memory is
// garbage and the live heap is back near where incarnation 0 started;
// kept, it grows by one incarnation's memory per exit (about 400 MiB at
// the seventh). The bound is 2x one incarnation, so a release that lags
// one incarnation still passes and the kept one fails threefold. A heap
// peak sampled while the guests run (the first version of this test)
// also counted garbage allocated during a GC cycle, which survives that
// cycle: under the whole host suite's heap a cycle outlasted a whole
// incarnation and the peak passed 4x with the fix in. The -mmap leg
// holds the incarnation through node.mmem as well.
func TestExitedIncarnationReleased(t *testing.T) {
	for _, mapped := range []bool{false, true} {
		t.Run(fmt.Sprintf("mmap=%v", mapped), func(t *testing.T) {
			args := []string{"-touch", "64", "-after", "100ms", "-code", "2"}
			if mapped {
				args = append(args, "-mmap")
			}
			c := supOn(memhogCfg(1, 1, args...), 100*time.Millisecond, 6)
			c.MemPages = MiBToPages(256)
			var live []uint64 // liveHeap at the start of each incarnation
			guestArgs := c.Args
			c.Args = func(id int) []string {
				live = append(live, liveHeap())
				return guestArgs(id)
			}
			r, err := Run(memhogWasm(t), c)
			if err != nil {
				t.Fatal(err)
			}
			if !hasSpawn(r, "n0.6") || bytes.Count(r.Trace, []byte("| TOUCHED 64\n")) != 7 || len(live) != 7 {
				t.Fatalf("want 7 incarnations that touched 64 MiB, %d heap reads: %v\n%s", len(live), spawns(r), tail(r.Trace, 10))
			}
			if mapped && bytes.Count(r.Trace, []byte("| MAPPED 4096\n")) != 7 {
				t.Fatalf("want 7 mappings:\n%s", tail(r.Trace, 10))
			}
			one := uint64(r.PeakMemPages) << 16
			var grew uint64
			above := make([]int64, len(live))
			for i, h := range live {
				above[i] = (int64(h) - int64(live[0])) >> 20
				if h > live[0] {
					grew = max(grew, h-live[0])
				}
			}
			t.Logf("live heap at each incarnation's start, MiB above incarnation 0's: %v (one incarnation: %d MiB)", above, one>>20)
			if grew >= 2*one {
				t.Fatalf("live heap grew %d MiB over 7 incarnations of %d MiB: exited incarnations stay reachable", grew>>20, one>>20)
			}
		})
	}
}

// TestMemCapBoundary (B2, review 707-r1): the cap is the largest memory a
// guest may have, so a guest that grows to exactly MemPages pages runs as
// it does uncapped (no hit, same peak, same trace), and one page less is
// a hit. The exact peak comes from the uncapped run: a run is
// deterministic, so the capped runs ask for the same sizes.
func TestMemCapBoundary(t *testing.T) {
	args := []string{"-touch", "64", "-after", "100ms", "-code", "0"}
	free := memCapRun(t, true, 0, args...)
	p := free.PeakMemPages
	if p < MiBToPages(64) || free.MemCapHit != nil || !bytes.Contains(free.Trace, []byte("| TOUCHED 64\n")) {
		t.Fatalf("uncapped: peak %d pages, MemCapHit %q\n%s", p, free.MemCapHit, tail(free.Trace, 10))
	}
	at := memCapRun(t, true, p, args...)
	if at.MemCapHit != nil || at.PeakMemPages != p || at.TraceHash != free.TraceHash {
		t.Fatalf("cap = the peak (%d pages): MemCapHit %q, peak %d, trace equal %v; a guest that grows to exactly the cap must pass\n%s",
			p, at.MemCapHit, at.PeakMemPages, at.TraceHash == free.TraceHash, tail(at.Trace, 10))
	}
	under := memCapRun(t, true, p-1, args...)
	if fmt.Sprint(under.MemCapHit) != "[n0.0]" || under.PeakMemPages >= p {
		t.Fatalf("cap = the peak - 1 (%d pages): MemCapHit %q, peak %d, want [n0.0] under %d", p-1, under.MemCapHit, under.PeakMemPages, p)
	}
}

// TestMemCapStartRefused (B2, §6): a module whose declared minimum memory
// is past the cap is refused at instantiation with an error that names the
// memory, its minimum and the cap (the incarnation exits 255 with it in
// the trace), and Result.MemCapHit names the refused incarnation, as for a
// refused grow, so every reader of the hit (shard.MemCapReasons) sees a
// cap that ended the guest before it ran; a cap of exactly the minimum
// instantiates, and the guest then dies of its first grow past it like
// any capped guest.
func TestMemCapStartRefused(t *testing.T) {
	w := memhogWasm(t)
	ctx := context.Background()
	rt := wazero.NewRuntime(ctx)
	defer rt.Close(ctx)
	cm, err := rt.CompileModule(ctx, w)
	if err != nil {
		t.Fatal(err)
	}
	d, ok := cm.ExportedMemories()["memory"]
	if !ok || d.Min() < 2 {
		t.Fatalf("memhog's exported memory: %v %v", ok, d)
	}
	args := []string{"-touch", "64", "-code", "0"}
	low := memCapRun(t, true, d.Min()-1, args...)
	want := fmt.Sprintf("host: memory \"memory\" needs %d pages at start, over Config.MemPages %d", d.Min(), d.Min()-1)
	if !bytes.Contains(low.Trace, []byte(want)) || !bytes.Contains(low.Trace, []byte("n0.0  exit 255\n")) || fmt.Sprint(low.MemCapHit) != "[n0.0]" {
		t.Fatalf("cap %d under the minimum %d: want %q, exit 255 and MemCapHit [n0.0], MemCapHit %q\n%s", d.Min()-1, d.Min(), want, low.MemCapHit, tail(low.Trace, 10))
	}
	at := memCapRun(t, true, d.Min(), args...)
	if bytes.Contains(at.Trace, []byte("pages at start")) || fmt.Sprint(at.MemCapHit) != "[n0.0]" || !bytes.Contains(at.Trace, []byte("n0.0  exit 2\n")) {
		t.Fatalf("cap = the minimum %d: want an instance that dies of its first grow (exit 2), MemCapHit %q\n%s", d.Min(), at.MemCapHit, tail(at.Trace, 10))
	}
}

// TestMemCapRunTotals (B2, review 707-r1): Result.PeakMemPages is the
// largest memory of the run, not the last incarnation's (a 64 MiB guest
// that exits first, then a 1 MiB one), and Result.MemCapHit names every
// capped incarnation, in exit order, not only the first (one node capped,
// restarted and capped again).
func TestMemCapRunTotals(t *testing.T) {
	c := memhogCfg(2, 2)
	c.Args = func(id int) []string {
		return [][]string{{"-touch", "64", "-after", "100ms", "-code", "0"}, {"-touch", "1", "-after", "3s", "-code", "0"}}[id]
	}
	r, err := Run(memhogWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	i0, i1 := bytes.Index(r.Trace, []byte("n0.0  exit 0\n")), bytes.Index(r.Trace, []byte("n1.0  exit 0\n"))
	if i0 < 0 || i1 < i0 {
		t.Fatalf("want the 64 MiB guest to exit first:\n%s", tail(r.Trace, 10))
	}
	if r.PeakMemPages < MiBToPages(64) {
		t.Fatalf("PeakMemPages %d (%d MiB) after a 64 MiB guest exited before a 1 MiB one", r.PeakMemPages, r.PeakMemPages>>4)
	}

	c = supOn(memhogCfg(1, 1, "-touch", "64", "-code", "-1"), 100*time.Millisecond, 1)
	c.MemPages = MiBToPages(32)
	r, err = Run(memhogWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(r.MemCapHit) != "[n0.0 n0.1]" || !bytes.Contains(r.Trace, []byte("n0.1  exit 2\n")) {
		t.Fatalf("MemCapHit %q, want [n0.0 n0.1]\n%s", r.MemCapHit, tail(r.Trace, 10))
	}
}

// TestExitedPullsBeforeRelease (B3, review 707-r1): exited drops node.mod
// and node.mmem only after pullAll, so a guest that exits by itself still
// has its MAP_SHARED stores in the page cache: the next incarnation reads
// the store the previous one made through its mapping, with no msync and
// no munmap.
func TestExitedPullsBeforeRelease(t *testing.T) {
	c := supOn(memhogCfg(1, 1, "-store", "-after", "100ms", "-code", "1"), 100*time.Millisecond, 1)
	r, err := Run(memhogWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(r.Trace, []byte("n0.0  | READ \"\\x00\\x00\\x00\\x00\\x00\\x00\"\n")) || !bytes.Contains(r.Trace, []byte("n0.0  exit 1\n")) {
		t.Fatalf("the first incarnation did not read zeros and exit 1 by itself:\n%s", tail(r.Trace, 12))
	}
	if !bytes.Contains(r.Trace, []byte("n0.1  | READ \"STORED\"\n")) {
		t.Fatalf("the next incarnation did not read the store of the self-exited one's mapping:\n%s", tail(r.Trace, 12))
	}
}

// liveHeap is the live Go heap: HeapAlloc right after a full collection.
func liveHeap() uint64 {
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapAlloc
}

// TestCapMemGrow (B2): Reallocate at least doubles the buffer's capacity
// when a grow outruns it, never past the cap, and only reslices within
// it; every byte a grow exposes is zero, the bytes below the old length
// survive, the peak and the refusal read the length, never the capacity,
// and the cap refuses exactly one page past it. A shrink (wazero never
// asks for one) zeroes what it drops, so the grow after it sees zeros.
// Rows sit at each comparison's boundary: size = capacity, under and
// over; size = the cap, under and over; size = the length, and under.
func TestCapMemGrow(t *testing.T) {
	const page = 1 << 16
	n := &node{}
	a := &capAlloc{n: n, cap: 9 * page}
	m := a.Allocate(page, 0).(*capMem)
	var want []byte // the guest's view: what each grow kept, then zeros
	check := func(step string, pages, wantCap uint64) {
		t.Helper()
		buf := m.Reallocate(pages * page)
		if buf == nil {
			t.Fatalf("%s: Reallocate(%d pages) refused under a 9-page cap", step, pages)
		}
		k := min(uint64(len(want)), pages*page)
		want = append(want[:k], make([]byte, pages*page-k)...)
		if !bytes.Equal(buf, want) {
			t.Fatalf("%s: %d pages: the buffer is not the old bytes then zeros", step, pages)
		}
		if uint64(cap(buf)) != wantCap*page || n.memCapHit {
			t.Fatalf("%s: %d pages: capacity %d pages, hit %v; want %d pages, no hit", step, pages, cap(buf)/page, n.memCapHit, wantCap)
		}
		for i := range buf {
			buf[i] = byte(pages)
		}
		copy(want, buf)
	}
	for _, r := range []struct {
		step           string // the boundary the row sits on
		pages, wantCap uint64 // the size asked for and the capacity it must leave, in pages
	}{
		{"size = capacity", 1, 1},
		{"over the capacity: doubles", 2, 2},
		{"over: doubles past size", 3, 4},
		{"size = capacity", 4, 4},
		{"over: doubles", 5, 8},
		{"under the capacity: reslices", 6, 8},
		{"size = capacity, under the cap", 8, 8},
		{"over the capacity: doubling bounded by the cap", 9, 9},
		{"size = length = the cap", 9, 9},
	} {
		check(r.step, r.pages, r.wantCap)
	}
	if n.memPeak != 9*page {
		t.Fatalf("memPeak %d pages after a grow to 9, want 9", n.memPeak/page)
	}
	if m.Reallocate(10*page) != nil || !n.memCapHit || n.memPeak != 9*page || len(m.buf) != 9*page {
		t.Fatalf("one page past a 9-page cap: hit %v, peak %d pages, len %d pages; want refused with peak and memory unchanged", n.memCapHit, n.memPeak/page, len(m.buf)/page)
	}
	n.memCapHit = false
	check("size under the length: a shrink", 4, 9)
	check("the grow after a shrink sees zeros", 9, 9)

	peak := &node{}
	p := (&capAlloc{n: peak, cap: 9 * page}).Allocate(page, 0).(*capMem)
	for _, s := range []uint64{1, 2, 3, 5} {
		p.Reallocate(s * page)
	}
	if peak.memPeak != 5*page || cap(p.buf) != 8*page {
		t.Fatalf("peak %d pages at capacity %d pages after a grow to 5; want 5 at 8 (the peak is the length)", peak.memPeak/page, cap(p.buf)/page)
	}
}
