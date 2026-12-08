package main

// The exec side of the D4 watchdog: a
// run the host watchdog stopped is class watchdog, not timeout; the knob is
// MANGOSIM_WATCHDOG (default off, 0 = off); it is recorded in the trace header
// and re-armed by replay and shrink; a run the watchdog stops is never
// "reproduced" by a replay and never chased by the shrinker. The tests are
// load-independent (R25): the class and reason tests are unit tests on
// classify, and the guest-driving tests run an infinite busy loop (TestBusy)
// whose outcome does not race a finite spin against wall time: on any box
// that gives the guest thread half a core within the timeout, the watchdog
// trips (and replay and shrink see it and refuse); on an oversubscribed box,
// the host guard's designed answer is a timeout whose reason names the
// starved step, which TestExecWatchdogOn logs and TestExecWatchdogReplayAndShrink
// skips with.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
		cfg := (&execPlan{o: o, comp: host.DefaultCompiler()}).hostConfig(context.Background(), host.CrashSeeded, 7, nil, nil, nil)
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
		cfg := (&execRun{h: host.Header{Seed: 7}, watchdog: wd, comp: host.DefaultCompiler()}).hostConfig(context.Background(), host.CrashSeeded, nil, nil)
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

// TestExecWatchdogReplayAndShrink: the trace header's watchdog reaches a
// replay's and a shrink's re-run. The test records a real classify.TestFail
// run (which finishes immediately and records a trace with a fault plan under
// MANGOSIM_FAULTS=net), then retargets the trace header through the host's own
// header marshal — a mangosim-exec-written trace can never carry a watchdog
// that its own run tripped, because a watchdog stop leaves no Result and so
// no trace — to classify.TestBusy (an infinite busy loop) with an armed 200ms
// watchdog and an 8s wall timeout. Because TestBusy never exits on its own,
// the re-run cannot outrun the watchdog regardless of CPU speed or recording
// wall jitter: on any box that gives the guest thread half a core within 8s,
// replay is stopped with no trace to compare (exit 3, naming the watchdog,
// never "reproduced"), and shrink refuses the run as not a failure (exit 2,
// "nothing to shrink", no plan written). On an oversubscribed box where the
// guest thread stays under 0.5 cpu/wall for the whole 8s, the host guard's
// designed answer is a timeout whose reason says the armed watchdog saw the
// step starved, and the test skips with that message.
func TestExecWatchdogReplayAndShrink(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, classifyDir))
	// MANGOSIM_FAULTS=net gives the trace a fault plan (nothing is injected:
	// TestFail makes no net calls), so mangosim shrink -exec accepts it.
	rc, out, rep := runExec(t, classifyDir, wasm, map[string]string{
		"MANGOSIM_SEEDS":    "1:1",
		"MANGOSIM_FAULTS":   "net",
		"MANGOSIM_TIMEOUT":  "30s",
		"MANGOSIM_WATCHDOG": "1m",
	}, "-test.run=^TestFail$")
	tt := testByName(rep, "TestFail")
	if rc != 1 || tt == nil || len(tt.Seeds) != 1 || tt.Seeds[0].Trace == "" {
		t.Fatalf("exit %d, %+v, want exit 1 and TestFail's recorded trace\n%s", rc, tt, out)
	}
	trace := traceForWatchdogTest(t, tt.Seeds[0].Trace, "TestFail", "TestBusy", "8s", "200ms")

	var so, se bytes.Buffer
	if rc := replayCmd([]string{trace}, &so, &se); rc != 3 {
		t.Errorf("replay exit %d, want 3 (no trace to compare)\nstdout:\n%s\nstderr:\n%s", rc, so.String(), se.String())
	}
	msg := so.String()
	if strings.Contains(msg, "saw the step starved") {
		t.Skipf("box starved during replay: %s", strings.TrimSpace(msg))
	}
	if !strings.Contains(msg, "watchdog") || !strings.Contains(msg, "no trace to compare") {
		t.Errorf("replay message does not name the watchdog and the missing trace:\n%s", msg)
	}
	if strings.Contains(msg, "reproduced") {
		t.Errorf("replay message must never say reproduced on a watchdog run:\n%s", msg)
	}
	t.Logf("replay: %s", strings.TrimSpace(msg))

	so.Reset()
	se.Reset()
	plan := filepath.Join(t.TempDir(), "shrunk.json")
	if rc := shrinkCmd([]string{"-exec", trace, "-o", plan, "-budget", "10"}, &so, &se); rc != 2 {
		t.Errorf("shrink exit %d, want 2 (refused)\nstdout:\n%s\nstderr:\n%s", rc, so.String(), se.String())
	}
	smsg := se.String()
	if strings.Contains(smsg, "saw the step starved") {
		t.Skipf("box starved during shrink: %s", strings.TrimSpace(smsg))
	}
	if !strings.Contains(smsg, clsWatchdog) || !strings.Contains(smsg, "not a failure: nothing to shrink") {
		t.Errorf("shrink refusal does not name the watchdog class:\n%s", smsg)
	}
	if _, err := os.Stat(plan); err == nil {
		t.Error("the shrinker wrote a plan for a watchdog run: it must refuse before shrinking")
	}
	t.Logf("shrink: %s", strings.TrimSpace(smsg))
}

// traceForWatchdogTest retargets a recorded trace file from fromTest to toTest
// with the given timeout and watchdog durations through the host's own header
// marshal, so replay and shrink run toTest under those limits with the
// recorded wasm, mount and fault plan.
func traceForWatchdogTest(t *testing.T, trace, fromTest, toTest, timeout, watchdog string) string {
	t.Helper()
	b := readTraceBytes(t, trace)
	h, body, err := host.ReadTraceFile(b, host.TraceForRerun)
	if err != nil {
		t.Fatal(err)
	}
	h.Target = "exec:" + toTest
	h.Exec["test"] = toTest
	h.Exec["timeout"] = timeout
	h.Exec["watchdog"] = watchdog
	if h.Plan != nil {
		h.Plan.Target = h.Target
	}
	args := slices.Clone(h.Args)
	replaced := false
	for i, a := range args {
		if a == "-test.run=^"+fromTest+"$" {
			args[i] = "-test.run=^" + toTest + "$"
			replaced = true
		}
	}
	if !replaced {
		t.Fatalf("trace %s: no -test.run=^%s$ arg in %q", trace, fromTest, h.Args)
	}
	h.Args = args
	p := filepath.Join(t.TempDir(), "trace.txt")
	if err := os.WriteFile(p, h.Marshal(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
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
