package main

// The supervisor (exec speed PR 4b): P, the process go test -exec started, holds no guest. It starts itself once
// more as a worker W (exec_worker.go: the same command line and environment,
// plus MANGOSIM_EXEC_WORKER naming a FIFO; stdin, stdout and stderr
// inherited, so the bytes go test sees are W's own, in W's order), reads W's
// records, and ends one of four ways. W exits: P returns its exit code. W
// dies by a signal P did not send: P returns 2 and makes no second pass. A
// run is still open at B + timeout + grace, which means the guest made no
// host call for the whole grace (a pure spinner: nothing in-process stops
// unchecked machine code, not even another goroutine once a GC starts): P kills W and runs the
// package itself with the loop checks compiled, today's path, which stops and
// classes the run. Or the process that started P goes away (a killed go
// test, a timeout that ended it): nobody is left to read P's verdicts, so P
// stops W and exits 2 (the parent watch, execSupParentWatch; orphaned). The
// second pass is never supervised and never unchecked:
// two states and one transition, and it ends. P never decides a verdict, and
// every failure of its own ends in the checked pass or exit 2, never in a
// pass. One select loop (loop) owns every piece of the state.

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// execWorkerEnv names the control pipe (a FIFO) between the supervisor and
// its worker: internal, set by the supervisor in the worker's environment
// only. A process that finds it set is a worker; set by hand without a
// supervisor's FIFO it ends the process with exit 2 before any run
// (dialExecWorker).
const execWorkerEnv = "MANGOSIM_EXEC_WORKER"

// execPreemptEnv is the way out of the worker: MANGOSIM_TIMEOUT_PREEMPT=1
// enforces MANGOSIM_TIMEOUT through the compiled loop checks in one process,
// as before the worker existed (experimental).
const execPreemptEnv = "MANGOSIM_TIMEOUT_PREEMPT"

// execWorkers and execFallbacks count the supervisor's runs, beside
// execCheckedConfigs: processes that started a worker, and workers P killed
// whose kill really fell back to the checked pass (a deadline, or a record it
// refused); killQuit vetoes the fallback when go test already asked the
// package to end, and such a kill counts as no fallback.
var execWorkers, execFallbacks atomic.Int64

// The grace P gives a run past its timeout before it kills W: a quarter of
// the timeout, from execGraceMin to execGraceMax. A guest that makes host
// calls stops in W at its first call past the timeout
// (host.Config.WallLimitCalls); one still open this long past it made none.
const (
	execGraceMin = 2 * time.Second
	execGraceMax = 30 * time.Second
)

func execGrace(timeout time.Duration) time.Duration {
	return min(execGraceMax, max(execGraceMin, timeout/4))
}

// supClock is the supervisor's wall clock, a harness bound outside the trace
// (R12). time's is the real one; a test injects a fake, so the deadline logic
// runs without waiting.
type supClock interface {
	Now() time.Time
	After(time.Duration) supTimer
}

// supTimer is a clock's one-shot timer.
type supTimer interface {
	C() <-chan time.Time
	Stop() bool
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }
func (realClock) After(d time.Duration) supTimer {
	return clockTimer{time.NewTimer(d)}
}

// clockTimer is time.Timer as a supTimer (its C is a field, not a method).
type clockTimer struct{ *time.Timer }

func (t clockTimer) C() <-chan time.Time { return t.Timer.C }

// execSupEvent is one step of the supervisor loop, as execSupHook reports it.
type execSupEvent uint8

const (
	supBegin  execSupEvent = iota + 1 // a B record taken: a run is open
	supEnd                            // an E record taken: a run ended
	supTick                           // the deadline timer fired
	supClosed                         // the pipe closed: W's end of it is gone
	supBad                            // a record refused: malformed, or an id out of turn
	supExit                           // W exited
	supLooked                         // P looked at whether W had ended, before its SIGKILL
	supKill                           // P killed W, right before killQuit's signal.Stop
	supQuit                           // P forwarded SIGQUIT to W
	supOrphan                         // the parent watch fired: P stopped W and exits
)

// execSupHook is a test-only hook: the supervisor loop calls it with each
// step once the step is complete (nil in production), so a test with a fake
// clock knows when a record was taken before it moves the clock.
var execSupHook func(execSupEvent)

// execSup is one supervised run: the worker's command, the records P took
// and the deadline of each run still open.
type execSup struct {
	e              *execEdge         // the edge: the worker's command line, environment and stdin
	stdout, stderr io.Writer         // the process's streams, inherited by W; stderr takes P's own lines
	clock          supClock          // P's wall clock (realClock)
	open           map[int64]*supRun // the runs with a B record and no E yet, by id
	lastID         int64             // the id of the last B record: a B must carry the next one
	timer          supTimer          // armed for the earliest open deadline; nil while no run is open
	closed         bool              // the pipe closed: no record follows; an open run keeps its deadline
	quit           bool              // P forwarded SIGQUIT to W (go test ending the package run): W's exit is the answer
	fifo           string            // the control pipe's path, MANGOSIM_EXEC_WORKER in W
	w              *supWorker        // the worker, once started; nil before and on another OS
	parent         chan struct{}     // the parent watch's signal, sent once P's parent is no longer the one that started it; nil (never ready) before the watch starts, so a loop the tests run by hand never takes the case
}

// supRun is a run W started and has not ended: its deadline is P's clock at
// the B record plus the run's timeout and grace.
type supRun struct {
	test     string        // the run's label (B's last field): the fallback line names it
	deadline time.Time     // P's clock
	grace    time.Duration // the grace past the timeout, for the fallback line
}

// supLine is one record of the pipe, or the error that ended the reading
// (io.EOF when W's end of the pipe closed).
type supLine struct {
	text string // the record, without its newline
	err  error  // the read error; then text is ""
}

// newExecSup decides whether this process supervises, and returns its
// supervisor: Linux alone (the parent-death signal, execSupervised), an
// executable path and a command line that ends with args, MANGOSIM_WATCHDOG off (the watchdog
// cancels through a child of Ctx, so it needs the compiled checks) and
// MANGOSIM_TIMEOUT_PREEMPT unset. Otherwise nil, and the caller runs checked.
// A refused MANGOSIM_WATCHDOG is left to the checked path, which reports it.
func newExecSup(e *execEdge, args []string, getenv func(string) string, stdout, stderr io.Writer) *execSup {
	if !execSupervised || e == nil || e.exe == "" || len(args) == 0 || len(e.argv) < len(args) || !slices.Equal(e.argv[len(e.argv)-len(args):], args) {
		return nil
	}
	if wd, err := execWatchdogOpt(getenv); err != nil || wd > 0 {
		return nil
	}
	if getenv(execPreemptEnv) == "1" {
		return nil
	}
	return &execSup{e: e, stdout: stdout, stderr: stderr, clock: realClock{}, open: map[int64]*supRun{}}
}

// run starts W and takes the process to its end: W's exit code, 2 on a worker
// error, or the checked pass's code after P killed W (or 2 after a veto). The goroutine that
// forks W is locked to its thread until W is gone: the parent-death signal
// follows that thread, not the process (execSupAttr). Once W is up, the
// parent watch runs (execSupParentWatch) until the loop ends: if the process
// that started P dies, the loop stops W and P exits 2, before any checked
// pass could run for nobody. A worker P could not
// start costs one stderr line and the checked pass (fail closed, never a
// hang); the watch holds no worker, so those paths need none.
func (s *execSup) run(checked func() int) int {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	fifo, cleanup, err := execSupFifo()
	if err != nil {
		return s.noWorker("making the control pipe", err, checked)
	}
	defer cleanup()
	s.fifo = fifo
	w, err := s.start()
	if err != nil {
		return s.noWorker("starting the worker", err, checked)
	}
	s.w = w
	execWorkers.Add(1)
	parent, stopParent := execSupParentWatch()
	s.parent = parent
	rc, fallback := s.loop(w)
	stopParent()
	if !fallback {
		return rc
	}
	// The checked pass runs after loop has returned, so SIGQUIT is P's own
	// again (signal.Stop): go test's SIGQUIT at its limit dumps the process
	// that now holds the guest, as it did before the worker existed.
	return checked()
}

// noWorker is the supervisor's own failure: said once, then the checked pass.
func (s *execSup) noWorker(what string, err error, checked func() int) int {
	fmt.Fprintf(s.stderr, "mangosim exec: %s: %v; running with the loop checks compiled\n", what, err)
	return checked()
}

// supWorker is the worker as P holds it: its command, its records and its
// exit.
type supWorker struct {
	cmd    *exec.Cmd      // the worker process
	lines  <-chan supLine // its records, then the error that ended them
	waited chan error     // cmd.Wait's result, once
}

// start makes W: exec.Cmd on the edge's executable and command line (the
// executable by its path, never argv[0], which go test -exec "mangosim exec"
// leaves as a bare name to look up on PATH), with the environment
// and stdin inherited and MANGOSIM_EXEC_WORKER added, its output on the
// process's own streams. The pipe's reader starts once W has: W's open for
// writing waits for it (execWorkerDialWait), and a W that could not start
// leaves no reader blocked on a FIFO nobody will open.
func (s *execSup) start() (*supWorker, error) {
	cmd := &exec.Cmd{
		Path:      s.e.exe,
		Args:      s.e.argv,
		Env:       append(s.e.environ(), execWorkerEnv+"="+s.fifo),
		Stdin:     s.e.stdin,
		Stdout:    s.stdout,
		Stderr:    s.stderr,
		WaitDelay: 10 * time.Second, // a grandchild holding W's output pipes cannot hold P's exit
	}
	execSupAttr(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	lines := make(chan supLine, 1)
	go readSupLines(s.fifo, lines)
	w := &supWorker{cmd: cmd, lines: lines, waited: make(chan error, 1)}
	go func() { w.waited <- cmd.Wait() }()
	return w, nil
}

// readSupLines is the pipe's reader: it opens the FIFO for reading (which
// waits for W's open for writing), then hands the loop each record as a
// line. The first error, io.EOF when W's end closes included, is the last
// thing it sends. A W that never opens the pipe leaves it in that open for
// the rest of the process: the loop ends on W's exit, and the process with
// it, so nothing waits on the reader.
func readSupLines(fifo string, lines chan<- supLine) {
	f, err := os.OpenFile(fifo, os.O_RDONLY, 0)
	if err != nil {
		lines <- supLine{err: err}
		return
	}
	defer f.Close()
	br := bufio.NewReader(f)
	for {
		text, err := br.ReadString('\n')
		if text != "" {
			lines <- supLine{text: strings.TrimSuffix(text, "\n")}
		}
		if err != nil {
			lines <- supLine{err: err}
			return
		}
	}
}

// loop is the supervisor's one select: the pipe, W's exit, the deadline
// timer, SIGQUIT and the parent watch. Every piece of its state is touched
// here and nowhere else. It returns W's exit code (exited), or fallback true
// once it has killed W (killQuit; a W that had ended by itself meanwhile gets
// exited's answer, see kill for the rule) and go test has not asked the
// package to end: the caller then runs the checked pass.
func (s *execSup) loop(w *supWorker) (rc int, fallback bool) {
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGQUIT)
	defer signal.Stop(quit)
	for {
		select {
		case l := <-w.lines:
			if why := s.take(l); why != "" {
				return s.killQuit(w, why, quit)
			}
		case err := <-w.waited:
			return s.exited(err), false
		case <-s.timerC():
			s.hook(supTick)
			// What came with the tick counts first: an E that ends the run,
			// or W's own end.
			if why := s.drain(w.lines); why != "" {
				return s.killQuit(w, why, quit)
			}
			select {
			case err := <-w.waited:
				return s.exited(err), false
			default:
			}
			if why := s.overdue(); why != "" {
				return s.killQuit(w, why, quit)
			}
			// No open run is past its deadline (the tick's run ended with
			// it, or the timer fired early): the timer is spent, so it is
			// pointed again at the earliest open deadline, never left dead.
			s.arm()
		case sig := <-quit:
			s.quit = true
			_ = w.cmd.Process.Signal(sig) // W's runtime dumps its goroutines (the guest's) and exits 2
			s.hook(supQuit)
		case <-s.parent:
			return s.orphaned(w)
		}
	}
}

// orphaned is the parent watch's way out of the loop: the process that
// started P (go test, or the shell that ran mangosim exec by hand) is gone,
// so nobody reads P's verdicts and no deadline is watched on P's behalf any
// more. P stops its worker — SIGKILL, then the wait, so W is reaped before P
// is, whatever its own status says — writes one stderr line, and exits 2:
// no checked pass (nothing is left to report to), and no fallback (the
// counter counts the kills go test still benefits from). The line is written
// after the kill on purpose: stderr may be the dead parent's pipe, and a
// write to it ends P where it stands (SIGPIPE), which is fine once W is
// already reaped. supOrphan fires first in orphaned, so a test can end W
// inside the watch-to-kill window.
func (s *execSup) orphaned(w *supWorker) (rc int, fallback bool) {
	s.hook(supOrphan)
	_ = w.cmd.Process.Kill()
	<-w.waited
	fmt.Fprintf(s.stderr, "mangosim exec: the parent went away: the worker was stopped and the supervisor exits; no verdict\n")
	return 2, false
}

// take processes one item of the pipe: the error that ended it (an open run
// keeps its deadline: W may still be alive), or a record (record). It returns
// why P refuses the item, "" when it took it.
func (s *execSup) take(l supLine) string {
	if l.err != nil {
		s.closed = true
		s.hook(supClosed)
		return ""
	}
	why := s.record(l.text)
	if why != "" {
		s.hook(supBad)
	}
	return why
}

// drain takes the records already waiting on the pipe (those that came with
// the timer's tick), and returns the first one P refuses, "" if none.
func (s *execSup) drain(lines <-chan supLine) string {
	for {
		select {
		case l := <-lines:
			if why := s.take(l); why != "" {
				return why
			}
		default:
			return ""
		}
	}
}

// record takes one record of the pipe. B <id> <timeout_ns> <test> opens a
// run with its deadline on P's clock; E <id> ends one. It returns why P
// refuses the record: a line of another shape, a B whose id is not the one
// after the last (a record was lost, so a spinning run may be unseen), or an
// E for a run that is not open. The pipe is P's and W's alone, so a refusal
// means the worker is not the one P started, or the pipe is broken: the
// caller kills W and runs the checked pass.
func (s *execSup) record(text string) string {
	f := strings.Fields(text)
	if len(f) < 2 {
		return fmt.Sprintf("the worker's record %q is not one of its two kinds", text)
	}
	id, err := strconv.ParseInt(f[1], 10, 64)
	if err != nil {
		return fmt.Sprintf("the worker's record %q has no id", text)
	}
	switch f[0] {
	case "B":
		if len(f) < 4 {
			return fmt.Sprintf("the worker's record %q is not B <id> <timeout_ns> <test>", text)
		}
		ns, err := strconv.ParseInt(f[2], 10, 64)
		if err != nil || ns <= 0 {
			return fmt.Sprintf("the worker's record %q has no timeout in nanoseconds", text)
		}
		if id != s.lastID+1 {
			return fmt.Sprintf("the worker's B record for id %d follows id %d", id, s.lastID)
		}
		s.lastID = id
		timeout, grace := time.Duration(ns), execGrace(time.Duration(ns))
		wait := timeout + grace
		if wait < timeout { // a timeout within the grace of the largest Duration: the sum wraps negative, a deadline in the past
			wait = math.MaxInt64
		}
		s.open[id] = &supRun{test: strings.Join(f[3:], " "), deadline: s.clock.Now().Add(wait), grace: grace}
		s.arm()
		s.hook(supBegin)
	case "E":
		if len(f) != 2 {
			return fmt.Sprintf("the worker's record %q is not E <id>", text)
		}
		if _, ok := s.open[id]; !ok {
			return fmt.Sprintf("the worker's E record ends run %d, which is not open", id)
		}
		delete(s.open, id)
		s.arm()
		s.hook(supEnd)
	default:
		return fmt.Sprintf("the worker's record %q is of no known kind", text)
	}
	return ""
}

// arm points the timer at the earliest open deadline, or stops it when no
// run is open.
func (s *execSup) arm() {
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	var first time.Time
	for _, r := range s.open {
		if first.IsZero() || r.deadline.Before(first) {
			first = r.deadline
		}
	}
	if !first.IsZero() {
		s.timer = s.clock.After(first.Sub(s.clock.Now()))
	}
}

// timerC is the timer's channel, nil (never ready) while no run is open.
func (s *execSup) timerC() <-chan time.Time {
	if s.timer == nil {
		return nil
	}
	return s.timer.C()
}

// overdue is the open run whose deadline the clock has passed, named for the
// fallback line; "" when the timer fired early or the run ended meanwhile.
// Ties go to the lower id.
func (s *execSup) overdue() string {
	now := s.clock.Now()
	ids := make([]int64, 0, len(s.open))
	for id, r := range s.open {
		if !now.Before(r.deadline) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	if len(ids) == 0 {
		return ""
	}
	r := s.open[ids[0]]
	return fmt.Sprintf("%s is still running %v past MANGOSIM_TIMEOUT (no host call in the worker for the whole grace)", r.test, r.grace)
}

// kill ends W with SIGKILL, the only thing that stops unchecked machine
// code, waits for it and says why on stderr; the caller (killQuit, every
// kill site's way out) then runs the checked pass unless it vetoes the
// fallback: today's path, which stops the run and classes it. W's
// stderr so far stays (the prepare warnings print twice on this path); W
// printed nothing to stdout, since the report prints at the end. The int
// beside fallback true is never an exit code.
//
// The rule, the same on both paths (the loop's look at waited, and here):
// only a death by P's own SIGKILL is P's kill; every other status is W's own
// end, answered by exited (its code passed through, or 2 and no second pass
// for a signal P did not send). P's own SIGKILL is one P sent to a W that had
// not ended when P looked (execSupEnded, which reaps nothing) and whose wait
// status says SIGKILL (WaitStatus.Signal). So a W that ended before the look
// (its status still on its way to waited, or reaped and not yet handed over)
// gets exited whatever its status, SIGKILL from someone else included; and a
// W that ended by itself between the look and the signal has a status that
// is not SIGKILL: exited again. The answer depends on how W ended and on
// whether it had ended when P looked, never on whether its status reached
// the loop before the tick's look at waited. A SIGKILL from someone else that
// lands between P's look and P's own is the one status P cannot tell apart:
// it counts as P's kill, and the checked pass classes the run.
func (s *execSup) kill(w *supWorker, why string) (rc int, fallback bool) {
	ended := execSupEnded(w.cmd.Process.Pid)
	s.hook(supLooked)
	if !ended {
		_ = w.cmd.Process.Kill()
	}
	if err := <-w.waited; ended || !killedBy(err, syscall.SIGKILL) {
		return s.exited(err), false
	}
	fmt.Fprintf(s.stderr, "mangosim exec: %s: the worker was stopped and the package runs again with the loop checks compiled (%s=1 skips the worker)\n", why, execPreemptEnv)
	// supKill fires last in kill, immediately before killQuit's signal.Stop(quit),
	// so a test can deliver SIGQUIT in the kill-to-Stop window.
	s.hook(supKill)
	return -1, true
}

// killQuit is every kill site's way out of the loop: kill, then stop
// listening for SIGQUIT, then take what arrived at loop's channel before the
// Stop. Stopping first makes any later SIGQUIT P's own again, and its default
// dump covers the checked pass, as run's comment promises; one that arrived
// earlier was neither forwarded (loop was busy killing W) nor P's own, and
// Stop's idle-wait puts it into quit before returning so the read sees it:
// W is already gone, and go test has asked the package to end, so the checked
// pass never starts. When W ended by itself during the kill (fallback false),
// a SIGQUIT found in quit is discarded and W's own code is returned. The same
// veto answers a kill that follows a SIGQUIT loop forwarded earlier (s.quit
// set, the channel empty): one rule for both orders — once go test asked the
// package to end, no checked pass. W's end, here its death by P's own
// SIGKILL, is the answer, exited's own: 2, whatever the worker printed. The
// fallback counter counts only kills that really fall back.
func (s *execSup) killQuit(w *supWorker, why string, quit chan os.Signal) (rc int, fallback bool) {
	rc, fallback = s.kill(w, why)
	signal.Stop(quit)
	if fallback && s.quit {
		fmt.Fprintf(s.stderr, "mangosim exec: %s: the worker was stopped while the package was already ending: no checked pass\n", why)
		return 2, false
	}
	select {
	case <-quit:
		if fallback {
			fmt.Fprintf(s.stderr, "mangosim exec: SIGQUIT reached P while it stopped the worker: no checked pass\n")
			return 2, false
		}
	default:
	}
	if fallback {
		execFallbacks.Add(1)
	}
	return rc, fallback
}

// killedBy says W's wait status is a death by signal sig.
func killedBy(err error, sig syscall.Signal) bool {
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return false
	}
	ws, ok := ee.Sys().(syscall.WaitStatus)
	return ok && ws.Signaled() && ws.Signal() == sig
}

// exited is P's answer to W's end by itself: its exit code, passed through
// (its bytes are already on the streams); 2 when W died by a signal P did
// not send (its verdicts died with it) or its status could not be read, and
// then no second pass. After a forwarded SIGQUIT (go test ending the package
// run) W's end is the answer go test asked for, whatever its status.
func (s *execSup) exited(err error) int {
	s.hook(supExit)
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if code := ee.ExitCode(); code >= 0 {
			return code
		}
		if !s.quit {
			fmt.Fprintf(s.stderr, "mangosim exec: the worker ended by %s, which nobody sent it; no verdict (%s=1 runs without a worker)\n", ee.String(), execPreemptEnv)
		}
		return 2
	}
	fmt.Fprintf(s.stderr, "mangosim exec: waiting for the worker: %v\n", err)
	return 2
}

func (s *execSup) hook(ev execSupEvent) {
	if execSupHook != nil {
		execSupHook(ev)
	}
}
