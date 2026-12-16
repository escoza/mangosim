package host

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tetratelabs/wazero"
)

// gcRuns runs the kv guest's "gc" mode (128 MiB of garbage) on one node and
// returns the guest's GC count.
func gcRuns(t *testing.T, c Config) (int, *Result) {
	t.Helper()
	c.Nodes, c.StopAt = 1, 100*time.Second
	c.Args = func(int) []string { return []string{"-id", "0", "-mode", "gc"} }
	r := run(t, c)
	var n, keep int
	i := strings.Index(string(r.Trace), "GC runs=")
	if i < 0 {
		t.Fatalf("no GC line in trace:\n%s", r.Trace)
	}
	fmt.Sscanf(string(r.Trace)[i:], "GC runs=%d keep=%d", &n, &keep)
	return n, r
}

// P2: Config.Env reaches the guest's Go runtime. GOGC=off means no GC at all
// over 128 MiB of garbage; explicit GOGC=100 and an unset env (the default)
// collect the same number of times, and in this kv gc mode have identical
// traces. That is not true of every guest: for raft, any non-empty guest
// environ (even GOGC=100) changes some traces versus an empty one. The
// default (no Env) is unchanged from before the knob existed.
func TestGOGCEnvReachesGuest(t *testing.T) {
	def, rd := gcRuns(t, Config{RunSpec: RunSpec{Seed: 5}, Harness: Harness{Fast: true}})
	g100, r100 := gcRuns(t, Config{RunSpec: RunSpec{Seed: 5, Env: GOGCEnv("100")}, Harness: Harness{Fast: true}})
	off, _ := gcRuns(t, Config{RunSpec: RunSpec{Seed: 5, Env: GOGCEnv("off")}, Harness: Harness{Fast: true}})
	g800, _ := gcRuns(t, Config{RunSpec: RunSpec{Seed: 5, Env: GOGCEnv("800")}, Harness: Harness{Fast: true}})
	t.Logf("GC runs: default=%d GOGC=100:%d GOGC=800:%d GOGC=off:%d", def, g100, g800, off)
	if def == 0 || off != 0 || g800 >= def {
		t.Fatalf("GC counts do not follow GOGC: default=%d 800=%d off=%d", def, g800, off)
	}
	if def != g100 || rd.TraceHash != r100.TraceHash {
		t.Fatalf("explicit GOGC=100 differs from the default: %d vs %d runs, %s vs %s", g100, def, r100.TraceHash, rd.TraceHash)
	}
	// Same on the slow reference path.
	if n, _ := gcRuns(t, Config{RunSpec: RunSpec{Seed: 5, Env: GOGCEnv("off")}}); n != 0 {
		t.Fatalf("-fast=false: GOGC=off still ran %d GCs", n)
	}
}

// P2: MemPages caps linear memory, grown on demand. A roomy cap gives the
// same trace as no cap; a cap below what the guest needs kills the guest.
// That the cap allocates nothing up front is TestMemPagesNoPrealloc.
func TestMemPages(t *testing.T) {
	_, a := gcRuns(t, Config{RunSpec: RunSpec{Seed: 5, Env: GOGCEnv("off")}, Harness: Harness{Fast: true}})
	_, b := gcRuns(t, Config{RunSpec: RunSpec{Seed: 5, Env: GOGCEnv("off"), MemPages: MiBToPages(1024)}, Harness: Harness{Fast: true}})
	if a.TraceHash != b.TraceHash {
		t.Fatalf("a memory cap changed the trace: %s vs %s", a.TraceHash, b.TraceHash)
	}
	if b.GuestMem < 128<<20 || b.GuestMem > 1024<<20 {
		t.Fatalf("GOGC=off guest memory = %d MiB, want 128..1024", b.GuestMem>>20)
	}
	c := Config{
		RunSpec: RunSpec{
			Seed:     5,
			Env:      GOGCEnv("off"),
			MemPages: MiBToPages(64),
			Nodes:    1,
			StopAt:   100 * time.Second,
			Args:     func(int) []string { return []string{"-id", "0", "-mode", "gc"} },
		},
		Harness: Harness{
			Fast: true,
		},
	}
	r := run(t, c)
	if strings.Contains(string(r.Trace), "GC runs=") {
		t.Fatal("a 64 MiB cap did not stop a guest that needs 128 MiB with GOGC=off")
	}
}

// P0: the guest profiler samples guest stacks and does not change the trace.
func TestGuestProf(t *testing.T) {
	c0 := cfg(9, true, false)
	c0.Fast = true
	base := run(t, c0)
	gp := NewGuestProf(200 * time.Microsecond)
	c := cfg(9, true, false)
	c.Fast, c.GuestProf = true, gp
	got := run(t, c)
	gp.Stop()
	if got.TraceHash != base.TraceHash {
		t.Fatalf("profiling changed the trace: %s vs %s", got.TraceHash, base.TraceHash)
	}
	// Any samples will do: a floor tied to wall-clock ticks failed clean code
	// under load with GOMAXPROCS=2 (17 samples, want 20), because the poller
	// fires at most one tick each time it runs. TestGuestProfTicksOnGuestCPU
	// guards the rate.
	if gp.Samples() == 0 {
		t.Fatal("the profiler took no samples")
	}
	var buf bytes.Buffer
	gp.Report(&buf, 5, 0, 0)
	t.Logf("%s", buf.String())
	// The call counts are exact, so this holds however few samples there are;
	// the sampled top 5 may name no runtime function.
	_, counts, _ := strings.Cut(buf.String(), "(exact counts, no sampling):\n")
	counts, _, _ = strings.Cut(counts, "scheduler families")
	if !strings.Contains(counts, "scheduler/timers/sync") {
		t.Fatal("the call counts name no scheduler function; name section missing?")
	}
}

// P0: a second profiler in the same process still samples. It used to get 0
// samples (TestGuestProf failed 49/50 under -count=50): wazero keys a
// compiled module by its bytes and whether each function has a listener, not
// which listener, so a shared compilation cache handed every later profiler
// the first one's baked-in listeners; and the runtime pool keyed a profiler
// by its address, which the allocator reuses once the first profiler's
// artifact no longer references it, handing back its pooled runtime. Each
// profiler now compiles on a cache of its own (Compiler.profCacheFor) and
// pools by id (poolKey), so every profiler's run carries its own listeners.
func TestGuestProfRepeat(t *testing.T) {
	for i := 0; i < 2; i++ {
		gp := NewGuestProf(200 * time.Microsecond)
		c := cfg(9, true, false)
		c.Fast, c.GuestProf = true, gp
		run(t, c)
		gp.Stop()
		// The guarded bug gives the later profiler 0 samples. A floor tied to
		// wall-clock ticks failed clean code under load (13 samples), so check
		// for any samples here.
		if s := gp.Samples(); s == 0 {
			t.Fatalf("profiler %d took only %d samples; it ran on an earlier profiler's module", i+1, s)
		}
	}
}

// P0: TestGuestProfRepeat as a table over both compile routes, {Fast,
// non-Fast} x {no cache dir, dir}, each on a private Compiler: every cell's
// second profiler must still take samples (not zero). Round 0 tested only
// Fast without a dir, so a mutant that routed any other branch back onto the Compiler's
// shared cache survived (review round 1, r1slow and r1dir): the non-Fast
// branch is `mangosim -guestprof -fast=false`, and every production Compiler
// with a `-cache` dir takes the dir branch.
func TestGuestProfRepeatTable(t *testing.T) {
	for _, fast := range []bool{true, false} {
		for _, dir := range []bool{false, true} {
			t.Run(fmt.Sprintf("fast=%v,dir=%v", fast, dir), func(t *testing.T) {
				d := ""
				if dir {
					d = t.TempDir()
				}
				comp, err := NewCompiler(d)
				if err != nil {
					t.Fatal(err)
				}
				for i := 0; i < 2; i++ {
					gp := NewGuestProf(200 * time.Microsecond)
					c := cfg(9, true, false)
					c.Compiler, c.Fast, c.GuestProf = comp, fast, gp
					run(t, c)
					gp.Stop()
					// The guarded bug gives the later profiler 0 samples. A floor
					// tied to wall-clock ticks failed clean code under load (13
					// samples), so check for any samples here.
					if s := gp.Samples(); s == 0 {
						t.Fatalf("profiler %d took only %d samples; it ran on an earlier profiler's module", i+1, s)
					}
				}
			})
		}
	}
}

// profCacheOf is the per-profiler cache entry c holds for profiler id, under
// c.mu. The identity check next to every held count: a count cannot tell A's
// entry from B's (round 3's delmax survivor deleted the largest id and every
// count still came out right).
func profCacheOf(c *Compiler, id int64) (pc wazero.CompilationCache, held bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	pc, held = c.profCaches[id]
	return pc, held
}

// poolSnapshot is c's pool under c.mu: each pooled entry and the key it sits
// under (where), how many entries the lists hold over every key (n; n >
// len(where) means an entry is pooled twice), and how many keys the map holds
// (keys; an empty list left under a key is a leak dropProf missed — it
// deletes a key only when its last entry goes — which no entry can show).
func poolSnapshot(c *Compiler) (where map[*pooled]string, n, keys int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	where = map[*pooled]string{}
	for key, l := range c.pool {
		for _, e := range l {
			where[e] = key
			n++
		}
	}
	return where, n, len(c.pool)
}

// assertPool fails t unless c's whole pool is exactly want: the same entries,
// each pooled once and under the key want gives it, and no other key (not
// even an empty list). want is the test's own record of what it pooled and
// under which key, so an entry kept under the wrong key — every later get of
// its key then misses and compiles again — fails here, where a check by
// pointer or by count passes (review-r4's rekeyunprof).
func assertPool(t *testing.T, c *Compiler, want map[*pooled]string, format string, args ...any) {
	t.Helper()
	when := fmt.Sprintf(format, args...)
	got, n, keys := poolSnapshot(c)
	if n != len(got) {
		t.Fatalf("%s: %d pooled runtimes but %d distinct entries (an entry is pooled twice)", when, n, len(got))
	}
	wantKeys := map[string]bool{}
	for _, k := range want {
		wantKeys[k] = true
	}
	if keys != len(wantKeys) {
		t.Fatalf("%s: %d pool keys, want %d", when, keys, len(wantKeys))
	}
	for e, k := range want {
		gk, ok := got[e]
		if !ok {
			t.Fatalf("%s: an entry the test pooled under key %q is not pooled", when, k)
		}
		if gk != k {
			t.Fatalf("%s: an entry is pooled under key %q, want %q", when, gk, k)
		}
	}
	for e, gk := range got {
		if _, ok := want[e]; !ok {
			t.Fatalf("%s: an entry the test did not expect sits under key %q", when, gk)
		}
	}
}

// closeCounter is a pooled entry's runtime with its Close calls counted, so
// a test can tell "closed exactly once" from "never closed" (a leak) and from
// "closed twice"; a closed-runtime probe (CompileModule) cannot.
type closeCounter struct {
	wazero.Runtime
	n atomic.Int32
}

func (r *closeCounter) Close(ctx context.Context) error {
	r.n.Add(1)
	return r.Runtime.Close(ctx)
}

// countCloses puts a closeCounter on e's runtime. A test calls it between
// the get that made e and the put that pools it.
func countCloses(e *pooled) {
	e.rt = &closeCounter{Runtime: e.rt}
}

// closesOf is how many times e's runtime was closed; t fails if the test
// never put a closeCounter on it.
func closesOf(t *testing.T, e *pooled, when string) int32 {
	t.Helper()
	cc, ok := e.rt.(*closeCounter)
	if !ok {
		t.Fatalf("%s: a pooled entry has no close counter (the test must countCloses every entry it pools)", when)
	}
	return cc.n.Load()
}

// stopAndCheck stops gp and holds each Compiler's pool to what dropProf
// must leave, derived entry by entry from the pool just before the Stop:
// each kept entry (not gp's) pooled exactly once, under the key it sat under,
// and never closed; each dropped entry (gp's) unpooled and closed exactly
// once; no other entry, and a key only where a kept entry is. It fails the
// test first unless every list that survives the Stop keeps 2 or more
// entries: with 1 kept entry, a compaction that keeps the wrong entry or the
// wrong slot (review-r5's compact0 and trunclast) is the identity. It returns
// how many lists survive, for the caller to pin.
func stopAndCheck(t *testing.T, gp *GuestProf, comps []*Compiler, when string) (survivors int) {
	t.Helper()
	type list struct {
		key           string
		kept, dropped []*pooled
	}
	pre := make([][]list, len(comps))
	for i, c := range comps {
		c.mu.Lock()
		for key, l := range c.pool {
			ls := list{key: key}
			for _, e := range l {
				if e.prof == gp {
					ls.dropped = append(ls.dropped, e)
				} else {
					ls.kept = append(ls.kept, e)
				}
			}
			pre[i] = append(pre[i], ls)
		}
		c.mu.Unlock()
	}
	for i, ls := range pre {
		for _, l := range ls {
			for _, e := range append(append([]*pooled{}, l.kept...), l.dropped...) {
				if n := closesOf(t, e, when); n != 0 {
					t.Fatalf("%s: Compiler %d: an entry pooled under %q was closed %d times before the Stop", when, i, l.key, n)
				}
			}
			if len(l.kept) == 0 {
				continue
			}
			if len(l.kept) < 2 {
				t.Fatalf("%s: test precondition: Compiler %d's list under %q keeps %d entry at this Stop, want 2 or more (with 1, a Stop that keeps the wrong entry or slot is the identity)", when, i, l.key, len(l.kept))
			}
			survivors++
		}
	}
	gp.Stop()
	for i, c := range comps {
		got, gotKey := map[*pooled]int{}, map[*pooled]string{}
		c.mu.Lock()
		keys := len(c.pool)
		for key, l := range c.pool {
			for _, e := range l {
				got[e]++
				gotKey[e] = key
			}
		}
		c.mu.Unlock()
		wantKeys := 0
		for _, l := range pre[i] {
			if len(l.kept) > 0 {
				wantKeys++
			}
			for j, e := range l.kept {
				if got[e] != 1 {
					t.Fatalf("%s: Compiler %d: kept entry %d of %d under %q is pooled %d times, want exactly once", when, i, j+1, len(l.kept), l.key, got[e])
				}
				if gotKey[e] != l.key {
					t.Fatalf("%s: Compiler %d: kept entry %d of %d is pooled under %q, want %q", when, i, j+1, len(l.kept), gotKey[e], l.key)
				}
				if n := closesOf(t, e, when); n != 0 {
					t.Fatalf("%s: Compiler %d: kept entry %d of %d under %q was closed %d times, want 0", when, i, j+1, len(l.kept), l.key, n)
				}
				delete(got, e)
			}
			for j, e := range l.dropped {
				if got[e] != 0 {
					t.Fatalf("%s: Compiler %d: dropped entry %d of %d under %q is still pooled", when, i, j+1, len(l.dropped), l.key)
				}
				if n := closesOf(t, e, when); n != 1 {
					t.Fatalf("%s: Compiler %d: dropped entry %d of %d under %q was closed %d times, want exactly once", when, i, j+1, len(l.dropped), l.key, n)
				}
			}
		}
		for e := range got {
			t.Fatalf("%s: Compiler %d: an entry the pool did not hold before the Stop sits under %q", when, i, gotKey[e])
		}
		if keys != wantKeys {
			t.Fatalf("%s: Compiler %d: %d pool keys, want %d (the keys that keep an entry)", when, i, keys, wantKeys)
		}
	}
	return survivors
}

// P1: the per-profiler cache is one per profiler and is released. One
// profiler compiles once however many runs and workers it has (one cache;
// on Fast the pool also reuses the runtime across runs), and profilers
// created and stopped in a row leave no pool entries and no cache entries
// behind (Stop releases them: dropProf, put), so what a process keeps does
// not grow with the number of profilers it has created and stopped. The
// counts are the claim, each with the identity check next to it (whose entry
// is held, and that no pool key survives); RSS is not read.
func TestGuestProfBounded(t *testing.T) {
	comp, err := NewCompiler("")
	if err != nil {
		t.Fatal(err)
	}
	// One profiler, two Fast runs: one compile (the second run reuses the
	// pooled runtime).
	gp := NewGuestProf(200 * time.Microsecond)
	c := cfg(9, true, false)
	c.Compiler, c.Fast, c.GuestProf = comp, true, gp
	base := comp.Compiles()
	run(t, c)
	run(t, c)
	if d := comp.Compiles() - base; d != 1 {
		t.Fatalf("two Fast runs of one profiler compiled %d times, want 1 (pool reuse)", d)
	}
	// Two runs of the same profiler at once (parallel workers, raftsim -j N):
	// still one cache — they share the engine, the slower workers' compiles
	// are engine hits, not fresh engines per compile.
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := Run(guestWasm, c); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	held, made := comp.profCacheStats()
	if held != 1 || made != 1 {
		t.Fatalf("one profiler: %d caches held, %d made, want 1 and 1", held, made)
	}
	// Identity next to the count: the one entry held is the profiler's own.
	if _, ok := profCacheOf(comp, gp.id); !ok {
		t.Fatalf("one profiler: the cache held is not the profiler's own (held %d)", held)
	}
	gp.Stop()
	if held, _ = comp.profCacheStats(); held != 0 {
		t.Fatalf("after Stop: %d per-profiler caches still held, want 0", held)
	}
	if _, ok := profCacheOf(comp, gp.id); ok {
		t.Fatal("after Stop: the profiler's own cache entry is still held")
	}
	// Non-Fast has no pool, so every run compiles; still one cache per
	// profiler, and the second run is an engine hit on the first's compile.
	gp2 := NewGuestProf(200 * time.Microsecond)
	c2 := cfg(9, true, false)
	c2.Compiler, c2.Fast, c2.GuestProf = comp, false, gp2
	run(t, c2)
	run(t, c2)
	if _, made = comp.profCacheStats(); made != 2 {
		t.Fatalf("after a second profiler's non-Fast runs: %d caches made, want 2 (one per profiler)", made)
	}
	if _, ok := profCacheOf(comp, gp2.id); !ok {
		t.Fatal("after a second profiler's non-Fast runs: the second profiler's own cache entry is not held")
	}
	gp2.Stop()
	// Profilers created and stopped in a row leave nothing behind.
	const n = 4
	for i := 0; i < n; i++ {
		gp := NewGuestProf(200 * time.Microsecond)
		c := cfg(9, true, false)
		c.Compiler, c.Fast, c.GuestProf = comp, true, gp
		run(t, c)
		gp.Stop()
	}
	held, made = comp.profCacheStats()
	_, pooled, _ := poolSnapshot(comp)
	t.Logf("after %d profilers created and stopped: %d caches held, %d pooled runtimes, %d made in total", n, held, pooled, made)
	if held != 0 || pooled != 0 {
		t.Fatalf("after %d profilers created and stopped: %d per-profiler caches held, %d pooled runtimes; Stop must release both", n, held, pooled)
	}
	// Identity next to the counts: no pool key may survive either (an
	// entry-less key is a leak no entry count sees).
	if _, _, keys := poolSnapshot(comp); keys != 0 {
		t.Fatalf("after %d profilers created and stopped: %d pool keys still held, want 0 (no empty lists left behind)", n, keys)
	}
	if made != 2+n {
		t.Fatalf("%d caches made in total, want %d (one per profiler)", made, 2+n)
	}
	// A run of a profiler Stop has already finished: the run still completes
	// — no samples, its poller is dead — on a throwaway cache (register
	// refuses, so nothing of it is registered to release), and the runtime it
	// returns is closed, not pooled (put), the one release path dropProf
	// cannot see. Stop caught mid-run is TestGuestProfStopMidRun; the
	// non-Fast route of this cell is gp4 below.
	gp3 := NewGuestProf(200 * time.Microsecond)
	gp3.Stop()
	c3 := cfg(9, true, false)
	c3.Compiler, c3.Fast, c3.GuestProf = comp, true, gp3
	run(t, c3)
	// Same cell, non-Fast: newRuntime takes profCacheFor's throwaway cache,
	// the run completes — no samples — and, non-Fast having no pool, leaves
	// nothing anywhere.
	gp4 := NewGuestProf(200 * time.Microsecond)
	gp4.Stop()
	c4 := cfg(9, true, false)
	c4.Compiler, c4.Fast, c4.GuestProf = comp, false, gp4
	run(t, c4)
	held, made = comp.profCacheStats()
	_, pooled, _ = poolSnapshot(comp)
	if held != 0 || pooled != 0 || made != 2+n {
		t.Fatalf("runs of a stopped profiler: %d caches held, %d pooled runtimes, %d made, want 0, 0, %d", held, pooled, made, 2+n)
	}
	if _, _, keys := poolSnapshot(comp); keys != 0 {
		t.Fatalf("runs of a stopped profiler: %d pool keys still held, want 0", keys)
	}
}

// P1: a per-profiler cache over a dir that has gone since NewCompiler fails
// the run with an error on both routes (freshProfCache's error return, which
// round 0's tests never reached), not a panic and not a silent run on the
// Compiler's shared cache.
func TestGuestProfCacheDirGone(t *testing.T) {
	for _, fast := range []bool{true, false} {
		dir := t.TempDir()
		comp, err := NewCompiler(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir, []byte("now a file"), 0o644); err != nil {
			t.Fatal(err)
		}
		gp := NewGuestProf(200 * time.Microsecond)
		c := cfg(9, true, false)
		c.Compiler, c.Fast, c.GuestProf = comp, fast, gp
		_, err = Run(guestWasm, c)
		gp.Stop()
		if err == nil {
			t.Fatalf("fast=%v: a profiled run on a deleted cache dir returned no error", fast)
		}
		// The error is the constructor's, so the run really went through
		// freshProfCache: wazero's NewCompilationCacheWithDir refuses the dir
		// ("<dir> is not dir"). A run on the Compiler's shared cache instead
		// fails later, at the compile, with "open ...: not a directory" —
		// also an error, but a different source.
		if !strings.Contains(err.Error(), "is not dir") {
			t.Fatalf("fast=%v: the error is not freshProfCache's (want %q in it): %v", fast, "is not dir", err)
		}
		t.Logf("fast=%v: %v", fast, err)
	}
}

// P1, state cell: Stop while a run is in flight. The run keeps the runtime
// and the cache it resolved — a mid-run run is on the REGISTERED cache, whose
// entry dropProf only removes from the map (a dropped cache is never closed)
// — so it finishes without error, its samples already counted. Fast: put then
// closes its runtime instead of pooling it (the one release path dropProf
// cannot see, the entry being out of the pool while the run holds it).
// Non-Fast has no put and no pool — the run closes its own runtime — so the
// put half of this cell is Fast-only, not "both routes". Both compile routes,
// plus the Fast pool-hit variant: a run that took the pooled runtime of a
// live profiler mid-flight compiles nothing. Every Stop here is asserted to
// land in flight (done still empty at Stop), and a run that returns before
// its first sample fails at once with its own error instead of spinning to
// the bound.
func TestGuestProfStopMidRun(t *testing.T) {
	for _, fast := range []bool{true, false} {
		comp, err := NewCompiler("")
		if err != nil {
			t.Fatal(err)
		}
		gp := NewGuestProf(200 * time.Microsecond)
		c := cfg(9, true, false)
		c.Compiler, c.Fast, c.GuestProf = comp, fast, gp
		done := make(chan error, 1)
		go func() { _, e := Run(guestWasm, c); done <- e }()
		// The run is in flight once it samples (after its compile; a healthy
		// run samples within seconds — the bound only fails a run that never
		// started, and under -race the compile alone can take minutes).
		const wait = 5 * time.Minute
		for end := time.Now().Add(wait); gp.Samples() == 0; {
			select {
			case e := <-done:
				t.Fatalf("fast=%v: the run returned before its first sample: %v", fast, e)
			default:
			}
			if time.Now().After(end) {
				t.Fatalf("fast=%v: no sample in %v; the run never started", fast, wait)
			}
			time.Sleep(time.Millisecond)
		}
		if len(done) != 0 {
			t.Fatalf("fast=%v: the run finished before Stop; this cell is stop-after-run, not Stop in flight", fast)
		}
		gp.Stop()
		if err = <-done; err != nil {
			t.Fatalf("fast=%v: a run Stop caught in flight failed: %v", fast, err)
		}
		if held, _ := comp.profCacheStats(); held != 0 {
			t.Fatalf("fast=%v: after a mid-run Stop, %d per-profiler caches held, want 0", fast, held)
		}
		if _, ok := profCacheOf(comp, gp.id); ok {
			t.Fatalf("fast=%v: after a mid-run Stop, the profiler's own cache entry is still held", fast)
		}
		if _, p, _ := poolSnapshot(comp); p != 0 {
			t.Fatalf("fast=%v: after a mid-run Stop, %d pooled runtimes, want 0 (put must close the run's)", fast, p)
		}
		if _, _, keys := poolSnapshot(comp); keys != 0 {
			t.Fatalf("fast=%v: after a mid-run Stop, %d pool keys still held, want 0", fast, keys)
		}
		if !fast {
			continue
		}
		// Fast pool hit in flight: a live run pools a runtime of gp2's key,
		// the next run takes it (no compile), and Stop lands while it runs.
		// In flight means a NEW sample (s0 already counts run 1's), so the
		// run has taken the pooled runtime and is executing on it.
		gp2 := NewGuestProf(200 * time.Microsecond)
		c.GuestProf = gp2
		run(t, c)
		base, s0 := comp.Compiles(), gp2.Samples()
		done = make(chan error, 1)
		go func() { _, e := Run(guestWasm, c); done <- e }()
		for end := time.Now().Add(wait); gp2.Samples() == s0; {
			select {
			case e := <-done:
				t.Fatalf("the pool-hit run returned before its first sample: %v", e)
			default:
			}
			if time.Now().After(end) {
				t.Fatalf("no new sample in %v; the pool-hit run never started", wait)
			}
			time.Sleep(time.Millisecond)
		}
		if len(done) != 0 {
			t.Fatal("the pool-hit run finished before Stop; this cell is stop-after-run, not Stop in flight")
		}
		gp2.Stop()
		if err = <-done; err != nil {
			t.Fatalf("a pool-hit run Stop caught in flight failed: %v", err)
		}
		if d := comp.Compiles() - base; d != 0 {
			t.Fatalf("the mid-flight run compiled %d times, want 0 (it took the pooled runtime)", d)
		}
		if held, _ := comp.profCacheStats(); held != 0 {
			t.Fatalf("after a mid-run Stop: %d per-profiler caches held, want 0", held)
		}
		if _, ok := profCacheOf(comp, gp2.id); ok {
			t.Fatal("after a mid-run Stop: the profiler's own cache entry is still held")
		}
		if _, p, _ := poolSnapshot(comp); p != 0 {
			t.Fatalf("after a mid-run Stop: %d pooled runtimes, want 0", p)
		}
		if _, _, keys := poolSnapshot(comp); keys != 0 {
			t.Fatalf("after a mid-run Stop: %d pool keys still held, want 0", keys)
		}
	}
}

// P1, state cell: Stop must Close EVERY pooled entry of the profiler,
// whatever its position in the pool list. Three gets while none is returned
// (the shape concurrent runs of one profiler leave behind), then three puts,
// pool three entries of one key in a known order — all three the profiler's,
// one pool key per profiler. The pool is checked by identity — the entries
// pooled are the very objects get made — and after Stop every one of them
// must be Closed (a closed wazero runtime refuses CompileModule), gone from
// the pool, and the pool key gone with them.
func TestGuestProfStopClosesAllPooled(t *testing.T) {
	comp, err := NewCompiler("")
	if err != nil {
		t.Fatal(err)
	}
	gp := NewGuestProf(200 * time.Microsecond)
	c := cfg(9, true, false)
	c.Compiler, c.Fast, c.GuestProf = comp, true, gp
	var entries []*pooled
	for i := 0; i < 3; i++ {
		e, err := comp.getModule(loadModule(guestWasm), c)
		if err != nil {
			t.Fatal(err)
		}
		countCloses(e)
		entries = append(entries, e)
	}
	for _, e := range entries {
		comp.put(e)
	}
	inPool, np, keys := poolSnapshot(comp)
	if np != 3 || len(inPool) != 3 || keys != 1 {
		t.Fatalf("3 gets and 3 puts of one profiler pooled %d runtimes over %d keys, want 3 over 1 (one key per profiler)", np, keys)
	}
	for i, e := range entries {
		if _, ok := inPool[e]; !ok {
			t.Fatalf("the runtimes pooled are not the ones get made: entry %d of %d missing", i+1, len(entries))
		}
	}
	// Every entry is gp's, so no list survives; stopAndCheck pins each one
	// closed exactly once.
	if s := stopAndCheck(t, gp, []*Compiler{comp}, "Stop"); s != 0 {
		t.Fatalf("Stop: %d pool lists survive, want 0", s)
	}
	if _, np, keys = poolSnapshot(comp); np != 0 || keys != 0 {
		t.Fatalf("after Stop: %d pooled runtimes over %d keys, want 0 over 0", np, keys)
	}
	if _, ok := profCacheOf(comp, gp.id); ok {
		t.Fatal("after Stop: the profiler's own cache entry is still held")
	}
	for i, e := range entries {
		if _, cerr := e.rt.CompileModule(bgCtx, guestWasm); cerr == nil {
			t.Fatalf("pooled entry %d of %d was not Closed by Stop (dropProf left it behind)", i+1, len(entries))
		}
	}
}

// P1, state cell ("stopped x pool hit", reachable): get's pool-hit branch
// does not check the profiler's stopped flag, and Stop only later takes each
// Compiler's mu in dropProf — so a get that is already waiting on c.mu (or
// running on a Compiler Stop has not dropped yet) is handed the stopped
// profiler's pooled entry. That is fine: the run uses that runtime, and put
// closes it, because the profiler is stopped; pooled, held and Closed all
// end at their stopped values whichever waiter (get or dropProf) takes c.mu
// first. Shaped after the review-r2 probe, on the real pool path: the pooled
// entry is made by a get and a put, get blocks on c.mu, Stop begins and is
// observed (isStopped) while get still waits, then unlock. A hit is asserted
// by identity — compiles unchanged AND the entry get returns is the very one
// that was pooled — but both orders are the cell; the asserts below are the
// benign end state of either.
func TestGuestProfStopPoolHitWindow(t *testing.T) {
	hits := 0
	const n = 5
	for i := 0; i < n; i++ {
		comp, err := NewCompiler("")
		if err != nil {
			t.Fatal(err)
		}
		gp := NewGuestProf(200 * time.Microsecond)
		c := cfg(9, true, false)
		c.Compiler, c.Fast, c.GuestProf = comp, true, gp
		e0, err := comp.getModule(loadModule(guestWasm), c) // registers gp, compiles with its listeners
		if err != nil {
			t.Fatal(err)
		}
		comp.put(e0)
		inPool, np, _ := poolSnapshot(comp)
		if _, ok := inPool[e0]; np != 1 || !ok {
			t.Fatalf("iter %d: a get and a put of one profiler left %d pooled runtimes, want the one entry get made", i, np)
		}
		base := comp.Compiles()
		comp.mu.Lock() // get blocks here until the test unlocks, after Stop
		got := make(chan *pooled, 1)
		go func() {
			e, err := comp.getModule(loadModule(guestWasm), c)
			if err != nil {
				t.Error(err)
			}
			got <- e
		}()
		time.Sleep(100 * time.Millisecond)
		stopped := make(chan struct{})
		go func() { gp.Stop(); close(stopped) }()
		for !gp.isStopped() {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
		comp.mu.Unlock()
		e := <-got
		<-stopped
		// Which waiter took c.mu first is up to the scheduler: a hit means
		// get took the stopped profiler's pooled entry — compiles unchanged,
		// and the entry is the very object put pooled; a miss means dropProf
		// closed it first and get compiled a fresh entry. Both are the cell;
		// the asserts below are the benign end state of both.
		hit := comp.Compiles() == base
		if hit {
			hits++
			if e != e0 {
				t.Fatalf("iter %d: a pool hit (compiles unchanged) returned a runtime other than the one pooled", i)
			}
		}
		t.Logf("iter %d: get handed the stopped profiler's pooled entry: %v", i, hit)
		if e == nil {
			t.Fatal("nil entry")
		}
		comp.put(e)
		if _, np, keys := poolSnapshot(comp); np != 0 || keys != 0 {
			t.Fatalf("iter %d: after put of the stopped profiler's entry: %d pooled runtimes over %d keys, want 0 over 0", i, np, keys)
		}
		if held, _ := comp.profCacheStats(); held != 0 {
			t.Fatalf("iter %d: after Stop: %d per-profiler caches held, want 0", i, held)
		}
		if _, ok := profCacheOf(comp, gp.id); ok {
			t.Fatalf("iter %d: after Stop: the profiler's own cache entry is still held", i)
		}
		if _, err := e.rt.CompileModule(bgCtx, guestWasm); err == nil {
			t.Fatalf("iter %d: the entry put back was not Closed (put must close a stopped profiler's runtime)", i)
		}
	}
	t.Logf("get was handed the stopped profiler's pooled entry in %d of %d iterations", hits, n)
}

// P1, state cell (>1 profiler, >1 Compiler): Stop releases exactly its own
// state, on every Compiler the profiler is registered on, and nothing else's.
// Two Compilers, two profilers A and B each registered on both; on each
// Compiler, 3 pooled runtimes of A (first, middle and last of its pool list,
// made through the real get/put path), 2 of B, and 2 unprofiled, so every
// list a Stop keeps holds 2 or more entries and the compaction's choice of
// entry and slot shows (stopAndCheck; review-r5's compact0, trunclast). Every check
// is by identity, not count — a count cannot tell A's entry from B's: after
// A.Stop, A's id is gone from each Compiler's profCaches, B's is still there
// and is the very object B's next pool-miss get compiles on (made does not
// grow), A's runtimes are Closed and unpooled, and B's and the unprofiled's
// are untouched. B.Stop then releases B's the same way, leaving only the
// unprofiled entries pooled. Identity includes location: after the setup and
// after each Stop, assertPool holds each Compiler's whole pool to the test's
// own entry -> key record, and an unprofiled get must hit the kept entry
// with no compile. The gets right after the setup puts are the
// ">1 Compiler x pool hit" cell: with both Compilers live, a get of the same
// key returns the entry just pooled — the same object, no compile.
func TestGuestProfStopReleasesOnlyItsOwn(t *testing.T) {
	var comps []*Compiler
	for i := 0; i < 2; i++ {
		comp, err := NewCompiler("")
		if err != nil {
			t.Fatal(err)
		}
		comps = append(comps, comp)
	}
	a, b := NewGuestProf(200*time.Microsecond), NewGuestProf(200*time.Microsecond)
	// Stop each once (a second Stop panics on close(g.stop)); the guarded
	// defers cover a Fatalf before the explicit Stops, without doubling them.
	defer func() {
		if !a.isStopped() {
			a.Stop()
		}
		if !b.isStopped() {
			b.Stop()
		}
	}()
	ca := cfg(9, true, false)
	ca.Fast, ca.GuestProf = true, a
	cb := cfg(9, true, false)
	cb.Fast, cb.GuestProf = true, b
	cn := cfg(9, true, false)
	cn.Fast = true
	const nA = 3 // A's entries per Compiler: first, middle and last of the list
	// B's and the unprofiled entries per Compiler: 2 each, so the lists A.Stop
	// and B.Stop keep hold 2 or more entries (stopAndCheck's precondition).
	const nB, nN = 2, 2
	var aEnt, bEnt, nEnt [][]*pooled // per Compiler: A's, B's and the unprofiled entries
	// bCache is B's cache entry per Compiler, as the setup made it.
	var bCache []wazero.CompilationCache
	// kA, kB, kN are, per Compiler, the pool keys the setup's gets made A's,
	// B's and the unprofiled entries for: the test's record of where each
	// entry belongs, which assertPool holds the whole pool to after each step.
	var kA, kB, kN []string
	for i, comp := range comps {
		ca.Compiler, cb.Compiler, cn.Compiler = comp, comp, comp
		// gets takes k entries of c's key while none is returned (the shape
		// concurrent runs leave behind), each with its Closes counted.
		gets := func(c Config, k int) []*pooled {
			var es []*pooled
			for j := 0; j < k; j++ {
				e, err := comp.getModule(loadModule(guestWasm), c)
				if err != nil {
					t.Fatal(err)
				}
				countCloses(e)
				es = append(es, e)
			}
			return es
		}
		ea, eb, en := gets(ca, nA), gets(cb, nB), gets(cn, nN)
		all := make([]*pooled, 0, len(ea)+len(eb)+len(en))
		all = append(all, ea...)
		all = append(all, eb...)
		all = append(all, en...)
		for _, e := range all {
			comp.put(e)
		}
		aEnt, bEnt, nEnt = append(aEnt, ea), append(bEnt, eb), append(nEnt, en)
		kA, kB, kN = append(kA, ea[0].key), append(kB, eb[0].key), append(kN, en[0].key)
		if kA[i] == kB[i] || kA[i] == kN[i] || kB[i] == kN[i] {
			t.Fatalf("Compiler %d setup: A's, B's and the unprofiled pool keys must differ (one key per profiler)", i)
		}
		// Every A entry is recorded under A's one key: an A entry pooled
		// under any other key fails here too.
		want := map[*pooled]string{}
		for _, e := range ea {
			want[e] = kA[i]
		}
		for _, e := range eb {
			want[e] = kB[i]
		}
		for _, e := range en {
			want[e] = kN[i]
		}
		assertPool(t, comp, want, "Compiler %d setup", i)
		pc, ok := profCacheOf(comp, b.id)
		if !ok {
			t.Fatal("setup: B has no cache entry on this Compiler")
		}
		bCache = append(bCache, pc)
	}
	// ">1 Compiler x pool hit": with both Compilers live and every entry
	// pooled, a get of the same key must return the entry just pooled — the
	// same object — and compile nothing.
	base := make([]int, len(comps))
	for i, comp := range comps {
		base[i] = comp.Compiles()
	}
	for i, comp := range comps {
		ca.Compiler, cb.Compiler = comp, comp
		if e, err := comp.getModule(loadModule(guestWasm), ca); err != nil {
			t.Fatal(err)
		} else if e != aEnt[i][nA-1] {
			t.Fatalf("Compiler %d: A's pool hit returned a runtime other than A's last pooled entry", i)
		} else {
			comp.put(e) // back at the tail: A's list is as it was
		}
		if e, err := comp.getModule(loadModule(guestWasm), cb); err != nil {
			t.Fatal(err)
		} else if e != bEnt[i][nB-1] {
			t.Fatalf("Compiler %d: B's pool hit returned a runtime other than B's last pooled entry", i)
		} else {
			comp.put(e) // back at the tail: B's list is as it was
		}
		if d := comp.Compiles() - base[i]; d != 0 {
			t.Fatalf("Compiler %d: %d compiles for two pool hits, want 0", i, d)
		}
	}
	for i, comp := range comps {
		if held, made := comp.profCacheStats(); held != 2 || made != 2 {
			t.Fatalf("Compiler %d before A.Stop: %d caches held (want 2: A's and B's), %d made (want 2)", i, held, made)
		}
		if _, ok := profCacheOf(comp, a.id); !ok {
			t.Fatalf("Compiler %d before A.Stop: A has no cache entry", i)
		}
		if pc, ok := profCacheOf(comp, b.id); !ok || pc != bCache[i] {
			t.Fatalf("Compiler %d before A.Stop: B's cache entry is not the object the setup made", i)
		}
	}
	// unprofGet is the unprofiled runs' gets after a Stop: nN gets in a row
	// must be pool hits on every kept unprofiled entry — those very objects,
	// each once, no compile — so each entry Stop kept is not only pooled but
	// findable under its key. The entries go back in their order.
	unprofGet := func(i int, comp *Compiler, when string) {
		t.Helper()
		cn.Compiler = comp
		before := comp.Compiles()
		var took []*pooled
		for j := 0; j < nN; j++ {
			e, err := comp.getModule(loadModule(guestWasm), cn)
			if err != nil {
				t.Fatal(err)
			}
			took = append(took, e)
		}
		if d := comp.Compiles() - before; d != 0 {
			t.Fatalf("Compiler %d after %s: %d unprofiled gets compiled %d times, want 0 (pool hits on the kept entries)", i, when, nN, d)
		}
		// get pops the tail, so the gets return the kept list reversed.
		for j, e := range took {
			if want := nEnt[i][nN-1-j]; e != want {
				t.Fatalf("Compiler %d after %s: unprofiled get %d of %d returned a runtime other than kept entry %d", i, when, j+1, nN, nN-j)
			}
		}
		for j := len(took) - 1; j >= 0; j-- {
			comp.put(took[j])
		}
	}
	// pinB and pinN are each Compiler's B and unprofiled entries under their
	// setup keys, for assertPool.
	pinN := func(i int, want map[*pooled]string) map[*pooled]string {
		for _, e := range nEnt[i] {
			want[e] = kN[i]
		}
		return want
	}
	pinB := func(i int) map[*pooled]string {
		want := map[*pooled]string{}
		for _, e := range bEnt[i] {
			want[e] = kB[i]
		}
		return pinN(i, want)
	}
	// A.Stop keeps B's and the unprofiled list on each Compiler: 4 lists.
	if s := stopAndCheck(t, a, comps, "A.Stop"); s != 2*len(comps) {
		t.Fatalf("A.Stop: %d pool lists survive, want %d (B's and the unprofiled on each Compiler)", s, 2*len(comps))
	}
	for i, comp := range comps {
		// The whole pool, by entry and key: B's and the unprofiled entries,
		// each under the key the setup made it for, and nothing else.
		assertPool(t, comp, pinB(i), "Compiler %d after A.Stop", i)
		for j, e := range aEnt[i] {
			if _, err := e.rt.CompileModule(bgCtx, guestWasm); err == nil {
				t.Fatalf("Compiler %d: A's pooled entry %d of %d was not Closed by A.Stop", i, j+1, nA)
			}
		}
		for _, e := range append(bEnt[i], nEnt[i]...) {
			if _, err := e.rt.CompileModule(bgCtx, guestWasm); err != nil {
				t.Fatalf("Compiler %d: a pooled runtime that is not A's was closed by A.Stop: %v", i, err)
			}
		}
		// Identity, not count (the round-3 delmax survivor deleted the
		// largest id — B's — and every count still came out right): A's id
		// gone, B's still held, and B's is the very object the setup made.
		if _, ok := profCacheOf(comp, a.id); ok {
			t.Fatalf("Compiler %d after A.Stop: A's cache entry is still held", i)
		}
		if pc, ok := profCacheOf(comp, b.id); !ok || pc != bCache[i] {
			t.Fatalf("Compiler %d after A.Stop: B's cache entry is gone or was replaced (want the object the setup made)", i)
		}
		unprofGet(i, comp, "A.Stop")
		// B reuses its own cache after A's Stop: hold B's pooled entries out
		// and compile again — a pool miss that must land on B's held cache.
		before := comp.Compiles()
		cb.Compiler = comp
		var hits []*pooled
		for j := 0; j < nB; j++ {
			e, err := comp.getModule(loadModule(guestWasm), cb) // pool hit: B's own pooled entries, tail first
			if err != nil {
				t.Fatal(err)
			}
			if e != bEnt[i][nB-1-j] {
				t.Fatalf("Compiler %d: B's pool hit %d of %d after A.Stop returned a runtime other than B's pooled entry %d", i, j+1, nB, nB-j)
			}
			hits = append(hits, e)
		}
		e2, err := comp.getModule(loadModule(guestWasm), cb) // pool miss: compiles on B's held cache
		if err != nil {
			t.Fatal(err)
		}
		countCloses(e2)
		if d := comp.Compiles() - before; d != 1 {
			t.Fatalf("Compiler %d: B's pool-miss get compiled %d times, want 1", i, d)
		}
		if held, made := comp.profCacheStats(); held != 1 || made != 2 {
			t.Fatalf("Compiler %d after B's reuse: %d caches held (want 1: B's), %d made (want 2: B reused its own)", i, held, made)
		}
		if pc2, ok := profCacheOf(comp, b.id); !ok || pc2 != bCache[i] {
			t.Fatalf("Compiler %d after B's reuse: B's cache entry is not the object the setup made", i)
		}
		comp.put(e2)
		for _, e := range hits {
			comp.put(e) // B's pool list is [e2, b1, b0]; all are B's to release
		}
		bEnt[i] = append(bEnt[i], e2)
		assertPool(t, comp, pinB(i), "Compiler %d after B's reuse", i)
	}
	// B.Stop keeps the unprofiled list on each Compiler.
	if s := stopAndCheck(t, b, comps, "B.Stop"); s != len(comps) {
		t.Fatalf("B.Stop: %d pool lists survive, want %d (the unprofiled on each Compiler)", s, len(comps))
	}
	for i, comp := range comps {
		// The whole pool: only the unprofiled entries, under their own key.
		assertPool(t, comp, pinN(i, map[*pooled]string{}), "Compiler %d after B.Stop", i)
		for j, e := range bEnt[i] {
			if _, err := e.rt.CompileModule(bgCtx, guestWasm); err == nil {
				t.Fatalf("Compiler %d: B's entry %d of %d was not Closed by B.Stop", i, j+1, len(bEnt[i]))
			}
		}
		for j, e := range nEnt[i] {
			if _, err := e.rt.CompileModule(bgCtx, guestWasm); err != nil {
				t.Fatalf("Compiler %d: unprofiled entry %d of %d was closed by a Stop: %v", i, j+1, nN, err)
			}
		}
		unprofGet(i, comp, "B.Stop")
		if _, ok := profCacheOf(comp, b.id); ok {
			t.Fatalf("Compiler %d after B.Stop: B's cache entry is still held", i)
		}
		if held, _ := comp.profCacheStats(); held != 0 {
			t.Fatalf("Compiler %d after B.Stop: %d per-profiler caches held, want 0", i, held)
		}
	}
}

// P1, state cell: retire while the profiler is live on the Compiler
// (UseCompileCacheDir swaps the process default this way). retire closes the
// pooled runtimes — the profiler's too — and resets profCaches, so the
// Compiler holds nothing of a live profiler either; the later Stop of that
// profiler finds nothing left to release.
func TestGuestProfRetireLive(t *testing.T) {
	comp, err := NewCompiler("")
	if err != nil {
		t.Fatal(err)
	}
	gp := NewGuestProf(200 * time.Microsecond)
	c := cfg(9, true, false)
	c.Compiler, c.Fast, c.GuestProf = comp, true, gp
	run(t, c) // registers gp on comp, makes its cache, pools its runtime
	if held, _ := comp.profCacheStats(); held != 1 {
		t.Fatalf("a live profiler's run left %d caches held, want 1", held)
	}
	if _, ok := profCacheOf(comp, gp.id); !ok {
		t.Fatal("a live profiler's run left no cache entry of its own")
	}
	comp.retire()
	if held, _ := comp.profCacheStats(); held != 0 {
		t.Fatalf("retire kept %d per-profiler caches of a live profiler", held)
	}
	if _, ok := profCacheOf(comp, gp.id); ok {
		t.Fatal("retire kept the live profiler's own cache entry")
	}
	if _, p, _ := poolSnapshot(comp); p != 0 {
		t.Fatalf("retire kept %d pooled runtimes of a live profiler", p)
	}
	if _, _, keys := poolSnapshot(comp); keys != 0 {
		t.Fatalf("retire kept %d pool keys of a live profiler", keys)
	}
	gp.Stop()
	if held, _ := comp.profCacheStats(); held != 0 {
		t.Fatalf("after the live profiler's Stop: %d caches held, want 0", held)
	}
	if _, ok := profCacheOf(comp, gp.id); ok {
		t.Fatal("after the live profiler's Stop: its own cache entry is still held")
	}
}

func TestCategory(t *testing.T) {
	for fn, want := range map[string]string{
		"runtime.gcDrain": "GC", "runtime.scanobject": "GC", "runtime.mallocgc": "alloc",
		"crypto/internal/fips140/sha256.blockGeneric": "hash/crypto", "hash/crc32.update": "hash/crypto",
		"encoding/json.(*encodeState).string": "encoding", "runtime.mapassign_fast64": "map/hash",
		"net/http.(*conn).serve": "net/io", "runtime.schedule": "scheduler/timers/sync", "main.main": "app (raft/kv)", "$1234": "other",
	} {
		if got := Category(fn); got != want {
			t.Errorf("Category(%q) = %q, want %q", fn, got, want)
		}
	}
}
