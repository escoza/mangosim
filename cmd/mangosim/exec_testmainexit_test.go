package main

// Bug 5 (probehunt-1208): in per-test mode, a TestMain that calls os.Exit(0)
// before m.Run() leaves -test.list empty and previously ran 0 tests with
// exit 0 (PASS), whereas MANGOSIM_WHOLE=1 reported NO VERDICT (exit 3).
// Per-test mode must report NO VERDICT (exit 3) naming the declared test(s),
// while packages with no tests (or only non-test helpers) stay at exit 0.

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

const testmainExitDir = "testdata/exec/testmainexit"

// execTestMainExitCase describes one cell of the TestMain exit matrix.
type execTestMainExitCase struct {
	name       string            // subtest label
	dir        string            // fixture directory relative to cmd/mangosim
	env        map[string]string // extra MANGOSIM_* env vars
	args       []string          // guest flags passed after the test binary
	wantRC     int               // expected mangosim exec exit code
	wantTests  map[string]string // expected report test name -> rollup (nil/empty = 0 tests)
	wantStdout []string          // substrings required on stdout
	wantStderr []string          // substrings required on stderr
}

// runTestMainExitCase runs one matrix cell with the prebuilt wasm and checks
// exit code, report tests/rollups, stdout, stderr, and replay traces on exit 3.
func runTestMainExitCase(t *testing.T, wasm, cacheDir string, c execTestMainExitCase) {
	t.Helper()
	outDir := t.TempDir()
	env := map[string]string{"MANGOSIM_SEEDS": "1:3", "MANGOSIM_OUT": outDir, "MANGOSIM_CACHE": cacheDir}
	for k, v := range c.env {
		env[k] = v
	}
	rc, so, se := execMainIn(t, c.dir, wasm, env, c.args...)
	var rep execReport
	if b, err := os.ReadFile(filepath.Join(execPkgOut(t, outDir, c.dir), "report.json")); err == nil {
		if err := json.Unmarshal(b, &rep); err != nil {
			t.Fatal(err)
		}
	}
	got := map[string]string{}
	for _, tt := range rep.Tests {
		got[tt.Name] = tt.Rollup
		if tt.Rollup == rollInconclusive && tt.Replay == "" {
			t.Errorf("%s: inconclusive test %s has no replay command", c.name, tt.Name)
		}
	}
	wantTests := c.wantTests
	if wantTests == nil {
		wantTests = map[string]string{}
	}
	if rc != c.wantRC || !maps.Equal(got, wantTests) {
		t.Errorf("exit %d, tests %v; want exit %d, %v\nstdout:\n%s\nstderr:\n%s", rc, got, c.wantRC, wantTests, so, se)
	}
	for _, w := range c.wantStdout {
		if !strings.Contains(so, w) {
			t.Errorf("stdout lacks %q:\n%s", w, so)
		}
	}
	for _, w := range c.wantStderr {
		if !strings.Contains(se, w) {
			t.Errorf("stderr lacks %q:\n%s", w, se)
		}
	}
}

// TestExecTestMainExitMatrix covers the full matrix:
// TestMain exit 0 before m.Run / exit 1 before m.Run / normal m.Run x
// per-test and whole mode, faults probe and none, selection/skip/excuse flags,
// adversarial TestMain variants, and packages with no tests or only helpers.
func TestExecTestMainExitMatrix(t *testing.T) {
	mainWasm := buildTestWasm(t, testmainExitDir)
	noTestsDir := filepath.Join(testmainExitDir, "notests")
	noTestsWasm := buildTestWasm(t, noTestsDir)
	mainOnlyDir := filepath.Join(testmainExitDir, "mainonly")
	mainOnlyWasm := buildTestWasm(t, mainOnlyDir)
	helperOnlyDir := filepath.Join(testmainExitDir, "helperonly")
	helperOnlyWasm := buildTestWasm(t, helperOnlyDir)
	helperPlusDir := filepath.Join(testmainExitDir, "helperplus")
	helperPlusWasm := buildTestWasm(t, helperPlusDir)

	// Verify the premise of the helper fixtures: TestHelper really is in the
	// binary's function table (so declaredFallback runs probeNoTests).
	for _, p := range []struct {
		name string // fixture label
		wasm string // built wasm path
	}{
		{"helperonly", helperOnlyWasm},
		{"helperplus", helperPlusWasm},
	} {
		b, err := os.ReadFile(p.wasm)
		if err != nil {
			t.Fatal(err)
		}
		d, err := testFuncs(b)
		if err != nil || !d.tests["TestHelper"] {
			t.Fatalf("%s premise: testFuncs tests=%v err=%v, want TestHelper declared", p.name, d.tests, err)
		}
	}

	bothInc := map[string]string{"TestAlwaysFails": rollInconclusive, "TestPass": rollInconclusive}
	wholeInc := map[string]string{"(whole binary)": rollInconclusive}
	wholeFail := map[string]string{"(whole binary)": rollStableFail}
	wholePass := map[string]string{"(whole binary)": rollStablePass}

	cases := []struct {
		wasm string               // prebuilt test binary
		c    execTestMainExitCase // matrix cell
	}{
		// --- TestMain os.Exit(0) before m.Run() ---
		{mainWasm, execTestMainExitCase{
			name:       "exit0/per-test/faults-none",
			dir:        testmainExitDir,
			env:        map[string]string{"MANGOSIM_FAULTS": "none"},
			args:       []string{"-mode=exit0"},
			wantRC:     3,
			wantTests:  bothInc,
			wantStdout: []string{"NO VERDICT (exit 3)", "TestAlwaysFails", "TestPass", "exit 0 without a verdict for the test"},
		}},
		{mainWasm, execTestMainExitCase{
			name:       "exit0/per-test/faults-probe",
			dir:        testmainExitDir,
			env:        map[string]string{"MANGOSIM_FAULTS": "probe"},
			args:       []string{"-mode=exit0"},
			wantRC:     3,
			wantTests:  bothInc,
			wantStdout: []string{"NO VERDICT (exit 3)", "TestAlwaysFails", "TestPass", "exit 0 without a verdict for the test"},
		}},
		{mainWasm, execTestMainExitCase{
			name:       "exit0/whole/faults-none",
			dir:        testmainExitDir,
			env:        map[string]string{"MANGOSIM_WHOLE": "1", "MANGOSIM_FAULTS": "none"},
			args:       []string{"-mode=exit0"},
			wantRC:     3,
			wantTests:  wholeInc,
			wantStdout: []string{"NO VERDICT (exit 3)", "(whole binary)", "exit 0 without a verdict for the test"},
		}},
		{mainWasm, execTestMainExitCase{
			name:       "exit0/whole/faults-probe",
			dir:        testmainExitDir,
			env:        map[string]string{"MANGOSIM_WHOLE": "1", "MANGOSIM_FAULTS": "probe"},
			args:       []string{"-mode=exit0"},
			wantRC:     3,
			wantTests:  wholeInc,
			wantStdout: []string{"NO VERDICT (exit 3)", "(whole binary)", "exit 0 without a verdict for the test"},
		}},
		{mainWasm, execTestMainExitCase{
			name:       "exit0/per-test/select-one",
			dir:        testmainExitDir,
			args:       []string{"-mode=exit0", "-test.run=^TestAlwaysFails$"},
			wantRC:     3,
			wantTests:  map[string]string{"TestAlwaysFails": rollInconclusive},
			wantStdout: []string{"NO VERDICT (exit 3)", "TestAlwaysFails"},
		}},
		{mainWasm, execTestMainExitCase{
			name:       "exit0/per-test/select-subtest",
			dir:        testmainExitDir,
			args:       []string{"-mode=exit0", "-test.run=^TestAlwaysFails$/^Sub$"},
			wantRC:     3,
			wantTests:  map[string]string{"TestAlwaysFails": rollInconclusive},
			wantStdout: []string{"NO VERDICT (exit 3)", "TestAlwaysFails"},
		}},
		{mainWasm, execTestMainExitCase{
			name:       "exit0/per-test/select-none",
			dir:        testmainExitDir,
			args:       []string{"-mode=exit0", "-test.run=^TestDoesNotExist$"},
			wantRC:     0,
			wantStdout: []string{"0 tests", "PASS"},
		}},
		{mainWasm, execTestMainExitCase{
			name:       "exit0/per-test/skip-one",
			dir:        testmainExitDir,
			args:       []string{"-mode=exit0", "-test.skip=TestPass"},
			wantRC:     3,
			wantTests:  map[string]string{"TestAlwaysFails": rollInconclusive},
			wantStdout: []string{"NO VERDICT (exit 3)", "TestAlwaysFails"},
		}},
		{mainWasm, execTestMainExitCase{
			name:       "exit0/per-test/skip-all",
			dir:        testmainExitDir,
			args:       []string{"-mode=exit0", "-test.skip=."},
			wantRC:     0,
			wantStdout: []string{"0 tests", "PASS"},
		}},
		{mainWasm, execTestMainExitCase{
			name:       "exit0/per-test/bad-run-regexp",
			dir:        testmainExitDir,
			args:       []string{"-mode=exit0", "-test.run=["},
			wantRC:     2,
			wantStderr: []string{"invalid -test.run regexp"},
		}},
		{mainWasm, execTestMainExitCase{
			name:       "exit0/per-test/inconclusive-ok",
			dir:        testmainExitDir,
			env:        map[string]string{"MANGOSIM_INCONCLUSIVE_OK": "1"},
			args:       []string{"-mode=exit0"},
			wantRC:     0,
			wantTests:  bothInc,
			wantStdout: []string{"PASS"},
		}},
		// --- Adversarial TestMain exit 0 variants ---
		{mainWasm, execTestMainExitCase{
			name:       "listexit0/per-test/catches-fail",
			dir:        testmainExitDir,
			args:       []string{"-mode=listexit0", "-test.run=^TestAlwaysFails$"},
			wantRC:     1,
			wantTests:  map[string]string{"TestAlwaysFails": rollStableFail},
			wantStdout: []string{"FAIL"},
		}},
		{mainWasm, execTestMainExitCase{
			name:       "listexit0/per-test/runs-pass",
			dir:        testmainExitDir,
			args:       []string{"-mode=listexit0", "-test.run=^TestPass$"},
			wantRC:     0,
			wantTests:  map[string]string{"TestPass": rollStablePass},
			wantStdout: []string{"PASS"},
		}},
		{mainWasm, execTestMainExitCase{
			name:       "runexit0/per-test",
			dir:        testmainExitDir,
			args:       []string{"-mode=runexit0", "-test.run=^TestAlwaysFails$"},
			wantRC:     3,
			wantTests:  map[string]string{"TestAlwaysFails": rollInconclusive},
			wantStdout: []string{"NO VERDICT (exit 3)", "TestAlwaysFails"},
		}},
		{mainWasm, execTestMainExitCase{
			name:       "printmain/per-test",
			dir:        testmainExitDir,
			args:       []string{"-mode=printmain"},
			wantRC:     3,
			wantTests:  bothInc,
			wantStdout: []string{"NO VERDICT (exit 3)", "TestAlwaysFails", "TestPass"},
		}},
		{mainWasm, execTestMainExitCase{
			name:       "printpass/per-test",
			dir:        testmainExitDir,
			args:       []string{"-mode=printpass"},
			wantRC:     3,
			wantTests:  bothInc,
			wantStdout: []string{"NO VERDICT (exit 3)", "TestAlwaysFails", "TestPass"},
		}},
		// --- TestMain os.Exit(1) before m.Run() ---
		{mainWasm, execTestMainExitCase{
			name:       "exit1/per-test/faults-none",
			dir:        testmainExitDir,
			env:        map[string]string{"MANGOSIM_FAULTS": "none"},
			args:       []string{"-mode=exit1"},
			wantRC:     2,
			wantStderr: []string{"listing tests: the test binary exited 1", "testmainexit: failing before m.Run"},
		}},
		{mainWasm, execTestMainExitCase{
			name:       "exit1/per-test/faults-probe",
			dir:        testmainExitDir,
			env:        map[string]string{"MANGOSIM_FAULTS": "probe"},
			args:       []string{"-mode=exit1"},
			wantRC:     2,
			wantStderr: []string{"listing tests: the test binary exited 1"},
		}},
		{mainWasm, execTestMainExitCase{
			name:       "exit1/whole/faults-none",
			dir:        testmainExitDir,
			env:        map[string]string{"MANGOSIM_WHOLE": "1", "MANGOSIM_FAULTS": "none"},
			args:       []string{"-mode=exit1"},
			wantRC:     1,
			wantTests:  wholeFail,
			wantStdout: []string{"exit 1 without a verdict for the test", "FAIL"},
		}},
		{mainWasm, execTestMainExitCase{
			name:       "exit1/whole/faults-probe",
			dir:        testmainExitDir,
			env:        map[string]string{"MANGOSIM_WHOLE": "1", "MANGOSIM_FAULTS": "probe"},
			args:       []string{"-mode=exit1"},
			wantRC:     1,
			wantTests:  wholeFail,
			wantStdout: []string{"exit 1 without a verdict for the test", "FAIL"},
		}},
		// --- Normal m.Run() ---
		{mainWasm, execTestMainExitCase{
			name:       "run/per-test/fail",
			dir:        testmainExitDir,
			args:       []string{"-mode=run", "-test.run=^TestAlwaysFails$"},
			wantRC:     1,
			wantTests:  map[string]string{"TestAlwaysFails": rollStableFail},
			wantStdout: []string{"FAIL"},
		}},
		{mainWasm, execTestMainExitCase{
			name:       "run/per-test/pass",
			dir:        testmainExitDir,
			args:       []string{"-mode=run", "-test.run=^TestPass$"},
			wantRC:     0,
			wantTests:  map[string]string{"TestPass": rollStablePass},
			wantStdout: []string{"PASS"},
		}},
		{mainWasm, execTestMainExitCase{
			name:       "run/whole/fail",
			dir:        testmainExitDir,
			env:        map[string]string{"MANGOSIM_WHOLE": "1"},
			args:       []string{"-mode=run", "-test.run=^TestAlwaysFails$"},
			wantRC:     1,
			wantTests:  wholeFail,
			wantStdout: []string{"FAIL"},
		}},
		{mainWasm, execTestMainExitCase{
			name:       "run/whole/pass",
			dir:        testmainExitDir,
			env:        map[string]string{"MANGOSIM_WHOLE": "1"},
			args:       []string{"-mode=run", "-test.run=^TestPass$"},
			wantRC:     0,
			wantTests:  wholePass,
			wantStdout: []string{"PASS"},
		}},
		// --- Package with no tests ---
		{noTestsWasm, execTestMainExitCase{
			name:       "notests/per-test/faults-none",
			dir:        noTestsDir,
			env:        map[string]string{"MANGOSIM_FAULTS": "none"},
			wantRC:     0,
			wantStdout: []string{"0 tests", "PASS"},
		}},
		{noTestsWasm, execTestMainExitCase{
			name:       "notests/per-test/faults-probe",
			dir:        noTestsDir,
			env:        map[string]string{"MANGOSIM_FAULTS": "probe"},
			wantRC:     0,
			wantStdout: []string{"0 tests", "PASS"},
		}},
		{noTestsWasm, execTestMainExitCase{
			name:       "notests/whole/faults-none",
			dir:        noTestsDir,
			env:        map[string]string{"MANGOSIM_WHOLE": "1", "MANGOSIM_FAULTS": "none"},
			wantRC:     0,
			wantTests:  wholePass,
			wantStdout: []string{"PASS"},
		}},
		{noTestsWasm, execTestMainExitCase{
			name:       "notests/whole/faults-probe",
			dir:        noTestsDir,
			env:        map[string]string{"MANGOSIM_WHOLE": "1", "MANGOSIM_FAULTS": "probe"},
			wantRC:     0,
			wantTests:  wholePass,
			wantStdout: []string{"PASS"},
		}},
		// --- Package with TestMain only, no Test* functions ---
		{mainOnlyWasm, execTestMainExitCase{
			name:       "mainonly/per-test/run",
			dir:        mainOnlyDir,
			wantRC:     0,
			wantStdout: []string{"0 tests", "PASS"},
		}},
		{mainOnlyWasm, execTestMainExitCase{
			name:       "mainonly/per-test/exit0",
			dir:        mainOnlyDir,
			args:       []string{"-exit0"},
			wantRC:     0,
			wantStdout: []string{"0 tests", "PASS"},
		}},
		{mainOnlyWasm, execTestMainExitCase{
			name:       "mainonly/whole/run",
			dir:        mainOnlyDir,
			env:        map[string]string{"MANGOSIM_WHOLE": "1"},
			wantRC:     0,
			wantTests:  wholePass,
			wantStdout: []string{"PASS"},
		}},
		// --- Adversarial false-positive pass: non-test helper functions ---
		{helperOnlyWasm, execTestMainExitCase{
			name:       "helperonly/per-test",
			dir:        helperOnlyDir,
			wantRC:     0,
			wantStdout: []string{"0 tests", "PASS"},
		}},
		{helperOnlyWasm, execTestMainExitCase{
			name:       "helperonly/whole",
			dir:        helperOnlyDir,
			env:        map[string]string{"MANGOSIM_WHOLE": "1"},
			wantRC:     0,
			wantTests:  wholePass,
			wantStdout: []string{"PASS"},
		}},
		{helperPlusWasm, execTestMainExitCase{
			name:       "helperplus/per-test/all",
			dir:        helperPlusDir,
			wantRC:     0,
			wantTests:  map[string]string{"TestPass": rollStablePass},
			wantStdout: []string{"PASS"},
		}},
		{helperPlusWasm, execTestMainExitCase{
			name:       "helperplus/per-test/select-helper",
			dir:        helperPlusDir,
			args:       []string{"-test.run=^TestHelper$"},
			wantRC:     0,
			wantStdout: []string{"0 tests", "PASS"},
		}},
		{helperPlusWasm, execTestMainExitCase{
			name:       "helperplus/per-test/skip-pass",
			dir:        helperPlusDir,
			args:       []string{"-test.skip=TestPass"},
			wantRC:     0,
			wantStdout: []string{"0 tests", "PASS"},
		}},
	}
	cacheDir := t.TempDir()
	for _, tc := range cases {
		t.Run(tc.c.name, func(t *testing.T) {
			runTestMainExitCase(t, tc.wasm, cacheDir, tc.c)
		})
	}
}

// TestExecTestMainExitGoTest runs the real `go test -exec 'mangosim exec'` path
// from confirm.md (b5probe, b5none, b5whole) plus a package with no tests.
func TestExecTestMainExitGoTest(t *testing.T) {
	if testing.Short() || runtime.GOOS == "windows" {
		t.Skip("builds mangosim and runs go test -exec")
	}
	bin := buildMangosim(t)
	runGoTest := func(dir string, extraEnv, extraArgs []string) (int, string) {
		args := append([]string{"test", "-count=1", "-exec", bin + " exec"}, extraArgs...)
		args = append(args, ".")
		cmd := exec.Command("go", args...)
		cmd.Dir = filepath.Join(testWd, dir)
		cmd.Env = append(append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm",
			"MANGOSIM_OUT="+t.TempDir(), "MANGOSIM_SEEDS=1:3"), extraEnv...)
		var so, se bytes.Buffer
		cmd.Stdout, cmd.Stderr = &so, &se
		err := cmd.Run()
		rc := 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			rc = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("go test -exec in %s: %v", dir, err)
		}
		return rc, so.String() + se.String()
	}
	for _, c := range []struct {
		name string   // subtest label
		dir  string   // package dir relative to cmd/mangosim
		env  []string // extra MANGOSIM_* env vars
		args []string // extra go test flags
		rc   int      // expected go test exit code
		want []string // substrings required in combined output
	}{
		{"b5probe", testmainExitDir, []string{"MANGOSIM_FAULTS=probe"}, nil, 1,
			[]string{"NO VERDICT (exit 3)", "TestAlwaysFails", "FAIL\t"}},
		{"b5none", testmainExitDir, []string{"MANGOSIM_FAULTS=none"}, nil, 1,
			[]string{"NO VERDICT (exit 3)", "TestAlwaysFails", "FAIL\t"}},
		{"b5whole", testmainExitDir, []string{"MANGOSIM_WHOLE=1", "MANGOSIM_FAULTS=probe"}, nil, 1,
			[]string{"NO VERDICT (exit 3)", "(whole binary)", "FAIL\t"}},
		{"notests", filepath.Join(testmainExitDir, "notests"), []string{"MANGOSIM_FAULTS=probe"}, nil, 0,
			[]string{"ok  \t"}},
		{"spacefp", filepath.Join(testmainExitDir, "spacefp"), []string{"MANGOSIM_FAULTS=none"}, []string{"-run", "^Test "}, 0,
			[]string{"ok  \t"}},
		{"helperexit0", filepath.Join(testmainExitDir, "helperexit0"), []string{"MANGOSIM_FAULTS=none"}, nil, 0,
			[]string{"ok  \t"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rc, out := runGoTest(c.dir, c.env, c.args)
			if rc != c.rc {
				t.Errorf("go test exit %d, want %d\n%s", rc, c.rc, out)
			}
			for _, w := range c.want {
				if !strings.Contains(out, w) {
					t.Errorf("output lacks %q:\n%s", w, out)
				}
			}
		})
	}
}

// TestDeclaredMatching exercises declaredMatching's filtering, sorting,
// exclusion of TestMain/Benchmark/skip, and fail-closed invalid regexp check.
func TestDeclaredMatching(t *testing.T) {
	all := map[string]bool{
		"TestB":        true,
		"TestA":        true,
		"Test_Space":   true,
		"TestMain":     true,
		"BenchmarkBad": true,
		"ExampleX":     true,
		"FuzzY":        true,
	}
	for _, c := range []struct {
		name     string          // subtest label
		declared map[string]bool // input declared test names
		pat      string          // -test.list top-level pattern
		skip     string          // -test.skip pattern
		want     []string        // expected sorted match list
		wantErr  bool            // expect a regexp error
	}{
		{"empty declared ignores bad pat", nil, "[", "", nil, false},
		{"only TestMain and Benchmark", map[string]bool{"TestMain": true, "BenchmarkX": true}, ".", "", nil, false},
		{"all sorted without TestMain or Benchmark", all, ".", "", []string{"ExampleX", "FuzzY", "TestA", "TestB", "Test_Space"}, false},
		{"exact pat", all, "^TestA$", "", []string{"TestA"}, false},
		{"space rewritten to underscore", all, "^Test Space$", "", []string{"Test_Space"}, false},
		{"skip excludes top-level", all, "^Test", "TestB", []string{"TestA", "Test_Space"}, false},
		{"skip with subtest keeps top-level", all, "^TestA$", "TestA/sub", []string{"TestA"}, false},
		{"skip all returns nil", all, ".", ".", nil, false},
		{"invalid pat with candidates fails closed", all, "[", "", nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := declaredMatching(c.declared, c.pat, c.skip)
			if (err != nil) != c.wantErr {
				t.Fatalf("declaredMatching err=%v, wantErr=%v", err, c.wantErr)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("declaredMatching = %v, want %v", got, c.want)
			}
		})
	}
}

// TestIsNoTestsProbe verifies every guard of isNoTestsProbe: only a clean exit
// 0 with PASS (framed with unescaped ^V when requireFrame is true) and
// "testing: warning: no tests to run" (and no run error, === RUN, panic,
// unsupported, memcap, virtual-limit stop, or host error) returns true.
func TestIsNoTestsProbe(t *testing.T) {
	tr := func(stop bool, lines ...string) *host.Result {
		var b strings.Builder
		for _, l := range lines {
			b.WriteString("0.000000000 n0.0  " + l + "\n")
		}
		if stop {
			b.WriteString("0.000000000 sim   stop\n")
			b.WriteString("0.000000000 n0.0  exit 137\n")
		}
		return &host.Result{Trace: []byte(b.String())}
	}
	unsup := tr(false, "| testing: warning: no tests to run", "| \x16PASS", "exit 0")
	unsup.Unsupported = &host.Unsupported{Node: "n0", Call: "fs: path_symlink"}
	memcap := tr(false, "| testing: warning: no tests to run", "| \x16PASS", "exit 0")
	memcap.MemCapHit = []string{"n0.0"}
	probeErr := errors.New("probe host failure")

	for _, c := range []struct {
		name         string          // subtest label
		requireFrame bool            // require unescaped ^V framing on PASS (-test.v=test2json)
		r            *host.Result    // synthetic host result
		runErr       error           // synthetic host.RunModule error
		want         bool            // expected noTests result
		wantRan      map[string]bool // expected top-level test names that printed === RUN
		wantErr      bool            // expect non-nil wrapped error
	}{
		{"plain warning and PASS without frame requirement", false, tr(false, "| testing: warning: no tests to run", "| PASS", "exit 0"), nil, true, nil, false},
		{"unframed PASS rejected under test2json (Bug 2041-3)", true, tr(false, "| testing: warning: no tests to run", "| PASS", "exit 0"), nil, false, nil, false},
		{"escaped marker PASS rejected under test2json", true, tr(false, "| testing: warning: no tests to run", "| \x1b\x16PASS", "exit 0"), nil, false, nil, false},
		{"escaped marker PASS plus unframed PASS rejected", true, tr(false, "| testing: warning: no tests to run", "| \x1b\x16PASS", "| PASS", "exit 0"), nil, false, nil, false},
		{"framed PASS with trailing space rejected", true, tr(false, "| testing: warning: no tests to run", "| \x16PASS ", "exit 0"), nil, false, nil, false},
		{"framed PASSING plus unframed PASS rejected", true, tr(false, "| testing: warning: no tests to run", "| \x16PASSING", "| PASS", "exit 0"), nil, false, nil, false},
		{"framed PASS", true, tr(false, "| testing: warning: no tests to run", "| \x16PASS", "exit 0"), nil, true, nil, false},
		{"framed PASS followed by trailing log", true, tr(false, "| testing: warning: no tests to run", "| \x16PASS", "| post-run note", "exit 0"), nil, true, nil, false},
		{"banner before warning and framed PASS", true, tr(false, "| banner:testing: warning: no tests to run", "| banner:\x16PASS", "exit 0"), nil, true, nil, false},
		{"escaped ESC before real framed PASS", true, tr(false, "| testing: warning: no tests to run", "| \x1b\x1b\x16PASS", "exit 0"), nil, true, nil, false},
		{"runErr with nil result fails closed (Review BLOCKING 1)", true, nil, probeErr, false, nil, true},
		{"runErr with valid no-tests trace still errors (Review BLOCKING 1)", true, tr(false, "| testing: warning: no tests to run", "| \x16PASS", "exit 0"), probeErr, false, nil, true},
		{"nil result", true, nil, nil, false, nil, false},
		{"unsupported", true, unsup, nil, false, nil, false},
		{"memcap hit", true, memcap, nil, false, nil, false},
		{"exit 1", true, tr(false, "| testing: warning: no tests to run", "| \x16PASS", "exit 1"), nil, false, nil, false},
		{"no exit", true, tr(false, "| testing: warning: no tests to run", "| \x16PASS"), nil, false, nil, false},
		{"stopped at virtual limit", true, tr(true, "| testing: warning: no tests to run", "| \x16PASS"), nil, false, nil, false},
		{"exit 0 then stopped", true, tr(true, "| testing: warning: no tests to run", "| \x16PASS", "exit 0"), nil, false, nil, false},
		{"host error", true, tr(false, "| testing: warning: no tests to run", "| \x16PASS", "error wasm trap", "exit 0"), nil, false, nil, false},
		{"PASS without warning", true, tr(false, "| \x16PASS", "exit 0"), nil, false, nil, false},
		{"warning without PASS", true, tr(false, "| testing: warning: no tests to run", "exit 0"), nil, false, nil, false},
		{"empty exit 0 (TestMain os.Exit(0))", true, tr(false, "exit 0"), nil, false, nil, false},
		{"FAIL verdict", true, tr(false, "| testing: warning: no tests to run", "| \x16FAIL", "exit 0"), nil, false, nil, false},
		{"framed PASS then FAIL", true, tr(false, "| testing: warning: no tests to run", "| \x16PASS", "| \x16FAIL", "exit 0"), nil, false, nil, false},
		{"panic line present", true, tr(false, "| panic: boom", "| testing: warning: no tests to run", "| \x16PASS", "exit 0"), nil, false, nil, false},
		{"test actually ran", true, tr(false, "| \x16=== RUN   TestA", "| \x16--- PASS: TestA (0.00s)", "| testing: warning: no tests to run", "| \x16PASS", "exit 0"), nil, false, map[string]bool{"TestA": true}, false},
		{"warning before === RUN", true, tr(false, "| testing: warning: no tests to run", "| \x16=== RUN   TestA", "| \x16PASS", "exit 0"), nil, false, map[string]bool{"TestA": true}, false},
		{"banner before === RUN", true, tr(false, "| banner:=== RUN   TestA", "| testing: warning: no tests to run", "| \x16PASS", "exit 0"), nil, false, map[string]bool{"TestA": true}, false},
		{"multiple tests and subtest on nonzero exit", true, tr(false, "| \x16=== RUN   TestA", "| \x16=== RUN   TestB/sub", "| \x16=== RUN   TestC", "| \x16FAIL", "exit 1"), nil, false, map[string]bool{"TestA": true, "TestB": true, "TestC": true}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ran, err := isNoTestsProbe(withErrMarks, c.requireFrame, c.r, c.runErr)
			if (err != nil) != c.wantErr {
				t.Fatalf("isNoTestsProbe(%s) err = %v, wantErr %v", c.name, err, c.wantErr)
			}
			if c.wantErr && (!errors.Is(err, c.runErr) || !strings.Contains(err.Error(), "listing tests:")) {
				t.Errorf("isNoTestsProbe(%s) err = %q, want wrapped %v with listing tests prefix", c.name, err, c.runErr)
			}
			if got != c.want {
				t.Errorf("isNoTestsProbe(%s) = %v, want %v", c.name, got, c.want)
			}
			if !maps.Equal(ran, c.wantRan) {
				t.Errorf("isNoTestsProbe(%s) ran = %v, want %v", c.name, ran, c.wantRan)
			}
		})
	}
}

// TestExecTestMainExitBugHunt covers the confirmed pre-merge bug hunt cases
// (2041-1a, 2041-1b, 2041-2a, 2041-2b, 2041-3), the Layer 2 static-table
// helper cases (tablehelper), and the registered-kinds matrix (regkinds).
func TestExecTestMainExitBugHunt(t *testing.T) {
	if testing.Short() {
		t.Skip("builds test wasms")
	}
	spaceFPDir := filepath.Join(testmainExitDir, "spacefp")
	listExitHelperDir := filepath.Join(testmainExitDir, "listexithelper")
	helperExit0Dir := filepath.Join(testmainExitDir, "helperexit0")
	skipRealHelperDir := filepath.Join(testmainExitDir, "skiprealhelper")
	childSpoofDir := filepath.Join(testmainExitDir, "childspoof")
	tableHelperDir := filepath.Join(testmainExitDir, "tablehelper")
	regKindsDir := filepath.Join(testmainExitDir, "regkinds")

	spaceFPWasm := buildTestWasm(t, spaceFPDir)
	listExitHelperWasm := buildTestWasm(t, listExitHelperDir)
	helperExit0Wasm := buildTestWasm(t, helperExit0Dir)
	skipRealHelperWasm := buildTestWasm(t, skipRealHelperDir)
	childSpoofWasm := buildStdWasm(t, filepath.Join(testWd, childSpoofDir), defaultStd)
	tableHelperWasm := buildTestWasm(t, tableHelperDir)
	regKindsWasm := buildTestWasm(t, regKindsDir)

	cases := []struct {
		wasm string               // prebuilt wasm path
		c    execTestMainExitCase // test case specification
	}{
		// Bug 2041-1a: clean package (no TestMain) with Test_Helper + -test.run='^Test '
		{spaceFPWasm, execTestMainExitCase{
			name:       "2041-1a/spacefp/per-test",
			dir:        spaceFPDir,
			args:       []string{"-test.run=^Test "},
			wantRC:     0,
			wantTests:  map[string]string{"Test_Pass": rollStablePass, "Test_Two": rollStablePass},
			wantStdout: []string{"PASS"},
		}},
		// Bug 2041-1b: clean package with TestHelper + TestMain exiting 0 only on -test.list
		{listExitHelperWasm, execTestMainExitCase{
			name:       "2041-1b/listexithelper/per-test",
			dir:        listExitHelperDir,
			wantRC:     0,
			wantTests:  map[string]string{"TestPass": rollStablePass},
			wantStdout: []string{"PASS"},
		}},
		// Bug 2041-2a: zero real tests, non-test TestHelper + TestHelperAddr, TestMain exits 0
		{helperExit0Wasm, execTestMainExitCase{
			name:       "2041-2a/helperexit0/per-test",
			dir:        helperExit0Dir,
			wantRC:     0,
			wantStdout: []string{"0 tests", "PASS"},
		}},
		// Bug 2041-2b: TestAlwaysFails + TestHelper, TestMain exits 0, real test skipped or excluded
		{skipRealHelperWasm, execTestMainExitCase{
			name:       "2041-2b/skiprealhelper/skip-real",
			dir:        skipRealHelperDir,
			args:       []string{"-test.skip=TestAlwaysFails"},
			wantRC:     0,
			wantStdout: []string{"0 tests", "PASS"},
		}},
		{skipRealHelperWasm, execTestMainExitCase{
			name:       "2041-2b/skiprealhelper/run-helper-only",
			dir:        skipRealHelperDir,
			args:       []string{"-test.run=^TestHelper$"},
			wantRC:     0,
			wantStdout: []string{"0 tests", "PASS"},
		}},
		{skipRealHelperWasm, execTestMainExitCase{
			name:       "2041-2b/skiprealhelper/default-only-real",
			dir:        skipRealHelperDir,
			wantRC:     3,
			wantTests:  map[string]string{"TestAlwaysFails": rollInconclusive},
			wantStdout: []string{"NO VERDICT (exit 3)", "TestAlwaysFails"},
		}},
		// Bug 2041-3: TestMain forwards child subprocess's unframed "no tests to run\nPASS\n" and exits 0
		{childSpoofWasm, execTestMainExitCase{
			name:       "2041-3/childspoof/per-test",
			dir:        childSpoofDir,
			wantRC:     3,
			wantTests:  map[string]string{"TestAlwaysFails": rollInconclusive},
			wantStdout: []string{"NO VERDICT (exit 3)", "TestAlwaysFails"},
		}},
		// Layer 2: helper mimicking {Name, F} in static memory
		{tableHelperWasm, execTestMainExitCase{
			name:       "tablehelper/select-helper-only",
			dir:        tableHelperDir,
			args:       []string{"-test.run=^TestTableHelper$"},
			wantRC:     0,
			wantStdout: []string{"0 tests", "PASS"},
		}},
		{tableHelperWasm, execTestMainExitCase{
			name:       "tablehelper/listexit0-drops-helper",
			dir:        tableHelperDir,
			args:       []string{"-mode=listexit0"},
			wantRC:     0,
			wantTests:  map[string]string{"TestAPanic": rollStablePass, "TestBCheck": rollStablePass},
			wantStdout: []string{"PASS"},
		}},
		{tableHelperWasm, execTestMainExitCase{
			name:       "tablehelper/listexit0-keeps-unreached-real-test-on-panic",
			dir:        tableHelperDir,
			args:       []string{"-mode=listexit0", "-panic", "-failb"},
			wantRC:     1,
			wantTests:  map[string]string{"TestAPanic": rollStableFail, "TestBCheck": rollStableFail},
			wantStdout: []string{"TestAPanic", "TestBCheck"},
		}},
		// Layer 1 soundness across all Go test kinds (Test, external _test, Fuzz, Example with/without Output, Benchmark, helpers)
		{regKindsWasm, execTestMainExitCase{
			name:   "regkinds/exit0-flags-only-registered",
			dir:    regKindsDir,
			args:   []string{"-exit0"},
			wantRC: 3,
			wantTests: map[string]string{
				"Example_withOutput": rollInconclusive,
				"FuzzTarget":         rollInconclusive,
				"TestExternal":       rollInconclusive,
				"TestInternal":       rollInconclusive,
			},
			wantStdout: []string{"NO VERDICT (exit 3)"},
		}},
	}
	cacheDir := t.TempDir()
	for _, tc := range cases {
		t.Run(tc.c.name, func(t *testing.T) {
			runTestMainExitCase(t, tc.wasm, cacheDir, tc.c)
		})
	}
}

// TestDeclaredFallbackProbeError verifies that host/wasm errors during
// declaredFallback, probeNoTests, and filterProbeMatch fail the listing
// instead of being dropped silently or passing with 0 tests (Review round 1
// BLOCKING 1, mutant o3).
func TestDeclaredFallbackProbeError(t *testing.T) {
	if testing.Short() {
		t.Skip("builds test wasm")
	}
	wasm := buildTestWasm(t, testmainExitDir)
	t.Chdir(filepath.Join(testWd, testmainExitDir))
	env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": t.TempDir()}
	x, err := execPrepare([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s"}, func(k string) string { return env[k] }, &heldWarn{w: io.Discard}, host.DefaultCompiler())
	if err != nil {
		t.Fatal(err)
	}
	decl, err := testFuncs(x.wasm)
	if err != nil {
		t.Fatal(err)
	}
	// Make host.RunModule inside probeNoTests fail deterministically.
	x.mod = nil
	tests, err := x.declaredFallback(decl, ".", "")
	if err == nil {
		t.Fatalf("declaredFallback with probe run error returned tests=%v, err=nil; want non-nil error", tests)
	}
	if !strings.Contains(err.Error(), "listing tests:") {
		t.Errorf("declaredFallback err = %q, want prefix %q", err.Error(), "listing tests:")
	}

	// filterProbeMatch skips re-probing tests already in ran, and propagates
	// probe errors for tests not in ran.
	kept, err := x.filterProbeMatch([]string{"TestPass"}, map[string]bool{"TestPass": true})
	if err != nil || !slices.Equal(kept, []string{"TestPass"}) {
		t.Fatalf("filterProbeMatch(ran) = %v, %v; want [TestPass], nil", kept, err)
	}
	if got, err := x.filterProbeMatch([]string{"TestPass", "TestAlwaysFails"}, map[string]bool{"TestPass": true}); err == nil || !strings.Contains(err.Error(), "listing tests:") {
		t.Errorf("filterProbeMatch(unreached probe err) = %v, %v; want listing tests error", got, err)
	}

	// Corrupt wasm during FuncTableRegistered fails closed with an error.
	x.wasm = []byte("not-a-wasm")
	if got, err := x.declaredFallback(decl, ".", ""); err == nil || !strings.Contains(err.Error(), "listing tests:") {
		t.Errorf("declaredFallback(bad wasm) = %v, %v; want listing tests error", got, err)
	}
}

// TestFuncTableRegisteredBuildModes verifies host.FuncTableRegistered finds
// every real test kind (internal Test, external _test Test, Fuzz, Example with
// Output, Benchmark) and rejects non-test helpers (direct and address-taken),
// output-less Examples, and TestMain across build modes.
func TestFuncTableRegisteredBuildModes(t *testing.T) {
	if testing.Short() {
		t.Skip("builds test wasms")
	}
	regDir := filepath.Join(testmainExitDir, "regkinds")
	wantReg := []string{"BenchmarkSkip", "Example_withOutput", "FuzzTarget", "TestExternal", "TestInternal"}
	for _, m := range []struct {
		name  string   // build mode label
		flags []string // extra go test -c flags
	}{
		{"plain", nil},
		{"stripped (-s -w)", []string{"-ldflags=-s -w"}},
		{"unoptimized (-N -l)", []string{"-gcflags=-N -l"}},
		{"cover", []string{"-cover"}},
	} {
		t.Run(m.name, func(t *testing.T) {
			wasmPath := buildTestWasm(t, regDir, m.flags...)
			b, err := os.ReadFile(wasmPath)
			if err != nil {
				t.Fatal(err)
			}
			decl, err := testFuncs(b)
			if err != nil {
				t.Fatalf("testFuncs: %v", err)
			}
			// Premise check: pclntab really holds the non-test helpers and output-less Example.
			for _, nonTest := range []string{"TestHelper", "TestHelperAddr", "Example_noOutput", "TestMain"} {
				if !decl.tests[nonTest] {
					t.Fatalf("premise failed: %s missing from pclntab decl.tests (%v)", nonTest, decl.tests)
				}
			}
			reg, err := host.FuncTableRegistered(b, func(sym string) (string, bool) {
				name, ok := decl.pkgFuncName(sym)
				if !ok || !isTestFunc(name) {
					return "", false
				}
				return name, true
			})
			if err != nil {
				t.Fatalf("FuncTableRegistered: %v", err)
			}
			got := slices.Sorted(maps.Keys(reg))
			if !slices.Equal(got, wantReg) {
				t.Errorf("FuncTableRegistered = %v, want %v", got, wantReg)
			}
		})
	}
}
