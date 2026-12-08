package main

// The counting regression tests of exec's speed (the exec-speed plan):
// each runs the user's path, eval "$(mangosim env)" then go test -exec, with
// this test binary as the exec program, and reads the counters the exec run
// left. Counts, not times, so they hold on a loaded box (R25).

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

const (
	// counterFileEnv set: this test binary is the exec program. It runs
	// execMain on its arguments and appends one counters line to the file.
	counterFileEnv = "MANGOSIM_TEST_COUNTERS"
	// counterDamageEnv=1: rename runtime.poll_oneoff in the test binary's
	// Go function table first (the positive control: not Fast).
	counterDamageEnv = "MANGOSIM_TEST_DAMAGE"
	// counterKeepEnv: where the exec program copies the test binary it got.
	counterKeepEnv = "MANGOSIM_TEST_KEEP"
)

// counterExec is the wrapper go test -exec runs: this test binary, told to
// run only the test that turns into mangosim exec (its name fills %s).
// Its stderr also goes to a file: go test shows a passing package's output
// only with -v.
const counterExec = "#!/bin/sh\nexec \"$MANGOSIM_TEST_SELF\" -test.run='^%s$' -test.count=1 \"$@\" 2>>\"$MANGOSIM_TEST_STDERR\"\n"

// execCounted is mangosim exec run by this test binary (flag.Args(): the
// test binary go test built, then its -test.* flags), with the counters
// line appended to $MANGOSIM_TEST_COUNTERS after it returns. The line is
// fast=N slow=N rc=N compiles=N one=N hashes=N checked=N workers=N fallbacks=N:
// the host configs built on each path, the exit code, how many times the
// process's Compiler called CompileModule (Compiles; -1 when no config was
// built), whether every config carried that one Compiler (1) or another (0),
// read off execCompilerHook, how many times the process hashed the test
// binary whole (host.ModuleHashes; PR 3's counter), the host configs built
// with a Ctx (a checked run), the workers this process started and the ones
// it killed (exec speed PR 4b's counters). The run goes through the edge
// (execMainEdge with the process's own command line), so on Linux it is
// supervised unless the fixture's MANGOSIM_TIMEOUT_PREEMPT=1 is overridden:
// a worker is this test binary re-exec'd to this test, runs execCounted too
// and writes its own line before the supervisor writes its.
func execCounted() {
	args := flag.Args()
	b, err := os.ReadFile(args[0])
	if err == nil {
		err = os.WriteFile(os.Getenv(counterKeepEnv), b, 0o644)
	}
	if err == nil && os.Getenv(counterDamageEnv) == "1" {
		old := []byte("runtime.poll_oneoff\x00")
		if n := bytes.Count(b, old); n != 1 {
			err = fmt.Errorf("runtime.poll_oneoff is in the binary %d times", n)
		}
		args[0] = args[0] + ".damaged"
		if err == nil {
			err = os.WriteFile(args[0], bytes.Replace(b, old, []byte("runtime.poll_oneofx\x00"), 1), 0o755)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "execCounted:", err)
		os.Exit(9)
	}
	var comps []*host.Compiler
	execCompilerHook = func(c *host.Compiler) { comps = append(comps, c) }
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "execCounted:", err)
		os.Exit(9)
	}
	rc := execMainEdge(&execEdge{exe: self, argv: os.Args, environ: os.Environ, stdin: os.Stdin}, args, os.Getenv, os.Stdout, os.Stderr)
	compiles, one := -1, 1
	if len(comps) > 0 {
		compiles = comps[0].Compiles()
		for _, c := range comps[1:] {
			if c != comps[0] {
				one = 0
			}
		}
	}
	line := fmt.Sprintf("fast=%d slow=%d rc=%d compiles=%d one=%d hashes=%d checked=%d workers=%d fallbacks=%d\n", execFastConfigs.Load(), execSlowConfigs.Load(), rc, compiles, one, host.ModuleHashes(), execCheckedConfigs.Load(), execWorkers.Load(), execFallbacks.Load())
	f, err := os.OpenFile(os.Getenv(counterFileEnv), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err == nil {
		_, err = f.WriteString(line)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "execCounted:", err)
		os.Exit(9)
	}
	os.Exit(rc)
}

// envWith is the process's environment with each "KEY=value" of extra in
// place of its own KEY (a duplicate would lose: a Go process reads the first
// mention of a key, so appending HOME=x to an environment that has HOME
// changes nothing in the child).
func envWith(extra ...string) []string {
	drop := map[string]bool{}
	for _, e := range extra {
		k, _, _ := strings.Cut(e, "=")
		drop[k] = true
	}
	var env []string
	for _, e := range os.Environ() {
		if k, _, _ := strings.Cut(e, "="); !drop[k] {
			env = append(env, e)
		}
	}
	return append(env, extra...)
}

// counterPaths are the files one go test -exec run of the fixture uses.
type counterPaths struct {
	wrap, counts, keep, stderr, out string
}

// counterTmp makes the fixture's files under one fresh temp dir.
func counterTmp(t *testing.T) counterPaths {
	t.Helper()
	tmp := t.TempDir()
	return counterPaths{filepath.Join(tmp, "exec"), filepath.Join(tmp, "counts"), filepath.Join(tmp, "kept.wasm"), filepath.Join(tmp, "stderr"), t.TempDir()}
}

// goCacheDir is the go command's build cache in this test process (`go env
// GOCACHE`): what a sub-run gets as its GOCACHE. A sub-run whose HOME is a
// temp dir would else use $HOME/.cache/go-build when the caller does not
// export GOCACHE (GitHub Actions does not; our shells do), so what exists
// under that HOME would depend on the caller's environment.
func goCacheDir(t *testing.T) string {
	t.Helper()
	b, err := exec.Command("go", "env", "GOCACHE").Output()
	if err != nil || len(strings.Fields(string(b))) != 1 {
		t.Fatalf("go env GOCACHE: %v\n%s", err, b)
	}
	return strings.TrimSpace(string(b))
}

// counterEnv is envWith of the fixture's own settings on top of extra, for
// the paths p.
func (p counterPaths) env(t *testing.T, extra ...string) []string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.wrap, []byte(fmt.Sprintf(counterExec, t.Name())), 0o755); err != nil {
		t.Fatal(err)
	}
	// The fixture's own settings come first, so an extra of the same key wins
	// (os/exec keeps the last of a duplicate): the cache rows set MANGOSIM_J=1,
	// because with J workers a Fast pool makes up to J runtimes and Compiles
	// counts each. GOCACHE is the test process's, so a row's HOME=<temp dir>
	// never makes the go command create <temp dir>/.cache/go-build. These rows
	// are about one process's runs, so the exec program runs checked (no
	// worker: exec speed PR 4b's MANGOSIM_TIMEOUT_PREEMPT=1); the supervisor's
	// rows (exec_super_test.go) override it with an empty value.
	return envWith(append([]string{"MANGOSIM_TEST_SELF=" + self, "MANGOSIM_TEST_WRAP=" + p.wrap, counterFileEnv + "=" + p.counts,
		counterKeepEnv + "=" + p.keep, "MANGOSIM_TEST_STDERR=" + p.stderr, "MANGOSIM_OUT=" + p.out, "MANGOSIM_SEEDS=1:4", "MANGOSIM_J=2",
		execPreemptEnv + "=1", "GOCACHE=" + goCacheDir(t)}, extra...)...)
}

// counterFields is the number of fields of a counters line (execCounted).
const counterFields = 9

// goTestCounted runs eval "$(mangosim env)" then go test -count=1 -exec
// <this binary as mangosim exec> . in dir with extra env, as a user does, and
// returns go test's exit code, its output and the exec program's stderr, the
// counter lines and the test
// binary go test built.
func goTestCounted(t *testing.T, dir string, extra ...string) (int, string, []string, []byte) {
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
	wasm, _ := os.ReadFile(p.keep)
	errb, _ := os.ReadFile(p.stderr)
	return code, string(out) + string(errb), strings.Fields(string(b)), wasm
}

// TestExecGoTestStrippedIsFast (PR 1's counting test): the binary go test
// -exec hands to mangosim exec has no name section, and every guest run
// exec makes of it takes the Fast path (no non-Fast run), with no warning.
// Positive control: the same binary with runtime.poll_oneoff renamed in its
// function table runs every seed on the non-Fast path, with the same
// verdict, and exec says why on stderr.
func TestExecGoTestStrippedIsFast(t *testing.T) {
	if os.Getenv(counterFileEnv) != "" {
		execCounted()
		return
	}
	if testing.Short() {
		t.Skip("builds a test binary through mangosim env")
	}
	dir := filepath.Join(testWd, httptestDir)
	rc, out, counts, wasm := goTestCounted(t, dir)
	if rc != 0 || len(counts) != counterFields || counts[1] != "slow=0" || counts[0] == "fast=0" || counts[2] != "rc=0" {
		t.Fatalf("go test -exec: exit %d, counters %q; want exit 0 and only Fast runs\n%s", rc, counts, out)
	}
	if hasNameSection(t, wasm) || len(wasm) == 0 {
		t.Fatalf("the binary go test built has a name section (or none was kept: %d bytes): the test is not about the stripped case", len(wasm))
	}
	if strings.Contains(out, "cannot take the fast path") {
		t.Fatalf("exec warned on a Fast binary:\n%s", out)
	}
	rc, out, counts, _ = goTestCounted(t, dir, counterDamageEnv+"=1")
	if rc != 0 || len(counts) != counterFields || counts[0] != "fast=0" || counts[1] == "slow=0" || counts[2] != "rc=0" {
		t.Fatalf("damaged table: exit %d, counters %q; want exit 0 and only non-Fast runs\n%s", rc, counts, out)
	}
	if n := strings.Count(out, "cannot take the fast path (Go function table: no runtime.poll_oneoff"); n != 1 {
		t.Fatalf("damaged table: the not-Fast warning is in the output %d times, want once:\n%s", n, out)
	}
	t.Logf("fast: %s; damaged: %s", "ok", strings.Join(counts, " "))
}

// TestExecCompileCacheCounts (PR 2's counting test): through the user's path,
// a cold go test -exec process on an empty cache dir compiles the guest once
// (one entry written, whatever the seed count and J: Compiles 1), a warm
// process on that dir compiles nothing (the same file names, inodes and
// mtimes before and after; Compiles 1 is the load, which is the call a
// per-run recompile would raise), every config of both carries the one
// Compiler, both give the same output, and each process hashed the module
// once (hashes 1). Positive control: MANGOSIM_CACHE=off
// writes no entry anywhere (HOME is a temp dir), and the in-memory compile
// count is 1. Row 2's other half runs here too: unset writes under the user
// cache dir.
func TestExecCompileCacheCounts(t *testing.T) {
	if os.Getenv(counterFileEnv) != "" {
		execCounted()
		return
	}
	if testing.Short() {
		t.Skip("builds a test binary through mangosim env")
	}
	dir := filepath.Join(testWd, httptestDir)
	counted := func(step string, rc int, out string, counts []string) {
		t.Helper()
		if rc != 0 || len(counts) != counterFields || counts[1] != "slow=0" || counts[2] != "rc=0" || counts[3] != "compiles=1" || counts[4] != "one=1" || counts[5] != "hashes=1" {
			t.Fatalf("%s: exit %d, counters %q; want exit 0, Compiles 1, one Compiler, Fast only, hashes 1\n%s", step, rc, counts, out)
		}
	}
	cache := filepath.Join(t.TempDir(), "cache")
	home := filepath.Join(t.TempDir(), "home")
	rc, coldOut, cold, _ := goTestCounted(t, dir, "MANGOSIM_J=1", "MANGOSIM_CACHE="+cache, "HOME="+home, "XDG_CACHE_HOME=")
	counted("cold", rc, coldOut, cold)
	entries := cacheEntries(t, cache)
	if len(entries) != 1 {
		t.Fatalf("cold: %d entries under %s, want 1\n%s", len(entries), cache, coldOut)
	}
	rc, warmOut, warm, _ := goTestCounted(t, dir, "MANGOSIM_J=1", "MANGOSIM_CACHE="+cache, "HOME="+home, "XDG_CACHE_HOME=")
	counted("warm", rc, warmOut, warm)
	if diff := entriesDiff(entries, cacheEntries(t, cache)); diff != "" {
		t.Fatalf("warm process replaced or added an entry (nothing should be compiled):\n%s", diff)
	}
	if a, b := maskCounterOut(t, coldOut), maskCounterOut(t, warmOut); a != b {
		t.Fatalf("cold and warm output differ:\n-- cold --\n%s\n-- warm --\n%s", a, b)
	}
	// Positive control: off compiles in memory (Compiles 1) and writes no entry
	// anywhere: nothing at all under the user cache dir (<home>/.cache). The go
	// command's own GOCACHE is not under this HOME (counterPaths.env pins it),
	// so it does not make the dir either; the stat of the whole .cache is what
	// catches an off that writes a compile cache anywhere in it, not only under
	// mangosim/.
	rc, offOut, off, _ := goTestCounted(t, dir, "MANGOSIM_J=1", "MANGOSIM_CACHE=off", "HOME="+home, "XDG_CACHE_HOME=")
	counted("off", rc, offOut, off)
	if _, err := os.Stat(filepath.Join(home, ".cache")); !os.IsNotExist(err) {
		t.Fatalf("MANGOSIM_CACHE=off: something is under %s/.cache (%v)", home, err)
	}
	// Row 2: unset writes under the user cache dir, once.
	rc, unOut, un, _ := goTestCounted(t, dir, "MANGOSIM_J=1", "MANGOSIM_CACHE=", "HOME="+home, "XDG_CACHE_HOME=") // empty, not the TestMain dir this process holds
	counted("unset", rc, unOut, un)
	if n := len(cacheEntries(t, filepath.Join(home, ".cache", "mangosim", "wazero"))); n != 1 {
		t.Fatalf("unset: %d entries under the user cache dir, want 1", n)
	}
	if a, b := maskCounterOut(t, coldOut), maskCounterOut(t, offOut); a != b {
		t.Fatalf("cached and in-memory output differ:\n-- cache --\n%s\n-- off --\n%s", a, b)
	}
	t.Logf("cold: %s; warm: %s; off: %s", strings.Join(cold, " "), strings.Join(warm, " "), strings.Join(off, " "))
}

// TestExecHashesModuleOnce (PR 3's counting test): through the user's path, a
// process hashes the test binary exactly once (host.ModuleHashes: the Load in
// execPrepare), for seeds 1:5 and for seeds 1:50, at J=1 and at the fixture's
// J; the runs are Fast, on the one Compiler, and at J=1 Compiles is 1 as
// before (TestExecCompileCacheCounts). Positive control: a run through a
// []byte entry point counts one hash per run (host's TestModuleHashesOnce and
// TestModuleBytesFormSeesChange); on the base the per-run hash was
// (*Compiler).fix under host.Run, which the mutant "a per-run hash left in
// exec" (runT through host.Run) puts back, and this row sees as 1 + seeds.
func TestExecHashesModuleOnce(t *testing.T) {
	if os.Getenv(counterFileEnv) != "" {
		execCounted()
		return
	}
	if testing.Short() {
		t.Skip("builds a test binary through mangosim env")
	}
	dir := filepath.Join(testWd, httptestDir)
	for _, c := range []struct {
		seeds, j string // MANGOSIM_SEEDS; MANGOSIM_J, "" for the fixture's default
	}{{"1:5", "1"}, {"1:5", ""}, {"1:50", "1"}, {"1:50", ""}} {
		extra := []string{"MANGOSIM_SEEDS=" + c.seeds}
		if c.j != "" {
			extra = append(extra, "MANGOSIM_J="+c.j)
		}
		rc, out, counts, _ := goTestCounted(t, dir, extra...)
		label := fmt.Sprintf("seeds %s, J %s", c.seeds, c.j)
		if rc != 0 || len(counts) != counterFields || counts[0] == "fast=0" || counts[1] != "slow=0" || counts[2] != "rc=0" || counts[3] == "compiles=0" || counts[4] != "one=1" || counts[5] != "hashes=1" {
			t.Fatalf("%s: exit %d, counters %q; want exit 0, Fast runs only, Compiles at least 1, one Compiler, hashes 1\n%s", label, rc, counts, out)
		}
		if c.j == "1" && counts[3] != "compiles=1" {
			t.Fatalf("%s: counters %q; at J=1 want compiles=1\n%s", label, counts, out)
		}
		t.Logf("%s: %s", label, strings.Join(counts, " "))
	}
}

// maskCounterOut is go test's output of a counted run with what may differ
// between two runs of the same thing masked: the package's test time and the
// temp dirs (named after this test).
func maskCounterOut(t *testing.T, out string) string {
	dur := regexp.MustCompile(`(?m)\t[0-9.]+s(\t|$)`)
	tmp := regexp.MustCompile(`\S*` + regexp.QuoteMeta(t.Name()) + `[0-9]+/[0-9]+(/[^ \t",:]+)*`)
	return tmp.ReplaceAllString(dur.ReplaceAllString(out, "\tXs$1"), "$T")
}
