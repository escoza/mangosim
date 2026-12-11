package main

// MANGOSIM_J pins the number of (test, seed) jobs runTests holds in flight at
// once (execRun's o.jobs workers, exec_run.go). The hook holds each worker in
// its first job until J are in flight, so the peak is reached by construction
// and the test asserts it exactly, with no wall clock: a run that ignores
// MANGOSIM_J peaks at 1, one that starts too many workers peaks past J, and
// either fails here.

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// jobsCount is one TestExecJobsParallel's counter behind execJobsHook: it
// counts the jobs its runTests holds in flight, and holds the first wave in
// begin until target of them are, so peak lands on target whatever the guest
// runs cost in wall time.
type jobsCount struct {
	mu     sync.Mutex    // guards n, peak, done and stuck
	target int           // the peak the run must reach before the first wave is released (MANGOSIM_J)
	n      int           // jobs in flight now; begin and end keep it exact
	peak   int           // the most jobs in flight at once; 0 before the first begin
	opened chan struct{} // closed once, when n first reaches target; a begin before that waits on it
	done   bool          // the rendezvous has happened: later begins return at once; false until then
	stuck  bool          // the wait timed out before target jobs were in flight; false = the rendezvous worked
}

// begin counts one job taken. Before the first wave reaches target it holds
// the caller (a runTests worker) there, so no guest run starts before target
// jobs are in flight and the workers cannot over- or under-shoot the peak.
func (c *jobsCount) begin() {
	c.mu.Lock()
	c.n++
	if c.n > c.peak {
		c.peak = c.n
	}
	wait := !c.done && c.n < c.target
	if !c.done && c.n >= c.target {
		c.done = true
		close(c.opened)
	}
	c.mu.Unlock()
	if wait {
		select {
		case <-c.opened:
		case <-time.After(15 * time.Second): // never taken on a healthy run: the last begin closes opened first
			// Release every waiter at once: set done and close opened
			// (once) so later begins return at once and the subtest fails
			// on its own stuck message instead of waiting a full minute
			// per job and dying on go test's -timeout panic. done may
			// already be set if the rendezvous and the timer raced; then
			// the rendezvous won and this is not a stuck run.
			c.mu.Lock()
			if !c.done {
				c.done = true
				c.stuck = true
				close(c.opened)
			}
			c.mu.Unlock()
		}
	}
}

// end counts one job filed.
func (c *jobsCount) end() {
	c.mu.Lock()
	c.n--
	c.mu.Unlock()
}

// TestExecJobsParallel: runTests runs exactly MANGOSIM_J (test, seed) jobs at
// once — one for J=1 (no more than one worker) and J for J=2 and J=4 (no
// fewer). Every seed is still run: the report holds one record per (test,
// seed) of the flaky fixture's 3 tests.
func TestExecJobsParallel(t *testing.T) {
	for _, c := range []struct {
		j      int    // MANGOSIM_J, the peak of jobs in flight the run must reach
		seeds  string // MANGOSIM_SEEDS; the flaky fixture has 3 tests
		nseeds int    // seeds per test, for the report's record count below
	}{
		{1, "1:4", 4},
		{2, "1:6", 6},
		{4, "1:8", 8},
	} {
		t.Run(fmt.Sprintf("J=%d", c.j), func(t *testing.T) {
			wasm := buildTestWasm(t, flakyDir)
			cnt := &jobsCount{target: c.j, opened: make(chan struct{})}
			execJobsHook = func(begin bool) {
				if begin {
					cnt.begin()
				} else {
					cnt.end()
				}
			}
			defer func() { execJobsHook = nil }()
			rc, out, rep := runExec(t, flakyDir, wasm, map[string]string{
				"MANGOSIM_SEEDS": c.seeds,
				"MANGOSIM_J":     fmt.Sprint(c.j),
			})
			// runTests pre-sizes each Seeds slice (exec_run.go), so its
			// length says nothing about what the workers filed. Check the
			// records themselves: every expected seed lo..hi must be filed
			// exactly once, and a filed record carries its seed and class
			// (the zero execRecord has Seed 0 and Class "", and the
			// fixture's seeds start at 1). A worker that dropped or skipped
			// a job leaves a zero record and fails here, before the exit
			// code check can mask it.
			for i := range rep.Tests {
				filed := make(map[uint64]int, c.nseeds)
				for _, r := range rep.Tests[i].Seeds {
					if r.Class != "" {
						filed[r.Seed]++
					}
				}
				for s := uint64(1); s <= uint64(c.nseeds); s++ {
					if n := filed[s]; n != 1 {
						t.Fatalf("%s: seed %d filed %d times, want exactly once: a worker dropped or skipped its job", rep.Tests[i].Name, s, n)
					}
				}
			}
			if rc != 0 {
				t.Fatalf("exit %d, want 0 (every flaky test passes below seed %d)\n%s", rc, flakySeed, out)
			}
			cnt.mu.Lock()
			peak, stuck := cnt.peak, cnt.stuck
			cnt.mu.Unlock()
			if stuck {
				t.Errorf("the first wave never reached %d jobs in flight (peak %d): the run stopped, or fewer jobs existed than MANGOSIM_J", c.j, peak)
			}
			if peak != c.j {
				t.Errorf("peak jobs in flight %d, want %d (MANGOSIM_J=%d): the worker count ignores or caps the variable", peak, c.j, c.j)
			}
		})
	}
}
