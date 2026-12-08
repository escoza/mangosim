package main

// The worker's end of the control pipe (exec speed PR 4b). mangosim exec runs as two
// processes: P, the one go test -exec started (exec_super.go), and W, its
// worker: P re-invokes its own command line with MANGOSIM_EXEC_WORKER naming a
// FIFO. W's runs carry no Ctx, so the guest is compiled without wazero's loop
// checks and is bounded by host.Config.WallLimit read at every host call
// (WallLimitCalls). A guest that makes no host call is bounded by P alone:
// around each host.RunModule W writes B <id> <timeout_ns> <test> and after it
// E <id>, and P kills W at B + timeout + grace and runs the package again with
// the checks compiled. W never decides a verdict.

import (
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"go.escoza.com/mangosim/host"
)

// execWorkerDialWait is how long W waits for P to open the FIFO for reading
// before it exits 2. P opens it just before it starts W, so the wait is
// microseconds; a FIFO nobody reads (the variable set by hand) ends here
// instead of hanging the run.
const execWorkerDialWait = 30 * time.Second

// execWorkerPipe is W's end of the control pipe: the one thing that makes a
// plan's runs unchecked (execPlan.sup, config). nil on the checked path.
type execWorkerPipe struct {
	f      *os.File   // the FIFO, open for writing; set by dialExecWorker (a pipe that only builds configs needs none)
	mu     sync.Mutex // held over each record's one write(2): records come from o.jobs goroutines and reach P whole, in id order
	next   int64      // the id the next B record takes; ids start at 1 and grow by one, which P checks
	stderr io.Writer  // where a write error is said before the process exits 2
}

// dialExecWorker opens for writing the control pipe path names, and fails
// closed: it must be a FIFO (a user who set MANGOSIM_EXEC_WORKER by hand must
// not make the worker write records into a file of theirs), and P must open it
// for reading within wait (a FIFO nobody reads hangs an open for writing, so
// that open runs in a goroutine and the wait ends it). The error names the
// variable; the caller exits 2 before any run.
func dialExecWorker(path string, wait time.Duration, stderr io.Writer) (*execWorkerPipe, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("%s=%q: %w", execWorkerEnv, path, err)
	}
	if fi.Mode()&os.ModeNamedPipe == 0 {
		return nil, fmt.Errorf("%s=%q is not a FIFO: the supervisor makes it, nobody should set the variable", execWorkerEnv, path)
	}
	opened, failed := make(chan *os.File, 1), make(chan error, 1)
	go func() {
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			failed <- err
			return
		}
		opened <- f
	}()
	var f *os.File
	select {
	case f = <-opened:
	case err := <-failed:
		return nil, fmt.Errorf("%s=%q: %w", execWorkerEnv, path, err)
	case <-time.After(wait):
		return nil, fmt.Errorf("%s=%q: no supervisor opened it for reading within %v; unset the variable", execWorkerEnv, path, wait)
	}
	return &execWorkerPipe{f: f, next: 1, stderr: stderr}, nil
}

// begin writes B <id> <timeout_ns> <test> for a run about to start and
// returns its id: P kills W when no E with that id follows within timeout
// plus its grace. test is the run's label for P's stderr line (a test's
// display name, or what listing run it is).
func (w *execWorkerPipe) begin(timeout time.Duration, test string) int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	id := w.next
	w.next++
	w.write(fmt.Sprintf("B %d %d %s\n", id, timeout.Nanoseconds(), test))
	return id
}

// end writes E <id>, the run's end on every return of host.RunModule (runT
// defers it, so an error or a panic unwinds through it too).
func (w *execWorkerPipe) end(id int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.write(fmt.Sprintf("E %d\n", id))
}

// write is the one record write. Any error ends the process with exit 2: a
// worker P cannot hear is a worker nobody supervises, and an unchecked spinner
// in it would never stop.
func (w *execWorkerPipe) write(rec string) {
	if _, err := w.f.WriteString(rec); err != nil {
		fmt.Fprintf(w.stderr, "mangosim exec: %s: writing %q to the supervisor: %v; exiting 2 (the supervisor decides)\n", execWorkerEnv, rec, err)
		os.Exit(2)
	}
}

// config is the host.Config of one unchecked run of plan x at seed:
// execHostConfig, the one builder, with the plan's spec and the run's wall
// limit as the one bound (no Ctx), so the guest compiles without the loop
// checks and stops at its first host call past the limit. Only a worker pipe
// has this method, so a plan without one cannot build an unchecked run.
func (w *execWorkerPipe) config(x *execPlan, crash host.CrashMode, wall time.Duration, seed uint64, guestArgs []string, arm *host.Arm, plan *host.Plan) host.Config {
	spec := x.spec(crash)
	spec.wallLimit = wall
	return execHostConfig(nil, x.comp, x.fast, spec, seed, x.env, x.argv0, x.files, guestArgs, arm, plan)
}
