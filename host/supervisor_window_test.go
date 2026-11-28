package host

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// Tests of the supervisor's start-rate window (SupervisorSpec.Interval,
// systemd StartLimitIntervalSec/StartLimitBurst). The run-level guards are
// supervisor_test.go's; these hold the window itself: Interval 0 is today's
// run-wide rule byte for byte, Max counts inside one fixed window, an exit
// strictly after begin+Interval opens a new one while an exit exactly at
// begin+Interval is still inside the old window (systemd ratelimit_below's
// boundary; see supAllow for the deviations from systemd). Each window rule
// has a test that fails when it is inverted or dropped (the mutants of the
// PR body).

// reExitLine is a guest's exit line, like reSpawnLine in supervisor_test.go.
var reExitLine = regexp.MustCompile(`(?m)^(\d+)\.(\d+) (n\d+\.\d+) +exit (\d+)$`)

// exitsAt are r's guest exit lines' virtual times, in trace order.
func exitsAt(r *Result) []time.Duration {
	var out []time.Duration
	for _, m := range reExitLine.FindAllSubmatch(r.Trace, -1) {
		out = append(out, traceAt(m[1], m[2]))
	}
	return out
}

// supWin is c with the policy Delay delay, Max max, window Interval.
func supWin(c Config, delay, interval time.Duration, max int) Config {
	c.Supervisor = &SupervisorSpec{Delay: Dur(delay), Max: max, Interval: Dur(interval)}
	return c
}

// supCrashCfg is the crashing-server config the window tests share: one
// server that exits 1 on every boot 100ms in, restarted 500ms after each
// exit, so its exits land at ~0.1s, ~0.7s, ~1.3s, ...
func supCrashCfg() Config {
	return supCfg(1, 1, "-exit", "0", "-exits", "-1", "-after", "100ms")
}

// supSpawnsAfter are r's spawns, each exit's restart Delay later: the
// incarnation that exited at e[i] spawns as n0.<i+1> at e[i]+delay. n0.0's
// own spawn is at 0s.
func supSpawnsAfter(r *Result, delay time.Duration) []string {
	e := exitsAt(r)
	out := []string{"n0.0@0s"}
	for i, at := range e[:len(e)-1] { // the last exit, whatever refused it, spawns nothing
		out = append(out, fmt.Sprintf("n0.%d@%v", i+1, at+delay))
	}
	return out
}

// supIntervalZeroHash is the trace hash origin/main gives the config of
// TestSupervisorIntervalZeroRunWide (recorded there before the window
// existed; R2: a knob at its default changes nothing).
const supIntervalZeroHash = "cf88828f7119975b18b1d8ce13bbc980a4f2a0c61d107743fa8216e02b208c58"

// Interval 0 is today's rule exactly: Max 2 over the whole run, so of the
// three exits (~0.1s, ~0.7s, ~1.3s) the first two restart and the third
// stays dead, and the trace is byte-identical to origin/main's for the same
// config.
func TestSupervisorIntervalZeroRunWide(t *testing.T) {
	r := supRun(t, supOn(supCrashCfg(), 500*time.Millisecond, 2))
	if got := names(spawns(r)); !slices.Equal(got, []string{"n0.0", "n0.1", "n0.2"}) {
		t.Fatalf("spawns %v, want n0.0 n0.1 n0.2: two restarts, the third exit stays dead", got)
	}
	if sl := supLines(r); len(sl) != 2 {
		t.Fatalf("SUPERVISOR %q, want two lines", sl)
	}
	if r.TraceHash != supIntervalZeroHash {
		t.Errorf("trace %s, want origin/main's %s: Interval 0 moved a run-wide-policy run", r.TraceHash, supIntervalZeroHash)
	}
}

// With a window, Max counts inside it: exits at ~0.1s, ~0.7s and ~1.3s with
// Interval 2s Max 2 give two restarts; the third exit is still inside the
// window (the test checks it is), so it is not restarted and the server
// stays dead to the end of the run.
func TestSupervisorWindowFull(t *testing.T) {
	r := supRun(t, supWin(supCrashCfg(), 500*time.Millisecond, 2*time.Second, 2))
	e := exitsAt(r)
	if len(e) != 3 {
		t.Fatalf("exits %v, want three (n0.0 n0.1 n0.2)", e)
	}
	if e[2] >= e[0]+2*time.Second {
		t.Fatalf("the third exit at %v is not inside the window opened at %v: the refusal would not be the window's", e[2], e[0])
	}
	if sl := supLines(r); len(sl) != 2 {
		t.Fatalf("SUPERVISOR %q, want two lines: the window is full at the third exit", sl)
	}
	if got := names(spawns(r)); !slices.Equal(got, []string{"n0.0", "n0.1", "n0.2"}) {
		t.Fatalf("spawns %v, want n0.0 n0.1 n0.2: the window-full exit must stay dead", got)
	}
}

// The window reopens: same config, but the plan kills the dead server and
// restarts it at 2.4s, so its exit lands at ~2.5s, past begin
// (~0.1s) + Interval (2s). That exit opens a new window and is restarted,
// while the ~1.3s exit inside the first window was not; the second window
// then fills the same way (two restarts, the next exit refused).
func TestSupervisorWindowReopens(t *testing.T) {
	c := supWin(supCrashCfg(), 500*time.Millisecond, 2*time.Second, 2)
	c.Kills = []Kill{{Node: 0, At: 2200 * time.Millisecond, RestartAt: 2400 * time.Millisecond}}
	r := supRun(t, c)
	e := exitsAt(r)
	if len(e) != 6 {
		t.Fatalf("exits %v, want six (n0.0 through n0.5: two refused exits included)", e)
	}
	if e[2] >= e[0]+2*time.Second || e[3] < e[0]+2*time.Second {
		t.Fatalf("exits %v: the third must be inside the first window, the fourth (~2.5s) at or after %v", e, e[0]+2*time.Second)
	}
	sl := supLines(r)
	if len(sl) != 4 {
		t.Fatalf("SUPERVISOR %q, want four lines: inc=0, inc=1, then the new window's inc=3 and inc=4", sl)
	}
	if supHasInc(sl, 2) {
		t.Errorf("SUPERVISOR %q: the ~1.3s exit inside the full window was restarted", sl)
	}
	if !supHasInc(sl, 3) {
		t.Errorf("SUPERVISOR %q: none for inc=3, the ~2.5s exit must open the new window", sl)
	}
	want := append(supSpawnsAfter(r, 500*time.Millisecond)[:3], "n0.3@2.4s",
		"n0.4@"+(e[3]+500*time.Millisecond).String(), "n0.5@"+(e[4]+500*time.Millisecond).String())
	if got := spawns(r); !slices.Equal(got, want) {
		t.Errorf("spawns %v, want %v (n0.3 from the kill's restart at 2.4s, n0.4 and n0.5 from the reopened window)", got, want)
	}
}

// supHasInc reports whether sl has a SUPERVISOR line of that incarnation.
func supHasInc(sl []string, inc int) bool {
	return slices.ContainsFunc(sl, func(s string) bool {
		return strings.HasPrefix(s, fmt.Sprintf("SUPERVISOR restart n0 inc=%d ", inc))
	})
}

// The window boundary, at exact virtual times on the Sim (the stub's exits
// land on exact milliseconds, so an exact boundary instant is reachable in
// a run too, not only here): an exit at exactly begin+Interval is still
// inside the old window (systemd's ratelimit_below opens a new window only
// strictly after the interval), so it is refused once the window is full;
// one nanosecond past begin+Interval opens a new one. The count reset is
// visible in the exit right after the boundary.
func TestSupervisorWindowBoundary(t *testing.T) {
	s := &Sim{sup: simSup{sup: &SupervisorSpec{Delay: Dur(time.Second), Max: 2, Interval: Dur(2 * time.Second)},
		supervised: make([]int, 1), supBegin: make([]int64, 1)}}
	s.now = int64(100 * time.Millisecond)
	if !s.supAllow(0) || s.sup.supervised[0] != 1 || s.sup.supBegin[0] != s.now {
		t.Fatalf("the first exit must open the window: count=%d begin=%v", s.sup.supervised[0], time.Duration(s.sup.supBegin[0]))
	}
	s.now = int64(200 * time.Millisecond)
	if !s.supAllow(0) || s.sup.supervised[0] != 2 {
		t.Fatalf("the second exit, inside the window, must fill Max 2: count=%d", s.sup.supervised[0])
	}
	s.now = int64(100*time.Millisecond) + int64(2*time.Second) - 1
	if s.supAllow(0) || s.sup.supervised[0] != 2 || s.sup.supBegin[0] != int64(100*time.Millisecond) {
		t.Fatal("an exit at begin+Interval-1ns is inside the full window: refused, and the window must not move")
	}
	s.now = int64(100*time.Millisecond) + int64(2*time.Second)
	if s.supAllow(0) || s.sup.supervised[0] != 2 || s.sup.supBegin[0] != int64(100*time.Millisecond) {
		t.Fatal("an exit at exactly begin+Interval is still inside the full window: refused, and the window must not move")
	}
	s.now++
	if !s.supAllow(0) || s.sup.supBegin[0] != s.now || s.sup.supervised[0] != 1 {
		t.Fatalf("an exit one nanosecond past begin+Interval must open a new window: begin=%v count=%d", time.Duration(s.sup.supBegin[0]), s.sup.supervised[0])
	}
	s.now++
	if !s.supAllow(0) || s.sup.supervised[0] != 2 {
		t.Fatalf("the exit after the boundary must fill the new window: count=%d", s.sup.supervised[0])
	}
	s.now++
	if s.supAllow(0) {
		t.Fatal("the window is full again: refused")
	}
}

// The boundary inside a run, the exact shape the review named: supCrashCfg
// (exits at exact ms) with Delay 500ms, Max 2, Interval 1.2s gives exits
// at 0.1s, 0.7s and 1.3s, and 1.3s is exactly begin (0.1s) + Interval
// (1.2s). That exit is still inside the full first window, so it is not
// restarted and n0 is never spawned again at 1.8s (an at-or-after boundary
// would restart it there).
func TestSupervisorWindowBoundaryExactExit(t *testing.T) {
	r := supRun(t, supWin(supCrashCfg(), 500*time.Millisecond, 1200*time.Millisecond, 2))
	e := exitsAt(r)
	if len(e) != 3 {
		t.Fatalf("exits %v, want three (n0.0 n0.1 n0.2)", e)
	}
	if e[2] != e[0]+1200*time.Millisecond {
		t.Fatalf("control: the third exit at %v must land exactly at begin %v + Interval 1.2s, or the refusal would not be the boundary's", e[2], e[0])
	}
	if sl := supLines(r); len(sl) != 2 {
		t.Fatalf("SUPERVISOR %q, want two lines: the exit at exactly begin+Interval is still inside the full window", sl)
	}
	if got := names(spawns(r)); !slices.Equal(got, []string{"n0.0", "n0.1", "n0.2"}) {
		t.Fatalf("spawns %v, want n0.0 n0.1 n0.2: the boundary exit stays dead, no n0.3 at 1.8s", got)
	}
}

// An Interval near the int64 max keeps Max limiting: the window test is
// now-begin > Interval, which cannot overflow, so one window covers any
// run length and the third exit is refused. The begin+Interval sum form
// overflowed (begin 1ns + MaxInt64 wraps negative, every exit then opened
// a new window and Max stopped limiting anything).
func TestSupervisorWindowMaxIntervalOverflow(t *testing.T) {
	s := &Sim{sup: simSup{sup: &SupervisorSpec{Delay: Dur(time.Second), Max: 2, Interval: Dur(math.MaxInt64)},
		supervised: make([]int, 1), supBegin: make([]int64, 1)}}
	s.now = 1
	if !s.supAllow(0) {
		t.Fatal("the first exit must open the window (allowed)")
	}
	if !s.supAllow(0) || s.sup.supervised[0] != 2 {
		t.Fatalf("the second exit must fill Max 2: count=%d", s.sup.supervised[0])
	}
	s.now = math.MaxInt64 / 2
	if s.supAllow(0) || s.sup.supervised[0] != 2 || s.sup.supBegin[0] != 1 {
		t.Fatalf("an exit half a MaxInt64 later is still inside the one window: allowed, count=%d begin=%d", s.sup.supervised[0], s.sup.supBegin[0])
	}
	s.now = math.MaxInt64
	if s.supAllow(0) {
		t.Fatal("the window never closes: Max limits for the whole run")
	}
}

// A window long enough to hold the whole run of crashes is the run-wide
// rule: a 6s window gives the same trace as Interval 0 (the exits at
// ~0.1/0.7/1.3s are all inside both budgets), so the window changes nothing
// until an exit can land past its end.
func TestSupervisorWindowLongIsRunWide(t *testing.T) {
	wide := supRun(t, supWin(supCrashCfg(), 500*time.Millisecond, 6*time.Second, 2))
	off := supRun(t, supOn(supCrashCfg(), 500*time.Millisecond, 2))
	if wide.TraceHash != off.TraceHash {
		t.Errorf("a 6s window gave %s, Interval 0 gave %s: both hold every exit of this run", wide.TraceHash, off.TraceHash)
	}
}

// The window state is part of the snapshot, and each fork owns its copy:
// the first window (opened at ~0.1s, Max 2) is full when n0.2's exit at
// ~1.3s is refused; a fork taken there (branch 1.4s, forking at the plan's
// kill at 1.9s) keeps it — the kill's restart at 1.95s brings n0.3 back,
// its exit at ~2.05s is still inside the window and refused — and the
// second kill's restart at 2.4s brings n0.4 back, whose exit at ~2.5s opens
// a NEW window (two restarts in it, the ~3.7s exit refused). A fork whose
// supBegin or count aliased the snapshot's (or another fork's) would judge
// those exits from another run's window, so both forks of one snapshot must
// equal the plain run.
func TestSupervisorWindowSnapshotKeepsState(t *testing.T) {
	c := supWin(supCrashCfg(), 500*time.Millisecond, 2*time.Second, 2)
	c.Kills = []Kill{
		{Node: 0, At: 1900 * time.Millisecond, RestartAt: 1950 * time.Millisecond},
		{Node: 0, At: 2200 * time.Millisecond, RestartAt: 2400 * time.Millisecond},
	}
	c.Fast, c.Branch = true, &Branch{At: 1400 * time.Millisecond, Keep: true}
	want := supRun(t, c)
	e := exitsAt(want)
	if len(e) != 7 || e[3] != 2050*time.Millisecond || e[4] != 2500*time.Millisecond {
		t.Fatalf("control: exits %v, want the ~2.05s exit inside the window and the ~2.5s one past its end", e)
	}
	if sl := supLines(want); len(sl) != 4 || supHasInc(sl, 2) || !supHasInc(sl, 4) {
		t.Fatalf("control: SUPERVISOR %q, want inc=0,1 (first window) and inc=4,5 (the reopened one)", sl)
	}
	sn, err := TakeSnapshot(supervisorWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		got, err := sn.Fork(0, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got.TraceHash != want.TraceHash {
			t.Errorf("fork %d: trace %s, plain run %s: the fork's window state is not its own", i, got.TraceHash, want.TraceHash)
		}
	}
}
