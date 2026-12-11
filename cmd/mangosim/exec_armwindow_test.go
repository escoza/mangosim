package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const armWindowDir = "testdata/exec/armwindow"

func goTestExecArmWindow(t *testing.T, bin, envOut string, extraEnv map[string]string, args ...string) (int, string, *execReport, string) {
	t.Helper()
	dir := filepath.Join(testWd, armWindowDir)
	outDir := t.TempDir()
	script := "eval \"$MANGOSIM_ENV\"\nexec go test -count=1 -exec \"$MANGOSIM_BIN exec\" \"$@\"\n"
	c := exec.Command("sh", append([]string{"-c", script, "sh"}, args...)...)
	c.Dir = dir
	env := append(os.Environ(), "MANGOSIM_ENV="+envOut, "MANGOSIM_BIN="+bin, "MANGOSIM_OUT="+outDir)
	for k, v := range extraEnv {
		env = append(env, k+"="+v)
	}
	c.Env = env
	b, err := c.CombinedOutput()
	rc := 0
	if ee, ok := err.(*exec.ExitError); ok {
		rc = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("go test -exec: %v\n%s", err, b)
	}
	var rep execReport
	pkgOut := execPkgOut(t, outDir, armWindowDir)
	rb, rerr := os.ReadFile(filepath.Join(pkgOut, "report.json"))
	if rerr == nil {
		if jerr := json.Unmarshal(rb, &rep); jerr != nil {
			t.Fatalf("unmarshal report.json: %v", jerr)
		}
	}
	return rc, string(b), &rep, pkgOut
}

// TestExecArmWindow verifies that:
//  1. A sequential subtest's --- PASS/FAIL/SKIP verdict never disarms the parent
//     test's fault window (under both probe and net profiles).
//  2. A child process's stdout never arms or disarms the parent test's window.
func TestExecArmWindow(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a guest")
	}
	bin := buildMangosim(t)
	dir := filepath.Join(testWd, armWindowDir)
	rcEnv, envOut, se := runEnv(t, dir)
	if rcEnv != 0 {
		skipNoOverlayStderr(t, rcEnv, se)
	}

	// 1. Probe profile: control, subtest pass/skip, and child disarm must all
	// be fault-fail (probers stay live until the parent test's verdict).
	t.Run("probe_subtests_and_child", func(t *testing.T) {
		rc, out, rep, _ := goTestExecArmWindow(t, bin, envOut,
			map[string]string{"MANGOSIM_FAULTS": "probe", "MANGOSIM_SEEDS": "1:12", "MANGOSIM_J": "4"},
			"-run", "^Test(Plain|SubPass|SubPassClient|SubSkip|ChildDisarm)$")
		if rc != 1 {
			t.Fatalf("probe rc=%d, want 1\n%s", rc, out)
		}
		for _, name := range []string{"TestPlain", "TestSubPass", "TestSubPassClient", "TestSubSkip", "TestChildDisarm"} {
			tt := testByName(rep, name)
			if tt == nil || tt.Rollup != rollFaultFail {
				t.Errorf("%s: rollup=%v, want %s\n%s", name, tt, rollFaultFail, out)
			}
		}
	})

	// 2. Subtest fail under probe and net: trace must not disarm on the subtest's
	// --- FAIL line; it disarms only on the parent's --- FAIL line.
	for _, prof := range []string{"probe", "net"} {
		t.Run(prof+"_subtest_fail", func(t *testing.T) {
			_, out, rep, _ := goTestExecArmWindow(t, bin, envOut,
				map[string]string{"MANGOSIM_FAULTS": prof, "MANGOSIM_SEEDS": "1:1", "MANGOSIM_TRACE": "1"},
				"-run", "^TestSubFail$")
			tt := testByName(rep, "TestSubFail")
			if tt == nil || len(tt.Seeds) != 1 || tt.Seeds[0].Trace == "" {
				t.Fatalf("TestSubFail (%s): missing trace\n%s", prof, out)
			}
			tb, err := os.ReadFile(tt.Seeds[0].Trace)
			if err != nil {
				t.Fatalf("read trace: %v", err)
			}
			tr := string(tb)
			if n := strings.Count(tr, "sim   faults disarmed"); n != 1 {
				t.Errorf("%s TestSubFail: faults disarmed count=%d, want 1\n%s", prof, n, tr)
			}
			subIdx := strings.Index(tr, "--- FAIL: TestSubFail/fail")
			parIdx := strings.Index(tr, "--- FAIL: TestSubFail ")
			disIdx := strings.Index(tr, "sim   faults disarmed")
			if subIdx < 0 || parIdx < 0 || disIdx < 0 || disIdx < parIdx {
				t.Errorf("%s TestSubFail: disarmed at %d before parent verdict %d (subtest at %d)\n%s", prof, disIdx, parIdx, subIdx, tr)
			}
		})
	}

	// 3. Net profile: subtest pass and skip must not disarm before parent verdict.
	t.Run("net_subtests_pass_skip", func(t *testing.T) {
		_, out, rep, _ := goTestExecArmWindow(t, bin, envOut,
			map[string]string{"MANGOSIM_FAULTS": "net", "MANGOSIM_SEEDS": "1:1"},
			"-run", "^Test(SubPassTrace|SubSkipTrace)$")
		for _, name := range []string{"TestSubPassTrace", "TestSubSkipTrace"} {
			tt := testByName(rep, name)
			if tt == nil || len(tt.Seeds) != 1 || tt.Seeds[0].Trace == "" {
				t.Fatalf("%s: missing trace\n%s", name, out)
			}
			tb, err := os.ReadFile(tt.Seeds[0].Trace)
			if err != nil {
				t.Fatalf("read trace: %v", err)
			}
			tr := string(tb)
			if n := strings.Count(tr, "sim   faults disarmed"); n != 1 {
				t.Errorf("net %s: faults disarmed count=%d, want 1\n%s", name, n, tr)
			}
			parIdx := strings.Index(tr, "--- FAIL: "+name+" ")
			disIdx := strings.Index(tr, "sim   faults disarmed")
			if parIdx < 0 || disIdx < 0 || disIdx < parIdx {
				t.Errorf("net %s: disarmed at %d before parent verdict %d\n%s", name, disIdx, parIdx, tr)
			}
		}
	})

	// 4. Child arm in TestMain: child's "=== RUN   TestChildArm" must not arm
	// the window before the parent's own "=== RUN   TestChildArm".
	t.Run("child_arm_in_testmain", func(t *testing.T) {
		_, out, rep, _ := goTestExecArmWindow(t, bin, envOut,
			map[string]string{"MANGOSIM_FAULTS": "net", "MANGOSIM_SEEDS": "1:1"},
			"-run", "^TestChildArm$")
		tt := testByName(rep, "TestChildArm")
		if tt == nil || len(tt.Seeds) != 1 || tt.Seeds[0].Trace == "" {
			t.Fatalf("TestChildArm: missing trace\n%s", out)
		}
		tb, err := os.ReadFile(tt.Seeds[0].Trace)
		if err != nil {
			t.Fatalf("read trace: %v", err)
		}
		tr := string(tb)
		if n := strings.Count(tr, "sim   faults armed"); n != 1 {
			t.Errorf("TestChildArm: faults armed count=%d, want 1\n%s", n, tr)
		}
		childIdx := strings.Index(tr, "/p")
		parentRunIdx := strings.Index(tr, "n0.0  | \x16=== RUN   TestChildArm")
		if parentRunIdx < 0 {
			parentRunIdx = strings.Index(tr, "n0.0  | === RUN   TestChildArm")
		}
		armIdx := strings.Index(tr, "sim   faults armed")
		if childIdx < 0 || parentRunIdx < 0 || armIdx < 0 || armIdx < parentRunIdx {
			t.Errorf("TestChildArm: armed at %d before parent RUN %d (child at %d)\n%s", armIdx, parentRunIdx, childIdx, tr)
		}
	})
}

// TestExecArmOffMatch pins the lines that close a run: the verdict for its
// name (a subtest's for the subtest's own run, never its parent's), the
// -cpu count processBench puts on a benchmark's "--- FAIL: " line, and the
// binary's final verdict. Fix round 1 (hunt armhunt-1208, bug 4).
func TestExecArmOffMatch(t *testing.T) {
	cases := []struct {
		name      string
		armedLine string
		line      string
		want      bool
	}{
		{"pass top-level", "=== RUN   TestFoo", "--- PASS: TestFoo (0.00s)", true},
		{"fail top-level", "=== RUN   TestFoo", "--- FAIL: TestFoo (0.01s)", true},
		{"skip top-level", "=== RUN   TestFoo", "--- SKIP: TestFoo (0.00s)", true},
		{"pass no duration", "=== RUN   TestFoo", "--- PASS: TestFoo", true},
		{"subtest verdict of the top-level test", "=== RUN   TestFoo", "--- PASS: TestFoo/sub (0.00s)", false},
		{"subtest fail of the top-level test", "=== RUN   TestFoo", "--- FAIL: TestFoo/sub (0.00s)", false},
		{"subtest skip of the top-level test", "=== RUN   TestFoo", "--- SKIP: TestFoo/sub (0.00s)", false},
		{"nested subtest pass of the top-level test", "=== RUN   TestFoo", "--- PASS: TestFoo/a/b (0.00s)", false},
		{"prefix collision", "=== RUN   TestFoo", "--- PASS: TestFoo2 (0.00s)", false},
		{"other test", "=== RUN   TestFoo", "--- PASS: TestBar (0.00s)", false},
		{"non-verdict dashes", "=== RUN   TestFoo", "--- helper finished ---", false},
		{"subtest's own verdict closes the subtest's run", "=== RUN   TestFoo/sub", "--- PASS: TestFoo/sub (0.00s)", true},
		{"parent's verdict leaves the subtest's run open", "=== RUN   TestFoo/sub", "--- PASS: TestFoo (0.00s)", false},
		{"sibling's verdict leaves the subtest's run open", "=== RUN   TestFoo/sub", "--- PASS: TestFoo/other (0.00s)", false},
		{"armed empty name", "=== RUN   ", "--- PASS:  (0.00s)", false},
		{"final PASS closes every run", "=== RUN   TestFoo", "PASS", true},
		{"final FAIL closes every run", "=== RUN   TestFoo/sub", "FAIL", true},
		{"final verdict with more text", "=== RUN   TestFoo", "FAILED", false},
		{"final verdict of a message", "=== RUN   TestFoo", "FAIL: package testing must run tests", false},
		{"frame word", "=== RUN   TestFoo", "=== NAME  ", false},
		{"benchmark fails at -cpu=2", "=== RUN   BenchmarkFoo", "--- FAIL: BenchmarkFoo-2", true},
		{"benchmark fails at -cpu=16", "=== RUN   BenchmarkFoo", "--- FAIL: BenchmarkFoo-16 (0.00s)", true},
		{"benchmark passes at -cpu=2", "=== RUN   BenchmarkFoo", "--- PASS: BenchmarkFoo-2 (0.00s)", true},
		{"benchmark skips at -cpu=2", "=== RUN   BenchmarkFoo", "--- SKIP: BenchmarkFoo-2 (0.00s)", true},
		{"sub-benchmark fails at -cpu=2", "=== RUN   BenchmarkFoo/sub", "--- FAIL: BenchmarkFoo/sub-2 (0.00s)", true},
		{"benchmark output is no verdict", "=== RUN   BenchmarkFoo", "--- BENCH: BenchmarkFoo-2", false},
		{"benchmark name with a dash", "=== RUN   Bench-1", "--- FAIL: Bench-1 (0.00s)", true},
		{"benchmark name with a dash at -cpu=2", "=== RUN   Bench-1", "--- FAIL: Bench-1-2 (0.00s)", true},
		{"suffix without digits", "=== RUN   BenchmarkFoo", "--- FAIL: BenchmarkFoo-", false},
		{"suffix with a letter", "=== RUN   BenchmarkFoo", "--- FAIL: BenchmarkFoo-2x", false},
		{"another name's suffix", "=== RUN   TestFoo", "--- FAIL: TestFoo2-2", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := execArmOffMatch([]byte(tc.armedLine), []byte(tc.line)); got != tc.want {
				t.Errorf("execArmOffMatch(%q, %q) = %v, want %v", tc.armedLine, tc.line, got, tc.want)
			}
		})
	}
}

// TestExecArmWindowHunt ports the confirmed cases of the pre-merge hunt on
// the first version of this change (armhunt-1208, fix round 1). Each moved
// the fault window of a framed (Go 1.27, -test.v=test2json) guest where it
// must not go:
//   - bug 1, fail-open: a child's stdout teed through the parent, a child's
//     test2json output echoed in one write, or the test's own verdict on
//     stderr disarmed the window early (the prober closed, the server's
//     Close did not hang: stable-pass instead of fault-fail);
//   - bug 2, fail-open and false alarm: a frame behind output printed with
//     no newline neither armed (TestNoNLArm) nor disarmed (the teardown disk
//     op got EIO, TestMain's server close hung, the subtest's run never
//     closed, and under MANGOSIM_WHOLE the window stayed open for the next
//     test);
//   - bug 3, fail-open: under MANGOSIM_WHOLE=1 -parallel=2 the first parallel
//     test's verdict disarmed the window while the slow one still ran;
//   - bug 4, false alarm: a benchmark never disarmed (its "--- FAIL: <name>-2"
//     line closed nothing), so TestMain's teardown ran under faults.
func TestExecArmWindowHunt(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a guest")
	}
	// The guest gets the stdlib sets mangosim env gives one: the net overlay
	// (without it the prober and the segment faults never reach Go's own
	// sockets) and the exec set (os.Args[0] is the binary again, so a test
	// can run itself as a child).
	wasm := buildStdWasm(t, filepath.Join(testWd, armWindowDir), defaultStd)
	// run runs the fixture with env and args and returns its report.
	run := func(t *testing.T, env map[string]string, args ...string) (int, string, *execReport) {
		t.Helper()
		rc, out, rep := runExec(t, armWindowDir, wasm, env, args...)
		return rc, out, rep
	}
	// want checks the rollup of the test called name.
	want := func(t *testing.T, rep *execReport, out string, name, roll string) *execTest {
		t.Helper()
		tt := testByName(rep, name)
		if tt == nil {
			t.Fatalf("%s: no record for the test\n%s", name, out)
		}
		if tt.Rollup != roll {
			t.Errorf("%s: rollup %s, want %s\n%s", name, tt.Rollup, roll, out)
		}
		return tt
	}
	// wantRC checks the exit code of a run whose every test has one verdict.
	wantRC := func(t *testing.T, rc int, want int, out string) {
		t.Helper()
		if rc != want {
			t.Errorf("rc=%d, want %d\n%s", rc, want, out)
		}
	}
	probe := func() map[string]string {
		return map[string]string{"MANGOSIM_FAULTS": "probe", "MANGOSIM_SEEDS": "1:12", "MANGOSIM_J": "4"}
	}

	// Bug 1. TestPlain is the control: each of the three others runs the same
	// server and round trip, so each is fault-fail, its window open until
	// its own framed verdict.
	t.Run("bug1_stderr_tee_echo_never_disarm", func(t *testing.T) {
		rc, out, rep := run(t, probe(), "-test.run=^(TestPlain|TestSelfExecTee|TestSelfExecCombinedEcho|TestStderrDisarm)$")
		for _, name := range []string{"TestPlain", "TestSelfExecTee", "TestSelfExecCombinedEcho", "TestStderrDisarm"} {
			want(t, rep, out, name, rollFaultFail)
		}
		wantRC(t, rc, 1, out)
	})

	// Bug 2, case 1A (fail-open): TestMain's banner with no newline joins
	// the line of the first frame; the frame still arms the window.
	t.Run("bug2_frame_after_banner_arms", func(t *testing.T) {
		rc, out, rep := run(t, probe(), "-test.run=^(TestPlain|TestNoNLArm)$")
		want(t, rep, out, "TestPlain", rollFaultFail)
		want(t, rep, out, "TestNoNLArm", rollFaultFail)
		wantRC(t, rc, 1, out)
	})

	// Bug 2, cases 1B, 1C and 1D (false alarm): clean tests whose verdict
	// frame joins a line the test left unterminated. The window closes at
	// that verdict, before TestMain's teardown disk op (EIO under the disk
	// profile with MANGOSIM_FAULTS_MIN=1), before TestMain's close of its
	// server (a prober still open hangs it), and before the next test under
	// MANGOSIM_WHOLE=1.
	t.Run("bug2_frame_after_dot_disarms", func(t *testing.T) {
		disk := func() map[string]string {
			return map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULTS_MIN": "1", "MANGOSIM_SEEDS": "1:4"}
		}
		rc, out, rep := run(t, disk(), "-test.run=^(TestNoNLDisarmDisk|TestNoNLSub)$")
		want(t, rep, out, "TestNoNLDisarmDisk", rollStablePass)
		want(t, rep, out, "TestNoNLSub", rollStablePass)
		wantRC(t, rc, 0, out)
		whole := disk()
		whole["MANGOSIM_WHOLE"] = "1"
		rc, out, rep = run(t, whole, "-test.run=^TestWholeNoNL[12]$")
		want(t, rep, out, "(whole binary)", rollStablePass)
		wantRC(t, rc, 0, out)
		rc, out, rep = run(t, probe(), "-test.run=^TestNoNLDisarmProbe$")
		want(t, rep, out, "TestNoNLDisarmProbe", rollStablePass)
		wantRC(t, rc, 0, out)
	})

	// Bug 3: the fast parallel test's verdict leaves the slow one's run
	// open, so the whole binary is fault-fail as the slow test is alone.
	t.Run("bug3_parallel_whole_stays_armed", func(t *testing.T) {
		env := probe()
		env["MANGOSIM_WHOLE"] = "1"
		rc, out, rep := run(t, env, "-test.run=^TestPar(Fast|SlowBuggy)$", "-test.parallel=2")
		want(t, rep, out, "(whole binary)", rollFaultFail)
		wantRC(t, rc, 1, out)
	})

	// Bug 4: a passing benchmark's window closes before TestMain's teardown
	// disk op, and a benchmark failing at b.N > 1 under -cpu=2 closes at
	// processBench's "--- FAIL: BenchmarkFailN2-2".
	t.Run("bug4_benchmarks_disarm", func(t *testing.T) {
		disk := func() map[string]string {
			return map[string]string{"MANGOSIM_WHOLE": "1", "MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULTS_MIN": "1", "MANGOSIM_SEEDS": "1:2"}
		}
		rc, out, rep := run(t, disk(), "-test.run=^$", "-test.bench=^BenchmarkClean$", "-test.benchtime=1x")
		want(t, rep, out, "(whole binary)", rollStablePass)
		wantRC(t, rc, 0, out)
		rc, out, rep = run(t, disk(), "-test.run=^$", "-test.bench=^BenchmarkFailN2$", "-test.benchtime=10x", "-test.cpu=2")
		tt := want(t, rep, out, "(whole binary)", rollStableFail)
		wantRC(t, rc, 1, out)
		if len(tt.Seeds) == 0 || tt.Seeds[0].Trace == "" {
			t.Fatalf("BenchmarkFailN2: no recorded trace\n%s", out)
		}
		tb, err := os.ReadFile(tt.Seeds[0].Trace)
		if err != nil {
			t.Fatalf("read trace: %v", err)
		}
		tr := string(tb)
		if n := strings.Count(tr, "sim   faults armed"); n != 1 {
			t.Errorf("BenchmarkFailN2: faults armed count=%d, want 1\n%s", n, tr)
		}
		if n := strings.Count(tr, "sim   faults disarmed"); n != 1 {
			t.Errorf("BenchmarkFailN2: faults disarmed count=%d, want 1\n%s", n, tr)
		}
		failIdx, disIdx := strings.Index(tr, "--- FAIL: BenchmarkFailN2-2"), strings.Index(tr, "sim   faults disarmed")
		if failIdx < 0 || disIdx < failIdx {
			t.Errorf("BenchmarkFailN2: disarmed at %d, want after its verdict at %d\n%s", disIdx, failIdx, tr)
		}
	})
}
