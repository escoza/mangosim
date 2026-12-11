package host

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// Tests of the watchdog's clock: the step's own OS thread (node.bindThread,
// threadCPU), not the process (review 1216 B1).

// boundGoroutine starts a goroutine bound like a node's guest goroutine
// (bindThread) that runs work (given the node) until stop is closed, and
// returns the node whose tid it recorded.
func boundGoroutine(t *testing.T, name string, work func(n *node, stop <-chan struct{})) *node {
	t.Helper()
	n := &node{name: name}
	stop, bound := make(chan struct{}), make(chan struct{})
	go func() {
		defer n.bindThread()()
		close(bound)
		work(n, stop)
	}()
	<-bound
	t.Cleanup(func() { close(stop) })
	return n
}

// spinUntil burns CPU until stop is closed.
func spinUntil(_ *node, stop <-chan struct{}) {
	for x := 0; ; x++ {
		if x%1024 == 0 {
			select {
			case <-stop:
				return
			default:
			}
		}
	}
}

// A step blocked in the host (its bound goroutine parked) while another
// goroutine of the process burns CPU never trips: the sampler reads the
// step's thread clock, which does not advance, and judges each window
// starved. The positive control is the same sampler on a bound goroutine
// that spins itself, which trips. With the process clock the first case
// tripped at cpu/wall=1.00 (review 1216 B1, probe P5). Real clocks: the
// no-trip half does not depend on load (a parked thread uses no CPU); the
// control gets 10 s.
func TestWatchdogBlockedStepOtherCPU(t *testing.T) {
	skipNoThreadClock(t)
	blocked := boundGoroutine(t, "n0.0", func(_ *node, stop <-chan struct{}) { <-stop })
	burnStop := make(chan struct{})
	defer close(burnStop)
	go spinUntil(nil, burnStop) // another goroutine of the process burns CPU
	var trips atomic.Int32
	w := newWatchdog(100*time.Millisecond, nil, func(error) { trips.Add(1) }, &Sim{})
	w.enter(1, blocked)
	time.Sleep(800 * time.Millisecond) // about 7 full windows
	w.halt()
	if w.trip != nil || trips.Load() != 0 {
		t.Fatalf("a blocked step tripped while another goroutine burned CPU: %v", w.trip)
	}
	if w.starvedWall == 0 {
		t.Fatal("vacuous: the sampler never judged a window of the blocked step")
	}
	spinning := boundGoroutine(t, "n1.0", spinUntil)
	w = newWatchdog(100*time.Millisecond, nil, func(error) { trips.Add(1) }, &Sim{})
	w.enter(2, spinning)
	select {
	case <-w.exited:
	case <-time.After(10 * time.Second):
		w.halt()
		t.Fatal("control: a step spinning on its own thread did not trip in 10s")
	}
	if w.trip == nil || w.trip.Step != 2 || w.trip.CPUFrac < watchdogMinCPU {
		t.Fatalf("control: want a trip on step 2, got %+v", w.trip)
	}
}

// The sampler reads the clock of the node whose step is in flight, not of
// an earlier one: n0's thread burns (fake clock 1.0), n1's does not (0); a
// short step of n0 and then a long one of n1 does not trip, and a long one
// of n0 trips with its step number.
func TestWatchdogReadsStepNodeClock(t *testing.T) {
	hot, cold := &node{name: "n0.0", tid: 101}, &node{name: "n1.0", tid: 102}
	t0 := time.Now()
	clock := func(tid int32) (time.Duration, error) {
		if tid == hot.tid {
			return time.Since(t0), nil
		}
		return 0, nil
	}
	var tripped atomic.Bool // set by the sampler's cancel; w.trip is read only after exited
	w := newWatchdog(80*time.Millisecond, clock, func(error) { tripped.Store(true) }, &Sim{})
	w.enter(1, hot)
	time.Sleep(40 * time.Millisecond) // under a window
	w.leave()
	w.enter(2, cold)
	time.Sleep(600 * time.Millisecond)
	if tripped.Load() {
		w.halt()
		t.Fatalf("tripped on the cold node's step with the hot node's clock: %+v", w.trip)
	}
	w.leave()
	w.enter(3, hot)
	select {
	case <-w.exited:
	case <-time.After(10 * time.Second):
		w.halt()
		t.Fatal("the hot node's step did not trip in 10s")
	}
	if w.trip == nil || w.trip.Step != 3 {
		t.Fatalf("want a trip on step 3, got %+v", w.trip)
	}
}

// A step whose guest goroutine has not recorded its thread yet (tid 0) is
// not judged: no clock is read for it and it never trips; once the tid is
// there, it does.
func TestWatchdogUnboundStepNotJudged(t *testing.T) {
	var reads atomic.Int32
	full := cpuAt(1)
	clock := func(tid int32) (time.Duration, error) {
		if tid == 0 {
			reads.Add(1)
		}
		return full(tid)
	}
	n := &node{name: "n0.0"}
	var tripped atomic.Bool // set by the sampler's cancel; w.trip is read only after exited
	w := newWatchdog(40*time.Millisecond, clock, func(error) { tripped.Store(true) }, &Sim{})
	w.enter(1, n)
	time.Sleep(400 * time.Millisecond)
	if tripped.Load() || reads.Load() != 0 {
		w.halt()
		t.Fatalf("judged a step with no thread: trip %v, %d reads of tid 0", w.trip, reads.Load())
	}
	atomic.StoreInt32(&n.tid, 7)
	select {
	case <-w.exited:
	case <-time.After(10 * time.Second):
		w.halt()
		t.Fatal("the bound step did not trip in 10s")
	}
	// The window starts when the thread is known: its CPU share is the
	// clock's (1.0), not the clock's total since before the bind.
	if w.trip == nil || w.trip.CPUFrac > 1.5 {
		t.Fatalf("want a trip on a fresh window at cpu/wall ~1, got %+v", w.trip)
	}
}

// A host section pauses the window and its end re-enters the step: a step
// whose thread burns CPU never trips inside the section, and trips after it
// with its own step number.
func TestWatchdogHostSectionPausesWindow(t *testing.T) {
	n := &node{name: "n0.0", tid: 1}
	var tripped atomic.Bool // set by the sampler's cancel; w.trip is read only after exited
	w := newWatchdog(40*time.Millisecond, cpuAt(1), func(error) { tripped.Store(true) }, &Sim{})
	w.enter(4, n)
	end := w.hostSection()
	time.Sleep(400 * time.Millisecond) // 10 windows inside the section
	if tripped.Load() {
		w.halt()
		t.Fatalf("tripped inside a host section: %+v", w.trip)
	}
	end()
	select {
	case <-w.exited:
	case <-time.After(10 * time.Second):
		w.halt()
		t.Fatal("the step did not trip after its host section ended")
	}
	if w.trip == nil || w.trip.Step != 4 {
		t.Fatalf("want a trip on step 4 after the section, got %+v", w.trip)
	}
}

// bindThread keeps the guest goroutine on one OS thread: across many
// handoffs with a goroutine that is itself locked to another thread, the
// bound goroutine's thread id never changes and is the one recorded.
func TestWatchdogBindThreadPins(t *testing.T) {
	skipNoThreadClock(t)
	ping, pong := make(chan struct{}), make(chan struct{})
	moved := make(chan int32, 1)
	n := boundGoroutine(t, "n0.0", func(n *node, stop <-chan struct{}) {
		rec := atomic.LoadInt32(&n.tid)
		for i := 0; i < 500; i++ {
			<-ping
			if tid := currentThread(); tid != rec {
				select {
				case moved <- tid:
				default:
				}
			}
			pong <- struct{}{}
		}
		<-stop
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		lockThread() // the sender holds a thread of its own
		for i := 0; i < 500; i++ {
			ping <- struct{}{}
			<-pong
		}
	}()
	<-done
	select {
	case tid := <-moved:
		t.Fatalf("the bound goroutine ran on thread %d, recorded %d", tid, atomic.LoadInt32(&n.tid))
	default:
	}
	if atomic.LoadInt32(&n.tid) == 0 {
		t.Fatal("no thread id recorded")
	}
}

// Off, no node goroutine is locked to a thread (the unarmed run keeps the
// plain handoff); armed, every guest goroutine is. Read on the snapshot's
// copy of the nodes, which keeps the source run's tid.
func TestWatchdogThreadLockOnlyArmed(t *testing.T) {
	skipNoThreadClock(t)
	for _, arm := range []bool{false, true} {
		c := cfg(2, false, true)
		c.Fast = true
		c.Ctx = warmCtx(t, guestWasm, c, time.Minute)
		c.Branch = &Branch{At: 300 * time.Millisecond, Keep: true}
		if arm {
			c.Watchdog, c.watchdogCPU = time.Minute, cpuAt(0.01)
		}
		sn, err := TakeSnapshot(guestWasm, c)
		if err != nil {
			t.Fatalf("armed=%v: %v", arm, err)
		}
		blocked := 0
		for name, n := range sn.sim.byName {
			if n.state != stBlocked {
				continue
			}
			blocked++
			if bound := n.tid != 0; bound != arm {
				t.Fatalf("armed=%v: node %s thread bound = %v (tid %d)", arm, name, bound, n.tid)
			}
		}
		if blocked == 0 {
			t.Fatalf("armed=%v: vacuous: no blocked node in the snapshot", arm)
		}
	}
}

// A fork's nodes start with no thread: restoreGuests clears the source
// run's tid, so the sampler never reads a thread the fork does not own
// before mainRestore binds its own.
func TestWatchdogForkClearsThread(t *testing.T) {
	s := &Sim{byName: map[string]*node{"n0.0": {name: "n0.0", tid: 77, state: stDead}}}
	s.cfg.Branch = &Branch{Keep: true}
	s.restoreGuests(&Snapshot{})
	if tid := s.byName["n0.0"].tid; tid != 0 {
		t.Fatalf("fork node kept the source run's thread %d", tid)
	}
}

// A fork binds its restored guests' threads only when it is armed
// (mainRestore, as node.main for a fresh run): from an armed or an unarmed
// snapshot, an unarmed fork leaves every restored node unbound and an armed
// one binds each. The armed fork is the control that the tid is observable
// after the run (bindThread never clears it).
func TestWatchdogForkLockOnlyArmed(t *testing.T) {
	skipNoThreadClock(t)
	for _, snapArm := range []bool{false, true} {
		for _, forkArm := range []bool{false, true} {
			c := cfg(2, false, true)
			c.Fast = true
			c.Ctx = warmCtx(t, guestWasm, c, time.Minute)
			c.Branch = &Branch{At: 300 * time.Millisecond, Keep: true}
			if snapArm {
				c.Watchdog, c.watchdogCPU = time.Minute, cpuAt(0.01) // starved: never trips
			}
			sn, err := TakeSnapshot(guestWasm, c)
			if err != nil {
				t.Fatalf("snapshot armed=%v: %v", snapArm, err)
			}
			fc, err := sn.forkSim(0, nil, func(nc *Config) {
				nc.Watchdog, nc.watchdogCPU = 0, nil
				if forkArm {
					nc.Watchdog, nc.watchdogCPU = time.Minute, cpuAt(0.01)
				}
			})
			if err != nil {
				t.Fatalf("snapshot armed=%v, fork armed=%v: %v", snapArm, forkArm, err)
			}
			if r, err := fc.run(loadModule(sn.wasm), sn); err != nil || r == nil {
				t.Fatalf("snapshot armed=%v, fork armed=%v: %v (result %v)", snapArm, forkArm, err, r != nil)
			}
			restored := 0
			for name := range sn.guests {
				n := fc.byName[name]
				if n == nil {
					t.Fatalf("fork has no node %s", name)
				}
				restored++
				if bound := atomic.LoadInt32(&n.tid) != 0; bound != forkArm {
					t.Fatalf("snapshot armed=%v, fork armed=%v: restored node %s thread bound = %v", snapArm, forkArm, name, bound)
				}
			}
			if restored == 0 {
				t.Fatalf("snapshot armed=%v: vacuous: no restored guest", snapArm)
			}
		}
	}
}

// An armed fork binds its restored guests too (mainRestore): a fork, armed
// through adjust, of a spin guest snapshotted while it sleeps trips once the
// restored guest spins. Unbound, its step would never be judged and only
// Config.Ctx would stop it.
func TestWatchdogArmedForkTrips(t *testing.T) {
	skipNoThreadClock(t)
	comp := privateCompiler(t)
	warmSpin(t, comp, true)
	c := spinCfg("100ms", wallCtx(t, 30*time.Second))
	c.Compiler = comp
	c.Branch = &Branch{At: 50 * time.Millisecond, Keep: true}
	sn, err := TakeSnapshot(spinGuest(t), c)
	if err != nil {
		t.Fatal(err)
	}
	_, err = sn.ForkWith(0, nil, func(nc *Config) { nc.Watchdog, nc.watchdogCPU = time.Second, cpuAt(1) })
	var wd *WatchdogError
	if !errors.As(err, &wd) || wd.Virt != 100*time.Millisecond {
		t.Fatalf("want the armed fork stopped by the watchdog at virtual 100ms, got %v", err)
	}
}

// A per-thread CPU clock that cannot be read refuses the armed run before
// it starts (Run, TakeSnapshot, ForkWith), with ErrWatchdogClock and not as
// a stop; one that fails mid-run stops the run with it. Never silently off.
// The refusals at the start read the injected clock alone (checkWatchdog,
// before a thread is bound), so they hold on every OS; the mid-run half
// needs the thread id only Linux records (skipNoThreadClock).
func TestWatchdogClockFailureRefused(t *testing.T) {
	t.Run("start", clockRefusedAtStart)
	t.Run("mid-run", clockFailsMidRun)
}

// clockRefusedAtStart: Run, TakeSnapshot and ForkWith refuse an armed config whose clock cannot be read, before any side effect.
func clockRefusedAtStart(t *testing.T) {
	// Build the spin guest before the minute below is taken, as warmSpin
	// does, so a test first in the process does not spend its deadline on
	// the build.
	wasm := spinGuest(t)
	broken := func(int32) (time.Duration, error) { return 0, syscall.EINVAL }
	c := spinCfg("start", wallCtx(t, time.Minute))
	c.Watchdog, c.watchdogCPU = time.Second, broken
	if _, err := Run(wasm, c); !errors.Is(err, ErrWatchdogClock) || errors.Is(err, ErrStopped) {
		t.Fatalf("Run: want a refusal with ErrWatchdogClock, got %v", err)
	}
	sc := cfg(2, false, true)
	sc.Fast = true
	sc.Ctx = warmCtx(t, guestWasm, sc, time.Minute)
	sc.Branch = &Branch{At: 300 * time.Millisecond, Keep: true}
	armed := sc
	armed.Watchdog, armed.watchdogCPU = time.Second, broken
	if _, err := TakeSnapshot(guestWasm, armed); !errors.Is(err, ErrWatchdogClock) {
		t.Fatalf("TakeSnapshot: want ErrWatchdogClock, got %v", err)
	}
	sn, err := TakeSnapshot(guestWasm, sc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sn.ForkWith(0, nil, func(nc *Config) { nc.Watchdog, nc.watchdogCPU = time.Second, broken }); !errors.Is(err, ErrWatchdogClock) || errors.Is(err, ErrStopped) {
		t.Fatalf("ForkWith: want a refusal with ErrWatchdogClock, got %v", err)
	}
}

// clockFailsMidRun: a clock that reads at the run's checks and fails at the
// sampler stops the run with ErrWatchdogClock, naming the thread.
func clockFailsMidRun(t *testing.T) {
	skipNoThreadClock(t)
	c := spinCfg("start", nil) // Ctx is set below, once the compile is behind
	c.Watchdog = time.Second
	var started atomic.Bool // set at the first spawn, after the run's checks
	c.Args = func(int) []string { started.Store(true); return []string{"-at", "start"} }
	c.watchdogCPU = func(tid int32) (time.Duration, error) {
		if started.Load() {
			return 0, syscall.EINVAL // the sampler's reads fail; the checks' probe did not
		}
		return 0, nil
	}
	c.Compiler = privateCompiler(t)
	// The spin guest's compile is not spent from this run's minute (review
	// 1240): warm it on c's Compiler, then start the deadline.
	warmSpin(t, c.Compiler, c.Fast)
	c.Ctx = wallCtx(t, time.Minute)
	_, err := Run(spinGuest(t), c)
	if !errors.Is(err, ErrStopped) || !errors.Is(err, ErrWatchdogClock) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("mid-run clock failure: want a stop with ErrWatchdogClock, got %v", err)
	}
	if !strings.Contains(err.Error(), "thread ") {
		t.Fatalf("mid-run clock failure does not name the thread: %v", err)
	}
}
