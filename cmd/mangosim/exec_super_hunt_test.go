//go:build linux

package main

// Cells of exec_super.go's state machine beside the TestExecSupervisor* and
// TestExecSup* files: a SIGQUIT that reaches P around its kill of W; a
// deadline at the saturation boundary on the real clock (a monotonic
// reading, which the fake clock never has); two open runs at one tick; a
// terminal's Ctrl-C and Ctrl-\ delivered to the whole process group.

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// sendSelfSIGQUIT delivers SIGQUIT directly to the calling OS thread so the
// kernel runs Go's signal handler (queuing SIGQUIT in the runtime's pending
// mask) before Tgkill returns, without waiting for os/signal's goroutine to
// place it on any channel.
func sendSelfSIGQUIT() error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	return syscall.Tgkill(os.Getpid(), syscall.Gettid(), syscall.SIGQUIT)
}

// TestExecSupervisorQuitDuringKill: go test's SIGQUIT (its own -timeout) that
// reaches P while P kills W, at every kill site (the overdue run, a refused
// record in the select, one refused at the tick's drain), must be answered:
// forwarded, or P's own, never dropped. P's handler takes it into loop's
// channel, kill does not read the channel, and a Stop that ran before the
// read would throw it away: P then starts the checked pass go test asked the
// package to end, and the goroutine dump go test asked for is never printed
// (go test SIGKILLs P 5s later). killQuit stops and reads at one wrapper, so
// Stop's idle-wait puts a SIGQUIT that hit the runtime before the Stop into
// quit before the non-blocking read runs, vetoing the fallback: rc 2, no
// checked pass, and execFallbacks counts nothing. The control row kills with
// no SIGQUIT around: the fallback stands, and the counter moves by one. The
// test's own signal.Notify keeps SIGQUIT's default action away from this
// process; the hook sends SIGQUIT to its own thread right before signal.Stop
// (supKill) or during the kill (supLooked) without waiting on mine, so Stop's
// idle-wait is the only thing that brings the signal into quit before the read.
func TestExecSupervisorQuitDuringKill(t *testing.T) {
	if !execSupervised {
		t.Skip("the worker runs on Linux only")
	}
	mine := make(chan os.Signal, 16)
	signal.Notify(mine, syscall.SIGQUIT)
	t.Cleanup(func() { signal.Stop(mine) })
	rows := []struct {
		name string       // subtest name
		site string       // where the kill goes out: the overdue run, a refused record in the select, one refused at the tick's drain
		at   execSupEvent // hook step that delivers SIGQUIT (0: no SIGQUIT)
		fb   bool         // want the fallback
	}{
		{"the overdue kill", "overdue", supKill, false},
		{"the overdue kill (during kill)", "overdue", supLooked, false},
		{"the refusal kill", "take", supKill, false},
		{"the refusal kill at the drain", "drain", supKill, false},
		{"the overdue kill, no SIGQUIT (control)", "overdue", 0, true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			proc := exec.Command("sleep", "60")
			if err := proc.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = proc.Process.Kill() })
			lines := make(chan supLine, 1)
			clock := &fakeClock{now: time.Unix(0, 0)}
			var stderr bytes.Buffer
			s := &execSup{stderr: &stderr, clock: clock, open: map[int64]*supRun{}}
			atTick := ""
			switch row.site {
			case "overdue":
				if why := s.record("B 1 1000000000 TestX"); why != "" {
					t.Fatal(why)
				}
				clock.advance(3 * time.Second) // B + timeout + grace: the timer has fired
			case "take":
				lines <- supLine{text: "not a record"}
			case "drain":
				// A run whose deadline the clock has passed, with the bad
				// record fed from the tick's own hook: the tick's drain sees
				// it past the select, before overdue looks at the run, so the
				// kill goes out at the drain. (The timer points at an open
				// run only: without the record and the advance the tick never
				// fires, and the loop waits forever.)
				if why := s.record("B 1 1000000000 TestX"); why != "" {
					t.Fatal(why)
				}
				clock.advance(3 * time.Second)
				atTick = "not a record"
			}
			sent := false
			execSupHook = func(ev execSupEvent) {
				if ev == supTick && atTick != "" {
					lines <- supLine{text: atTick}
				}
				if ev != row.at || sent {
					return
				}
				sent = true
				if err := sendSelfSIGQUIT(); err != nil {
					t.Errorf("tgkill SIGQUIT: %v", err)
				}
			}
			t.Cleanup(func() { execSupHook = nil })
			before := fallbacks()
			r := runSupLoop(t, s, proc, lines, nil)
			if sent {
				// Drain the one signal this subtest sent after loop has returned,
				// so a mutant whose Stop ran early cannot leak a signal into the next row.
				select {
				case <-mine:
				case <-time.After(supWait):
					t.Errorf("SIGQUIT was not delivered to mine in %v", supWait)
				}
			}
			if row.at != 0 && !sent {
				t.Fatalf("hook %d never ran: no kill was reached", row.at)
			}
			if r.fallback != row.fb {
				t.Errorf("SIGQUIT reached P during its kill and was dropped: loop returned rc %d, fallback %v; want fallback %v\nstderr:\n%s", r.rc, r.fallback, row.fb, stderr.String())
			}
			if !row.fb {
				if r.rc != 2 {
					t.Errorf("loop returned rc %d after the veto, want 2\nstderr:\n%s", r.rc, stderr.String())
				}
				if !strings.Contains(stderr.String(), "no checked pass") {
					t.Errorf("the veto line is missing:\n%s", stderr.String())
				}
			}
			wantDelta := int64(0)
			if row.fb {
				wantDelta = 1
			}
			if d := fallbacks() - before; d != wantDelta {
				t.Errorf("execFallbacks moved by %d, want %d: a vetoed kill is no fallback, a real one is", d, wantDelta)
			}
		})
	}
}

// TestExecSupervisorQuitBeforeKill: the other order of the one rule. A SIGQUIT
// loop forwarded earlier (go test asked the package to end, s.quit set), then
// a tick whose run is overdue: P still kills W — a run past its deadline must
// not outlive an ending package — but the kill's answer is W's end, never the
// checked pass, and execFallbacks counts nothing. The channel is empty at the
// wrapper (loop took the signal at its select), so the veto can only be the
// s.quit rule. W traps QUIT with an empty handler (the trap survives the exec
// to sleep), so the forward alone does not end it and the kill is P's own
// SIGKILL.
func TestExecSupervisorQuitBeforeKill(t *testing.T) {
	if !execSupervised {
		t.Skip("the worker runs on Linux only")
	}
	mine := make(chan os.Signal, 4)
	signal.Notify(mine, syscall.SIGQUIT)
	t.Cleanup(func() { signal.Stop(mine) })
	proc := exec.Command("sh", "-c", "trap '' QUIT; exec sleep 60")
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proc.Process.Kill() })
	lines := make(chan supLine, 1)
	clock := &fakeClock{now: time.Unix(0, 0)}
	var stderr bytes.Buffer
	s := &execSup{stderr: &stderr, clock: clock, open: map[int64]*supRun{}}
	if why := s.record("B 1 1000000000 TestA"); why != "" {
		t.Fatal(why)
	}
	lines <- supLine{text: "B 2 1000000000 TestB"} // the hook sends the SIGQUIT as loop takes this B
	taken := make(chan struct{})
	kills := 0
	fired := false
	execSupHook = func(ev execSupEvent) {
		switch ev {
		case supBegin:
			if fired {
				return
			}
			fired = true
			if err := sendSelfSIGQUIT(); err != nil {
				t.Errorf("tgkill SIGQUIT: %v", err)
			}
		case supQuit:
			close(taken) // loop has taken the signal: s.quit is set, W was forwarded it
		case supKill:
			kills++
		}
	}
	t.Cleanup(func() { execSupHook = nil })
	before := fallbacks()
	go func() {
		<-taken
		clock.advance(3 * time.Second) // both runs overdue: the tick kills W
	}()
	r := runSupLoop(t, s, proc, lines, nil)
	if !fired {
		t.Fatal("P never took a B record in the loop")
	}
	if kills != 1 {
		t.Fatalf("%d kills, want 1: the veto must follow a real kill\nstderr:\n%s", kills, stderr.String())
	}
	if r.fallback || r.rc != 2 {
		t.Errorf("a tick after a forwarded SIGQUIT started the checked pass: loop returned rc %d, fallback %v; want the veto (rc 2, no fallback)\nstderr:\n%s", r.rc, r.fallback, stderr.String())
	}
	if !strings.Contains(stderr.String(), "no checked pass") {
		t.Errorf("the veto line is missing:\n%s", stderr.String())
	}
	if d := fallbacks() - before; d != 0 {
		t.Errorf("execFallbacks moved by %d, want 0: the vetoed kill is no fallback", d)
	}
}

// TestExecSupervisorSaturationRealClock: the saturating deadline (#1871 F1) on
// the real clock. realClock.Now carries a monotonic reading, which
// TestExecSupervisorHugeTimeout's fake clock (time.Unix) never has: Add
// keeps it or strips it, and arm's Sub and overdue's Before compare a
// monotonic Now with a deadline that may have none. Every huge row (the
// wait exactly math.MaxInt64, one ns either side of the wrap, the largest
// Duration) is far ahead: not overdue and no timer fired. The control row
// (a 1ns timeout, the 2s minimum grace) is overdue, and its timer fired,
// once 2s have passed, so the rows are not vacuous.
func TestExecSupervisorSaturationRealClock(t *testing.T) {
	g := int64(execGraceMax)
	rows := []struct {
		name    string
		ns      int64
		overdue bool
	}{
		{"wait exactly MaxInt64", math.MaxInt64 - g, false},
		{"one ns into the wrap", math.MaxInt64 - g + 1, false},
		{"one ns short of MaxInt64", math.MaxInt64 - g - 1, false},
		{"the largest Duration", math.MaxInt64, false},
		{"a 1ns timeout, 2s grace (control)", 1, true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			s := &execSup{stderr: &bytes.Buffer{}, clock: realClock{}, open: map[int64]*supRun{}}
			t.Cleanup(func() {
				if s.timer != nil {
					s.timer.Stop()
				}
			})
			if why := s.record(fmt.Sprintf("B 1 %d TestHuge", row.ns)); why != "" {
				t.Fatalf("record refused: %s", why)
			}
			if d := s.open[1].deadline; !row.overdue && !d.After(time.Now().Add(100*365*24*time.Hour)) {
				t.Errorf("deadline %v is not a century ahead", d)
			}
			wait := 50 * time.Millisecond
			if row.overdue {
				wait = execGraceMin + 2*time.Second
			}
			fired := false
			select {
			case <-s.timerC():
				fired = true
			case <-time.After(wait):
			}
			if fired != row.overdue {
				t.Errorf("the deadline timer fired within %v: %v; want %v", wait, fired, row.overdue)
			}
			if why := s.overdue(); (why != "") != row.overdue {
				t.Errorf("overdue() = %q after %v; want overdue %v (deadline %v)", why, wait, row.overdue, s.open[1].deadline)
			}
		})
	}
}

// TestExecSupervisorTwoRunsOneTick (MANGOSIM_J > 1: two runs open at once).
// Run 1 (TestA) is due at 3s, run 2 (TestB, begun 1s later) at 4s. The tick
// at 3s:
//   - E 1 came with it: run 1 ended; run 2 is not due, so no kill, and the
//     timer is pointed at 4s; the tick at 4s kills W naming TestB;
//   - nothing came: run 1 is overdue, P kills W naming TestA;
//   - E 1 and E 2 both came: nothing is open, no kill; W's own end (the
//     test's SIGTERM, rc 2) is the answer.
//
// Then the clock jumps straight to 4s (both runs overdue at one tick): the
// kill names TestA, the lower id, and is made once.
func TestExecSupervisorTwoRunsOneTick(t *testing.T) {
	if !execSupervised {
		t.Skip("the worker runs on Linux only")
	}
	rows := []struct {
		name     string
		jump     time.Duration // the clock's first move, from B 2
		atTick   []string      // the records that come with the first tick
		second   bool          // a second tick at 4s follows the first
		exit0    bool          // W exits 0 after the tick (no kill wanted)
		fallback bool
		names    string // the test the fallback line names
	}{
		{"E 1 with the tick, run 2 later", 2 * time.Second, []string{"E 1"}, true, false, true, "TestB"},
		{"run 1 overdue, run 2 not yet", 2 * time.Second, nil, false, false, true, "TestA"},
		{"both ended with the tick", 2 * time.Second, []string{"E 1", "E 2"}, false, true, false, ""},
		{"both overdue at one tick", 3 * time.Second, nil, false, false, true, "TestA"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			proc := exec.Command("sleep", "60")
			if err := proc.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = proc.Process.Kill() })
			lines := make(chan supLine, 4)
			clock := &fakeClock{now: time.Unix(0, 0)}
			var stderr bytes.Buffer
			s := &execSup{stderr: &stderr, clock: clock, open: map[int64]*supRun{}}
			if why := s.record("B 1 1000000000 TestA"); why != "" {
				t.Fatal(why)
			}
			clock.advance(time.Second)
			if why := s.record("B 2 1000000000 TestB"); why != "" {
				t.Fatal(why)
			}
			clock.advance(row.jump)
			ticks, kills := 0, 0
			execSupHook = func(ev execSupEvent) {
				switch ev {
				case supTick:
					ticks++
					if ticks == 1 {
						for _, l := range row.atTick {
							lines <- supLine{text: l}
						}
						if row.exit0 {
							go func() { time.Sleep(supQuiet); _ = proc.Process.Signal(syscall.SIGTERM) }()
						}
					}
				case supEnd:
					if row.second && len(s.open) == 1 {
						go func() { time.Sleep(supQuiet); clock.advance(time.Second) }() // the tick at 4s, after the first tick's step
					}
				case supKill:
					kills++
				}
			}
			t.Cleanup(func() { execSupHook = nil })
			r := runSupLoop(t, s, proc, lines, nil)
			if row.exit0 {
				// sleep ends by the test's SIGTERM, a signal P did not send: rc 2, no kill.
				if r.fallback || r.rc != 2 || kills != 0 {
					t.Errorf("loop returned rc %d, fallback %v after %d kills; want W's own end (rc 2), no kill\nstderr:\n%s", r.rc, r.fallback, kills, stderr.String())
				}
				return
			}
			if !r.fallback || kills != 1 {
				t.Fatalf("loop returned rc %d, fallback %v after %d kills; want one kill and the fallback\nstderr:\n%s", r.rc, r.fallback, kills, stderr.String())
			}
			if !strings.Contains(stderr.String(), row.names+" is still running") || strings.Count(stderr.String(), "the worker was stopped") != 1 {
				t.Errorf("the fallback line does not name %s once:\n%s", row.names, stderr.String())
			}
			if want := map[bool]int{true: 2, false: 1}[row.second]; ticks != want {
				t.Errorf("%d ticks, want %d", ticks, want)
			}
		})
	}
}

// TestExecSupervisorGroupSignals: a terminal's Ctrl-C and Ctrl-\ go to the whole
// foreground process group, P and W both (go test's own go command ignores
// both). The supervisor process (TestExecSupParent, in a group of its own
// here) over a spinning fake worker:
//   - SIGINT to the group: P ends by SIGINT (no handler holds it), as a
//     checked-only process does, and W is gone within 2s;
//   - SIGQUIT to the group: W gets it twice (the terminal's and P's
//     forward), dumps once and exits 2; P exits 2 without the "nobody sent
//     it" line (it forwarded a SIGQUIT, so W's end is the answer).
func TestExecSupervisorGroupSignals(t *testing.T) {
	for _, row := range []struct {
		name string
		sig  syscall.Signal
	}{{"Ctrl-C", syscall.SIGINT}, {"Ctrl-\\", syscall.SIGQUIT}} {
		t.Run(row.name, func(t *testing.T) {
			p := startSupParent(t, true)
			wpid := spinWorker(t, p.stdin, filepath.Join(t.TempDir(), "wpid"))
			if err := syscall.Kill(-p.cmd.Process.Pid, row.sig); err != nil {
				t.Fatal(err)
			}
			err := p.wait(t, 10*time.Second, row.name)
			if !waitGone(wpid, 2*time.Second) {
				t.Errorf("the worker %d outlived %s by 2s", wpid, row.name)
			}
			var ee *exec.ExitError
			if !errors.As(err, &ee) {
				t.Fatalf("the supervisor ended with %v after %s, want a failure\n%s", err, row.name, p.output())
			}
			o := p.output()
			switch row.sig {
			case syscall.SIGINT:
				// Ctrl-C ends P by SIGINT, as it ends a checked-only process:
				// never an exit of P's own saying nobody sent W's signal.
				ws, ok := ee.Sys().(syscall.WaitStatus)
				if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGINT || strings.Contains(o, "checked pass ran") {
					t.Errorf("after Ctrl-C the supervisor ended by %v, want SIGINT (checked pass ran: %v)\n%s", ee, strings.Contains(o, "checked pass ran"), o)
				}
			case syscall.SIGQUIT:
				if ee.ExitCode() != 2 || strings.Contains(o, "which nobody sent it") || strings.Contains(o, "checked pass ran") {
					t.Errorf("after Ctrl-\\ the supervisor exited %v; want exit 2, no \"nobody sent it\" line, no checked pass\n%s", ee, o)
				}
				if n := strings.Count(o, "SIGQUIT: quit"); n != 1 {
					t.Errorf("%d goroutine dumps (SIGQUIT: quit), want 1\n%s", n, o)
				}
			}
		})
	}
}
