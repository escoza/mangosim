package main

import (
	"debug/buildinfo"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// plainoutDir is the fixture package of TestPlainOutMatchesTesting (relative
// to testWd): a test binary whose -test.v=test2json stream plainOut re-lays
// into what -test.v=true prints. captures/ below it holds one pair of
// streams per row of plainCaptures, recorded from that binary, so that
// TestPlainOutCaptured needs no build; -update records them again.
const plainoutDir = "testdata/exec/plainout"

// The markers of a test2json stream, in the rows below.
const (
	frame = "\x16"
	errB  = "\x0f"
	errE  = "\x0e"
	esc   = "\x1b"
)

// plainCaptures are the pairs the oracle runs and the recorder writes. args
// selects the fixture's tests; tail is the one line plainOut prints beyond
// plain's own (the plan's intended difference: a binary that dies with no
// flush loses the verdict plain held), "" when there is none. -test.skip's
// TestExit also skips TestExit2, which ends the binary too.
var plainCaptures = []struct {
	name string
	args []string
	tail string
}{
	// TestConcurrent's line order is the scheduler's (its own row, plainConcurrent); TestPanic and TestExit each end the binary.
	{"identity", []string{"-test.skip=TestConcurrent|TestPanic|TestExit"}, ""},
	{"panic", []string{"-test.skip=TestConcurrent|TestExit"}, ""},
	{"death", []string{"-test.run=^TestExit$"}, "    --- PASS: TestExit/x (Xs)"},
	// count2: every name runs twice, with one subtest name the second iteration only has (TestCountNames).
	{"count2", []string{"-test.count=2", "-test.skip=TestConcurrent|TestPanic|TestExit"}, ""},
	// death2: the binary dies in iteration 2 with a sub-subtest's verdict held under a subtest that never finished.
	{"death2", []string{"-test.count=2", "-test.run=^TestExit2$"}, "        --- PASS: TestExit2/a/x (Xs)"},
	{"concurrent", []string{"-test.run=^TestConcurrent$", "-test.parallel=2"}, ""},
}

// plainConcurrent is the row of plainCaptures whose line order is the
// scheduler's; the rows before it compare a plain run with a test2json run
// directly.
const plainConcurrent = 5

// plainDurations, plainAddresses and plainGoroutines are what the oracle
// masks in both layouts before it compares them: the time a test took, and
// the addresses and goroutine numbers of a panic's traceback.
var (
	plainDurations  = regexp.MustCompile(`\([0-9.]+s\)`)
	plainAddresses  = regexp.MustCompile(`0x[0-9a-f]+`)
	plainGoroutines = regexp.MustCompile(`goroutine [0-9]+`)
)

// TestPlainOutMatchesTesting is the oracle: the fixture built with the
// host's Go, run with -test.v=test2json and with -test.v=true, durations
// masked, must satisfy plainOut(test2json) == plain, line for line, plus
// the tail where plain lost lines. The host's Go must be 1.27 or newer:
// buildPlainout refuses an older one by name, never a skip.
func TestPlainOutMatchesTesting(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the fixture")
	}
	bin := buildPlainout(t)
	for _, c := range plainCaptures[:plainConcurrent] {
		t.Run(c.name, func(t *testing.T) {
			_, plain := runPlainout(t, nil, bin, append([]string{"-test.v=true"}, c.args...)...)
			_, js := runPlainout(t, nil, bin, append([]string{"-test.v=test2json"}, c.args...)...)
			plainCompare(t, plainOut(plainMask(js)), plainWant(plainMask(plain), c.tail))
		})
	}
	t.Run(plainCaptures[plainConcurrent].name, func(t *testing.T) {
		plainSchedulePairs(t, bin, []string{"PLAINOUT_CONCURRENT=1"}, plainCaptures[plainConcurrent].args)
	})
}

// TestPlainOutCaptured replays the recorded pairs through plainOut: the
// unit gate, no build. -update records the pairs again (after checking
// them: a pair that disagrees writes nothing).
func TestPlainOutCaptured(t *testing.T) {
	if *updateGolden {
		plainRecordCaptures(t)
	}
	for _, c := range plainCaptures {
		t.Run(c.name, func(t *testing.T) {
			js := plainMask(plainCaptureLines(t, c.name+".test2json"))
			plain := plainMask(plainCaptureLines(t, c.name+".plain"))
			plainCompare(t, plainOut(js), plainWant(plain, c.tail))
		})
	}
}

// TestPlainOutCapturedReadFail pins the capture reader's failures: a
// directory where a file should be, a missing name and an empty file.
func TestPlainOutCapturedReadFail(t *testing.T) {
	dir := filepath.Join(testWd, plainoutDir, "captures")
	if _, err := plainCapture(dir); err == nil {
		t.Errorf("a directory read as a capture: no error")
	}
	if _, err := plainCapture(filepath.Join(dir, "no-such-stream.test2json")); err == nil {
		t.Errorf("a missing capture: no error")
	}
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	lines, err := plainCapture(empty)
	if err != nil || len(lines) != 0 {
		t.Errorf("an empty capture: %d lines, err %v; want 0 lines and no error", len(lines), err)
	}
}

// plainWant is plain's lines with the capture's tail.
func plainWant(plain []string, tail string) []string {
	if tail == "" {
		return plain
	}
	return append(slices.Clone(plain), tail)
}

// plainRecordCaptures records the pairs of plainCaptures from the fixture
// binary under captures/.
func plainRecordCaptures(t *testing.T) {
	bin := buildPlainout(t)
	recorded := map[string][2][]string{}
	for _, c := range plainCaptures {
		_, plain := runPlainout(t, nil, bin, append([]string{"-test.v=true"}, c.args...)...)
		_, js := runPlainout(t, nil, bin, append([]string{"-test.v=test2json"}, c.args...)...)
		recorded[c.name] = [2][]string{js, plain}
	}
	js, plain := plainSchedulePairs(t, bin, []string{"PLAINOUT_CONCURRENT=1"}, plainCaptures[plainConcurrent].args)
	recorded[plainCaptures[plainConcurrent].name] = [2][]string{js, plain}
	for name, p := range recorded {
		var tail string
		for _, c := range plainCaptures {
			if c.name == name {
				tail = c.tail
			}
		}
		plainCompare(t, plainOut(plainMask(p[0])), plainWant(plainMask(p[1]), tail))
	}
	dir := filepath.Join(testWd, plainoutDir, "captures")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, p := range recorded {
		for i, ext := range []string{"test2json", "plain"} {
			if err := os.WriteFile(filepath.Join(dir, name+"."+ext), []byte(strings.Join(p[i], "\n")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// plainSchedulePairs runs TestConcurrent `runs` times each way and checks
// every test2json run against a plain run of the same line order
// (plainScheduleKey): that order is the scheduler's, so only paired runs
// compare. It returns the first pair, whose logs must alternate.
func plainSchedulePairs(t *testing.T, bin string, env, args []string) (js, plain []string) {
	t.Helper()
	const runs = 40
	plainRuns := map[string][]string{}
	for range runs {
		_, l := runPlainout(t, env, bin, append([]string{"-test.v=true"}, args...)...)
		plainRuns[plainScheduleKey(plainMask(l))] = l
	}
	matched := 0
	for range runs {
		_, l := runPlainout(t, env, bin, append([]string{"-test.v=test2json"}, args...)...)
		p, ok := plainRuns[plainScheduleKey(plainMask(l))]
		if !ok {
			continue
		}
		plainCompare(t, plainOut(plainMask(l)), plainMask(p))
		if matched == 0 {
			js, plain = l, p
		}
		matched++
	}
	if matched == 0 {
		t.Fatalf("none of %d test2json runs had the same line order as one of %d plain runs", runs, runs)
	}
	t.Logf("%d of %d test2json runs paired with a plain run of the same order", matched, runs)
	if !plainInterleaved(plainScheduleKey(plainMask(js))) {
		t.Fatalf("the fixture's logs did not alternate; schedule key %s", plainScheduleKey(plainMask(js)))
	}
	return js, plain
}

// plainInterleaved reports whether the first two logs of key (plainScheduleKey)
// come from different tests.
func plainInterleaved(key string) bool {
	var logs []string
	for _, e := range strings.Split(strings.Split(key, "|")[0], ";") {
		if strings.HasPrefix(e, "LOG ") {
			logs = append(logs, e)
		}
	}
	if len(logs) < 2 {
		return false
	}
	test := func(l string) string {
		f := strings.Fields(l)
		return f[len(f)-3]
	}
	return test(logs[0]) != test(logs[1])
}

// plainScheduleKey is the order the scheduler decides in a run of
// TestConcurrent, read the same from both layouts: its === CONT lines and
// its logs as one sequence in output order, then its subtest verdicts in
// their order (plain prints those after the parent's verdict, so they are
// not placed in the sequence).
func plainScheduleKey(lines []string) string {
	var events, verdicts []string
	for _, l := range lines {
		l = strings.TrimPrefix(l, frame)
		switch {
		case strings.HasPrefix(l, "=== CONT  "):
			events = append(events, "CONT "+strings.TrimSpace(strings.TrimPrefix(l, "=== CONT  ")))
		case strings.Contains(l, " step "):
			events = append(events, "LOG "+strings.TrimSpace(l))
		case strings.Contains(l, "--- PASS: TestConcurrent/"), strings.Contains(l, "--- FAIL: TestConcurrent/"):
			verdicts = append(verdicts, strings.TrimSpace(l))
		}
	}
	return strings.Join(events, ";") + "|" + strings.Join(verdicts, ";")
}

// plainMask is lines with the oracle's masks applied.
func plainMask(lines []string) []string {
	out := slices.Clone(lines)
	for i, l := range out {
		l = plainDurations.ReplaceAllString(l, "(Xs)")
		l = plainAddresses.ReplaceAllString(l, "0xX")
		out[i] = plainGoroutines.ReplaceAllString(l, "goroutine N")
	}
	return out
}

// plainCompare fails when got (plainOut's lines) and want (plain testing's)
// differ, showing the first differing line, each line quoted so a marker
// byte shows.
func plainCompare(t *testing.T, got, want []string) {
	t.Helper()
	if slices.Equal(got, want) {
		return
	}
	t.Fatalf("plainOut differs from plain -test.v=true:\n%s", lineDiff(plainQuoted(want), plainQuoted(got)))
}

// plainQuoted is lines joined for lineDiff.
func plainQuoted(lines []string) string {
	q := make([]string, len(lines))
	for i, l := range lines {
		q[i] = strconv.Quote(l)
	}
	return strings.Join(q, "\n")
}

// plainLines is b as the guest's lines: split at newlines, the one ending
// the output dropped (the host splits a guest's stdout the same way).
func plainLines(b []byte) []string {
	s := strings.TrimSuffix(string(b), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// plainCapture is a recorded stream, as lines.
func plainCapture(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return plainLines(b), nil
}

// plainCaptureLines is the recorded stream name under captures/, as lines.
func plainCaptureLines(t *testing.T, name string) []string {
	t.Helper()
	lines, err := plainCapture(filepath.Join(testWd, plainoutDir, "captures", name))
	if err != nil {
		t.Fatal(err)
	}
	return lines
}

// buildPlainout builds the fixture natively, with the host's Go, and
// returns the test binary. A Go older than 1.27 is refused by name: its
// testing writes no ^[ and no ^O or ^N under -test.v=test2json, so plainOut
// is not defined on the stream and the oracle would fail on shapes, not on
// a rule. Never a skip: a skip would let the oracle pass untested.
func buildPlainout(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "plainout.test")
	cmd := exec.Command("go", "test", "-c", "-trimpath", "-o", out, ".")
	cmd.Dir = filepath.Join(testWd, plainoutDir)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go test -c in %s: %v\n%s", plainoutDir, err, b)
	}
	if v := plainBuiltWith(t, out); plainOldGo(v) {
		t.Fatalf("the fixture was built with %s: TestPlainOutMatchesTesting needs Go 1.27 or newer. An older testing writes no ^[ and no ^O or ^N under -test.v=test2json, so plainOut is not defined on its stream (exec_plainout.go); point PATH at a Go 1.27+ toolchain", v)
	}
	return out
}

// TestPlainOutOldGoRefused is the oracle's refusal on a real old toolchain.
// With MANGOSIM_PLAINOUT_OLD_GO=<version> (go1.26.11) it runs
// TestPlainOutMatchesTesting again under GOTOOLCHAIN=<version> and wants it
// refused by name: failed (exit 1), the message naming the toolchain, and no
// skip. Without the variable it skips: the run builds this package with a
// second toolchain. It skips, naming the reason, when the toolchain is not
// in the module cache: the test never downloads one (buildWasmToolchain's
// rule).
func TestPlainOutOldGoRefused(t *testing.T) {
	old := os.Getenv("MANGOSIM_PLAINOUT_OLD_GO")
	if old == "" {
		t.Skip("set MANGOSIM_PLAINOUT_OLD_GO=go1.26.11 (in the module cache) to run: it builds this package with a second toolchain")
	}
	if testing.Short() {
		t.Skip("builds and runs the fixture")
	}
	mc, err := exec.Command("go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatalf("go env GOMODCACHE: %v", err)
	}
	tdir := filepath.Join(strings.TrimSpace(string(mc)), "golang.org", "toolchain@v0.0.1-"+old+"."+runtime.GOOS+"-"+runtime.GOARCH)
	if _, err := os.Stat(filepath.Join(tdir, "bin", "go")); err != nil {
		t.Skipf("toolchain %s is not in the module cache (%s): run GOTOOLCHAIN=%s go version once to fetch it", old, tdir, old)
	}
	cmd := exec.Command("go", "test", "-count=1", "-run", "^TestPlainOutMatchesTesting$", ".")
	cmd.Dir = testWd
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN="+old)
	b, err := cmd.CombinedOutput()
	rc := 0
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatal(err)
		}
		rc = ee.ExitCode()
	}
	if rc != 1 || !strings.Contains(string(b), "--- FAIL: TestPlainOutMatchesTesting") || !strings.Contains(string(b), "was built with "+old) || strings.Contains(string(b), "--- SKIP") {
		t.Fatalf("the oracle under GOTOOLCHAIN=%s: rc %d; want 1, a FAIL naming the toolchain and no skip\n%s", old, rc, b)
	}
}

// plainBuiltWith is the Go that built bin, read from its build information.
func plainBuiltWith(t *testing.T, bin string) string {
	t.Helper()
	bi, err := buildinfo.ReadFile(bin)
	if err != nil {
		t.Fatalf("the build information of %s: %v", bin, err)
	}
	return bi.GoVersion
}

// plainGoMinor is the minor version of v, a Go version as build information
// reports it (go1.27.3, go1.27rc1, go1.27.3-X:arenas), or -1 when v is not
// of the form go1.N (devel +abc..., go2.0.0, empty): a form that was not
// read is an old one.
func plainGoMinor(v string) int {
	major, rest, ok := strings.Cut(strings.TrimPrefix(v, "go"), ".")
	if !ok || major != "1" {
		return -1
	}
	i := strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' })
	if i < 0 {
		i = len(rest)
	}
	n, err := strconv.Atoi(rest[:i])
	if err != nil {
		return -1
	}
	return n
}

// plainOldGo reports whether v names a Go whose testing does not escape
// marker bytes: older than 1.27, or a version plainGoMinor cannot read.
func plainOldGo(v string) bool { return plainGoMinor(v) < 27 }

// TestPlainOutGoMinor pins the oracle's toolchain gate: 27 is the first Go
// whose testing escapes marker bytes, on each side of it one row, and a
// version that is not read is an old one.
func TestPlainOutGoMinor(t *testing.T) {
	for _, c := range []struct {
		v     string
		minor int
		old   bool
	}{
		{"go1.26.11", 26, true},
		{"go1.27", 27, false},
		{"go1.27rc1", 27, false},
		{"go1.27.3", 27, false},
		{"go1.27.3-X:arenas", 27, false},
		{"go1.28", 28, false},
		{"go1.0", 0, true},
		{"devel +abc123 2026-11-28", -1, true},
		{"go1", -1, true},
		{"go1.x", -1, true},
		{"go2.0.0", -1, true},
		{"", -1, true},
	} {
		if minor, old := plainGoMinor(c.v), plainOldGo(c.v); minor != c.minor || old != c.old {
			t.Errorf("Go %q: minor %d, old %v; want %d, %v", c.v, minor, old, c.minor, c.old)
		}
	}
}

// runPlainout runs bin with env (nil: this test's) and args, and returns
// its exit code and its output lines. Stdout and stderr deliberately share
// one file: the guest's trace records one stream in write order, and
// plainOut reads that.
func runPlainout(t *testing.T, env []string, bin string, args ...string) (int, []string) {
	t.Helper()
	f := filepath.Join(t.TempDir(), "out")
	h, err := os.Create(f)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = h, h
	err = cmd.Run()
	h.Close()
	b, err2 := os.ReadFile(f)
	if err2 != nil {
		t.Fatal(err2)
	}
	rc := 0
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatal(err)
		}
		rc = ee.ExitCode()
	}
	return rc, plainLines(b)
}

// plainRow is one small stream and what plainOut makes of it.
type plainRow struct {
	name string
	// in is the test2json stream; want is plainOut's lines.
	in, want []string
	// plainWould is what plain testing itself prints for the rows that pin an
	// intended difference: want must differ from it ("" rows: none).
	plainWould []string
}

// plainRows is the table of TestPlainOutRows and of the corpus of
// TestPlainOutKeepsLines: the plan's boundary rows, its two intended
// differences, the markers, raw output before a frame on the same line,
// the lazy === NAME, the parent rule, and malformed lines.
func plainRows() []plainRow {
	ru := "=== RUN   "
	pa := "--- PASS: "
	return []plainRow{
		{"empty", nil, []string{}, nil},
		{"no frame is identity",
			[]string{ru + "T", "    x.go:1: raw " + esc + "[31m red", "    --- PASS: T/a (0.00s)", pa + "T (0.00s)", "PASS"},
			[]string{ru + "T", "    x.go:1: raw " + esc + "[31m red", "    --- PASS: T/a (0.00s)", pa + "T (0.00s)", "PASS"},
			nil},
		// plainStrip: a stream with no frame fails closed.
		{"no frame: ^O, ^N and an escaped ^V go, the rest stays",
			[]string{ru + "T", "    x.go:1: raw " + errB + " and " + esc + frame + " end" + errE, esc + esc + errE + "x", pa + "T (0.00s)"},
			[]string{ru + "T", "    x.go:1: raw  and  end", esc + "x", pa + "T (0.00s)"},
			nil},
		{"frame after raw output, then death with no verdict",
			[]string{"starting " + frame + ru + "TestA", errB + "    x.go:21: boom" + errE},
			[]string{"starting " + ru + "TestA", "    x.go:21: boom"}, nil},
		{"frame after raw output only, mid-line on every line",
			[]string{"a " + frame + ru + "T", "b " + frame + ru + "T/a", "c " + frame + pa + "T/a (0.00s)", "d " + frame + pa + "T (0.00s)"},
			[]string{"a " + ru + "T", "b " + ru + "T/a", "c d " + pa + "T (0.00s)", "    " + pa + "T/a (0.00s)"}, nil},
		{"raw first line, then a framed subtest",
			[]string{"raw", frame + ru + "T", frame + ru + "T/a", frame + pa + "T/a (0.00s)", frame + pa + "T (0.00s)"},
			[]string{"raw", ru + "T", ru + "T/a", pa + "T (0.00s)", "    " + pa + "T/a (0.00s)"}, nil},
		{"a ^V in raw output before the frame goes",
			[]string{"a" + frame + "b" + frame + ru + "T", frame + pa + "T (0.00s)"},
			[]string{"ab" + ru + "T", pa + "T (0.00s)"}, nil},
		{"frame only on the last line", []string{"    x.go:1: log", frame + "FAIL"}, []string{"    x.go:1: log", "FAIL"}, nil},
		{"cut after a subtest's verdict",
			[]string{frame + ru + "T", frame + ru + "T/a", frame + pa + "T/a (0.00s)"},
			[]string{ru + "T", ru + "T/a", "    " + pa + "T/a (0.00s)"}, nil},
		{"cut inside an escape pair",
			[]string{frame + ru + "T", "    x.go:1: cut " + esc},
			[]string{ru + "T", "    x.go:1: cut "}, nil},
		{"verdict for a test never started",
			[]string{frame + ru + "T", frame + ru + "T/a", frame + pa + "T/a/ghost (0.00s)", frame + pa + "T/a (0.00s)", frame + pa + "T (0.00s)"},
			[]string{ru + "T", ru + "T/a", pa + "T (0.00s)", "    " + pa + "T/a (0.00s)", "        " + pa + "T/a/ghost (0.00s)"}, nil},
		{"=== NAME for a test never started",
			[]string{frame + ru + "T", frame + "=== NAME  T/ghost", "    x.go:1: log", frame + pa + "T (0.00s)"},
			[]string{ru + "T", "=== NAME  T/ghost", "    x.go:1: log", pa + "T (0.00s)"}, nil},
		{"a death at depth 2 leaves two parents' lists",
			[]string{frame + ru + "T", frame + ru + "T/a", frame + ru + "T/a/x", frame + pa + "T/a/x (0.00s)", frame + pa + "T/a (0.00s)", frame + ru + "T/b", frame + ru + "T/b/c", frame + pa + "T/b/c (0.00s)"},
			[]string{ru + "T", ru + "T/a", ru + "T/a/x", ru + "T/b", ru + "T/b/c", "    " + pa + "T/a (0.00s)", "        " + pa + "T/a/x (0.00s)", "        " + pa + "T/b/c (0.00s)"},
			[]string{ru + "T", ru + "T/a", ru + "T/a/x", ru + "T/b", ru + "T/b/c"}},
		{"a raw four-space print moves one === NAME line up",
			[]string{frame + ru + "T", frame + ru + "T/a", frame + pa + "T/a (0.00s)", frame + "=== NAME  T", "    raw four spaces", "    x.go:1: parent", frame + pa + "T (0.00s)"},
			[]string{ru + "T", ru + "T/a", "=== NAME  T", "    raw four spaces", "    x.go:1: parent", pa + "T (0.00s)", "    " + pa + "T/a (0.00s)"},
			[]string{ru + "T", ru + "T/a", "    raw four spaces", "=== NAME  T", "    x.go:1: parent", pa + "T (0.00s)", "    " + pa + "T/a (0.00s)"}},
		{"three spaces is not a log line",
			[]string{frame + ru + "T", frame + ru + "T/a", frame + pa + "T/a (0.00s)", frame + "=== NAME  T", "   raw three", "    x.go:1: parent", frame + pa + "T (0.00s)"},
			[]string{ru + "T", ru + "T/a", "   raw three", "=== NAME  T", "    x.go:1: parent", pa + "T (0.00s)", "    " + pa + "T/a (0.00s)"}, nil},
		{"five spaces is a log line",
			[]string{frame + ru + "T", frame + ru + "T/a", frame + "=== NAME  T", "     five", frame + pa + "T (0.00s)"},
			[]string{ru + "T", ru + "T/a", "=== NAME  T", "     five", pa + "T (0.00s)"}, nil},
		{"^O and ^N stripped",
			[]string{frame + ru + "T", errB + "    x.go:1: boom" + errE, "    second" + errE, frame + "--- FAIL: T (0.00s)", frame + "FAIL"},
			[]string{ru + "T", "    x.go:1: boom", "    second", "--- FAIL: T (0.00s)", "FAIL"}, nil},
		{"escaped markers unescaped",
			[]string{frame + ru + "T", "    x.go:1: " + esc + frame + " " + esc + errB + " " + esc + errE + " " + esc + esc + " end", frame + pa + "T (0.00s)"},
			[]string{ru + "T", "    x.go:1: " + frame + " " + errB + " " + errE + " " + esc + " end", pa + "T (0.00s)"}, nil},
		{"an ANSI sequence is not an escape pair",
			[]string{frame + ru + "T", "raw " + esc + "[31m red " + esc + "[0m end", frame + pa + "T (0.00s)"},
			[]string{ru + "T", "raw " + esc + "[31m red " + esc + "[0m end", pa + "T (0.00s)"}, nil},
		// A bare ESC the guest printed with no newline, then testing's frame
		// or error-line start on the same line (plainTestingMark): the ESC is
		// the guest's and stays; the marker is testing's and goes.
		{"a bare ESC before a frame on the same line: === RUN",
			[]string{frame + ru + "TestA", "x" + esc + frame + ru + "TestB", frame + "--- FAIL: TestA (0.00s)"},
			[]string{ru + "TestA", "x" + esc + ru + "TestB", "--- FAIL: TestA (0.00s)"}, nil},
		{"a bare ESC before a frame on the same line: every frame word",
			[]string{frame + ru + "T", "x" + esc + frame + "=== PAUSE T/p", "x" + esc + frame + "=== CONT  T/p", "x" + esc + frame + "=== NAME  T", "x" + esc + frame + ru + "T2", "x" + esc + frame + "--- PASS: T3 (0.00s)", "x" + esc + frame + "--- SKIP: T4 (0.00s)", "x" + esc + frame + "--- FAIL: T (0.00s)"},
			[]string{ru + "T", "x" + esc + "=== PAUSE T/p", "x" + esc + "=== CONT  T/p", "x" + esc + "x" + esc + ru + "T2", "x" + esc + "--- PASS: T3 (0.00s)", "x" + esc + "--- SKIP: T4 (0.00s)", "x" + esc + "--- FAIL: T (0.00s)"}, nil},
		{"a bare ESC before an error line on the same line",
			[]string{frame + ru + "T", "x" + esc + errB + "    x.go:21: boom" + errE, frame + "--- FAIL: T (0.00s)"},
			[]string{ru + "T", "x" + esc + "    x.go:21: boom", "--- FAIL: T (0.00s)"}, nil},
		{"two bare ESCs before a frame on the same line",
			[]string{frame + ru + "T", "x" + esc + esc + frame + ru + "T/a", frame + pa + "T/a (0.00s)", frame + pa + "T (0.00s)"},
			[]string{ru + "T", "x" + esc + esc + ru + "T/a", pa + "T (0.00s)", "    " + pa + "T/a (0.00s)"}, nil},
		{"a bare ESC at the end of a line, no marker after it: a cut, gone",
			[]string{frame + ru + "T", "x" + esc, frame + pa + "T (0.00s)"},
			[]string{ru + "T", "x", pa + "T (0.00s)"}, nil},
		// The other reading of ESC ^V: the test's own byte, escaped. After
		// any text but a frame word (or, after ^O, an error line's indent)
		// the pair stays the test's.
		{"a test's own escaped ^V before ordinary text is its byte",
			[]string{frame + ru + "T", "    x.go:1: " + esc + frame + " end", frame + pa + "T (0.00s)"},
			[]string{ru + "T", "    x.go:1: " + frame + " end", pa + "T (0.00s)"}, nil},
		{"a bare ESC before ^V and a prefix of a keyword is the test's escaped ^V",
			[]string{frame + ru + "T", "x" + esc + frame + "=== RU   T", frame + pa + "T (0.00s)"},
			[]string{ru + "T", "x" + frame + "=== RU   T", pa + "T (0.00s)"}, nil},
		{"a bare ESC before ^V and an extension of a keyword is the test's escaped ^V",
			[]string{frame + ru + "T", "x" + esc + frame + "=== RUNS   T", frame + pa + "T (0.00s)"},
			[]string{ru + "T", "x" + frame + "=== RUNS   T", pa + "T (0.00s)"}, nil},
		{"a bare ESC before a bare frame is the test's escaped ^V",
			[]string{frame + ru + "T", "x" + esc + frame, frame + pa + "T (0.00s)"},
			[]string{ru + "T", "x" + frame, pa + "T (0.00s)"}, nil},
		{"a bare ESC before ^O and three spaces is the test's escaped ^O",
			[]string{frame + ru + "T", "x" + esc + errB + "   x" + errE, frame + "--- FAIL: T (0.00s)"},
			[]string{ru + "T", "x" + errB + "   x", "--- FAIL: T (0.00s)"}, nil},
		{"a bare ESC before ^O and five spaces is before an error line",
			[]string{frame + ru + "T", "x" + esc + errB + "     x" + errE, frame + "--- FAIL: T (0.00s)"},
			[]string{ru + "T", "x" + esc + "     x", "--- FAIL: T (0.00s)"}, nil},
		// The exception the promise allows: the same bytes as a log line's
		// own ^V right before text that begins a frame word. The two cannot
		// be told apart; plainOut reads a frame, keeps the ESC and drops the
		// ^V (on origin/main it printed "    x.go:1: ^V=== RUN   Fake").
		{"a test's own escaped ^V before a frame word: read as a bare ESC and a frame",
			[]string{frame + ru + "T", "    x.go:1: " + esc + frame + "=== RUN   Fake", frame + pa + "T (0.00s)"},
			[]string{ru + "T", "    x.go:1: " + esc + ru + "Fake", pa + "T (0.00s)"}, nil},
		{"a frame at column 0 only, then death: the held verdict is indented at the end",
			[]string{frame + ru + "T", "    x.go:1: log", frame + "--- PASS: T/a (0.00s)"},
			[]string{ru + "T", "    x.go:1: log", "    " + pa + "T/a (0.00s)"}, nil},
		{"malformed: a bare ESC before a frame, CRLF, trailing space, comment, two words",
			[]string{frame + ru + "T", "x" + esc + frame + ru + "T/a\r", "x" + esc + frame + ru + "T/b ", "x" + esc + frame + "=== RUN   T U", "x" + esc + frame + "--- PASS: T (0.00s) # done"},
			[]string{ru + "T", "x" + esc + ru + "T/a\r", "x" + esc + ru + "T/b ", "x" + esc + "=== RUN   T U", "x" + esc + "--- PASS: T (0.00s) # done"}, nil},
		// Review 3828 item 3: where a ^N tells the readings apart, and the
		// shapes plainOut's comment names as misread.
		{"a one-line t.Error's own ^V before a frame word ends in ^N: the test's byte",
			[]string{frame + ru + "T", errB + "    x.go:1: " + esc + frame + "--- PASS: T (0.00s)" + errE, frame + "--- FAIL: T (0.00s)"},
			[]string{ru + "T", "    x.go:1: " + frame + "--- PASS: T (0.00s)", "--- FAIL: T (0.00s)"}, nil},
		// A ^N before the line's end still tells: plainFrameWord reads any ^N
		// in what follows the ^V, not only one at the line's end, so a log
		// line's own ^V stays the test's byte with the ^N mid-line too.
		{"an escaped ^N mid-line after an escaped frame word is the test's own text",
			[]string{frame + ru + "T", "    x.go:1: " + esc + frame + "=== RUN   T" + esc + errE + " x", frame + pa + "T (0.00s)"},
			[]string{ru + "T", "    x.go:1: " + frame + "=== RUN   T" + errE + " x", pa + "T (0.00s)"}, nil},
		{"misread: a multi-line t.Error's first line, its own ^V before a frame word, no ^N yet",
			[]string{frame + ru + "T", errB + "    x.go:1: " + esc + frame + "=== RUN   Fake", "        more" + errE, frame + "--- FAIL: T (0.00s)"},
			[]string{ru + "T", "    x.go:1: " + esc + ru + "Fake", "        more", "--- FAIL: T (0.00s)"}, nil},
		{"misread: a t.Log line, its own ^O before four spaces",
			[]string{frame + ru + "T", "    x.go:1: " + esc + errB + "    y", frame + pa + "T (0.00s)"},
			[]string{ru + "T", "    x.go:1: " + esc + "    y", pa + "T (0.00s)"}, nil},
		{"misread: a one-line t.Error, its own ^O before four spaces (the ^N does not tell)",
			[]string{frame + ru + "T", errB + "    x.go:1: " + esc + errB + "    y" + errE, frame + "--- FAIL: T (0.00s)"},
			[]string{ru + "T", "    x.go:1: " + esc + "    y", "--- FAIL: T (0.00s)"}, nil},
		{"misread: a bare ESC before a frame the stream's end cut prints testing's ^V",
			[]string{frame + ru + "T", "x" + esc + frame + "=== RU"},
			[]string{ru + "T", "x" + frame + "=== RU"}, nil},
		// Review 3828 item 4: the frames plainStream.line reads by default.
		{"a bare ESC before ^VPASS, ^VFAIL, === ATTR, === ARTIFACTS and testing's two messages",
			[]string{frame + ru + "T", "x" + esc + frame + "=== ATTR  T k v", "x" + esc + frame + "=== ARTIFACTS T /d", frame + pa + "T (0.00s)", "x" + esc + frame + "PASS", "x" + esc + frame + "FAIL", "x" + esc + frame + "FAIL: package testing must run tests", "x" + esc + frame + "testing: race detected outside of test execution"},
			[]string{ru + "T", "x" + esc + "=== ATTR  T k v", "x" + esc + "=== ARTIFACTS T /d", pa + "T (0.00s)", "x" + esc + "PASS", "x" + esc + "FAIL", "x" + esc + "FAIL: package testing must run tests", "x" + esc + "testing: race detected outside of test execution"}, nil},
		{"two unescaped ^Vs on one line: the last is the frame",
			[]string{frame + ru + "T", "a" + frame + "b" + frame + "=== NAME  T", frame + pa + "T (0.00s)"},
			[]string{ru + "T", "ab" + pa + "T (0.00s)"}, nil},
		{"an empty line and an ESC-only line after a bare ESC",
			[]string{frame + ru + "T", "x" + esc, "", esc, esc + esc, frame + pa + "T (0.00s)"},
			[]string{ru + "T", "x", "", "", esc, pa + "T (0.00s)"}, nil},
		{"a raw ^O or ^N anywhere is dropped",
			[]string{"raw " + errB + " mid " + errE, frame + "FAIL"},
			[]string{"raw  mid ", "FAIL"}, nil},
		{"^O before three spaces",
			[]string{frame + ru + "T", errB + "   x", frame + pa + "T (0.00s)"},
			[]string{ru + "T", "   x", pa + "T (0.00s)"}, nil},
		{"raw output before a frame on the same line: a verdict",
			[]string{frame + ru + "T", "foo" + frame + pa + "T (0.00s)", frame + "FAIL"},
			[]string{ru + "T", "foo" + pa + "T (0.00s)", "FAIL"}, nil},
		{"raw output before a frame on the same line: a held verdict",
			[]string{frame + ru + "T", frame + ru + "T/a", "foo" + frame + pa + "T/a (0.00s)", frame + ru + "T/b", frame + pa + "T/b (0.00s)", frame + pa + "T (0.00s)"},
			[]string{ru + "T", ru + "T/a", "foo" + ru + "T/b", pa + "T (0.00s)", "    " + pa + "T/a (0.00s)", "    " + pa + "T/b (0.00s)"}, nil},
		{"raw output before a frame on the same line: a === NAME plain prints",
			[]string{frame + ru + "T", frame + ru + "T/a", "foo" + frame + "=== NAME  T", "    x.go:1: parent", frame + pa + "T (0.00s)"},
			[]string{ru + "T", ru + "T/a", "foo=== NAME  T", "    x.go:1: parent", pa + "T (0.00s)"}, nil},
		{"raw output before a frame on the same line: a === NAME plain needs not",
			[]string{frame + ru + "T", "foo" + frame + "=== NAME  T", "    x.go:1: log", frame + pa + "T (0.00s)"},
			[]string{ru + "T", "foo    x.go:1: log", pa + "T (0.00s)"}, nil},
		{"raw output before a frame on the same line: the last line",
			[]string{frame + ru + "T", frame + pa + "T (0.00s)", "foo" + frame + "=== NAME  "},
			[]string{ru + "T", pa + "T (0.00s)", "foo"}, nil},
		{"the dot shape of TestDotThenError",
			[]string{"." + errB + "    x.go:1: boom" + errE, frame + "--- FAIL: T (0.00s)", frame + "FAIL"},
			[]string{".    x.go:1: boom", "--- FAIL: T (0.00s)", "FAIL"}, nil},
		{"lazy === NAME: printed when plain's last name differs",
			[]string{frame + ru + "T", frame + ru + "T/a", frame + pa + "T/a (0.00s)", frame + "=== NAME  T", "    x.go:1: parent", frame + pa + "T (0.00s)"},
			[]string{ru + "T", ru + "T/a", "=== NAME  T", "    x.go:1: parent", pa + "T (0.00s)", "    " + pa + "T/a (0.00s)"}, nil},
		{"lazy === NAME: one plain needs not is dropped",
			[]string{frame + ru + "T", "    x.go:1: a", frame + "=== NAME  T", "    x.go:1: b", frame + pa + "T (0.00s)"},
			[]string{ru + "T", "    x.go:1: a", "    x.go:1: b", pa + "T (0.00s)"}, nil},
		{"lazy === NAME: none before the first name",
			[]string{frame + "=== NAME  T", "    x.go:1: first"},
			[]string{"    x.go:1: first"}, nil},
		{"empty === NAME: dropped, and it names no log line",
			[]string{frame + ru + "T", frame + pa + "T (0.00s)", frame + "=== NAME  ", "    raw after", frame + "PASS"},
			[]string{ru + "T", pa + "T (0.00s)", "    raw after", "PASS"}, nil},
		{"parent: t.Run(\"a/b\") after a finished nested a",
			[]string{frame + ru + "T", frame + ru + "T/a", frame + ru + "T/a/b", frame + pa + "T/a/b (0.00s)", frame + pa + "T/a (0.00s)", frame + ru + "T/a/b#01", frame + pa + "T/a/b#01 (0.00s)", frame + pa + "T (0.00s)"},
			[]string{ru + "T", ru + "T/a", ru + "T/a/b", ru + "T/a/b#01", pa + "T (0.00s)", "    " + pa + "T/a (0.00s)", "        " + pa + "T/a/b (0.00s)", "    " + pa + "T/a/b#01 (0.00s)"}, nil},
		{"parent: a paused parallel sibling is not one",
			[]string{frame + ru + "T", frame + ru + "T/a", frame + "=== PAUSE T/a", frame + "=== NAME  T", frame + ru + "T/a/b", frame + pa + "T/a/b (0.00s)", frame + pa + "T (0.00s)"},
			[]string{ru + "T", ru + "T/a", "=== PAUSE T/a", ru + "T/a/b", pa + "T (0.00s)", "    " + pa + "T/a/b (0.00s)"}, nil},
		{"parent: a prefix not at a slash is not one",
			[]string{frame + ru + "T", frame + ru + "T/ab", frame + pa + "T/abc (0.00s)", frame + pa + "T (0.00s)"},
			[]string{ru + "T", ru + "T/ab", pa + "T (0.00s)", "    " + pa + "T/abc (0.00s)"}, nil},
		{"-test.count=2 restarts a name",
			[]string{frame + ru + "T", frame + ru + "T/a", frame + pa + "T/a (0.00s)", frame + pa + "T (0.00s)", frame + "=== NAME  ", frame + ru + "T", frame + ru + "T/a", frame + pa + "T/a (0.00s)", frame + pa + "T (0.00s)", frame + "PASS"},
			[]string{ru + "T", ru + "T/a", pa + "T (0.00s)", "    " + pa + "T/a (0.00s)", ru + "T", ru + "T/a", pa + "T (0.00s)", "    " + pa + "T/a (0.00s)", "PASS"}, nil},
		{"=== PAUSE and === CONT",
			[]string{frame + ru + "T", frame + ru + "T/p", "    x.go:1: before", frame + "=== PAUSE T/p", frame + "=== NAME  T", "    x.go:1: parent", frame + "=== CONT  T/p", "    x.go:1: after", frame + pa + "T/p (0.00s)", frame + pa + "T (0.00s)", frame + "PASS"},
			[]string{ru + "T", ru + "T/p", "    x.go:1: before", "=== PAUSE T/p", "=== NAME  T", "    x.go:1: parent", "=== CONT  T/p", "    x.go:1: after", pa + "T (0.00s)", "    " + pa + "T/p (0.00s)", "PASS"}, nil},
		{"=== ATTR names the test after the keyword",
			[]string{frame + ru + "T", frame + "=== ATTR  T key value", "    x.go:1: log", frame + pa + "T (0.00s)"},
			[]string{ru + "T", "=== ATTR  T key value", "    x.go:1: log", pa + "T (0.00s)"}, nil},
		{"malformed: CRLF", []string{frame + ru + "T\r", frame + pa + "T\r (0.00s)"}, []string{ru + "T\r", pa + "T\r (0.00s)"}, nil},
		{"malformed: trailing space", []string{frame + ru + "T ", frame + pa + "T  (0.00s)"}, []string{ru + "T ", pa + "T  (0.00s)"}, nil},
		{"malformed: trailing comment", []string{frame + ru + "T", frame + pa + "T (0.00s) # done", frame + "FAIL"}, []string{ru + "T", pa + "T (0.00s) # done", "FAIL"}, nil},
		{"malformed: empty line", []string{frame + ru + "T", "", frame + pa + "T (0.00s)"}, []string{ru + "T", "", pa + "T (0.00s)"}, nil},
		{"malformed: a bare frame", []string{frame + ru + "T", frame, frame + pa + "T (0.00s)"}, []string{ru + "T", "", pa + "T (0.00s)"}, nil},
		{"malformed: a prefix of a keyword", []string{frame + "=== RU   T", frame + "--- PAS: T (0.00s)"}, []string{"=== RU   T", "--- PAS: T (0.00s)"}, nil},
		{"malformed: an extension of a keyword", []string{frame + "=== RUNS   T", frame + "--- PASSED: T (0.00s)"}, []string{"=== RUNS   T", "--- PASSED: T (0.00s)"}, nil},
		{"malformed: two words in a name",
			[]string{frame + ru + "T U", frame + ru + "T U/a", frame + pa + "T U/a (0.00s)", frame + pa + "T U (0.00s)"},
			[]string{ru + "T U", ru + "T U/a", pa + "T U (0.00s)", "    " + pa + "T U/a (0.00s)"}, nil},
		{"malformed: an empty name", []string{frame + ru, frame + pa + " (0.00s)"}, []string{ru, pa + " (0.00s)"}, nil},
		{"malformed: a verdict with no duration",
			[]string{frame + ru + "T", frame + ru + "T/a", frame + pa + "T/a", frame + pa + "T"},
			[]string{ru + "T", ru + "T/a", pa + "T", "    " + pa + "T/a"}, nil},
		{"a verdict under a parent never started is a top-level one",
			[]string{frame + ru + "T/a", frame + pa + "T/a (0.00s)", frame + pa + "T (0.00s)"},
			[]string{ru + "T/a", pa + "T/a (0.00s)", pa + "T (0.00s)"}, nil},
		{"a verdict whose nearest prefix finished goes under the next one running",
			[]string{frame + ru + "T", frame + ru + "T/a", frame + pa + "T/a (0.00s)", frame + pa + "T/a/x (0.00s)", frame + pa + "T (0.00s)"},
			[]string{ru + "T", ru + "T/a", pa + "T (0.00s)", "    " + pa + "T/a (0.00s)", "    " + pa + "T/a/x (0.00s)"}, nil},
		{"-test.count=2: a restarted parent adopts a name it did not have",
			[]string{frame + ru + "T", frame + ru + "T/iter1", frame + pa + "T/iter1 (0.00s)", frame + pa + "T (0.00s)", frame + "=== NAME  ", frame + ru + "T", frame + ru + "T/iter2", frame + pa + "T/iter2 (0.00s)", frame + pa + "T (0.00s)", frame + "PASS"},
			[]string{ru + "T", ru + "T/iter1", pa + "T (0.00s)", "    " + pa + "T/iter1 (0.00s)", ru + "T", ru + "T/iter2", pa + "T (0.00s)", "    " + pa + "T/iter2 (0.00s)", "PASS"}, nil},
		{"-test.count=2 dies in iteration 2 after a sub-subtest verdict: the tail holds each list once",
			[]string{frame + ru + "T", frame + ru + "T/a", frame + ru + "T/a/x", frame + pa + "T/a/x (0.00s)", frame + pa + "T/a (0.00s)", frame + pa + "T (0.00s)", frame + "=== NAME  ", frame + ru + "T", frame + ru + "T/a", frame + ru + "T/a/x", frame + pa + "T/a/x (0.00s)"},
			[]string{ru + "T", ru + "T/a", ru + "T/a/x", pa + "T (0.00s)", "    " + pa + "T/a (0.00s)", "        " + pa + "T/a/x (0.00s)", ru + "T", ru + "T/a", ru + "T/a/x", "        " + pa + "T/a/x (0.00s)"},
			[]string{ru + "T", ru + "T/a", ru + "T/a/x", pa + "T (0.00s)", "    " + pa + "T/a (0.00s)", "        " + pa + "T/a/x (0.00s)", ru + "T", ru + "T/a", ru + "T/a/x"}},
		{"a verdict that arrives after its parent's: the tail holds it once",
			[]string{frame + ru + "T", frame + ru + "T/y", frame + pa + "T/y (0.00s)", frame + "=== PAUSE T/x", frame + pa + "T (0.00s)", frame + pa + "T/x (0.00s)"},
			[]string{ru + "T", ru + "T/y", "=== PAUSE T/x", pa + "T (0.00s)", "    " + pa + "T/y (0.00s)", "    " + pa + "T/x (0.00s)"}, nil},
		{"a name that restarts while holding a list: the list is the tail's",
			[]string{frame + ru + "T", frame + ru + "T/a", frame + ru + "T/a/x", frame + pa + "T/a/x (0.00s)", frame + ru + "T/a", frame + pa + "T/a (0.00s)", frame + pa + "T (0.00s)"},
			[]string{ru + "T", ru + "T/a", ru + "T/a/x", ru + "T/a", pa + "T (0.00s)", "    " + pa + "T/a (0.00s)", "        " + pa + "T/a/x (0.00s)"}, nil},
		// Out of contract: plainOut is defined only for a guest whose testing
		// escapes marker bytes (guestErrMarks, Go 1.27+). go1.25 and go1.26
		// write no ^[ and no ^O or ^N, so in their stream this line's ^O, ^N
		// and ^V are the test's own, logged: plainClean strips the first two
		// and lastMark reads the ^V as a frame, so the line comes out with
		// them gone (and split, were what follows the ^V shaped like a
		// keyword). The row pins what comes out, so a change is visible.
		{"out of contract: a go1.26 stream where the test logs ^O, ^N and ^V",
			[]string{frame + ru + "T", "    x.go:1: own " + errB + " and " + errE + " and " + frame + " end", frame + pa + "T (0.00s)"},
			[]string{ru + "T", "    x.go:1: own  and  and  end", pa + "T (0.00s)"}, nil},
	}
}

// TestPlainOutRows runs the table.
func TestPlainOutRows(t *testing.T) {
	for _, r := range plainRows() {
		t.Run(r.name, func(t *testing.T) {
			got := plainOut(r.in)
			plainCompare(t, got, r.want)
			if r.plainWould != nil && slices.Equal(got, r.plainWould) {
				t.Fatalf("no intended difference: plainOut printed plain's own lines")
			}
		})
	}
}

// TestPlainOutKeepsLines is the plan's data-loss property over a corpus
// (the recorded streams, every cut of them, and the rows): besides === NAME
// lines and marker bytes, plainOut drops no line. Each line of the stream
// (raw output before a frame and the frame's line count as two) is in the
// output as a multiset, without its leading spaces (plainOut adds the ===
// NAME lines plain prints and indents held verdicts), and a stream with no
// ESC in it leaves no ^V, ^O or ^N (an escaped marker is the test's own
// byte and stays). A stream with no frame comes back line for line, each
// line with no ^V, ^O or ^N, and unchanged when it held none.
func TestPlainOutKeepsLines(t *testing.T) {
	corpus := plainRows()
	for _, c := range plainCaptures {
		if *updateGolden {
			continue // being recorded
		}
		in := plainCaptureLines(t, c.name+".test2json")
		for cut := 0; cut <= len(in); cut++ {
			corpus = append(corpus, plainRow{name: c.name + " cut " + strconv.Itoa(cut), in: in[:cut]})
		}
	}
	for _, r := range corpus {
		out := plainOut(r.in)
		framed := slices.ContainsFunc(r.in, func(l string) bool { return plainFrame(l) >= 0 })
		if !framed {
			if len(out) != len(r.in) {
				t.Errorf("%s: a stream with no frame came back with %d lines, want %d", r.name, len(out), len(r.in))
				continue
			}
			for i, l := range out {
				if strings.ContainsAny(l, frame+errB+errE) {
					t.Errorf("%s: a stream with no frame kept a marker byte: %q", r.name, l)
				}
				if !strings.ContainsAny(r.in[i], frame+errB+errE) && l != r.in[i] {
					t.Errorf("%s: line %d had no marker byte and came back changed: %q, want %q", r.name, i, l, r.in[i])
				}
			}
			continue // a plain stream: line for line
		}
		var frags []string // raw output before a frame: plainOut prints it at the head of the next line
		want := map[string]int{}
		for _, l := range r.in {
			if j := plainFrame(l); j >= 0 {
				if j > 0 {
					frags = append(frags, plainCleanTo(l, j))
					want[plainCleanTo(l, j)]++
				}
				l = plainClean(l[j+1:])
			} else {
				l = plainClean(l)
			}
			if !strings.HasPrefix(l, "=== NAME  ") {
				want[strings.TrimLeft(l, " ")]++
			}
		}
		escaped := strings.Contains(strings.Join(r.in, ""), esc)
		got := map[string]int{}
		for _, l := range out {
			if !escaped && strings.ContainsAny(l, frame+errB+errE) {
				t.Errorf("%s: a marker byte remains: %q", r.name, l)
			}
			trimmed := false
			for len(frags) > 0 && strings.HasPrefix(l, frags[0]) {
				got[frags[0]]++ // want counts the fragment on its own; a held verdict's joins the next one's
				l = strings.TrimPrefix(l, frags[0])
				frags = frags[1:]
				trimmed = true
			}
			if trimmed && l == "" {
				continue
			}
			if !strings.HasPrefix(strings.TrimLeft(l, " "), "=== NAME  ") {
				got[strings.TrimLeft(l, " ")]++
			}
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: lines differ from the stream's\n got %v\nwant %v", r.name, got, want)
		}
	}
}

// TestPlainOutRawPrefix is the property of a frame that is not at column 0
// (review 3758: a TestMain banner with no newline, then a death with no
// verdict): over framed samples (formatSample and the recorded streams),
// raw output glued in front of one line in turn (the first and the last
// among them), of every line, or printed as a line of its own before the
// stream, leaves no marker byte that plainOut of the sample does not
// leave (an escaped one, the test's own), and the plain text is otherwise
// the sample's: the same lines once the raw output, the empty lines and the
// === NAME lines (which a raw print before a log line can move) are taken
// out.
func TestPlainOutRawPrefix(t *testing.T) {
	const raw = "starting "
	samples := map[string][]string{"formatSample": formatSample().asWritten()}
	for _, c := range plainCaptures {
		if !*updateGolden {
			samples[c.name] = plainCaptureLines(t, c.name+".test2json")
		}
	}
	markers := func(ls []string) int {
		n := 0
		for _, l := range ls {
			n += strings.Count(l, frame) + strings.Count(l, errB) + strings.Count(l, errE)
		}
		return n
	}
	text := func(ls []string) []string {
		var out []string
		for _, l := range strings.Split(strings.ReplaceAll(strings.Join(ls, "\n"), raw, ""), "\n") {
			if l != "" && !strings.HasPrefix(strings.TrimLeft(l, " "), "=== NAME  ") {
				out = append(out, l)
			}
		}
		return out
	}
	glue := func(in []string, at func(int) bool) []string {
		out := slices.Clone(in)
		for i := range out {
			if at(i) {
				out[i] = raw + out[i]
			}
		}
		return out
	}
	for _, name := range slices.Sorted(maps.Keys(samples)) {
		in := samples[name]
		if len(in) == 0 || strings.Contains(strings.Join(in, ""), raw) {
			t.Fatalf("%s: the sample is empty or already holds %q", name, raw)
		}
		want := plainOut(in)
		cases := map[string][]string{
			"first only":       glue(in, func(i int) bool { return i == 0 }),
			"last only":        glue(in, func(i int) bool { return i == len(in)-1 }),
			"every line":       glue(in, func(int) bool { return true }),
			"a raw line first": append([]string{raw}, in...),
		}
		for i := range in {
			cases["line "+strconv.Itoa(i)] = glue(in, func(j int) bool { return j == i })
		}
		for _, c := range slices.Sorted(maps.Keys(cases)) {
			got := plainOut(cases[c])
			if m, w := markers(got), markers(want); m != w {
				t.Errorf("%s, %s: %d marker bytes, want %d (the sample's own)\n%q", name, c, m, w, got)
			}
			if g, w := text(got), text(want); !slices.Equal(g, w) {
				t.Errorf("%s, %s: the plain text differs from the sample's\n got %q\nwant %q", name, c, g, w)
			}
		}
	}
}

// TestPlainOutHeld10000 holds ten thousand subtest verdicts under one
// parent: the walk for a parent is over the name's slashes, never over the
// tests seen, so the re-lay stays one pass.
func TestPlainOutHeld10000(t *testing.T) {
	const n = 10000
	in := []string{frame + "=== RUN   T"}
	for i := range n {
		in = append(in, frame+"=== RUN   T/s"+strconv.Itoa(i), frame+"--- PASS: T/s"+strconv.Itoa(i)+" (0.00s)")
	}
	in = append(in, frame+"--- PASS: T (0.00s)")
	got := plainOut(in)
	if len(got) != 2*n+2 {
		t.Fatalf("%d lines, want %d", len(got), 2*n+2)
	}
	if got[0] != "=== RUN   T" || got[1+n] != "--- PASS: T (0.00s)" {
		t.Fatalf("the parent's lines: %q, %q", got[0], got[1+n])
	}
	for i := range n {
		if want := "=== RUN   T/s" + strconv.Itoa(i); got[1+i] != want {
			t.Fatalf("line %d: %q, want %q", 2+i, got[1+i], want)
		}
		if want := "    --- PASS: T/s" + strconv.Itoa(i) + " (0.00s)"; got[2+n+i] != want {
			t.Fatalf("held line %d: %q, want %q", i, got[2+n+i], want)
		}
	}
}

// The state matrix of TestPlainOutStates: its name T/x, a subtest of T with
// a child T/x/c, the lines its events take, and the two verdict lines a
// cell's wants are built from.
const (
	stName    = "T/x"
	stRun     = "=== RUN   T/x"
	stPause   = "=== PAUSE T/x"
	stCont    = "=== CONT  T/x"
	stVerdict = "--- PASS: T/x (0.00s)"
	stChild   = "        --- PASS: T/x/c (0.00s)" // T/x/c's verdict, held under T/x
	stUnderT  = "    --- PASS: T/x (0.00s)"       // T/x's verdict, held under T
)

// The entries of the matrix's rows: T/x's under T at level 1, and stTop
// for when T has finished (plainParent then finds no parent).
var (
	stGhost      = &plainTest{parent: "T", level: 1}
	stGhostPause = &plainTest{parent: "T", level: 1, paused: true}
	stRunning    = &plainTest{parent: "T", level: 1, started: true}
	stPaused     = &plainTest{parent: "T", level: 1, started: true, paused: true}
	stHeld       = &plainTest{parent: "T", level: 1, started: true, held: []string{stChild}}
	stPausedHeld = &plainTest{parent: "T", level: 1, started: true, paused: true, held: []string{stChild}}
	stDone       = &plainTest{parent: "T", level: 1, started: true, done: true}
	stDonePaused = &plainTest{parent: "T", level: 1, started: true, done: true, paused: true}
	stTop        = &plainTest{started: true}
	stGhostDone  = &plainTest{parent: "T", level: 1, done: true}
	stPausedDone = &plainTest{parent: "T", level: 1, started: true, paused: true, done: true}
)

// plainStates are the states of the matrix: the stream that leaves T/x in
// the state under a running T, and T/x's entry then (nil: no entry).
var plainStates = []struct {
	name   string
	prefix []string
	entry  *plainTest
}{
	{"not started", []string{frame + "=== RUN   T"}, nil},
	{"running", []string{frame + "=== RUN   T", frame + stRun}, stRunning},
	{"paused", []string{frame + "=== RUN   T", frame + stRun, frame + stPause}, stPaused},
	{"held", []string{frame + "=== RUN   T", frame + stRun, frame + "=== RUN   T/x/c", frame + "--- PASS: T/x/c (0.00s)"}, stHeld},
	{"done", []string{frame + "=== RUN   T", frame + stRun, frame + stVerdict}, stDone},
	{"reported", []string{frame + "=== RUN   T", frame + stRun, frame + stVerdict, frame + "--- PASS: T (0.00s)"}, stDone},
}

// plainEvents are the events of the matrix: the line taken, "" for the end
// of the stream.
var plainEvents = []struct{ name, line string }{
	{"=== RUN", frame + stRun},
	{"=== PAUSE", frame + stPause},
	{"=== CONT", frame + stCont},
	{"=== NAME", frame + "=== NAME  T/x"},
	{"verdict", frame + stVerdict},
	{"end of stream", ""},
}

// plainCell is one cell of the matrix.
type plainCell struct {
	state string     // the state the event starts from (a name of plainStates)
	event string     // the event (a name of plainEvents)
	out   []string   // the lines the event prints; nil: none
	tail  []string   // what the end of the stream prints after it; nil: nothing
	after *plainTest // T/x's entry after it, inTail apart; nil: no entry
}

// plainCells is the matrix, a row per cell: 6 states by 6 events. The end
// of stream has no entry after it.
var plainCells = []plainCell{
	{"not started", "=== RUN", []string{stRun}, nil, stRunning},
	{"not started", "=== PAUSE", []string{stPause}, nil, stGhostPause},
	{"not started", "=== CONT", []string{stCont}, nil, stGhost},
	{"not started", "=== NAME", nil, nil, nil},
	{"not started", "verdict", nil, []string{stUnderT}, stGhostDone},
	{"not started", "end of stream", nil, nil, nil},

	{"running", "=== RUN", []string{stRun}, nil, stRunning},
	{"running", "=== PAUSE", []string{stPause}, nil, stPaused},
	{"running", "=== CONT", []string{stCont}, nil, stRunning},
	{"running", "=== NAME", nil, nil, stRunning},
	{"running", "verdict", nil, []string{stUnderT}, stDone},
	{"running", "end of stream", nil, nil, nil},

	{"paused", "=== RUN", []string{stRun}, nil, stRunning},
	{"paused", "=== PAUSE", []string{stPause}, nil, stPaused},
	{"paused", "=== CONT", []string{stCont}, nil, stRunning},
	{"paused", "=== NAME", nil, nil, stPaused},
	{"paused", "verdict", nil, []string{stUnderT}, stPausedDone},
	{"paused", "end of stream", nil, nil, nil},

	{"held", "=== RUN", []string{stRun}, []string{stChild}, stRunning},
	{"held", "=== PAUSE", []string{stPause}, []string{stChild}, stPausedHeld},
	{"held", "=== CONT", []string{stCont}, []string{stChild}, stHeld},
	{"held", "=== NAME", nil, []string{stChild}, stHeld},
	{"held", "verdict", nil, []string{stUnderT, stChild}, stDone},
	{"held", "end of stream", nil, []string{stChild}, nil},

	{"done", "=== RUN", []string{stRun}, []string{stUnderT}, stRunning},
	{"done", "=== PAUSE", []string{stPause}, []string{stUnderT}, stDonePaused},
	{"done", "=== CONT", []string{stCont}, []string{stUnderT}, stDone},
	{"done", "=== NAME", nil, []string{stUnderT}, stDone},
	{"done", "verdict", nil, []string{stUnderT, stUnderT}, stDone},
	{"done", "end of stream", nil, []string{stUnderT}, nil},

	{"reported", "=== RUN", []string{stRun}, nil, stTop},
	{"reported", "=== PAUSE", []string{stPause}, nil, stDonePaused},
	{"reported", "=== CONT", []string{stCont}, nil, stDone},
	{"reported", "=== NAME", nil, nil, stDone},
	{"reported", "verdict", nil, []string{stUnderT}, stDone},
	{"reported", "end of stream", nil, nil, nil},
}

// plainSameEntry reports whether two entries of the matrix agree, held list
// included (nil and empty are one list). inTail is not compared: what the
// end of the stream prints is.
func plainSameEntry(got, want *plainTest) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	return got.parent == want.parent && got.level == want.level && got.started == want.started && got.done == want.done && got.paused == want.paused && slices.Equal(got.held, want.held)
}

// TestPlainOutStates is plainTest's state matrix: every per-name state
// against every event, one row per cell. Each cell feeds the prefix that
// leaves T/x in its state under a running T (checked against the state's
// entry), takes the event's line, and wants the lines the event printed
// (nil: none), T/x's entry after it (nil: no entry) and what the end of the
// stream prints then.
func TestPlainOutStates(t *testing.T) {
	rows := map[string]plainCell{}
	for _, c := range plainCells {
		k := c.state + " | " + c.event
		if _, dup := rows[k]; dup {
			t.Fatalf("two rows for %s", k)
		}
		rows[k] = c
	}
	for _, st := range plainStates {
		for _, ev := range plainEvents {
			c, ok := rows[st.name+" | "+ev.name]
			if !ok {
				t.Errorf("no row for %s | %s", st.name, ev.name)
				continue
			}
			s := &plainStream{tests: map[string]*plainTest{}}
			for _, l := range st.prefix {
				s.line(l)
			}
			if !plainSameEntry(s.tests[stName], st.entry) {
				t.Errorf("%s: the prefix leaves T/x as %+v; want %+v", st.name, s.tests[stName], st.entry)
			}
			n := len(s.out)
			if ev.line != "" {
				s.line(ev.line)
				if s.jsonLast != stName {
					t.Errorf("%s | %s: jsonLast is %q; want %q", st.name, ev.name, s.jsonLast, stName)
				}
			}
			out := slices.Clone(s.out[n:])
			_ = s.end()
			tail := slices.Clone(s.out[n+len(out):])
			if !slices.Equal(out, c.out) || !slices.Equal(tail, c.tail) {
				t.Errorf("%s | %s: printed %q, then at the end %q; want %q, then %q", st.name, ev.name, out, tail, c.out, c.tail)
			}
			if ev.line != "" && !plainSameEntry(s.tests[stName], c.after) {
				t.Errorf("%s | %s: T/x is %+v after; want %+v", st.name, ev.name, s.tests[stName], c.after)
			}
		}
	}
	t.Logf("state matrix: %d cells (%d states by %d events), %d rows", len(plainStates)*len(plainEvents), len(plainStates), len(plainEvents), len(plainCells))
}

// TestPlainOutEscMarks is review 3828's product over plainGuestRun: every
// frame testing writes after a ^V (plainFrameWord's list) and an error line
// after a ^O, each exact, short by one byte, short of its trailing space
// and extended by one, crossed with a run of 0 to 5 ^[ before the mark, at
// column 0 or after raw text, and with or without a ^N at the line's end.
// Each cell's want is built from the ground truth, not from plainOut: a ^V
// or ^O after an even run is unescaped, so testing's, and the whole run is
// the guest's (nothing before testing's mark on its line is escaped); after
// an odd run it is testing's exactly when the frame is exact with no ^N
// after it (=== ATTR and === ARTIFACTS: with one too), or four spaces
// follow the ^O; otherwise the run's ^[ pairs are the test's ^[ and its last
// ^[ escapes the mark.
func TestPlainOutEscMarks(t *testing.T) {
	type word struct {
		name, core, pad, rest string
		nBlind                bool // a ^N in the frame's text tells nothing (testing writes it as given)
		errLine               bool // the mark is ^O: the frame is an error line
	}
	words := []word{
		{"RUN", "=== RUN", "   ", "T/a", false, false},
		{"PAUSE", "=== PAUSE", " ", "T", false, false},
		{"CONT", "=== CONT", "  ", "T", false, false},
		{"NAME", "=== NAME", "  ", "T", false, false},
		{"ATTR", "=== ATTR", "  ", "T k v", true, false},
		{"ARTIFACTS", "=== ARTIFACTS", " ", "T /d", true, false},
		{"vPASS", "--- PASS:", " ", "U (0.00s)", false, false},
		{"vFAIL", "--- FAIL:", " ", "U (0.00s)", false, false},
		{"vSKIP", "--- SKIP:", " ", "U (0.00s)", false, false},
		{"PASS", "PASS", "", "", false, false},
		{"FAIL", "FAIL", "", "", false, false},
		{"MUSTRUN", "FAIL: package testing must run tests", "", "", false, false},
		{"RACE", "testing: race detected outside of test execution", "", "", false, false},
		{"indent", "", "    ", "x.go:1: boom", false, true},
	}
	ru, end := "=== RUN   T", "--- PASS: T (0.00s)"
	cells := 0
	for _, w := range words {
		mark, name0 := frame, "V_"
		if w.errLine {
			mark, name0 = errB, "O_"
		}
		variants := [][2]string{{"exact", w.core + w.pad + w.rest}}
		if w.core != "" {
			variants = append(variants, [2]string{"short", w.core[:len(w.core)-1] + w.pad + w.rest})
		}
		if w.pad != "" {
			variants = append(variants, [2]string{"nospace", w.core + w.pad[:len(w.pad)-1] + w.rest})
		}
		variants = append(variants, [2]string{"ext", w.core + "X" + w.pad + w.rest})
		if w.errLine {
			variants = append(variants, [2]string{"sub", "    " + w.pad + w.rest}) // a subtest's error line: eight spaces
		}
		for _, v := range variants {
			for n := 0; n <= 5; n++ {
				for _, col := range []string{"", "x"} {
					for _, withN := range []bool{false, true} {
						body := v[1]
						line := col + strings.Repeat(esc, n) + mark + body
						if withN {
							line += errE
						}
						tmark := n%2 == 0 // the ground truth: is the mark testing's?
						switch {
						case tmark:
						case w.errLine:
							tmark = strings.HasPrefix(body, "    ")
						default:
							tmark = v[0] == "exact" && (!withN || w.nBlind)
						}
						var want []string
						switch {
						case !tmark:
							want = []string{ru, col + strings.Repeat(esc, (n-1)/2) + mark + body, end}
						case w.name == "NAME" && v[0] == "exact":
							want = []string{ru, col + strings.Repeat(esc, n) + end} // dropped: what was before it starts the next line
						default:
							want = []string{ru, col + strings.Repeat(esc, n) + body, end}
						}
						name := name0 + w.name + "_" + v[0] + "_esc" + strconv.Itoa(n)
						if col == "" {
							name += "_col0"
						} else {
							name += "_mid"
						}
						if withN {
							name += "_N"
						}
						in := []string{frame + ru, line, frame + end}
						t.Run(name, func(t *testing.T) { plainCompare(t, plainOut(in), want) })
						cells++
					}
				}
			}
		}
	}
	t.Logf("%d cells", cells)
}
