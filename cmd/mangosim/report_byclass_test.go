package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// byClassRecordings are the two recorded mangosim exec runs the -by-class
// pins go over, each built once per test binary (the report tests run at
// -count=20); removeByClassFixture deletes them from TestMain.
//
//   - byClassCl: the classify fixture (testdata/exec/classify) over seeds
//     1:12: a stable pass (TestPass), a fail at every seed (TestFail,
//     TestExec, TestNetwork, TestPanic), a skip at every seed (TestSkip) and
//     a wall timeout at every seed (TestBusy), so at least two fail classes,
//     a stable pass, a block whose runs wrote no trace and 12-seed blocks.
//   - byClassFt: the faults fixture (testdata/exec/faults) under
//     MANGOSIM_FAULTS=disk over seeds 1:12: fault-fails at the seeds whose
//     draw injected a disk fault, whose counts differ between tests, so the
//     largest-first order is pinned by the recording and not only by the
//     tie-breaks, and a stable pass (TestNoIO).
var (
	byClassCl byClassRecording
	byClassFt byClassRecording
)

// byClassRecording is one recorded run: the exec out directory of the
// package it recorded, built on first use.
type byClassRecording struct {
	once sync.Once
	dir  string // the temporary directory holding the recording
	out  string // the package's exec out directory, the one holding report.json
	err  error
}

func removeByClassFixture() {
	for _, r := range []*byClassRecording{&byClassCl, &byClassFt} {
		if r.dir != "" {
			os.RemoveAll(r.dir)
		}
	}
}

// outDir records the run once and returns the package's exec out directory.
func (r *byClassRecording) outDir(t *testing.T, record func(t *testing.T, dir string) (string, error)) string {
	t.Helper()
	r.once.Do(func() {
		d, err := os.MkdirTemp("", "mangosim-byclass-fixture-")
		if err != nil {
			r.err = err
			return
		}
		r.dir = d
		r.out, r.err = record(t, d)
	})
	if r.err != nil {
		t.Fatal(r.err)
	}
	return r.out
}

// recordByClass builds the wasip1 test binary of the fixture package dir,
// runs it under mangosim exec with env, and returns the package's exec out
// directory, whose report.json the summary reads.
func recordByClass(t *testing.T, dir, pkgDir string, env map[string]string) (string, error) {
	wasm := filepath.Join(dir, filepath.Base(pkgDir)+".test.wasm")
	cmd := exec.Command("go", "test", "-c", "-o", wasm, ".")
	cmd.Dir = pkgDir
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go test -c: %v\n%s", err, b)
	}
	out := filepath.Join(dir, "out")
	env["MANGOSIM_OUT"] = out
	t.Chdir(pkgDir)
	var so, se bytes.Buffer
	rc := execMain([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s"}, func(k string) string { return env[k] }, &so, &se)
	if rc != 1 {
		return "", fmt.Errorf("recording: mangosim exec exited %d, want 1\n%s%s", rc, so.String(), se.String())
	}
	if !filepath.IsAbs(pkgDir) {
		return "", fmt.Errorf("pkgDir %s is not absolute", pkgDir)
	}
	modRoot, pkg, _ := execPackage(pkgDir)
	d, err := execOutDir(out, modRoot, pkgDir, pkg, false)
	if err != nil {
		return "", err
	}
	return d, nil
}

// recordByClassCl is byClassCl's recording: the classify fixture over seeds
// 1:12, with the wall timeout at 3s so TestBusy's seeds stop quickly.
func recordByClassCl(t *testing.T, dir string) (string, error) {
	pkgDir := filepath.Join(testWd, classifyDir)
	return recordByClass(t, dir, pkgDir, map[string]string{
		"MANGOSIM_SEEDS": "1:12", "MANGOSIM_J": "4", "MANGOSIM_TIMEOUT": "3s",
	})
}

// recordByClassFt is byClassFt's recording: the faults fixture under disk
// faults, seeds 1:12. MANGOSIM_FAULT_RATE=1 pins the recorded scenario: the
// pin is about which tests fail how often at rate 1 (blocks of 4, 3 and 2
// seeds), and unset now draws a rate per seed (TestExecFaultRateDrawTable).
func recordByClassFt(t *testing.T, dir string) (string, error) {
	pkgDir := filepath.Join(testWd, faultsDir)
	return recordByClass(t, dir, pkgDir, map[string]string{
		"MANGOSIM_SEEDS": "1:12", "MANGOSIM_J": "4", "MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULT_RATE": "1",
	})
}

// byClassBlockOut is one block of a -by-class summary, as its printed lines
// say it.
type byClassBlockOut struct {
	test   string // the test's display name
	class  string // the block's seed class
	n      int    // how many seeds of the test the class has
	replay string // the printed replay command; "none (the class's runs wrote no trace)" when none
}

// byClassParse reads a summary's blocks back out of what printByClass wrote,
// in printed order.
func byClassParse(t *testing.T, summary string) []byClassBlockOut {
	t.Helper()
	var out []byClassBlockOut
	for l := range strings.SplitSeq(summary, "\n") {
		if rest, ok := strings.CutPrefix(l, "mangosim report:     replay: "); ok {
			if len(out) == 0 {
				t.Fatalf("a replay line before any block:\n%s", summary)
			}
			out[len(out)-1].replay = rest
			continue
		}
		if strings.HasPrefix(l, "mangosim report:     ") {
			continue // a block's seeds: line
		}
		rest, ok := strings.CutPrefix(l, "mangosim report:   ")
		if !ok {
			continue
		}
		head, counts, _ := strings.Cut(rest, ": ")
		class, test, _ := strings.Cut(head, " ")
		nPart, _, _ := strings.Cut(counts, " of")
		n, err := strconv.Atoi(nPart)
		if class == "" || test == "" || err != nil {
			t.Fatalf("block line %q does not read as class, test and count:\n%s", l, summary)
		}
		out = append(out, byClassBlockOut{test: test, class: class, n: n})
	}
	return out
}

// TestReportByClassRecorded pins the -by-class summary over a recorded
// report: the classify fixture over seeds 1:12. Its report holds a stable
// pass (TestPass), a fail at every seed (TestFail, TestExec, TestNetwork,
// TestPanic), a skip at every seed (TestSkip) and a wall timeout at every
// seed (TestBusy), so at least two fail classes pin that the summary is by
// class, the stable pass pins that it is named in no block, the 12-seed
// blocks pin the seed-list cut, and TestBusy's block pins the no-trace
// replay line. Every block holds 12 seeds, so the printed order here is the
// test-name tie-break; the counts differ between blocks only in
// TestReportByClassFaults.
func TestReportByClassRecorded(t *testing.T) {
	pinByClass(t, byClassCl.outDir(t, recordByClassCl), "byclass.golden", byClassPinOpts{
		stablePass:    "TestPass", // named in no block
		minClasses:    2,          // fail, inconclusive and timeout all appear
		overSeedBlock: 10,         // a block over 10 seeds exists, so the seed-list cut is pinned
	})
}

// TestReportByClassFaults pins the same summary over a recording whose block
// counts differ: the faults fixture under MANGOSIM_FAULTS=disk, seeds 1:12,
// whose tests fault-fail at 4, 3 and 2 seeds of 12, so the largest-first
// order is pinned by the recording (an order that sorted the other way would
// print TestIgnoresWriteErrors's 2-seed block first) and not only by the
// tie-breaks TestReportByClassRecorded exercises.
func TestReportByClassFaults(t *testing.T) {
	pinByClass(t, byClassFt.outDir(t, recordByClassFt), "byclass-faults.golden", byClassPinOpts{
		stablePass:     "TestNoIO", // named in no block
		distinctCounts: 2,          // the blocks hold 4, 3 and 2 seeds, so the order is load-bearing here
	})
}

// byClassPinOpts are the floors of one recording's pin: what the recorded
// report is known to hold, so the pin can demand it.
type byClassPinOpts struct {
	stablePass     string // the stable pass test that must be named in no block
	minClasses     int    // the least number of distinct fail classes the summary must show; 0 = no floor
	overSeedBlock  int    // a block over this many seeds must exist, so the seed-list cut is pinned; 0 = no floor
	distinctCounts int    // the least number of distinct block seed counts, for the order to be load-bearing; 0 = no floor
}

// pinByClass is the pin over one recorded report: the summary is the same
// from the out directory and from its report.json, matches its golden file
// (rewritten by MANGOSIM_UPDATE_GOLDEN=1), and holds no block of the stable
// pass, block counts that never grow, the recording's floors, and a replay
// command that reproduces the failure.
func pinByClass(t *testing.T, out, goldenName string, o byClassPinOpts) {
	t.Helper()
	var so, se bytes.Buffer
	if rc := reportCmd([]string{"-by-class", out}, &so, &se); rc != 0 || se.Len() > 0 {
		t.Fatalf("mangosim report -by-class %s: rc %d, stderr %q; want 0 and none\n%s", out, rc, se.String(), so.String())
	}
	// The same summary from the report.json path.
	var so2, se2 bytes.Buffer
	if rc := reportCmd([]string{"-by-class", filepath.Join(out, "report.json")}, &so2, &se2); rc != 0 || se2.Len() > 0 || so2.String() != so.String() {
		t.Fatalf("the report.json path gives another summary: rc %d, stderr %q\n%s", rc, se2.String(), so2.String())
	}
	got := strings.ReplaceAll(so.String(), out, "$OUT")
	golden := filepath.Join(testWd, "testdata", "exec", goldenName)
	if os.Getenv("MANGOSIM_UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("summary differs from %s:\n got:\n%s\nwant:\n%s", golden, got, want)
	}
	// The pin's shape, checked whatever the golden says: at least two fail
	// classes, the stable pass in no block, seed counts that never grow and
	// (when the recording's blocks differ in size) that take more than one
	// value, and a block over 10 seeds.
	blocks := byClassParse(t, so.String())
	if len(blocks) < 2 {
		t.Fatalf("the summary shows %d blocks, want at least two\n%s", len(blocks), so.String())
	}
	var classes []string
	counts := make([]int, 0, len(blocks))
	for i, b := range blocks {
		if i > 0 && b.n > counts[i-1] {
			t.Errorf("block %d (%s %s) has %d seeds, more than the block before it (%d): not largest first", i, b.class, b.test, b.n, counts[i-1])
		}
		if !slices.Contains(classes, b.class) {
			classes = append(classes, b.class)
		}
		counts = append(counts, b.n)
	}
	if o.minClasses > 0 && len(classes) < o.minClasses {
		t.Errorf("the summary shows %d classes (%v), want at least %d", len(classes), classes, o.minClasses)
	}
	if slices.Contains(classes, clsPass) {
		t.Errorf("a pass block is printed:\n%s", so.String())
	}
	if strings.Contains(so.String(), o.stablePass) {
		t.Errorf("the stable pass %s is named in the summary:\n%s", o.stablePass, so.String())
	}
	if o.distinctCounts > 0 {
		if n := len(slices.Compact(slices.Sorted(slices.Values(counts)))); n < o.distinctCounts {
			t.Errorf("the blocks hold %d distinct seed counts (%v), want at least %d for the order to be load-bearing", n, counts, o.distinctCounts)
		}
	}
	if o.overSeedBlock > 0 && slices.IndexFunc(blocks, func(b byClassBlockOut) bool { return b.n > o.overSeedBlock }) < 0 {
		t.Errorf("no block holds more than %d seeds; the seed-list cut is not pinned:\n%s", o.overSeedBlock, so.String())
	}
	// The first replay command of the summary, run as printed: the failure
	// reproduces (exit 1, an identical trace), so the printed command works.
	line := ""
	for l := range strings.SplitSeq(so.String(), "\n") {
		if p, ok := strings.CutPrefix(l, "mangosim report:     replay: "); ok && strings.HasPrefix(p, "mangosim replay ") {
			line = strings.TrimPrefix(p, "mangosim replay ")
			break
		}
	}
	if line == "" {
		t.Fatalf("no replay command in the summary:\n%s", so.String())
	}
	if _, err := os.Stat(line); err != nil {
		t.Errorf("the summary's replay command names %s: %v", line, err)
	}
	var rso, rse bytes.Buffer
	if rc, _ := replayFile(line, "", "", &rso, &rse); rc != 1 || !strings.Contains(rso.String(), "identical trace") {
		t.Errorf("mangosim replay %s: rc %d, want 1 and an identical trace\n%s%s", line, rc, rso.String(), rse.String())
	}
}

// byClassReport writes rep as a report.json in a new temporary directory and
// returns its path, so a block test goes through the file readExecReport
// reads, not straight into the printer.
func byClassReport(t *testing.T, rep *execReport) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "report.json")
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// byClassSeed is one seed record of a block test's report.
func byClassSeed(test string, seed uint64, class, reason, replay string) execRecord {
	return execRecord{Test: test, Seed: seed, Class: class, Reason: reason, Replay: replay}
}

// TestReportByClassBlocks pins the printer's edges the recorded report does
// not reach: more than 10 seeds, a class whose runs wrote no trace, a
// block's own replay over the test-level one, an unknown class, pass seeds
// and the stable pass in no block, the tie-break order, and a block whose
// reason is empty.
func TestReportByClassBlocks(t *testing.T) {
	rep := &execReport{Package: "example.com/pkg", Exit: 1}
	// TestPass is a stable pass: named in no block.
	rep.Tests = append(rep.Tests, execTest{
		Name: "TestPass", Rollup: rollStablePass,
		Seeds: []execRecord{byClassSeed("TestPass", 1, clsPass, "", ""), byClassSeed("TestPass", 2, clsPass, "", "")},
	})
	// TestA fails at 12 seeds: the seed list is cut at 10, with the count.
	a := execTest{Name: "TestA", Rollup: rollStableFail, Replay: "mangosim replay /out/TestA/1/trace.txt"}
	for s := uint64(1); s <= 12; s++ {
		a.Seeds = append(a.Seeds, byClassSeed("TestA", s, clsFail, "exit 1 after --- FAIL", fmt.Sprintf("mangosim replay /out/TestA/%d/trace.txt", s)))
	}
	rep.Tests = append(rep.Tests, a)
	// TestC fails only under faults at seeds 4 and 5 (its own replays, not
	// the test-level one, which names the first seed that recorded any), and
	// has one seed of a class this build does not know, with no reason and
	// no replay.
	rep.Tests = append(rep.Tests, execTest{
		Name: "TestC", Rollup: rollFaultFail, Replay: "mangosim replay /out/TestC/1/trace.txt",
		Seeds: []execRecord{
			byClassSeed("TestC", 1, clsPass, "", ""),
			byClassSeed("TestC", 2, clsPass, "", ""),
			byClassSeed("TestC", 3, clsPass, "", ""),
			byClassSeed("TestC", 4, clsFaultFail, "fails under faults (1 disk-EIO injected), passes with faults off at this seed", "mangosim replay /out/TestC/4/trace.txt"),
			byClassSeed("TestC", 5, clsFaultFail, "fails under faults (1 disk-EIO injected), passes with faults off at this seed", "mangosim replay /out/TestC/5/trace.txt"),
			byClassSeed("TestC", 6, "warp", "", ""),
		},
	})
	// TestB is flaky: two fail seeds with their own replays and one timeout,
	// whose runs wrote no trace.
	rep.Tests = append(rep.Tests, execTest{
		Name: "TestB", Rollup: rollFlaky,
		Seeds: []execRecord{
			byClassSeed("TestB", 1, clsFail, "exit 1 after --- FAIL", "mangosim replay /out/TestB/1/trace.txt"),
			byClassSeed("TestB", 2, clsFail, "exit 1 after --- FAIL", "mangosim replay /out/TestB/2/trace.txt"),
			byClassSeed("TestB", 3, clsTimeout, "virtual time reached MANGOSIM_VIRTUAL_LIMIT (1s) with the test still running", ""),
		},
	})
	// TestD is inconclusive at two seeds with no replay: a tie with TestB's
	// fail block, ordered by test name after it.
	rep.Tests = append(rep.Tests, execTest{
		Name: "TestD", Rollup: rollInconclusive,
		Seeds: []execRecord{byClassSeed("TestD", 7, clsInconclusive, "t.Skip: deliberately skipped", ""), byClassSeed("TestD", 8, clsInconclusive, "t.Skip: deliberately skipped", "")},
	})
	// TestE fails at two seeds whose records the report lists out of seed
	// order: the block's reason and replay are still the lowest seed's.
	rep.Tests = append(rep.Tests, execTest{
		Name: "TestE", Rollup: rollStableFail,
		Seeds: []execRecord{
			byClassSeed("TestE", 9, clsFail, "exit 9 after --- FAIL", "mangosim replay /out/TestE/9/trace.txt"),
			byClassSeed("TestE", 3, clsFail, "exit 3 after --- FAIL", "mangosim replay /out/TestE/3/trace.txt"),
		},
	})
	var so, se bytes.Buffer
	if rc := reportCmd([]string{"-by-class", byClassReport(t, rep)}, &so, &se); rc != 0 || se.Len() > 0 {
		t.Fatalf("rc %d, stderr %q; want 0 and none", rc, se.String())
	}
	want := strings.Join([]string{
		"mangosim report: example.com/pkg: 5 of 6 tests not stable-pass, exit 1",
		"mangosim report:   fail TestA: 12 of 12 seeds: exit 1 after --- FAIL",
		"mangosim report:     seeds: 1 2 3 4 5 6 7 8 9 10 ... (12)",
		"mangosim report:     replay: mangosim replay /out/TestA/1/trace.txt",
		"mangosim report:   fail TestB: 2 of 3 seeds: exit 1 after --- FAIL",
		"mangosim report:     seeds: 1 2",
		"mangosim report:     replay: mangosim replay /out/TestB/1/trace.txt",
		"mangosim report:   fault-fail TestC: 2 of 6 seeds: fails under faults (1 disk-EIO injected), passes with faults off at this seed",
		"mangosim report:     seeds: 4 5",
		"mangosim report:     replay: mangosim replay /out/TestC/4/trace.txt",
		"mangosim report:   inconclusive TestD: 2 of 2 seeds: t.Skip: deliberately skipped",
		"mangosim report:     seeds: 7 8",
		"mangosim report:     replay: none (the class's runs wrote no trace)",
		"mangosim report:   fail TestE: 2 of 2 seeds: exit 3 after --- FAIL",
		"mangosim report:     seeds: 3 9",
		"mangosim report:     replay: mangosim replay /out/TestE/3/trace.txt",
		"mangosim report:   timeout TestB: 1 of 3 seeds: virtual time reached MANGOSIM_VIRTUAL_LIMIT (1s) with the test still running",
		"mangosim report:     seeds: 3",
		"mangosim report:     replay: none (the class's runs wrote no trace)",
		"mangosim report:   warp TestC: 1 of 6 seeds",
		"mangosim report:     seeds: 6",
		"mangosim report:     replay: none (the class's runs wrote no trace)",
		"",
	}, "\n")
	if so.String() != want {
		t.Errorf("summary:\n%s\nwant:\n%s", so.String(), want)
	}
}

// TestReportByClassUnsupported: a run that ran no test names why instead of
// a count, and prints no block. A clean run (every test a stable pass) is
// named in the head line and prints no block either: the summary must not
// invent a failure from a report that holds none.
func TestReportByClassUnsupported(t *testing.T) {
	for _, tc := range []struct {
		name string
		rep  *execReport
		want string
	}{
		{"no test ran", &execReport{Package: "example.com/pkg", Exit: 3, Unsupported: "docker: imports github.com/docker/docker/client"}, "mangosim report: example.com/pkg: no test ran: docker: imports github.com/docker/docker/client, exit 3\n"},
		{"no tests in the report", &execReport{Package: "example.com/pkg", Exit: 0}, "mangosim report: example.com/pkg: no tests in the report, exit 0\n"},
		{"every test a stable pass", &execReport{Package: "example.com/pkg", Exit: 0, Tests: []execTest{
			{Name: "TestA", Rollup: rollStablePass, Seeds: []execRecord{byClassSeed("TestA", 1, clsPass, "", ""), byClassSeed("TestA", 2, clsPass, "", "")}},
			{Name: "TestB", Rollup: rollStablePass, Seeds: []execRecord{byClassSeed("TestB", 1, clsPass, "", "")}},
		}}, "mangosim report: example.com/pkg: 0 of 2 tests not stable-pass, exit 0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var so, se bytes.Buffer
			if rc := reportCmd([]string{"-by-class", byClassReport(t, tc.rep)}, &so, &se); rc != 0 || se.Len() > 0 {
				t.Fatalf("rc %d, stderr %q; want 0 and none", rc, se.String())
			}
			if so.String() != tc.want {
				t.Errorf("summary:\n%s\nwant:\n%s", so.String(), tc.want)
			}
		})
	}
}

// TestReportByClassRefuses: a missing file, a directory without report.json,
// and a file that is not a mangosim exec report (empty, not JSON, a JSON
// array, an object without a package) are all exit 2 with a message on
// stderr and nothing on stdout: the summary fails closed on what it cannot
// read as a report.
func TestReportByClassRefuses(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.json")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	notJSON := filepath.Join(dir, "notjson.json")
	if err := os.WriteFile(notJSON, []byte("nonsense"), 0o644); err != nil {
		t.Fatal(err)
	}
	array := filepath.Join(dir, "array.json")
	if err := os.WriteFile(array, []byte("[1,2]"), 0o644); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(dir, "foreign.json")
	if err := os.WriteFile(foreign, []byte(`{"name":"other tool"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	noPackage := filepath.Join(dir, "nopackage.json")
	if err := os.WriteFile(noPackage, []byte(`{"package":"","exit":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, arg, wantErr string
	}{
		{"missing file", filepath.Join(dir, "absent.json"), "no such file or directory"},
		{"directory without report.json", dir, "holds no report.json"},
		{"empty file", empty, "not a mangosim exec report"},
		{"not JSON", notJSON, "not a mangosim exec report"},
		{"a JSON array", array, "not a mangosim exec report"},
		{"another tool's JSON", foreign, "has no package field"},
		{"an empty package", noPackage, "has no package field"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var so, se bytes.Buffer
			if rc := reportCmd([]string{"-by-class", tc.arg}, &so, &se); rc != 2 {
				t.Errorf("rc %d, want 2\nstdout:\n%s\nstderr:\n%s", rc, so.String(), se.String())
			}
			if so.Len() > 0 {
				t.Errorf("stdout is not empty:\n%s", so.String())
			}
			if !strings.Contains(se.String(), tc.wantErr) {
				t.Errorf("stderr %q does not name %q", se.String(), tc.wantErr)
			}
		})
	}
}

// TestReportByClassFlags: -by-class takes no flag of the bundle mode, wants
// exactly one argument naming a report, and -by-class=false is the bundle
// mode again.
func TestReportByClassFlags(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"with -o", []string{"-by-class", "-o", "out", "report.json"}, "drop -o"},
		{"with -repo", []string{"-by-class", "-repo", "https://example.com/x", "report.json"}, "drop -repo"},
		{"with -commit", []string{"-by-class", "-commit", strings.Repeat("a", 40), "report.json"}, "drop -commit"},
		{"with -analysis", []string{"-by-class", "-analysis", "a.txt", "report.json"}, "drop -analysis"},
		{"no argument", []string{"-by-class"}, "want one report.json or exec out directory"},
		{"two arguments", []string{"-by-class", "a.json", "b.json"}, "want one report.json or exec out directory"},
		{"the flag after the argument", []string{"a.json", "-by-class", "-o", "out"}, "drop -o"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var so, se bytes.Buffer
			if rc := reportCmd(tc.args, &so, &se); rc != 2 {
				t.Errorf("mangosim report %v: rc %d, want 2\nstdout:\n%s\nstderr:\n%s", tc.args, rc, so.String(), se.String())
			}
			if !strings.Contains(se.String(), tc.wantErr) {
				t.Errorf("stderr does not name %q:\n%s", tc.wantErr, se.String())
			}
			if !strings.Contains(se.String(), "usage: mangosim report [-o DIR] [-repo URL] [-commit SHA] [-analysis FILE] TRACE") || !strings.Contains(se.String(), "       mangosim report -by-class REPORT") {
				t.Errorf("stderr does not hold the usage of both modes:\n%s", se.String())
			}
		})
	}
	// -by-class=false is the bundle mode: its one argument would be a trace,
	// and the refusal says so.
	var so, se bytes.Buffer
	if rc := reportCmd([]string{"-by-class=false"}, &so, &se); rc != 2 || !strings.Contains(se.String(), "want one trace") {
		t.Errorf("mangosim report -by-class=false: rc %d, stderr %q; want 2 naming a trace", rc, se.String())
	}
	// The bundle mode still refuses its own argument-less form the same way.
	so.Reset()
	se.Reset()
	if rc := reportCmd(nil, &so, &se); rc != 2 || !strings.Contains(se.String(), "want one trace") {
		t.Errorf("mangosim report: rc %d, stderr %q; want 2 naming a trace", rc, se.String())
	}
	// -h holds both usage lines and the flag.
	so.Reset()
	se.Reset()
	if rc := reportCmd([]string{"-h"}, &so, &se); rc != 2 || so.Len() > 0 {
		t.Errorf("mangosim report -h: rc %d, stdout %q; want 2 and none", rc, so.String())
	}
	for _, want := range []string{
		"       mangosim report -by-class REPORT",
		"  -by-class\n    \tprint the recorded exec run's failures by class and reason",
	} {
		if !strings.Contains(se.String(), want) {
			t.Errorf("mangosim report -h does not hold %q:\n%s", want, se.String())
		}
	}
	// A missing trace still goes to the bundle mode when -by-class is not
	// given: its refusal names the trace, with no -by-class word.
	so.Reset()
	se.Reset()
	if rc := reportCmd([]string{"missing-trace.txt"}, &so, &se); rc != 2 || !strings.Contains(se.String(), "missing-trace.txt") || strings.Contains(se.String(), "-by-class") {
		t.Errorf("mangosim report missing-trace.txt: rc %d, stderr %q; want 2 naming the trace with no -by-class word", rc, se.String())
	}
}
