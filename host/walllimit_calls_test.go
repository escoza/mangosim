package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tetratelabs/wazero/sys"
)

// Config.WallLimitCalls (host/SPEC.md, Determinism): rows H1 to H5. The
// rows that can spin run in a re-exec'd child (TestWallLimitCallsHelper,
// wallCallsChild): a guest the check fails to stop spins in wazero's machine
// code, which no Go code can preempt, so in the test process it would hang
// the whole package at the next GC instead of failing a test.

var (
	callspinOnce sync.Once
	callspinWasm []byte
)

// callspinGuest builds testdata/callspin, a guest that loops on a
// non-blocking host call (-call picks the import, -n bounds the loop).
func callspinGuest(t *testing.T) []byte {
	t.Helper()
	callspinOnce.Do(func() { callspinWasm = buildWasm(t, "./testdata/callspin") })
	if callspinWasm == nil {
		t.Fatal("testdata/callspin did not build (see the first test that built it)")
	}
	return callspinWasm
}

// callspinCalls are the callspin guest's -call values, one per wrapProf
// site a direct import reaches: wasi (clock_time_get), the socket module's
// own builder, fastpath, mmap and proc. The sched and yield sites export
// sched_seed and yield_seed and nothing else: the host exports both to
// every guest module, so they are reachable too (TestIdentifyUnique limits
// which import a source line may name, not which import a guest may
// declare), but a guest looping on them needs a wasm import patch, not a
// source declaration, so TestWallLimitCallsEverySite covers those sites per
// name instead of a guest row.
var callspinCalls = []string{"clock", "sock_listen", "crc32", "statfs", "proc_kill"}

// wallCallsLateSlack is how far past the limit a stop may land: a row stops
// at the first call after wallEnd, within milliseconds of it, so more than
// this is a late-reading regression (a doubled wallEnd, a check sampled
// every so many calls, a slack constant) and fails the row.
const wallCallsLateSlack = 2 * time.Second

// callspinCfg is a one-node run of the callspin guest looping n times on
// call (0: forever) with nothing bounding it but the wall limit: limit is
// Config.WallLimit, calls Config.WallLimitCalls.
func callspinCfg(comp *Compiler, fast bool, call string, n int, limit time.Duration, calls bool) Config {
	return Config{
		RunSpec: RunSpec{
			Seed: 1, Nodes: 1, StopAt: 1000 * time.Hour, Net: DefaultNet(),
			Args: func(int) []string { return []string{"-call", call, "-n", strconv.Itoa(n)} },
		},
		Harness: Harness{Fast: fast, Compiler: comp, WallLimit: limit, WallLimitCalls: calls},
	}
}

// wallCallsChild starts this test binary as the helper (the Go helper-process
// pattern) on part with arg and returns its output. A child still running
// after bound is killed and the test fails on what it printed: a run the
// host-call check should have stopped is still spinning.
func wallCallsChild(t *testing.T, part, arg string, bound time.Duration) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWallLimitCallsHelper$", "-test.count=1", "--", part, arg)
	cmd.Env = append(os.Environ(), "GO_WANT_HELPER_PROCESS=1")
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("the helper (%s) did not finish within %v and was killed: a run the host-call check should have stopped is still spinning\n%s", part, bound, out)
	}
	if err != nil {
		t.Fatalf("the helper (%s) failed: %v\n%s", part, err, out)
	}
	return string(out)
}

// readWasmFile is the guest the parent built and passed after `--`.
func readWasmFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// stoppedSteps is the step count of a stopped run's error ("... , N steps)").
func stoppedSteps(err error) (int, bool) {
	s := err.Error()
	m := strings.LastIndex(s, " steps)")
	if m < 0 {
		return 0, false
	}
	i := strings.LastIndexAny(s[:m], " ,")
	n, e := strconv.Atoi(s[i+1 : m])
	return n, e == nil
}

// TestWallLimitCallsHelper is the body of TestWallLimitCallsStopsMidStep and
// TestWallLimitCallsPoolReuse. On its own it skips; started by them with
// GO_WANT_HELPER_PROCESS=1 it runs the part named after `--` with the
// argument that follows. Its own assertions fail the child through m.Run's
// exit code; the parent reads the rows it prints.
func TestWallLimitCallsHelper(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		t.Skip("run by TestWallLimitCallsStopsMidStep and TestWallLimitCallsPoolReuse")
	}
	i := slices.Index(os.Args, "--")
	if i < 0 || i+2 >= len(os.Args) {
		t.Fatalf("helper started without `-- <part> <arg>`: %q", os.Args)
	}
	switch os.Args[i+1] {
	case "stop":
		wallCallsStopRows(t, os.Args[i+2])
	case "reuse":
		wallCallsReuse(t, os.Args[i+2])
	default:
		t.Fatalf("helper started with unknown part %q", os.Args[i+1])
	}
}

// wallCallsStopRows runs the H1 rows: each callspin site on the fast (pooled)
// and the plain path, WallLimit 300ms with WallLimitCalls. A finishing run
// warms each path first: the guest is compiled and the runtime pooled, so
// the limit is spent on the guest's loop, not on a cold compile (the
// deadline spans the compile), and the row's stop is the host call's.
func wallCallsStopRows(t *testing.T, wasmPath string) {
	wasm := readWasmFile(t, wasmPath)
	comp := privateCompiler(t)
	const limit = 300 * time.Millisecond
	for _, call := range callspinCalls {
		for _, fast := range []bool{true, false} {
			path := "plain"
			if fast {
				path = "fast"
			}
			if _, err := Run(wasm, callspinCfg(comp, fast, call, 1, 0, false)); err != nil {
				t.Fatalf("warm-up -call %s (%s): %v", call, path, err)
			}
			t0 := time.Now()
			r, err := Run(wasm, callspinCfg(comp, fast, call, 0, limit, true))
			took := time.Since(t0)
			steps, parsed := stoppedSteps(err)
			var bad string
			switch {
			case !parsed || r != nil || !errors.Is(err, ErrStopped) || !errors.Is(err, ErrWallLimit):
				bad = "want no result and ErrStopped+ErrWallLimit"
			case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
				bad = "a context error: nothing was compiled stoppable"
			case took < limit:
				bad = "stopped before the limit"
			case took > limit+wallCallsLateSlack:
				bad = "stopped too late after the limit"
			case steps < 1:
				bad = "stopped before its first step: the loop's check, not the host call's"
			}
			if bad == "" {
				fmt.Printf("ROW %s %s ok: %v\n", call, path, err)
				continue
			}
			fmt.Printf("ROW %s %s BAD: result=%v err=%v after %v\n", call, path, r != nil, err, took.Round(time.Millisecond))
			t.Errorf("-call %s (%s): result=%v, err=%v after %v: %s", call, path, r != nil, err, took.Round(time.Millisecond), bad)
		}
	}
}

// TestWallLimitCallsStopsMidStep (H1): a guest looping on a non-blocking
// host call never reaches a step boundary, so Config.WallLimit alone cannot
// stop it; with WallLimitCalls the run stops at its first call past the
// limit, on every site the host wraps that a direct import reaches
// (wrapProf: wasi, sockets, fastpath, mmap, proc) and on both paths: no
// Result, an error wrapping
// ErrStopped and ErrWallLimit and no context error (nothing was compiled
// stoppable), not before the limit and not more than wallCallsLateSlack
// past it, and after at least one step (the stop is
// the host call's, not the loop's). The rows run in the helper child, under
// a kill bound; the parent checks every row is there and ok.
func TestWallLimitCallsStopsMidStep(t *testing.T) {
	path := filepath.Join(t.TempDir(), "callspin.wasm")
	if err := os.WriteFile(path, callspinGuest(t), 0o644); err != nil {
		t.Fatal(err)
	}
	out := wallCallsChild(t, "stop", path, 3*time.Minute)
	rows := 0
	for _, call := range callspinCalls {
		for _, p := range []string{"fast", "plain"} {
			if strings.Contains(out, "ROW "+call+" "+p+" ok:") {
				rows++
				continue
			}
			t.Errorf("no stopped row for -call %s on the %s path:\n%s", call, p, out)
		}
	}
	if rows != len(callspinCalls)*2 {
		t.Errorf("%d of %d rows stopped\n%s", rows, len(callspinCalls)*2, out)
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "ROW ") {
			t.Log(l)
		}
	}
}

// wallCallsReuse runs the H5 rows on the fast path: a call-stop takes the
// pooled runtime and does not give it back, and the next runs on the same
// Compiler, of the same guest and of another one, have the traces a fresh
// Compiler gives.
func wallCallsReuse(t *testing.T, wasmPath string) {
	wasm := readWasmFile(t, wasmPath)
	comp := privateCompiler(t)
	fin := callspinCfg(comp, true, "clock", 200000, 0, false) // a bounded loop: finishes
	if _, err := Run(wasm, callspinCfg(comp, true, "clock", 1, 0, false)); err != nil {
		t.Fatalf("warm-up: %v", err)
	}
	pooled := poolLen(wasm, fin)
	if pooled < 1 {
		t.Fatalf("the warm run left %d idle runtimes, want at least 1", pooled)
	}
	const limit = 300 * time.Millisecond
	t0 := time.Now()
	r, err := Run(wasm, callspinCfg(comp, true, "clock", 0, limit, true))
	took := time.Since(t0)
	if r != nil || !errors.Is(err, ErrStopped) || !errors.Is(err, ErrWallLimit) {
		t.Fatalf("call-stop: result=%v err=%v, want no result and ErrStopped+ErrWallLimit", r != nil, err)
	}
	if took > limit+wallCallsLateSlack {
		t.Errorf("call-stop after %v, over the %v limit by more than the %v slack: the stop is late", took.Round(time.Millisecond), limit, wallCallsLateSlack)
	}
	if after := poolLen(wasm, fin); after != pooled-1 {
		t.Errorf("stopped runtime went back to the pool: %d idle before the run, %d after (want %d)", pooled, after, pooled-1)
	}
	fresh := privateCompiler(t)
	// The same guest, still armed (never hit), after the stop.
	after := callspinCfg(comp, true, "clock", 200000, time.Hour, true)
	got, err := Run(wasm, after)
	if err != nil {
		t.Fatal(err)
	}
	want, err := Run(wasm, callspinCfg(fresh, true, "clock", 200000, time.Hour, true))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Trace, want.Trace) {
		t.Errorf("after a call-stop the next callspin run's trace differs from a fresh Compiler's (%s vs %s)", got.TraceHash, want.TraceHash)
	}
	fmt.Printf("ROW callspin after a call-stop: %s (fresh %s)\n", got.TraceHash, want.TraceHash)
	// Another guest on the same Compiler after the stop.
	kv := cfg(7, false, false)
	kv.Fast, kv.Compiler = true, comp
	kvFresh := kv
	kvFresh.Compiler = fresh
	a, err := Run(guestWasm, kv)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Run(guestWasm, kvFresh)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a.Trace, b.Trace) {
		t.Errorf("after a call-stop the kv guest's trace on the same Compiler differs from a fresh Compiler's (%s vs %s)", a.TraceHash, b.TraceHash)
	}
	fmt.Printf("ROW kv after a call-stop: %s (fresh %s)\n", a.TraceHash, b.TraceHash)
}

// TestWallLimitCallsPoolReuse (H5): after a call-stop the stopped runtime is
// not pooled again, and the next runs on the same Compiler (the same guest,
// another guest) have the traces a fresh Compiler gives. In the helper
// child, like H1: the stop itself can spin.
func TestWallLimitCallsPoolReuse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "callspin.wasm")
	if err := os.WriteFile(path, callspinGuest(t), 0o644); err != nil {
		t.Fatal(err)
	}
	out := wallCallsChild(t, "reuse", path, 3*time.Minute)
	for _, row := range []string{"ROW callspin after a call-stop:", "ROW kv after a call-stop:"} {
		if !strings.Contains(out, row) {
			t.Errorf("no %q row:\n%s", row, out)
		}
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "ROW ") {
			t.Log(l)
		}
	}
}

// exit137Of calls wrapped on the named module and recovers: it reports the
// exit code of the sys.ExitError the call panicked with, and stopped=false
// when it returned. Any other panic keeps unwinding.
func exit137Of(wrapped fn, mod string) (code uint32, stopped bool) {
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		e, is := r.(*sys.ExitError)
		if !is {
			panic(r)
		}
		code, stopped = e.ExitCode(), true
	}()
	wrapped(context.Background(), stubMod{name: mod}, nil)
	return 0, false
}

// noopFn is the host function wrapProf wraps for this file's direct calls:
// the wall check runs before it, and it does nothing.
func noopFn(contextT, moduleT, []uint64) {}

// TestWallLimitCallsEverySite covers every wrapProf site the source scan can
// name (TestEveryImportIsWrapped's scan): for each literal export name, the
// closure wrapProf builds for that name stops a call made past wallEnd with
// the kill unwind, exit 137. The host exports sched_seed and yield_seed to
// every guest module, so those sites are reachable even though no overlay
// set names them and the callspin guest cannot loop on them (callspinCalls):
// this test calls their wrapped closures directly, so a site the check skips
// fails here with no new guest row. The controls call the same closure with
// the arm off and with the limit not passed: neither stops, so a row's stop
// is the wall check's.
func TestWallLimitCallsEverySite(t *testing.T) {
	sites, _ := importSites(t, ".")
	var names []string
	for _, s := range sites {
		if s.lit {
			names = append(names, s.name)
		}
	}
	// The named sites this table must always cover: the five socket-module
	// exports and the sched and yield seeds.
	for _, want := range []string{"node_addrs", "sched_seed", "sock_dial", "sock_listen", "sock_name", "udp_bind", "yield_seed"} {
		if !slices.Contains(names, want) {
			t.Fatalf("the scan's literal export names are %v; %q is missing: a named site moved and this table no longer covers every site", names, want)
		}
	}
	const mod = "n0.0"
	byName := func() map[string]*node { return map[string]*node{mod: {name: mod}} }
	off := &Sim{cfg: Config{}, byName: byName()}
	off.wch.wallEnd = time.Now().Add(-time.Second)
	if code, stopped := exit137Of(off.wrapProf("sched_seed", noopFn), mod); stopped {
		t.Fatalf("control, arm off: the call stopped with exit %d, want a plain return", code)
	}
	future := &Sim{cfg: Config{Harness: Harness{WallLimitCalls: true}}, byName: byName()}
	future.wch.wallEnd = time.Now().Add(time.Hour)
	if code, stopped := exit137Of(future.wrapProf("sched_seed", noopFn), mod); stopped {
		t.Fatalf("control, limit not passed: the call stopped with exit %d, want a plain return", code)
	}
	past := &Sim{cfg: Config{Harness: Harness{WallLimitCalls: true}}, byName: byName()}
	past.wch.wallEnd = time.Now().Add(-time.Second)
	for _, name := range names {
		if code, stopped := exit137Of(past.wrapProf(name, noopFn), mod); !stopped || code != 137 {
			t.Errorf("name %q: a call past wallEnd gave exit %d (stopped %v), want the exit-137 unwind", name, code, stopped)
		}
	}
}

// TestWallLimitCallsTraceIdentity (H2): a run that finishes has the same
// trace bytes with no bound, WallLimit alone, WallLimit with WallLimitCalls
// (armed, never hit) and a cancellable Ctx (the compiled checks): the kv
// guest on both paths with faults off and on, the yieldlong guest (long
// steps of host calls) and the callspin guest (a bounded loop of host
// calls). Isolates the knob from the compile flag.
func TestWallLimitCallsTraceIdentity(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	arms := []struct {
		name string
		arm  func(c *Config)
	}{
		{"WallLimit", func(c *Config) { c.WallLimit = time.Hour }},
		{"WallLimit+WallLimitCalls", func(c *Config) { c.WallLimit, c.WallLimitCalls = time.Hour, true }},
		{"Ctx", func(c *Config) { c.Ctx = ctx }},
	}
	for _, fast := range []bool{true, false} {
		for _, seed := range []uint64{42, 43} {
			for _, faults := range []bool{false, true} {
				base := cfg(seed, false, faults)
				base.Fast = fast
				want := run(t, base)
				if want.Steps < 100 {
					t.Fatalf("kv fast=%v seed=%d faults=%v: only %d steps: the run is too small to compare", fast, seed, faults, want.Steps)
				}
				for _, a := range arms {
					c := base
					a.arm(&c)
					got := run(t, c)
					if !bytes.Equal(got.Trace, want.Trace) {
						t.Errorf("kv fast=%v seed=%d faults=%v: trace with %s is %s, without %s", fast, seed, faults, a.name, got.TraceHash, want.TraceHash)
					}
				}
			}
		}
	}
	comp := privateCompiler(t)
	ylong := yieldlongGuest(t)
	for _, fast := range []bool{true, false} {
		base := yieldForever(comp, fast, 0)
		base.StopAt = time.Minute
		base.Args = func(int) []string { return []string{"-rounds", "200"} }
		want, err := Run(ylong, base)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range arms {
			c := base
			a.arm(&c)
			got, err := Run(ylong, c)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.Trace, want.Trace) {
				t.Errorf("yieldlong fast=%v: trace with %s is %s, without %s", fast, a.name, got.TraceHash, want.TraceHash)
			}
		}
	}
	cwasm := callspinGuest(t)
	for _, fast := range []bool{true, false} {
		for _, call := range callspinCalls {
			want, err := Run(cwasm, callspinCfg(comp, fast, call, 20000, 0, false))
			if err != nil {
				t.Fatal(err)
			}
			got, err := Run(cwasm, callspinCfg(comp, fast, call, 20000, time.Hour, true))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.Trace, want.Trace) {
				t.Errorf("callspin -call %s fast=%v: trace with WallLimit+WallLimitCalls is %s, without %s", call, fast, got.TraceHash, want.TraceHash)
			}
		}
	}
}

// TestWallLimitCallsCheck (H3): WallLimitCalls without WallLimit and with a
// cancellable Ctx are refused by Run, by TakeSnapshot and by a fork's
// adjust, before any side effect (no compile, no runtime taken), each
// refusal naming Config.WallLimitCalls. A Ctx that is not cancellable
// compiles no termination checks and goes with the knob. Every guest here
// finishes on its own (5 rounds; the fork's snapshot runs 600), so a
// dropped refusal ends as a returned run, never a hang.
func TestWallLimitCallsCheck(t *testing.T) {
	comp := privateCompiler(t)
	wasm := yieldlongGuest(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rounds := func(n int) func(int) []string {
		return func(int) []string { return []string{"-rounds", strconv.Itoa(n)} }
	}
	base := yieldForever(comp, true, time.Hour)
	base.Args, base.Branch = rounds(600), &Branch{At: 500 * time.Millisecond, Keep: true}
	valid, err := TakeSnapshot(wasm, base)
	if err != nil {
		t.Fatalf("control snapshot: %v", err)
	}
	for _, tc := range []struct {
		name string          // the refusal
		set  func(c *Config) // arms it on a config that has WallLimit 1h
		want string          // words of its error
	}{
		{"no WallLimit", func(c *Config) { c.WallLimit, c.WallLimitCalls = 0, true }, "needs Config.WallLimit > 0"},
		{"cancellable Ctx", func(c *Config) { c.WallLimitCalls, c.Ctx = true, ctx }, "cancellable Config.Ctx"},
	} {
		refused := func(where string, r *Result, sn *Snapshot, err error) {
			t.Helper()
			if r != nil || sn != nil || err == nil || !strings.Contains(err.Error(), "Config.WallLimitCalls") || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s: %s: result=%v snapshot=%v err=%v, want a refusal naming Config.WallLimitCalls and %q", tc.name, where, r != nil, sn != nil, err, tc.want)
			}
		}
		c := yieldForever(comp, true, time.Hour)
		c.Args = rounds(5)
		tc.set(&c)
		compiles, pooled := comp.Compiles(), poolLen(wasm, c)
		r, err := Run(wasm, c)
		refused("Run", r, nil, err)
		snap := c
		snap.Branch = &Branch{At: 500 * time.Millisecond, Keep: true} // the 5 rounds end before it
		sn, err := TakeSnapshot(wasm, snap)
		refused("TakeSnapshot", nil, sn, err)
		if comp.Compiles() != compiles || poolLen(wasm, c) != pooled {
			t.Errorf("%s: a side effect before the refusal: compiles %d -> %d, idle runtimes %d -> %d", tc.name, compiles, comp.Compiles(), pooled, poolLen(wasm, c))
		}
		fr, err := valid.ForkWith(0, nil, tc.set) // a fork of a valid snapshot, adjust arming what Run refuses
		refused("ForkWith", fr, nil, err)
	}
	// Accepted: a Ctx with no Done compiles no checks, so it is not a second bound.
	ok := yieldForever(comp, true, time.Hour)
	ok.Args = rounds(5)
	ok.WallLimitCalls, ok.Ctx = true, context.Background()
	if ok.preempt() {
		t.Fatal("a Background Ctx made the config preempting")
	}
	if _, err := Run(wasm, ok); err != nil {
		t.Errorf("WallLimitCalls with a Ctx that is not cancellable: %v", err)
	}
}

// TestWallLimitAloneStaysAtStepBoundary is the control for the arm: WallLimit
// without WallLimitCalls does not stop a guest mid-step. The callspin guest
// loops on host calls past a 300ms WallLimit, bounded only by its Ctx (2s),
// and the run ends with the Ctx's error, never ErrWallLimit, after the
// Ctx's time. A check that fired without the arm would stop it at the first
// call past 300ms with ErrWallLimit. In-process: the Ctx bounds the run
// either way. A stoppable (Ctx) compile is pooled first, so the measured
// run's 300ms are spent on the guest's loop, not on a cold compile (the
// deadline spans the compile: the loop's own check would stop it at 0 steps).
func TestWallLimitAloneAtStepBoundary(t *testing.T) {
	wasm := callspinGuest(t)
	comp := privateCompiler(t)
	warmCtx, cancelWarm := context.WithTimeout(context.Background(), time.Minute)
	defer cancelWarm()
	warm := callspinCfg(comp, true, "clock", 1, 0, false)
	warm.Ctx = warmCtx
	if _, err := Run(wasm, warm); err != nil {
		t.Fatalf("warm-up: %v", err)
	}
	const ctxLimit = 2 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), ctxLimit)
	defer cancel()
	c := callspinCfg(comp, true, "clock", 0, 300*time.Millisecond, false)
	c.Ctx = ctx // the bound of the run; WallLimit alone cannot stop this guest
	t0 := time.Now()
	r, err := Run(wasm, c)
	took := time.Since(t0)
	if r != nil || !errors.Is(err, ErrStopped) || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrWallLimit) {
		t.Fatalf("WallLimit 300ms without WallLimitCalls: result=%v err=%v after %v, want the Ctx stop: ErrStopped+DeadlineExceeded and no ErrWallLimit", r != nil, err, took.Round(time.Millisecond))
	}
	if steps, _ := stoppedSteps(err); steps < 1 {
		t.Fatalf("stopped before its first step (%v): the compile ate the limit, so the loop's check stopped it and nothing measured the guest's loop", err)
	}
	if took < ctxLimit-500*time.Millisecond { // the Ctx was made just before t0
		t.Fatalf("stopped after %v, well before the Ctx's %v: the wall limit stopped a run mid-step", took.Round(time.Millisecond), ctxLimit)
	}
	t.Logf("WallLimit 300ms alone: %v", err)
}

// importSite is one Export call on a function-builder chain of the host's
// non-test code.
type importSite struct {
	where   string // the enclosing function ("(*Sim).installProc")
	name    string // the exported name, when a literal
	wrapped bool   // the chain's own expression passes through wrapProf
	lit     bool   // name is the chain's literal (not a variable or empty)
}

// importSites parses the non-test .go files of dir and returns every Export
// call on a builder chain (its function, its literal name and whether the
// chain's own expression passes through wrapProf) and the count of
// NewFunctionBuilder uses.
func importSites(t *testing.T, dir string) ([]importSite, int) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(files)
	var sites []importSite
	builders := 0
	fs := token.NewFileSet()
	for _, fn := range files {
		if strings.HasSuffix(fn, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fs, fn, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			var root ast.Node = d
			where := "package scope"
			if fd, ok := d.(*ast.FuncDecl); ok {
				where = funcDeclName(fd)
				if fd.Body == nil {
					continue
				}
				root = fd.Body
			}
			ast.Inspect(root, func(x ast.Node) bool {
				call, ok := x.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch sel.Sel.Name {
				case "NewFunctionBuilder":
					builders++
				case "Export":
					s := importSite{where: where}
					if len(call.Args) == 1 {
						switch a := call.Args[0].(type) {
						case *ast.BasicLit:
							s.name = strings.Trim(a.Value, `"`)
							s.lit = true
						case *ast.Ident:
							s.name = a.Name
						}
					}
					ast.Inspect(call, func(y ast.Node) bool {
						c, ok := y.(*ast.CallExpr)
						if !ok {
							return true
						}
						switch f := c.Fun.(type) {
						case *ast.Ident: // wrapProf(name, f)
							s.wrapped = s.wrapped || f.Name == "wrapProf"
						case *ast.SelectorExpr: // s.wrapProf(name, f)
							s.wrapped = s.wrapped || f.Sel.Name == "wrapProf"
						}
						return true
					})
					sites = append(sites, s)
				}
				return true
			})
		}
	}
	return sites, builders
}

// TestEveryImportIsWrapped (H4) is the source belt over wrapProf, where
// every host import is counted for Config.SpinYield and checked for
// Config.WallLimitCalls: in the host's non-test code every function-builder
// export passes through wrapProf, and the builders are exactly the exports,
// so a new import cannot dodge the bounds. Pattern: TestOneGuestCompileSite.
func TestEveryImportIsWrapped(t *testing.T) {
	sites, builders := importSites(t, ".")
	for _, s := range sites {
		if !s.wrapped {
			t.Errorf("%s exports %q through NewFunctionBuilder without wrapProf: it would dodge the SpinYield count and the WallLimitCalls check; export it as one expression through s.wrapProf (prof.go)", s.where, s.name)
		}
	}
	if builders != len(sites) {
		t.Errorf("%d NewFunctionBuilder uses but %d Export calls on them: a builder that does not export, or an export of no builder", builders, len(sites))
	}
	if len(sites) != 24 {
		t.Errorf("%d builder exports found, want the 24 installHost makes (wasi, 6 socket-module, mmap, fastpath, proc, sched_seed, sched_span, yield, 4 crash scope, 2 setup hold, 2 cleanup hold, 1 cleanup marker, 2 leak): the scan went blind", len(sites))
	}
	if t.Failed() {
		return
	}
	t.Logf("builder exports: %d, all through wrapProf: %s", len(sites), strings.Join(siteNames(sites), " "))
}

// siteNames lists the sites as "where:name", for the log.
func siteNames(sites []importSite) []string {
	ns := make([]string, len(sites))
	for i, s := range sites {
		ns[i] = s.where + ":" + s.name
	}
	return ns
}

// TestEveryImportIsWrappedFindsEach is the scan's positive control on a
// fixture: an export through s.wrapProf (a literal and a variable name) and
// through a bare wrapProf, one without it, a builder stored and exported in
// another statement (reported: the chain must be one expression, as every
// site is) and a builder that never exports (the count mismatch). A
// _test.go file is not read.
func TestEveryImportIsWrappedFindsEach(t *testing.T) {
	dir := t.TempDir()
	src := `package host

func good() { g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf("a", f)), p, r).Export("a") }

func bad() { g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(f), p, r).Export("b") }

func stored() {
	b := g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf("c", f)))
	b.Export("c")
}

func named() {
	name := "d"
	g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf(name, f)), p, r).Export(name)
}

func bare() { g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(wrapProf("e", f)), p, r).Export("e") }

func used() { g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(f), p, r) }
`
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a_test.go"), []byte("package host\n\nfunc x() { g.NewFunctionBuilder().Export(\"t\") }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sites, builders := importSites(t, dir)
	want := []importSite{
		{"good", "a", true, true}, {"bad", "b", false, true}, {"stored", "c", false, true},
		{"named", "name", true, false}, {"bare", "e", true, true},
	}
	if !slices.Equal(sites, want) {
		t.Errorf("sites %v, want %v", sites, want)
	}
	if builders != 6 || builders == len(sites) {
		t.Errorf("%d NewFunctionBuilder uses and %d exports: want 6 and 5, the stray builder of used() counted and no _test.go site", builders, len(sites))
	}
}
