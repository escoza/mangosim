package host

// Targeted bug hunt on the Config.Watchdog sampler (PR #563), one test per
// suspicion class from the hunt brief. The finding test below failed on
// origin/main and is now the regression test for the fix (the trip is
// recorded at trip time); the rest guard their class.

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"
)

// huntNoSampler fails when a watchdog sampler goroutine is still running:
// after Run returned, every armed run must have halted its sampler.
func huntNoSampler(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		buf := make([]byte, 1<<20)
		buf = buf[:runtime.Stack(buf, true)]
		if !bytes.Contains(buf, []byte("host.(*watchdog).run")) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("a watchdog sampler goroutine is still running after Run returned")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// huntSpinCfg is spinCfg with per-node args and a private compiler warmed on
// the fast path. It takes the deadline d, not a context: the warm-up below
// (the spin guest's once-per-process build plus its compile in warmSpin) runs
// before wallCtx starts the deadline, so the deadline is never spent building
// or compiling — the guest is compiled before the minute starts, as
// preempt_test.go states for its own runs.
func huntSpinCfg(t *testing.T, d time.Duration, args func(int) []string) Config {
	t.Helper()
	comp := privateCompiler(t)
	warmSpin(t, comp, true)
	return Config{
		RunSpec: RunSpec{
			Seed:   1,
			Nodes:  2,
			StopAt: 10 * time.Second,
			Net:    DefaultNet(),
			Args:   args,
		},
		Harness: Harness{
			Fast:     true,
			Ctx:      wallCtx(t, d),
			Compiler: comp,
		},
	}
}

// FINDING (classes 1d, 3, 5), now the regression test for the fix: a trip
// must be recorded from the sampler's own read of the stuck step — its node,
// entry virtual time and number together — not completed from Sim state at
// stop time. Reachable when the sampler's cancel lands in the window between
// loop's done-check (sim.go:1236-1244, the default branch passes just before
// the channel closes) and the next step's enter (sim.go:1264-1266): the
// stuck step yields at the trip boundary, the scheduler steps another node,
// whose enter re-publishes node and virt and whose trace lines land, and
// only then does the loop observe the closed channel. On origin/main the
// report named that later step's node, virtual time and lines under the
// stuck step's number (stop-time completion, watchdog.go:269-273 then).
func TestHuntTripNamesStuckStepNode(t *testing.T) {
	// The stuck step is entered at virtual 500ms; the clock never advances
	// inside it (the scheduler goroutine is blocked in step's yield, sim.go:
	// 1318-1341), so 500ms is both its entry time and the pre-fix stop-time
	// reading had no later step run.
	s := &Sim{now: int64(500 * time.Millisecond)}
	var tripped error
	w := newWatchdog(20*time.Millisecond, cpuAt(1), func(e error) { tripped = e }, s)
	s.wch.wd = w
	w.enter(5, &node{name: "n0.0", tid: 11}) // step 5 of n0.0 sticks
	select {
	case <-w.exited:
	case <-time.After(10 * time.Second):
		t.Fatal("a stuck step did not trip in 10s")
	}
	if w.trip == nil || w.trip.Step != 5 || tripped != error(w.trip) {
		t.Fatalf("want a trip on step 5 cancelled with it, got %+v / %v", w.trip, tripped)
	}
	if w.trip.Node != "n0.0" {
		t.Fatalf("the trip names node %q on step 5: the node must be the stuck step's n0.0, read at the trip, not a later step's", w.trip.Node)
	}
	if w.trip.Virt != 500*time.Millisecond {
		t.Fatalf("the trip's Virt is %v: want the stuck step's entry virtual time 500ms, not a later step's", w.trip.Virt)
	}
	// What the scheduler does when the cancel races its loop: it passed the
	// done-check before the channel closed and keeps running steps — of any
	// node, the stuck node included (sim.go:1264-1266 calls step, whose
	// wd.enter re-publishes node and virt), whose lines land in the trace.
	// This test enters one such later step;
	// TestWatchdogTripTailHoldsEveryLaterStep drives several through the
	// real sampler.
	s.now = int64(750 * time.Millisecond)
	w.enter(6, &node{name: "n1.0", tid: 12})
	s.trace.WriteString("0.000000500 n0.0 spawn\n0.000000500 n0.0 poll 10ms\n0.000000750 n1.0 spawn\n0.000000750 n1.0 poll 1ms\n")
	// The completion stopWatchdog performs when the run returns.
	if note := s.stopWatchdog(); note != "" {
		t.Fatalf("a trip must not add the starved note, got %q", note)
	}
	// The later step must not have rewritten any trip-time field.
	if e := w.trip; e.Node != "n0.0" || e.Step != 5 || e.Virt != 500*time.Millisecond {
		t.Fatalf("the later step rewrote the trip report: %+v", *e)
	}
	// The tail is the trace at the stop: it may hold the stuck step's lines
	// plus the lines of any later steps the scheduler ran before it observed
	// the stop (WatchdogError.LastTrace: the bound is the line cap), and
	// nothing else.
	for _, ln := range strings.Split(strings.TrimSuffix(string(w.trip.LastTrace), "\n"), "\n") {
		if !strings.Contains(ln, "n0.0 ") && !strings.Contains(ln, "n1.0 ") {
			t.Fatalf("tail line %q is neither the stuck step's nor the one later step's:\n%s", ln, w.trip.LastTrace)
		}
	}
}

// Class 2c: a spin on a restarted incarnation of a node must still trip
// (the respawned goroutine binds its own thread, sim.go:1409) and name the
// restarted incarnation.
func TestHuntSpinAfterRestartTrips(t *testing.T) {
	skipNoThreadClock(t)
	c := huntSpinCfg(t, 30*time.Second, func(id int) []string {
		if id == 0 {
			return []string{"-at", "never"}
		}
		return []string{"-at", "100ms"}
	})
	c.Watchdog, c.watchdogCPU = 700*time.Millisecond, cpuAt(1)
	c.Kills = []Kill{{Node: 1, At: 50 * time.Millisecond, RestartAt: 60 * time.Millisecond}}
	_, err := Run(spinGuest(t), c)
	var wd *WatchdogError
	if !errors.As(err, &wd) {
		t.Fatalf("want a watchdog trip on the restarted node, got %v", err)
	}
	if wd.Node != "n1.1" {
		t.Fatalf("trip node %q, want the restarted incarnation n1.1", wd.Node)
	}
	huntNoSampler(t)
}

// Class 2c: a spin in a fork restored from a snapshot (mainRestore guests,
// snapshot.go:230-232) must still trip: a restore that skipped bindThread
// would leave tid 0 and the sampler would never judge the step
// (watchdog.go:263, watchdog.run's tid check).
func TestHuntSpinAfterForkTrips(t *testing.T) {
	skipNoThreadClock(t)
	base := huntSpinCfg(t, time.Minute, func(int) []string { return []string{"-at", "100ms"} })
	base.Branch = &Branch{At: 50 * time.Millisecond, Keep: true} // capture before the spin at 100ms
	sn, err := TakeSnapshot(spinGuest(t), base)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	_, err = sn.ForkWith(0, nil, func(nc *Config) {
		nc.Watchdog, nc.watchdogCPU = 500*time.Millisecond, cpuAt(1)
	})
	var wd *WatchdogError
	if !errors.As(err, &wd) {
		t.Fatalf("want a watchdog trip in the fork, got %v", err)
	}
	if !strings.HasPrefix(wd.Node, "n") || wd.Step < 1 {
		t.Fatalf("bad trip report %+v", *wd)
	}
	t.Logf("fork trip: %v", err)
	huntNoSampler(t)
}

// Class 1a/2b: three nodes interleaving compute slices that each yield
// (a host call that blocks) run far longer than Watchdog in total wall
// time, and no single step reaches it: the run must finish normally. This
// is the multi-node false-trip probe (single node is
// TestWatchdogLongYieldingGuest) and it also pins that a spin alternating
// between nodes is not judged: only one step counts.
func TestHuntYieldLongManyNodesNoTrip(t *testing.T) {
	skipNoThreadClock(t)
	for _, arm := range []struct {
		name string        // the row, named in messages
		wd   time.Duration // Config.Watchdog, wall
		work string        // the guest's -work: loop iterations per slice
	}{{"100ms default slices", 100 * time.Millisecond, "20000"}, {"1s bigger slices", time.Second, "200000"}} {
		c := Config{
			RunSpec: RunSpec{
				Seed:   1,
				Nodes:  3,
				StopAt: time.Minute,
				Net:    DefaultNet(),
				Args:   func(int) []string { return []string{"-rounds", "1000", "-work", arm.work} },
			},
			Harness: Harness{
				Fast:     true,
				Compiler: privateCompiler(t),
				Watchdog: arm.wd,
			},
		}
		c.Ctx = warmCtx(t, yieldlongGuest(t), c, time.Minute)
		t0 := time.Now()
		r, err := Run(yieldlongGuest(t), c)
		el := time.Since(t0)
		if err != nil || r == nil {
			t.Fatalf("%s: want a finished run, got %v (result %v)", arm.name, err, r != nil)
		}
		f, _ := finalsFor(t, r, 3)
		if !strings.HasPrefix(f[0], "ok") {
			t.Fatalf("%s: want a finished run ending ok, got n0 FINAL %q", arm.name, f[0])
		}
		if el < 2*arm.wd {
			t.Fatalf("%s: vacuous: the guest ran %v, want over 2x Watchdog (%v)", arm.name, el, arm.wd)
		}
		t.Logf("%s: %d steps in %v with Watchdog %v", arm.name, r.Steps, el.Round(time.Millisecond), arm.wd)
	}
}

// Class 4 (H1/R2): with the watchdog armed (sampling every 1ms, starved
// fake clock so it can never trip), a run that finishes keeps the trace it
// has without it, over seeds with fault plans (kills, partitions) and with
// a branch re-seed.
func TestHuntSameHashFaultsAndBranch(t *testing.T) {
	for _, tc := range []struct {
		name   string // the row
		branch bool   // the run keeps a branch point at 300ms virtual; false = none
	}{
		{"faults", false},
		{"faults+branch", true},
	} {
		for seed := uint64(1); seed <= 6; seed++ {
			c := cfg(seed, false, true)
			c.Fast = true
			c.Ctx = warmCtx(t, guestWasm, c, time.Minute)
			if tc.branch {
				c.Branch = &Branch{At: 300 * time.Millisecond, Keep: true}
			}
			off := run(t, c).TraceHash
			c.Watchdog, c.watchdogCPU = time.Millisecond, cpuAt(0.01)
			c.Ctx = warmCtx(t, guestWasm, c, time.Minute)
			on := run(t, c).TraceHash
			if off != on {
				t.Errorf("%s seed %d: armed TraceHash %s != unarmed %s", tc.name, seed, on, off)
			}
		}
	}
}

// Class 3: two armed runs in a row (the pooled runtime is reused between
// them), a user cancel before any window can fill, and a cancel inside the
// verdict window (the trip and the user cancel race): each returns an
// error naming its cause, and no sampler goroutine survives any of them.
func TestHuntRunTwiceAndUserCancel(t *testing.T) {
	skipNoThreadClock(t)
	comp := privateCompiler(t)
	wasm := spinGuest(t)
	warmSpin(t, comp, true)
	// (a) two armed finishing runs; the second must not see the first's
	// sampler state and both must leave none behind.
	var hashes []string
	for i := 0; i < 2; i++ {
		c := spinCfg("never", wallCtx(t, time.Minute))
		c.Compiler, c.Watchdog = comp, time.Second
		r, err := Run(wasm, c)
		if err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		hashes = append(hashes, r.TraceHash)
		huntNoSampler(t)
	}
	if hashes[0] != hashes[1] {
		t.Errorf("two armed runs of one config: hashes %s != %s", hashes[0], hashes[1])
	}
	// (b) a user cancel before the window can fill (cancel at 300ms, the
	// trip needs 800ms of one step): the cause is the user's cancel.
	ctx, cancel := context.WithCancel(context.Background())
	c := spinCfg("start", ctx)
	c.Compiler, c.Watchdog, c.watchdogCPU = comp, 800*time.Millisecond, cpuAt(1)
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	_, err := Run(wasm, c)
	var wd *WatchdogError
	if !errors.Is(err, ErrStopped) || !errors.Is(err, context.Canceled) || errors.As(err, &wd) {
		t.Fatalf("cancel before the window: want ErrStopped+Canceled and no trip, got %v", err)
	}
	huntNoSampler(t)
	// (c) a cancel inside the verdict window: either cause is possible, the
	// sampler must be gone either way.
	ctx2, cancel2 := context.WithCancel(context.Background())
	c2 := spinCfg("start", ctx2)
	c2.Compiler, c2.Watchdog, c2.watchdogCPU = comp, 300*time.Millisecond, cpuAt(1)
	go func() { time.Sleep(350 * time.Millisecond); cancel2() }()
	_, err = Run(wasm, c2)
	if !errors.Is(err, ErrStopped) {
		t.Fatalf("cancel in the window: want ErrStopped, got %v", err)
	}
	if errors.As(err, &wd) {
		t.Logf("cancel in the window: the trip won the race: %v", err)
	} else {
		t.Logf("cancel in the window: the user cancel won: %v", err)
	}
	huntNoSampler(t)
}

// Class 3: the run finishes while the sampler is mid-sample (its clock
// read is slow). Run must still return the finished result (halt waits for
// the read to end), not hang or leak.
func TestHuntFinishWhileSamplerMidRead(t *testing.T) {
	slow := func(tid int32) (time.Duration, error) {
		time.Sleep(120 * time.Millisecond)
		return cpuAt(1)(tid)
	}
	c := Config{
		RunSpec: RunSpec{
			Seed:   1,
			Nodes:  1,
			StopAt: time.Minute,
			Net:    DefaultNet(),
		},
		Harness: Harness{
			Fast:        true,
			Compiler:    privateCompiler(t),
			Watchdog:    100 * time.Millisecond,
			watchdogCPU: slow,
		},
	}
	c.Ctx = warmCtx(t, yieldlongGuest(t), c, time.Minute)
	t0 := time.Now()
	r, err := Run(yieldlongGuest(t), c)
	if err != nil || r == nil {
		t.Fatalf("want a finished run despite the slow sampler clock, got %v (result %v)", err, r != nil)
	}
	f, _ := finalsFor(t, r, 1)
	if !strings.HasPrefix(f[0], "ok") {
		t.Fatalf("want a finished run ending ok, got n0 FINAL %q", f[0])
	}
	if el := time.Since(t0); el > 30*time.Second {
		t.Errorf("Run took %v with a 120ms clock read", el)
	}
	huntNoSampler(t)
}

// Class 5: with one spinning node among several, the trip names that node
// (not another node's step), at the virtual time the spin started, with a
// bounded trace tail that mentions the node. Run this under -race too.
func TestHuntTripRightNodeAndTail(t *testing.T) {
	skipNoThreadClock(t)
	c := huntSpinCfg(t, 30*time.Second, func(id int) []string {
		if id == 0 {
			return []string{"-at", "never"} // sleeps 50ms virtual, prints, exits
		}
		return []string{"-at", "start"} // spins in its first step
	})
	c.Watchdog, c.watchdogCPU = 700*time.Millisecond, cpuAt(1)
	_, err := Run(spinGuest(t), c)
	var wd *WatchdogError
	if !errors.Is(err, ErrStopped) || !errors.As(err, &wd) {
		t.Fatalf("want ErrStopped and a *WatchdogError, got %v", err)
	}
	if wd.Node != "n1.0" {
		t.Fatalf("trip names node %q, want the spinning node n1.0 (node 0 finishes)", wd.Node)
	}
	if wd.Virt >= time.Second || wd.Step < 1 {
		t.Fatalf("bad trip report %+v", *wd)
	}
	if n := bytes.Count(wd.LastTrace, []byte("\n")); n < 1 || n > watchdogTailLines {
		t.Fatalf("LastTrace has %d lines, want 1-%d:\n%s", n, watchdogTailLines, wd.LastTrace)
	}
	if !bytes.Contains(wd.LastTrace, []byte(wd.Node+" ")) {
		t.Fatalf("LastTrace does not mention the stuck node %s:\n%s", wd.Node, wd.LastTrace)
	}
	t.Logf("%v", err)
	huntNoSampler(t)
}

// Class 1c: a watchdog interval shorter than the 1ms sample-period floor
// (the ticker clamps to 1ms, watchdog.go:182) still trips a stuck step in
// about one tick, not never.
func TestHuntTinyPeriodStillTrips(t *testing.T) {
	w := newWatchdog(100*time.Microsecond, cpuAt(1), func(error) {}, &Sim{})
	w.enter(3, &node{name: "n0.0", tid: 1})
	select {
	case <-w.exited:
	case <-time.After(5 * time.Second):
		t.Fatal("a 100µs period (under the 1ms ticker clamp) never tripped a stuck step")
	}
	w.halt()
	if w.trip == nil || w.trip.Step != 3 {
		t.Fatalf("want a trip on step 3, got %+v", w.trip)
	}
}

// Class 3 (goroutine leak): a batch of armed runs of every kind (finish,
// cancel, trip, snapshot forks) returns the process to its goroutine count.
func TestHuntNoGoroutineLeakBatch(t *testing.T) {
	skipNoThreadClock(t)
	before := runtime.NumGoroutine()
	comp := privateCompiler(t)
	wasm := spinGuest(t)
	warmSpin(t, comp, true)
	// a finishing run and a tripping run
	fin := spinCfg("never", wallCtx(t, time.Minute))
	fin.Compiler, fin.Watchdog = comp, time.Second
	if _, err := Run(wasm, fin); err != nil {
		t.Fatal(err)
	}
	trip := spinCfg("start", wallCtx(t, 30*time.Second))
	trip.Compiler, trip.Watchdog, trip.watchdogCPU = comp, time.Second, cpuAt(1)
	if _, err := Run(wasm, trip); !errors.Is(err, ErrStopped) {
		t.Fatal(err)
	}
	// two forks of one snapshot, the second after the first armed one
	base := cfg(2, false, true)
	base.Fast = true
	base.Ctx = warmCtx(t, guestWasm, base, time.Minute)
	base.Branch = &Branch{At: 300 * time.Millisecond, Keep: true}
	sn, err := TakeSnapshot(guestWasm, base)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sn.ForkWith(0, nil, func(nc *Config) { nc.Watchdog = 0 }); err != nil {
		t.Fatal(err)
	}
	if _, err := sn.ForkWith(0, nil, func(nc *Config) {
		nc.Watchdog, nc.watchdogCPU = 50*time.Millisecond, cpuAt(0.01)
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for runtime.NumGoroutine() > before {
		if time.Now().After(deadline) {
			buf := make([]byte, 1<<20)
			buf = buf[:runtime.Stack(buf, true)]
			t.Fatalf("goroutines %d -> %d after the batch; extra:\n%.2048s", before, runtime.NumGoroutine(), buf)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
