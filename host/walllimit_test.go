package host

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"
)

// yieldForever is a run of the yieldlong guest that never finishes in a
// test's lifetime: it yields every slice (a 1 ms virtual sleep), so the
// scheduler keeps taking steps, and its virtual stop is 1000 h away.
func yieldForever(comp *Compiler, fast bool, limit time.Duration) Config {
	return Config{
		RunSpec: RunSpec{
			Seed:   1,
			Nodes:  1,
			StopAt: 1000 * time.Hour,
			Net:    DefaultNet(),
			Args:   func(int) []string { return []string{"-rounds", "0", "-work", "200"} },
		},
		Harness: Harness{
			Fast:      fast,
			Compiler:  comp,
			WallLimit: limit,
		},
	}
}

// runGuarded is Run with a wall guard of the test's own: Config.WallLimit is
// the bound under test, so the guard cannot be a Config.Ctx (that would
// compile the guest stoppable and test another path). A run that outlives
// the guard fails the test; its goroutine is left behind.
func runGuarded(t *testing.T, wasm []byte, c Config, guard time.Duration) (*Result, time.Duration, error) {
	t.Helper()
	type res struct {
		r   *Result // the run's result; nil when the run was stopped
		err error   // the run's error; nil when it finished
	}
	ch := make(chan res, 1)
	t0 := time.Now()
	go func() {
		r, err := Run(wasm, c)
		ch <- res{r, err}
	}()
	select {
	case x := <-ch:
		return x.r, time.Since(t0), x.err
	case <-time.After(guard):
		t.Fatalf("run still going after %v with WallLimit %v: the wall limit did not stop it", guard, c.WallLimit)
		return nil, 0, nil
	}
}

// A guest that yields forever is stopped by Config.WallLimit at a step
// boundary, on the fast (pooled) and the reference path: no Result, an error
// wrapping ErrStopped and ErrWallLimit (not a context error: no Ctx is set,
// so nothing was compiled stoppable), not before the limit, and the stopped
// runtime does not go back to the pool.
func TestWallLimitStopsYieldingGuest(t *testing.T) {
	comp := privateCompiler(t)
	wasm := yieldlongGuest(t)
	const limit = 300 * time.Millisecond
	for _, fast := range []bool{true, false} {
		warm := yieldForever(comp, fast, 0)
		warm.Args = func(int) []string { return []string{"-rounds", "5"} }
		if _, err := Run(wasm, warm); err != nil {
			t.Fatal(err)
		}
		c := yieldForever(comp, fast, limit)
		if c.preempt() {
			t.Fatal("WallLimit made the config preempting (Ctx path)")
		}
		pooled := poolLen(wasm, c)
		r, took, err := runGuarded(t, wasm, c, time.Minute)
		if r != nil || !errors.Is(err, ErrStopped) || !errors.Is(err, ErrWallLimit) {
			t.Fatalf("fast=%v: want no result and ErrStopped+ErrWallLimit, got result=%v err=%v", fast, r != nil, err)
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			t.Fatalf("fast=%v: a WallLimit stop wraps a context error: %v", fast, err)
		}
		if took < limit {
			t.Fatalf("fast=%v: stopped after %v, before the %v limit", fast, took, limit)
		}
		if fast {
			if pooled < 1 {
				t.Fatalf("the warm run left %d idle runtimes, want at least 1", pooled)
			}
			if n := poolLen(wasm, c); n != pooled-1 {
				t.Fatalf("stopped runtime went back to the pool: %d idle before the run, %d after (want %d)", pooled, n, pooled-1)
			}
		}
		t.Logf("fast=%v: stopped after %v: %v", fast, took.Round(time.Millisecond), err)
	}
}

// A run that finishes has the same trace bytes with WallLimit 0 (off) and
// 1h (armed, never reached), on both paths and with faults on: the limit is
// outside the trace (H1, R3).
func TestWallLimitTraceUnchanged(t *testing.T) {
	for _, fast := range []bool{true, false} {
		for _, seed := range []uint64{42, 43} {
			off := cfg(seed, false, true)
			off.Fast = fast
			on := off
			on.WallLimit = time.Hour
			a, b := run(t, off), run(t, on)
			if !bytes.Equal(a.Trace, b.Trace) {
				t.Fatalf("fast=%v seed=%d: trace differs with WallLimit 1h (%s vs %s)", fast, seed, a.TraceHash, b.TraceHash)
			}
			if a.Steps < 100 {
				t.Fatalf("fast=%v seed=%d: only %d steps: the run is too small to compare", fast, seed, a.Steps)
			}
		}
	}
	comp := privateCompiler(t)
	wasm := yieldlongGuest(t)
	off := yieldForever(comp, true, 0)
	off.StopAt = time.Minute
	off.Args = func(int) []string { return []string{"-rounds", "200"} }
	on := off
	on.WallLimit = time.Hour
	a, err := Run(wasm, off)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Run(wasm, on)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a.Trace, b.Trace) {
		t.Fatalf("yieldlong: trace differs with WallLimit 1h (%s vs %s)", a.TraceHash, b.TraceHash)
	}
}

// Branch, snapshot and fork runs carry Config.WallLimit like a plain run
// (Sim.loop checks the deadline before the branch capture and before any
// forked step): a wall stop during the snapshot prefix fails TakeSnapshot
// with the wall-limit error — no truncated snapshot is returned — and a
// forked run past the limit is stopped, never finished. The limit is 1ms,
// armed before the first step (the deadline spans the compile), so the stop
// is deterministic, not a race with the capture point.
func TestWallLimitStopsBranchSnapshotFork(t *testing.T) {
	comp := privateCompiler(t)
	wasm := yieldlongGuest(t)
	base := yieldForever(comp, true, time.Hour)
	base.Branch = &Branch{At: 500 * time.Millisecond, Keep: true}
	sn, err := TakeSnapshot(wasm, base)
	if err != nil {
		t.Fatalf("control snapshot: %v", err)
	}
	stopped := base
	stopped.WallLimit = time.Millisecond
	if _, err := TakeSnapshot(wasm, stopped); !errors.Is(err, ErrStopped) || !errors.Is(err, ErrWallLimit) {
		t.Fatalf("snapshot past the wall limit: err %v, want ErrStopped+ErrWallLimit (the snapshot is refused, not truncated)", err)
	}
	if _, err := sn.ForkWith(0, nil, func(c *Config) { c.WallLimit = time.Millisecond }); !errors.Is(err, ErrStopped) || !errors.Is(err, ErrWallLimit) {
		t.Fatalf("fork past the wall limit: err %v, want ErrStopped+ErrWallLimit", err)
	}
}
