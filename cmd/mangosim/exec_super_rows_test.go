package main

// The exec rows that go through the real worker (supExec, exec_super_test.go):
// the host config's one bound (C1), the counters on the literal user path
// (C2, C9), the busy-spin fallback (C3), the call spin (C4), trace identity
// (C5), the worker's own refusals (C7), the parent-death signal (C8), the
// watchdog staying checked (C11) and the forwarded SIGQUIT (C12), then two
// source belts.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

// recoverIs fails unless f panics with want (R21: the sentinel is the value).
func recoverIs(t *testing.T, what string, want any, f func()) {
	t.Helper()
	defer func() {
		if r := recover(); r != want {
			t.Errorf("%s: panic %v, want %v", what, r, want)
		}
	}()
	f()
}

// TestExecHostConfigBound (row C1): a worker's run carries no Ctx, its
// timeout as the wall limit and WallLimitCalls; a checked run carries a Ctx
// and no wall limit; a config with neither bound or both panics with the
// sentinel (errHostConfigBound); the compile config states its mode, as
// every caller must.
func TestExecHostConfigBound(t *testing.T) {
	o, err := execOptions(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	x := &execPlan{o: o, comp: host.DefaultCompiler()}
	cfg := (&execWorkerPipe{}).config(x, host.CrashSeeded, 5*time.Second, 7, nil, nil, nil)
	if cfg.Ctx != nil || cfg.WallLimit != 5*time.Second || !cfg.WallLimitCalls {
		t.Errorf("a worker's run: Ctx %v, WallLimit %v, WallLimitCalls %v; want nil, 5s, true", cfg.Ctx, cfg.WallLimit, cfg.WallLimitCalls)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg = x.hostConfig(ctx, host.CrashSeeded, 7, nil, nil, nil)
	if cfg.Ctx != ctx || cfg.WallLimit != 0 || cfg.WallLimitCalls {
		t.Errorf("a checked run: Ctx %v, WallLimit %v, WallLimitCalls %v; want the ctx, 0, false", cfg.Ctx, cfg.WallLimit, cfg.WallLimitCalls)
	}
	comp := host.DefaultCompiler()
	recoverIs(t, "no bound", errHostConfigBound, func() {
		execHostConfig(nil, comp, true, execHostSpec{}, 1, nil, "", nil, nil, nil, nil)
	})
	recoverIs(t, "both bounds", errHostConfigBound, func() {
		execHostConfig(ctx, comp, true, execHostSpec{wallLimit: time.Second}, 1, nil, "", nil, nil, nil, nil)
	})
	if c := execCompileConfig(true, comp, false); c.Ctx != nil {
		t.Errorf("the worker's first compile carries a Ctx (%v): its runs would find another pool entry and compile again", c.Ctx)
	}
	if c := execCompileConfig(true, comp, true); c.Ctx == nil || c.Ctx.Done() == nil {
		t.Errorf("the checked first compile carries no cancellable Ctx (%v)", c.Ctx)
	}
}

// goTestCountedRaw is goTestCounted with the counters file's text whole: a
// supervised run writes two lines (the worker's, then the supervisor's).
func goTestCountedRaw(t *testing.T, dir string, extra ...string) (int, string, string, []byte) {
	t.Helper()
	rc, envOut, se := runEnv(t, dir)
	if rc != 0 {
		skipNoOverlayStderr(t, rc, se)
	}
	p := counterTmp(t)
	c := exec.Command("sh", "-c", envOut+"\nexec go test -count=1 -exec \"$MANGOSIM_TEST_WRAP\" .\n")
	c.Dir = dir
	c.Env = p.env(t, extra...)
	out, err := c.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p.counts)
	errb, _ := os.ReadFile(p.stderr)
	wasm, _ := os.ReadFile(p.keep)
	return code, string(out) + string(errb), string(b), wasm
}

// counterLine is one counters line as its fields (execCounted's order).
type counterLine struct{ f []string }

func (l counterLine) has(kv string) bool { return slices.Contains(l.f, kv) }

// field is the line's value under key ("fast=13" for "fast"), "" when absent.
func (l counterLine) field(key string) string {
	for _, f := range l.f {
		if strings.HasPrefix(f, key+"=") {
			return f
		}
	}
	return ""
}

// parseCounters splits the counters file into lines of counterFields fields.
func parseCounters(t *testing.T, text string) []counterLine {
	t.Helper()
	var lines []counterLine
	for _, l := range strings.Split(strings.TrimSpace(text), "\n") {
		if l == "" {
			continue
		}
		f := strings.Fields(l)
		if len(f) != counterFields {
			t.Fatalf("a counters line of %d fields, want %d: %q", len(f), counterFields, l)
		}
		lines = append(lines, counterLine{f})
	}
	return lines
}

// TestExecLoopChecksOff (row C2, the counter test on the literal user path):
// eval "$(mangosim env)" then go test -exec on examples/flaky runs the
// package in a worker whose every host config is unchecked (its counters
// line: checked=0, the runs Fast on one Compiler, Compiles 1, the module
// hashed once), under a supervisor that started one worker and killed none
// (its line: workers=1 fallbacks=0, no config of its own); the compile cache
// holds the one, unchecked, entry. The same run with MANGOSIM_TIMEOUT_PREEMPT=1
// is one checked process (workers=0, checked>0) and gives the same exit code
// and the same output (row C9's half: Compiles 1 in the worker).
func TestExecLoopChecksOff(t *testing.T) {
	if os.Getenv(counterFileEnv) != "" {
		execCounted()
		return
	}
	if testing.Short() {
		t.Skip("builds a test binary through mangosim env")
	}
	if !execSupervised {
		t.Skip("the worker runs on Linux only")
	}
	dir := filepath.Join(testWd, flakyDir)
	cache := filepath.Join(t.TempDir(), "cache")
	rc, supOut, raw, wasm := goTestCountedRaw(t, dir, "MANGOSIM_J=1", "MANGOSIM_CACHE="+cache, execPreemptEnv+"=")
	lines := parseCounters(t, raw)
	if len(lines) != 2 {
		t.Fatalf("the supervised run left %d counters lines, want 2 (the worker's, then the supervisor's):\n%s\n%s", len(lines), raw, supOut)
	}
	w, p := lines[0], lines[1]
	if !w.has("checked=0") || !w.has("compiles=1") || !w.has("one=1") || !w.has("hashes=1") || !w.has("slow=0") || w.has("fast=0") || !w.has("rc=0") {
		t.Errorf("the worker's line %q: want checked=0 compiles=1 one=1 hashes=1 slow=0 fast>0 rc=0", strings.Join(w.f, " "))
	}
	if !p.has("workers=1") || !p.has("fallbacks=0") || !p.has("checked=0") || !p.has("fast=0") || !p.has("slow=0") || !p.has("rc=0") {
		t.Errorf("the supervisor's line %q: want workers=1 fallbacks=0 checked=0 fast=0 slow=0 rc=0", strings.Join(p.f, " "))
	}
	if n := len(cacheEntries(t, cache)); n != 1 {
		t.Errorf("%d entries in the compile cache after the supervised run, want 1 (the unchecked compile)", n)
	}
	if rc != 0 {
		t.Errorf("supervised run: exit %d, want 0\n%s", rc, supOut)
	}
	rc2, chkOut, raw2, wasm2 := goTestCountedRaw(t, dir, "MANGOSIM_J=1", "MANGOSIM_CACHE="+cache, execPreemptEnv+"=1")
	lines2 := parseCounters(t, raw2)
	if rc2 != rc || len(lines2) != 1 || !lines2[0].has("workers=0") || !lines2[0].has("fallbacks=0") || lines2[0].has("checked=0") || !lines2[0].has("compiles=1") {
		t.Errorf("checked run: exit %d, counters %q; want exit %d, one line with workers=0 fallbacks=0 checked>0 compiles=1\n%s", rc2, strings.Fields(raw2), rc, chkOut)
	}
	if n := len(cacheEntries(t, cache)); n != 2 {
		t.Errorf("%d entries in the compile cache after the checked run, want 2 (the checked compile beside the unchecked one)", n)
	}
	if a, b := maskCounterOut(t, supOut), maskCounterOut(t, chkOut); a != b {
		t.Errorf("the supervised run's output differs from the checked run's:\n-- supervised --\n%s\n-- checked --\n%s", a, b)
	}
	if !bytes.Equal(wasm, wasm2) || len(wasm) == 0 {
		t.Errorf("the two runs did not test the same binary (%d and %d bytes)", len(wasm), len(wasm2))
	}
	t.Logf("worker: %s; supervisor: %s; checked: %s", strings.Join(w.f, " "), strings.Join(p.f, " "), strings.Join(lines2[0].f, " "))
}

// TestExecSpinFallbackCounts (row C9's other half, the user path): on the
// spin fixture the worker is killed and the supervisor runs the checked pass
// itself: one counters line (the worker died before writing its), with
// workers=1 fallbacks=1 and checked configs; that pass costs exactly what
// the one checked process costs (MANGOSIM_TIMEOUT_PREEMPT=1 on the same
// package: the same Fast runs, checked configs and Compiles — a run that
// timed out closes its runtime, never pooled again, so the runs after it
// compile again, today as on the fallback). The compile cache holds both
// variants, the worker's unchecked one and this one's.
func TestExecSpinFallbackCounts(t *testing.T) {
	if os.Getenv(counterFileEnv) != "" {
		execCounted()
		return
	}
	if testing.Short() {
		t.Skip("builds a test binary through mangosim env")
	}
	if !execSupervised {
		t.Skip("the worker runs on Linux only")
	}
	dir := filepath.Join(testWd, spinDir)
	cache := filepath.Join(t.TempDir(), "cache")
	env := []string{"MANGOSIM_J=1", "MANGOSIM_SEEDS=1:1", "MANGOSIM_TIMEOUT=2s", "MANGOSIM_CACHE=" + cache}
	rc, out, raw, _ := goTestCountedRaw(t, dir, append(env, execPreemptEnv+"=")...)
	lines := parseCounters(t, raw)
	if rc != 1 || len(lines) != 1 || !lines[0].has("workers=1") || !lines[0].has("fallbacks=1") || !lines[0].has("rc=1") || lines[0].has("checked=0") || lines[0].has("fast=0") {
		t.Fatalf("exit %d, counters %q; want exit 1 and one line with workers=1 fallbacks=1 rc=1 checked>0 fast>0\n%s", rc, strings.Fields(raw), out)
	}
	rc2, out2, raw2, _ := goTestCountedRaw(t, dir, append(env, execPreemptEnv+"=1")...)
	lines2 := parseCounters(t, raw2)
	if rc2 != rc || len(lines2) != 1 || !lines2[0].has("workers=0") || !lines2[0].has("fallbacks=0") {
		t.Fatalf("checked run: exit %d, counters %q; want exit %d and one line with workers=0 fallbacks=0\n%s", rc2, strings.Fields(raw2), rc, out2)
	}
	for _, key := range []string{"fast", "compiles", "checked", "rc"} {
		if a, b := lines[0].field(key), lines2[0].field(key); a != b || a == "" {
			t.Errorf("the fallback's %s is %q, the checked process's %q: the checked pass must cost what today's path costs", key, a, b)
		}
	}
	if n := len(cacheEntries(t, cache)); n != 2 {
		t.Errorf("%d entries in the compile cache after the fallback, want 2 (the worker's unchecked compile and the checked one)", n)
	}
	if n := strings.Count(out, "the worker was stopped and the package runs again"); n != 1 {
		t.Errorf("the fallback line is in the output %d times, want once:\n%s", n, out)
	}
	t.Logf("supervisor after the fallback: %s; the checked process: %s", strings.Join(lines[0].f, " "), strings.Join(lines2[0].f, " "))
}

// recordSteps is execSupHook for a test: every step the supervisor took in
// this process, in order.
type recordSteps struct {
	mu  sync.Mutex
	evs []execSupEvent
}

func (r *recordSteps) add(ev execSupEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.evs = append(r.evs, ev)
}

func (r *recordSteps) count(ev execSupEvent) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, e := range r.evs {
		if e == ev {
			n++
		}
	}
	return n
}

// openAtKill is how many runs the supervisor held open (B records taken, less
// E records) at its first kill step; -1 when it killed nothing.
func (r *recordSteps) openAtKill() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	open := 0
	for _, e := range r.evs {
		switch e {
		case supBegin:
			open++
		case supEnd:
			open--
		case supKill:
			return open
		}
	}
	return -1
}

// fileTree is a directory's files, relative paths sorted.
func fileTree(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(root, p)
			out = append(out, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

// uncleanOut is a fresh MANGOSIM_OUT spelled with a ".." in it, as t.TempDir
// spells one under a TMPDIR like $PWD/../tmp: a test that matches the report
// path printed on stdout must match the cleaned form whatever TMPDIR is.
func uncleanOut(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	if err := os.Mkdir(filepath.Join(d, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	return d + string(filepath.Separator) + "x" + string(filepath.Separator) + ".." + string(filepath.Separator) + "out"
}

// TestExecSpinFallsBack (row C3, the busy-spin guest on the literal user
// path): TestSpin beside a passing test, MANGOSIM_TIMEOUT=2s. The worker
// cannot stop the spinner; the supervisor ends it (its kill step once, no
// exit step) and runs the package checked: TestSpin is timeout on every seed
// with today's reason, TestPass passes, exit 1, the fallback counter and the
// checked configs grow. stdout and the report directory's file list equal the
// MANGOSIM_TIMEOUT_PREEMPT=1 run's; stderr is a prefix of that run's stderr,
// the fallback line once naming TestSpin, then that run's whole stderr.
func TestExecSpinFallsBack(t *testing.T) {
	supWorkerExit(t)
	if testing.Short() {
		t.Skip("builds a test binary")
	}
	if !execSupervised {
		t.Skip("the worker runs on Linux only")
	}
	wasm := buildTestWasm(t, filepath.Join(testWd, spinDir))
	steps := &recordSteps{}
	execSupHook = steps.add
	t.Cleanup(func() { execSupHook = nil })
	env := map[string]string{"MANGOSIM_SEEDS": "1:2", "MANGOSIM_TIMEOUT": "2s", "MANGOSIM_J": "1", "MANGOSIM_OUT": uncleanOut(t)}
	args := []string{"-test.run=^(TestPass|TestSpin)$"}
	workers, fallbacks0, checked0 := execWorkers.Load(), fallbacks(), execCheckedConfigs.Load()
	rc, out, se, rep := supExec(t, spinDir, wasm, env, args...)
	if steps.count(supKill) != 1 || steps.count(supExit) != 0 || steps.count(supBegin) == 0 {
		t.Errorf("the supervisor's steps %v: want begins, exactly one end step and no exit", steps.evs)
	}
	if n := steps.openAtKill(); n != 1 {
		t.Errorf("the supervisor's steps %v: %d runs open when it killed the worker, want 1 (TestSpin's, open from its B record to the kill)", steps.evs, n)
	}
	if execWorkers.Load() != workers+1 || fallbacks() != fallbacks0+1 || execCheckedConfigs.Load() <= checked0 {
		t.Errorf("counters: workers %d->%d, fallbacks %d->%d, checked %d->%d; want +1, +1 and more than %d", workers, execWorkers.Load(), fallbacks0, fallbacks(), checked0, execCheckedConfigs.Load(), checked0)
	}
	spin, pass := testByName(rep, "TestSpin"), testByName(rep, "TestPass")
	if rc != 1 || spin == nil || spin.Rollup != rollTimeout || len(spin.Seeds) != 2 || pass == nil || pass.Rollup != rollStablePass {
		t.Fatalf("exit %d, TestSpin %+v, TestPass %+v; want exit 1, TestSpin a timeout over 2 seeds, TestPass a stable pass\n%s", rc, spin, pass, out)
	}
	for _, s := range spin.Seeds {
		if s.Class != clsTimeout || !strings.Contains(s.Reason, "wall timeout 2s (MANGOSIM_TIMEOUT): the guest did not finish") {
			t.Errorf("seed %d: class %s (%s), want a timeout with the MANGOSIM_TIMEOUT reason", s.Seed, s.Class, s.Reason)
		}
	}
	if n := strings.Count(se, "the worker was stopped and the package runs again"); n != 1 || !strings.Contains(se, "TestSpin is still running 2s past MANGOSIM_TIMEOUT") {
		t.Errorf("the fallback line naming TestSpin and its 2s grace (B carried the 2s timeout) is on stderr %d times, want once:\n%s", n, se)
	}
	checkedEnv := map[string]string{"MANGOSIM_SEEDS": "1:2", "MANGOSIM_TIMEOUT": "2s", "MANGOSIM_J": "1", execPreemptEnv: "1", "MANGOSIM_OUT": uncleanOut(t)}
	rc2, out2, se2, rep2 := supExec(t, spinDir, wasm, checkedEnv, args...)
	// Each run has its own MANGOSIM_OUT, which the report line names in its
	// cleaned form (execOutDir cleans the root); nothing else in stdout may differ.
	out = strings.ReplaceAll(out, filepath.Clean(env["MANGOSIM_OUT"]), "$OUT")
	out2 = strings.ReplaceAll(out2, filepath.Clean(checkedEnv["MANGOSIM_OUT"]), "$OUT")
	if rc2 != rc || out != out2 {
		t.Errorf("stdout of the supervised run differs from the checked run's (exit %d and %d):\n-- supervised --\n%s\n-- checked --\n%s", rc, rc2, out, out2)
	}
	if a, b := fileTree(t, env["MANGOSIM_OUT"]), fileTree(t, checkedEnv["MANGOSIM_OUT"]); !slices.Equal(a, b) {
		t.Errorf("the report directory's files differ:\n-- supervised --\n%s\n-- checked --\n%s", strings.Join(a, "\n"), strings.Join(b, "\n"))
	}
	if len(rep2.Tests) != len(rep.Tests) {
		t.Fatalf("the checked run has %d tests, the supervised run %d", len(rep2.Tests), len(rep.Tests))
	}
	for i := range rep.Tests {
		for j := range rep.Tests[i].Seeds {
			a, b := rep.Tests[i].Seeds[j], rep2.Tests[i].Seeds[j]
			if a.Class != b.Class || a.Reason != b.Reason || a.TraceSHA256 != b.TraceSHA256 {
				t.Errorf("%s seed %d: supervised %s (%s, trace %s), checked %s (%s, trace %s)", rep.Tests[i].Name, a.Seed, a.Class, a.Reason, a.TraceSHA256, b.Class, b.Reason, b.TraceSHA256)
			}
		}
	}
	// stderr: a prefix of the checked run's, the fallback line once, then the checked run's whole.
	i := strings.Index(se, "the worker was stopped and the package runs again")
	if i < 0 {
		t.Fatalf("no fallback line on stderr:\n%s", se)
	}
	i = strings.LastIndex(se[:i], "\n") + 1 // the fallback line's start (0 when it is the first line)
	rest := se[i:]
	nl := strings.Index(rest, "\n")
	if nl < 0 {
		t.Fatalf("the fallback line has no end:\n%s", rest)
	}
	if !strings.HasPrefix(se2, se[:i]) || rest[nl+1:] != se2 {
		t.Errorf("stderr is not (a prefix of the checked run's stderr) + the fallback line + (the checked run's stderr).\n-- supervised --\n%s\n-- checked --\n%s", se, se2)
	}
}

// TestExecCallSpinStopsInWorker (row C4): a guest that spins on time.Now
// (a host call) is stopped by the worker's host-call wall check, with
// today's timeout class and reason, and the supervisor ends nothing: the
// worker's exit passes through, this process builds no host config.
func TestExecCallSpinStopsInWorker(t *testing.T) {
	supWorkerExit(t)
	if testing.Short() {
		t.Skip("builds a test binary")
	}
	if !execSupervised {
		t.Skip("the worker runs on Linux only")
	}
	wasm := buildTestWasm(t, filepath.Join(testWd, spinDir))
	steps := &recordSteps{}
	execSupHook = steps.add
	t.Cleanup(func() { execSupHook = nil })
	workers, fallbacks0, checked0 := execWorkers.Load(), fallbacks(), execCheckedConfigs.Load()
	rc, out, se, rep := supExec(t, spinDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:2", "MANGOSIM_TIMEOUT": "2s"}, "-test.run=^TestCallSpin$")
	tt := testByName(rep, "TestCallSpin")
	if rc != 1 || tt == nil || tt.Rollup != rollTimeout || len(tt.Seeds) != 2 {
		t.Fatalf("exit %d, %+v; want exit 1 and a timeout rollup over 2 seeds\n%s", rc, tt, out)
	}
	for _, s := range tt.Seeds {
		if s.Class != clsTimeout || !strings.Contains(s.Reason, "wall timeout 2s (MANGOSIM_TIMEOUT): the guest did not finish") {
			t.Errorf("seed %d: class %s (%s), want a timeout with the MANGOSIM_TIMEOUT reason", s.Seed, s.Class, s.Reason)
		}
	}
	if steps.count(supKill) != 0 || steps.count(supExit) != 1 || steps.count(supBegin) != steps.count(supEnd) {
		t.Errorf("the supervisor's steps %v: want every begun run ended, one exit step and no kill", steps.evs)
	}
	if execWorkers.Load() != workers+1 || fallbacks() != fallbacks0 || execCheckedConfigs.Load() != checked0 {
		t.Errorf("counters: workers %d->%d, fallbacks %d->%d, checked %d->%d; want +1, +0 and +0", workers, execWorkers.Load(), fallbacks0, fallbacks(), checked0, execCheckedConfigs.Load())
	}
	if strings.Contains(se, "the worker was stopped") {
		t.Errorf("a fallback on a guest that makes host calls:\n%s", se)
	}
}

// TestExecBaselineSpinFallsBack (row C6's last row, on the real worker): a
// test that fails under faults and spins only without them makes the
// faults-off baseline re-run the spin: its B record is what the supervisor
// acts on, so the fallback line names the baseline and the checked pass
// classes the test fail (its baseline did not pass or fail).
func TestExecBaselineSpinFallsBack(t *testing.T) {
	supWorkerExit(t)
	if testing.Short() {
		t.Skip("builds a test binary")
	}
	if !execSupervised {
		t.Skip("the worker runs on Linux only")
	}
	wasm := buildTestWasm(t, filepath.Join(testWd, spinDir))
	steps := &recordSteps{}
	execSupHook = steps.add
	t.Cleanup(func() { execSupHook = nil })
	fallbacks0 := fallbacks()
	rc, out, se, rep := supExec(t, spinDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_TIMEOUT": "2s", "MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULTS_MIN": "1"}, "-test.run=^TestBaselineSpin$")
	tt := testByName(rep, "TestBaselineSpin")
	if rc != 1 || tt == nil || tt.Rollup != rollStableFail || len(tt.Seeds) != 1 || tt.Seeds[0].FaultsInjected == 0 {
		t.Fatalf("exit %d, %+v; want exit 1 and a plain fail with a fault injected\n%s", rc, tt, out)
	}
	if steps.count(supKill) != 1 || fallbacks() != fallbacks0+1 {
		t.Errorf("steps %v, fallbacks %d->%d: want one end step", steps.evs, fallbacks0, fallbacks())
	}
	if !strings.Contains(se, "TestBaselineSpin (faults-off baseline) is still running") {
		t.Errorf("the fallback line does not name the baseline run:\n%s", se)
	}
}

// TestExecTraceIdentityAcrossBounds (row C5, trace identity): examples/flaky
// and testdata/exec/httptest, seeds 1:20 at J=2, faults none and all: every
// record's trace hash and class is the same whether the runs were made by
// the worker (no loop checks compiled, stopped at host calls) or checked.
func TestExecTraceIdentityAcrossBounds(t *testing.T) {
	supWorkerExit(t)
	if testing.Short() {
		t.Skip("builds test binaries")
	}
	if !execSupervised {
		t.Skip("the worker runs on Linux only")
	}
	for _, dir := range []string{flakyDir, httptestDir} {
		wasm := buildTestWasm(t, filepath.Join(testWd, dir))
		for _, faults := range []string{"none", "all"} {
			base := map[string]string{"MANGOSIM_SEEDS": "1:20", "MANGOSIM_J": "2", "MANGOSIM_FAULTS": faults}
			checked := map[string]string{"MANGOSIM_SEEDS": "1:20", "MANGOSIM_J": "2", "MANGOSIM_FAULTS": faults, execPreemptEnv: "1"}
			rc, out, _, rep := supExec(t, dir, wasm, base)
			rc2, _, _, rep2 := supExec(t, dir, wasm, checked)
			if rc != rc2 || len(rep.Tests) == 0 || len(rep.Tests) != len(rep2.Tests) || rep.GuestSHA256 != rep2.GuestSHA256 {
				t.Errorf("%s faults %s: exit %d and %d, %d and %d tests; want equal\n%s", dir, faults, rc, rc2, len(rep.Tests), len(rep2.Tests), out)
				continue
			}
			for i := range rep.Tests {
				a, b := rep.Tests[i], rep2.Tests[i]
				if a.Name != b.Name || len(a.Seeds) != len(b.Seeds) || a.Rollup != b.Rollup {
					t.Errorf("%s faults %s: %s vs %s", dir, faults, a.Name, b.Name)
					continue
				}
				for j := range a.Seeds {
					if a.Seeds[j].Class != b.Seeds[j].Class || a.Seeds[j].TraceSHA256 != b.Seeds[j].TraceSHA256 {
						t.Errorf("%s faults %s %s seed %d: worker %s trace %s, checked %s trace %s", dir, faults, a.Name, a.Seeds[j].Seed, a.Seeds[j].Class, a.Seeds[j].TraceSHA256, b.Seeds[j].Class, b.Seeds[j].TraceSHA256)
					}
				}
			}
			t.Logf("%s faults %s: %d tests x %d seeds identical (exit %d)", dir, faults, len(rep.Tests), len(rep.Tests[0].Seeds), rc)
		}
	}
}

// TestExecWatchdogStaysChecked (row C11): with MANGOSIM_WATCHDOG armed the
// process runs checked from the start, as before the worker (the watchdog
// cancels through a child of Ctx): no worker starts, this process builds the
// runs, and the spinner classes watchdog, or a timeout whose reason says the
// armed watchdog saw the step starved (a loaded box: the host guard's
// designed answer, as TestExecWatchdogOn reads it).
func TestExecWatchdogStaysChecked(t *testing.T) {
	supWorkerExit(t)
	if testing.Short() {
		t.Skip("builds a test binary")
	}
	wasm := buildTestWasm(t, filepath.Join(testWd, spinDir))
	steps := &recordSteps{}
	execSupHook = steps.add
	t.Cleanup(func() { execSupHook = nil })
	workers, checked0 := execWorkers.Load(), execCheckedConfigs.Load()
	rc, out, _, rep := supExec(t, spinDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_TIMEOUT": "15s", "MANGOSIM_WATCHDOG": "2s"}, "-test.run=^TestSpin$")
	tt := testByName(rep, "TestSpin")
	if rc != 1 || tt == nil || len(tt.Seeds) != 1 {
		t.Fatalf("exit %d, %+v; want exit 1 and TestSpin\n%s", rc, tt, out)
	}
	if s := tt.Seeds[0]; s.Class == clsWatchdog {
		// tripped: the quiet-box answer
	} else if s.Class == clsTimeout && strings.Contains(s.Reason, "saw the step starved") {
		t.Logf("box starved: the watchdog could not trip; the run waited out MANGOSIM_TIMEOUT: %s", s.Reason)
	} else {
		t.Errorf("class %s (%s), want watchdog, or a timeout whose reason says the armed watchdog saw the step starved", s.Class, s.Reason)
	}
	if execWorkers.Load() != workers || len(steps.evs) != 0 || execCheckedConfigs.Load() <= checked0 {
		t.Errorf("workers %d->%d, supervisor steps %v, checked %d->%d: with the watchdog armed no worker starts and this process makes the runs", workers, execWorkers.Load(), steps.evs, checked0, execCheckedConfigs.Load())
	}
}

// ---- the worker's own refusals, and the process rows ----

// TestExecWorkerRefusesWithoutPipe (row C7): MANGOSIM_EXEC_WORKER set by
// hand without a supervisor's FIFO ends the process with exit 2 before any
// run: nothing is built, nothing is written, and the stderr line names the
// variable. dialExecWorker is the refusal, pinned on each shape of path: a
// missing one, a regular file, a FIFO nobody reads (ended by the wait), and
// a FIFO with a reader (the one accepted).
func TestExecWorkerRefusesWithoutPipe(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a test binary")
	}
	wasm := buildTestWasm(t, filepath.Join(testWd, classifyDir))
	tmp := t.TempDir()
	regular := filepath.Join(tmp, "regular")
	if err := os.WriteFile(regular, []byte("theirs"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(tmp, "missing"), regular} {
		out := t.TempDir()
		before := execFastConfigs.Load() + execSlowConfigs.Load() + execCheckedConfigs.Load()
		t.Chdir(filepath.Join(testWd, classifyDir))
		var so, se bytes.Buffer
		rc := execMain([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s", "-test.run=^TestPass$"}, func(k string) string {
			if k == execWorkerEnv {
				return path
			}
			if k == "MANGOSIM_OUT" {
				return out
			}
			return ""
		}, &so, &se)
		if rc != 2 || !strings.Contains(se.String(), execWorkerEnv) || so.Len() != 0 {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want exit 2 naming %s and no stdout", path, rc, so.String(), se.String(), execWorkerEnv)
		}
		if after := execFastConfigs.Load() + execSlowConfigs.Load() + execCheckedConfigs.Load(); after != before {
			t.Errorf("%s: host configs built %d->%d: a run was made without a supervisor", path, before, after)
		}
		// out is t.TempDir's (made already): the run may add nothing under it.
		if names, err := os.ReadDir(out); err != nil || len(names) != 0 {
			t.Errorf("%s: %d entries under MANGOSIM_OUT (%v): no run may start", path, len(names), err)
		}
	}
	var se bytes.Buffer
	if _, err := dialExecWorker(filepath.Join(tmp, "missing"), 50*time.Millisecond, &se); err == nil || !strings.Contains(err.Error(), execWorkerEnv) {
		t.Errorf("a missing path: %v, want a refusal naming %s", err, execWorkerEnv)
	}
	if _, err := dialExecWorker(regular, 50*time.Millisecond, &se); err == nil || !strings.Contains(err.Error(), "not a FIFO") {
		t.Errorf("a regular file: %v, want a refusal saying it is not a FIFO", err)
	}
	lonely := filepath.Join(tmp, "lonely")
	if err := syscall.Mkfifo(lonely, 0o600); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	if _, err := dialExecWorker(lonely, 200*time.Millisecond, &se); err == nil || !strings.Contains(err.Error(), "no supervisor opened it") {
		t.Errorf("a FIFO nobody reads: %v, want the wait to end it", err)
	}
	if time.Since(t0) < 200*time.Millisecond {
		t.Errorf("the dial returned before its wait: a FIFO nobody reads must end by the wait, not at once")
	}
	// A reader: the one shape accepted. Its open is non-blocking (a read end
	// of a FIFO opens at once, writer or not) and it stays open until the
	// accepted dial has returned: a reader that closed before the dial's open
	// would leave that open waiting for a reader, ended by its 5s wait.
	rd, err := os.OpenFile(lonely, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	w, err := dialExecWorker(lonely, 5*time.Second, &se)
	if err != nil {
		t.Fatalf("a FIFO with a reader: %v, want it accepted", err)
	}
	w.f.Close()
}

// TestExecSupParent is the child of TestExecWorkerDiesWithSupervisor and
// TestExecSupervisorForwardsSignals (the helper-process pattern): asked
// through its environment, it is a whole supervisor process over the fake
// worker, with the real clock and stdin, stdout and stderr inherited, and its
// checked pass prints one line and returns 7.
func TestExecSupParent(t *testing.T) {
	if os.Getenv(supParentEnv) == "" {
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	argv := []string{self, "-test.run=^TestExecSupWorker$", "-test.count=1", "fake.test"}
	sup := newExecSup(&execEdge{exe: self, argv: argv, environ: os.Environ, stdin: os.Stdin}, argv[3:], os.Getenv, os.Stdout, os.Stderr)
	if sup == nil {
		t.Fatal("newExecSup refused: the worker does not run here")
	}
	fmt.Println("supervisor pid", os.Getpid()) // a test that kills this process, or waits for it gone, reads its pid here
	os.Exit(sup.run(func() int {
		fmt.Println("checked pass ran")
		if os.Getenv(supParentEnv) == "block" {
			time.Sleep(supWait) // a checked pass that runs long: only SIGQUIT (or the test's kill) ends it sooner
		}
		return 7
	}))
}

// supParent is a supervisor process (TestExecSupParent) a test started:
// its command, the pipe to its fake worker's commands, the file holding its
// and its worker's output, and cmd.Wait's one result.
type supParent struct {
	cmd     *exec.Cmd
	stdin   *os.File
	outPath string
	done    chan error // cmd.Wait's result, once
}

// startSupParent starts a supervisor process (TestExecSupParent) over the
// fake worker, with a pipe to the worker's commands as its stdin and its
// output in a file (no copying goroutine: a worker that outlives the
// supervisor cannot hold the supervisor's Wait). When group is true, the
// supervisor leads its own process group (Setpgid), so a test can signal P
// and W together as a terminal does without signalling itself, and cleanup
// kills the whole group. cmd.Wait runs once, in a goroutine; the test reads
// it through wait, under a bound. Both processes are ended at the end of the
// test (the worker by spinWorker's cleanup).
func startSupParent(t *testing.T, group bool) *supParent {
	t.Helper()
	if !execSupervised {
		t.Skip("the worker runs on Linux only")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	p := &supParent{stdin: wr, outPath: filepath.Join(t.TempDir(), "out"), done: make(chan error, 1)}
	out, err := os.Create(p.outPath)
	if err != nil {
		t.Fatal(err)
	}
	p.cmd = exec.Command(self, "-test.run=^TestExecSupParent$", "-test.count=1")
	p.cmd.Env = envWith(supParentEnv+"=1", execPreemptEnv+"=", "MANGOSIM_WATCHDOG=")
	p.cmd.Stdin, p.cmd.Stdout, p.cmd.Stderr = rd, out, out
	if group {
		p.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	p.cmd.WaitDelay = supQuiet // no output goroutine to wait for; a bound all the same
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { p.done <- p.cmd.Wait() }()
	t.Cleanup(func() {
		if group {
			_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		} else {
			_ = p.cmd.Process.Kill()
		}
		select {
		case <-p.done:
		case <-time.After(supWait):
		}
		wr.Close()
		rd.Close()
		out.Close()
	})
	return p
}

// supLoopResult is loop's return.
type supLoopResult struct {
	rc       int  // the supervisor's exit code; -1 when fallback is true
	fallback bool // true when P killed W and the checked pass should run
}

// runSupLoop runs s.loop over proc under supWait and returns its result.
// A nil lines makes an empty channel; a nil waited waits on proc in a
// goroutine.
func runSupLoop(t *testing.T, s *execSup, proc *exec.Cmd, lines <-chan supLine, waited chan error) supLoopResult {
	t.Helper()
	if lines == nil {
		lines = make(chan supLine)
	}
	if waited == nil {
		waited = make(chan error, 1)
		go func() { waited <- proc.Wait() }()
	}
	res := make(chan supLoopResult, 1)
	go func() {
		rc, fb := s.loop(&supWorker{cmd: proc, lines: lines, waited: waited})
		res <- supLoopResult{rc, fb}
	}()
	select {
	case r := <-res:
		return r
	case <-time.After(supWait):
		t.Fatalf("the loop did not return in %v", supWait)
		return supLoopResult{}
	}
}

// wait is the supervisor process's exit, under d: a supervisor still running
// at d fails the test here (its cleanup kills it), never at the package
// timeout.
func (p *supParent) wait(t *testing.T, d time.Duration, what string) error {
	t.Helper()
	select {
	case err := <-p.done:
		p.done <- err // the cleanup takes it again
		return err
	case <-time.After(d):
		t.Fatalf("the supervisor process still runs %v after %s:\n%s", d, what, p.output())
		return nil
	}
}

// output is what the supervisor and its worker printed so far.
func (p *supParent) output() string {
	b, _ := os.ReadFile(p.outPath)
	return string(b)
}

// spinWorker makes the parent's fake worker report its pid into pidFile and
// spin, and returns the pid once it has. The worker is killed at the end of
// the test whatever happened (it is this test binary, so killOwnWorker finds
// it), so no spinner outlives a failed row.
func spinWorker(t *testing.T, stdin *os.File, pidFile string) int {
	t.Helper()
	t.Cleanup(func() { killWorkerFrom(pidFile) })
	if _, err := fmt.Fprintf(stdin, "PID %s\nSPIN\n", pidFile); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(supWait)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(pidFile); err == nil && len(b) > 0 {
			pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
			if err != nil || pid <= 0 {
				t.Fatalf("the worker wrote %q as its pid", b)
			}
			return pid
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the worker did not report its pid in %v", supWait)
	return 0
}

// processGone says whether pid is no longer a live process (ESRCH, or a
// zombie whose parent died before reaping it).
func processGone(pid int) bool {
	if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		return true
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true
	}
	i := bytes.LastIndex(b, []byte(")"))
	f := strings.Fields(string(b[i+1:]))
	return len(f) > 0 && f[0] == "Z"
}

// waitGone waits for pid to be gone, under d.
func waitGone(pid int, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		if processGone(pid) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestExecWorkerDiesWithSupervisor (row C8): the parent-death signal follows
// the thread that forked the worker. SIGKILL to the supervisor process while
// its worker spins: the worker is gone within 2s. And with the supervisor
// alive but idle, 30s of fake-clock time with real thread churn around it
// (goroutines that lock their thread and exit, each ending an OS thread): the
// worker is still alive, and its own exit still passes through.
func TestExecWorkerDiesWithSupervisor(t *testing.T) {
	t.Run("a ended supervisor takes its worker", func(t *testing.T) {
		p := startSupParent(t, false)
		wpid := spinWorker(t, p.stdin, filepath.Join(t.TempDir(), "wpid"))
		if err := p.cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		if err := p.wait(t, supWait, "SIGKILL"); err == nil {
			t.Fatal("the ended supervisor was waited without an error")
		}
		if !waitGone(wpid, 2*time.Second) {
			t.Fatalf("the worker %d is still running 2s after its supervisor was ended: the parent-death signal did not reach it", wpid)
		}
	})
	t.Run("an idle supervisor keeps its worker through thread churn", func(t *testing.T) {
		f := startFakeSup(t, nil, nil)
		f.send(t, "B 3600000000000 TestX") // a 1h run (the fake worker assigns the id): no deadline is near
		f.waitStep(t, supBegin)
		for round := 0; round < 20; round++ {
			var wg sync.WaitGroup
			for i := 0; i < 50; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					runtime.LockOSThread() // this goroutine's exit ends its OS thread
				}()
			}
			wg.Wait()
			f.clock.advance(1500 * time.Millisecond)
		}
		f.send(t, "E")
		f.waitStep(t, supEnd)
		f.send(t, "EXIT 0")
		if rc := f.result(t); rc != 0 {
			t.Errorf("exit %d after 30s of fake time and 1000 ended threads, want 0 (the worker outlives the thread that forked it)\nstderr:\n%s", rc, f.stderr.String())
		}
	})
}

// TestExecSupervisorForwardsSignals (row C12): SIGQUIT to the supervisor
// process (what go test sends at its own limit) reaches the worker, whose
// goroutine dump (the spinning guest's) lands on the shared stderr, and the
// supervisor exits 2, as the runtime of one process holding the guest did.
// A supervisor that swallowed the signal runs on: the bounded wait fails.
func TestExecSupervisorForwardsSignals(t *testing.T) {
	p := startSupParent(t, false)
	wpid := spinWorker(t, p.stdin, filepath.Join(t.TempDir(), "wpid"))
	if err := p.cmd.Process.Signal(syscall.SIGQUIT); err != nil {
		t.Fatal(err)
	}
	err := p.wait(t, 10*time.Second, "SIGQUIT (the signal was not forwarded to the worker)")
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 2 {
		t.Fatalf("the supervisor exited with %v, want exit 2 after SIGQUIT\noutput:\n%s", err, p.output())
	}
	if o := p.output(); !strings.Contains(o, "SIGQUIT: quit") || !strings.Contains(o, "goroutine ") || !strings.Contains(o, "TestExecSupWorker") {
		t.Errorf("the worker's goroutine dump is not on the supervisor's stderr:\n%s", o)
	}
	if !waitGone(wpid, 2*time.Second) {
		t.Fatalf("the worker %d outlived the SIGQUIT", wpid)
	}
}

// TestExecSupervisorQuitInCheckedPass: once the supervisor has killed its
// worker and runs the checked pass itself, it holds the guest, so SIGQUIT
// (go test at its own limit) is its own again: the runtime dumps the
// supervisor's goroutines, the checked pass's among them, and exits 2. A
// supervisor that still caught SIGQUIT for a worker it already killed would
// swallow it and run on (here: its checked pass sleeps supWait).
func TestExecSupervisorQuitInCheckedPass(t *testing.T) {
	if !execSupervised {
		t.Skip("the worker runs on Linux only")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(t.TempDir(), "out")
	out, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^TestExecSupParent$", "-test.count=1")
	cmd.Env = envWith(supParentEnv+"=block", execPreemptEnv+"=", "MANGOSIM_WATCHDOG=")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = rd, out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	waited := false // the test took cmd.Wait's result from done
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		if !waited {
			<-done // killed: Wait returns at once
		}
		wr.Close()
		rd.Close()
		out.Close()
	})
	if _, err := fmt.Fprintln(wr, "RAW X 1"); err != nil { // a record of no known kind: kill, then the checked pass
		t.Fatal(err)
	}
	read := func() string { b, _ := os.ReadFile(outPath); return string(b) }
	deadline := time.Now().Add(supWait)
	for !strings.Contains(read(), "checked pass ran") {
		if time.Now().After(deadline) {
			t.Fatalf("the checked pass did not start in %v:\n%s", supWait, read())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGQUIT); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-done:
		waited = true
	case <-time.After(10 * time.Second):
		t.Fatalf("the supervisor runs on 10s after SIGQUIT in its checked pass (the signal was swallowed):\n%s", read())
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 2 {
		t.Fatalf("the supervisor exited with %v, want exit 2 after SIGQUIT\noutput:\n%s", err, read())
	}
	if o := read(); !strings.Contains(o, "SIGQUIT: quit") || !strings.Contains(o, "TestExecSupParent") {
		t.Errorf("the supervisor's own goroutine dump is not on its stderr:\n%s", o)
	}
}

// TestExecSupDecides: newExecSup supervises only with an executable path and
// a command line that ends with exec's own arguments, the watchdog off (unset
// or 0) and MANGOSIM_TIMEOUT_PREEMPT unset; anything else (a refused watchdog
// value included) is nil, and the caller runs checked.
func TestExecSupDecides(t *testing.T) {
	if !execSupervised {
		t.Skip("the worker runs on Linux only")
	}
	args := []string{"pkg.test", "-test.paniconexit0"}
	argv := append([]string{"mangosim", "exec"}, args...)
	env := func(kv ...string) func(string) string {
		return func(k string) string {
			for i := 0; i+1 < len(kv); i += 2 {
				if kv[i] == k {
					return kv[i+1]
				}
			}
			return ""
		}
	}
	rows := []struct {
		name   string
		e      *execEdge
		args   []string
		getenv func(string) string
		want   bool
	}{
		{"supervised", &execEdge{exe: "/x/mangosim", argv: argv}, args, env(), true},
		{"watchdog 0 is off", &execEdge{exe: "/x/mangosim", argv: argv}, args, env("MANGOSIM_WATCHDOG", "0s"), true},
		{"preempt set to something else than 1", &execEdge{exe: "/x/mangosim", argv: argv}, args, env(execPreemptEnv, "0"), true},
		{"no edge", nil, args, env(), false},
		{"no executable path", &execEdge{argv: argv}, args, env(), false},
		{"no args", &execEdge{exe: "/x/mangosim", argv: argv}, nil, env(), false},
		{"argv shorter than args", &execEdge{exe: "/x/mangosim", argv: args[1:]}, args, env(), false},
		{"argv does not end with args", &execEdge{exe: "/x/mangosim", argv: append([]string{"mangosim", "exec"}, "other.test", "-test.paniconexit0")}, args, env(), false},
		{"watchdog armed", &execEdge{exe: "/x/mangosim", argv: argv}, args, env("MANGOSIM_WATCHDOG", "1s"), false},
		{"watchdog refused", &execEdge{exe: "/x/mangosim", argv: argv}, args, env("MANGOSIM_WATCHDOG", "soon"), false},
		{"preempt", &execEdge{exe: "/x/mangosim", argv: argv}, args, env(execPreemptEnv, "1"), false},
	}
	for _, r := range rows {
		if got := newExecSup(r.e, r.args, r.getenv, io.Discard, io.Discard) != nil; got != r.want {
			t.Errorf("%s: supervised %v, want %v", r.name, got, r.want)
		}
	}
}

// ---- source belts ----

// TestExecRunModuleSites: in the package's non-test code, host.RunModule is
// called in exactly two functions, (*execPlan).runT and (*execRun).run: the
// first is the one place a mangosim exec run is made, where the worker's B
// and E records surround it for the listing run, every test run and the
// faults-off baseline alike; the second is replay -exec and shrink -exec,
// which stay checked and unsupervised. A new run site would be a run the
// supervisor never hears of (a spinner nobody ends), so it fails here.
func TestExecRunModuleSites(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("listing the package's files: %v (%d)", err, len(files))
	}
	var sites []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			if callsRunModule(fn.Body) {
				sites = append(sites, funcName(fn))
			}
		}
	}
	if want := []string{"(*execPlan).runT", "(*execRun).run"}; !slices.Equal(sites, want) {
		t.Errorf("host.RunModule is called in %v, want exactly %v", sites, want)
	}
}

// callsRunModule says whether b calls host.RunModule.
func callsRunModule(b *ast.BlockStmt) bool {
	var hit bool
	ast.Inspect(b, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			if s, ok := c.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "RunModule" {
				if id, ok := s.X.(*ast.Ident); ok && id.Name == "host" {
					hit = true
				}
			}
		}
		return !hit
	})
	return hit
}

// funcName is a function declaration's name with its receiver's type.
func funcName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	return "(" + types.ExprString(fn.Recv.List[0].Type) + ")." + fn.Name.Name
}

// TestExecSupervisorPlatformSplit (the GOOS row): the worker is a Linux
// build (exec_super_linux.go: the parent-death signal, the FIFO) and every
// other build says so with execSupervised false (exec_super_other.go), which
// is what this binary carries.
func TestExecSupervisorPlatformSplit(t *testing.T) {
	linux, err := os.ReadFile("exec_super_linux.go")
	if err != nil {
		t.Fatal(err)
	}
	other, err := os.ReadFile("exec_super_other.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(linux), "//go:build linux\n\n") || !strings.Contains(string(linux), "Pdeathsig: syscall.SIGKILL") || !strings.Contains(string(linux), "const execSupervised = true") {
		t.Errorf("exec_super_linux.go: want the linux build tag, the parent-death signal SIGKILL and execSupervised = true:\n%s", linux)
	}
	if !strings.HasPrefix(string(other), "//go:build !linux\n\n") || !strings.Contains(string(other), "const execSupervised = false") {
		t.Errorf("exec_super_other.go: want the !linux build tag and execSupervised = false:\n%s", other)
	}
	if execSupervised != (runtime.GOOS == "linux") {
		t.Errorf("execSupervised is %v on %s, want it true on Linux only", execSupervised, runtime.GOOS)
	}
}

// TestExecSupervisorTickOrder (row C6, the tick path): what is already on the
// pipe, or W's exit, when the deadline timer fires counts before the
// deadline does. The loop runs on a hand-built supervisor whose one run's
// timer has fired before the loop starts, so the tick is its first step; the
// hook delivers an E (or W's exit) at that tick, exactly when it raced the
// timer. Either one must end the package without a kill: a loop that killed
// here would throw away a finished worker's verdicts and run the package
// again, two reports on stdout. The worker is a real process (sleep), so a
// wrong kill has something to kill and the row fails by its assertion.
func TestExecSupervisorTickOrder(t *testing.T) {
	if !execSupervised {
		t.Skip("the worker runs on Linux only")
	}
	rows := []struct {
		name   string
		atTick func(lines chan<- supLine, waited chan<- error) // what arrives with the tick
		atEnd  func(waited chan<- error)                       // what follows the run's E (nil: nothing)
	}{
		{"an E that came with the tick ends the run, then W's exit is the answer",
			func(lines chan<- supLine, _ chan<- error) { lines <- supLine{text: "E 1"} },
			func(waited chan<- error) { waited <- nil }},
		{"W's exit that came with the tick is the answer",
			func(_ chan<- supLine, waited chan<- error) { waited <- nil },
			nil},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			proc := exec.Command("sleep", "60")
			if err := proc.Start(); err != nil {
				t.Fatal(err)
			}
			waited := make(chan error, 2) // the test's exit, then sleep's own once it is killed
			go func() { waited <- proc.Wait() }()
			t.Cleanup(func() { _ = proc.Process.Kill() })
			lines := make(chan supLine, 2)
			clock := &fakeClock{now: time.Unix(0, 0)}
			var stderr bytes.Buffer
			s := &execSup{stderr: &stderr, clock: clock, open: map[int64]*supRun{}}
			if why := s.record("B 1 1000000000 TestX"); why != "" {
				t.Fatal(why)
			}
			clock.advance(3 * time.Second) // B + timeout + grace: the timer has fired
			ticks, kills := 0, 0
			execSupHook = func(ev execSupEvent) {
				switch ev {
				case supTick:
					ticks++
					row.atTick(lines, waited)
				case supEnd:
					if row.atEnd != nil {
						row.atEnd(waited)
					}
				case supKill:
					kills++
				}
			}
			t.Cleanup(func() { execSupHook = nil })
			if r := runSupLoop(t, s, proc, lines, waited); r.fallback || r.rc != 0 || kills != 0 {
				t.Errorf("loop returned exit %d, fallback %v after %d kills; want exit 0, no fallback, no kill\nstderr:\n%s", r.rc, r.fallback, kills, stderr.String())
			}
			if ticks != 1 {
				t.Errorf("%d ticks, want 1 (the fired timer was the loop's first step)", ticks)
			}
			if strings.Contains(stderr.String(), "the worker was stopped") {
				t.Errorf("a fallback line:\n%s", stderr.String())
			}
		})
	}
}

// TestExecSupervisorNoWorker (row C6, the state matrix's "W could not
// start" cell): a worker P cannot start (its executable gone, or no control
// pipe) is one stderr line, then the checked pass, whose code is the
// process's: never a pass of its own, and no worker counted.
func TestExecSupervisorNoWorker(t *testing.T) {
	if !execSupervised {
		t.Skip("the worker runs on Linux only")
	}
	rows := []struct {
		name   string
		setup  func(t *testing.T) (argv, args []string)
		stderr string
	}{
		{"the worker's executable is missing", func(t *testing.T) ([]string, []string) {
			return []string{filepath.Join(t.TempDir(), "gone"), "x"}, []string{"x"}
		}, "mangosim exec: starting the worker: "},
		{"the control pipe cannot be made", func(t *testing.T) ([]string, []string) {
			t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
			return nil, nil
		}, "mangosim exec: making the control pipe: "},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			argv, args := row.setup(t)
			workers, before := execWorkers.Load(), fallbacks()
			f := startFakeSup(t, argv, args)
			if rc := f.result(t); rc != 7 || f.checked != 1 {
				t.Errorf("exit %d after %d checked passes, want 7 (the checked pass's) after 1\nstderr:\n%s", rc, f.checked, f.stderr.String())
			}
			if se := f.stderr.String(); strings.Count(se, row.stderr) != 1 || !strings.Contains(se, "; running with the loop checks compiled\n") {
				t.Errorf("stderr does not say %q once, then the checked pass:\n%s", row.stderr, se)
			}
			if execWorkers.Load() != workers || fallbacks() != before {
				t.Errorf("counters: workers %d->%d, fallbacks %d->%d; want both unchanged", workers, execWorkers.Load(), before, fallbacks())
			}
		})
	}
}

// orphanWait bounds how long a killed parent's supervisor and its worker may
// take to be gone: the watch polls every execSupParentPoll, so the pair is
// gone in well under a second, and a bound this wide holds on a loaded box.
const orphanWait = 10 * time.Second

// supOrphaned is a supervisor process (TestExecSupParent) that a parent of
// its own holds (an sh that forks it and waits), the way go test holds P:
// taking that parent orphans P while its worker runs, which no test of this
// package can do to a process it started itself.
type supOrphaned struct {
	supPID  int        // the supervisor's pid, from its first stdout line
	parent  *exec.Cmd  // the sh holding it
	stdin   *os.File   // the worker's commands
	outPath string     // the supervisor's and the worker's output
	done    chan error // sh's cmd.Wait, once
}

// output is what the supervisor and its worker printed so far.
func (p *supOrphaned) output() string {
	b, _ := os.ReadFile(p.outPath)
	return string(b)
}

// startSupOrphaned starts the supervisor under its own parent and waits for
// it to report its pid. The worker is not started yet: the test speaks for
// it through stdin, as startSupParent's tests do.
func startSupOrphaned(t *testing.T) *supOrphaned {
	t.Helper()
	if !execSupervised {
		t.Skip("the worker runs on Linux only")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	p := &supOrphaned{stdin: wr, outPath: filepath.Join(t.TempDir(), "out"), done: make(chan error, 1)}
	out, err := os.Create(p.outPath)
	if err != nil {
		t.Fatal(err)
	}
	// sh forks the supervisor (a list, so no last-command exec) and waits for
	// it: the supervisor's parent is the sh, and killing the sh re-parents
	// the supervisor. Foreground, never `&`: a shell moves an asynchronous
	// command's stdin to /dev/null, and the worker's commands come in on
	// this pipe.
	p.parent = exec.Command("sh", "-c", fmt.Sprintf("%q -test.run=^%s$ -test.count=1; exit $?", self, "TestExecSupParent"))
	p.parent.Env = envWith(supParentEnv+"=1", execPreemptEnv+"=", "MANGOSIM_WATCHDOG=")
	p.parent.Stdin, p.parent.Stdout, p.parent.Stderr = rd, out, out
	p.parent.WaitDelay = supQuiet
	if err := p.parent.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { p.done <- p.parent.Wait() }()
	deadline := time.Now().Add(supWait)
	for p.supPID == 0 && time.Now().Before(deadline) {
		if f := strings.Fields(p.output()); len(f) > 2 && f[0] == "supervisor" && f[1] == "pid" {
			if n, err := strconv.Atoi(f[2]); err == nil && n > 0 {
				p.supPID = n
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if p.supPID == 0 {
		t.Fatalf("the supervisor did not report its pid in %v:\n%s", supWait, p.output())
	}
	t.Cleanup(func() {
		killOwnWorker(p.supPID) // a leak the assertions caught still must not outlive the test
		_ = p.parent.Process.Kill()
		select {
		case <-p.done:
		case <-time.After(supWait):
		}
		wr.Close()
		rd.Close()
		out.Close()
	})
	return p
}

// TestExecSupervisorOrphanedByParent: the parent watch end to end, in real
// processes (the loop-level rows are TestExecSupervisorParentGone's). The
// supervisor runs under a parent of its own, its worker reports its pid and
// spins:
//   - SIGKILL to that parent (a killed go test): the supervisor and its
//     worker are both gone within orphanWait, the parent line is on the
//     supervisor's stderr, and no checked pass ran (nothing was left to run
//     one for);
//   - the parent alive, the worker told to exit: the exit code passes
//     through, both processes are gone, and no parent line — a run whose
//     parent lives never sees the watch fire.
//
// A mutant that removes the watch leaves both processes running, and fails
// the first row here on its bounded wait.
func TestExecSupervisorOrphanedByParent(t *testing.T) {
	t.Run("the parent dies: the supervisor stops its worker and exits", func(t *testing.T) {
		p := startSupOrphaned(t)
		wpid := spinWorker(t, p.stdin, filepath.Join(t.TempDir(), "wpid"))
		if err := p.parent.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-p.done:
			p.done <- err // the cleanup takes it again
		case <-time.After(orphanWait):
			t.Fatalf("the parent sh still runs %v after its SIGKILL", orphanWait)
		}
		if !waitGone(p.supPID, orphanWait) {
			t.Errorf("the supervisor %d still runs %v after its parent died:\n%s", p.supPID, orphanWait, p.output())
		}
		if !waitGone(wpid, orphanWait) {
			t.Errorf("the worker %d still runs %v after its supervisor's parent died", wpid, orphanWait)
		}
		if o := p.output(); !strings.Contains(o, "the parent went away") {
			t.Errorf("the supervisor did not say why it exited:\n%s", o)
		}
		if o := p.output(); strings.Contains(o, "checked pass ran") {
			t.Errorf("the orphaned supervisor ran a checked pass:\n%s", o)
		}
	})
	t.Run("the parent alive: a run that finishes normally behaves as before", func(t *testing.T) {
		p := startSupOrphaned(t)
		pidFile := filepath.Join(t.TempDir(), "wpid")
		t.Cleanup(func() { killWorkerFrom(pidFile) })
		var pid int
		if _, err := fmt.Fprintf(p.stdin, "PID %s\n", pidFile); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(supWait)
		for pid == 0 && time.Now().Before(deadline) {
			if b, err := os.ReadFile(pidFile); err == nil {
				pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			}
			time.Sleep(10 * time.Millisecond)
		}
		if pid == 0 {
			t.Fatalf("the worker did not report its pid in %v:\n%s", supWait, p.output())
		}
		if _, err := fmt.Fprintln(p.stdin, "EXIT 0"); err != nil { // no SPIN: the worker reads this line and ends
			t.Fatal(err)
		}
		select {
		case err := <-p.done:
			p.done <- err // the cleanup takes it again
			if err != nil {
				t.Fatalf("the supervisor's parent ended with %v, want a clean wait after the exit code passed through:\n%s", err, p.output())
			}
		case <-time.After(orphanWait):
			t.Fatalf("the supervisor did not pass its worker's exit through in %v:\n%s", orphanWait, p.output())
		}
		if o := p.output(); strings.Contains(o, "the parent went away") {
			t.Errorf("the watch fired under a live parent:\n%s", o)
		}
		if !waitGone(p.supPID, orphanWait) || !waitGone(pid, orphanWait) {
			t.Errorf("a normal run left the supervisor %d or its worker %d behind", p.supPID, pid)
		}
	})
}
