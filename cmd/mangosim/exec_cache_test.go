package main

// The persistent compile cache of mangosim exec (exec-speed PR 2), rows 2-7
// of the plan and the fail-closed rows around the first-compile fallback.
// TestExecCompileCacheCounts, the counting test, is in exec_counters_test.go
// with the fixture these build on.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

// cacheStamp is what a warm process must leave alone: the identity of a
// cache entry file.
type cacheStamp struct {
	ino   uint64    // inode
	mtime time.Time // mtime
	size  int64     // bytes
}

// cacheEntries is every regular file directly inside a wazero-* subdirectory
// of dir, by path (wazero's compiled-module entries): empty when dir has none.
func cacheEntries(t *testing.T, dir string) map[string]cacheStamp {
	t.Helper()
	es := map[string]cacheStamp{}
	subs, _ := filepath.Glob(filepath.Join(dir, "wazero-*"))
	for _, sub := range subs {
		fi, err := os.Stat(sub)
		if err != nil || !fi.IsDir() {
			continue
		}
		fs, err := os.ReadDir(sub)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range fs {
			fi, err := f.Info()
			if err != nil || !fi.Mode().IsRegular() {
				continue
			}
			p := filepath.Join(sub, f.Name())
			es[p] = cacheStamp{fi.Sys().(*syscall.Stat_t).Ino, fi.ModTime(), fi.Size()}
		}
	}
	return es
}

// entriesDiff names what differs between two entry sets; "" when they are the
// same files with the same inodes, mtimes and sizes.
func entriesDiff(a, b map[string]cacheStamp) string {
	var d []string
	for p, sa := range a {
		sb, ok := b[p]
		if !ok {
			d = append(d, "gone: "+p)
			continue
		}
		if sa != sb {
			d = append(d, fmt.Sprintf("replaced: %s (%d %v %d -> %d %v %d)", p, sa.ino, sa.mtime, sa.size, sb.ino, sb.mtime, sb.size))
		}
	}
	for p := range b {
		if _, ok := a[p]; !ok {
			d = append(d, "new: "+p)
		}
	}
	return strings.Join(d, "\n")
}

// countedRun is one go test -exec of the fixture, started (goTestCountedStart)
// and collected (wait): its exit code, output and counter line.
type countedRun struct {
	cmd *exec.Cmd
	p   counterPaths
	out *bytes.Buffer
}

// goTestCountedStart starts the run goTestCounted makes and returns at once,
// so several can run on one cache dir at the same time.
func goTestCountedStart(t *testing.T, dir string, extra ...string) *countedRun {
	t.Helper()
	rc, envOut, se := runEnv(t, dir)
	if rc != 0 {
		skipNoOverlayStderr(t, rc, se)
	}
	p := counterTmp(t)
	c := exec.Command("sh", "-c", envOut+"\nexec go test -count=1 -exec \"$MANGOSIM_TEST_WRAP\" .\n")
	c.Dir = dir
	c.Env = p.env(t, extra...)
	var buf bytes.Buffer // one writer for both streams: exec.Cmd shares it, as CombinedOutput does
	c.Stdout, c.Stderr = &buf, &buf
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	return &countedRun{c, p, &buf}
}

// wait collects the run: go test's exit code, its output with the exec
// program's stderr, and the counters line.
func (r *countedRun) wait(t *testing.T) (int, string, []string) {
	t.Helper()
	err := r.cmd.Wait()
	out := r.out.Bytes()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(r.p.counts)
	errb, _ := os.ReadFile(r.p.stderr)
	return code, string(out) + string(errb), strings.Fields(string(b))
}

// TestExecCacheConcurrentCold (row 3): eight go test -exec processes start
// together on one empty cache dir. Every one passes with the counters of a
// process that compiled once (its own first compile; wazero's write is a temp
// file renamed into place, so a concurrent reader sees a whole entry or none,
// and two writers of one key write the same bytes), their outputs are the
// same, and the dir holds one entry.
func TestExecCacheConcurrentCold(t *testing.T) {
	if os.Getenv(counterFileEnv) != "" {
		execCounted()
		return
	}
	if testing.Short() {
		t.Skip("builds a test binary through mangosim env")
	}
	dir := filepath.Join(testWd, httptestDir)
	cache := filepath.Join(t.TempDir(), "cache")
	home := filepath.Join(t.TempDir(), "home")
	const n = 8
	runs := make([]*countedRun, n)
	for i := range runs {
		runs[i] = goTestCountedStart(t, dir, "MANGOSIM_J=1", "MANGOSIM_CACHE="+cache, "HOME="+home, "XDG_CACHE_HOME=")
	}
	var outs []string
	for i, r := range runs {
		rc, out, counts := r.wait(t)
		if rc != 0 || len(counts) != counterFields || counts[2] != "rc=0" || counts[3] != "compiles=1" || counts[4] != "one=1" {
			t.Fatalf("process %d: exit %d, counters %q; want exit 0, Compiles 1, one Compiler\n%s", i, rc, counts, out)
		}
		if strings.Contains(out, "compile cache") {
			t.Fatalf("process %d: a cache line on a clean dir:\n%s", i, out)
		}
		outs = append(outs, maskCounterOut(t, out))
	}
	for i := 1; i < n; i++ {
		if outs[i] != outs[0] {
			t.Fatalf("process %d's output differs from process 0's:\n-- 0 --\n%s\n-- %d --\n%s", i, outs[0], i, outs[i])
		}
	}
	if ne := len(cacheEntries(t, cache)); ne != 1 {
		t.Fatalf("%d entries under %s after %d cold processes, want 1", ne, cache, n)
	}
}

// TestExecCacheDamagedEntry (row 4): every entry of a warm dir damaged (each
// file truncated to half, then in a second row one byte of each flipped),
// exec still passes with the same output as the clean run, says so once
// (one line naming the dir and the error), hashes the module once (the
// in-memory retry of the first compile takes the Module, as the failed
// attempt did) and writes nothing: the damaged
// files are left as they were, since wazero does not delete them.
func TestExecCacheDamagedEntry(t *testing.T) {
	if os.Getenv(counterFileEnv) != "" {
		execCounted()
		return
	}
	if testing.Short() {
		t.Skip("builds a test binary through mangosim env")
	}
	dir := filepath.Join(testWd, httptestDir)
	cache := filepath.Join(t.TempDir(), "cache")
	home := filepath.Join(t.TempDir(), "home")
	env := []string{"MANGOSIM_J=1", "MANGOSIM_CACHE=" + cache, "HOME=" + home, "XDG_CACHE_HOME="}
	rc, cleanOut, clean, _ := goTestCounted(t, dir, env...)
	if rc != 0 || len(clean) != counterFields || clean[3] != "compiles=1" {
		t.Fatalf("clean: exit %d, counters %q\n%s", rc, clean, cleanOut)
	}
	for _, damage := range []struct {
		name string
		do   func(p string) error
	}{
		{"truncated", func(p string) error {
			fi, err := os.Stat(p)
			if err != nil {
				return err
			}
			return os.Truncate(p, fi.Size()/2)
		}},
		{"one byte flipped", func(p string) error {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			b[0] ^= 0xff
			return os.WriteFile(p, b, 0o644)
		}},
	} {
		t.Run(damage.name, func(t *testing.T) {
			before := cacheEntries(t, cache)
			if len(before) == 0 {
				t.Fatal("no entry to damage")
			}
			for p := range before {
				if err := damage.do(p); err != nil {
					t.Fatal(err)
				}
			}
			before = cacheEntries(t, cache)
			rc, out, counts, _ := goTestCounted(t, dir, env...)
			if rc != 0 || len(counts) != counterFields || counts[2] != "rc=0" || counts[3] != "compiles=1" || counts[4] != "one=1" || counts[5] != "hashes=1" {
				t.Fatalf("exit %d, counters %q; want exit 0, Compiles 1 (the in-memory first compile) and hashes 1 (the retry takes the Module)\n%s", rc, counts, out)
			}
			if n := strings.Count(out, "failed on the first compile ("); n != 1 || !strings.Contains(out, "the compile cache "+cache+" ") || !strings.Contains(out, "compiling in memory for this process") {
				t.Fatalf("the fallback line is in the output %d times (want once, naming %s):\n%s", n, cache, out)
			}
			if a, b := maskCounterOut(t, cleanOut), maskCounterOut(t, dropLinesWith(out, "failed on the first compile (")); a != b {
				t.Fatalf("output with a damaged entry differs from the clean run's:\n-- clean --\n%s\n-- damaged --\n%s", a, b)
			}
			if diff := entriesDiff(before, cacheEntries(t, cache)); diff != "" {
				t.Fatalf("the fallback touched the dir:\n%s", diff)
			}
		})
	}
}

// TestExecBadModuleNotHiddenByCache: a test binary that cannot be compiled
// (its code section's function count is off by one) is refused as a runner
// error (exit 2, the compile error after "mangosim exec: ") with the same
// message on a cache dir and with the cache off, and no fallback line: the
// in-memory compile fails too, so the module is bad, not the cache, and the
// first-compile fallback must not hide it behind "compiling in memory" nor
// leave it to the listing run to fail ("listing tests: ..."). The dir gets no
// entry.
func TestExecBadModuleNotHiddenByCache(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a test binary")
	}
	wasmPath := buildTestWasm(t, httptestDir, "-trimpath")
	b, err := os.ReadFile(wasmPath)
	if err != nil {
		t.Fatal(err)
	}
	bad, err := bumpCodeCount(b)
	if err != nil {
		t.Fatal(err)
	}
	badPath := wasmPath + ".bad.wasm"
	if err := os.WriteFile(badPath, bad, 0o755); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(t.TempDir(), "cache")
	var rcs []int
	var stderrs []string
	for _, mcache := range []string{cache, "off"} {
		rc, _, se := runExecStderr(t, httptestDir, badPath, map[string]string{"MANGOSIM_SEEDS": "1:2", "MANGOSIM_CACHE": mcache})
		if rc != 2 {
			t.Fatalf("MANGOSIM_CACHE=%s: exit %d, want 2 (a runner error)\nstderr:\n%s", mcache, rc, se)
		}
		if !strings.HasPrefix(se, "mangosim exec: ") || strings.Contains(se, "compiling in memory") || strings.Contains(se, "listing tests") {
			t.Fatalf("MANGOSIM_CACHE=%s: the compile error is hidden or misreported:\n%s", mcache, se)
		}
		rcs, stderrs = append(rcs, rc), append(stderrs, se)
	}
	if stderrs[0] != stderrs[1] {
		t.Fatalf("the error differs with a cache dir and without:\n-- dir --\n%s\n-- off --\n%s", stderrs[0], stderrs[1])
	}
	if n := len(cacheEntries(t, cache)); n != 0 {
		t.Fatalf("%d entries written for a module that does not compile", n)
	}
}

// TestExecReplayShrinkCacheSameVerdict (row 6; fix round 1, item 3): replay
// and shrink of a recorded exec trace (loadExecRun) and replay of the report
// bundle of a recorded trace (loadExecRunBundle) each compile on the
// MANGOSIM_CACHE dir: on an empty dir each writes exactly one entry, and a
// second run on that warm dir changes nothing (entriesDiff); with the cache
// off each gives the same exit code and output as warm. The shrink's -o path
// is the one thing that may differ.
func TestExecReplayShrinkCacheSameVerdict(t *testing.T) {
	rec := shrinkkeySeed(t)
	type result struct {
		rc  int
		out string
	}
	replay := func(arg string) result {
		var so, se bytes.Buffer
		rc := replayCmd([]string{arg}, &so, &se)
		return result{rc, so.String() + se.String()}
	}
	shrink := func(arg string) result {
		var so, se bytes.Buffer
		plan := filepath.Join(t.TempDir(), "shrunk.json")
		rc := shrinkExecCmd([]string{arg, "-o", plan}, &so, &se)
		return result{rc, strings.ReplaceAll(so.String()+se.String(), plan, "$PLAN")}
	}
	legs := []struct {
		name string
		arg  func(t *testing.T) string // the trace or bundle replayed; made before MANGOSIM_CACHE is set
		do   func(arg string) result
		ok   func(r result) bool
	}{
		{"replay", func(*testing.T) string { return rec.Trace }, replay, func(r result) bool { return true }},
		{"shrink", func(*testing.T) string { return rec.Trace }, shrink, func(r result) bool {
			return r.rc == 0 && strings.Contains(r.out, `keeps "fail" (trace `)
		}},
		{"bundle replay", func(t *testing.T) string { b, _ := rrBundle(t); return b }, replay, func(r result) bool {
			return r.rc == 1 && strings.Contains(r.out, "identical trace")
		}},
	}
	for _, leg := range legs {
		t.Run(leg.name, func(t *testing.T) {
			arg := leg.arg(t)
			cache := filepath.Join(t.TempDir(), "cache")
			t.Setenv("MANGOSIM_CACHE", cache)
			cold := leg.do(arg)
			es := cacheEntries(t, cache)
			if len(es) != 1 {
				t.Fatalf("cold on an empty dir: %d entries, want 1 (the run did not compile on MANGOSIM_CACHE)\n%s", len(es), cold.out)
			}
			forgetCompiler(cache) // the warm run is a new process: its Compiler loads the entry
			warm := leg.do(arg)
			if d := entriesDiff(es, cacheEntries(t, cache)); d != "" {
				t.Fatalf("warm run changed the dir:\n%s", d)
			}
			t.Setenv("MANGOSIM_CACHE", "off")
			off := leg.do(arg)
			for _, r := range []result{cold, warm} {
				if r.rc != off.rc || r.out != off.out {
					t.Fatalf("cache rc %d off rc %d\n-- cache --\n%s\n-- off --\n%s", r.rc, off.rc, r.out, off.out)
				}
			}
			if !leg.ok(off) {
				t.Fatalf("the %s did not succeed: rc %d\n%s", leg.name, off.rc, off.out)
			}
		})
	}
}

// forgetCompiler drops the process's Compiler for dir (compilerFor keeps one
// per dir for the life of the process), so the next run makes a new one that
// reads the dir, as the next process would.
func forgetCompiler(dir string) {
	compilersMu.Lock()
	defer compilersMu.Unlock()
	delete(compilers, dir)
}

// TestExecListDamagedEntry (fix round 1, item 4): exec -test.list makes the
// guest's first compile too (execSteps), so a damaged entry there falls back
// to an in-memory compile with the one line, and the listing is the clean
// one; the first listing on an empty dir wrote that entry.
func TestExecListDamagedEntry(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a test binary")
	}
	wasm := buildTestWasm(t, httptestDir, "-trimpath")
	cache := filepath.Join(t.TempDir(), "cache")
	env := func() map[string]string { return map[string]string{"MANGOSIM_CACHE": cache} }
	rc, clean, se := runExecStderr(t, httptestDir, wasm, env(), "-test.list=.*")
	if rc != 0 || !strings.Contains(clean, "Test") {
		t.Fatalf("clean list: exit %d\n%s\nstderr:\n%s", rc, clean, se)
	}
	es := cacheEntries(t, cache)
	if len(es) != 1 {
		t.Fatalf("the clean list wrote %d entries, want 1 (its first compile)", len(es))
	}
	for p := range es {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		b[0] ^= 0xff // the magic
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	forgetCompiler(cache) // the next exec is a new process: its Compiler reads the dir
	rc, damaged, se := runExecStderr(t, httptestDir, wasm, env(), "-test.list=.*")
	if rc != 0 || damaged != clean {
		t.Fatalf("damaged list: exit %d, want 0 and the clean listing\n-- clean --\n%s\n-- damaged --\n%s\nstderr:\n%s", rc, clean, damaged, se)
	}
	if n := strings.Count(se, "failed on the first compile ("); n != 1 || !strings.Contains(se, "the compile cache "+cache+" ") {
		t.Fatalf("the fallback line is on stderr %d times (want once, naming %s):\n%s", n, cache, se)
	}
}

// TestExecCacheGetenvOnly (fix round 1, item 2(a)): exec resolves the default
// cache dir from the getenv it is given (R8), never from the process
// environment: an in-process exec whose getenv has no MANGOSIM_CACHE, HOME or
// XDG_CACHE_HOME compiles in memory (one line) and leaves the process's user
// cache dir untouched; one whose getenv has HOME writes under that HOME only.
func TestExecCacheGetenvOnly(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a test binary")
	}
	wasm := buildTestWasm(t, httptestDir, "-trimpath")
	procXDG, procHome := filepath.Join(t.TempDir(), "xdg"), filepath.Join(t.TempDir(), "home")
	t.Setenv("XDG_CACHE_HOME", procXDG)
	t.Setenv("HOME", procHome)
	t.Setenv("MANGOSIM_CACHE", "")
	untouched := func(when string) {
		t.Helper()
		for _, d := range []string{filepath.Join(procXDG, "mangosim"), filepath.Join(procHome, ".cache", "mangosim")} {
			if _, err := os.Stat(d); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s: the process's %s exists (%v): exec read the process environment", when, d, err)
			}
		}
	}
	rc, out, se := runExecStderr(t, httptestDir, wasm, map[string]string{}, "-test.list=.*")
	if rc != 0 || !strings.Contains(out, "Test") || strings.Count(se, "no compile cache (") != 1 {
		t.Fatalf("no HOME in getenv: exit %d, want 0, a listing and one no-cache line\n%s\nstderr:\n%s", rc, out, se)
	}
	untouched("no HOME in getenv")
	home := t.TempDir()
	rc, _, se = runExecStderr(t, httptestDir, wasm, map[string]string{"HOME": home}, "-test.list=.*")
	if rc != 0 || se != "" {
		t.Fatalf("HOME in getenv: exit %d, stderr %q; want 0, silent", rc, se)
	}
	if n := len(cacheEntries(t, filepath.Join(home, ".cache", "mangosim", "wazero"))); n != 1 {
		t.Fatalf("HOME in getenv: %d entries under its .cache, want 1", n)
	}
	untouched("HOME in getenv")
}

// TestCompilerForEnv: the Compiler a process gets from MANGOSIM_CACHE: "off"
// and an unresolvable default are in memory (the latter says so once), a dir
// is that dir, trimmed when the Compiler is made; unset is the user cache dir
// of the getenv (never the process's). Never nil. MANGOSIM_CACHE_MAX caps the
// trim; anything but a byte count of 1 or more is an error and no Compiler.
func TestCompilerForEnv(t *testing.T) {
	getenv := func(kv ...string) func(string) string {
		m := map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return func(k string) string { return m[k] }
	}
	t.Setenv("HOME", "/decoy/home")
	t.Setenv("XDG_CACHE_HOME", "/decoy/xdg")
	var se bytes.Buffer
	c, err := compilerForEnv(getenv("MANGOSIM_CACHE", "off"), &se)
	if err != nil || c == nil || c.CacheDir() != "" || se.Len() != 0 {
		t.Fatalf("off: %v, %v, stderr %q; want an in-memory Compiler, silent", c, err, se.String())
	}
	home := t.TempDir()
	c, err = compilerForEnv(getenv("HOME", home), &se)
	if want := filepath.Join(home, ".cache", "mangosim", "wazero"); err != nil || c == nil || c.CacheDir() != want || se.Len() != 0 {
		t.Fatalf("unset: %v, %v, stderr %q; want %s, silent", c, err, se.String(), want)
	}
	dir := filepath.Join(t.TempDir(), "cache")
	c, _ = compilerForEnv(getenv("MANGOSIM_CACHE", dir), &se)
	if c == nil || c.CacheDir() != dir || se.Len() != 0 {
		t.Fatalf("dir: %v, stderr %q; want %s, silent", c, se.String(), dir)
	}
	if _, err := os.Stat(filepath.Join(dir, ".mangosim-trim")); err != nil {
		t.Fatalf("the dir was not trimmed where its Compiler was made: %v", err)
	}
	if again, _ := compilerForEnv(getenv("MANGOSIM_CACHE", dir), &se); again != c {
		t.Fatal("the same dir got a second Compiler")
	}
	// A dir that cannot be opened (its parent is a file): in memory, one line.
	parent := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(parent, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	unopenable := filepath.Join(parent, "cache")
	se.Reset()
	c, _ = compilerForEnv(getenv("MANGOSIM_CACHE", unopenable), &se)
	if c == nil || c.CacheDir() != "" {
		t.Fatalf("unopenable: %v; want an in-memory Compiler", c)
	}
	if n := strings.Count(se.String(), "\n"); n != 1 || !strings.Contains(se.String(), "no compile cache (") || !strings.Contains(se.String(), unopenable) {
		t.Fatalf("unopenable: %d lines on stderr, want one naming the error and %s:\n%s", n, unopenable, se.String())
	}
	// No HOME and no XDG_CACHE_HOME in the getenv (the process has both): the
	// default cannot be resolved: in memory, one line, and not an error.
	se.Reset()
	if c, err = compilerForEnv(getenv(), &se); err != nil || c == nil || c.CacheDir() != "" || strings.Count(se.String(), "\n") != 1 {
		t.Fatalf("no home: %v, %v, stderr %q; want an in-memory Compiler and one line", c, err, se.String())
	}
	// MANGOSIM_CACHE_MAX: the trim where the Compiler is made keeps the newest
	// entries up to the cap (10+10 bytes, cap 15: the older goes); unset keeps
	// host.CacheMaxBytes (both stay).
	for _, tc := range []struct {
		max  string
		kept string
	}{{"15", "new"}, {"20", "new,old"}, {"", "new,old"}} {
		d := t.TempDir()
		sub := filepath.Join(d, "wazero-v1-a-b")
		if err := os.Mkdir(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		for i, n := range []string{"old", "new"} {
			p := filepath.Join(sub, n)
			if err := os.WriteFile(p, make([]byte, 10), 0o644); err != nil {
				t.Fatal(err)
			}
			at := time.Now().Add(time.Duration(i-2) * time.Hour)
			if err := os.Chtimes(p, at, at); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := compilerForEnv(getenv("MANGOSIM_CACHE", d, "MANGOSIM_CACHE_MAX", tc.max), &se); err != nil {
			t.Fatalf("MANGOSIM_CACHE_MAX=%q: %v", tc.max, err)
		}
		var left []string
		fs, _ := os.ReadDir(sub)
		for _, f := range fs {
			left = append(left, f.Name())
		}
		if got := strings.Join(left, ","); got != tc.kept {
			t.Errorf("MANGOSIM_CACHE_MAX=%q: entries left %q, want %q", tc.max, got, tc.kept)
		}
	}
	for _, bad := range []string{"0", "-1", "x", "1.5", " 1", "1 ", "1e3", "0x10", "+", "9223372036854775808"} {
		se.Reset()
		c, err := compilerForEnv(getenv("MANGOSIM_CACHE", dir, "MANGOSIM_CACHE_MAX", bad), &se)
		if err == nil || c != nil || !strings.Contains(err.Error(), "MANGOSIM_CACHE_MAX=") {
			t.Errorf("MANGOSIM_CACHE_MAX=%q: %v, %v; want an error naming it and no Compiler", bad, c, err)
		}
	}
}

// TestExecHostConfigNeedsCompiler: execHostConfig, and the two builders that
// feed it (execPlan.hostConfig, execRun.hostConfig), panic with errNoCompiler
// on a nil Compiler, before any counter moves: a nil would be the process
// default, compiling in memory without a word.
func TestExecHostConfigNeedsCompiler(t *testing.T) {
	before := execFastConfigs.Load() + execSlowConfigs.Load()
	calls := map[string]func(){
		"execHostConfig": func() {
			execHostConfig(context.Background(), nil, false, execHostSpec{}, 1, nil, "", nil, nil, nil, nil)
		},
		"execPlan.hostConfig": func() {
			_ = (&execPlan{o: &execOpts{}}).hostConfig(context.Background(), host.CrashSeeded, 1, nil, nil, nil)
		},
		"execRun.hostConfig": func() {
			_ = (&execRun{}).hostConfig(context.Background(), host.CrashSeeded, nil, nil, nil)
		},
	}
	for name, call := range calls {
		got := func() (v any) {
			defer func() { v = recover() }()
			call()
			return nil
		}()
		if got != any(errNoCompiler) {
			t.Errorf("%s with no Compiler: recovered %v, want errNoCompiler", name, got)
		}
	}
	if after := execFastConfigs.Load() + execSlowConfigs.Load(); after != before {
		t.Fatalf("a refused config was counted: %d -> %d", before, after)
	}
}

// runExecStderr is runExec returning stderr too (the cache lines are the
// subject here) and no report.
func runExecStderr(t *testing.T, dir, wasm string, env map[string]string, args ...string) (int, string, string) {
	t.Helper()
	if env["MANGOSIM_OUT"] == "" {
		env["MANGOSIM_OUT"] = t.TempDir()
	}
	t.Chdir(filepath.Join(testWd, dir))
	var so, se bytes.Buffer
	rc := execMain(append([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s"}, args...), func(k string) string { return env[k] }, &so, &se)
	return rc, so.String(), se.String()
}

// bumpCodeCount returns wasm with its code section's function count changed
// by one in place (a ULEB of the same length), a module no engine compiles:
// the count and the function section disagree, or a body runs past the end.
func bumpCodeCount(wasm []byte) ([]byte, error) {
	uleb := func(p *int) (uint64, error) {
		var v uint64
		for s := uint(0); *p < len(wasm); s += 7 {
			c := wasm[*p]
			*p++
			v |= uint64(c&0x7f) << s
			if c < 0x80 {
				return v, nil
			}
		}
		return 0, errors.New("a ULEB runs past the end")
	}
	for p := 8; p < len(wasm); {
		id := wasm[p]
		p++
		n, err := uleb(&p)
		if err != nil {
			return nil, err
		}
		if id == 10 {
			start := p
			count, err := uleb(&p)
			if err != nil {
				return nil, err
			}
			l := p - start
			new := count + 1
			if new >= 1<<(7*l) {
				new = count - 1
			}
			for i := 0; i < l; i++ {
				b := byte(new & 0x7f)
				new >>= 7
				if i < l-1 {
					b |= 0x80
				}
				wasm[start+i] = b
			}
			return wasm, nil
		}
		p += int(n)
	}
	return nil, errors.New("no code section")
}

// dropLinesWith is s without the lines that contain sub: the damaged-entry
// rows compare the output with the clean run's apart from the one fallback
// line they assert separately.
func dropLinesWith(s, sub string) string {
	var keep []string
	for _, l := range strings.SplitAfter(s, "\n") {
		if !strings.Contains(l, sub) {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, "")
}
