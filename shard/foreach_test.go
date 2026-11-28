package shard

import (
	"fmt"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// record collects, under mu, the seeds fn saw, in call order, and the
// largest number of fn calls that overlapped.
type record struct {
	mu    sync.Mutex
	seeds []uint64
	in    int // fn calls inside right now; 0 once every worker returned
	maxIn int // largest in reached; 1 or more means two workers overlapped
}

// fn is the fn handed to ForEachSeed: it records the seed, waits a moment so
// the other workers can enter fn too, and counts itself out.
func (r *record) fn(seed uint64) bool {
	r.mu.Lock()
	r.seeds = append(r.seeds, seed)
	r.in++
	if r.in > r.maxIn {
		r.maxIn = r.in
	}
	r.mu.Unlock()
	time.Sleep(time.Millisecond)
	r.mu.Lock()
	r.in--
	r.mu.Unlock()
	return true
}

// ForEachSeed runs every seed of the range exactly once (7 seeds, 3 jobs),
// never more than jobs at a time, and returns only after the last one.
func TestForEachSeed(t *testing.T) {
	rec := &record{}
	ForEachSeed(3, SeedRange{First: 1, Last: 7}, rec.fn)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	got := append([]uint64(nil), rec.seeds...)
	slices.Sort(got)
	want := []uint64{1, 2, 3, 4, 5, 6, 7}
	if !slices.Equal(got, want) {
		t.Fatalf("seeds run = %v, want %v (each exactly once)", got, want)
	}
	if len(rec.seeds) != len(want) {
		t.Fatalf("%d fn calls over %d seeds, want one call per seed", len(rec.seeds), len(want))
	}
	if rec.maxIn < 1 || rec.maxIn > 3 {
		t.Fatalf("max concurrent fn calls = %d, want between 1 and jobs=3", rec.maxIn)
	}
	if rec.in != 0 {
		t.Fatalf("%d fn calls still inside after ForEachSeed returned, want 0 (it waits for every worker)", rec.in)
	}
}

// jobs below 1 means one worker: every seed runs, in increasing order, one
// at a time.
func TestForEachSeedJobsBelowOne(t *testing.T) {
	rec := &record{}
	ForEachSeed(0, SeedRange{First: 2, Last: 4}, rec.fn)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if want := []uint64{2, 3, 4}; !slices.Equal(rec.seeds, want) {
		t.Fatalf("seeds run = %v, want %v in order (one worker hands them out increasing)", rec.seeds, want)
	}
	if rec.maxIn != 1 {
		t.Fatalf("max concurrent fn calls = %d, want 1 (jobs below 1 is one worker)", rec.maxIn)
	}
}

// An inverted (empty) range runs nothing, whatever jobs is.
func TestForEachSeedEmptyRange(t *testing.T) {
	rec := &record{}
	ForEachSeed(4, SeedRange{First: 5, Last: 4}, rec.fn)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.seeds) != 0 || rec.maxIn != 0 {
		t.Fatalf("%d seeds run on an inverted range, want 0", len(rec.seeds))
	}
}

// fn returning false stops the hand-out: with one worker over 1..10, a false
// at seed 3 ends the sweep there and no seed above 3 runs.
func TestForEachSeedStop(t *testing.T) {
	var mu sync.Mutex
	var got []uint64
	ForEachSeed(1, SeedRange{First: 1, Last: 10}, func(seed uint64) bool {
		mu.Lock()
		got = append(got, seed)
		mu.Unlock()
		return seed < 3
	})
	mu.Lock()
	defer mu.Unlock()
	if want := []uint64{1, 2, 3}; !slices.Equal(got, want) {
		t.Fatalf("seeds run = %v, want %v (false at 3 stops the hand-out)", got, want)
	}
}

// A range ending at MaxUint64 terminates: the counter wraps past it to
// values below First, and the workers stop instead of handing out seed 0.
func TestForEachSeedLastMaxUint64(t *testing.T) {
	var mu sync.Mutex
	var got []uint64
	ForEachSeed(2, SeedRange{First: math.MaxUint64 - 2, Last: math.MaxUint64}, func(seed uint64) bool {
		if seed < math.MaxUint64-2 {
			t.Errorf("seed %d handed out below First (the counter wrapped past MaxUint64 and the guard did not stop it)", seed)
			return false
		}
		mu.Lock()
		got = append(got, seed)
		mu.Unlock()
		return true
	})
	mu.Lock()
	defer mu.Unlock()
	slices.Sort(got)
	want := []uint64{math.MaxUint64 - 2, math.MaxUint64 - 1, math.MaxUint64}
	if !slices.Equal(got, want) {
		t.Fatalf("seeds run = %v, want %v (the last seed is MaxUint64, then the workers stop)", got, want)
	}
}

// call is one fn invocation: its hand-out ordinal, its seed and the channel
// the test answers on. Every fn call blocks until the test replies, so the
// test alone decides the moment each fn returns.
type call struct {
	k     int64 // hand-out ordinal, 1-based
	seed  uint64
	reply chan bool
}

// hand is one recorded hand-out: the call ordinal, the seed and whether it
// happened after the chosen fn call had already returned false.
type hand struct {
	k          int64
	seed       uint64
	afterFalse bool
}

// TestForEachSeedStopsAllWorkers pins the contract's cross-worker half: when
// one fn call returns false, no worker takes another seed. The test holds
// every worker inside fn while the chosen call returns false (so no hand-out
// can race that moment), then releases the other workers with true: each
// must see the shared stop flag before taking another seed, so exactly the
// first jobs hand-outs exist and none afterwards. jobs=3 and jobs=8, both
// far from exhausting the range.
func TestForEachSeedStopsAllWorkers(t *testing.T) {
	for _, jobs := range []int{3, 8} {
		t.Run(fmt.Sprintf("jobs=%d", jobs), func(t *testing.T) {
			const last = 64
			var mu sync.Mutex
			var hands []hand
			var calls atomic.Int64   // hand-out ordinal, 1-based
			var falseAt atomic.Int64 // the ordinal live when the chosen fn returned false; 0 = not yet
			falseReturned := make(chan struct{})
			in := make(chan call)
			fn := func(seed uint64) bool {
				c := call{k: calls.Add(1), seed: seed, reply: make(chan bool)}
				mu.Lock()
				hands = append(hands, hand{k: c.k, seed: seed, afterFalse: falseAt.Load() != 0})
				mu.Unlock()
				in <- c
				v := <-c.reply
				if !v && falseAt.CompareAndSwap(0, c.k) {
					close(falseReturned) // the moment of the false, before the return ForEachSeed acts on
				}
				return v
			}
			go func() {
				// Phase 1: every worker takes its first seed and blocks in fn.
				first := make([]call, 0, jobs)
				for i := 0; i < jobs; i++ {
					first = append(first, <-in)
				}
				// The chosen call returns false while every other worker is
				// still inside fn (no reply sent to them yet), so nothing can
				// be handed out while the false takes effect.
				chosen := first[jobs-1]
				chosen.reply <- false
				<-falseReturned
				// Release the others with true: with the contract honoured
				// each checks the stop flag and exits without another hand-out.
				for _, c := range first[:jobs-1] {
					c.reply <- true
				}
				// A worker that ignored the false hands out another seed and
				// blocks here; the test answers false and it exits, so the
				// run still finishes and the violation is recorded.
				for c := range in {
					c.reply <- false
				}
			}()
			ForEachSeed(jobs, SeedRange{First: 1, Last: last}, fn)
			close(in) // every worker has returned; end the drain above

			mu.Lock()
			defer mu.Unlock()
			var after []hand
			for _, h := range hands {
				if h.afterFalse {
					after = append(after, h)
				}
			}
			if len(after) != 0 {
				t.Fatalf("%d seed(s) handed out after fn returned false at call %d: %v; the shared stop flag must end every worker's next hand-out", len(after), falseAt.Load(), after)
			}
			if len(hands) != jobs {
				t.Fatalf("%d hand-outs, want exactly the first %d (one per worker, none after the false)", len(hands), jobs)
			}
			got := make([]uint64, 0, jobs)
			for _, h := range hands {
				got = append(got, h.seed)
			}
			slices.Sort(got)
			want := make([]uint64, jobs)
			for i := range want {
				want[i] = uint64(i + 1)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("first hand-outs = %v, want %v (jobs workers take the first jobs seeds)", got, want)
			}
			if falseAt.Load() == 0 {
				t.Fatalf("fn never returned false")
			}
		})
	}
}

// TestForEachSeedStopFirstPattern is raftsim's -stop-first shape at jobs > 1,
// through the helper raftsim uses (ForEachSeed): the caller keeps its own
// stop flag, sets it on the bad seed and returns !stop.Load() from every fn
// call. Every fn call parks until the test releases it, so the first jobs
// calls (seeds 1..jobs, one per worker) are all inside fn when seed 1 stores
// the flag; the park-unpark rendezvous happens after that store, so every
// fn call returns false and the sweep stops at exactly jobs seeds of last —
// early, not at the range end.
func TestForEachSeedStopFirstPattern(t *testing.T) {
	const jobs = 4
	const last = 200
	var stop atomic.Bool
	var mu sync.Mutex
	var ran []uint64
	in := make(chan struct{})  // one send per fn call: the call parks here
	out := make(chan struct{}) // the test's release for one parked call
	go func() {
		// Hold every worker inside fn (the first jobs calls), then release
		// them all: seed 1's store has happened (it parks after storing).
		for i := 0; i < jobs; i++ {
			<-in
		}
		for i := 0; i < jobs; i++ {
			out <- struct{}{}
		}
		// A worker whose fn returned true would take another seed and park
		// here; released again, its fn still returns false, so the run ends
		// and the over-run is visible in ran.
		for range in {
			out <- struct{}{}
		}
	}()
	ForEachSeed(jobs, SeedRange{First: 1, Last: last}, func(seed uint64) bool {
		mu.Lock()
		ran = append(ran, seed)
		mu.Unlock()
		if seed == 1 {
			stop.Store(true) // the bad seed: raftsim's kindBad under -stop-first
		}
		in <- struct{}{}
		<-out
		return !stop.Load()
	})
	close(in) // every worker has returned; end the release loop
	mu.Lock()
	defer mu.Unlock()
	slices.Sort(ran)
	want := []uint64{1, 2, 3, 4}
	if !slices.Equal(ran, want) {
		t.Fatalf("seeds run = %v, want %v (the sweep stops at the first jobs seeds, not the %d-seed range)", ran, want, last)
	}
}
