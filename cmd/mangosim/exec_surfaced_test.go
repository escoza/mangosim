package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The fault-surfaced summary line and the MANGOSIM_FAULT_SURFACED_OK excuse
// on the surfaced fixtures (rows T1 to T4): under
// MANGOSIM_FAULTS=disk MANGOSIM_FAULTS_MIN=1 every fixture test that does a
// faultable op fails the same way at every seed of a kind, so the runs are
// deterministic and small (four seeds; eight for TestSurfacedMixed, whose
// seeds split by the kind the seed picks).

const surfacedDir = "testdata/exec/surfaced"

// surfacedLine is the one summary line that replaces the rows of the tests
// that failed only on an injected error their own check reported; a match
// holds the kinds and the raw report path word (decoded by bashReportPath).
var surfacedLine = regexp.MustCompile(`^mangosim exec:   fault-surfaced: (\d+) tests failed only on an injected error their own check reported \(([^)]*)\); list: (.+)$`)

var surfacedWasm string

// surfacedFixture builds the surfaced fixtures' test binary once, in a
// directory of its own (a t.TempDir of the first caller would go with it).
func surfacedFixture(t *testing.T) string {
	t.Helper()
	if surfacedWasm == "" {
		dir, err := os.MkdirTemp("", "mangosim-surfaced")
		if err != nil {
			t.Fatal(err)
		}
		surfacedWasm = filepath.Join(dir, "surfaced.test.wasm")
		cmd := exec.Command("go", "test", "-c", "-o", surfacedWasm, ".")
		cmd.Dir = filepath.Join(testWd, surfacedDir)
		cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go test -c: %v\n%s", err, b)
		}
	}
	return surfacedWasm
}

// runSurfaced runs the fixture tests under the forced disk fault, with env
// beside MANGOSIM_FAULTS=disk and MANGOSIM_FAULTS_MIN=1, and returns the
// exit code, stdout, the report and the package's report directory.
func runSurfaced(t *testing.T, tests string, env map[string]string) (int, string, *execReport, string) {
	t.Helper()
	out := t.TempDir()
	e := map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULT_RATE": "1", "MANGOSIM_FAULTS_MIN": "1", "MANGOSIM_SEEDS": "1:4", "MANGOSIM_J": "4", "MANGOSIM_OUT": out}
	for k, v := range env {
		e[k] = v
	}
	rc, stdout, rep := runExec(t, surfacedDir, surfacedFixture(t), e, "-test.run="+tests)
	return rc, stdout, rep, execPkgOut(t, e["MANGOSIM_OUT"], surfacedDir)
}

// bashReportPath decodes raw as one shell word through bash and returns the
// path when it names a report.md file.
func bashReportPath(t *testing.T, raw string) (string, bool) {
	t.Helper()
	p, ok := bashOneWord(t, raw)
	if !ok || !strings.HasSuffix(p, "/report.md") {
		return "", false
	}
	return p, true
}

// parseSurfacedLines scans out for fault-surfaced summary lines. matches holds
// every submatch of surfacedLine with m[3] decoded to the unquoted report path
// via bash; bad holds any other mangosim exec: line whose body starts with
// fault-surfaced (shape drift or unquoted hostile path).
func parseSurfacedLines(t *testing.T, out string) (matches [][]string, bad []string) {
	t.Helper()
	for _, l := range strings.Split(out, "\n") {
		if m := surfacedLine.FindStringSubmatch(l); m != nil {
			if p, ok := bashReportPath(t, m[3]); ok {
				m[3] = p
				matches = append(matches, m)
				continue
			}
		}
		if rest, ok := strings.CutPrefix(l, "mangosim exec:"); ok {
			if strings.HasPrefix(strings.TrimSpace(rest), tagFaultSurfaced) {
				bad = append(bad, l)
			}
		}
	}
	return matches, bad
}

// surfacedLines is the summary's fault-surfaced line of out, as its match.
func surfacedLines(t *testing.T, out string) [][]string {
	t.Helper()
	ms, bad := parseSurfacedLines(t, out)
	for _, l := range bad {
		t.Errorf("a fault-surfaced line of another shape: %q", l)
	}
	return ms
}

// checkNoSurfaced checks that out holds a valid summary report line and no
// fault-surfaced summary line (matching or malformed).
func checkNoSurfaced(t *testing.T, out string) error {
	t.Helper()
	ms, bad := parseSurfacedLines(t, out)
	if len(bad) > 0 {
		return fmt.Errorf("non-matching fault-surfaced line: %q", bad[0])
	}
	if len(ms) > 0 {
		return fmt.Errorf("unexpected fault-surfaced line: %q", ms[0][0])
	}
	for _, l := range strings.Split(out, "\n") {
		if raw, ok := strings.CutPrefix(l, "mangosim exec: report "); ok {
			if _, ok := bashReportPath(t, raw); ok {
				return nil
			}
		}
	}
	return fmt.Errorf("no matching mangosim exec: report line")
}

// rowOf reports whether out has a summary row of its own for test.
func rowOf(out, test string) bool {
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "mangosim exec:   ") && strings.Contains(l, " "+test+" ") {
			return true
		}
	}
	return false
}

// TestExecFaultSurfacedCollapse (T1): three tests under the forced disk
// fault, one that names the injected error (fault-surfaced), one that panics
// after it (untagged) and one that does no I/O. Exactly one fault-surfaced
// line names the first; it has no row. The panic test keeps its row and its
// plan, replay and shrink lines, before the fault-surfaced line.
func TestExecFaultSurfacedCollapse(t *testing.T) {
	rc, out, rep, pkgOut := runSurfaced(t, "^Test(SurfacedWrite|SurfacedPanic|SurfacedNoIO)$", nil)
	if rc != 1 {
		t.Fatalf("exit %d, want 1 (the panic test is an untagged fault-fail)\n%s", rc, out)
	}
	w, p, n := testByName(rep, "TestSurfacedWrite"), testByName(rep, "TestSurfacedPanic"), testByName(rep, "TestSurfacedNoIO")
	if w == nil || w.Rollup != rollFaultFail || w.Tag != tagFaultSurfaced || len(w.Seeds) != 4 {
		t.Fatalf("TestSurfacedWrite: %+v, want fault-fail (fault-surfaced) at 4 seeds\n%s", w, out)
	}
	if p == nil || p.Rollup != rollFaultFail || p.Tag != "" || len(p.Failing) != 4 {
		t.Fatalf("TestSurfacedPanic: %+v, want an untagged fault-fail at every seed\n%s", p, out)
	}
	if n == nil || n.Rollup != rollStablePass {
		t.Fatalf("TestSurfacedNoIO: %+v, want stable-pass\n%s", n, out)
	}
	lines := surfacedLines(t, out)
	if len(lines) != 1 {
		t.Fatalf("%d fault-surfaced lines, want 1:\n%s", len(lines), out)
	}
	if lines[0][1] != "1" || lines[0][2] != "disk-eio, disk-enospc" || lines[0][3] != filepath.Join(pkgOut, "report.md") {
		t.Errorf("fault-surfaced line %q: want 1 tests, kinds disk-eio, disk-enospc and the report path", lines[0][0])
	}
	if rowOf(out, "TestSurfacedWrite") {
		t.Errorf("TestSurfacedWrite has a row of its own:\n%s", out)
	}
	if !rowOf(out, "TestSurfacedPanic") {
		t.Errorf("TestSurfacedPanic has no row:\n%s", out)
	}
	pf := firstSeed(p, clsFaultFail)
	for _, want := range []string{"plan replay: ", "shrink: mangosim shrink -exec ", shellQuote(pf.FaultPlan)} {
		if !strings.Contains(out, want) {
			t.Errorf("the panic test's rows lack %q:\n%s", want, out)
		}
	}
	if strings.Index(out, "TestSurfacedPanic ") > strings.Index(out, lines[0][0]) {
		t.Errorf("the rows do not come before the fault-surfaced line:\n%s", out)
	}
	// report.md names the test under its table and gives it no row.
	md, err := os.ReadFile(filepath.Join(pkgOut, "report.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(md), "| TestSurfacedWrite |") || !strings.Contains(string(md), "fault-surfaced: 1 tests failed only on an injected error their own check reported (disk-eio, disk-enospc): TestSurfacedWrite [1 2 3 4]\n") {
		t.Errorf("report.md does not name TestSurfacedWrite in its fault-surfaced line alone:\n%s", md)
	}
	if strings.Count(string(md), "| TestSurfacedPanic |") != 1 {
		t.Errorf("report.md does not list TestSurfacedPanic:\n%s", md)
	}
}

// TestExecFaultSurfacedOK (T2): the excuse set. With the panic test the run
// still exits 1 and prints the same summary; without it, exit 0.
func TestExecFaultSurfacedOK(t *testing.T) {
	const three = "^Test(SurfacedWrite|SurfacedPanic|SurfacedNoIO)$"
	_, base, _, baseOut := runSurfaced(t, three, nil)
	rc, out, rep, pkgOut := runSurfaced(t, three, map[string]string{"MANGOSIM_FAULT_SURFACED_OK": "1"})
	if rc != 1 || rep.Exit != 1 {
		t.Errorf("with the panic test, MANGOSIM_FAULT_SURFACED_OK=1: exit %d (report %d), want 1\n%s", rc, rep.Exit, out)
	}
	if summary(t, base, baseOut) != summary(t, out, pkgOut) {
		t.Errorf("the excuse changes the summary:\n%s\n%s", summary(t, base, baseOut), summary(t, out, pkgOut))
	}
	if len(surfacedLines(t, out)) != 1 || !rowOf(out, "TestSurfacedPanic") {
		t.Errorf("the summary under the excuse:\n%s", out)
	}
	rc, out, rep, _ = runSurfaced(t, "^Test(SurfacedWrite|SurfacedNoIO)$", map[string]string{"MANGOSIM_FAULT_SURFACED_OK": "1"})
	if rc != 0 || rep.Exit != 0 || !strings.HasSuffix(out, "PASS\n") {
		t.Errorf("without the panic test, MANGOSIM_FAULT_SURFACED_OK=1: exit %d (report %d), want 0 and PASS\n%s", rc, rep.Exit, out)
	}
	if lines := surfacedLines(t, out); len(lines) != 1 || lines[0][1] != "1" {
		t.Errorf("the fault-surfaced line is not printed under the excuse:\n%s", out)
	}
	if w := testByName(rep, "TestSurfacedWrite"); w == nil || w.Rollup != rollFaultFail || w.Tag != tagFaultSurfaced || len(w.Failing) != 4 {
		t.Errorf("the excuse changed the report's test: %+v\n%s", w, out)
	}
}

// normShellWords parses cmd with bashWords and replaces pkgOut with $OUT in
// each decoded word so two runs writing to different directories compare equal.
func normShellWords(t *testing.T, cmd, pkgOut string) string {
	t.Helper()
	words := bashWords(t, cmd)
	for i, w := range words {
		words[i] = strings.ReplaceAll(w, pkgOut, "$OUT")
	}
	return strings.Join(words, "\x00")
}

// normSummaryLine normalizes pkgOut to $OUT in one summary line, decoding
// shell-quoted commands and paths through bash instead of rewriting quotes.
func normSummaryLine(t *testing.T, l, pkgOut string) string {
	t.Helper()
	for _, p := range []string{"mangosim exec:     replay: ", "mangosim exec:     shrink: "} {
		if rest, ok := strings.CutPrefix(l, p); ok {
			return p + normShellWords(t, rest, pkgOut)
		}
	}
	if rest, ok := strings.CutPrefix(l, "mangosim exec:     plan replay: "); ok {
		if cdPart, cmdPart, ok := strings.Cut(rest, " && "); ok {
			return "mangosim exec:     plan replay: " + normShellWords(t, cdPart, pkgOut) + " && " + normShellWords(t, cmdPart, pkgOut)
		}
		return "mangosim exec:     plan replay: " + normShellWords(t, rest, pkgOut)
	}
	if head, rest, ok := strings.Cut(l, " fault plan "); ok {
		if i := strings.LastIndex(rest, " ("); i >= 0 {
			p, ok := bashOneWord(t, rest[:i])
			if !ok {
				t.Errorf("fault plan path %q is not one shell word", rest[:i])
				return l
			}
			return head + " fault plan " + strings.ReplaceAll(p, pkgOut, "$OUT") + rest[i:]
		}
	}
	if head, raw, ok := strings.Cut(l, "; list: "); ok {
		p, ok := bashOneWord(t, raw)
		if !ok {
			t.Errorf("fault-surfaced list path %q is not one shell word", raw)
			return l
		}
		return head + "; list: " + strings.ReplaceAll(p, pkgOut, "$OUT")
	}
	if raw, ok := strings.CutPrefix(l, "mangosim exec: report "); ok {
		p, ok := bashOneWord(t, raw)
		if !ok {
			t.Errorf("report path %q is not one shell word", raw)
			return l
		}
		return "mangosim exec: report " + strings.ReplaceAll(p, pkgOut, "$OUT")
	}
	return strings.ReplaceAll(l, pkgOut, "$OUT")
}

// summary is the summary lines of out: the mangosim exec: lines and the
// verdict, with the run's report directory (pkgOut) as $OUT, so two runs that
// wrote to two directories compare equal.
func summary(t *testing.T, out, pkgOut string) string {
	t.Helper()
	var b strings.Builder
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "mangosim exec:") || l == "PASS" || l == "FAIL" {
			b.WriteString(normSummaryLine(t, l, pkgOut) + "\n")
		}
	}
	return b.String()
}

// TestExecFaultSurfacedReportUnchanged (T3): the variable unset and only
// the surfaced test (and the one with no I/O): exit 1, and the verdict
// content of report.json is the golden the code before the feature wrote
// (MANGOSIM_UPDATE_GOLDEN=1 rewrites it): every class, tag, reason, seed and
// count, without what moves between machines and runs (paths, hashes, wall
// time).
func TestExecFaultSurfacedReportUnchanged(t *testing.T) {
	// The disk-call latencies are off (MANGOSIM_WRITE_LAT, MANGOSIM_OP_LAT):
	// the pin is the fault-surfacing verdict content, not the disk-call
	// latencies, and the golden records virtual_ns 0 (TestNoIO's frozen-disk
	// run).
	rc, out, rep, _ := runSurfaced(t, "^Test(SurfacedWrite|SurfacedNoIO)$", map[string]string{"MANGOSIM_WRITE_LAT": "0", "MANGOSIM_OP_LAT": "0"})
	if rc != 1 || rep.Exit != 1 {
		t.Fatalf("exit %d (report %d), want 1\n%s", rc, rep.Exit, out)
	}
	if len(surfacedLines(t, out)) != 1 || rowOf(out, "TestSurfacedWrite") {
		t.Errorf("the summary:\n%s", out)
	}
	got := surfacedGolden(rep)
	path := filepath.Join(testWd, "testdata/exec/surfaced.golden.json")
	if os.Getenv("MANGOSIM_UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("report.json's verdict differs from %s:\n got:\n%s\nwant:\n%s", path, got, want)
	}
}

// surfacedGolden is report.json's verdict content as comparable bytes: the
// report with what moves between machines and runs unset (the package's
// path, the guest, mount, zoneinfo and host hashes, wall time, and the
// paths of traces, plans and replay lines).
func surfacedGolden(rep *execReport) []byte {
	rep.Dir, rep.GuestSHA256, rep.MountSHA256, rep.Host, rep.ZoneinfoSHA = "", "", "", "", ""
	for i := range rep.Tests {
		tt := &rep.Tests[i]
		tt.Replay = ""
		for j := range tt.Seeds {
			s := &tt.Seeds[j]
			s.WallNS, s.TraceSHA256, s.Trace, s.Replay, s.FaultPlan, s.PlanReplay = 0, "", "", "", "", ""
		}
	}
	b, _ := json.MarshalIndent(rep, "", "  ")
	return append(b, '\n')
}

// TestExecFaultSurfacedMixed (T4): a test with surfaced seeds and untagged
// fault-fail seeds carries no tag: it is listed, not collapsed, and the
// excuse does not make it exit 0. The fixture's write is its first faultable
// op and takes both kinds, so the seed picks: an EIO seed names the injected
// error (fault-surfaced) and an ENOSPC seed fails on the data (untagged).
func TestExecFaultSurfacedMixed(t *testing.T) {
	e := map[string]string{"MANGOSIM_SEEDS": "1:8"}
	rc, out, rep, _ := runSurfaced(t, "^TestSurfacedMixed$", e)
	m := testByName(rep, "TestSurfacedMixed")
	if m == nil || len(m.Seeds) != 8 {
		t.Fatalf("no 8 records\n%s", out)
	}
	surfaced, untagged := 0, 0
	var seeds []string
	for _, s := range m.Seeds {
		class := s.Class
		if s.Tag != "" {
			class += " (" + s.Tag + ")"
		}
		seeds = append(seeds, fmt.Sprintf("seed %d %s %s", s.Seed, class, s.FaultKinds))
		switch {
		case s.Class == clsFaultFail && s.Tag == tagFaultSurfaced:
			surfaced++
		case s.Class == clsFaultFail && s.Tag == "":
			untagged++
		}
	}
	t.Logf("TestSurfacedMixed over seeds 1:8: %d fault-surfaced, %d untagged fault-fail\n%s", surfaced, untagged, strings.Join(seeds, "\n"))
	if surfaced == 0 || untagged == 0 {
		t.Fatalf("%d surfaced and %d untagged fault-fail seeds; want both:\n%s\n%s", surfaced, untagged, strings.Join(seeds, "\n"), out)
	}
	if m.Rollup != rollFaultFail || m.Tag != "" || len(m.Failing) != 8 {
		t.Errorf("TestSurfacedMixed: %+v, want an untagged fault-fail at 8 seeds", m)
	}
	if err := checkNoSurfaced(t, out); err != nil || !rowOf(out, "TestSurfacedMixed") {
		t.Errorf("a test with an untagged fault-fail seed is collapsed or not listed (%v):\n%s", err, out)
	}
	e["MANGOSIM_FAULT_SURFACED_OK"] = "1"
	rc2, out2, rep2, _ := runSurfaced(t, "^TestSurfacedMixed$", e)
	if rc != 1 || rc2 != 1 || rep2.Exit != 1 {
		t.Errorf("exit %d, and %d with MANGOSIM_FAULT_SURFACED_OK=1; want 1 both times\n%s%s", rc, rc2, out, out2)
	}
	if !rowOf(out2, "TestSurfacedMixed") {
		t.Errorf("the summary under the excuse lacks TestSurfacedMixed:\n%s", out2)
	}
	if err := checkNoSurfaced(t, out2); err != nil {
		t.Errorf("the summary under the excuse (%v):\n%s", err, out2)
	}
}

// TestSurfacedLineMatch checks that surfacedLine accepts plain, single-quoted
// and ANSI-C quoted report paths from printSurfaced, and that checkNoSurfaced
// fails on a non-matching fault-surfaced line or a missing/malformed report
// line instead of passing vacuously.
func TestSurfacedLineMatch(t *testing.T) {
	tests := []execTest{{
		Name: "TestDisk", Rollup: rollFaultFail, Tag: tagFaultSurfaced,
		Seeds: []execRecord{{Seed: 1, Class: clsFaultFail, Tag: tagFaultSurfaced, FaultKinds: "1 disk-eio"}},
	}}
	for _, sub := range append([]string{"plain"}, hostileNames...) {
		report := filepath.Join("/tmp", sub, "report.md")
		var b bytes.Buffer
		printSurfaced(&b, tests, report)
		ms, bad := parseSurfacedLines(t, b.String())
		if len(ms) != 1 || len(bad) != 0 || ms[0][3] != report {
			t.Errorf("%q: line %q -> matches=%d bad=%d path=%v, want 1 match with %q", sub, b.String(), len(ms), len(bad), ms, report)
		}
	}
	const okReport = "mangosim exec: report /tmp/out/report.md\n"
	for _, c := range []struct {
		name   string // subtest label
		out    string // synthetic summary output to check
		wantOK bool   // true when checkNoSurfaced should return nil
	}{
		{"plain report, no surfaced", "mangosim exec:   fault-fail    TestX failing seeds [1]\n" + okReport, true},
		{"quoted report, tagged non-collapsed row", "mangosim exec:   fault-fail (fault-surfaced) TestX failing seeds [1]\nmangosim exec: report '/tmp/with space/it'\\''s/report.md'\n", true},
		{"ansi-c report, no surfaced", "mangosim exec: report $'/tmp/tab\\there/report.md'\n", true},
		{"matching quoted surfaced line", "mangosim exec:   fault-surfaced: 1 tests failed only on an injected error their own check reported (disk-eio); list: '/tmp/with space/report.md'\n" + okReport, false},
		{"non-matching unquoted space path", "mangosim exec:   fault-surfaced: 1 tests failed only on an injected error their own check reported (disk-eio); list: /tmp/with space/report.md\n" + okReport, false},
		{"non-matching wrong indent", "mangosim exec: fault-surfaced: 1 tests failed only on an injected error their own check reported (disk-eio); list: /tmp/out/report.md\n" + okReport, false},
		{"non-matching missing list", "mangosim exec:   fault-surfaced: 1 tests failed only on an injected error their own check reported (disk-eio)\n" + okReport, false},
		{"no report line (vacuous guard)", "mangosim exec:   fault-fail    TestX failing seeds [1]\n", false},
		{"malformed unquoted space report line", "mangosim exec: report /tmp/with space/report.md\n", false},
		{"malformed unquoted quote report line", "mangosim exec: report /tmp/it's/report.md\n", false},
		{"malformed unquoted dollar report line", "mangosim exec: report /tmp/d$ollar/report.md\n", false},
		{"malformed unquoted backslash report line", "mangosim exec: report /tmp/back\\slash/report.md\n", false},
		{"malformed unquoted star glob report line", "mangosim exec: report /tmp/a*b/report.md\n", false},
		{"malformed unquoted question glob report line", "mangosim exec: report /tmp/q?/report.md\n", false},
		{"malformed unquoted tilde report line", "mangosim exec: report ~/x/report.md\n", false},
		{"malformed unquoted brace report line", "mangosim exec: report /tmp/{x}/report.md\n", false},
		{"malformed semicolon command report line", "mangosim exec: report /tmp/o/report.md;true\n", false},
		{"malformed trailing comment report line", "mangosim exec: report /tmp/o/report.md # junk\n", false},
		{"malformed command substitution report line", "mangosim exec: report $(echo /tmp/o/report.md)\n", false},
		{"malformed double-quoted report line", "mangosim exec: report \"/tmp/o/report.md\"\n", false},
	} {
		err := checkNoSurfaced(t, c.out)
		if c.wantOK && err != nil {
			t.Errorf("%s: got error %v, want nil", c.name, err)
		}
		if !c.wantOK && err == nil {
			t.Errorf("%s: got nil, want error", c.name)
		}
	}
}

// TestExecFaultSurfacedQuotedOut: a run whose TMPDIR needs quoting (a space,
// then a single quote in its path) writes its output directory under it, and
// the checks still see the summary through the quotes: the fault-surfaced
// line is one line whose path word is shellQuote's form of the report (what
// printSurfaced prints) and decodes to it; with no surfaced test there is no
// such line and the report line is read. A TMPDIR the run did not use, or a
// missing or other-shaped line, fails the row instead of matching nothing.
func TestExecFaultSurfacedQuotedOut(t *testing.T) {
	surfacedFixture(t) // built before the hostile TMPDIR: only a run's output directory needs quoting
	for _, name := range []string{"with space", "it's"} {
		dir := filepath.Join(t.TempDir(), name)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("TMPDIR", dir)
		t.Run(name, func(t *testing.T) {
			out := t.TempDir()
			if !strings.Contains(out, name) {
				t.Fatalf("the output directory %q is not under the %q TMPDIR: the row would check a plain path", out, name)
			}
			rc, stdout, _, pkgOut := runSurfaced(t, "^Test(SurfacedWrite|SurfacedNoIO)$", map[string]string{"MANGOSIM_OUT": out})
			if rc != 1 {
				t.Fatalf("exit %d, want 1\n%s", rc, stdout)
			}
			lines := surfacedLines(t, stdout)
			if len(lines) != 1 {
				t.Fatalf("%d fault-surfaced lines, want 1:\n%s", len(lines), stdout)
			}
			report := filepath.Join(pkgOut, "report.md")
			if lines[0][1] != "1" || lines[0][2] != "disk-eio, disk-enospc" || lines[0][3] != report || !strings.HasSuffix(lines[0][0], "; list: "+shellQuote(report)) {
				t.Errorf("fault-surfaced line %q: want 1 tests, kinds disk-eio, disk-enospc and the report path as %s", lines[0][0], shellQuote(report))
			}
			rc, stdout, _, _ = runSurfaced(t, "^TestSurfacedNoIO$", map[string]string{"MANGOSIM_OUT": t.TempDir()})
			if rc != 0 || !strings.HasSuffix(stdout, "PASS\n") {
				t.Errorf("without a surfaced test: exit %d, want 0 and PASS\n%s", rc, stdout)
			}
			if err := checkNoSurfaced(t, stdout); err != nil {
				t.Errorf("without a surfaced test, the summary under the %q TMPDIR (%v):\n%s", name, err, stdout)
			}
		})
	}
}

// TestExecFaultSurfacedKindsSorted: the kinds of the one fault-surfaced line
// are sorted, even when the surfaced tests report them in the other order
// (the first test's seeds name net-reset, the second's disk-eio).
func TestExecFaultSurfacedKindsSorted(t *testing.T) {
	tests := []execTest{
		{Name: "TestNet", Rollup: rollFaultFail, Tag: tagFaultSurfaced,
			Seeds: []execRecord{{Seed: 1, Class: clsFaultFail, Tag: tagFaultSurfaced, FaultKinds: "2 net-reset"}}},
		{Name: "TestDisk", Rollup: rollFaultFail, Tag: tagFaultSurfaced,
			Seeds: []execRecord{{Seed: 2, Class: clsFaultFail, Tag: tagFaultSurfaced, FaultKinds: "1 disk-eio"}}},
	}
	const want = "disk-eio, net-reset"
	if got := strings.Join(surfacedKinds(tests), ", "); got != want {
		t.Errorf("surfacedKinds %q, want %q", got, want)
	}
	var b bytes.Buffer
	printSurfaced(&b, tests, "report.md")
	if !strings.Contains(b.String(), "("+want+")") {
		t.Errorf("the fault-surfaced line lacks kinds (%s):\n%s", want, b.String())
	}
}

// TestExecFaultSurfacedExcuseOptions: MANGOSIM_FAULT_SURFACED_OK is strict
// and needs faults: 1 without a fault profile, and any value but 1 and 0,
// are refused before any test runs (exit 2); 0 and 1 with a profile parse.
func TestExecFaultSurfacedExcuseOptions(t *testing.T) {
	const three = "^Test(SurfacedWrite|SurfacedNoIO)$"
	for _, c := range []struct {
		env  map[string]string
		want string // a substring of the refusal; "" = accepted
		on   bool   // accepted: the excuse is set
	}{
		{map[string]string{"MANGOSIM_FAULT_SURFACED_OK": "1"}, "MANGOSIM_FAULT_SURFACED_OK=1 needs a MANGOSIM_FAULTS profile (it is none)", false},
		{map[string]string{"MANGOSIM_FAULT_SURFACED_OK": "true"}, `MANGOSIM_FAULT_SURFACED_OK="true": want 1 (or 0/unset)`, false},
		{map[string]string{"MANGOSIM_FAULT_SURFACED_OK": "01"}, `MANGOSIM_FAULT_SURFACED_OK="01": want 1 (or 0/unset)`, false},
		{map[string]string{"MANGOSIM_FLAKY_OK": "true", "MANGOSIM_INCONCLUSIVE_OK": "yes", "MANGOSIM_UNSUPPORTED_OK": "2"}, "", false},
		{map[string]string{"MANGOSIM_FAULTS": "none", "MANGOSIM_FAULT_SURFACED_OK": "0"}, "", false},
		{map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULT_SURFACED_OK": "0"}, "", false},
		{map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULT_SURFACED_OK": "1"}, "", true},
	} {
		getenv := func(k string) string { return c.env[k] }
		o, err := execOptions(getenv)
		switch {
		case c.want != "":
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%v: error %v, want one holding %q", c.env, err, c.want)
			}
			continue
		case err != nil:
			t.Errorf("%v: %v", c.env, err)
			continue
		}
		if got := o.excused[tagFaultSurfaced]; got != c.on {
			t.Errorf("%v: fault-surfaced excused %v, want %v", c.env, got, c.on)
		}
	}
	// A refusal is a runner error: nothing runs and nothing is written.
	for _, env := range []map[string]string{{"MANGOSIM_FAULT_SURFACED_OK": "1"}, {"MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULT_SURFACED_OK": "true"}} {
		e := map[string]string{"MANGOSIM_SEEDS": "1:2", "MANGOSIM_OUT": t.TempDir()}
		for k, v := range env {
			e[k] = v
		}
		var so, se bytes.Buffer
		t.Chdir(filepath.Join(testWd, surfacedDir))
		rc := execMain([]string{surfacedFixture(t), "-test.paniconexit0", "-test.timeout=10m0s", "-test.run=" + three}, func(k string) string { return e[k] }, &so, &se)
		if rc != 2 || !strings.Contains(se.String(), "\nmangosim exec: MANGOSIM_FAULT_SURFACED_OK") {
			t.Errorf("%v: exit %d, stderr %q; want 2 and the refusal", env, rc, se.String())
		}
		if _, err := os.Stat(filepath.Join(execPkgOut(t, e["MANGOSIM_OUT"], surfacedDir), "report.json")); !os.IsNotExist(err) {
			t.Errorf("%v: a refused run wrote its report (%v)", env, err)
		}
	}
	// The excuse is not read by replay or by shrink: a replay of the surfaced
	// seed with the variable set is mangosim replay's exit 1, and the shrink
	// of its plan is unchanged.
	_, _, rep, _ := runSurfaced(t, "^TestSurfacedWrite$", map[string]string{"MANGOSIM_FAULT_SURFACED_OK": "1"})
	rec := firstSeed(testByName(rep, "TestSurfacedWrite"), clsFaultFail)
	if rec == nil {
		t.Fatalf("no fault-fail seed\n%+v", rep.Tests)
	}
	t.Setenv("MANGOSIM_FAULT_SURFACED_OK", "1")
	var so, se bytes.Buffer
	if rc := execMain([]string{surfacedFixture(t)}, func(k string) string {
		if k == "MANGOSIM_REPLAY" {
			return rec.Trace
		}
		return os.Getenv(k)
	}, &so, &se); rc != 1 || !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
		t.Errorf("MANGOSIM_REPLAY under MANGOSIM_FAULT_SURFACED_OK=1: exit %d\n%s%s", rc, so.String(), se.String())
	}
	so.Reset()
	se.Reset()
	if rc := shrinkCmd([]string{"-exec", rec.Trace, "-o", filepath.Join(t.TempDir(), "shrunk.json"), "-budget", "20", "-q"}, &so, &se); rc != 0 {
		t.Errorf("mangosim shrink -exec under MANGOSIM_FAULT_SURFACED_OK=1: exit %d\n%s%s", rc, so.String(), se.String())
	}
}
