package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

// The Config.Watchdog sampler. A run
// with it armed gets a child context of Config.Ctx, and one goroutine that
// every Watchdog/4 of wall time looks at which scheduler step is in flight.
// When the same step has run for Watchdog and the step's own OS thread got
// the CPU over that window, the guest is in a busy loop: the goroutine
// cancels the child context with a *WatchdogError, and wazero stops the
// guest exactly as it does for Config.Ctx. The step's thread is the node's
// guest goroutine (node.main, node.mainRestore: the guest's code and every
// host import handler run on it), which an armed run locks to its OS thread
// (node.bindThread); the sampler reads that thread's CPU clock (threadCPU),
// so CPU other goroutines of the process burn is never the step's.
// Host-side sections inside the step (a child-module compile and its lock
// wait, hostSection) are excluded from the window so host work is never
// judged as the guest's. A trip records the stuck step's node and entry
// virtual time together with its number, from the same consistent read that
// judged it (readStep), so a step the scheduler runs between the trip and
// the stop cannot rewrite the report. The goroutine never draws, writes the
// trace or
// touches Sim state other than through the step atomics, so a run that
// finishes has the same trace with and without it. time.Now and threadCPU
// here are wall and CPU readings for that verdict only, never inputs to the
// sim (R12).

// ErrWatchdogClock is why an armed Config.Watchdog is refused (Run,
// TakeSnapshot, ForkWith) or an armed run is stopped: the step's per-thread
// CPU clock cannot be read (not Linux, or clock_gettime failed). The guard
// is never silently off.
var ErrWatchdogClock = errors.New("host: Config.Watchdog: the per-thread CPU clock cannot be read")

// watchdogMinCPU is the share of the window's wall time the step's thread
// must have had as CPU for a stuck step to count as a busy loop. Below it
// the step did not run: the box is starved, or the step is blocked in the
// host (spike S2, PR1 body: a spinning guest alone measures 1.00, under 3x
// oversubscription of its cores 0.25-0.33).
const watchdogMinCPU = 0.5

// watchdogTailLines is how many trace lines WatchdogError.LastTrace keeps.
const watchdogTailLines = 32

// WatchdogError is the cause of a run Config.Watchdog stopped: one step ran
// for Wall without yielding control back to the scheduler while its own
// thread had the CPU. Run returns it wrapped together with ErrStopped
// (errors.As finds it). Node, Virt and Step are recorded when the sampler
// trips, from one consistent read of the step it judged, so they are always
// the stuck step's own; only LastTrace is filled when the run stops, and its
// bound is the line cap only, not a count of steps (see LastTrace).
type WatchdogError struct {
	Node      string        // trace name of the node whose step was stuck ("n0"), read at the trip
	Virt      time.Duration // virtual time when the stuck step was entered, read at the trip (not the stop time)
	Step      int           // Result.Steps numbering of the stuck step (1-based)
	CPUFrac   float64       // CPU of the step's thread / wall over the window that tripped
	Wall      time.Duration // wall time of the window that tripped (>= Config.Watchdog); starved windows before it are excluded, so this is not the step's total wall time
	LastTrace []byte        // the last watchdogTailLines trace lines at the stop, a copy; the bound is the cap only: the stuck step can yield inside the window between the sampler's readStep and its cancel (the CPU read, the verdict, any descheduling of the sampler), and until the scheduler observes the stop every done-check passes, so the tail may hold the lines of any number of later steps — of any node, the stuck node included, with event or branch lines interleaved — after the stuck step's own
}

func (e *WatchdogError) Error() string {
	return fmt.Sprintf("host: watchdog: no yield for %v on node %s at virtual %v (step %d), cpu/wall=%.2f",
		e.Wall.Round(time.Millisecond), e.Node, e.Virt, e.Step, e.CPUFrac)
}

// watchdog is one run's sampler state. The scheduler goroutine writes the
// step in flight (enter, leave) and the guest goroutine of that step pauses
// and resumes it (hostSection); the sampler goroutine reads the triple as
// one consistent value (readStep) and alone writes trip and the starved
// fields, which the scheduler reads only after exited is closed.
type watchdog struct {
	period time.Duration                          // Config.Watchdog, wall; > 0
	cpu    func(tid int32) (time.Duration, error) // per-thread CPU clock (threadCPU unless a test sets Config.watchdogCPU)
	cancel context.CancelCauseFunc                // cancels the run's child context
	step   atomic.Int64                           // Sim.steps of the step in flight; 0 = none (the scheduler holds control)
	node   atomic.Pointer[node]                   // node of the step in flight; nil before the first step
	virt   atomic.Int64                           // sim.now (virtual ns) when the step in flight was entered; 0 before the first step
	sim    *Sim                                   // the run sampled: enter reads its virtual clock; the scheduler goroutine only, the sampler never touches it
	stop   chan struct{}                          // closed by halt: the sampler returns
	exited chan struct{}                          // closed by the sampler when it has returned
	once   sync.Once                              // makes halt idempotent

	trip        *WatchdogError // the cause the sampler cancelled with; nil = it did not trip
	starvedFrac float64        // cpu/wall of the last starved window of the step in flight; 0 = none
	starvedWall time.Duration  // wall length of that window; 0 = none
}

// checkWatchdog validates Config.Watchdog (R22): it can stop a run only
// through Config.Ctx, so it needs a cancellable one.
func (cfg Config) checkWatchdog() error {
	if cfg.Watchdog < 0 {
		return fmt.Errorf("host: Config.Watchdog %v: want 0 (off) or a positive wall time", cfg.Watchdog)
	}
	if cfg.Watchdog == 0 {
		return nil
	}
	if !cfg.preempt() {
		return errors.New("host: Config.Watchdog needs a cancellable Config.Ctx (a deadline or a cancel func)")
	}
	if _, err := cfg.watchdogClock()(currentThread()); err != nil {
		return fmt.Errorf("%w: %v", ErrWatchdogClock, err)
	}
	return nil
}

// watchdogClock is the per-thread CPU clock an armed run reads.
func (cfg Config) watchdogClock() func(int32) (time.Duration, error) {
	if cfg.watchdogCPU != nil {
		return cfg.watchdogCPU
	}
	return threadCPU
}

// newWatchdog starts the sampler for period with per-thread CPU clock cpu
// (nil = threadCPU), sampling sim's run. cancel is what it calls with the
// cause on a trip or a failed clock read.
func newWatchdog(period time.Duration, cpu func(int32) (time.Duration, error), cancel context.CancelCauseFunc, sim *Sim) *watchdog {
	if cpu == nil {
		cpu = threadCPU
	}
	w := &watchdog{period: period, cpu: cpu, cancel: cancel, sim: sim, stop: make(chan struct{}), exited: make(chan struct{})}
	go w.run()
	return w
}

// armWatchdog makes s.ctx and s.done a child of Config.Ctx that the
// sampler can cancel, and starts the sampler. The returned func stops it
// and releases the child context; run defers it.
func (s *Sim) armWatchdog() func() {
	ctx, cancel := context.WithCancelCause(s.cfg.Ctx)
	s.ctx, s.done = ctx, ctx.Done()
	s.wch.wd = newWatchdog(s.cfg.Watchdog, s.cfg.watchdogCPU, cancel, s)
	w := s.wch.wd
	return func() {
		w.halt()
		cancel(nil)
	}
}

// bindThread locks the calling goroutine, n's guest goroutine (node.main,
// node.mainRestore), to its OS thread and records the thread id for the
// sampler; only an armed run calls it (an unarmed one keeps the plain
// goroutine handoff, which is faster). The returned func unlocks it; the
// guest goroutine defers it.
func (n *node) bindThread() func() {
	atomic.StoreInt32(&n.tid, lockThread())
	return runtime.UnlockOSThread
}

// enter records that step (s.steps, > 0) of n is about to run, at the sim's
// current virtual time. node and virt are published before step, and leave
// resets step to 0 before any later enter publishes its node and virt: that
// write order is what lets readStep pair them with one step (argument
// there). sim.now is read here on the scheduler goroutine, the only one that
// writes it; the sampler never reads it (that would be a racy read).
func (w *watchdog) enter(step int, n *node) {
	w.node.Store(n)
	w.virt.Store(w.sim.now)
	w.step.Store(int64(step))
}

// leave records that the scheduler has control again.
func (w *watchdog) leave() { w.step.Store(0) }

// readStep returns the (step, node, entry virtual time) of the step in
// flight as one consistent triple: either all three belong to the same step,
// or step is 0 (the scheduler holds control, or the read tore; the caller
// restarts its window, which can only delay a trip, never forge one).
//
// Why the re-check suffices: Go's atomic operations are sequentially
// consistent, i.e. totally ordered, and the only stores to these fields are
// enter's (node_k, virt_k, step_k) — node and virt are written by enter
// alone — leave's and hostSection's step 0, and resumeStep's step_k again.
// Suppose this loads step k,
// then node and virt, then step again and still sees k (k > 0). The second
// load's value k means no store to step after step_k precedes it in the
// total order, and every later enter's node and virt stores are preceded, in
// the writer's program order and so in the total order, by a step 0 store of
// the leave between the two enters — which that second load would have
// observed as 0. So the node and virt loads cannot see a later step's
// values; and they cannot see an earlier step's either, because step k is
// stored only after node k and virt k. The triple is step k's own.
//
// The node's name and tid it reads alongside are safe for the same reason:
// enter's node store publishes them (name is written once when the node is
// built, spawn, and never again), and tid is itself atomic.
func (w *watchdog) readStep() (st int64, n *node, virt int64) {
	st = w.step.Load()
	n = w.node.Load()
	virt = w.virt.Load()
	if st2 := w.step.Load(); st != 0 && st == st2 {
		return st, n, virt
	}
	return 0, nil, 0
}

// hostSection pauses the window for a host-side section inside the step in
// flight (a child-module compile and its lock wait, proc.go resolveExe): the
// host's work is never judged as the guest's. The returned func re-enters
// the step, so the sampler restarts its window when the section ends. Call
// it on the goroutine running the step (the guest's host call), between
// enter and leave.
func (w *watchdog) hostSection() func() {
	st, _, _ := w.readStep()
	if st == 0 {
		return func() {} // nothing in flight (or already paused): no window to restart
	}
	w.step.Store(0)
	return func() { w.resumeStep(st) }
}

// resumeStep re-publishes the step a hostSection paused, so the window that
// restarts when the host section ends still belongs to the same step, entered
// when it was (virt still holds the step's own entry time), not when the
// section ended. Only the step is stored, and that is sound, not an
// optimization of enter's triple store: hostSection and this run on the
// goroutine of the step in flight, between its enter and its leave, and for
// that whole span the scheduler goroutine is blocked inside the step, so
// nothing can have written node or virt — they are still the paused step's
// own, and the node-before-step order that makes readStep consistent is
// load-bearing in enter alone.
func (w *watchdog) resumeStep(st int64) {
	w.step.Store(st)
}

// halt stops the sampler and waits until it has returned.
func (w *watchdog) halt() {
	w.once.Do(func() { close(w.stop) })
	<-w.exited
}

// run is the sampler goroutine. A window belongs to one step on one bound
// thread: a new step, a host section, or a thread id that changes or is not
// recorded yet (0: the guest goroutine has not bound) starts it again.
func (w *watchdog) run() {
	defer close(w.exited)
	tick := time.NewTicker(max(w.period/4, time.Millisecond))
	defer tick.Stop()
	var cur int64       // the step the window belongs to; 0 = none
	var curTid int32    // the thread the window reads; 0 = none
	var since time.Time // wall start of the window
	var cpu0 time.Duration
	for {
		select {
		case <-w.stop:
			return
		case <-tick.C:
		}
		now := time.Now()
		st, n, virt := w.readStep()
		tid := int32(0)
		if n != nil {
			tid = atomic.LoadInt32(&n.tid)
		}
		if st == 0 || tid == 0 || st != cur || tid != curTid {
			cur, curTid, since = st, tid, now
			w.starvedFrac, w.starvedWall = 0, 0
			if st != 0 && tid != 0 {
				var err error
				if cpu0, err = w.cpu(tid); err != nil {
					w.clockFailed(tid, err)
					return
				}
			}
			continue
		}
		wall := now.Sub(since)
		if wall < w.period {
			continue
		}
		cpu, err := w.cpu(tid)
		if err != nil {
			w.clockFailed(tid, err)
			return
		}
		trip, starved := watchdogVerdict(true, cpu-cpu0, wall)
		frac := float64(cpu-cpu0) / float64(wall)
		switch {
		case trip:
			// The error is completed here, from this tick's consistent triple
			// of the step the window judged (st == cur, and step numbers are
			// never reused, so n and virt are that step's own): between the
			// readStep above and the cancel below (the CPU read, the verdict,
			// any descheduling of this goroutine) the stuck step can yield and
			// the scheduler then runs freely — every done-check passes until
			// it observes the stop — so any number of later steps, each
			// re-publishing node and virt, can land. Completing the report
			// later, from stop-time state, would name whichever step ran last
			// instead of the stuck one.
			name := ""
			if n != nil {
				name = n.name
			}
			w.trip = &WatchdogError{Node: name, Virt: time.Duration(virt), Step: int(st), CPUFrac: frac, Wall: wall}
			w.cancel(w.trip)
			return
		case starved:
			// The step's thread did not run: start a new window and keep waiting.
			w.starvedFrac, w.starvedWall = frac, wall
			since, cpu0 = now, cpu
		}
	}
}

// clockFailed stops the run: an armed guard whose clock cannot be read is
// never silently off (ErrWatchdogClock).
func (w *watchdog) clockFailed(tid int32, err error) {
	w.cancel(fmt.Errorf("%w: thread %d: %v", ErrWatchdogClock, tid, err))
}

// watchdogVerdict is the busy-loop rule for one full window: the same step
// was in flight for its whole wall time (same), and the step's thread had
// cpu of CPU time in it. trip: a busy loop. starved: the thread did not run
// (a starved box, or the step blocked in the host), so the window says
// nothing about a loop. A clock read that fails never reaches here
// (clockFailed).
func watchdogVerdict(same bool, cpu, wall time.Duration) (trip, starved bool) {
	if !same || wall <= 0 {
		return false, false
	}
	if float64(cpu)/float64(wall) >= watchdogMinCPU {
		return true, false
	}
	return false, true
}

// stopWatchdog stops the sampler once the loop has returned. If it tripped,
// the report's node, virtual time and step number were already recorded at
// the trip, from the sampler's consistent read of the step it judged, so a
// step the scheduler ran after the cancel cannot rewrite them; only the
// trace tail is filled here, on the scheduler goroutine after the sampler
// has exited, so nothing reads the trace concurrently. The tail's bound is
// the line cap only (WatchdogError.LastTrace): it holds the lines of every
// step the scheduler ran until it observed the stop — any node, the stuck
// node included, and event or branch lines — capped at watchdogTailLines.
// It returns the note a stopped run's error gets when the sampler last saw
// the step in flight starved (its thread had under watchdogMinCPU); ""
// otherwise or when off.
func (s *Sim) stopWatchdog() string {
	w := s.wch.wd
	if w == nil {
		return ""
	}
	w.halt()
	if e := w.trip; e != nil {
		e.LastTrace = watchdogTail(s.trace.Bytes(), watchdogTailLines)
		return ""
	}
	if w.starvedWall > 0 {
		return fmt.Sprintf(" (step starved: thread cpu/wall=%.2f over the last %v; a starved box or a step blocked in the host)", w.starvedFrac, w.starvedWall.Round(time.Millisecond))
	}
	return ""
}

// watchdogTail is a copy of the last k lines of trace (all of it if it has
// fewer; nil for k <= 0).
func watchdogTail(trace []byte, k int) []byte {
	if k <= 0 {
		return nil
	}
	i := len(trace)
	if i > 0 && trace[i-1] == '\n' {
		i--
	}
	for n := 0; n < k; n++ {
		j := bytes.LastIndexByte(trace[:i], '\n')
		if j < 0 {
			return bytes.Clone(trace)
		}
		i = j
	}
	return bytes.Clone(trace[i+1:])
}
