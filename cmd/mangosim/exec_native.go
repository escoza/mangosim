package main

// ---- the native go test of a stable-fail test ----
//
// A test that fails on every seed with faults off may be a limit of the
// simulator, or a real bug plain Go shows only rarely. For every stable-fail
// test of a plain run (no fault profile, no plan, no arm) exec prints the
// exact native command, ready to paste, and — under MANGOSIM_NATIVE — runs
// that test N times with the machine's own go tool and prints the result.
// Neither changes a class, a roll-up, the exit code or a trace.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/diag"
)

// nativeCount is the -count of the printed native command: the few hundred
// runs docs/troubleshooting.md asks for before a stable-fail is set aside.
const nativeCount = 300

// nativeMaxRuns is the largest MANGOSIM_NATIVE value.
const nativeMaxRuns = 10000

// nativeTestLimit is the wall-clock budget of one test's native runs, and
// nativePackageLimit that of the package's: the setting opts in to minutes
// of native wall time, never to an unbounded one.
const (
	nativeTestLimit    = 2 * time.Minute
	nativePackageLimit = 5 * time.Minute
)

// nativeWaitDelay is the WaitDelay of the native build and of every native
// run: exec.CommandContext kills only the direct child, and go test -c's
// compilers and a test's own children can hold the output pipe past its
// death, so Wait is bounded even then.
const nativeWaitDelay = 2 * time.Second

// nativeMaxLines is the most native lines the summary prints per package;
// every eligible test's command is in report.md and report.json, and the
// summary says how many more there are.
const nativeMaxLines = 3

// nativeNotRunPrefix starts the NativeNote of a test whose native run was
// not made (a native build failure, no go tool, a limit spent before it, a
// test the native build does not have, a test that skips itself natively),
// and nativeStoppedNote is the note of one stopped by a wall limit before
// its N runs were done.
const (
	nativeNotRunPrefix = "not run: "
	nativeStoppedNote  = "stopped at the time limit"
	nativeMissingWhy   = "the test is not in the native build"
	nativeSkipWhy      = "the test skips itself natively"
)

// nativeLimitsHook is a test-only hook (execJobsHook): the per-test and
// per-package wall limits of the native runs, so a test of the limit does
// not wait minutes. nil in production: the constants above.
var nativeLimitsHook func() (perTest, perPackage time.Duration)

// nativeJob is one test the native run covers: its index in the report's
// tests and the -test.run value that runs it.
type nativeJob struct {
	i   int    // the test's index in rep.Tests
	run string // the -test.run value (nativeRunArg)
}

// nativeFill fills the native command of every eligible stable-fail test
// (nativeEligible) and, with MANGOSIM_NATIVE set, builds the package's
// native test binary once and runs each one natively, recording the result.
// It fills no field any class, roll-up, exit code or trace reads (the
// TestExecNativeRuns cases run the same package with and without the
// setting and compare the exit code and every trace hash).
func (x *execPlan) nativeFill() {
	var jobs []nativeJob
	for i := range x.rep.Tests {
		t := &x.rep.Tests[i]
		if !x.nativeEligible(t) {
			continue
		}
		run := x.nativeRunArg(t.Name)
		t.Native = x.nativeCommand(run)
		jobs = append(jobs, nativeJob{i: i, run: run})
	}
	if x.o.native <= 0 || len(jobs) == 0 {
		return
	}
	perTest, perPkg := nativeTestLimit, nativePackageLimit
	if nativeLimitsHook != nil {
		perTest, perPkg = nativeLimitsHook()
	}
	pkgEnd := time.Now().Add(perPkg)
	tmp, err := os.MkdirTemp("", "mangosim-native-")
	if err != nil {
		for _, j := range jobs {
			x.rep.Tests[j.i].NativeNote = nativeNotRunPrefix + err.Error()
		}
		return
	}
	defer os.RemoveAll(tmp)
	bin, buildWhy := "", ""
	for _, j := range jobs {
		t := &x.rep.Tests[j.i]
		end := time.Now().Add(perTest)
		if end.After(pkgEnd) {
			end = pkgEnd
		}
		if !time.Now().Before(end) {
			t.NativeNote = nativeNotRunPrefix + "the native wall limit was spent on earlier tests"
			continue
		}
		if bin == "" && buildWhy == "" {
			bin, buildWhy = x.nativeBuild(filepath.Join(tmp, "pkg.test"), end)
		}
		if buildWhy != "" {
			t.NativeNote = buildWhy // one build per package: its failure is every test's
			continue
		}
		if !time.Now().Before(end) {
			t.NativeNote = nativeNotRunPrefix + "the test's wall limit passed during the build"
			continue
		}
		failed, done, stopped, why, note := nativeRuns(bin, x.rep.Dir, j.run, t.Name, x.nativeEnv(), x.o.native, end)
		if why != "" {
			t.NativeNote = nativeNotRunPrefix + why
			continue
		}
		if note != "" {
			t.NativeNote = note
			continue
		}
		t.NativeFailed, t.NativeRuns = failed, done
		if stopped {
			t.NativeNote = nativeStoppedNote
		}
	}
}

// nativeEligible reports whether test t earns the native command line: a
// stable-fail of a plain run, whose name the -run flag can name. A run with
// a fault profile, a plan or an arm is not plain: its failure may be an
// injected fault, which natively does not happen, and a failing seed the
// crash helper gave a power loss failed on one too. The whole-binary row has
// no name to run, and a test of a package whose directory is unknown gets no
// line rather than a guess.
func (x *execPlan) nativeEligible(t *execTest) bool {
	if x.o.arm != nil || x.o.fullPlan != nil || x.o.planFile != "" {
		return false
	}
	if t.Rollup != rollStableFail || t.Name == displayName("") || x.rep.Dir == "" {
		return false
	}
	for _, r := range t.Seeds {
		if r.Class == clsFail && r.crash != "" {
			return false
		}
	}
	return !guestArm(x.env)
}

// guestArm reports whether env, the guest's environment, carries an arm:
// a variable the caller set for the guest alone (a planted-bug switch, knob
// pins), which a native run does not have.
func guestArm(env []string) bool {
	for _, kv := range env {
		if k, _, _ := strings.Cut(kv, "="); slices.Contains(execGuestEnv, k) {
			return true
		}
	}
	return false
}

// nativeRunArg is the -test.run value that runs test the way the exec run
// ran it: the test's own pattern (testRunPattern, the one runOne builds)
// plus the user pattern's subtest elements when it had any (runOne's rule).
func (x *execPlan) nativeRunArg(test string) string {
	run := testRunPattern(test)
	if _, sub := splitRunPattern(x.userRun); sub != "" {
		run += "/" + sub // the user's subtest elements
	}
	return run
}

// nativeCommand is the ready-to-paste native command for the -test.run value
// run: a cd into the package directory, then env with GOOS and GOARCH
// unset, the undo of the shell's shadow GOROOT and of its GOWORK=off while
// an earlier mangosim env still has them in force (nativeUndoEnv), and the
// reader's own GOFLAGS as a literal, shell-quoted, so the command works
// copied out of report.md into a shell that has no MANGOSIM_ENV_ variable
// (docs/compatibility.md "When the build fails" is the form); then go test
// with nativeCount runs of run and the package, and no timeout: go test's
// default ends all the runs together after 10 minutes, which would read as a
// failure. "" = no line: no package directory is known, and none is guessed.
func (x *execPlan) nativeCommand(run string) string {
	dir := x.rep.Dir
	if dir == "" {
		return ""
	}
	return "cd " + shellQuotePath(dir) + " && env " + nativeEnvArgs(x.nativeUndo, x.userGOFLAGS) +
		" go test -count=" + strconv.Itoa(nativeCount) + " -timeout 0 -run " + shellQuote(run) + " ."
}

// nativeEnvArgs is the env(1) arguments of the printed native command:
// GOOS and GOARCH unset, then the shell's undo pairs and the reader's own
// GOFLAGS (a literal so a -tags survives any shell, or unset when there were
// none). Every -u comes before the first NAME=value, which is where env
// stops parsing options.
func nativeEnvArgs(undo []string, userGOFLAGS string) string {
	var unset, set []string
	pair := func(kv string) {
		k, v, _ := strings.Cut(kv, "=")
		if v == "" {
			unset = append(unset, "-u", k)
			return
		}
		set = append(set, k+"="+shellQuote(v))
	}
	for _, kv := range undo {
		pair(kv)
	}
	if userGOFLAGS != "" {
		set = append(set, "GOFLAGS="+shellQuote(userGOFLAGS))
	} else {
		unset = append(unset, "-u", "GOFLAGS")
	}
	return strings.Join(append([]string{"-u", "GOOS", "-u", "GOARCH"}, append(unset, set...)...), " ")
}

// nativeEnv is the environment of the native build and of every native run
// (a test may run the go tool itself): the process's, with
// diag.NativeEnv's host GOOS and GOARCH and cleared GOFLAGS after it, then
// the undo of the shell's shadow GOROOT and GOWORK=off and the reader's own
// GOFLAGS (a mangosim env's patched standard library stays out of the
// native build; nativeUndoEnv).
func (x *execPlan) nativeEnv() []string {
	extra := append([]string{}, x.nativeUndo...)
	if x.userGOFLAGS != "" {
		extra = append(extra, "GOFLAGS="+x.userGOFLAGS)
	}
	return append(os.Environ(), diag.NativeEnv(extra...)...)
}

// nativeGo is the go tool of the native build, "" when there is none. Where
// undo puts PATH back it is the first on that PATH, never the bare name:
// exec.Command would look on this process's own PATH, where a shadow GOROOT's
// go comes first. A relative PATH entry is skipped, as exec.LookPath skips one.
func nativeGo(undo []string) string {
	for _, kv := range undo {
		path, ok := strings.CutPrefix(kv, "PATH=")
		if !ok {
			continue
		}
		for _, dir := range filepath.SplitList(path) {
			if !filepath.IsAbs(dir) {
				continue
			}
			if p, err := exec.LookPath(filepath.Join(dir, "go")); err == nil {
				return p
			}
		}
		return ""
	}
	p, err := exec.LookPath("go")
	if err != nil {
		return ""
	}
	return p
}

// nativeBuild builds the package's native test binary with `go test -c` in
// the package directory, into binPath, bounded by end. It returns "" with a
// "not run" reason when the build failed or passed its limit.
func (x *execPlan) nativeBuild(binPath string, end time.Time) (string, string) {
	goCmd := nativeGo(x.nativeUndo)
	if goCmd == "" {
		return "", nativeNotRunPrefix + "no go tool on PATH"
	}
	ctx, cancel := context.WithDeadline(context.Background(), end)
	defer cancel()
	cmd := exec.CommandContext(ctx, goCmd, "test", "-c", "-o", binPath, ".")
	cmd.Dir = x.rep.Dir
	cmd.Env = x.nativeEnv()
	cmd.WaitDelay = nativeWaitDelay
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return "", nativeNotRunPrefix + "the native build passed its wall limit"
	}
	if err != nil {
		return "", nativeNotRunPrefix + "the native build failed: " + nativeBuildWhy(out)
	}
	return binPath, ""
}

// nativeBuildWhy is the one line of a failed `go test -c` output that the
// not-run note names: its last non-empty line (the compiler prints its last
// error last), run together and cut to 200 runes.
func nativeBuildWhy(out []byte) string {
	lines := strings.Split(string(out), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.Join(strings.Fields(lines[i]), " ")
		if l == "" {
			continue
		}
		if r := []rune(l); len(r) > 200 {
			l = string(r[:200])
		}
		return l
	}
	return "no output"
}

// nativeVerdictRE is a test's verdict at the end of a line of go test's -v
// output, `--- PASS: TestX (0.00s)` and its FAIL and SKIP forms. Output the
// test printed without a newline can stand before it on the line. A subtest's
// verdict names the subtest, so the name tells the two apart.
var nativeVerdictRE = regexp.MustCompile(`^.*--- (PASS|FAIL|SKIP): (\S+) \([0-9.]+s\)\r?$`)

// nativeLineMax is how much of the end of an output line nativeOutput keeps.
const nativeLineMax = 64 << 10

// nativeOutput is the standard output of one native run: it keeps the last
// verdict of test (the testing package prints it after anything the test
// itself printed) and drops everything else, so no run's output is held whole.
type nativeOutput struct {
	test    string // the top-level test's name
	verdict string // PASS, FAIL or SKIP; "" = none read yet
	line    []byte // the end of the line being written, at most nativeLineMax
}

func (w *nativeOutput) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		part, rest, ended := bytes.Cut(p, []byte("\n"))
		w.line = append(w.line, part...)
		if over := len(w.line) - nativeLineMax; over > 0 {
			w.line = append(w.line[:0], w.line[over:]...)
		}
		p = rest
		if !ended {
			break
		}
		if m := nativeVerdictRE.FindSubmatch(w.line); m != nil && string(m[2]) == w.test {
			w.verdict = string(m[1])
		}
		w.line = w.line[:0]
	}
	return n, nil
}

// nativeRuns runs the native test binary bin for the -test.run value run n
// times in the package directory dir, every run bounded by end, and reads
// the verdict of test from each run's -test.v output: the exit code alone
// cannot tell a pass from a run that never happened (a test behind a build
// tag, and one that skips itself, both exit 0). It returns how many runs
// failed and how many finished, whether the limit stopped it with runs left
// (a run killed at the limit did not finish and counts in neither), why, a
// runner failure (the binary could not be started at all), and note, a
// "not run" reason that ended the sweep early (the test is not in the
// native build, or it skips itself natively). "" = the runs were made.
func nativeRuns(bin, dir, run, test string, env []string, n int, end time.Time) (failed, done int, stopped bool, why, note string) {
	for i := 0; i < n; i++ {
		if !time.Now().Before(end) {
			return failed, done, true, "", ""
		}
		verdict, runErr, runWhy := nativeRunOnce(bin, dir, run, test, env, end)
		if runWhy != "" {
			return failed, done, false, runWhy, ""
		}
		if errors.Is(runErr, context.DeadlineExceeded) {
			return failed, done, true, "", "" // killed at the limit: the run did not finish
		}
		switch {
		case verdict == "SKIP" && runErr == nil:
			return failed, done, false, "", nativeNotRunPrefix + nativeSkipWhy
		case verdict == "" && runErr == nil:
			return failed, done, false, "", nativeNotRunPrefix + nativeMissingWhy
		case verdict == "FAIL" || runErr != nil:
			failed++ // the verdict, or a crash the verdict line never reached
		}
		done++ // the remaining case is a PASS verdict with a clean exit
	}
	return failed, done, false, "", ""
}

// nativeRunOnce runs the binary once under env and reads the test's verdict
// from its -test.v output (nativeOutput). A run killed at end reports
// context.DeadlineExceeded as its error. A child the test left behind can
// hold the output pipe after a clean exit; nativeWaitDelay bounds the wait for
// it, and the run keeps its verdict. why is set when the binary did not start.
func nativeRunOnce(bin, dir, run, test string, env []string, end time.Time) (verdict string, runErr error, why string) {
	ctx, cancel := context.WithDeadline(context.Background(), end)
	defer cancel()
	out := &nativeOutput{test: test}
	cmd := exec.CommandContext(ctx, bin, "-test.run", run, "-test.v=true")
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = out
	cmd.WaitDelay = nativeWaitDelay
	if err := cmd.Start(); err != nil {
		return "", nil, err.Error()
	}
	runErr = cmd.Wait()
	switch {
	case errors.Is(runErr, exec.ErrWaitDelay):
		runErr = nil
	case runErr != nil && ctx.Err() != nil:
		runErr = ctx.Err()
	}
	return out.verdict, runErr, ""
}

// nativeResult is what a native run made of the test, the text the summary
// prints after "native: " and report.md's native line puts in front of the
// command: "failed X of M runs", with "(stopped at the time limit)" or the
// "not run: ..." note when there is one; "" when no run was made and the
// command alone is the line.
func (t *execTest) nativeResult() string {
	if s := t.NativeNote; s != "" {
		if strings.HasPrefix(s, nativeNotRunPrefix) {
			return s
		}
		return fmt.Sprintf("failed %d of %d runs (%s)", t.NativeFailed, t.NativeRuns, s)
	}
	if t.NativeRuns > 0 {
		return fmt.Sprintf("failed %d of %d runs", t.NativeFailed, t.NativeRuns)
	}
	return ""
}

// writeNativeCommands is report.md's native commands block, after the
// table: one line per test that names a native command, the result first
// when a native run was made. Nothing when no test has one, so a report
// without commands is byte for byte what it was.
func writeNativeCommands(md *strings.Builder, rep *execReport) {
	first := true
	for i := range rep.Tests {
		t := &rep.Tests[i]
		if t.Native == "" {
			continue
		}
		if first {
			fmt.Fprintf(md, "\nNative commands:\n\n")
			first = false
		}
		if res := t.nativeResult(); res != "" {
			fmt.Fprintf(md, "- %s: %s: %s\n", t.Name, res, t.Native)
			continue
		}
		fmt.Fprintf(md, "- %s: %s\n", t.Name, t.Native)
	}
}

// printNativeLines prints the native lines of one test's row: the result
// first when a native run was made (MANGOSIM_NATIVE), then the command,
// after the row's replay and view lines. Printed only while the package's
// nativeMaxLines are not spent; report.md and report.json hold every test's.
func printNativeLines(w io.Writer, t *execTest, printed *int) {
	if t.Native == "" || *printed >= nativeMaxLines {
		return
	}
	if res := t.nativeResult(); res != "" {
		fmt.Fprintf(w, "mangosim exec:     native: %s\n", res)
	}
	fmt.Fprintf(w, "mangosim exec:     native: %s\n", t.Native)
	*printed++
}
