package main

// The exec side of the D4 watchdog: a
// run the host watchdog stopped is class watchdog, not timeout; the knob is
// MANGOSIM_WATCHDOG (default off, 0 = off); it is recorded in the trace header
// and re-armed by replay and shrink; a run the watchdog stops is never
// "reproduced" by a replay and never chased by the shrinker. The tests are
// load-independent (R25): the class and reason tests are unit tests on
// classify, the one guest-driving test that needs a trip either sees it or
// the timeout reason that names the starved step (the host guard's designed
// answer on an oversubscribed box), and the replay/shrink test derives its
// window from the recorded run's own wall time and skips on a box whose
// measured cpu share — marks around the recording run, so both sides of the
// ratio cover the same interval — is under the guard's 0.5.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

// wdErr builds the error host.Run returns for a run the watchdog stopped:
// ErrStopped wrapping the *WatchdogError as the context cause (sim.go result).
func wdErr() error {
	return fmt.Errorf("%w after 10.125s of wall time (virtual 3.2s, 418 steps): %w", host.ErrStopped,
		&host.WatchdogError{Node: "n0", Virt: 3200 * time.Millisecond, Step: 418, CPUFrac: 0.99, Wall: 10 * time.Second,
			LastTrace: []byte("3.100000000 sim start\n3.150000000 n0.0 | === RUN   TestBusy\n3.199999999 net drop seg 1\n")})
}

// stopErr builds the error host.Run returns for a run the wall timeout
// stopped: ErrStopped wrapping the ctx cause. starved adds the suffix
// host/watchdog.go stopWatchdog appends when the armed watchdog's sampler
// last saw the step in flight starved.
func stopErr(starved bool) error {
	s := ""
	if starved {
		s = " (step starved: thread cpu/wall=0.24 over the last 2.004s; a starved box or a step blocked in the host)"
	}
	return fmt.Errorf("%w after 12.01s of wall time (virtual 0.9s, 12 steps): %w%s", host.ErrStopped, contextDeadline(), s)
}

// contextDeadline stands in for the context.DeadlineExceeded the host ctx
// carries on a wall timeout; only its presence in the error text matters.
func contextDeadline() error { return errors.New("context deadline exceeded") }

// TestExecWatchdogClass: a run error carrying a *WatchdogError classifies as
// watchdog, ahead of the ErrStopped branch (which would make it a timeout),
// with a non-empty reason that names the knob, its value, the remedy (raise
// it or turn it off) and the timeout that did not fire, and the error's own
// line plus the kept trace tail as the record's output lines.
func TestExecWatchdogClass(t *testing.T) {
	o := classify(withErrMarks, "TestBusy", nil, wdErr(), "60s", "10s")
	if o.Class != clsWatchdog {
		t.Fatalf("class %q (%s), want %q", o.Class, o.Reason, clsWatchdog)
	}
	if o.Exit != -1 {
		t.Errorf("exit %d, want -1 (the guest did not exit)", o.Exit)
	}
	for _, want := range []string{"MANGOSIM_WATCHDOG=10s", "raise it, or unset it to turn the watchdog off", "60s"} {
		if !strings.Contains(o.Reason, want) {
			t.Errorf("reason %q does not name %q", o.Reason, want)
		}
	}
	if len(o.Out.asWritten()) == 0 || !strings.HasPrefix(o.Out.asWritten()[0], "watchdog: host: watchdog: no yield for 10s on node n0") {
		t.Errorf("first output line is not the watchdog detail:\n%q", o.Out.asWritten())
	}
	tail := strings.Join(o.Out.asWritten()[1:], "\n")
	for _, want := range []string{"sim start", "=== RUN   TestBusy", "net drop seg 1"} {
		if !strings.Contains(tail, want) {
			t.Errorf("output does not keep the trace tail line %q:\n%q", want, tail)
		}
	}
}

// TestExecWatchdogTimeoutNamesStarved: the timeout reason says when an armed
// watchdog saw the stopped step starved (its thread had under half the
// window's wall as CPU: an oversubscribed box) and so did not trip, and says
// nothing about the watchdog when it was off. This is what tells an
// armed-but-starved run (the designed answer on a starved box) from a
// watchdog that was never armed, load-independently.
func TestExecWatchdogTimeoutNamesStarved(t *testing.T) {
	o := classify(withErrMarks, "TestBusy", nil, stopErr(true), "12s", "2s")
	if o.Class != clsTimeout {
		t.Fatalf("class %q (%s), want %q", o.Class, o.Reason, clsTimeout)
	}
	for _, want := range []string{"wall timeout 12s", "MANGOSIM_WATCHDOG=2s was armed and saw the step starved"} {
		if !strings.Contains(o.Reason, want) {
			t.Errorf("starved reason %q does not name %q", o.Reason, want)
		}
	}
	o = classify(withErrMarks, "TestBusy", nil, stopErr(false), "12s", "0s")
	if o.Class != clsTimeout || strings.Contains(o.Reason, "starved") {
		t.Errorf("unstarved, watchdog off: class %q reason %q, want a plain timeout with no starved clause", o.Class, o.Reason)
	}
	// Armed but unstarved: the note is earned by the starved suffix in the run
	// error, not by the knob being armed (an armed watchdog on a quiet box
	// simply never saw the window exceeded, and MANGOSIM_TIMEOUT stopped the run).
	o = classify(withErrMarks, "TestBusy", nil, stopErr(false), "12s", "2s")
	if o.Class != clsTimeout {
		t.Fatalf("armed, unstarved: class %q (%s), want %q", o.Class, o.Reason, clsTimeout)
	}
	if strings.Contains(o.Reason, "starved") || strings.Contains(o.Reason, "was armed") {
		t.Errorf("armed, unstarved reason %q: the starved note belongs to a starved step, not to an armed watchdog", o.Reason)
	}
}

// TestExecWatchdogOpts: MANGOSIM_WATCHDOG parses once at the edge (R3), is off
// by default (0), 0 turns it off, and a malformed or negative value is
// refused (fail closed).
func TestExecWatchdogOpts(t *testing.T) {
	getenv := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	o, err := execOptions(getenv(nil))
	if err != nil {
		t.Fatal(err)
	}
	if o.watchdog != 0 {
		t.Errorf("default watchdog %v, want 0 (off by default)", o.watchdog)
	}
	for v, want := range map[string]time.Duration{"0": 0, "250ms": 250 * time.Millisecond, "1h": time.Hour} {
		o, err := execOptions(getenv(map[string]string{"MANGOSIM_WATCHDOG": v}))
		if err != nil || o.watchdog != want {
			t.Errorf("MANGOSIM_WATCHDOG=%q: %v, %v; want %v, no error", v, o.watchdog, err, want)
		}
	}
	for _, v := range []string{"-1s", "fast", "5"} {
		if _, err := execOptions(getenv(map[string]string{"MANGOSIM_WATCHDOG": v})); err == nil || !strings.Contains(err.Error(), "MANGOSIM_WATCHDOG") {
			t.Errorf("MANGOSIM_WATCHDOG=%q: %v, want a MANGOSIM_WATCHDOG error", v, err)
		}
	}
}

// TestExecWatchdogReachesHostConfig: what a run actually carries is what
// hostConfig puts in host.Config — the parsed option and nothing else. An
// unset MANGOSIM_WATCHDOG must leave Watchdog 0 (off, R2: a run without the knob
// is exactly a run with it off), and a set value passes through unclamped at
// every scale (1ms below any plausible floor, 1h above any clamp): no default
// window may appear between the option and the host. Pure data over execOpts,
// so no wasm is built.
func TestExecWatchdogReachesHostConfig(t *testing.T) {
	getenv := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	for _, tc := range []struct {
		set  string // MANGOSIM_WATCHDOG as the environment holds it ("" = unset)
		want time.Duration
	}{
		{"", 0}, // unset: off, like every pre-watchdog run
		{"0", 0},
		{"1ms", time.Millisecond}, // small positive: no floor may raise it
		{"7.5s", 7500 * time.Millisecond},
		{"1h", time.Hour},
	} {
		env := map[string]string{}
		if tc.set != "" {
			env["MANGOSIM_WATCHDOG"] = tc.set
		}
		o, err := execOptions(getenv(env))
		if err != nil {
			t.Fatal(err)
		}
		cfg := (&execPlan{o: o, comp: host.DefaultCompiler()}).hostConfig(context.Background(), 7, nil, nil, nil)
		if cfg.Watchdog != tc.want {
			t.Errorf("MANGOSIM_WATCHDOG=%q: the run carries host.Config.Watchdog=%v, want %v (as parsed, 0 = off)", tc.set, cfg.Watchdog, tc.want)
		}
	}
}

// TestExecWatchdogReachesShrinkHostConfig: the twin of
// TestExecWatchdogReachesHostConfig for the re-run side — what a replay -exec
// or shrink -exec re-run carries is execRun.hostConfig, the same builder
// (execHostConfig) fed with the trace header's own values, so the watchdog a
// recorded trace re-arms is exactly the header's, at every scale, with no
// default window in between either. The header values go through
// headerWatchdog, the parse loadExecRun itself uses (not a copy of it), so
// its refusals — a negative or malformed value — are pinned here too. Pure
// data over the fields loadExecRun fills, so no wasm or trace is built.
func TestExecWatchdogReachesShrinkHostConfig(t *testing.T) {
	for _, tc := range []struct {
		set    string // Header.Exec["watchdog"] as the trace holds it ("" = absent)
		want   time.Duration
		refuse bool // refused by the header parse itself (fail closed)
	}{
		{"", 0, false}, // absent: an old trace recorded the watchdog off, and replays as it was recorded
		{"0", 0, false},
		{"1ms", time.Millisecond, false},
		{"7.5s", 7500 * time.Millisecond, false},
		{"1h", time.Hour, false},
		{"-1s", 0, true}, // negative: refused, never armed as a negative window
		{"abc", 0, true}, // not a duration: refused
	} {
		// The header is absent only when the key is not in it at all.
		h := host.Header{Exec: map[string]string{}}
		if tc.set != "" {
			h.Exec["watchdog"] = tc.set
		}
		wd, err := headerWatchdog(h)
		if tc.refuse {
			if err == nil || !strings.Contains(err.Error(), "watchdog") {
				t.Fatalf("Header.Exec[watchdog]=%q: %v, want a refusal naming the watchdog", tc.set, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("Header.Exec[watchdog]=%q: %v, want %v", tc.set, err, tc.want)
		}
		cfg := (&execRun{h: host.Header{Seed: 7}, watchdog: wd, comp: host.DefaultCompiler()}).hostConfig(context.Background(), nil, nil)
		if cfg.Watchdog != tc.want {
			t.Errorf("Header.Exec[watchdog]=%q: the re-run carries host.Config.Watchdog=%v, want %v (as parsed, 0 = off)", tc.set, cfg.Watchdog, tc.want)
		}
	}
}

// TestExecWatchdogOn: MANGOSIM_WATCHDOG armed (the default is off, which
// TestExecWatchdogOpts and TestExecClassify's golden cover): a busy loop is
// stopped by the 2s watchdog, well before the 15s MANGOSIM_TIMEOUT, and the test
// reports class watchdog. On a starved box (the step's thread under half the
// window's wall as CPU) the watchdog cannot trip by design; the run then
// waits out MANGOSIM_TIMEOUT and the reason must say the armed watchdog saw the
// step starved — anything else (a plain timeout, no note) is a knob that
// never reached the run. A watchdog stop returns no Result, so the seed has
// no trace, exactly as a wall timeout's seed.
func TestExecWatchdogOn(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, classifyDir))
	rc, out, rep := runExec(t, classifyDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_TIMEOUT": "15s", "MANGOSIM_WATCHDOG": "2s"}, "-test.run=^TestBusy$")
	tt := testByName(rep, "TestBusy")
	if rc != 1 || tt == nil || len(tt.Seeds) != 1 {
		t.Fatalf("exit %d, %+v, want exit 1 and TestBusy\n%s", rc, tt, out)
	}
	s := tt.Seeds[0]
	if s.Class == clsWatchdog && tt.Rollup == rollWatchdog && strings.Contains(s.Reason, "MANGOSIM_WATCHDOG=2s") {
		// tripped: the expected quiet-box answer
	} else if s.Class == clsTimeout && tt.Rollup == rollTimeout && strings.Contains(s.Reason, "saw the step starved") {
		t.Logf("box starved: the 2s watchdog's guard saw the step starved, so the run waited out MANGOSIM_TIMEOUT (the designed answer on an oversubscribed box): %s", s.Reason)
	} else {
		t.Fatalf("rollup %s, seed class %s (%s), want watchdog, or a timeout whose reason says the armed watchdog saw the step starved", tt.Rollup, s.Class, s.Reason)
	}
	if s.Trace != "" || s.Replay != "" {
		t.Errorf("a watchdog-stopped seed records a trace (%s) or replay (%s); it has no Result to write", s.Trace, s.Replay)
	}
}

// TestExecWatchdogOffIsTimeout: MANGOSIM_WATCHDOG=0 restores the pre-watchdog
// path: the same busy loop waits out MANGOSIM_TIMEOUT and is a timeout.
func TestExecWatchdogOffIsTimeout(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, classifyDir))
	rc, out, rep := runExec(t, classifyDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_TIMEOUT": "2s", "MANGOSIM_WATCHDOG": "0"}, "-test.run=^TestBusy$")
	tt := testByName(rep, "TestBusy")
	if rc != 1 || tt == nil || tt.Rollup != rollTimeout || tt.Seeds[0].Class != clsTimeout {
		t.Fatalf("exit %d, %+v, want exit 1 and a timeout rollup\n%s", rc, tt, out)
	}
	if !strings.Contains(tt.Seeds[0].Reason, "wall timeout 2s (MANGOSIM_TIMEOUT") {
		t.Errorf("reason %q, want the MANGOSIM_TIMEOUT wall timeout", tt.Seeds[0].Reason)
	}
}

// TestExecWatchdogVirtualLimitUnchanged: the watchdog only judges a step that
// runs without yielding; the vlimit fixture sleeps (a blocking host call
// yields), so with the watchdog armed at 1s its seeds still pass or reach
// MANGOSIM_VIRTUAL_LIMIT as timeouts, never watchdog.
func TestExecWatchdogVirtualLimitUnchanged(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, vlimitDir))
	rc, out, rep := runExec(t, vlimitDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:16", "MANGOSIM_VIRTUAL_LIMIT": "1m", "MANGOSIM_WATCHDOG": "1s"})
	tt := testByName(rep, "TestSometimesLong")
	if rc != 1 || tt == nil || len(tt.Seeds) != 16 {
		t.Fatalf("exit %d, %+v, want exit 1 and 16 seeds\n%s", rc, tt, out)
	}
	n := map[string]int{}
	for _, s := range tt.Seeds {
		n[s.Class]++
		if s.Class != clsPass && s.Class != clsTimeout {
			t.Errorf("seed %d: class %s (%s), want pass or the virtual-limit timeout", s.Seed, s.Class, s.Reason)
		}
		if s.Class == clsTimeout && !strings.Contains(s.Reason, "MANGOSIM_VIRTUAL_LIMIT") {
			t.Errorf("seed %d: timeout reason %q, want the virtual limit", s.Seed, s.Reason)
		}
	}
	if n[clsPass] == 0 || n[clsTimeout] == 0 {
		t.Fatalf("seed classes %v, want both pass and timeout (the fixture's random split)", n)
	}
	if tt.Rollup != rollTimeout {
		t.Errorf("rollup %s, want %s", tt.Rollup, rollTimeout)
	}
}

// spinWatchdogFloor is the least re-arm window TestExecWatchdogReplayAndShrink
// accepts: under it a window would sit at clock-granularity scale (the plan
// banned a 5ms window for exactly that, review r1 BLOCKING 2).
const spinWatchdogFloor = 10 * time.Millisecond

// TestExecWatchdogReplayAndShrink: the trace header's watchdog reaches a
// replay's and a shrink's re-run. The recorded run is a real spinwrite.TestSpin
// (a bounded fd_write spin that always fails, so it records a trace with a
// fault plan); the test rewrites only the header's watchdog key through the
// host's own header marshal — a mangosim-exec-written trace can never carry a
// watchdog that its own run tripped, because a watchdog stop leaves no Result
// and so no trace — with a window derived from the recorded run's own wall
// time (a quarter of it: the spin is one step, so the same work on any box
// this side of 4x faster still trips), and both commands then re-run the real
// guest with the knob armed: the replay is stopped with no trace to compare
// (exit 3, the message names the watchdog, never "reproduced"), and the
// shrinker refuses the run as not a failure (exit 2, "nothing to shrink"), so
// a watchdog hit is never chased. On a starved box (cpuShare over the host
// guard's 0.5) an armed watchdog cannot trip by design and the re-run would
// reproduce the recorded trace, so the test skips there, saying why.
func TestExecWatchdogReplayAndShrink(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, spinwriteDir))
	// builtAt is the instant the wasm build (a child `go test -c`) finished.
	// The guard's marks below must both come after it: the build's CPU is a
	// child process's and never shows in this process's rusage (RUSAGE_SELF),
	// so any of its wall inside the interval dilutes the ratio — round 1's
	// own interval bug, which review r2's m0-before-build mutant re-opens.
	builtAt := time.Now()
	// MANGOSIM_FAULTS=net gives the trace a fault plan (nothing is injected:
	// the fixture only writes), so mangosim shrink -exec accepts it.
	m0 := cpuMarkNow()
	if m0.wall.Before(builtAt) {
		t.Fatalf("starved-box guard: first mark %v is before the wasm build finished at %v: the interval must be the recording run alone (the build's wall would dilute the ratio while its CPU stays invisible to RUSAGE_SELF)", m0.wall, builtAt)
	}
	rc, out, rep := runExec(t, spinwriteDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_FAULTS": "net",
		"MANGOSIM_TIMEOUT": "30s", "MANGOSIM_WATCHDOG": "1m"}, "-test.run=^TestSpin$")
	m1 := cpuMarkNow()
	tt := testByName(rep, "TestSpin")
	if rc != 1 || tt == nil || len(tt.Seeds) != 1 || tt.Seeds[0].Trace == "" {
		t.Fatalf("exit %d, %+v, want exit 1 and TestSpin's recorded trace\n%s", rc, tt, out)
	}
	w := time.Duration(tt.Seeds[0].WallNS)
	// The starved-box guard: this process's CPU per wall time over ONE
	// interval, cpuMarkNow taken immediately before and after the recording
	// run (the run's own wasm compile and report write are inside the marks;
	// the test binary's build, before them, is not). The round-0 version
	// divided a CPU span that started before the wasm build by the guest
	// run's own WallNS alone, so the two sides covered different spans and
	// the ratio could not read under 0.5 (review r1 BLOCKING 2). Read like
	// the host watchdog's own starvation guard (host/watchdog.go
	// watchdogMinCPU, 0.5): under 0.5 the box gives this process less than
	// half the interval as CPU, the same starvation that keeps the guard's
	// watchdog from tripping, so the re-run below would reproduce the
	// recorded trace instead of being stopped.
	ratio, measured := cpuShare(m0, m1)
	if !measured {
		t.Fatalf("starved-box guard: no measurement over the %v recording run (unreadable marks, a non-positive wall or a negative CPU span): a healthy run must measure a share, not take the sentinel 1", m1.wall.Sub(m0.wall))
	}
	share := min(ratio, 1) // parallel CPU over one wall interval is a full share, not more
	if share < 0.5 {
		t.Skipf("box starved: cpu/wall=%.3f over the %v recording run, under the host watchdog's 0.5 guard, so an armed watchdog cannot trip and the re-run reproduces the recorded trace instead (rerun on an unloaded box)", ratio, m1.wall.Sub(m0.wall))
	}
	t.Logf("starved-box guard: cpu/wall=%.3f (measured) over the %v recording run (the recorded TestSpin run itself was %v wall)", ratio, m1.wall.Sub(m0.wall), w)
	window := w / 4
	if window < spinWatchdogFloor {
		t.Fatalf("TestSpin's whole run is only %v wall: the %v window would sit at clock-granularity scale (re-measure and lengthen the fixture's spin)", w, window)
	}
	t.Logf("recorded TestSpin run: %v wall, re-armed watchdog %v", w, window)
	trace := traceWithWatchdog(t, tt.Seeds[0].Trace, window.String())

	var so, se bytes.Buffer
	if rc := replayCmd([]string{trace}, &so, &se); rc != 3 {
		t.Errorf("replay exit %d, want 3 (no trace to compare)\nstdout:\n%s\nstderr:\n%s", rc, so.String(), se.String())
	}
	if msg := so.String(); !strings.Contains(msg, "watchdog") || !strings.Contains(msg, "no trace to compare") {
		t.Errorf("replay message does not name the watchdog and the missing trace:\n%s", msg)
	}

	so.Reset()
	se.Reset()
	plan := filepath.Join(t.TempDir(), "shrunk.json")
	if rc := shrinkCmd([]string{"-exec", trace, "-o", plan, "-budget", "10"}, &so, &se); rc != 2 {
		t.Errorf("shrink exit %d, want 2 (refused)\nstdout:\n%s\nstderr:\n%s", rc, so.String(), se.String())
	}
	if msg := se.String(); !strings.Contains(msg, clsWatchdog) || !strings.Contains(msg, "not a failure: nothing to shrink") {
		t.Errorf("shrink refusal does not name the watchdog class:\n%s", msg)
	}
	if _, err := os.Stat(plan); err == nil {
		t.Error("the shrinker wrote a plan for a watchdog run: it must refuse before shrinking")
	}
}

// TestExecWatchdogKeepsErrStopped: the run error of a watchdog stop still
// wraps host.ErrStopped (host.Run's contract), so existing callers that test
// for it keep working; the watchdog class comes from errors.As only.
func TestExecWatchdogKeepsErrStopped(t *testing.T) {
	err := wdErr()
	if !errors.Is(err, host.ErrStopped) {
		t.Error("a watchdog stop error does not wrap host.ErrStopped")
	}
	var wd *host.WatchdogError
	if !errors.As(err, &wd) || wd.Node != "n0" || wd.Step != 418 {
		t.Errorf("errors.As does not find the *WatchdogError: %v", err)
	}
}

// cpuMark is this process's CPU (user+sys) and the wall clock read together
// at one instant, so a share taken between two marks compares one interval on
// both of its sides.
type cpuMark struct {
	// cpu is the process's user+sys CPU at the mark.
	cpu time.Duration
	// wall is the wall clock at the mark.
	wall time.Time
	// ok is false when the rusage could not be read, so no share exists.
	ok bool
}

// cpuMarkNow takes a cpuMark of this process.
func cpuMarkNow() cpuMark {
	m := cpuMark{wall: time.Now()}
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return m
	}
	m.cpu = time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
	m.ok = true
	return m
}

// cpuShare is this process's CPU between two marks per the wall time between
// the same two marks, read like the host watchdog's starvation guard for the
// guest's thread (host/watchdog.go watchdogMinCPU, 0.5): under 0.5 the box
// gave the process less than half the interval as CPU. The two scales differ:
// cpuShare is process-wide (RUSAGE_SELF sums every thread of this process),
// while the guard it imitates reads the watched step's own OS thread alone
// (host/watchdog.go threadCPU), so the caller's skip at a process share of
// 0.5 fires at a per-thread share below the guard's 0.5 by whatever the
// process's other threads took: with G the guest thread's share and O the
// rest, G + O < 0.5 skips at G < 0.5 - O. The healthy box above, its guest
// pegging its one pinned thread (G = 1), puts the other threads at O =
// 0.03-0.09, so that boundary sits at a guest-thread share of about
// 0.41-0.47 — under the guard's own 0.5, never above it. The ratio is raw
// and may read above 1 — this process runs several threads, and a healthy
// GOMAXPROCS=2 box measures 1.03-1.09 CPU-seconds per wall-second over a
// recording run (review r2's probe), so the caller clamps it to 1 before the
// skip decision. Only what no interval can yield is cannot-measure —
// unreadable marks, a non-positive wall, a negative CPU span — and returns
// the sentinel share 1 with ok false, so a broken measurement can only lose
// the skip, never invent starvation.
func cpuShare(from, to cpuMark) (ratio float64, ok bool) {
	if !from.ok || !to.ok {
		return 1, false
	}
	cpu := to.cpu - from.cpu
	wall := to.wall.Sub(from.wall)
	if wall <= 0 || cpu < 0 {
		return 1, false
	}
	return float64(cpu) / float64(wall), true
}

// TestCPUShare pins cpuShare on synthetic marks: a quiet interval (all the
// wall as CPU) reads 1, half the CPU reads 0.5, a fully descheduled interval
// reads 0 (the skip case), and more CPU than wall reads the raw ratio above 1
// as a MEASURED value — this process runs several threads, and a healthy
// GOMAXPROCS=2 box measures 1.03-1.09 over a recording run (review r2), so
// the round-1 "more CPU than wall → cannot measure" arm swallowed every
// healthy run into the sentinel. Only unreadable marks, a non-positive wall
// and a negative CPU span are the sentinel (share 1, ok false). Every
// rejection row trips exactly one arm — its other marks are readable, its
// wall span positive and its CPU span non-negative — so dropping any one arm
// fails exactly its own row (review r2: the round-1 rows were masked, each
// tripping two arms at once).
func TestCPUShare(t *testing.T) {
	t0 := time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)
	// pair builds two readable marks dwall apart whose CPU differs by dcpu.
	pair := func(dcpu, dwall time.Duration) (cpuMark, cpuMark) {
		return cpuMark{cpu: 10 * time.Second, wall: t0, ok: true},
			cpuMark{cpu: 10*time.Second + dcpu, wall: t0.Add(dwall), ok: true}
	}
	quietFrom, quietTo := pair(200*time.Millisecond, 200*time.Millisecond)
	halfFrom, halfTo := pair(100*time.Millisecond, 200*time.Millisecond)
	idleFrom, idleTo := pair(0, 200*time.Millisecond)
	parallelFrom, parallelTo := pair(400*time.Millisecond, 200*time.Millisecond)
	for _, tc := range []struct {
		name     string
		from, to cpuMark
		want     float64 // the raw ratio; 1 for the sentinel rows
		measured bool    // false: the sentinel (cannot measure), not a value
	}{
		{"quiet: all the wall as CPU", quietFrom, quietTo, 1, true},
		{"half the CPU", halfFrom, halfTo, 0.5, true},
		{"idle: no CPU at all (the skip case)", idleFrom, idleTo, 0, true},
		{"parallel: more CPU than wall is measured, not a sentinel", parallelFrom, parallelTo, 2, true},
		{"sentinel: unreadable from-mark", cpuMark{wall: t0}, cpuMark{cpu: 100 * time.Millisecond, wall: t0.Add(200 * time.Millisecond), ok: true}, 1, false},
		{"sentinel: unreadable to-mark", cpuMark{wall: t0, ok: true}, cpuMark{cpu: 100 * time.Millisecond, wall: t0.Add(200 * time.Millisecond)}, 1, false},
		{"sentinel: zero wall", cpuMark{cpu: time.Second, wall: t0, ok: true}, cpuMark{cpu: 2 * time.Second, wall: t0, ok: true}, 1, false},
		{"sentinel: negative wall", cpuMark{cpu: time.Second, wall: t0.Add(100 * time.Millisecond), ok: true}, cpuMark{cpu: 1500 * time.Millisecond, wall: t0, ok: true}, 1, false},
		{"sentinel: negative CPU span", cpuMark{cpu: time.Second, wall: t0, ok: true}, cpuMark{cpu: 0, wall: t0.Add(time.Second), ok: true}, 1, false},
	} {
		got, measured := cpuShare(tc.from, tc.to)
		if math.Abs(got-tc.want) > 1e-9 || measured != tc.measured {
			t.Errorf("%s: cpuShare=(%g, measured=%v), want (%v, %v)", tc.name, got, measured, tc.want, tc.measured)
		}
	}
}
