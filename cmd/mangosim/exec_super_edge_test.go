package main

// Edges of the supervisor's state machine (exec_super.go) that the
// state-matrix rows of exec_super_test.go leave out: a run whose timeout
// is within the grace of the largest Duration (its deadline must not wrap
// into the past), and a worker that ends by itself before a kill reaches
// it, at every kill site (its own exit is the answer, as when it comes
// first).

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestExecSupervisorHugeTimeout: a B record whose timeout plus its grace
// passes math.MaxInt64 nanoseconds (MANGOSIM_TIMEOUT=2562047h47m, which
// execOptions accepts) opens a run whose deadline is far ahead, never one in
// the past: the run is not overdue, and no timer has fired, an hour later.
// The control rows (a timeout one ns short of the wrap, and 1h) are not
// overdue either; the last row's run is overdue once the clock passes
// timeout plus grace, so the check is not vacuous.
func TestExecSupervisorHugeTimeout(t *testing.T) {
	rows := []struct {
		name    string
		ns      int64         // the B record's timeout
		advance time.Duration // how far the clock moves after the B
		overdue bool          // whether the run is overdue then
	}{
		{"the largest Duration", math.MaxInt64, time.Hour, false},
		{"one ns into the wrap", math.MaxInt64 - int64(execGraceMax) + 1, time.Hour, false},
		{"one ns short of the wrap", math.MaxInt64 - int64(execGraceMax), time.Hour, false},
		{"1h, an hour later", int64(time.Hour), time.Hour, false},
		{"1h, past timeout and grace", int64(time.Hour), time.Hour + execGraceMax, true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			clock := &fakeClock{now: time.Unix(0, 0)}
			s := &execSup{stderr: &bytes.Buffer{}, clock: clock, open: map[int64]*supRun{}}
			if why := s.record(fmt.Sprintf("B 1 %d TestHuge", row.ns)); why != "" {
				t.Fatalf("record refused: %s", why)
			}
			clock.advance(row.advance)
			why := s.overdue()
			if (why != "") != row.overdue {
				t.Errorf("overdue() = %q after %v; want overdue %v (deadline %v)", why, row.advance, row.overdue, s.open[1].deadline)
			}
			fired := false
			select {
			case <-s.timerC():
				fired = true
			default:
			}
			if fired != row.overdue {
				t.Errorf("the deadline timer fired: %v; want %v", fired, row.overdue)
			}
		})
	}
}

// TestExecSupervisorOwnExitAtKill: the tick finds the run overdue, and the
// answer for the worker W depends on how W ended and on whether it had ended
// when P looked (kill states the rule), never on when its wait status
// reached the loop. The test is a matrix: every ending (exit 0 through 3, a
// SIGTERM and a SIGKILL that P did not send) crossed with both placements of
// that end, crossed with every order. The placements:
//   - before the tick: W has ended (a zombie) before the loop starts;
//   - between P's look and its SIGKILL: W is alive at P's look, and the hook
//     at the look (supLooked) lets it end ("read x" reads the line), so its
//     own end comes before P's signal.
//
// One more cell, alive: W still runs at the kill, and P's SIGKILL ends it.
// The orders, each set by a hook, not by a sleep:
//   - before: W's status is on waited before the tick's look at it (ended
//     before the tick); or cmd.Wait runs from the tick and reaps W as it
//     ends (between);
//   - reaped: cmd.Wait reaped W before P's look, and the status reaches
//     waited after it, the ECHILD path (ended before the tick); or cmd.Wait
//     reaps W at P's look, before P's SIGKILL (between);
//   - after: W is a zombie at P's look (WNOWAIT), or ends after it, and
//     cmd.Wait starts after the look.
//
// Expected, per cell, from kill's rule. Every ending before the tick is W's
// own: exited's answer, its code passed through, or 2 with the "nobody sent
// it" line for a signal, and no second pass. Between the look and the kill,
// every ending but SIGKILL is W's own too (its status is not SIGKILL's); a
// SIGKILL there is the one status P cannot tell from its own, so it counts
// as P's kill: fallback, the alive cell's answer (fail closed). Exit 0
// between the look and the kill is the cell whose status is no ExitError
// (cmd.Wait returns nil): P must not rerun the package for it.
func TestExecSupervisorOwnExitAtKill(t *testing.T) {
	if !execSupervised {
		t.Skip("the worker runs on Linux only")
	}
	const fallbackLine, nobodyLine = "the worker was stopped", "which nobody sent it"
	type outcome struct {
		rc       int // loop's rc when fallback is false
		fallback bool
		said     string // what stderr says ("" nothing)
	}
	own := func(rc int) outcome { return outcome{rc: rc} }
	nobody := outcome{rc: 2, said: nobodyLine}
	pKill := outcome{rc: -1, fallback: true, said: fallbackLine}
	endings := []struct {
		name            string
		script          string // sh -c
		before, between outcome
	}{
		{"exit 0", "exit 0", own(0), own(0)},
		{"exit 1", "exit 1", own(1), own(1)},
		{"exit 2", "exit 2", own(2), own(2)},
		{"exit 3", "exit 3", own(3), own(3)},
		{"a SIGTERM P did not send", "kill -TERM $$", nobody, nobody},
		{"a SIGKILL P did not send", "kill -KILL $$", nobody, pKill},
	}
	type cell struct {
		name    string
		script  string // the worker stand-in, sh -c
		ended   bool   // it has ended by itself before the tick
		between bool   // it ends at the hook at P's look, after the look
		want    outcome
	}
	var cells []cell
	for _, e := range endings {
		cells = append(cells,
			cell{e.name + ", before the tick", e.script, true, false, e.before},
			cell{e.name + ", between P's look and its SIGKILL", "read x; " + e.script, false, true, e.between})
	}
	cells = append(cells, cell{"alive: P's SIGKILL ends it", "exec sleep 60", false, false, pKill})
	for _, row := range cells {
		for _, order := range []string{"before", "reaped", "after"} {
			t.Run(row.name+"/"+order, func(t *testing.T) {
				proc := exec.Command("sh", "-c", row.script)
				stdin, err := proc.StdinPipe()
				if err != nil {
					t.Fatal(err)
				}
				if err := proc.Start(); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = proc.Process.Kill(); _ = stdin.Close() })
				if row.ended {
					waitZombie(t, proc.Process.Pid)
				}
				waited := make(chan error, 1)
				var reaped error
				// hand gives W's status to waited: at once when W has ended
				// (cmd.Wait does not block), else from a goroutine, as the
				// supervisor's own waiter does.
				hand := func() {
					if row.ended {
						waited <- proc.Wait()
					} else {
						go func() { waited <- proc.Wait() }()
					}
				}
				clock := &fakeClock{now: time.Unix(0, 0)}
				var stderr bytes.Buffer
				s := &execSup{stderr: &stderr, clock: clock, open: map[int64]*supRun{}}
				if why := s.record("B 1 1000000000 TestX"); why != "" {
					t.Fatal(why)
				}
				clock.advance(3 * time.Second) // B + timeout + grace: the timer has fired
				execSupHook = func(ev execSupEvent) {
					switch ev {
					case supTick:
						switch {
						case order == "before":
							hand()
						case order == "reaped" && row.ended:
							reaped = proc.Wait()
						}
					case supLooked:
						if row.between {
							_, _ = stdin.Write([]byte("\n")) // W ends by itself now, after P's look
							if !waitEnded(proc.Process.Pid) {
								t.Errorf("the worker %d did not end in %v after its line", proc.Process.Pid, supWait)
							}
						}
						switch {
						case order == "reaped" && row.ended:
							waited <- reaped
						case order == "reaped" && row.between:
							waited <- proc.Wait() // reaped before P's SIGKILL
						case order != "before":
							hand()
						}
					}
				}
				t.Cleanup(func() { execSupHook = nil })
				before := fallbacks()
				r := runSupLoop(t, s, proc, nil, waited)
				w := row.want
				if r.fallback != w.fallback || (!w.fallback && r.rc != w.rc) {
					t.Errorf("loop returned rc %d, fallback %v; want rc %d, fallback %v\nstderr:\n%s", r.rc, r.fallback, w.rc, w.fallback, stderr.String())
				}
				if got := fallbacks() - before; got != map[bool]int64{true: 1}[w.fallback] {
					t.Errorf("%d fallbacks counted, want %v", got, w.fallback)
				}
				if got := stderr.String(); w.said == "" && got != "" || w.said != "" && !strings.Contains(got, w.said) {
					t.Errorf("stderr said:\n%s\nwant %q (empty: nothing)", got, w.said)
				}
			})
		}
	}
}

// TestExecSupervisorOwnExitAtRefusalKill: the two refusal kills, with W
// already ended by itself when the refused record arrives. At the take, the
// record is the first thing the loop reads; at the tick's drain, it comes
// with the timer's tick. Either way the kill finds a W its SIGKILL cannot
// reach any more: W's own exit is the answer, no fallback and no fallback
// line, exactly as at the overdue kill. On a loop that throws the exit away
// at the site (main's behaviour) the checked pass starts and a fallback is
// counted, which the test fails on.
func TestExecSupervisorOwnExitAtRefusalKill(t *testing.T) {
	if !execSupervised {
		t.Skip("the worker runs on Linux only")
	}
	rows := []struct {
		name   string
		atTick bool // the refused record comes with the tick's drain, not before the loop
	}{
		{"at the take", false},
		{"at the tick's drain", true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			proc := exec.Command("true")
			if err := proc.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = proc.Process.Kill() })
			waitZombie(t, proc.Process.Pid)
			waited := make(chan error, 1)
			lines := make(chan supLine, 1)
			clock := &fakeClock{now: time.Unix(0, 0)}
			var stderr bytes.Buffer
			s := &execSup{stderr: &stderr, clock: clock, open: map[int64]*supRun{}}
			if row.atTick {
				if why := s.record("B 1 1000000000 TestX"); why != "" {
					t.Fatal(why)
				}
				clock.advance(3 * time.Second) // B + timeout + grace: the timer has fired
			} else {
				lines <- supLine{text: "not a record"} // the loop's first read, refused
			}
			execSupHook = func(ev execSupEvent) {
				switch ev {
				case supTick:
					if row.atTick {
						lines <- supLine{text: "not a record"} // drained at the tick, then refused
					}
				case supBad:
					waited <- proc.Wait() // W ended by itself: the kill sees its own exit
				}
			}
			t.Cleanup(func() { execSupHook = nil })
			before := fallbacks()
			r := runSupLoop(t, s, proc, lines, waited)
			if r.fallback || r.rc != 0 {
				t.Errorf("loop returned rc %d, fallback %v; want rc 0, no fallback\nstderr:\n%s", r.rc, r.fallback, stderr.String())
			}
			if got := fallbacks() - before; got != 0 {
				t.Errorf("%d fallbacks counted, want 0", got)
			}
			if stderr.String() != "" {
				t.Errorf("stderr said:\n%s\nwant nothing (W's own exit is the answer, no fallback line)", stderr.String())
			}
		})
	}
}

// waitEnded reports, within supWait, that process pid has exited: a zombie,
// or already reaped (in the "before" order the test's own cmd.Wait reaps it
// at once). It never calls t.Fatal, since it runs on the loop's goroutine.
func waitEnded(pid int) bool {
	deadline := time.Now().Add(supWait)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			return true // reaped: /proc has no entry for it
		}
		if i := strings.LastIndexByte(string(b), ')'); i >= 0 && strings.HasPrefix(string(b[i:]), ") Z") {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

// waitZombie returns once process pid has exited and is not yet reaped
// (state Z in /proc/<pid>/stat), so a stand-in worker has ended by itself
// before the supervisor's loop starts.
func waitZombie(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(supWait)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			t.Fatal(err)
		}
		if i := strings.LastIndexByte(string(b), ')'); i >= 0 && strings.HasPrefix(string(b[i:]), ") Z") {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("process %d did not exit in %v", pid, supWait)
}

// TestExecSupervisorParentGone: the parent watch's way out of the loop
// (orphaned), with the watcher driven by hand — the channel is the one the
// real watcher sends on; the real watcher and its stopping of a real worker
// are TestExecSupervisorOrphanedByParent's. Once the watch fires, P stops W
// and exits 2 whatever else is going on: no run open, a run open whose
// deadline is far ahead (the watch, not the deadline, is the killer), and W
// ended by itself in the watch-to-kill window (its own status is never
// passed through: nobody is left to read it). The control row is a quiet
// watch on a run that ends by itself: the code passes through, W is not
// killed, stderr stays empty — a run whose parent lives never sees the
// watch fire.
func TestExecSupervisorParentGone(t *testing.T) {
	if !execSupervised {
		t.Skip("the worker runs on Linux only")
	}
	rows := []struct {
		name     string
		quiet    bool   // the watch is set but never fires (the control row)
		withRun  bool   // a run is open, its deadline 3 s of fake time ahead
		endW     bool   // W ends by itself, at the supOrphan hook (after the watch fired)
		wantRC   int    // the loop's exit code
		wantSaid string // a substring of stderr; "" = stderr must be empty
	}{
		{"the watch fires with no run open", false, false, false, 2, "the parent went away"},
		{"the watch fires with a run open, its deadline far ahead", false, true, false, 2, "the parent went away"},
		{"W ended by itself in the window: P still exits 2, not W's code", false, false, true, 2, "the parent went away"},
		{"a quiet watch never fires: W's exit code passes through", true, false, false, 0, ""},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			proc := exec.Command("sleep", "60")
			if err := proc.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = proc.Process.Kill() })
			waited := make(chan error, 1)
			if row.endW {
				// W's own end is the test's, delivered at the supOrphan hook:
				// after the watch fired, before P's kill can reach W.
				execSupHook = func(ev execSupEvent) {
					if ev == supOrphan {
						_ = syscall.Kill(proc.Process.Pid, syscall.SIGTERM)
					}
				}
				t.Cleanup(func() { execSupHook = nil })
				go func() { waited <- proc.Wait() }()
			} else if row.quiet {
				waited <- nil // W ends by itself with code 0 before the loop starts
			} else {
				killed := false
				go func() {
					err := proc.Wait()
					killed = killedBy(err, syscall.SIGKILL)
					waited <- err
				}()
				t.Cleanup(func() {
					if !killed {
						t.Errorf("the worker did not die by the supervisor's SIGKILL")
					}
				})
			}
			lines := make(chan supLine, 1)
			clock := &fakeClock{now: time.Unix(0, 0)}
			var stderr bytes.Buffer
			s := &execSup{stderr: &stderr, clock: clock, open: map[int64]*supRun{}}
			if row.withRun {
				if why := s.record("B 1 1000000000 TestX"); why != "" {
					t.Fatal(why)
				}
			}
			s.parent = make(chan struct{}, 1)
			if !row.quiet {
				s.parent <- struct{}{} // the watch fires before the loop's first select
			}
			before := fallbacks()
			r := runSupLoop(t, s, proc, lines, waited)
			if r.fallback || r.rc != row.wantRC {
				t.Errorf("loop returned rc %d, fallback %v; want rc %d, no fallback\nstderr:\n%s", r.rc, r.fallback, row.wantRC, stderr.String())
			}
			if got := stderr.String(); row.wantSaid == "" && got != "" || row.wantSaid != "" && !strings.Contains(got, row.wantSaid) {
				t.Errorf("stderr said:\n%s\nwant %q (empty: nothing)", got, row.wantSaid)
			}
			if row.withRun && strings.Contains(stderr.String(), "still running") {
				t.Errorf("the deadline was named as the killer, want the parent:\n%s", stderr.String())
			}
			if d := fallbacks() - before; d != 0 {
				t.Errorf("execFallbacks moved by %d, want 0: nobody is left for a checked pass", d)
			}
			if row.quiet && processGone(proc.Process.Pid) {
				t.Errorf("the quiet watch killed the worker anyway")
			}
		})
	}
}
