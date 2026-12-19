package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/diag"
	"go.escoza.com/mangosim/host"
)

const (
	boundaryDir = "../../examples/boundary"
	// nativeTagGOFLAGS is the reader's own GOFLAGS the nativetag fixture's
	// run records (MANGOSIM_ENV_USER_GOFLAGS): the tag its test exists
	// under, and a second field, so a command that spells the variable
	// instead of the value builds nothing in a shell without the variable.
	nativeTagGOFLAGS = "-tags=nativetag -mod=mod"
	// nativeGoMod is the go.mod of every small fixture (nativeFixture): no
	// dependencies, so it builds without the network.
	nativeGoMod = "module m\n\ngo 1.26.0\n"
)

// nativeFixture writes a small fixture module into a fresh temp directory
// (the repo holds none of these): files is its file set by name, subpaths
// included, and it returns the directory.
func nativeFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, src := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// nativeFailFiles is the fixture whose test fails on every seed under
// mangosim exec and on every native run.
var nativeFailFiles = map[string]string{
	"go.mod": nativeGoMod,
	"nativefail_test.go": `package m

import "testing"

func TestAlwaysFails(t *testing.T) { t.Fatal("deliberate failure") }
`,
}

// nativeSubFiles is the fixture whose test fails through a subtest whose
// name holds a space and a single quote, so the printed -run pattern must
// survive both in the shell.
var nativeSubFiles = map[string]string{
	"go.mod": nativeGoMod,
	"nativesub_test.go": `package m

import "testing"

func TestOuter(t *testing.T) {
	t.Run("it's fine", func(t *testing.T) { t.Fatal("deliberate failure") })
}
`,
}

// nativeSpaceFiles is a fixture module whose directory holds a space, so the
// printed cd must quote it or the pasted command runs somewhere else. Its
// test fails under the simulator and passes natively. The files sit under
// the "nativespace mod" subdirectory of nativeFixture's temp directory, and
// nativeSpaceDir returns that subdirectory.
var nativeSpaceFiles = map[string]string{
	"nativespace mod/go.mod": "module example.com/nativespace\n\ngo 1.26.0\n",
	"nativespace mod/nativespace_test.go": `package nativespace

import (
	"runtime"
	"testing"
)

func TestSimOnly(t *testing.T) {
	if runtime.GOOS == "wasip1" {
		t.Fatal("fails under the simulator only")
	}
}
`,
}

// nativeSpaceDir is the module directory of nativeSpaceFiles: the one with
// the space in its name.
func nativeSpaceDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(nativeFixture(t, nativeSpaceFiles), "nativespace mod")
}

// nativeTagFiles is the fixture whose test exists only under the nativetag
// build tag, the reader's own GOFLAGS tag: the exec run's binary was built
// with it, and the printed command must carry the recorded value or the
// native build finds no test.
var nativeTagFiles = map[string]string{
	"go.mod": nativeGoMod,
	"nativetag_test.go": `//go:build nativetag

package m

import (
	"runtime"
	"testing"
)

func TestTagged(t *testing.T) {
	if runtime.GOOS == "wasip1" {
		t.Fatal("fails under the simulator only")
	}
}
`,
}

// nativeHiddenFiles is the fixture whose test exists only in the wasip1
// build: the native build has a test file (so the binary builds) but the
// -run pattern names no test in it, and `go test` exits 0 all the same.
var nativeHiddenFiles = map[string]string{
	"go.mod": nativeGoMod,
	"hidden_test.go": `//go:build wasip1

package m

import "testing"

func TestHidden(t *testing.T) { t.Fatal("deliberate failure") }
`,
	"native_test.go": `//go:build !wasip1

package m

import "testing"

func TestNativePass(t *testing.T) {}
`,
}

// nativeSkipFiles is the fixture whose test skips itself natively and fails
// under the simulator: a pass by the exit code that is no pass at all.
var nativeSkipFiles = map[string]string{
	"go.mod": nativeGoMod,
	"nativeskip_test.go": `package m

import (
	"runtime"
	"testing"
)

func TestNativeSkip(t *testing.T) {
	if runtime.GOOS != "wasip1" {
		t.Skip("skips itself natively")
	}
	t.Fatal("deliberate failure")
}
`,
}

// nativeVendoredFiles is a fixture module that vendors its dependency, so
// the pasted command builds from the vendor tree with no -mod flag.
var nativeVendoredFiles = map[string]string{
	"go.mod":                        "module example.com/nativevendored\n\ngo 1.26.0\n\nrequire example.com/dep v1.0.0\n",
	"vendor/modules.txt":            "# example.com/dep v1.0.0\n## explicit; go 1.26.0\nexample.com/dep\n",
	"vendor/example.com/dep/dep.go": "package dep\n\nfunc Name() string { return \"dep\" }\n",
	"nativevendored_test.go": `package nativevendored

import (
	"runtime"
	"testing"

	"example.com/dep"
)

func TestSimOnlyVendored(t *testing.T) {
	if runtime.GOOS == "wasip1" {
		t.Fatal("fails under the simulator only")
	}
	if dep.Name() == "" {
		t.Fatal("the vendored dependency answered nothing")
	}
}
`,
}

// Every fixture test in this file has its own name: premerge.sh reads the test
// names of this package from the source, raw strings included, and refuses a
// name it finds twice.

// nativeBrokenFiles is the fixture that builds for wasip1 and not natively:
// the native-only file names an undefined identifier, so the wasip1 build
// the exec run runs is green and the native build fails.
var nativeBrokenFiles = map[string]string{
	"go.mod": nativeGoMod,
	"nat.go": `//go:build !wasip1

package m

var _ = notDefined
`,
	"nativebroken_test.go": `package m

import (
	"runtime"
	"testing"
)

func TestSimOnlyBroken(t *testing.T) {
	if runtime.GOOS == "wasip1" {
		t.Fatal("fails under the simulator only")
	}
}
`,
}

// nativeSlowFiles is the fixture whose test passes natively, slowly: the
// per-test wall limit of MANGOSIM_NATIVE stops it with runs left.
var nativeSlowFiles = map[string]string{
	"go.mod": nativeGoMod,
	"nativeslow_test.go": `package m

import (
	"testing"
	"time"
)

func TestSleepOvershoots(t *testing.T) {
	const d = 2 * time.Second
	start := time.Now()
	time.Sleep(d)
	if !time.Now().After(start.Add(d)) {
		t.Fatalf("time.Sleep(%s) returned at exactly start+%s", d, d)
	}
}
`,
}

// nativeCapFiles is the fixture whose five tests all fail on every seed, so
// the summary's three native lines give way to the one line that counts the
// rest.
var nativeCapFiles = map[string]string{
	"go.mod": nativeGoMod,
	"nativecap_test.go": `package m

import "testing"

func TestA(t *testing.T) { t.Fatal("deliberate failure") }
func TestB(t *testing.T) { t.Fatal("deliberate failure") }
func TestC(t *testing.T) { t.Fatal("deliberate failure") }
func TestD(t *testing.T) { t.Fatal("deliberate failure") }
func TestE(t *testing.T) { t.Fatal("deliberate failure") }
`,
}

// nativeLineRE is the native command line of the summary, its prefix
// stripped: only command lines match (the "failed X of N runs" result and
// the count of the tests past three do not).
var nativeLineRE = regexp.MustCompile(`(?m)^mangosim exec:     native: (cd .+)$`)

// nativeLineOf is the first native command line printed in out, and whether
// one was.
func nativeLineOf(t *testing.T, out string) (string, bool) {
	t.Helper()
	m := nativeLineRE.FindStringSubmatch(out)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// nativeLines is every native command line printed in out.
func nativeLines(out string) []string {
	var outLines []string
	for _, m := range nativeLineRE.FindAllStringSubmatch(out, -1) {
		outLines = append(outLines, m[1])
	}
	return outLines
}

// traceHashes is every seed's trace sha256 of a report, keyed "test/seed".
func traceHashes(rep *execReport) map[string]string {
	m := map[string]string{}
	for _, t := range rep.Tests {
		for _, r := range t.Seeds {
			m[t.Name+"/"+strconv.FormatUint(r.Seed, 10)] = r.TraceSHA256
		}
	}
	return m
}

// TestNativeLineBoundary: examples/boundary's TestSleepOvershoots is a
// stable-fail of a plain run, so its row carries the native command after
// the replay and view lines, report.md carries it under the table, and
// report.json carries the command with no result (the setting is off).
// TestSleepDeadlineMet beside it passes and gets none.
// reportMD is the report.md of an exec run the test made: env is the map
// runExec filled (it holds MANGOSIM_OUT), dir the run's package directory.
func reportMD(t *testing.T, env map[string]string, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(execPkgOut(t, env["MANGOSIM_OUT"], dir), "report.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestNativeLineBoundary(t *testing.T) {
	// MANGOSIM_CLOCK_STEP=0: the clock step's default (1ns per read) makes
	// TestSleepOvershoots pass — the read after the sleep is a step past the
	// deadline, which is the caveat this example documents — so the run turns
	// the step off to show the frozen clock the example is about. That this
	// header records no clock_step key is TestExecClockStepHeader's cs="0"
	// pin, and that a replay line for such a trace names 0s is
	// TestExecReplayLineFS's; this test pins neither. -test.run narrows the
	// run to the Sleep pair: with the step off, the three clock fixtures the
	// example gained (TestReadsAdvance, TestMtimeAfterRewrite,
	// TestEqualSpans) stable-fail too and each would print its own native
	// command line, which this test's one-line wants do not count; their
	// stable-fails are TestExecClockStepBoundary's.
	env := map[string]string{"MANGOSIM_CLOCK_STEP": "0"}
	wasm := buildTestWasm(t, boundaryDir)
	rc, out, rep := runExec(t, boundaryDir, wasm, env, "-test.run=^TestSleep")
	line, ok := nativeLineOf(t, out)
	if !ok {
		t.Fatalf("no native command line in the summary:\n%s", out)
	}
	if !strings.Contains(line, "env -u GOOS -u GOARCH -u GOFLAGS go test -count=300 -timeout 0 -run '^TestSleepOvershoots$' .") {
		t.Errorf("the native line is not the boundary command:\n%s", line)
	}
	if !strings.HasPrefix(line, "cd ") || !strings.HasSuffix(line, " .") {
		t.Errorf("the native line does not cd into the package and name it last:\n%s", line)
	}
	replay, view := strings.Index(out, "replay: "), strings.Index(out, "view:   ")
	if native := strings.Index(out, "native: "); native < replay || native < view {
		t.Errorf("the native line is not after the replay and view lines (replay %d, view %d, native %d):\n%s", replay, view, native, out)
	}
	ts := testByName(rep, "TestSleepOvershoots")
	if ts == nil {
		t.Fatalf("no TestSleepOvershoots in the report:\n%s", out)
	}
	if ts.Native != line {
		t.Errorf("report.json's native command is %q, want the printed line %q", ts.Native, line)
	}
	if ts.NativeFailed != 0 || ts.NativeRuns != 0 || ts.NativeNote != "" {
		t.Errorf("report.json holds a native result with the setting off: %d of %d (%s)", ts.NativeFailed, ts.NativeRuns, ts.NativeNote)
	}
	if dl := testByName(rep, "TestSleepDeadlineMet"); dl != nil && dl.Native != "" {
		t.Errorf("the stable-pass test has a native command %q", dl.Native)
	}
	if n := len(nativeLines(out)); n != 1 {
		t.Errorf("%d native command lines in the summary, want 1:\n%s", n, out)
	}
	md := reportMD(t, env, boundaryDir)
	if !strings.Contains(md, "\nNative commands:\n\n- TestSleepOvershoots: "+line+"\n") {
		t.Errorf("report.md does not carry the command under the table:\n%s", md)
	}
	if rc != 1 {
		t.Errorf("exit %d, want 1 (a stable-fail)\n%s", rc, out)
	}
}

// TestNativeLineAbsent: no native line, no report.md block and no native
// field for a run with a fault profile, a plan or an arm, whatever the
// roll-up says, because the failure may be an injected one. The e2e half of
// the matrix; the unit half is TestNativeEligible.
func TestNativeLineAbsent(t *testing.T) {
	t.Run("faults on", func(t *testing.T) {
		// TestAlwaysFails fails on every seed with faults on too, and its
		// faults-off baseline fails as well, so it rolls up stable-fail: a
		// guard that judged the roll-up alone would print the line here.
		dir := nativeFixture(t, nativeFailFiles)
		wasm := buildTestWasm(t, dir)
		env := map[string]string{"MANGOSIM_FAULTS": "disk"}
		rc, out, rep := runExec(t, dir, wasm, env)
		if l, ok := nativeLineOf(t, out); ok {
			t.Errorf("a run with a fault profile printed a native line:\n%s", l)
		}
		if ts := testByName(rep, "TestAlwaysFails"); ts == nil || ts.Rollup != rollStableFail || ts.Native != "" {
			t.Errorf("TestAlwaysFails: roll-up %q, native %q; want a stable-fail with no native command", ts.Rollup, ts.Native)
		}
		if strings.Contains(reportMD(t, env, dir), "Native commands") {
			t.Errorf("a run with no commands wrote a native commands block:\n%s", reportMD(t, env, dir))
		}
		if rc != 1 {
			t.Errorf("exit %d, want 1\n%s", rc, out)
		}
	})
	t.Run("arm", func(t *testing.T) {
		// MANGOSIM_DEMO_BUG arms the guest alone; the native command cannot
		// run the armed variant, so the line is not printed.
		dir := nativeFixture(t, nativeFailFiles)
		wasm := buildTestWasm(t, dir)
		_, out, rep := runExec(t, dir, wasm, map[string]string{"MANGOSIM_DEMO_BUG": "1"})
		if l, ok := nativeLineOf(t, out); ok {
			t.Errorf("a run with an arm printed a native line:\n%s", l)
		}
		if ts := testByName(rep, "TestAlwaysFails"); ts == nil || ts.Rollup != rollStableFail || ts.Native != "" {
			t.Errorf("TestAlwaysFails: roll-up %q, native %q; want a stable-fail with no native command", ts.Rollup, ts.Native)
		}
	})
	t.Run("plan", func(t *testing.T) {
		// A fault plan of a faulted crash run, then a replay of it: still a
		// stable-fail, still no line.
		wasm := buildTestWasm(t, crashHelperDir)
		_, _, repF := runExec(t, crashHelperDir, wasm, map[string]string{"MANGOSIM_FAULTS": "disk"})
		plan := ""
		for _, ts := range repF.Tests {
			for _, r := range ts.Seeds {
				if r.FaultPlan != "" {
					plan = r.FaultPlan
				}
			}
		}
		if plan == "" {
			t.Fatal("the faulted crash run wrote no fault plan")
		}
		_, out, rep := runExec(t, crashHelperDir, wasm, map[string]string{"MANGOSIM_PLAN": plan})
		if l, ok := nativeLineOf(t, out); ok {
			t.Errorf("a plan replay printed a native line:\n%s", l)
		}
		if ts := testByName(rep, "TestRecoverAlwaysFails"); ts == nil || ts.Rollup != rollStableFail || ts.Native != "" {
			t.Errorf("TestRecoverAlwaysFails: roll-up %q, native %q; want a stable-fail with no native command", ts.Rollup, ts.Native)
		}
	})
}

// TestNativeLineCap: at most three native lines per package, then one line
// counting the rest; report.json holds every test's command, and report.md
// lists all five under the table.
func TestNativeLineCap(t *testing.T) {
	dir := nativeFixture(t, nativeCapFiles)
	wasm := buildTestWasm(t, dir)
	env := map[string]string{}
	_, out, rep := runExec(t, dir, wasm, env)
	if got, want := len(nativeLines(out)), nativeMaxLines; got != want {
		t.Errorf("%d native command lines in the summary, want %d:\n%s", got, want, out)
	}
	if !strings.Contains(out, "mangosim exec: native: 2 more stable-fail tests have a native command in the report\n") {
		t.Errorf("no line counting the tests past three:\n%s", out)
	}
	md := reportMD(t, env, dir)
	if !strings.Contains(md, "\nNative commands:\n\n") {
		t.Fatalf("no native commands block in report.md:\n%s", md)
	}
	for _, n := range []string{"TestA", "TestB", "TestC", "TestD", "TestE"} {
		ts := testByName(rep, n)
		if ts == nil || ts.Native == "" {
			t.Fatalf("%s: no native command in report.json:\n%s", n, out)
		}
		if !strings.Contains(ts.Native, "-run '^"+n+"$'") {
			t.Errorf("%s: native command runs another test:\n%s", n, ts.Native)
		}
		if !strings.Contains(md, "- "+n+": "+ts.Native+"\n") {
			t.Errorf("%s: report.md's native commands block does not hold its line:\n%s", n, md)
		}
	}
	// MANGOSIM_NATIVE runs every one of them, those past the cap included.
	_, out, rep = runExec(t, dir, wasm, map[string]string{"MANGOSIM_NATIVE": "1"})
	for _, n := range []string{"TestA", "TestB", "TestC", "TestD", "TestE"} {
		if ts := testByName(rep, n); ts == nil || ts.NativeRuns != 1 || ts.NativeFailed != 1 {
			t.Errorf("%s: %+v, want 1 native run, failed:\n%s", n, ts, out)
		}
	}
}

// TestExecNativeRuns: MANGOSIM_NATIVE=5 runs each eligible stable-fail test
// natively and prints the count in place of the bare command. The result
// changes no exit code and no trace hash: every case compares its run with
// the same run without the setting.
func TestExecNativeRuns(t *testing.T) {
	t.Run("passes natively", func(t *testing.T) {
		wasm := buildTestWasm(t, boundaryDir)
		// MANGOSIM_CLOCK_STEP=0: the step's default makes TestSleepOvershoots
		// pass (the read after the sleep is a step past the deadline), so both
		// runs turn it off to show the stable-fail the example documents — and
		// the pair stays comparable (the setting is in both or in neither).
		rc0, _, rep0 := runExec(t, boundaryDir, wasm, map[string]string{"MANGOSIM_CLOCK_STEP": "0"})
		rc, out, rep := runExec(t, boundaryDir, wasm, map[string]string{"MANGOSIM_NATIVE": "5", "MANGOSIM_CLOCK_STEP": "0"})
		line, ok := nativeLineOf(t, out)
		if !ok {
			t.Fatalf("no native command line:\n%s", out)
		}
		if !strings.Contains(out, "mangosim exec:     native: failed 0 of 5 runs\n") {
			t.Errorf("no 0-of-5 line:\n%s", out)
		}
		if !strings.Contains(out, "native: failed 0 of 5 runs\nmangosim exec:     native: cd ") {
			t.Errorf("the count line is not followed by the command:\n%s", out)
		}
		ts := testByName(rep, "TestSleepOvershoots")
		if ts == nil {
			t.Fatalf("no TestSleepOvershoots in the report:\n%s", out)
		}
		if ts.NativeFailed != 0 || ts.NativeRuns != 5 || ts.NativeNote != "" {
			t.Errorf("report.json: %d of %d (%s), want 0 of 5, no note", ts.NativeFailed, ts.NativeRuns, ts.NativeNote)
		}
		if ts.Native != line {
			t.Errorf("report.json's native command is %q, want the printed line %q", ts.Native, line)
		}
		if rc != rc0 {
			t.Errorf("exit %d with the setting, %d without", rc, rc0)
		}
		if !mapsEqual(traceHashes(rep), traceHashes(rep0)) {
			t.Errorf("the trace hashes moved with the setting")
		}
	})
	t.Run("fails natively", func(t *testing.T) {
		dir := nativeFixture(t, nativeFailFiles)
		wasm := buildTestWasm(t, dir)
		rc0, _, rep0 := runExec(t, dir, wasm, nil)
		rc, out, rep := runExec(t, dir, wasm, map[string]string{"MANGOSIM_NATIVE": "5"})
		if !strings.Contains(out, "mangosim exec:     native: failed 5 of 5 runs\n") {
			t.Errorf("no 5-of-5 line:\n%s", out)
		}
		ts := testByName(rep, "TestAlwaysFails")
		if ts == nil || ts.NativeFailed != 5 || ts.NativeRuns != 5 {
			t.Errorf("report.json: %+v, want 5 of 5", ts)
		}
		if rc != rc0 {
			t.Errorf("exit %d with the setting, %d without: the native failures changed the exit code", rc, rc0)
		}
		if !mapsEqual(traceHashes(rep), traceHashes(rep0)) {
			t.Errorf("the trace hashes moved with the setting")
		}
	})
	t.Run("does not build natively", func(t *testing.T) {
		dir := nativeFixture(t, nativeBrokenFiles)
		wasm := buildTestWasm(t, dir)
		rc0, _, rep0 := runExec(t, dir, wasm, nil)
		rc, out, rep := runExec(t, dir, wasm, map[string]string{"MANGOSIM_NATIVE": "1"})
		if !strings.Contains(out, "mangosim exec:     native: not run: the native build failed: ") {
			t.Errorf("no not-run line for a native build failure:\n%s", out)
		}
		if !strings.Contains(out, "undefined: notDefined") {
			t.Errorf("the not-run line does not name the build error:\n%s", out)
		}
		ts := testByName(rep, "TestSimOnlyBroken")
		if ts == nil || ts.NativeRuns != 0 || ts.NativeFailed != 0 || !strings.HasPrefix(ts.NativeNote, nativeNotRunPrefix) {
			t.Errorf("report.json: %+v, want no runs and a not-run note", ts)
		}
		if _, ok := nativeLineOf(t, out); !ok {
			t.Errorf("no command line after the not-run note:\n%s", out)
		}
		if rc != rc0 {
			t.Errorf("exit %d with the setting, %d without", rc, rc0)
		}
		if !mapsEqual(traceHashes(rep), traceHashes(rep0)) {
			t.Errorf("the trace hashes moved with the setting")
		}
	})
	t.Run("not in the native build", func(t *testing.T) {
		// TestHidden exists only in the wasip1 build; the native build has
		// a test file but no TestHidden, and `go test` exits 0 all the
		// same, so the exit code alone would call it a pass.
		dir := nativeFixture(t, nativeHiddenFiles)
		wasm := buildTestWasm(t, dir)
		rc0, _, rep0 := runExec(t, dir, wasm, nil)
		rc, out, rep := runExec(t, dir, wasm, map[string]string{"MANGOSIM_NATIVE": "3"})
		if !strings.Contains(out, "mangosim exec:     native: not run: the test is not in the native build\n") {
			t.Errorf("no not-in-the-build line:\n%s", out)
		}
		ts := testByName(rep, "TestHidden")
		if ts == nil || ts.NativeRuns != 0 || ts.NativeFailed != 0 || ts.NativeNote != nativeNotRunPrefix+nativeMissingWhy {
			t.Errorf("report.json: %+v, want no runs and the not-in-the-build note", ts)
		}
		if rc != rc0 {
			t.Errorf("exit %d with the setting, %d without", rc, rc0)
		}
		if !mapsEqual(traceHashes(rep), traceHashes(rep0)) {
			t.Errorf("the trace hashes moved with the setting")
		}
	})
	t.Run("skips itself natively", func(t *testing.T) {
		dir := nativeFixture(t, nativeSkipFiles)
		wasm := buildTestWasm(t, dir)
		rc0, _, rep0 := runExec(t, dir, wasm, nil)
		rc, out, rep := runExec(t, dir, wasm, map[string]string{"MANGOSIM_NATIVE": "3"})
		if !strings.Contains(out, "mangosim exec:     native: not run: the test skips itself natively\n") {
			t.Errorf("no skips-itself line:\n%s", out)
		}
		ts := testByName(rep, "TestNativeSkip")
		if ts == nil || ts.NativeRuns != 0 || ts.NativeFailed != 0 || ts.NativeNote != nativeNotRunPrefix+nativeSkipWhy {
			t.Errorf("report.json: %+v, want no runs and the skips-itself note", ts)
		}
		if rc != rc0 {
			t.Errorf("exit %d with the setting, %d without", rc, rc0)
		}
		if !mapsEqual(traceHashes(rep), traceHashes(rep0)) {
			t.Errorf("the trace hashes moved with the setting")
		}
	})
	t.Run("wall limit", func(t *testing.T) {
		// The per-test wall limit (shortened by the test hook) stops a test
		// that sleeps natively: the killed run counts in neither number,
		// and the note says the sweep stopped with runs left. The limit is
		// 8 s, not a bare second: nativeFill bounds the package's one native
		// build by the same end, and `go test -c` can take seconds on a
		// loaded box, so a shorter limit fails the subtest because the box
		// is slow, not because the code is wrong. The warm build below
		// keeps that build itself quick.
		nativeLimitsHook = func() (time.Duration, time.Duration) { return 8 * time.Second, 60 * time.Second }
		defer func() { nativeLimitsHook = nil }()
		dir := nativeFixture(t, nativeSlowFiles)
		wasm := buildTestWasm(t, dir)
		warmNativeBuild(t, dir)
		// MANGOSIM_CLOCK_STEP=0: the step's default makes the fixture's
		// TestSleepOvershoots pass under exec (the read after the sleep is a
		// step past the deadline), so it would not be a stable-fail and no
		// native sweep would run; both runs turn it off, the pair stays
		// comparable (TestNativeLineBoundary's comment).
		rc0, _, rep0 := runExec(t, dir, wasm, map[string]string{"MANGOSIM_CLOCK_STEP": "0"})
		// Fifty runs of a 2 s sleep is 100 s, far past the 8 s limit, so
		// the sweep always stops with runs left, however slow the box.
		rc, out, rep := runExec(t, dir, wasm, map[string]string{"MANGOSIM_NATIVE": "50", "MANGOSIM_CLOCK_STEP": "0"})
		if !strings.Contains(out, "(stopped at the time limit)") {
			t.Errorf("no stopped-early note:\n%s", out)
		}
		ts := testByName(rep, "TestSleepOvershoots")
		if ts == nil || ts.NativeNote != nativeStoppedNote || ts.NativeRuns >= 50 {
			t.Errorf("report.json: %+v, want fewer than 50 finished runs and the stopped note", ts)
		}
		if rc != rc0 {
			t.Errorf("exit %d with the setting, %d without", rc, rc0)
		}
		if !mapsEqual(traceHashes(rep), traceHashes(rep0)) {
			t.Errorf("the trace hashes moved with the setting")
		}
	})
}

// nativeShellFiles is the fixture whose test fails natively when the shell's
// mangosim env reaches it, and prints without a newline, so its verdict does
// not start a line.
var nativeShellFiles = map[string]string{
	"go.mod": nativeGoMod,
	"shell_test.go": `package m

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

func TestShell(t *testing.T) {
	if runtime.GOOS == "wasip1" {
		t.Fatal("fails under the simulator only")
	}
	for _, kv := range []string{"GOOS=wasip1", "GOARCH=wasm", "GOWORK=off", "GOTOOLCHAIN=local"} {
		if k, v, _ := strings.Cut(kv, "="); os.Getenv(k) == v {
			t.Errorf("the shell's %s reached the native run", kv)
		}
	}
	if out, err := exec.Command("go", "version").CombinedOutput(); err != nil {
		t.Errorf("the go tool the test runs: %v: %s", err, out)
	}
	fmt.Print("no newline")
}
`,
}

// TestExecNativeShell: MANGOSIM_NATIVE in a shell whose mangosim env holds a
// shadow GOROOT. The shadow's go comes first on PATH and fails, so the build
// works only with the user's own; the test sees none of the shell's settings.
func TestExecNativeShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the shadow's go is a shell script")
	}
	dir := nativeFixture(t, nativeShellFiles)
	wasm := buildTestWasm(t, dir)
	userRoot := goEnvGoroot(t)
	shadow := filepath.Join(t.TempDir(), "goroot")
	bin := filepath.Join(shadow, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\necho the shadow go ran\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	shell := map[string]string{
		"GOOS": "wasip1", "GOARCH": "wasm", "GOROOT": shadow, "GOTOOLCHAIN": "local", "GOWORK": "off",
		"PATH":       bin + string(filepath.ListSeparator) + filepath.Join(userRoot, "bin") + string(filepath.ListSeparator) + os.Getenv("PATH"),
		envGorootVar: shadow, envUserGorootVar: userRoot, envUserGotoolchainVar: "", envUserGoworkVar: "",
	}
	env := map[string]string{"MANGOSIM_NATIVE": "2"}
	for k, v := range shell {
		t.Setenv(k, v)
		env[k] = v
	}
	_, out, _ := runExec(t, dir, wasm, env)
	if !strings.Contains(out, "mangosim exec:     native: failed 0 of 2 runs\n") {
		t.Errorf("no 0-of-2 line:\n%s", out)
	}
}

// TestNativeGo: the go tool comes from the PATH the undo puts back, and is
// missing, not this process's own, when that PATH holds none.
func TestNativeGo(t *testing.T) {
	own, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go")
	}
	empty := t.TempDir()
	list := func(dirs ...string) []string {
		return []string{"GOROOT=", "PATH=" + strings.Join(dirs, string(filepath.ListSeparator))}
	}
	for _, c := range []struct {
		name string
		undo []string
		want string
	}{
		{"no undo", nil, own},
		{"undo without PATH", []string{"GOWORK="}, own},
		{"second directory", list(empty, filepath.Dir(own)), filepath.Join(filepath.Dir(own), filepath.Base(own))},
		{"none there", list(empty), ""},
		{"a relative entry alone", list("."), ""},
		{"empty", list(""), ""},
	} {
		if got := nativeGo(c.undo); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// TestNativeRunOnce: the verdict of one run, read from a script that stands
// in for the test binary.
func TestNativeRunOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the binaries are shell scripts")
	}
	for _, c := range []struct {
		name, script, verdict string
		failed                bool // the run ends in an error
	}{
		{"pass", "echo '--- PASS: TestX (0.00s)'", "PASS", false},
		{"fail", "echo '--- FAIL: TestX (0.00s)'; exit 1", "FAIL", true},
		{"after output without a newline", "printf 'no newline'; echo '--- PASS: TestX (0.00s)'", "PASS", false},
		{"after a line longer than the kept end", "head -c 300000 /dev/zero | tr '\\0' a; echo '--- SKIP: TestX (0.00s)'", "SKIP", false},
		{"a subtest's and another test's are not the test's", "echo '    --- PASS: TestX/sub (0.00s)'; echo '--- PASS: TestXY (0.00s)'", "", false},
		{"the test printed verdicts of its own", "echo '    x_test.go:3: want --- FAIL: TestX (0.00s)'; printf -- '--- PASS: Other (0.00s) '; echo '--- PASS: TestX (0.00s)'", "PASS", false},
		{"a verdict quoted inside a later line", "echo '--- PASS: TestX (0.00s)'; echo 'got --- SKIP: TestX (0.00s) twice'", "PASS", false},
		{"a child holds the output", "sleep 20 & echo '--- PASS: TestX (0.00s)'", "PASS", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "pkg.test")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+c.script+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			verdict, err, why := nativeRunOnce(bin, t.TempDir(), "^TestX$", "TestX", os.Environ(), time.Now().Add(15*time.Second))
			if verdict != c.verdict || (err != nil) != c.failed || why != "" {
				t.Errorf("verdict %q, err %v, why %q; want %q, an error %v", verdict, err, why, c.verdict, c.failed)
			}
		})
	}
}

// TestNativeCommandRuns: the printed line, pasted into sh, runs. Each
// fixture is a form the command has to survive: a plain test, a subtest
// whose name holds a space and a quote, a module whose directory holds a
// space, a package that only exists under the reader's own GOFLAGS tag, a
// vendored module, and a shell whose mangosim env still holds a shadow
// GOROOT in force.
func TestNativeCommandRuns(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the printed line is a POSIX shell command")
	}
	// paste runs one printed line with sh, with extra as the shell's extra
	// environment, and fails unless the command exits want and its output
	// shows needle.
	paste := func(t *testing.T, line string, want int, extra []string, needle string) {
		t.Helper()
		cmd := exec.Command("sh", "-c", line)
		cmd.Env = append(slices.Clone(os.Environ()), extra...)
		out, err := cmd.CombinedOutput()
		code := 0
		if err != nil {
			var ee *exec.ExitError
			if !errors.As(err, &ee) {
				t.Fatalf("the pasted command did not run: %v\n%s\n%s", err, line, out)
			}
			code = ee.ExitCode()
		}
		if code != want {
			t.Fatalf("pasted command exited %d, want %d:\n%s\n%s", code, want, line, out)
		}
		if needle != "" && !strings.Contains(string(out), needle) {
			t.Fatalf("pasted command output does not hold %q:\n%s\n%s", needle, line, out)
		}
	}
	t.Run("plain", func(t *testing.T) {
		wasm := buildTestWasm(t, boundaryDir)
		// MANGOSIM_CLOCK_STEP=0: the step's default makes TestSleepOvershoots
		// pass, so the run turns it off to show the stable-fail the example
		// documents (TestNativeLineBoundary's comment).
		_, out, _ := runExec(t, boundaryDir, wasm, map[string]string{"MANGOSIM_CLOCK_STEP": "0"})
		line, ok := nativeLineOf(t, out)
		if !ok {
			t.Fatalf("no native command line:\n%s", out)
		}
		paste(t, line, 0, nil, "ok")
	})
	t.Run("subtest with a space and a quote", func(t *testing.T) {
		dir := nativeFixture(t, nativeSubFiles)
		wasm := buildTestWasm(t, dir)
		_, out, _ := runExec(t, dir, wasm, nil)
		line, ok := nativeLineOf(t, out)
		if !ok {
			t.Fatalf("no native command line:\n%s", out)
		}
		if !strings.Contains(line, "-run '^TestOuter$' .") {
			t.Errorf("the -run pattern does not name TestOuter alone:\n%s", line)
		}
		paste(t, line, 1, nil, "TestOuter/it's_fine")
	})
	t.Run("module path with a space", func(t *testing.T) {
		dir := nativeSpaceDir(t)
		wasm := buildTestWasm(t, dir)
		_, out, _ := runExec(t, dir, wasm, nil)
		line, ok := nativeLineOf(t, out)
		if !ok {
			t.Fatalf("no native command line:\n%s", out)
		}
		if !strings.Contains(line, "'") || !strings.Contains(line, "nativespace mod") {
			t.Errorf("the cd does not quote the directory:\n%s", line)
		}
		paste(t, line, 0, nil, "ok")
	})
	t.Run("build tag", func(t *testing.T) {
		// The test exists only under the reader's own GOFLAGS tag, which
		// mangosim env recorded: the printed command carries the value
		// itself, so it works in a shell that has no MANGOSIM_ENV_ variable.
		dir := nativeFixture(t, nativeTagFiles)
		wasm := buildTestWasm(t, dir, "-tags=nativetag")
		_, out, _ := runExec(t, dir, wasm, map[string]string{envUserGoflagsVar: nativeTagGOFLAGS})
		line, ok := nativeLineOf(t, out)
		if !ok {
			t.Fatalf("no native command line:\n%s", out)
		}
		if !strings.Contains(line, "GOFLAGS="+shellQuote(nativeTagGOFLAGS)) {
			t.Errorf("the command does not carry the recorded GOFLAGS as a literal:\n%s", line)
		}
		paste(t, line, 0, nil, "ok")
		// The negative: the same command without the GOFLAGS (what a command
		// that spelled an unset variable would do) runs no test.
		noTags := strings.ReplaceAll(line, "GOFLAGS="+shellQuote(nativeTagGOFLAGS), "-u GOFLAGS")
		cmd := exec.Command("sh", "-c", noTags)
		out2, err2 := cmd.CombinedOutput()
		if err2 == nil && strings.Contains(string(out2), "ok") {
			t.Errorf("the command without the GOFLAGS ran green anyway:\n%s\n%s", noTags, out2)
		}
	})
	t.Run("vendored module", func(t *testing.T) {
		dir := nativeFixture(t, nativeVendoredFiles)
		wasm := buildTestWasm(t, dir)
		_, out, _ := runExec(t, dir, wasm, nil)
		line, ok := nativeLineOf(t, out)
		if !ok {
			t.Fatalf("no native command line:\n%s", out)
		}
		paste(t, line, 0, nil, "ok")
	})
	t.Run("shadow GOROOT in force", func(t *testing.T) {
		// A shell after eval "$(mangosim env)" with a shadow GOROOT: the
		// printed command undoes it, and pasted into that shell it builds
		// and runs with the user's own toolchain — its go env GOROOT is the
		// user's, not the shadow's (an empty directory, so a build that ran
		// under it would fail).
		dir := nativeSpaceDir(t)
		wasm := buildTestWasm(t, dir)
		userRoot := goEnvGoroot(t)
		shadow := filepath.Join(t.TempDir(), "goroot")
		if err := os.MkdirAll(shadow, 0o755); err != nil {
			t.Fatal(err)
		}
		path := shadow + string(filepath.Separator) + "bin" + string(filepath.ListSeparator) + os.Getenv("PATH")
		shellEnv := []string{
			"GOROOT=" + shadow, "GOTOOLCHAIN=local", "GOWORK=off", "PATH=" + path,
			envGorootVar + "=" + shadow, envUserGorootVar + "=" + userRoot, envUserGotoolchainVar + "=",
			envUserGoworkVar + "=",
		}
		_, out, _ := runExec(t, dir, wasm, mapFromPairs(shellEnv))
		line, ok := nativeLineOf(t, out)
		if !ok {
			t.Fatalf("no native command line:\n%s", out)
		}
		if !strings.Contains(line, "GOROOT="+shellQuote(userRoot)) {
			t.Errorf("the command does not put the user's GOROOT back:\n%s", line)
		}
		if !strings.Contains(line, "-u GOTOOLCHAIN") || !strings.Contains(line, "-u GOWORK") {
			t.Errorf("the command does not unset the shadow's GOTOOLCHAIN and GOWORK:\n%s", line)
		}
		if strings.Contains(line, shellQuote(shadow)) || strings.Contains(line, "GOFLAGS="+shellQuote("")) {
			t.Errorf("the command names the shadow or an empty value:\n%s", line)
		}
		paste(t, line, 0, shellEnv, "ok")
		// The env prefix alone, pointed at go env: in the same shell it
		// names the user's GOROOT, not the shadow's.
		envPrefix := line[:strings.Index(line, " go test ")]
		probe := exec.Command("sh", "-c", envPrefix+" go env GOROOT")
		probe.Env = append(slices.Clone(os.Environ()), shellEnv...)
		out2, _ := probe.CombinedOutput()
		if strings.TrimSpace(string(out2)) != userRoot {
			t.Errorf("the command's go env GOROOT is %q in the shadow's shell, want the user's %q", strings.TrimSpace(string(out2)), userRoot)
		}
	})
}

// warmNativeBuild warms the Go build cache for the fixture's native test
// binary, `go test -c` into a throwaway output: the native run builds the
// same package with the same environment (nativeEnv of a plain shell, the
// test's own plus diag.NativeEnv's host GOOS and GOARCH and a cleared
// GOFLAGS), so the build it bounds by a wall limit finds every step cached
// instead of paying for a cold one on a loaded box. It fails the test with
// the build's output when the fixture does not build.
func warmNativeBuild(t *testing.T, dir string) {
	t.Helper()
	goCmd := nativeGo(nil)
	if goCmd == "" {
		t.Skip("no go tool on PATH")
	}
	cmd := exec.Command(goCmd, "test", "-c", "-o", filepath.Join(t.TempDir(), "warm.test"), ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), diag.NativeEnv()...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the warm native build failed: %v\n%s", err, out)
	}
}

// goEnvGoroot is this machine's real GOROOT, the "user's" toolchain the
// shadow GOROOT test undoes to.
func goEnvGoroot(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatalf("go env GOROOT: %v", err)
	}
	return strings.TrimSpace(string(out))
}

// mapFromPairs is a getenv map from KEY=VALUE pairs.
func mapFromPairs(pairs []string) map[string]string {
	m := map[string]string{}
	for _, kv := range pairs {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	return m
}

// TestNativeEligible is the unit half of the eligibility matrix: one row per
// run kind, roll-up, arm and crash that decides the native line.
func TestNativeEligible(t *testing.T) {
	plain := &execPlan{o: &execOpts{}, rep: &execReport{Dir: "/pkg"}}
	stableFail := &execTest{Name: "TestX", Rollup: rollStableFail}
	rows := []struct {
		name string
		x    *execPlan
		t    *execTest
		want bool
	}{
		{"stable-fail of a plain run", plain, stableFail, true},
		{"stable-pass", plain, &execTest{Name: "TestX", Rollup: rollStablePass}, false},
		{"flaky", plain, &execTest{Name: "TestX", Rollup: rollFlaky}, false},
		{"fault-fail", plain, &execTest{Name: "TestX", Rollup: rollFaultFail}, false},
		{"timeout", plain, &execTest{Name: "TestX", Rollup: rollTimeout}, false},
		{"the whole-binary row", plain, &execTest{Name: displayName(""), Rollup: rollStableFail}, false},
		{"no package directory", &execPlan{o: &execOpts{}, rep: &execReport{Dir: ""}}, stableFail, false},
		{"a fault profile", &execPlan{o: &execOpts{arm: &host.Arm{}}, rep: &execReport{Dir: "/pkg"}}, stableFail, false},
		{"a plan", &execPlan{o: &execOpts{fullPlan: &host.Plan{}}, rep: &execReport{Dir: "/pkg"}}, stableFail, false},
		{"a plan file", &execPlan{o: &execOpts{planFile: "f.json"}, rep: &execReport{Dir: "/pkg"}}, stableFail, false},
		{"a failing seed the crash helper gave a power loss", &execPlan{o: &execOpts{}, rep: &execReport{Dir: "/pkg"}},
			&execTest{Name: "TestX", Rollup: rollStableFail, Seeds: []execRecord{{Seed: 1, Class: clsFail, crash: "power loss after disk op 3"}}}, false},
		{"a passing seed with a crash, the failing one without", &execPlan{o: &execOpts{}, rep: &execReport{Dir: "/pkg"}},
			&execTest{Name: "TestX", Rollup: rollStableFail, Seeds: []execRecord{{Seed: 1, Class: clsPass, crash: "power loss"}, {Seed: 2, Class: clsFail}}}, true},
		{"a demo-bug arm in the guest env", &execPlan{o: &execOpts{}, rep: &execReport{Dir: "/pkg"},
			env: []string{"PWD=/mangosim/pkg", "TMPDIR=/tmp", "MANGOSIM_DEMO_BUG=1"}}, stableFail, false},
		{"knob pins in the guest env", &execPlan{o: &execOpts{}, rep: &execReport{Dir: "/pkg"},
			env: []string{"PWD=/mangosim/pkg", "TMPDIR=/tmp", knobsEnv + "=draw"}}, stableFail, false},
		{"a zoneinfo mount is no arm", &execPlan{o: &execOpts{}, rep: &execReport{Dir: "/pkg"},
			env: []string{"PWD=/mangosim/pkg", "TMPDIR=/tmp", "ZONEINFO=/mangosim/zoneinfo.zip"}}, stableFail, true},
	}
	for _, r := range rows {
		if got := r.x.nativeEligible(r.t); got != r.want {
			t.Errorf("%s: nativeEligible = %v, want %v", r.name, got, r.want)
		}
	}
}

// TestNativeRunPattern is the -run pattern a test name becomes: one anchored
// element per slash level, each quoted for the regexp. The testing package
// rewrites each element itself, as it rewrites the subtest names it matches
// them against, so the name goes in as printed.
func TestNativeRunPattern(t *testing.T) {
	rows := []struct{ name, want string }{
		{"TestX", "^TestX$"},
		{"TestOuter/it's fine", "^TestOuter$/^it's fine$"},
		{"TestA/B(c)", "^TestA$/^B\\(c\\)$"},
		{"TestA/a*b", "^TestA$/^a\\*b$"},
	}
	for _, r := range rows {
		if got := testRunPattern(r.name); got != r.want {
			t.Errorf("testRunPattern(%q) = %q, want %q", r.name, got, r.want)
		}
	}
}

// TestNativeOptionParse: MANGOSIM_NATIVE parses once, at the edge, and
// refuses everything that is not 1 to 10000.
func TestNativeOptionParse(t *testing.T) {
	rows := []struct {
		val  string
		want int    // the parsed value; -1 = refused
		rc   string // the text a refusal names
	}{
		{val: "", want: 0},
		{val: "1", want: 1},
		{val: "10000", want: nativeMaxRuns},
		{val: "0", want: -1, rc: "MANGOSIM_NATIVE"},
		{val: "-1", want: -1, rc: "MANGOSIM_NATIVE"},
		{val: "10001", want: -1, rc: "MANGOSIM_NATIVE"},
		{val: "x", want: -1, rc: "MANGOSIM_NATIVE"},
		{val: "1.5", want: -1, rc: "MANGOSIM_NATIVE"},
		{val: " 3", want: -1, rc: "MANGOSIM_NATIVE"},
	}
	for _, r := range rows {
		o, err := execOptions(getenvOf("MANGOSIM_NATIVE", r.val))
		if r.want < 0 {
			if err == nil || !strings.Contains(err.Error(), r.rc) {
				t.Errorf("MANGOSIM_NATIVE=%q: error %v, want a refusal naming %s", r.val, err, r.rc)
			}
			continue
		}
		if err != nil {
			t.Errorf("MANGOSIM_NATIVE=%q: %v", r.val, err)
			continue
		}
		if o.native != r.want {
			t.Errorf("MANGOSIM_NATIVE=%q: parsed %d, want %d", r.val, o.native, r.want)
		}
	}
}

// TestNativeBuildWhy: the note names the failed native build's last error
// line, one line, cut to 200 runes.
func TestNativeBuildWhy(t *testing.T) {
	out := []byte("# example.com/x\n./x.go:4:5: undefined: notDefined\n\n")
	if got, want := nativeBuildWhy(out), "./x.go:4:5: undefined: notDefined"; got != want {
		t.Errorf("nativeBuildWhy = %q, want %q", got, want)
	}
	if got := nativeBuildWhy(nil); got != "no output" {
		t.Errorf("nativeBuildWhy of no output = %q", got)
	}
	long := strings.Repeat("é", 300)
	if got := nativeBuildWhy([]byte(long)); len([]rune(got)) != 200 {
		t.Errorf("nativeBuildWhy cut to %d runes, want 200", len([]rune(got)))
	}
}

// TestNativeResultText: the result text of a native run — the count (a run
// that finished prints it, however it went), the stopped note, or the
// not-run reason — and report.md's native line that carries it with the
// command.
func TestNativeResultText(t *testing.T) {
	rows := []struct {
		name string
		t    execTest
		want string
	}{
		{"no run made", execTest{Native: "cd /pkg && go test"}, ""},
		{"all runs made, all passed", execTest{Native: "c", NativeFailed: 0, NativeRuns: 5}, "failed 0 of 5 runs"},
		{"all runs made, some failed", execTest{Native: "c", NativeFailed: 2, NativeRuns: 5}, "failed 2 of 5 runs"},
		{"stopped early", execTest{Native: "c", NativeFailed: 0, NativeRuns: 1, NativeNote: nativeStoppedNote}, "failed 0 of 1 runs (stopped at the time limit)"},
		{"not run", execTest{Native: "c", NativeNote: nativeNotRunPrefix + "the native build failed: x"}, nativeNotRunPrefix + "the native build failed: x"},
	}
	for _, r := range rows {
		if got := r.t.nativeResult(); got != r.want {
			t.Errorf("%s: nativeResult = %q, want %q", r.name, got, r.want)
		}
	}
	var md strings.Builder
	rep := &execReport{Tests: []execTest{
		{Name: "TestA", Native: "cd /pkg && go test", NativeFailed: 2, NativeRuns: 5},
		{Name: "TestB", Native: "cd /pkg2 && go test", NativeNote: nativeNotRunPrefix + "the native build failed: x"},
		{Name: "TestNoCommand"},
	}}
	writeNativeCommands(&md, rep)
	want := "\nNative commands:\n\n- TestA: failed 2 of 5 runs: cd /pkg && go test\n" +
		"- TestB: not run: the native build failed: x: cd /pkg2 && go test\n"
	if md.String() != want {
		t.Errorf("writeNativeCommands wrote:\n%s\nwant:\n%s", md.String(), want)
	}
	var empty strings.Builder
	writeNativeCommands(&empty, &execReport{Tests: []execTest{{Name: "TestX"}}})
	if empty.String() != "" {
		t.Errorf("a report with no commands wrote a block: %q", empty.String())
	}
}

// TestNativeEnvArgs: the env(1) arguments of the printed command — GOOS and
// GOARCH unset, the undo pairs spelled with their recorded value or unset
// when that was empty, and the GOFLAGS value itself.
func TestNativeEnvArgs(t *testing.T) {
	if got, want := nativeEnvArgs(nil, ""), "-u GOOS -u GOARCH -u GOFLAGS"; got != want {
		t.Errorf("nativeEnvArgs of a plain shell = %q, want %q", got, want)
	}
	undo := []string{"GOROOT=/usr/lib/go", "GOTOOLCHAIN=", "GOWORK=off"}
	if got, want := nativeEnvArgs(undo, "-tags=x -mod=mod"),
		"-u GOOS -u GOARCH -u GOTOOLCHAIN GOROOT="+shellQuote("/usr/lib/go")+" GOWORK="+shellQuote("off")+" GOFLAGS="+shellQuote("-tags=x -mod=mod"); got != want {
		t.Errorf("nativeEnvArgs of a shadow shell =\n%s\nwant\n%s", got, want)
	}
}

// mapsEqual is maps.Equal.
func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// getenvOf is a getenv over one variable, "" for every other (the shape the
// execOptions tests use).
func getenvOf(varName, val string) func(string) string {
	return func(k string) string {
		if k == varName {
			return val
		}
		return ""
	}
}
