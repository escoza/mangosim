package host

import (
	"context"
	"time"
)

// Harness is Config's machinery half: bounds, observation and engine speed; nothing here, except the bench-only WallClockLeak, changes the trace of a run that finishes.
type Harness struct {
	// WallClockLeak makes clock_time_get add real elapsed time. It breaks
	// determinism and exists only so the CPU benchmark can time itself.
	WallClockLeak bool
	// Interpreter uses wazero's interpreter instead of its compiler.
	Interpreter bool
	// Prof, if set, accumulates wall time per category (see prof.go).
	Prof *Prof
	// Fast instantiates a rewritten module without data segments and copies
	// a cached initial memory image instead (wasmrw.go). Same guest code,
	// same traces; about 6x cheaper instantiation.
	Fast bool
	// GuestProf, if set, samples guest wasm call stacks (guestprof.go). It
	// slows the guest several times; use it for shares, not speeds.
	GuestProf *GuestProf
	// Wakes, if set, accumulates poll_oneoff and wakeup statistics
	// (wakes.go). Observation only: traces are unchanged.
	Wakes *WakeStats
	// Ctx, if set and cancellable (a deadline or a cancel func), bounds the
	// run in wall time. The guest is compiled with wazero's termination
	// checks (WithCloseOnContextDone: every wasm loop header calls into Go),
	// so when Ctx is done even a guest that spins without ever yielding is
	// stopped. The run is then abandoned: Run returns an error wrapping
	// ErrStopped and Ctx.Err(), no Result, and the runtime is discarded
	// instead of going back to the pool. Ctx never changes the trace of a
	// run that finishes, only whether it finishes. The checks make the guest
	// slower, so leave Ctx nil when nothing needs to be stopped; a guest
	// that loops on host calls is bounded by WallLimit with WallLimitCalls,
	// which compiles no checks.
	Ctx context.Context
	// WallLimit is the wall time after which the run is stopped at the
	// next scheduler step boundary: Run then returns an error wrapping
	// ErrStopped and ErrWallLimit, no Result. It compiles no termination
	// checks (unlike Ctx), so it costs one clock read per step, and a guest
	// that spins without yielding is not bounded by it (use Ctx, Watchdog,
	// or WallLimitCalls when the spin makes host calls).
	// 0 (the default) is off and changes nothing; it never changes the
	// trace of a run that finishes.
	WallLimit time.Duration
	// WallLimitCalls makes WallLimit be read at the entry of every host
	// call as well (wrapProf, prof.go): past the limit a guest looping on
	// non-blocking host calls, which never reaches a step boundary, is
	// unwound at its next call the way a killed node is, and the run stops
	// with WallLimit's error. It reads the wall clock only: no draw, no
	// trace line, no virtual time, so it never changes the trace of a run
	// that finishes. Needs WallLimit > 0 and no cancellable Ctx: Run,
	// TakeSnapshot and a fork refuse the rest before any side effect.
	// false (the default) is off and costs one bool test per host call.
	WallLimitCalls bool
	// Watchdog is the wall time one scheduler step (a guest running without
	// yielding control back to the scheduler; a non-blocking host call does
	// not end a step, a blocking one does) may take before the run is
	// stopped as a busy loop (watchdog.go): Run then returns an error
	// wrapping ErrStopped and a *WatchdogError, no Result. A step only trips
	// it while its own OS thread got at least watchdogMinCPU of the window's
	// wall time as CPU: armed, each node's guest goroutine (which runs the
	// guest and every host import handler) is locked to its thread, and the
	// sampler reads that thread's CPU clock. So a step blocked in the host,
	// or one the box does not schedule, keeps waiting and Ctx stays the
	// bound, whatever other goroutines of the process (another run, the GC)
	// burn meanwhile. Host-side sections inside the step (a child-module
	// compile and its lock wait, watchdog.go hostSection) are excluded from
	// the window, so host work is never judged as the guest's. 0 (the
	// default) is off and changes nothing: no goroutine, no context, no
	// thread lock. It never draws, writes the trace or moves virtual time,
	// so it changes no trace of a run that finishes. Needs a cancellable Ctx
	// and a readable per-thread CPU clock (Linux; else ErrWatchdogClock);
	// must be >= 0.
	Watchdog time.Duration
	// watchdogCPU is the per-thread CPU clock the watchdog reads (thread id
	// in, CPU time so far out); nil = threadCPU. In-package tests set it so
	// a verdict does not depend on box load.
	watchdogCPU func(tid int32) (time.Duration, error)
	// Compiler holds the compile cache and the pool of ready runtimes the
	// run uses (compiler.go). Nil (the default) uses DefaultCompiler(), the
	// process-wide one, and changes nothing; it never changes a trace.
	Compiler *Compiler
	// DiskTap, when non-nil, is shown a node's disk right after each power
	// loss, at each complete line of its stdout or stderr (fd 1 and 2 share
	// the output buffer), and every node's disk at the end of the run
	// (DiskTap). Nil (the default) is off and changes nothing: one nil check
	// per power loss and per output line. A tap changes no trace either: the
	// host draws nothing, traces nothing and reads no clock for it, and a
	// tap may only read the disk (disk.FS.Walk).
	// It does not go with a branched run (Config.Branch), which Run,
	// TakeSnapshot and a fork's adjust all refuse.
	DiskTap DiskTap
	// leakHook, when non-nil, intercepts mangosim.leak_settle and
	// mangosim.leak_report for in-package host tests (wasi.go). Nil (the
	// default) uses the no-op stubs.
	leakHook *leakTestHook
}
