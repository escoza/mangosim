package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var (
	yieldlongOnce sync.Once
	yieldlongWasm []byte
)

// yieldlongGuest builds testdata/yieldlong (long compute, a host call after
// every short slice).
func yieldlongGuest(t *testing.T) []byte {
	t.Helper()
	yieldlongOnce.Do(func() { yieldlongWasm = buildWasm(t, "./testdata/yieldlong") })
	if yieldlongWasm == nil {
		t.Fatal("testdata/yieldlong did not build (see the first test that built it)")
	}
	return yieldlongWasm
}

// wdCtx is a context that bounds a watchdog test run at d of wall time, so
// a watchdog that never fires fails the test instead of hanging it.
func wdCtx(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

// cpuAt is a fake per-thread CPU clock that advances at frac of wall time
// for every thread, so a test's verdict does not depend on how loaded the
// box is (R25).
func cpuAt(frac float64) func(int32) (time.Duration, error) {
	t0 := time.Now()
	return func(int32) (time.Duration, error) {
		return time.Duration(float64(time.Since(t0)) * frac), nil
	}
}

// cpuThen is cpuAt that switches from frac0 to frac1 d of wall time in: a
// starved phase followed by a spin phase on the same step, with no tick of
// the sampler in between to reset the window.
func cpuThen(d time.Duration, frac0, frac1 float64) func(int32) (time.Duration, error) {
	t0 := time.Now()
	return func(int32) (time.Duration, error) {
		w := time.Since(t0)
		if w <= d {
			return time.Duration(float64(w) * frac0), nil
		}
		return time.Duration(float64(d)*frac0 + float64(w-d)*frac1), nil
	}
}

// skipNoThreadClock skips a test that needs what only threadclock_linux.go
// has for an armed Config.Watchdog: off Linux the probe refuses the run
// (ErrWatchdogClock), and with an injected clock the guest goroutine records
// tid 0, so the sampler never judges a step.
func skipNoThreadClock(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("Config.Watchdog needs Linux's per-thread CPU clock and thread id")
	}
}

// warmSpin compiles the spin guest into comp for the fast or the reference
// path with a finishing run under a context, so a test's own wall deadline
// is not spent compiling (-race compiles about ten times slower). The
// once-per-process go build behind spinGuest happens before that deadline
// too: it is taken after the build, not before it.
func warmSpin(t *testing.T, comp *Compiler, fast bool) {
	t.Helper()
	wasm := spinGuest(t)
	c := spinCfg("never", wdCtx(t, 5*time.Minute))
	c.Compiler, c.Fast = comp, fast
	if _, err := Run(wasm, c); err != nil {
		t.Fatal(err)
	}
}

// warmCtx is wdCtx(t, d) for a run of wasm under c. It first compiles wasm
// for c's path and Compiler with a cancellable Ctx (WithCloseOnContextDone is
// part of the compile, sim.go:884), so d is not spent compiling: a cold
// -race compile of the kv guest on a loaded box took over a minute (review
// 1231), and warmSpin does the same for the spin guest.
func warmCtx(t *testing.T, wasm []byte, c Config, d time.Duration) context.Context {
	t.Helper()
	c.Ctx = wdCtx(t, 5*time.Minute)
	if err := Precompile(wasm, c); err != nil {
		t.Fatal(err)
	}
	return wdCtx(t, d)
}

// A guest that spins without a host call is stopped by the watchdog, long
// before Config.Ctx, with a *WatchdogError that names the step, on the fast
// and the reference path, and its runtime is not pooled.
func TestWatchdogTripsSpin(t *testing.T) {
	skipNoThreadClock(t)
	comp := privateCompiler(t)
	wasm := spinGuest(t)
	warmSpin(t, comp, true)
	warmSpin(t, comp, false)
	for _, tc := range []struct {
		at   string        // spinCfg -at: when the spin guest starts to spin
		virt time.Duration // virtual time the spinning step is entered at (WatchdogError.Virt)
		fast bool          // fast path; false = the reference path
	}{{"start", 0, true}, {"100ms", 100 * time.Millisecond, true}, {"start", 0, false}} {
		c := spinCfg(tc.at, wdCtx(t, 30*time.Second))
		c.Compiler, c.Fast = comp, tc.fast
		c.Watchdog, c.watchdogCPU = time.Second, cpuAt(1)
		before := poolLen(wasm, c)
		t0 := time.Now()
		r, err := Run(wasm, c)
		el := time.Since(t0)
		var wd *WatchdogError
		if r != nil || !errors.Is(err, ErrStopped) || !errors.As(err, &wd) {
			t.Fatalf("-at %s fast=%v: want ErrStopped and a *WatchdogError, no result; got %v %v", tc.at, tc.fast, r != nil, err)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("-at %s fast=%v: Config.Ctx stopped it, not the watchdog (%v after %v)", tc.at, tc.fast, err, el)
		}
		if el > 20*time.Second { // the TestCtxStopsSpinningGuest bound; -race is several times slower
			t.Errorf("-at %s fast=%v: stopping took %v", tc.at, tc.fast, el)
		}
		if !strings.HasPrefix(wd.Node, "n") || wd.Virt != tc.virt || wd.Step < 1 || wd.CPUFrac < watchdogMinCPU || wd.Wall < c.Watchdog {
			t.Fatalf("-at %s fast=%v: bad report %+v", tc.at, tc.fast, *wd)
		}
		if n := bytes.Count(wd.LastTrace, []byte("\n")); n < 1 || n > watchdogTailLines || !bytes.Contains(wd.LastTrace, []byte(wd.Node+" ")) {
			t.Fatalf("-at %s fast=%v: LastTrace has %d lines, want 1-%d naming %s:\n%s", tc.at, tc.fast, n, watchdogTailLines, wd.Node, wd.LastTrace)
		}
		if after := poolLen(wasm, c); tc.fast && after > before {
			t.Errorf("-at %s: the stopped runtime went back to the pool (%d -> %d)", tc.at, before, after)
		}
		t.Logf("-at %s fast=%v: %v after %v", tc.at, tc.fast, err, el.Round(time.Millisecond))
	}
}

// With the real per-thread CPU clock the watchdog either trips with the CPU
// share it measured on the spinning node's thread, or, on a box too loaded
// to give that thread half a core, leaves the stop to Config.Ctx and says
// the step was starved. Either outcome
// passes; a hard stop without the note means the sampler never judged.
func TestWatchdogRealCPU(t *testing.T) {
	skipNoThreadClock(t)
	comp := privateCompiler(t)
	warmSpin(t, comp, true)
	c := spinCfg("start", wdCtx(t, 8*time.Second))
	c.Compiler, c.Watchdog = comp, time.Second
	_, err := Run(spinGuest(t), c)
	var wd *WatchdogError
	switch {
	case errors.As(err, &wd) && wd.CPUFrac >= watchdogMinCPU:
		t.Logf("tripped: %v", err)
	case errors.Is(err, context.DeadlineExceeded) && strings.Contains(err.Error(), "(step starved: thread cpu/wall="):
		t.Logf("starved box: %v", err)
	default:
		t.Fatalf("want a watchdog trip or a starved hard stop, got %v", err)
	}
}

// When the step's thread is starved (it gets 10% of a core) the watchdog
// never trips; Config.Ctx stops the run and its error says why.
func TestWatchdogStarvedReason(t *testing.T) {
	skipNoThreadClock(t)
	comp := privateCompiler(t)
	warmSpin(t, comp, true)
	c := spinCfg("start", wdCtx(t, 2*time.Second))
	c.Compiler = comp
	c.Watchdog, c.watchdogCPU = 300*time.Millisecond, cpuAt(0.1)
	_, err := Run(spinGuest(t), c)
	var wd *WatchdogError
	if !errors.Is(err, ErrStopped) || !errors.Is(err, context.DeadlineExceeded) || errors.As(err, &wd) {
		t.Fatalf("want a Config.Ctx stop, no watchdog trip; got %v", err)
	}
	if !strings.Contains(err.Error(), "(step starved: thread cpu/wall=0.10 over the last ") {
		t.Fatalf("hard stop does not say the step was starved: %v", err)
	}
}

// A guest that runs far longer than Watchdog in total but yields every
// slice finishes normally: only a single step counts.
func TestWatchdogLongYieldingGuest(t *testing.T) {
	skipNoThreadClock(t)
	c := Config{
		RunSpec: RunSpec{
			Seed:   1,
			Nodes:  1,
			StopAt: time.Minute,
			Net:    DefaultNet(),
		},
		Harness: Harness{
			Fast:     true,
			Compiler: privateCompiler(t),
			Watchdog: 100 * time.Millisecond,
		},
	}
	c.Ctx = warmCtx(t, yieldlongGuest(t), c, time.Minute)
	t0 := time.Now()
	r, err := Run(yieldlongGuest(t), c)
	el := time.Since(t0)
	if err != nil || r == nil || !strings.HasPrefix(r.Final[0], "ok") {
		t.Fatalf("want a finished run, got %v (result %v)", err, r != nil)
	}
	if el < 3*c.Watchdog {
		t.Fatalf("vacuous: the guest ran %v, want over 3x Watchdog (%v)", el, c.Watchdog)
	}
	t.Logf("%d steps in %v with Watchdog %v", r.Steps, el.Round(time.Millisecond), c.Watchdog)
}

// A run that reaches StopAt ends with a Result, as without the watchdog.
func TestWatchdogVirtualLimit(t *testing.T) {
	skipNoThreadClock(t)
	c := Config{
		RunSpec: RunSpec{
			Seed:   1,
			Nodes:  1,
			StopAt: 300 * time.Millisecond,
			Net:    DefaultNet(),
			Args:   func(int) []string { return []string{"-rounds", "0"} },
		},
		Harness: Harness{
			Fast:     true,
			Compiler: privateCompiler(t),
			Watchdog: 100 * time.Millisecond,
		},
	}
	c.Ctx = warmCtx(t, yieldlongGuest(t), c, time.Minute)
	r, err := Run(yieldlongGuest(t), c)
	if err != nil || r == nil || r.VirtEnd != c.StopAt {
		t.Fatalf("want a Result ending at the virtual limit %v, got %v (result %v)", c.StopAt, err, r)
	}
}

// The sampler judges only a step in flight: after leave it never trips, and
// a step left running trips it with that step's number.
func TestWatchdogIdleBetweenSteps(t *testing.T) {
	var got error
	var mu sync.Mutex
	cancel := func(err error) { mu.Lock(); got = err; mu.Unlock() }
	n := &node{name: "n0.0", tid: 1}
	w := newWatchdog(40*time.Millisecond, cpuAt(1), cancel, &Sim{})
	w.enter(5, n)
	w.leave()
	time.Sleep(400 * time.Millisecond) // 10 periods with no step in flight
	w.halt()
	if w.trip != nil || got != nil {
		t.Fatalf("tripped with no step in flight: %v", w.trip)
	}
	w = newWatchdog(40*time.Millisecond, cpuAt(1), cancel, &Sim{})
	w.enter(6, n)
	select {
	case <-w.exited:
	case <-time.After(10 * time.Second):
		t.Fatal("a step left in flight did not trip in 10s")
	}
	mu.Lock()
	defer mu.Unlock()
	if w.trip == nil || w.trip.Step != 6 || got != error(w.trip) {
		t.Fatalf("want a trip on step 6 cancelled with it, got %v / %v", w.trip, got)
	}
}

// Armed or not, a run that finishes has the trace it has on the baseline
// (the TestSimnetUnchanged golden), also with a sampler that runs every
// millisecond and never trips (H1, R2).
func TestWatchdogSameHash(t *testing.T) {
	skipNoThreadClock(t)
	want, err := os.ReadFile("testdata/simnet-kv-hashes.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, arm := range []struct {
		name  string                             // the row, named in the failure message
		d     time.Duration                      // Config.Watchdog, wall
		cpu   func(int32) (time.Duration, error) // Config.watchdogCPU; nil = the real per-thread clock
		seeds int                                // seeds 1..seeds, a count; each is compared with the golden
	}{{"2s", 2 * time.Second, nil, 10}, {"1ms-starved", time.Millisecond, cpuAt(0.01), 30}} {
		var b strings.Builder
		for seed := uint64(1); seed <= uint64(arm.seeds); seed++ {
			c := cfg(seed, false, true)
			c.Ctx, c.Watchdog, c.watchdogCPU = warmCtx(t, guestWasm, c, time.Minute), arm.d, arm.cpu
			fmt.Fprintf(&b, "%d %s\n", seed, run(t, c).TraceHash)
		}
		if exp := strings.Join(strings.SplitAfter(string(want), "\n")[:arm.seeds], ""); b.String() != exp {
			t.Errorf("watchdog %s: simnet kv hashes moved:\n%s\nwant\n%s", arm.name, b.String(), exp)
		}
	}
}

// Config.Watchdog is refused before any side effect when negative or when
// no cancellable Config.Ctx can carry the stop (R22). checkWatchdog asks
// the clock last, so those refusals are the same where it cannot be read,
// as off Linux (threadclock_other.go): their rows run with such a clock.
// The armed row asks: Linux's clock reads and check() accepts; elsewhere
// the run is refused with ErrWatchdogClock, never silently off.
func TestWatchdogRequiresCtx(t *testing.T) {
	live := wdCtx(t, time.Minute)
	broken := func(int32) (time.Duration, error) { return 0, errors.New("clock that cannot be read") }
	armed := "" // check() accepts an armed config where the thread's clock reads (Linux)
	if runtime.GOOS != "linux" {
		armed = ErrWatchdogClock.Error() // elsewhere it is refused, never silently off
	}
	for _, tc := range []struct {
		d     time.Duration   // Config.Watchdog, wall; 0 = off
		ctx   context.Context // Config.Ctx; nil = none
		want  string          // a piece of check()'s refusal; "" = it accepts
		probe bool            // the row reaches checkWatchdog's clock probe: it reads the real clock; the others never read one
	}{
		{time.Second, nil, "needs a cancellable Config.Ctx", false},
		{time.Second, context.Background(), "needs a cancellable Config.Ctx", false},
		{-time.Second, live, "want 0 (off) or a positive wall time", false},
		{-time.Second, nil, "want 0 (off) or a positive wall time", false},
		{0, nil, "", false},
		{time.Second, live, armed, true},
	} {
		c := Config{RunSpec: RunSpec{Nodes: 1}, Harness: Harness{Watchdog: tc.d, Ctx: tc.ctx}}
		if !tc.probe {
			c.watchdogCPU = broken
		}
		err := c.check()
		if tc.want == "" {
			if err != nil {
				t.Fatalf("Watchdog %v ctx %v: check() = %v, want it accepted", tc.d, tc.ctx, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("Watchdog %v ctx %v: check() = %v, want a refusal with %q", tc.d, tc.ctx, err, tc.want)
		}
		if _, rerr := Run(nil, c); rerr == nil || rerr.Error() != err.Error() {
			t.Fatalf("Watchdog %v ctx %v: Run = %v, want the check error %v", tc.d, tc.ctx, rerr, err)
		}
	}
}

// The busy-loop rule, without a clock.
func TestWatchdogVerdictRule(t *testing.T) {
	s := time.Second
	for _, tc := range []struct {
		same          bool          // the step was in flight for the whole window
		cpu, wall     time.Duration // the thread's CPU in the window, and the window's length (wall)
		trip, starved bool          // the verdicts wanted
	}{
		{true, 990 * time.Millisecond, s, true, false},
		{true, 500 * time.Millisecond, s, true, false}, // the threshold trips
		{true, 499 * time.Millisecond, s, false, true},
		{true, 200 * time.Millisecond, s, false, true},
		{true, 2 * s, s, true, false}, // over the wall: still a trip
		{true, 0, s, false, true},     // the thread did not run: blocked or starved, never a trip
		{true, -s, s, false, true},    // a clock that went back: not a loop
		{false, 990 * time.Millisecond, s, false, false},
		{false, 200 * time.Millisecond, s, false, false},
		{true, s, 0, false, false},
	} {
		trip, starved := watchdogVerdict(tc.same, tc.cpu, tc.wall)
		if trip != tc.trip || starved != tc.starved {
			t.Errorf("verdict(%v, %v, %v) = %v, %v; want %v, %v", tc.same, tc.cpu, tc.wall, trip, starved, tc.trip, tc.starved)
		}
	}
}

func TestWatchdogTail(t *testing.T) {
	for _, tc := range []struct {
		in   string // the trace
		k    int    // lines kept from its end; count
		want string // what watchdogTail returns
	}{
		{"a\nb\nc\n", 2, "b\nc\n"},
		{"a\nb\nc\n", 3, "a\nb\nc\n"},
		{"a\nb\nc\n", 9, "a\nb\nc\n"},
		{"a\nb\nc", 1, "c"},
		{"a\nb\nc\n", 1, "c\n"},
		{"", 3, ""},
		{"a\n", 0, ""},
	} {
		if got := string(watchdogTail([]byte(tc.in), tc.k)); got != tc.want {
			t.Errorf("watchdogTail(%q, %d) = %q, want %q", tc.in, tc.k, got, tc.want)
		}
	}
	in := []byte("x\ny\n")
	out := watchdogTail(in, 1)
	in[2] = 'Z'
	if string(out) != "y\n" {
		t.Errorf("tail aliases the trace: %q", out)
	}
}

// The trip's tail is the last watchdogTailLines trace lines at the stop,
// ending at the stop's last line (WatchdogError.LastTrace). The trace here is
// hand-written with the stuck step's lines plus one later step's — the least
// the cancel window lets the scheduler run — so this pins the cap and the
// suffix; how many later steps can really land is pinned through the real
// sampler by TestWatchdogTripTailHoldsEveryLaterStep, because the bound is
// the cap, not a count of steps.
func TestWatchdogTripTailBound(t *testing.T) {
	s := &Sim{now: int64(500 * time.Millisecond)}
	w := &watchdog{sim: s, stop: make(chan struct{}), exited: make(chan struct{})}
	s.wch.wd = w
	close(w.exited)            // the sampler has already returned; its trip is what it left
	for i := 1; i <= 40; i++ { // more lines than the tail keeps
		fmt.Fprintf(&s.trace, "0.000000500 n0.0 stuck line %d\n", i)
	}
	// the one later step the cancel can let the scheduler run
	s.trace.WriteString("0.000000750 n1.0 later spawn\n0.000000750 n1.0 later poll\n")
	w.trip = &WatchdogError{Step: 40, Node: "n0.0", Virt: 500 * time.Millisecond}
	if note := s.stopWatchdog(); note != "" {
		t.Fatalf("a trip must not add the starved note, got %q", note)
	}
	lines := strings.Split(strings.TrimSuffix(string(w.trip.LastTrace), "\n"), "\n")
	if len(lines) > watchdogTailLines {
		t.Fatalf("the tail holds %d lines, want at most watchdogTailLines=%d", len(lines), watchdogTailLines)
	}
	for _, ln := range lines {
		if !strings.HasPrefix(ln, "0.000000500 n0.0 ") && !strings.HasPrefix(ln, "0.000000750 n1.0 ") {
			t.Fatalf("tail line %q is neither the stuck step's nor the one later step's:\n%s", ln, w.trip.LastTrace)
		}
	}
	if !strings.HasSuffix(string(w.trip.LastTrace), "0.000000750 n1.0 later poll\n") {
		t.Fatalf("the tail does not end at the stop's last line:\n%s", w.trip.LastTrace)
	}
}

// watchdogTripRacingScheduler drives the real sampler to a trip on step 5 of
// n0.0, entered at virtual 500ms, and — inside the trip tick's CPU read,
// after readStep has taken its triple and before the cancel — lets a fake
// scheduler finish step 5 and run `later` more steps that alternate nodes,
// each with lines trace lines, leaving the last in flight. That is the real
// cancel window: the stuck step yields before the sampler has cancelled,
// every done-check the loop makes passes, and the scheduler runs freely
// until it observes the stop.
func watchdogTripRacingScheduler(t *testing.T, later, lines int) *watchdog {
	t.Helper()
	s := &Sim{now: int64(500 * time.Millisecond)}
	nodes := []*node{{name: "n0.0", tid: 11}, {name: "n1.0", tid: 12}}
	var calls atomic.Int32
	t0 := time.Now()
	var w *watchdog
	clock := func(int32) (time.Duration, error) {
		if calls.Add(1) == 2 { // the judging read of the stuck step's window
			for i := 0; i < 3; i++ {
				fmt.Fprintf(&s.trace, "%d n0.0 stuck %d\n", s.now, i)
			}
			w.leave()
			for k := 6; k < 6+later; k++ {
				s.now += int64(10 * time.Millisecond)
				w.enter(k, nodes[k%2])
				for i := 0; i < lines; i++ {
					fmt.Fprintf(&s.trace, "%d %s later step %d line %d\n", s.now, nodes[k%2].name, k, i)
				}
				if k < 5+later {
					w.leave()
				}
			}
		}
		return 2 * time.Since(t0), nil
	}
	w = newWatchdog(20*time.Millisecond, clock, func(error) {}, s)
	s.wch.wd = w
	w.enter(5, nodes[0])
	select {
	case <-w.exited:
	case <-time.After(10 * time.Second):
		t.Fatal("no trip in 10s")
	}
	s.stopWatchdog() // the completion the run's return path performs
	return w
}

// The trip report's Node and Virt are the judging tick's own consistent
// triple, not a re-read of the atomics when the error is built: inside the
// trip tick's CPU read the fake scheduler finished the stuck step and
// entered later steps of the other node at later virtual times, so w.node
// and w.virt hold the last of those, not step 5's, at the build site.
func TestWatchdogTripTripleNotReread(t *testing.T) {
	w := watchdogTripRacingScheduler(t, 4, 2) // step 9 of n1.0 is in flight at the trip
	e := w.trip
	if e == nil {
		t.Fatal("no trip")
	}
	if e.Step != 5 || e.Node != "n0.0" || e.Virt != 500*time.Millisecond {
		t.Fatalf("the trip is not the stuck step's own triple (5, n0.0, 500ms): %+v", *e)
	}
}

// The LastTrace bound is the cap, not a step count (WatchdogError.LastTrace,
// the docs' old "up to one later step" was wrong): with the scheduler running
// freely inside the trip tick, the tail holds the lines of several later
// steps — and never more than watchdogTailLines lines, ending at the stop's
// last line.
func TestWatchdogTripTailHoldsEveryLaterStep(t *testing.T) {
	// 5 later steps x 10 lines + 3 stuck lines = 53 written, over the cap of
	// 32, so the tail is exactly the last watchdogTailLines lines.
	w := watchdogTripRacingScheduler(t, 5, 10)
	steps := map[string]bool{}
	for _, ln := range strings.Split(strings.TrimSuffix(string(w.trip.LastTrace), "\n"), "\n") {
		if i := strings.Index(ln, "later step "); i >= 0 {
			steps[strings.Fields(ln[i:])[2]] = true
		}
	}
	if len(steps) < 3 {
		t.Fatalf("the tail holds lines of only %d later steps (%v); the bound is the cap, not one step:\n%s", len(steps), steps, w.trip.LastTrace)
	}
	if n := strings.Count(string(w.trip.LastTrace), "\n"); n != watchdogTailLines {
		t.Fatalf("the tail holds %d lines, want exactly the cap watchdogTailLines=%d", n, watchdogTailLines)
	}
	if !strings.HasSuffix(string(w.trip.LastTrace), fmt.Sprintf("%d n0.0 later step 10 line 9\n", int64(550*time.Millisecond))) {
		t.Fatalf("the tail does not end at the stop's last line:\n%s", w.trip.LastTrace)
	}
}

// readStep returns the step in flight as one consistent triple: while a
// scheduler goroutine hammers enter/leave (each enter publishing a new node
// and entry virtual time before its step number, leave resetting it), the
// reader never sees a step paired with another step's node or entry time.
// The hammer runs the steps in pairs, two steps of one node then two of the
// other, so back-to-back steps of the same node are covered too (the node
// stays, the entry virtual time still moves per step). Reading the two
// atomics in either order without the re-check — how the sampler read them
// before the fix, and how the completion read the node at stop time — tears
// under the same hammer.
func TestWatchdogReadStepConsistent(t *testing.T) {
	s := &Sim{}
	w := &watchdog{sim: s, stop: make(chan struct{}), exited: make(chan struct{})}
	nodes := []*node{{name: "n0.0"}, {name: "n1.0"}}
	nodeOf := func(st int64) *node { return nodes[int(st/2)%2] }
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // the scheduler: steps 2j+1 and 2j+2 of nodes[j%2], entered at virtual 100+i ns
		defer wg.Done()
		for i := 1; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			s.now = int64(100 + i)
			w.enter(i, nodeOf(int64(i)))
			w.leave()
		}
	}()
	defer wg.Wait()
	defer close(stop)
	seen := 0
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		st, n, virt := w.readStep()
		if st == 0 {
			continue // scheduler holds control, or the read tore: no step to judge
		}
		seen++
		if n != nodeOf(st) || virt != int64(100+int(st)) {
			t.Fatalf("readStep returned a torn triple: step %d, node %s, virt %dns; want node %s, virt %dns", st, n.name, virt, nodeOf(st).name, 100+int(st))
		}
	}
	// The floor is low on purpose: the count is load-bound (a -race reader on
	// a busy box managed only ~1.3k/ms-scaled reads), and even a handful of
	// confirmed triples exercises the re-check the mutants drop (each read is
	// a chance to tear, and a slow reader is a wider window, not a smaller
	// one) (R25).
	if seen < 50 {
		t.Fatalf("vacuous: only %d consistent reads of a step in flight in 500ms", seen)
	}
}

// hostSection pauses the step in flight and its resume func re-publishes the
// same step, still entered at the step's own virtual time (resumeStep stores
// only the step): readStep is 0 while the section holds — the sampler never
// judges host work as the guest's — and after the resume it returns the same
// (step, node, entry virt) triple as before the section.
func TestWatchdogHostSectionResumeKeepsEntryVirt(t *testing.T) {
	s := &Sim{now: int64(500 * time.Millisecond)}
	w := &watchdog{sim: s}
	n := &node{name: "n0.0", tid: 11}
	w.enter(5, n)
	st, en, virt := w.readStep()
	if st != 5 || en != n || virt != int64(500*time.Millisecond) {
		t.Fatalf("before the section: readStep = (%d, %v, %dns); want (5, n0.0, 500ms)", st, en, virt)
	}
	resume := w.hostSection()
	if st2, _, _ := w.readStep(); st2 != 0 {
		t.Fatalf("the section did not pause the step: readStep = %d, want 0", st2)
	}
	resume()
	if st3, en3, virt3 := w.readStep(); st3 != 5 || en3 != n || virt3 != int64(500*time.Millisecond) {
		t.Fatalf("after the resume: readStep = (%d, %v, %dns); want the pre-section triple (5, n0.0, 500ms)", st3, en3, virt3)
	}
}

// hostSection with nothing to pause (no step in flight, or one an outer
// section already paused) hands back a resume that must touch no step: one
// that stored the step it read (0) would leave a step entered while it is
// held, or the outer section's step once the outer resume ran, paused for
// the rest of its run, so the sampler never judges it. With a step in
// flight, the first one included, it pauses that step and resumes exactly it.
func TestWatchdogHostSectionNothingToPause(t *testing.T) {
	n := &node{name: "n0.0", tid: 11}
	for _, tc := range []struct {
		name string                          // the case, and the subtest's name
		run  func(t *testing.T, w *watchdog) // the sections and resumes in call order, with what each must leave in flight
	}{
		{"nothing in flight", func(t *testing.T, w *watchdog) {
			noop := w.hostSection()
			w.enter(7, n)
			noop()
			wantInFlight(t, w, 7, n)
		}},
		{"first step", func(t *testing.T, w *watchdog) {
			w.enter(1, n)
			resume := w.hostSection()
			wantInFlight(t, w, 0, nil)
			resume()
			wantInFlight(t, w, 1, n)
		}},
		{"nested, outer resumed first", func(t *testing.T, w *watchdog) {
			w.enter(5, n)
			outer, inner := w.hostSection(), w.hostSection()
			outer()
			inner()
			wantInFlight(t, w, 5, n)
		}},
		{"nested, inner resumed first", func(t *testing.T, w *watchdog) {
			w.enter(5, n)
			outer, inner := w.hostSection(), w.hostSection()
			inner()
			wantInFlight(t, w, 0, nil)
			outer()
			wantInFlight(t, w, 5, n)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.run(t, &watchdog{sim: &Sim{now: int64(100 * time.Millisecond)}})
		})
	}
}

// wantInFlight fails unless readStep returns step st on n, entered at virtual
// 100ms (st 0 and n nil: readStep's nothing in flight, (0, nil, 0)).
func wantInFlight(t *testing.T, w *watchdog, st int64, n *node) {
	t.Helper()
	var virt int64
	if n != nil {
		virt = int64(100 * time.Millisecond)
	}
	if gs, gn, gv := w.readStep(); gs != st || gn != n || gv != virt {
		t.Fatalf("in flight: step %d on %v, entered at %dns; want step %d on %v, entered at %dns", gs, gn, gv, st, n, virt)
	}
}

// A trip after a host section reports the step's entry Virt, not the time the
// section ended: the sampler sees no step while the section holds (three
// periods below, so at least one tick lands in it), and the step it judges
// after the resume is the same step, entered when it was (#588 mutant m8:
// a resumeStep that zeroed virt passed the whole Watchdog|Hunt set).
func TestWatchdogTripAfterHostSectionReportsEntryVirt(t *testing.T) {
	s := &Sim{now: int64(500 * time.Millisecond)}
	var tripped error
	w := newWatchdog(20*time.Millisecond, cpuAt(1), func(e error) { tripped = e }, s)
	s.wch.wd = w
	w.enter(5, &node{name: "n0.0", tid: 11})
	resume := w.hostSection()
	time.Sleep(60 * time.Millisecond)
	select {
	case <-w.exited:
		t.Fatalf("the sampler tripped (or stopped) during the host section: %v", w.trip)
	default:
	}
	resume()
	select {
	case <-w.exited:
	case <-time.After(10 * time.Second):
		t.Fatal("the step resumed after a host section did not trip in 10s")
	}
	if w.trip == nil || w.trip.Step != 5 || w.trip.Node != "n0.0" || w.trip.Virt != 500*time.Millisecond {
		t.Fatalf("the trip is not the resumed step's own triple (5, n0.0, entry virt 500ms): %+v", w.trip)
	}
	if tripped != error(w.trip) {
		t.Fatalf("the run was not cancelled with the trip: %v / %v", tripped, w.trip)
	}
}

// With Watchdog 0 no sampler goroutine runs during a run; armed, one does
// (the positive control, so the check cannot pass vacuously).
func TestWatchdogOffNoSampler(t *testing.T) {
	skipNoThreadClock(t)
	comp := privateCompiler(t)
	wasm := spinGuest(t)
	warmSpin(t, comp, true)
	for _, d := range []time.Duration{0, time.Minute} {
		c := spinCfg("start", wdCtx(t, 1500*time.Millisecond))
		c.Compiler, c.Watchdog = comp, d
		done := make(chan error, 1)
		go func() { _, err := Run(wasm, c); done <- err }()
		time.Sleep(500 * time.Millisecond)
		buf := make([]byte, 1<<20)
		buf = buf[:runtime.Stack(buf, true)]
		err := <-done
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Watchdog %v: want the Config.Ctx stop, got %v", d, err)
		}
		if has := bytes.Contains(buf, []byte("host.(*watchdog).run")); has != (d > 0) {
			t.Fatalf("Watchdog %v: sampler goroutine running = %v, want %v", d, has, d > 0)
		}
	}
}

// A stuck step trips within about one window plus one tick of Watchdog: with
// the ticker at Watchdog/4 the fifth tick judges the first full window. A
// sampler that only ticks every Watchdog first sees the step a whole period
// late, and the run takes closer to 2x Watchdog (review 1216 B4 O6). The
// bound leaves room for the stop's unwind under load and -race (observed
// 1.25-1.6s here; the mutant sits past 2s).
func TestWatchdogTripsWithinWindow(t *testing.T) {
	skipNoThreadClock(t)
	comp := privateCompiler(t)
	warmSpin(t, comp, true)
	c := spinCfg("start", wdCtx(t, 30*time.Second))
	c.Compiler, c.Watchdog, c.watchdogCPU = comp, time.Second, cpuAt(1)
	t0 := time.Now()
	_, err := Run(spinGuest(t), c)
	el := time.Since(t0)
	var wd *WatchdogError
	if !errors.As(err, &wd) {
		t.Fatalf("want a watchdog trip, got %v after %v", err, el)
	}
	if el > 1800*time.Millisecond {
		t.Errorf("trip took %v, want within ~1.25x Watchdog (one window plus one tick)", el)
	}
	if wd.Wall > 1300*time.Millisecond {
		t.Errorf("trip window %v, want ~Watchdog (one fresh window)", wd.Wall)
	}
}

// A starved window does not dilute the next one: a step starved for seconds
// and then spinning trips about one window after the spin starts, with the
// starved time in neither the trip's window nor the report. Without the
// reset the CPU delta spans the starved phase too and the trip comes far
// later, if at all (review 1216 B4 O1).
func TestWatchdogWindowResetsAfterStarved(t *testing.T) {
	skipNoThreadClock(t)
	comp := privateCompiler(t)
	warmSpin(t, comp, true)
	c := spinCfg("start", wdCtx(t, 30*time.Second))
	c.Compiler = comp
	c.Watchdog = 300 * time.Millisecond
	c.watchdogCPU = cpuThen(2*time.Second, 0.1, 1.0)
	t0 := time.Now()
	_, err := Run(spinGuest(t), c)
	el := time.Since(t0)
	var wd *WatchdogError
	if !errors.As(err, &wd) {
		t.Fatalf("want a trip after the starved phase, got %v after %v", err, el)
	}
	if wd.Wall > 600*time.Millisecond {
		t.Errorf("trip window %v spans the starved phase, want one fresh window", wd.Wall)
	}
	if el > 3*time.Second {
		t.Errorf("trip took %v; the starved phase was 2s and a window 0.3s", el)
	}
}

// The starved note describes the step in flight: a new step clears it, or a
// Config.Ctx stop on a later, healthy step reports a stale "step starved"
// (review 1216 B4 O2).
func TestWatchdogStarvedNoteClearedOnStepChange(t *testing.T) {
	w := newWatchdog(200*time.Millisecond, cpuAt(0.1), func(error) {}, &Sim{})
	w.enter(1, &node{name: "n0.0", tid: 1})
	time.Sleep(500 * time.Millisecond) // two full starved windows on step 1
	w.leave()
	w.enter(2, &node{name: "n0.0", tid: 1})
	time.Sleep(60 * time.Millisecond) // less than one window on step 2
	w.halt()
	if w.trip != nil {
		t.Fatalf("tripped on a starved step: %v", w.trip)
	}
	if w.starvedWall != 0 || w.starvedFrac != 0 {
		t.Fatalf("the starved note outlived step 1: frac=%v wall=%v", w.starvedFrac, w.starvedWall)
	}
}

// An error return after arming (a failing preload) still stops the sampler:
// the deferred halt is the only thing that runs it down (review 1216 B4 O3).
func TestWatchdogEarlyErrorStopsSampler(t *testing.T) {
	skipNoThreadClock(t)
	comp := privateCompiler(t)
	warmSpin(t, comp, true)
	c := spinCfg("start", wdCtx(t, time.Minute))
	c.Compiler, c.Watchdog = comp, 50*time.Millisecond
	// A file "a" makes the child path "a/b" an ENOTDIR the preload refuses.
	c.Files = []File{{Path: "a", Data: []byte("x")}, {Path: "a/b", Data: []byte("x")}}
	if _, err := Run(spinGuest(t), c); err == nil || !strings.Contains(err.Error(), "preload") {
		t.Fatalf("want the preload error, got %v", err)
	}
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	if bytes.Contains(buf, []byte("host.(*watchdog).run")) {
		t.Fatal("the sampler goroutine is still running after the failed run")
	}
}

// clone drops the source run's sampler: a fork (whose Watchdog may be 0)
// must not keep, or stop on, another run's (review 1216 B4 O4).
func TestWatchdogCloneDropsSampler(t *testing.T) {
	s := &Sim{}
	s.wch.wd = &watchdog{}
	if c := s.clone(); c.wch.wd != nil {
		t.Fatal("clone kept the source run's watchdog sampler")
	}
}

// A fork from a snapshot of an armed run runs its own run: forked with the
// watchdog off it equals a fork of an unarmed snapshot, and neither leaves a
// sampler behind (review 1216 B4 O4).
func TestWatchdogForkFromArmedSnapshot(t *testing.T) {
	var traces [][]byte
	for _, arm := range []bool{false, true} {
		c := cfg(2, false, true)
		c.Fast = true
		c.Ctx = warmCtx(t, guestWasm, c, time.Minute)
		c.Branch = &Branch{At: 300 * time.Millisecond, Keep: true}
		if arm {
			c.Watchdog, c.watchdogCPU = 50*time.Millisecond, cpuAt(0.01) // starved: never trips
		}
		sn, err := TakeSnapshot(guestWasm, c)
		if err != nil {
			t.Fatalf("armed=%v: %v", arm, err)
		}
		var r *Result
		if arm {
			r, err = sn.ForkWith(0, nil, func(nc *Config) { nc.Watchdog = 0 })
		} else {
			r, err = sn.Fork(0, nil)
		}
		if err != nil || r == nil {
			t.Fatalf("armed=%v: %v (result %v)", arm, err, r != nil)
		}
		traces = append(traces, r.Trace)
	}
	traceDiff(t, "fork of an armed snapshot (watchdog off) vs an unarmed one", traces[1], traces[0])
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	if n := bytes.Count(buf, []byte("host.(*watchdog).run")); n != 0 {
		t.Fatalf("%d sampler goroutines left after the forks", n)
	}
}

// ForkWith validates what adjust set with the same checks Run uses
// (checkForkAdjust): a negative Watchdog and an armed one without a
// cancellable Ctx are both refused (review 1216 B3).
func TestWatchdogForkAdjustValidated(t *testing.T) {
	c := cfg(2, false, true)
	c.Fast = true
	c.Ctx = warmCtx(t, guestWasm, c, time.Minute)
	c.Branch = &Branch{At: 300 * time.Millisecond, Keep: true}
	sn, err := TakeSnapshot(guestWasm, c)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string        // the row
		adj  func(*Config) // ForkWith's adjust
		want string        // a fragment of the refusal
	}{
		{"negative", func(nc *Config) { nc.Watchdog = -time.Second }, "want 0 (off) or a positive wall time"},
		{"armed without Ctx", func(nc *Config) { nc.Ctx = nil; nc.Watchdog = time.Second }, "needs a cancellable Config.Ctx"},
	} {
		if _, err := sn.ForkWith(0, nil, tc.adj); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: ForkWith = %v, want it refused with %q", tc.name, err, tc.want)
		}
	}
}

// A child module compiled inside a step is host work, not the guest's: with
// the watchdog armed far under the compile time (exectest exec'ing a
// different wasm from its disk, so the compile is a real one), the run
// finishes and its trace equals the unarmed run's (review 1216 B1: the
// compile was counted as the guest's and tripped).
func TestWatchdogChildCompileExcluded(t *testing.T) {
	skipNoThreadClock(t)
	base := procCfg(9, "diskwasm")
	base.Env = []string{"PATH=/bin"}
	base.Files = []File{{Path: "bin", Dir: true}, {Path: "bin/tool.wasm", Data: yieldlongGuest(t)}}
	var traces [][]byte
	for _, arm := range []bool{false, true} {
		c := base
		c.Compiler = privateCompiler(t) // its own cache, so the armed run's child compile is not a hit
		// Warm the parent only: the child's compile stays in the run.
		c.Ctx = warmCtx(t, execWasm(t), c, 2*time.Minute)
		if arm {
			c.Watchdog = 100 * time.Millisecond
		}
		t0 := time.Now()
		r := procRun(t, c)
		if !strings.Contains(string(r.Trace), `RESULT diskwasm "FINAL ok`) {
			t.Fatalf("armed=%v: the child did not run:\n%s", arm, r.Trace)
		}
		t.Logf("armed=%v run took %v", arm, time.Since(t0).Round(time.Millisecond))
		traces = append(traces, r.Trace)
	}
	traceDiff(t, "armed child compile vs unarmed", traces[1], traces[0])
}
