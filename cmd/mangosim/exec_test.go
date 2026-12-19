package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"go.escoza.com/mangosim/shard"
)

// buildWasmFile builds dir's test binary for wasip1 into out (go test -c
// keeps the name section, so runs are fast). Extra go flags (for example
// -trimpath -buildvcs=false, the way the pre-flip fixtures' guests were
// built) come after "test -c" and before -o. The error carries the go
// command's output, so the caller's Fatal prints what went wrong.
func buildWasmFile(dir, out string, goflags ...string) error {
	args := append([]string{"test", "-c"}, goflags...)
	args = append(args, "-o", out, ".")
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go test -c in %s: %v\n%s", dir, err, b)
	}
	return nil
}

// fixtureWasmDir is one temp dir holding the fixture binaries' shared
// masters, removed by TestMain after the last test, like raftWasmDir. The
// files in it are read-only for callers: fixtureWasm gives every caller its
// own copy in its own temp dir, the file shape buildTestWasm always
// returned, so a caller that mutates or keeps its wasm still works on its
// own file.
var (
	fixtureWasmDirOnce sync.Once
	fixtureWasmDirPath string
)

func fixtureWasmDir() string {
	fixtureWasmDirOnce.Do(func() {
		d, err := os.MkdirTemp("", "mangosim-fixture-wasm-")
		if err != nil {
			panic(err)
		}
		fixtureWasmDirPath = d
	})
	return fixtureWasmDirPath
}

// fixtureWasmMemo holds one build per key per test process, the shape
// raftBuildMemo gives the raft guest: several tests build the same fixture
// (the boundary fixture alone is built four times in exec_native_test), and
// a wasip1 build is the most expensive step an exec test takes that a build
// may share. The mutex is held while the first caller builds; a caller whose
// build fails leaves no entry, so every later caller builds — and fails —
// on its own, the shape keepRaftGuest documents.
var fixtureWasmMemo = struct {
	sync.Mutex
	master map[string]string // key → the built wasm's path under fixtureWasmDir()
}{master: map[string]string{}}

// fixtureWasm builds a wasm once per key per test process, with build, and
// copies it to a fresh file in t's temp dir, the path every caller gets.
// key must cover everything the bytes depend on: the fixture dir (as an
// abs path, so two spellings of one dir are one build), the go flags, the
// build env (fixtureEnvSum), and, for the overlay builds, the stdoverlay
// sets (their bytes are a function of the sets: stdoverlay pins the sources
// it patches per Go version, H3). What no key can cover is the fixture's
// own sources: the tests treat the testdata/ fixtures as read-only inputs,
// so within one process one key is one content. TestMain checks only
// go.mod and go.sum, not testdata/.
func fixtureWasm(t *testing.T, key string, build func(out string) error) string {
	t.Helper()
	fixtureWasmMemo.Lock()
	master := fixtureWasmMemo.master[key]
	if master == "" {
		out := filepath.Join(fixtureWasmDir(), fmt.Sprintf("fixture-%x.wasm", sha256.Sum256([]byte(key))))
		if err := build(out); err != nil {
			fixtureWasmMemo.Unlock()
			t.Fatal(err)
		}
		fixtureWasmMemo.master[key] = out
		master = out
	}
	fixtureWasmMemo.Unlock()
	b, err := os.ReadFile(master)
	if err != nil {
		t.Fatal(err)
	}
	wasm := filepath.Join(t.TempDir(), "pkg.test.wasm")
	if err := os.WriteFile(wasm, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return wasm
}

// fixtureEnvSum fingerprints the build env a shared fixture's go invocation
// sees, the way raftBuildKeyOf hashes its build env: the process env sorted,
// with extra appended after it (buildWasmFile's GOOS/GOARCH, or an overlay
// build's own env, so they win), sha256'd. Every fixtureWasm key carries one,
// so a build under a changed env (t.Setenv, a future caller's GOFLAGS) is a
// different build.
func fixtureEnvSum(extra ...string) string {
	env := append(os.Environ(), extra...)
	slices.Sort(env)
	h := sha256.New()
	for _, e := range env {
		fmt.Fprintln(h, e)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// buildTestWasm builds dir's test binary for wasip1 into its own temp dir.
// The build is memoized per (abs dir, go flags, build env) for the whole
// test process (fixtureWasm): callers spell the same dir two ways (relative
// into the package, testWd-joined), and filepath.Abs makes those one build.
// A build runs no guest, so sharing it cannot move a run (R27 is about
// t.Parallel and the execRuns counter).
func buildTestWasm(t *testing.T, dir string, goflags ...string) string {
	t.Helper()
	abs, err := filepath.Abs(dir)
	if err != nil {
		t.Fatalf("abs path of %s: %v", dir, err)
	}
	key := "test\x00" + abs + "\x00" + strings.Join(goflags, "\x00") + "\x00" + fixtureEnvSum("GOOS=wasip1", "GOARCH=wasm")
	return fixtureWasm(t, key, func(out string) error {
		return buildWasmFile(dir, out, goflags...)
	})
}

// TestFixtureWasmMemoSharesOneBuild: the second caller of one key gets the
// first build's bytes and the builder ran once — the mutant kill for a memo
// that never caches (every caller would rebuild and the count would move).
// It runs no go build: the builder here is a stub that stamps its call count
// into the bytes, so the same check holds under -short. The third call pins
// the copy-per-caller contract: a caller that writes its wasm must not
// corrupt another caller's.
func TestFixtureWasmMemoSharesOneBuild(t *testing.T) {
	builds := 0
	key := "memo-test\x00" + t.Name()
	// The memo is process state and the counter is this call's (R23): under
	// -count=2 or -shuffle on the key is already cached from the previous
	// iteration, so drop it first. This test is the key's only user.
	fixtureWasmMemo.Lock()
	delete(fixtureWasmMemo.master, key)
	fixtureWasmMemo.Unlock()
	mk := func() string {
		return fixtureWasm(t, key, func(out string) error {
			builds++
			return os.WriteFile(out, []byte(fmt.Sprintf("wasm %d", builds)), 0o644)
		})
	}
	p1, p2, p3 := mk(), mk(), mk()
	if builds != 1 {
		t.Fatalf("the builder ran %d times for one key, want 1: the memo does not cache", builds)
	}
	b1, err := os.ReadFile(p1)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := os.ReadFile(p2)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b1, b2) || string(b1) != mustRead(t, p3) {
		t.Fatalf("the calls' wasms differ (%q, %q): a memo hit did not return the first build's bytes", b1, b2)
	}
	if p1 == p2 || p2 == p3 {
		t.Fatal("two calls share one file: a caller that writes its wasm would corrupt the other")
	}
}

// buildTestWasms builds every dir's test binary for wasip1, concurrently,
// and returns the paths in dirs' order. The builds are independent go
// invocations, each into its own subdirectory of one temp dir, so running
// them together only shares the go build cache (R27 is about t.Parallel and
// the execRuns counter: a build runs no guest). A failure fails in t's
// goroutine, in dirs' order, with buildTestWasm's message.
func buildTestWasms(t *testing.T, dirs ...string) []string {
	t.Helper()
	out := make([]string, len(dirs))
	errs := make([]error, len(dirs))
	tmp := t.TempDir()
	var wg sync.WaitGroup
	for i, dir := range dirs {
		wg.Add(1)
		go func(i int, dir string) {
			defer wg.Done()
			wasm := filepath.Join(tmp, strconv.Itoa(i), "pkg.test.wasm")
			if err := buildWasmFile(dir, wasm); err == nil {
				out[i] = wasm
			} else {
				errs[i] = err
			}
		}(i, dir)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatalf("%v", err)
		}
	}
	return out
}

// runExec runs mangosim exec in dir (as go test -exec does) with env as its
// whole environment, and returns the exit code, stdout and the report. dir
// is relative to testWd, or absolute (a fixture written into a temp
// directory).
func runExec(t *testing.T, dir, wasm string, env map[string]string, args ...string) (int, string, *execReport) {
	t.Helper()
	if env == nil {
		env = map[string]string{}
	}
	if env["MANGOSIM_OUT"] == "" {
		env["MANGOSIM_OUT"] = t.TempDir()
	}
	// The in-process exec run would otherwise compile its guest in memory on
	// every call: TestMain hands this process a compile cache of its own, so
	// pass it on (TestExecCacheGetenvOnly pins that exec reads no process
	// env var on its own, which is why the value goes through the map). A
	// caller that sets MANGOSIM_CACHE itself — the cache tests, or "off" —
	// keeps its own value.
	if env["MANGOSIM_CACHE"] == "" {
		env["MANGOSIM_CACHE"] = os.Getenv("MANGOSIM_CACHE")
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(testWd, dir)
	}
	t.Chdir(dir)
	var so, se bytes.Buffer
	rc := execMain(append([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s"}, args...), func(k string) string { return env[k] }, &so, &se)
	if se.Len() > 0 {
		t.Logf("stderr: %s", se.String())
	}
	var rep execReport
	if b, err := os.ReadFile(filepath.Join(execPkgOut(t, env["MANGOSIM_OUT"], dir), "report.json")); err == nil {
		if err := json.Unmarshal(b, &rep); err != nil {
			t.Fatal(err)
		}
	}
	return rc, so.String(), &rep
}

// execPkgOut is where mangosim exec run in dir (absolute, or relative to testWd)
// with MANGOSIM_OUT=out writes its report and traces (execOutDir).
func execPkgOut(t *testing.T, out, dir string) string {
	t.Helper()
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(testWd, dir)
	}
	modRoot, pkg, _ := execPackage(dir)
	d, err := execOutDir(out, modRoot, dir, pkg, false)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// testWd is the package directory the tests started in (runExec changes
// the working directory per test).
var testWd, _ = os.Getwd()

const classifyDir = "testdata/exec/classify"

// TestExecOutDirInsideNamesDefault: the refusal of a MANGOSIM_OUT inside the
// package directory names a directory that would be accepted, the module
// root's mangosim-out/exec, and that path passes the same check from every
// package directory of the module, the root package's included (a mangosim-out
// directory is not copied onto the disk, snapshotSkips, and from a subpackage
// the path leaves the package directory).
func TestExecOutDirInsideNamesDefault(t *testing.T) {
	modRoot := t.TempDir()
	pkg := filepath.Join(modRoot, "sub") // a subpackage: MANGOSIM_OUT below it is refused
	if err := os.Mkdir(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		dir  string // the package directory execOutDir is asked about
	}{
		{"a subpackage", pkg},
		{"the module root's own package", modRoot},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := execOutDir(filepath.Join(c.dir, "out"), modRoot, c.dir, "x", false)
			want := "; MANGOSIM_OUT=" + filepath.Join(modRoot, "mangosim-out", "exec") + ", the default, would do"
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("execOutDir inside %s: %v; want the refusal to name the default (%s)", c.dir, err, want)
			}
			if _, err := execOutDir(filepath.Join(modRoot, "mangosim-out", "exec"), modRoot, c.dir, "x", false); err != nil {
				t.Errorf("the named default is refused too: %v", err)
			}
		})
	}
	// The relative-path refusal keeps its own advice (an absolute path), and
	// no default is named there: the input is not inside anything.
	_, err := execOutDir("relative", modRoot, pkg, "x", false)
	if err == nil || strings.Contains(err.Error(), ", the default, would do") || !strings.Contains(err.Error(), "use an absolute path") {
		t.Fatalf("relative MANGOSIM_OUT: %v; want the absolute-path advice and no default named", err)
	}
}

// TestExecClassify (spec 14 AC 5): one test per class, and the report
// matches the golden file modulo hashes and durations.
func TestExecClassify(t *testing.T) {
	wasm := buildTestWasm(t, classifyDir)
	golden := filepath.Join(testWd, "testdata/exec/classify.golden")
	rc, out, rep := runExec(t, classifyDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:2", "MANGOSIM_TIMEOUT": "3s", "MANGOSIM_J": "4"})
	if rc != 1 || len(rep.Tests) == 0 {
		// Stop here: the report below is empty and rep.Tests[0] would panic.
		t.Fatalf("exit %d, %d tests in the report, want exit 1 (failures and a timeout) and tests\n%s", rc, len(rep.Tests), out)
	}
	if !strings.HasSuffix(strings.TrimSpace(out), "FAIL") {
		t.Errorf("last stdout line is not FAIL:\n%s", out)
	}
	var b strings.Builder
	for _, tt := range rep.Tests {
		fmt.Fprintf(&b, "%s %s", tt.Name, tt.Rollup)
		for _, s := range tt.Seeds {
			fmt.Fprintf(&b, " %d=%s", s.Seed, s.Class)
			if s.Class != clsPass && s.Class != clsTimeout && (s.Trace == "" || s.Replay == "" || s.TraceSHA256 == "") {
				t.Errorf("%s seed %d (%s): no trace or replay command recorded", tt.Name, s.Seed, s.Class)
			}
		}
		fmt.Fprintf(&b, " | %s\n", tt.Reason)
	}
	got := b.String()
	if os.Getenv("MANGOSIM_UPDATE_GOLDEN") == "1" {
		os.WriteFile(golden, []byte(got), 0o644)
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("report differs from %s:\n got:\n%s\nwant:\n%s", golden, got, want)
	}
	if len(rep.Tests[0].Seeds) == 0 {
		t.Fatalf("test %s has no seeds in the report", rep.Tests[0].Name)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(rep.Tests[0].Seeds[0].Trace), "..", "..", "report.md")); err != nil && rep.Tests[0].Seeds[0].Trace != "" {
		t.Error(err)
	}
}

// TestExecExitCodes: nothing but stable-pass exits 0 (unsupported and
// inconclusive are exit 3 unless excused by their env var).
func TestExecExitCodes(t *testing.T) {
	o := &execOpts{}
	for _, c := range []struct {
		counts map[string]int
		o      execOpts
		want   int
	}{
		{map[string]int{rollStablePass: 3, rollUnsupported: 1}, *o, 3},
		{map[string]int{rollStablePass: 3, rollUnsupported: 1}, execOpts{excused: exc(rollUnsupported)}, 0},
		{map[string]int{rollUnsupported: 1, rollStableFail: 1}, execOpts{excused: exc(rollUnsupported)}, 1},
		{map[string]int{rollUnsupported: 1, rollInconclusive: 1}, execOpts{excused: exc(rollUnsupported)}, 3},
		{map[string]int{rollUnsupported: 1, rollInconclusive: 1}, execOpts{excused: exc(rollInconclusive)}, 3},
		{map[string]int{rollUnsupported: 1, rollInconclusive: 1}, execOpts{excused: exc(rollInconclusive, rollUnsupported)}, 0},
		{map[string]int{rollStablePass: 3, rollStableFail: 1}, *o, 1},
		{map[string]int{rollStablePass: 3, rollTimeout: 1}, *o, 1},
		{map[string]int{rollFaultFail: 1}, *o, 1},
		{map[string]int{rollFlaky: 1}, *o, 1},
		{map[string]int{rollFlaky: 1}, execOpts{excused: exc(rollFlaky)}, 0},
		{map[string]int{rollInconclusive: 1}, *o, 3},
		{map[string]int{rollInconclusive: 1, rollTimeout: 1}, execOpts{excused: exc(rollInconclusive)}, 1},
		{map[string]int{rollInconclusive: 1}, execOpts{excused: exc(rollInconclusive)}, 0},
	} {
		if got := exitOf(c.counts, &c.o); got != c.want {
			t.Errorf("exitOf(%v, %+v) = %d, want %d", c.counts, c.o, got, c.want)
		}
	}
}

const flakyDir = "../../examples/flaky"

// flakyTests is the flaky demo fixture's whole test set. Every full run's
// report must name exactly these tests, no more and no fewer, so a test
// dropped from (or added to, or renamed in) the fixture fails by name, as
// the old 30-record literal did by count.
var flakyTests = []string{"TestFetch", "TestFetchFixed", "TestAnswer"}

// flakySeed is the named failing seed of the flaky demo in MANGOSIM_SEEDS=1:100.
const flakySeed = 91

// TestFlakyDemo (spec 14 AC 3): under seeds 1:100 TestFetch is flaky, the
// named seed fails, and its replay gives the same trace hash.
func TestFlakyDemo(t *testing.T) {
	wasm := buildTestWasm(t, flakyDir)
	rc, out, rep := runExec(t, flakyDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:100", "MANGOSIM_J": "4"})
	if rc != 1 {
		t.Errorf("exit %d, want 1 (flaky)\n%s", rc, out)
	}
	var fetch *execTest
	for i := range rep.Tests {
		if rep.Tests[i].Name == "TestFetch" {
			fetch = &rep.Tests[i]
		}
	}
	if fetch == nil || fetch.Rollup != rollFlaky {
		t.Fatalf("TestFetch not flaky: %+v\n%s", fetch, out)
	}
	if len(fetch.Failing) == 0 || fetch.Failing[0] != flakySeed {
		t.Fatalf("failing seeds %v, want the first to be %d", fetch.Failing, flakySeed)
	}
	if !strings.Contains(out, "replay: mangosim replay ") {
		t.Errorf("no replay command printed:\n%s", out)
	}
	rec := fetch.Seeds[flakySeed-1]
	var so, se bytes.Buffer
	if rc, _ := replayFile(rec.Trace, "", "", &so, &se); rc != 1 || !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
		t.Fatalf("replay: exit %d, want 1 with an identical trace\n%s%s", rc, so.String(), se.String())
	}
	// Run again with MANGOSIM_FLAKY_OK: same verdicts, exit 0.
	rc2, _, rep2 := runExec(t, flakyDir, wasm, map[string]string{"MANGOSIM_SEEDS": fmt.Sprintf("%d:%d", flakySeed-1, flakySeed), "MANGOSIM_FLAKY_OK": "1"})
	if rc2 != 0 {
		t.Errorf("MANGOSIM_FLAKY_OK=1: exit %d, want 0", rc2)
	}
	for _, tt := range rep2.Tests {
		if tt.Name == "TestFetch" && (tt.Rollup != rollFlaky || tt.Seeds[1].TraceSHA256 != rec.TraceSHA256) {
			t.Errorf("seed %d in a second run: %+v, want flaky with hash %s", flakySeed, tt, rec.TraceSHA256)
		}
	}
}

// TestExecDeterminism (spec 14 AC 2): the same (test binary, test, seed)
// gives the same trace hash in separate processes (a built mangosim run twice
// by the go command).
func TestExecDeterminism(t *testing.T) {
	if testing.Short() {
		t.Skip("builds mangosim and runs go test -exec twice")
	}
	// The seed range is an input, parsed with the parser exec itself uses
	// (shard.ParseSeedRange), so every count below moves with it.
	const seeds = "85:94"
	sr, err := shard.ParseSeedRange(seeds)
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "mangosim")
	if b, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, b)
	}
	// hashes runs the fixture once and returns class + trace hash per
	// (test, seed) record, and the number of tests the report lists. Every
	// listed test must have run exactly the seeds of sr, each once.
	hashes := func(run int) (map[string]string, int) {
		out := filepath.Join(t.TempDir(), fmt.Sprint("out", run))
		cmd := exec.Command("go", "test", "-count=1", "-exec", bin+" exec", ".")
		cmd.Dir = flakyDir
		cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "MANGOSIM_SEEDS="+seeds, "MANGOSIM_OUT="+out, "MANGOSIM_FLAKY_OK=1")
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go test -exec: %v\n%s", err, b)
		}
		var rep execReport
		rb, err := os.ReadFile(filepath.Join(execPkgOut(t, out, flakyDir), "report.json"))
		if err != nil {
			t.Fatal(err)
		}
		json.Unmarshal(rb, &rep)
		// The fixture's test set is pinned: the report must name exactly
		// flakyTests, no more and no fewer, so a test dropped from the
		// fixture (or added to it) fails by name, not only by count.
		names := map[string]bool{}
		for _, tt := range rep.Tests {
			names[tt.Name] = true
		}
		if len(names) != len(flakyTests) {
			t.Fatalf("report lists %d tests (%v), want exactly %v", len(names), slices.Sorted(maps.Keys(names)), flakyTests)
		}
		for _, n := range flakyTests {
			if !names[n] {
				t.Fatalf("report does not list %s (has %v), want exactly %v", n, slices.Sorted(maps.Keys(names)), flakyTests)
			}
		}
		m := map[string]string{}
		for _, tt := range rep.Tests {
			seen := map[uint64]int{}
			for _, s := range tt.Seeds {
				if s.TraceSHA256 == "" {
					t.Fatalf("%s seed %d: no trace hash", tt.Name, s.Seed)
				}
				seen[s.Seed]++
				m[fmt.Sprintf("%s/%d", tt.Name, s.Seed)] = s.Class + " " + s.TraceSHA256
			}
			if len(seen) != sr.Count() {
				t.Fatalf("%s: %d distinct seeds, want %d (%s)", tt.Name, len(seen), sr.Count(), seeds)
			}
			for s := sr.First; s <= sr.Last; s++ {
				if seen[s] != 1 {
					t.Fatalf("%s: seed %d ran %d times, want exactly once (%s)", tt.Name, s, seen[s], seeds)
				}
			}
		}
		return m, len(rep.Tests)
	}
	a, tests := hashes(1)
	b, tests2 := hashes(2)
	if tests2 != tests {
		t.Fatalf("run 2 lists %d tests, run 1 lists %d", tests2, tests)
	}
	// No hand count: the fixture's test set is the pinned flakyTests list
	// (checked against each run's report above) and sr.Count() is the parsed
	// range, so this total is len(flakyTests) x seeds and follows both when
	// the pinned list grows and when the range moves.
	if want := len(flakyTests) * sr.Count(); len(a) != want {
		t.Fatalf("%d (test, seed) records, want %d (%d tests x %s)", len(a), want, len(flakyTests), seeds)
	}
	// diff lists the records the two runs disagree on, both ways: the same
	// set of (test, seed) records, with the same class and trace hash.
	diff := func(x, y map[string]string) (d []string) {
		for k, v := range x {
			if vy, ok := y[k]; !ok {
				d = append(d, fmt.Sprintf("%s: only in one run (%q)", k, v))
			} else if vy != v {
				d = append(d, fmt.Sprintf("%s: %q vs %q", k, v, vy))
			}
		}
		for k, v := range y {
			if _, ok := x[k]; !ok {
				d = append(d, fmt.Sprintf("%s: only in one run (%q)", k, v))
			}
		}
		return d
	}
	key := fmt.Sprintf("TestFetch/%d", flakySeed)
	if !strings.HasPrefix(a[key], "fail ") {
		t.Errorf("TestFetch/%d: %s, want fail", flakySeed, a[key])
	}
	// One comparison site for the recorded runs and every self-check probe
	// alike: on the recorded runs it must report none, and each probe below
	// must report exactly one difference naming its probed record, so an
	// always-equal or run-1-with-run-1 comparison, one that only walks run 1,
	// and one blind to a record only run 2 holds all fail.
	compare := func(x, y map[string]string, wantDiffs int, wantKey string) {
		t.Helper()
		d := diff(x, y)
		switch {
		case wantDiffs == 0 && len(d) > 0:
			t.Errorf("the two runs disagree on %d records:\n%s", len(d), strings.Join(d, "\n"))
		case wantDiffs == 1 && (len(d) != 1 || !strings.Contains(d[0], wantKey)):
			t.Fatalf("self-check: %d differences for the probed record %s, want 1 naming it: %v", len(d), wantKey, d)
		}
	}
	compare(a, b, 0, "")
	// Each probe mutates a copy of run 2's records, never the recorded data:
	// a changed value on a record both runs hold, a record run 2 lost, and a
	// record only run 2 holds — pinning both diff loops and the value branch.
	mut2 := func(f func(map[string]string)) map[string]string {
		c := make(map[string]string, len(b))
		for k, v := range b {
			c[k] = v
		}
		f(c)
		return c
	}
	compare(a, mut2(func(m map[string]string) { m[key] += " (mutated)" }), 1, key)
	compare(a, mut2(func(m map[string]string) { delete(m, key) }), 1, key)
	const extra = "TestExtra/85" // no fixture test can ever produce this name
	compare(a, mut2(func(m map[string]string) { m[extra] = "pass (extra)" }), 1, extra)
}

// TestExecJSON (spec 14 AC 6): go test -json -exec 'mangosim exec' gives valid
// test2json events, with the flaky test reported as a package failure.
func TestExecJSON(t *testing.T) {
	if testing.Short() || runtime.GOOS == "windows" {
		t.Skip("builds mangosim")
	}
	bin := filepath.Join(t.TempDir(), "mangosim")
	if b, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, b)
	}
	cmd := exec.Command("go", "test", "-json", "-count=1", "-exec", bin+" exec", ".")
	cmd.Dir = flakyDir
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", fmt.Sprintf("MANGOSIM_SEEDS=%d:%d", flakySeed, flakySeed), "MANGOSIM_OUT="+t.TempDir())
	b, _ := cmd.Output()
	actions := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		var ev struct{ Action, Test, Output string }
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			t.Fatalf("not a test2json event: %q: %v", sc.Text(), err)
		}
		if ev.Action == "pass" || ev.Action == "fail" || ev.Action == "skip" {
			actions[ev.Test] = ev.Action
		}
	}
	if actions["TestFetch"] != "fail" || actions["TestAnswer"] != "pass" || actions[""] != "fail" {
		t.Errorf("test2json verdicts %v, want TestFetch fail, TestAnswer pass, package fail\n%s", actions, b)
	}
}

const tzDir = "testdata/exec/tz"

// TestExecZoneinfo: the guest gets the host's time zone database
// ($GOROOT/lib/time/zoneinfo.zip, or $ZONEINFO) mounted at its
// $GOROOT/lib/time/zoneinfo.zip rather than through a ZONEINFO environment
// variable (only a -trimpath binary's guest gets that one, TestExecGuestEnv),
// time.LoadLocation works, the database's sha256 is in the report and the
// trace header, the trace replays identically, and with no database it fails
// as before.
func TestExecZoneinfo(t *testing.T) {
	wasm := buildTestWasm(t, tzDir)
	out, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	goroot := strings.TrimSpace(string(out))
	zip := filepath.Join(goroot, "lib", "time", "zoneinfo.zip")
	if !regularFile(zip) {
		t.Skipf("no %s", zip)
	}
	zb, err := os.ReadFile(zip)
	if err != nil {
		t.Fatal(err)
	}
	zsum := sha256.Sum256(zb)
	zsha := hex.EncodeToString(zsum[:])
	// An explicit $ZONEINFO is the source of the mounted bytes.
	alt := filepath.Join(t.TempDir(), "alt.zip")
	if err := os.WriteFile(alt, zb, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		env  map[string]string
	}{
		{"goroot", map[string]string{"GOROOT": goroot}},
		{"go-env", map[string]string{}}, // no GOROOT: mangosim exec asks go env
		{"zoneinfo", map[string]string{"GOROOT": goroot, "ZONEINFO": alt}},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.env["MANGOSIM_SEEDS"] = "1:2"
			rc, so, rep := runExec(t, tzDir, wasm, c.env)
			if rc != 1 || len(rep.Tests) != 2 {
				t.Fatalf("exit %d, %d tests, want 1 and 2\n%s", rc, len(rep.Tests), so)
			}
			if r := rep.Tests[0]; r.Name != "TestZone" || r.Rollup != rollStablePass {
				t.Errorf("%s %s (%s), want TestZone stable-pass\n%s", r.Name, r.Rollup, r.Reason, so)
			}
			r := rep.Tests[1]
			if r.Name != "TestZoneThenFail" || r.Rollup != rollStableFail || !strings.Contains(so, "loaded CET") {
				t.Fatalf("%s %s (%s), want TestZoneThenFail stable-fail after loading CET\n%s", r.Name, r.Rollup, r.Reason, so)
			}
			if rep.ZoneinfoSHA != zsha {
				t.Errorf("report zoneinfo_sha256 %q, want %s", rep.ZoneinfoSHA, zsha)
			}
			tb, err := os.ReadFile(r.Seeds[0].Trace)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(tb), zsha) {
				t.Errorf("trace header does not name the zoneinfo sha256 %s", zsha)
			}
			var ro, re bytes.Buffer
			if rc, _ := replayFile(r.Seeds[0].Trace, "", "", &ro, &re); rc != 1 {
				t.Errorf("replay exit %d, want 1 (identical trace, failure reproduced)\n%s%s", rc, ro.String(), re.String())
			}
		})
	}
	t.Run("none", func(t *testing.T) {
		rc, so, rep := runExec(t, tzDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "GOROOT": t.TempDir()})
		if rc != 1 || len(rep.Tests) != 2 || rep.Tests[0].Rollup != rollStableFail || !strings.Contains(so, "unknown time zone America/New_York") {
			t.Errorf("exit %d, want 1 with TestZone failing on unknown time zone\n%s", rc, so)
		}
	})
}

// TestExecZoneinfoShrink: mangosim shrink -exec accepts a trace recorded with
// the zoneinfo mount (its header carries the zoneinfo source, guest path and
// sha256), mounts the database again, and the run still fails on the zone
// test's own assertion. The printed replay line names the database the mount
// matched (ZONEINFO=<path>) in every environment, the one that picks the
// recorded database too, since the pasting shell's is unknown to shrink. A
// run that mounted none is TestExecZoneinfoShrinkNone's
// (exec_replayline_zoneinfo_test.go).
func TestExecZoneinfoShrink(t *testing.T) {
	wasm := buildTestWasm(t, tzDir)
	out, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	goroot := strings.TrimSpace(string(out))
	zip := filepath.Join(goroot, "lib", "time", "zoneinfo.zip")
	if !regularFile(zip) {
		t.Skipf("no %s", zip)
	}
	rc, so, rep := runExec(t, tzDir, wasm, map[string]string{"GOROOT": goroot, "MANGOSIM_SEEDS": "1:1", "MANGOSIM_FAULTS": "disk"}, "-test.run=^TestZoneThenFail$")
	tt := testByName(rep, "TestZoneThenFail")
	if rc != 1 || tt == nil || len(tt.Seeds) != 1 || rep.ZoneinfoSHA == "" {
		t.Fatalf("exit %d, no single TestZoneThenFail record or no zoneinfo sha\n%s", rc, so)
	}
	trace := tt.Seeds[0].Trace
	tb, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(tb), rep.ZoneinfoSHA) || !strings.Contains(string(tb), "zoneinfo_guest") {
		t.Fatalf("trace header does not name the zoneinfo mount (sha256 %s)", rep.ZoneinfoSHA)
	}
	shrink := func(t *testing.T) string {
		t.Helper()
		var sout, serr bytes.Buffer
		if rc := shrinkCmd([]string{"-exec", trace, "-o", filepath.Join(t.TempDir(), "shrunk.json"), "-budget", "10", "-q"}, &sout, &serr); rc != 0 {
			t.Fatalf("mangosim shrink -exec on a zoneinfo trace: rc %d\n%s%s", rc, sout.String(), serr.String())
		}
		return sout.String()
	}
	// The environment resolves the database the trace recorded: the line
	// names it all the same, the pasting shell may pick another.
	t.Setenv("GOROOT", goroot)
	t.Setenv("ZONEINFO", "")
	if out := shrink(t); !strings.Contains(out, "replay: cd ") || !strings.Contains(out, " ZONEINFO="+shellQuote(zip)+" mangosim exec") {
		t.Errorf("replay line does not name the zoneinfo %s though the current database is the recorded one:\n%s", zip, out)
	}
	// A $ZONEINFO with other bytes: the mount still matches the recorded
	// database, so the line names it, or the pasted command mounts the other
	// one and the trace does not reproduce.
	zb, err := os.ReadFile(zip)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "other-zoneinfo.zip")
	if err := os.WriteFile(other, append(zb, 0), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZONEINFO", other)
	if out := shrink(t); !strings.Contains(out, " ZONEINFO="+shellQuote(zip)+" mangosim exec") {
		t.Errorf("replay line does not name the matched zoneinfo %s:\n%s", zip, out)
	}
	// A relative $ZONEINFO: execZoneinfo resolves it against shrink's working
	// directory, so the mount matches the recorded database, but the printed
	// line's cd is the package directory, where the same relative path points
	// somewhere else (or nowhere): the line must name the absolute path.
	t.Chdir(t.TempDir())
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(wd, zip)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.IsAbs(rel) {
		t.Skipf("no relative path from %s to %s", wd, zip)
	}
	t.Setenv("ZONEINFO", rel)
	if out := shrink(t); !strings.Contains(out, " ZONEINFO="+shellQuote(zip)+" mangosim exec") {
		t.Errorf("replay line does not name the absolute zoneinfo %s for the relative $ZONEINFO %s:\n%s", zip, rel, out)
	}
	// The trace by a relative path, with a copy of the recorded database under
	// the bundle's name next to it (execZoneBeside's candidate, tried first):
	// the mount matches it, and the line names it by its absolute path, as
	// docs/exec.md promises; a relative one would name another file (or none)
	// after the line's cd. -budget 2 is the smallest shrink that reaches the
	// line (TestExecZoneinfoShrinkNone).
	t.Run("trace by a relative path, a copy of the database beside it", func(t *testing.T) {
		rel, err := filepath.Rel(wd, trace)
		if err != nil || filepath.IsAbs(rel) {
			t.Skipf("no relative path from %s to %s (%v)", wd, trace, err)
		}
		beside := filepath.Join(filepath.Dir(trace), bundleName(roleZone))
		if err := os.WriteFile(beside, zb, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("ZONEINFO", "")
		var sout, serr bytes.Buffer
		if rc := shrinkCmd([]string{"-exec", rel, "-o", filepath.Join(t.TempDir(), "shrunk.json"), "-budget", "2", "-q"}, &sout, &serr); rc != 0 {
			t.Fatalf("mangosim shrink -exec on the trace by the relative path %s: rc %d\n%s%s", rel, rc, sout.String(), serr.String())
		}
		if want := " ZONEINFO=" + shellQuote(beside) + " mangosim exec"; !strings.Contains(sout.String(), want) {
			t.Errorf("the replay line does not name the database beside the trace by its absolute path %s:\n%s", beside, sout.String())
		}
	})
}
