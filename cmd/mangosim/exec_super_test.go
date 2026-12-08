package main

// The cmd rows of exec speed PR 4b (its test plan's C rows): the supervisor and its worker. Tests that go through a real
// worker run it as a child process (supExec: this test binary re-exec'd to
// the one test, which supWorkerExit turns into the worker), so a spinner is
// always in a process the supervisor can kill, never in this one; the
// supervisor's own logic is driven by hand against a fake worker
// (TestExecSupWorker) and a fake clock (fakeClock), under a bound on every
// wait. The spin fixture is testdata/exec/spin.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	spinDir = "testdata/exec/spin"
	// supParentEnv=1: this test binary is a whole supervisor process over the fake worker
	// (TestExecSupParent), started by TestExecWorkerDiesWithSupervisor and
	// TestExecSupervisorForwardsSignals so that they can signal it.
	supParentEnv = "MANGOSIM_TEST_SUP_PARENT"
	// supWorkerPidEnv names the file a worker started by supExec writes its
	// pid to (supWorkerExit), so the test can end it whatever the
	// supervisor did.
	supWorkerPidEnv = "MANGOSIM_TEST_WPID"
	// supExecWait bounds one supExec call: a supervised run of the spin
	// fixture ends in seconds (a 2s timeout, 2s of grace), so a supervisor
	// still waiting after this saw no open run, and the test fails here, not
	// at the package timeout.
	supExecWait = 3 * time.Minute
)

// killWorkerFrom ends the worker whose pid is in file, if the pid is still
// this test binary's (a worker or fake worker this test started; never a
// process that reused the number).
func killWorkerFrom(file string) {
	b, err := os.ReadFile(file)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return
	}
	killOwnWorker(pid)
}

// killOwnWorker sends SIGKILL to pid when /proc says it runs this test
// binary: the workers and supervisors the tests start are all this binary.
func killOwnWorker(pid int) {
	self, err := os.Executable()
	if err != nil {
		return
	}
	if exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); err != nil || exe != self {
		return
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
}

// supWorkerExit is the worker's half of a test that goes through supExec: in
// W, this test binary re-exec'd by the supervisor to run this test alone, it
// runs the worker on its own command line (the working directory is already
// the fixture's, inherited) and exits with its code, before the test builds
// anything; in the test process it returns at once. Every such test calls it
// first.
func supWorkerExit(t *testing.T) {
	t.Helper()
	if os.Getenv(execWorkerEnv) == "" {
		return
	}
	if f := os.Getenv(supWorkerPidEnv); f != "" {
		_ = os.WriteFile(f, []byte(strconv.Itoa(os.Getpid())), 0o644)
	}
	os.Exit(execMainEdge(&execEdge{argv: os.Args, environ: os.Environ, stdin: os.Stdin}, os.Args[3:], os.Getenv, os.Stdout, os.Stderr))
}

// supExec runs mangosim exec as go test -exec runs it on Linux, with this
// test binary as the exec program: P is this process (execMainEdge, given
// the command line that re-invokes this test), W is this test binary re-exec'd
// to run this test alone, which supWorkerExit turns into the worker. dir is
// the package directory (relative to testWd), env its MANGOSIM_ settings,
// exactly as both processes see them (W's whole environment is env plus the
// compile cache this process holds), args the -test.* flags after the binary.
// Returns the exit code, stdout, stderr and the report.
func supExec(t *testing.T, dir, wasm string, env map[string]string, args ...string) (int, string, string, *execReport) {
	t.Helper()
	// The directory is absolute: a test calls supExec twice (the worker, then the
	// checked run), and the first call's Chdir is undone only at the test's end.
	t.Chdir(filepath.Join(testWd, dir))
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if env["MANGOSIM_OUT"] == "" {
		env["MANGOSIM_OUT"] = t.TempDir()
	}
	if _, ok := env["MANGOSIM_CACHE"]; !ok {
		env["MANGOSIM_CACHE"] = os.Getenv("MANGOSIM_CACHE") // set by TestMain: W's TestMain keeps it and removes nothing
	}
	var kvs []string
	for k, v := range env {
		kvs = append(kvs, k+"="+v)
	}
	// The worker alone is told where to write its pid (P never reads it), so
	// the bound below and the cleanup can end it.
	wpidFile := filepath.Join(t.TempDir(), "wpid")
	kvs = append(kvs, supWorkerPidEnv+"="+wpidFile)
	t.Cleanup(func() { killWorkerFrom(wpidFile) })
	slices.Sort(kvs)
	full := append([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s"}, args...)
	// argv[0] is a bare name, as go test -exec "mangosim exec" leaves it when
	// it found mangosim on PATH: the worker must start from exe, the path.
	prefix := []string{"mangosim", "-test.run=^" + t.Name() + "$", "-test.count=1"}
	e := &execEdge{exe: self, argv: append(append([]string{}, prefix...), full...), environ: func() []string { return kvs }, stdin: os.Stdin}
	var so, se bytes.Buffer
	done := make(chan int, 1)
	go func() { done <- execMainEdge(e, full, func(k string) string { return env[k] }, &so, &se) }()
	var rc int
	select {
	case rc = <-done:
	case <-time.After(supExecWait):
		// A spinning worker the supervisor never ended: it saw no open run
		// (an E written before the run), or a deadline far past the B
		// record's. The kill ends the worker, and with it P's loop.
		killWorkerFrom(wpidFile)
		select {
		case <-done:
		case <-time.After(supWait):
		}
		t.Fatalf("mangosim exec did not end in %v: the supervisor never ended a run open past its deadline (it saw no open run, or a later deadline than the B record's timeout)", supExecWait)
	}
	var rep execReport
	if b, err := os.ReadFile(filepath.Join(execPkgOut(t, env["MANGOSIM_OUT"], dir), "report.json")); err == nil {
		if err := json.Unmarshal(b, &rep); err != nil {
			t.Fatal(err)
		}
	}
	return rc, so.String(), se.String(), &rep
}

// ---- fake clock and fake worker ----

// fakeClock is the supervisor's clock under the test's hand: Now is a time
// the test moves (advance), and After arms a timer that advance fires when
// the clock passes its deadline (at once for a deadline already past).
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
	early  int // how many of the next timers fire at once, before their deadline (a timer that fires early)
}

type fakeTimer struct {
	c    chan time.Time
	at   time.Time // its deadline on the fake clock
	live bool      // armed and not stopped or fired
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) supTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{c: make(chan time.Time, 1), at: c.now.Add(d), live: true}
	c.timers = append(c.timers, t)
	if d <= 0 || c.early > 0 {
		if d > 0 {
			c.early--
		}
		t.fire()
	}
	return t
}

func (t *fakeTimer) C() <-chan time.Time { return t.c }

func (t *fakeTimer) Stop() bool {
	if !t.live {
		return false
	}
	t.live = false
	return true
}

func (t *fakeTimer) fire() {
	if t.live {
		t.live = false
		t.c <- t.at
	}
}

// advance moves the clock and fires every live timer whose deadline it
// passed.
func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	for _, t := range c.timers {
		if t.live && !t.at.After(c.now) {
			t.fire()
		}
	}
}

// TestExecSupWorker is the fake worker of TestExecSupervisor (the Go
// helper-process pattern, testdata/exec/execproc): in a normal run it does
// nothing; started by a supervisor, it dials the real control pipe and plays
// the worker's records as the test commands it, one line on stdin each:
//
//	B <timeout_ns> <test>   a run begins (begin)
//	E                       it ends (end)
//	RAW <text>              any other line, written to the pipe as is
//	CLOSE                   close the pipe, stay alive
//	SPIN                    never yield again (only a kill ends it)
//	EXIT <n>                exit n
//	KILL <sig>              die by that signal
//	PID <file>              write this process's pid to file
//
// End of input ends it with exit 0.
func TestExecSupWorker(t *testing.T) {
	if os.Getenv(execWorkerEnv) == "" {
		return
	}
	w, err := dialExecWorker(os.Getenv(execWorkerEnv), execWorkerDialWait, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake worker:", err)
		os.Exit(2)
	}
	br := bufio.NewReader(os.Stdin)
	var id int64
	for {
		line, err := br.ReadString('\n')
		if f := strings.Fields(line); len(f) > 0 {
			switch f[0] {
			case "B":
				d, _ := strconv.ParseInt(f[1], 10, 64)
				id = w.begin(time.Duration(d), strings.Join(f[2:], " "))
			case "E":
				w.end(id)
			case "RAW":
				w.write(strings.Join(f[1:], " ") + "\n")
			case "CLOSE":
				w.f.Close()
			case "SPIN":
				for {
				}
			case "EXIT":
				n, _ := strconv.Atoi(f[1])
				os.Exit(n)
			case "KILL":
				n, _ := strconv.Atoi(f[1])
				_ = syscall.Kill(os.Getpid(), syscall.Signal(n))
				select {}
			case "PID":
				_ = os.WriteFile(f[1], []byte(strconv.Itoa(os.Getpid())), 0o644)
			}
		}
		if err != nil {
			os.Exit(0)
		}
	}
}

// fakeSup is a supervisor over the fake worker, driven by hand.
type fakeSup struct {
	sup     *execSup          // the supervisor (its clock is the fake)
	stdin   *os.File          // the worker's commands
	clock   *fakeClock        // the supervisor's clock
	stderr  bytes.Buffer      // the supervisor's own lines
	hook    chan execSupEvent // the loop's steps (execSupHook)
	res     chan int          // the supervisor's exit code
	checked int               // how many times the checked pass ran (it returns 7)
	ended   bool              // result took the exit code (the cleanup then does not wait for it)
}

// startFakeSup starts a supervisor over argv (the fake worker by default:
// startFakeSup(t) with no argv) with args as exec's own arguments, and
// returns it running in a goroutine. The worker's process is killed at the
// end of the test whatever happened, so no spinner outlives it.
func startFakeSup(t *testing.T, argv, args []string) *fakeSup {
	t.Helper()
	if argv == nil {
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		argv = []string{self, "-test.run=^TestExecSupWorker$", "-test.count=1", "fake.test"}
		args = argv[3:]
	}
	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSup{stdin: wr, clock: &fakeClock{now: time.Unix(0, 0)}, hook: make(chan execSupEvent, 64), res: make(chan int, 1)}
	e := &execEdge{exe: argv[0], argv: argv, environ: os.Environ, stdin: rd}
	f.sup = newExecSup(e, args, func(string) string { return "" }, io.Discard, &f.stderr)
	if f.sup == nil {
		t.Fatal("newExecSup returned nil: this OS does not run the worker, or the edge was refused")
	}
	f.sup.clock = f.clock
	execSupHook = func(ev execSupEvent) { f.hook <- ev }
	t.Cleanup(func() {
		// The supervisor ends here, before the next row starts its own: its
		// loop reports through the package hook, which by then would be the
		// next row's channel. A row that timed out leaves a worker alive and
		// a loop waiting; the kill ends the worker, and the loop with it.
		execSupHook = nil
		if f.sup.w != nil {
			_ = f.sup.w.cmd.Process.Kill()
		}
		if !f.ended {
			select {
			case <-f.res:
			case <-time.After(supWait):
			}
		}
		wr.Close()
		rd.Close()
	})
	go func() { f.res <- f.sup.run(func() int { f.checked++; return 7 }) }()
	return f
}

// send gives the worker a command.
func (f *fakeSup) send(t *testing.T, cmd string) {
	t.Helper()
	if _, err := fmt.Fprintln(f.stdin, cmd); err != nil {
		t.Fatal(err)
	}
}

// waitStep waits for ev, passing over the steps before it, and fails naming
// what came instead when another kind ends the run.
func (f *fakeSup) waitStep(t *testing.T, ev execSupEvent) {
	t.Helper()
	deadline := time.After(supWait)
	for {
		select {
		case got := <-f.hook:
			if got == ev {
				return
			}
			if got == supKill || got == supExit {
				t.Fatalf("wanted step %d, got %d first (stderr:\n%s)", ev, got, f.stderr.String())
			}
		case <-deadline:
			t.Fatalf("no step %d from the supervisor in %v (stderr:\n%s)", ev, supWait, f.stderr.String())
		}
	}
}

// result is the supervisor's exit code, under a bound: a supervisor that
// never kills (its worker spinning) fails here instead of hanging the suite.
func (f *fakeSup) result(t *testing.T) int {
	t.Helper()
	select {
	case rc := <-f.res:
		f.ended = true
		return rc
	case <-time.After(supWait):
		t.Fatalf("the supervisor did not end in %v: it killed no worker at the deadline (stderr:\n%s)", supWait, f.stderr.String())
		return -1
	}
}

// quiet fails if the loop takes a step within d. The one timer is armed at
// the open run's deadline (B + timeout + grace), so a clock moved to a point
// before it owes no step at all: the rows that end a run inside its grace
// look here first (a shorter grace would have ticked, and killed, at once).
func (f *fakeSup) quiet(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case ev := <-f.hook:
		t.Fatalf("step %d within %v of moving the clock, want none: no deadline was passed\nstderr:\n%s", ev, d, f.stderr.String())
	case <-time.After(d):
	}
}

// supWait bounds every wait of the supervisor tests. supQuiet is how long a
// row that moved the fake clock to a point before a deadline listens for the
// step that must not come (the loop's tick is one channel send from the
// advance: no process is involved, so a short window is whole).
const (
	supWait  = 30 * time.Second
	supQuiet = 200 * time.Millisecond
)

// fallbacks is the fallback counter now.
func fallbacks() int64 { return execFallbacks.Load() }

// TestExecSupervisor is the supervisor's state matrix (row C6), on the fake
// worker and the fake clock: W's exit code passes through; a run that ends
// inside the grace is no kill; one open at timeout + grace is killed, then
// the checked pass runs; a record P refuses is a kill too; the pipe closed
// with a run open still kills at the deadline; a worker dead by a signal P
// did not send is exit 2 with no second pass; the earliest open deadline is
// the one kept; the grace is clamped; a worker that never opens the pipe
// still ends by its exit code. Each row fails on a supervisor that does not
// end (supWait), so a mutant that never kills fails the row, not the suite.
func TestExecSupervisor(t *testing.T) {
	const minute = 60 * time.Second
	// The fake worker assigns ids itself (B <timeout_ns> <test>, as the real one does); a record
	// with an id of the row's choosing goes through RAW, as the pipe would carry it.
	const b1 = "B 1000000000 TestX" // a 1s run: grace 2s (the floor), deadline B + 3s
	rows := []struct {
		name       string
		argv, args []string                           // the worker's command line (nil: the fake worker)
		do         func(t *testing.T, f *fakeSup) int // drives the worker and the clock; returns the exit code wanted
		checked    int                                // checked passes that must have run
		stderr     string                             // a substring the supervisor's stderr must hold; "" = none
		kills      int64                              // how much execFallbacks must have grown
	}{
		{"exit code 0 passes through", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.send(t, "EXIT 0")
			return 0
		}, 0, "", 0},
		{"exit code 1 passes through", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.send(t, "EXIT 1")
			return 1
		}, 0, "", 0},
		{"exit code 2 passes through", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.send(t, "EXIT 2")
			return 2
		}, 0, "", 0},
		{"exit code 3 passes through", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.send(t, "EXIT 3")
			return 3
		}, 0, "", 0},
		{"a worker that never opens the pipe ends by its exit code", []string{"/bin/true", "x"}, []string{"x"}, func(t *testing.T, f *fakeSup) int {
			return 0
		}, 0, "", 0},
		{"E at timeout + grace/2 is no kill", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.send(t, b1)
			f.waitStep(t, supBegin)
			f.clock.advance(2 * time.Second) // B + timeout + grace/2: inside the grace, before the deadline
			f.quiet(t, supQuiet)             // no tick (a grace of 0 would have ticked and killed here)
			f.send(t, "E")
			f.waitStep(t, supEnd)
			f.send(t, "EXIT 0")
			return 0
		}, 0, "", 0},
		{"open at timeout + grace is kill, then the checked pass", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.send(t, b1)
			f.waitStep(t, supBegin)
			f.send(t, "SPIN")
			f.clock.advance(3 * time.Second)
			f.waitStep(t, supKill)
			return 7
		}, 1, "TestX is still running 2s past MANGOSIM_TIMEOUT", 1},
		{"a timer that fires before the deadline is armed again", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.clock.mu.Lock()
			f.clock.early = 1
			f.clock.mu.Unlock()
			f.send(t, b1)
			f.waitStep(t, supTick) // at B, 3s before the deadline: nothing is overdue
			f.quiet(t, supQuiet)   // the loop has looked (overdue) and re-armed before the clock moves
			f.send(t, "SPIN")
			f.clock.advance(3 * time.Second)
			f.waitStep(t, supKill)
			return 7
		}, 1, "TestX is still running 2s past MANGOSIM_TIMEOUT", 1},
		{"a malformed record is kill, then the checked pass", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.send(t, "RAW X 1")
			f.waitStep(t, supBad)
			f.waitStep(t, supKill)
			return 7
		}, 1, `"X 1" is of no known kind`, 1},
		{"a one-word record is kill, then the checked pass", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.send(t, "RAW garbage")
			f.waitStep(t, supBad)
			f.waitStep(t, supKill)
			return 7
		}, 1, `"garbage" is not one of its two kinds`, 1},
		{"a B record without its test is refused", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.send(t, "RAW B 1 1000000000")
			f.waitStep(t, supBad)
			return 7
		}, 1, "is not B <id> <timeout_ns> <test>", 1},
		// A B with no positive timeout would open a run with a deadline of
		// its grace alone; one P cannot read would get some deadline of P's
		// choosing. Both are refused, each by its own row.
		{"a B record with timeout 0 is refused", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.send(t, "RAW B 1 0 TestX")
			f.waitStep(t, supBad)
			return 7
		}, 1, `"B 1 0 TestX" has no timeout in nanoseconds`, 1},
		{"a B record with a negative timeout is refused", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.send(t, "RAW B 1 -1000000000 TestX")
			f.waitStep(t, supBad)
			return 7
		}, 1, `"B 1 -1000000000 TestX" has no timeout in nanoseconds`, 1},
		{"a B record with a non-numeric timeout is refused", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.send(t, "RAW B 1 1s TestX")
			f.waitStep(t, supBad)
			return 7
		}, 1, `"B 1 1s TestX" has no timeout in nanoseconds`, 1},
		{"an E record with a field past its id is refused, not taken as the open run's end", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.send(t, b1)
			f.waitStep(t, supBegin) // run 1 is open: an E 1 of the right shape would end it
			f.send(t, "RAW E 1 junk")
			f.waitStep(t, supBad)
			return 7
		}, 1, `"E 1 junk" is not E <id>`, 1},
		{"an E record with a non-numeric id is refused", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.send(t, b1)
			f.waitStep(t, supBegin)
			f.send(t, "RAW E x")
			f.waitStep(t, supBad)
			return 7
		}, 1, `"E x" has no id`, 1},
		{"an E for a run that is not open is kill, then the checked pass", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.send(t, "RAW E 5")
			f.waitStep(t, supBad)
			return 7
		}, 1, "E record ends run 5, which is not open", 1},
		{"a B whose id is not the next one is kill, then the checked pass", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.send(t, "RAW B 7 1000000000 TestX")
			f.waitStep(t, supBad)
			return 7
		}, 1, "B record for id 7 follows id 0", 1},
		{"a B whose id was used is kill, then the checked pass", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.send(t, b1)
			f.waitStep(t, supBegin)
			f.send(t, "RAW B 1 1000000000 TestX")
			f.waitStep(t, supBad)
			return 7
		}, 1, "B record for id 1 follows id 1", 1},
		{"the pipe closed with a run open and the worker alive: still killed at the deadline", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.send(t, b1)
			f.waitStep(t, supBegin)
			f.send(t, "CLOSE")
			f.waitStep(t, supClosed)
			f.send(t, "SPIN")
			f.clock.advance(3 * time.Second)
			f.waitStep(t, supKill)
			return 7
		}, 1, "TestX is still running", 1},
		{"the worker dead by a signal P did not send: exit 2, no second pass", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.send(t, "KILL 9")
			f.waitStep(t, supExit)
			return 2
		}, 0, "the worker ended by signal: killed, which nobody sent it", 0},
		{"of two open runs the earlier deadline is the one kept", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.send(t, b1)
			f.waitStep(t, supBegin)
			f.send(t, "B 3600000000000 TestY") // a 1h run: grace 30s (the cap)
			f.waitStep(t, supBegin)
			f.clock.advance(3 * time.Second)
			f.waitStep(t, supKill)
			return 7
		}, 1, "TestX is still running 2s past", 1},
		{"the grace is clamped below: a 100ms run gets 2s", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.send(t, "B 100000000 TestX")
			f.waitStep(t, supBegin)
			// 2050ms: past 100ms + 1.95s. An unclamped grace (timeout/4 = 25ms) would have ticked here.
			f.clock.advance(2050 * time.Millisecond)
			f.quiet(t, supQuiet)
			f.send(t, "E")
			f.waitStep(t, supEnd)
			f.send(t, "EXIT 0")
			return 0
		}, 0, "", 0},
		{"the grace is clamped above: a 10m run gets 30s", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.send(t, "B 600000000000 TestX")
			f.waitStep(t, supBegin)
			// 629s: inside the clamped grace (10m + 30s). An unclamped one (150s) would run to 750s,
			// a grace under 29s would have ticked here.
			f.clock.advance(10*minute + 29*time.Second)
			f.quiet(t, supQuiet)
			f.send(t, "E")
			f.waitStep(t, supEnd)
			f.send(t, "B 600000000000 TestY")
			f.waitStep(t, supBegin)
			f.send(t, "SPIN")
			f.clock.advance(10*minute + 31*time.Second) // past 629s + 10m + 30s: the clamped deadline
			f.waitStep(t, supKill)
			return 7
		}, 1, "TestY is still running 30s past", 1},
		{"the timer re-armed after an E still ends the next run", nil, nil, func(t *testing.T, f *fakeSup) int {
			f.send(t, b1)
			f.waitStep(t, supBegin)
			f.send(t, "E")
			f.waitStep(t, supEnd)
			f.send(t, "B 1000000000 TestY")
			f.waitStep(t, supBegin)
			f.send(t, "SPIN")
			f.clock.advance(3 * time.Second)
			f.waitStep(t, supKill)
			return 7
		}, 1, "TestY is still running 2s past MANGOSIM_TIMEOUT", 1},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			before := fallbacks()
			f := startFakeSup(t, row.argv, row.args)
			want := row.do(t, f)
			if rc := f.result(t); rc != want {
				t.Errorf("exit %d, want %d\nstderr:\n%s", rc, want, f.stderr.String())
			}
			if f.checked != row.checked {
				t.Errorf("the checked pass ran %d times, want %d", f.checked, row.checked)
			}
			if row.stderr != "" && !strings.Contains(f.stderr.String(), row.stderr) {
				t.Errorf("stderr does not say %q:\n%s", row.stderr, f.stderr.String())
			}
			if got := fallbacks() - before; got != row.kills {
				t.Errorf("execFallbacks grew by %d, want %d", got, row.kills)
			}
		})
	}
}

// execMain is mangosim exec called with no command line to re-invoke (R18),
// for the tests (deadcode B3: no main calls it):
// every run is made by this process with the loop checks compiled, the path
// before the worker existed (tests, and anything that embeds the runner).
func execMain(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	return execMainEdge(nil, args, getenv, stdout, stderr)
}
