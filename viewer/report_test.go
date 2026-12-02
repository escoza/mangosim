package viewer

import (
	"bytes"
	"errors"
	"fmt"
	"html"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// renderReport renders r's server page over trace; a refusal fails the test.
func renderReport(t *testing.T, r *Report, trace string) string {
	t.Helper()
	var b bytes.Buffer
	if err := RenderReport(&b, r, []byte(trace)); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// renderShell renders format's shell; a refusal fails the test.
func renderShell(t *testing.T, format string) string {
	t.Helper()
	var b bytes.Buffer
	if err := RenderReportShell(&b, format); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// fixtureReport reads a reportFormats row's worked example: the decoded
// run.json and the bytes of its trace.txt.
func fixtureReport(t *testing.T, dir string) (*Report, string) {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r, err := DecodeReport(f)
	if err != nil {
		t.Fatalf("%s: %v", dir, err)
	}
	trace, err := os.ReadFile(filepath.Join(dir, "trace.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return r, string(trace)
}

// plainReport is a report that renders: the newest format, kind exec, and
// trace's computed cut.
func plainReport(trace string) *Report {
	return &Report{Format: ReportFormat, Kind: "exec", Test: "TestX", Trace: Cut([]byte(trace))}
}

func reportSource(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("report.html")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// releaseCases is shared by the version table and the install-line test.
var releaseCases = []struct {
	v       string
	release bool
}{
	{"v0.1.0", true},
	{"v0.1.0-rc.1", true},
	{"v1.22.333", true},
	{"v1.0.0-beta", true},
	{"(devel)", false},
	{"", false},
	{"0.1.0", false},
	{"vX", false},
	{"v1", false},
	{"v1.2", false},
	{"v1.2.3.4", false},
	{"v01.2.3", false},
	{"v1.2.3-", false},
	{"v1.2.3 ", false},
	{" v1.2.3", false},
	{"v1.2.3\n", false},
	{"v1.2.3-rc 1", false},
	{"v1.2.3+meta", false},
	{"V1.2.3", false},
	{"v1.2.3;rm", false},
	// Leading zeros are refused in each of the three numbers, and a zero is not.
	{"v0.0.0", true},
	{"v1.02.3", false},
	{"v1.2.03", false},
	{"v00.0.0", false},
	{"v0.00.0", false},
	{"v0.0.00", false},
	// A checkout build on Go 1.24+ is stamped with a pseudo-version, which names
	// a commit and not a tag: none of the three forms is a release.
	{"v0.0.0-20240101000000-abcdef123456", false},
	{"v7.0.0-20240101000000-abcdef123456", false},
	{"v1.2.4-0.20240101000000-abcdef123456", false},
	{"v1.2.4-rc.1.0.20240101000000-abcdef123456", false},
	{"v1.2.4-alpha.beta.0.20240101000000-abcdef123456", false},
	// The revision after the last dash follows Go's rule (golang.org/x/mod's
	// pseudoVersionRE): one or more ASCII letters and digits, of any length.
	// An 11- or 13-character hash, an upper-case, mixed-case or one-character
	// one, and a hash with a letter after it are pseudo-versions too, not tags.
	{"v0.0.0-20240101000000-abcdef12345", false},
	{"v0.0.0-20240101000000-abcdef1234567", false},
	{"v0.0.0-20240101000000-ABCDEF123456", false},
	{"v0.0.0-20240101000000-abcdef123456x", false},
	{"v0.0.0-20240101000000-a", false},
	{"v0.0.0-20240101000000-ab", false},
	{"v0.0.0-20240101000000-AbCdEf123456", false},
	// Near misses are tags: the timestamp one digit off (13 or 15 digits), an
	// empty revision, or a character Go's revision does not allow (a dot, a
	// dash). An underscore is not allowed either, and releaseRE refuses it too:
	// not a release, but not because it names a commit.
	{"v0.0.0-2024010100000-abcdef123456", true},
	{"v0.0.0-202401010000000-abcdef123456", true},
	{"v0.0.0-20240101000000-", true},
	{"v0.0.0-20240101000000-abcdef12345.6", true},
	{"v0.0.0-20240101000000-abcdef123456-gui", true},
	{"v0.0.0-20240101000000-abcdef12345_", false},
	// Go's rule allows a "+build" suffix after the revision; releaseRE refuses
	// "+", so such a version is not a release either way.
	{"v0.0.0-20240101000000-abcdef123456+build.1", false},
	// A pseudo-version inside a longer pre-release is a tag: the form is anchored.
	{"v1.2.4-xv0.0.0-20240101000000-abcdef123456", true},
	{"v1.2.0-20240101000000-abcdef123456", true},
	{"v1.2.4-0.2024010100000-abcdef123456", true},
	{"v1.2.4-0.202401010000000-abcdef123456", true},
	// An 11- or 13-character revision on the second form is a pseudo-version too.
	{"v1.2.4-0.20240101000000-abcdef12345", false},
	{"v1.2.4-0.20240101000000-abcdef1234567", false},
	{"v1.2.4-1.20240101000000-abcdef123456", true},
	{"v1.2.4-rc.1.2024010100000-abcdef123456", true},
	{"v1.2.4-rc.1.0.2024010100000-abcdef123456", true},
	{"v1.2.4-rc.1.0.202401010000000-abcdef123456", true},
	// And on the third form.
	{"v1.2.4-rc.1.0.20240101000000-abcdef12345", false},
	{"v1.2.4-rc.1.0.20240101000000-abcdef1234567", false},
}

func TestReleaseVersion(t *testing.T) {
	for _, c := range releaseCases {
		if got := releaseVersion(c.v); got != c.release {
			t.Errorf("releaseVersion(%q) = %v, want %v", c.v, got, c.release)
		}
		want := ""
		if c.release {
			want = c.v
		}
		if got := InstallVersion(c.v); got != want {
			t.Errorf("InstallVersion(%q) = %q, want %q", c.v, got, want)
		}
	}
}

// The page prints the go install line when tool.install_version is set and
// the build line when it is empty; the document's value is what decides.
func TestReportInstallLine(t *testing.T) {
	for _, c := range releaseCases {
		r := plainReport("")
		r.Tool = ReportTool{Host: "hostv", ModuleVersion: c.v, InstallVersion: InstallVersion(c.v), Go: "go1.25.0"}
		out := renderReport(t, r, "")
		install := "go install go.escoza.com/mangosim/cmd/mangosim@"
		build := `build mangosim at <span data-f="tool.host">hostv</span> with <span data-f="tool.go">go1.25.0</span>`
		hasInstall, hasBuild := strings.Contains(out, install), strings.Contains(out, build)
		if c.release {
			if !hasInstall || hasBuild {
				t.Errorf("version %q: install line %v, build line %v; want install only", c.v, hasInstall, hasBuild)
			}
			pinned := `GOTOOLCHAIN=<span data-f="tool.go">go1.25.0</span> ` + install + `<span data-f="tool.install_version">` + c.v + `</span>`
			if !strings.Contains(out, pinned) {
				t.Errorf("version %q: install line is not pinned to the run's toolchain and version", c.v)
			}
		} else if hasInstall || !hasBuild {
			t.Errorf("version %q: install line %v, build line %v; want build only", c.v, hasInstall, hasBuild)
		}
	}
}

// cut builds a trace of exactly n bytes made of lines of lineLen bytes
// (newline included); the last line is short and has no newline when n is
// not a multiple of lineLen.
func cut(n, lineLen int) string {
	line := strings.Repeat("a", lineLen-1) + "\n"
	return strings.Repeat(line, n/lineLen) + strings.Repeat("a", n%lineLen)
}

func countLines(s string) int {
	n := strings.Count(s, "\n")
	if s != "" && !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

// cutInvariants is the whole contract of Cut, checked independently of its
// code: the sizes are the trace's; a trace within the cap is shown whole; a
// longer one as a prefix and a suffix at line boundaries that fit the page,
// with the lines between counted and at least one omitted; and the result
// passes CheckCut.
func cutInvariants(t *testing.T, name, trace string) (head, tail string, omitted int) {
	t.Helper()
	c := Cut([]byte(trace))
	if c.Bytes != int64(len(trace)) || c.Lines != int64(countLines(trace)) {
		t.Errorf("%s: bytes %d lines %d, want %d and %d", name, c.Bytes, c.Lines, len(trace), countLines(trace))
	}
	if err := CheckCut(c, int64(len(trace))); err != nil {
		t.Fatalf("%s: Cut's own result fails CheckCut: %v", name, err)
	}
	head, tail, omitted = trace[:c.HeadBytes], trace[len(trace)-int(c.TailBytes):], int(c.OmittedLines)
	if len(trace) <= maxInlineTrace {
		if head != trace || tail != "" || omitted != 0 {
			t.Errorf("%s: a trace within the cap must be shown whole", name)
		}
		return
	}
	if head != "" && !strings.HasSuffix(head, "\n") {
		t.Errorf("%s: head does not end at a line boundary", name)
	}
	if tail != "" && strings.TrimSuffix(trace, tail) != "" && !strings.HasSuffix(strings.TrimSuffix(trace, tail), "\n") {
		t.Errorf("%s: tail does not start at a line boundary", name)
	}
	if len(head)+len(tail) > maxInlineTrace {
		t.Errorf("%s: head+tail = %d bytes, over the cap", name, len(head)+len(tail))
	}
	if countLines(head) > traceEdgeLines || countLines(tail) > traceEdgeLines {
		t.Errorf("%s: more than %d lines kept at an end", name, traceEdgeLines)
	}
	if want := countLines(trace) - countLines(head) - countLines(tail); omitted != want {
		t.Errorf("%s: omitted = %d, want %d", name, omitted, want)
	}
	if omitted < 1 {
		t.Errorf("%s: over the cap but nothing is omitted", name)
	}
	return
}

func TestCut(t *testing.T) {
	big := maxInlineTrace
	rows := []struct {
		name                          string
		trace                         string
		wantHead, wantTail, wantOmits int // lines kept at each end and omitted; wantOmits -1 = not pinned
	}{
		{"empty", "", -1, -1, -1},
		{"cap-1", cut(big-1, 64), -1, -1, -1},
		{"cap", cut(big, 64), -1, -1, -1},
		{"cap+1", cut(big+1, 64), 2000, 2000, countLines(cut(big+1, 64)) - 4000},
		{"cap+1, one 5 MiB line", strings.Repeat("a", big+1), 0, 0, 1},
		{"cap+1, one line and a newline", strings.Repeat("a", big) + "\n", 0, 0, 1},
		{"fewer than 4000 lines, over the cap", cut(3000*1500, 1500), 1398, 1398, 3000 - 2*1398},
		{"three 1.5 MiB lines", cut(3*(3<<19), 3<<19), 1, 1, 1},
		{"50000 short lines", cut(50000*100, 100), 2000, 2000, 46000},
		{"no trailing newline", cut(50000*100-1, 100), 2000, 2000, 46000},
		{"cap, many lines", cut(big, 2), -1, -1, -1},
		{"cap+1, many lines", cut(big+1, 2), 2000, 2000, countLines(cut(big+1, 2)) - 4000},
	}
	for _, r := range rows {
		head, tail, omitted := cutInvariants(t, r.name, r.trace)
		if r.wantOmits < 0 {
			continue
		}
		if h, tl := countLines(head), countLines(tail); h != r.wantHead || tl != r.wantTail || omitted != r.wantOmits {
			t.Errorf("%s: kept %d+%d lines, omitted %d; want %d+%d, omitted %d", r.name, h, tl, omitted, r.wantHead, r.wantTail, r.wantOmits)
		}
	}
	// Lines: a last line without a newline counts, an empty trace has none.
	for _, c := range []struct {
		s     string
		lines int64
	}{{"", 0}, {"\n", 1}, {"a", 1}, {"a\n", 1}, {"a\nb", 2}, {"a\n\n", 2}} {
		if got := Cut([]byte(c.s)).Lines; got != c.lines {
			t.Errorf("Cut(%q).Lines = %d, want %d", c.s, got, c.lines)
		}
	}
}

// A seeded sweep over trace shapes: the invariants hold whatever the line
// lengths, including lines longer than half the cap.
func TestCutShapes(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for i := 0; i < 16; i++ {
		var b strings.Builder
		maxLine := []int{3, 50, 4000, 700 << 10, 3 << 20}[i%5]
		for b.Len() <= maxInlineTrace {
			b.WriteString(strings.Repeat("x", rng.Intn(maxLine)))
			b.WriteByte('\n')
		}
		cutInvariants(t, fmt.Sprintf("shape %d (max line %d)", i, maxLine), b.String())
	}
}

// A cut keeps a line that fills its half of the cap exactly, and drops one
// byte more: the byte bound at each end, at equality and on each side.
func TestCutByteBound(t *testing.T) {
	const half = 2 << 20
	line := func(n int, c string) string { return strings.Repeat(c, n-1) + "\n" }
	for _, c := range []struct {
		name         string
		a, z         int // sizes of the first and the last line, newline included
		headL, tailL int // lines kept at each end
	}{
		{"both at the half", half, half, 1, 1},
		{"both one over", half + 1, half + 1, 0, 0},
		{"head at, tail one over", half, half + 1, 1, 0},
		{"head one over, tail at", half + 1, half, 0, 1},
		{"both one under", half - 1, half - 1, 1, 1},
	} {
		// One middle line, just big enough to put the trace over the cap.
		mid := max(maxInlineTrace-c.a-c.z+1, 2)
		trace := line(c.a, "a") + line(mid, "m") + line(c.z, "z")
		head, tail, _ := cutInvariants(t, c.name, trace)
		if countLines(head) != c.headL || countLines(tail) != c.tailL {
			t.Errorf("%s: kept %d+%d lines, want %d+%d", c.name, countLines(head), countLines(tail), c.headL, c.tailL)
		}
	}
}

// The cap through Cut and the page: at cap-1 and cap bytes the whole trace is
// on the page and nothing is said to be omitted; at cap+1 the page says so.
func TestReportTraceCap(t *testing.T) {
	const omitText = "lines omitted here; trace.txt in the bundle is complete"
	for _, c := range []struct {
		n     int
		whole bool
	}{{maxInlineTrace - 1, true}, {maxInlineTrace, true}, {maxInlineTrace + 1, false}} {
		trace := cut(c.n, 64)
		out := renderReport(t, plainReport(trace), trace)
		if got := strings.Contains(out, trace); got != c.whole {
			t.Errorf("%d bytes: whole trace on page = %v, want %v", c.n, got, c.whole)
		}
		if got := strings.Contains(out, omitText); got == c.whole {
			t.Errorf("%d bytes: omitted line on page = %v, want %v", c.n, got, !c.whole)
		}
		if !c.whole {
			want := fmt.Sprintf(`... <span data-f="trace.omitted_lines">%d</span> %s`, countLines(trace)-4000, omitText)
			if !strings.Contains(out, want) {
				t.Errorf("%d bytes: page lacks %q", c.n, want)
			}
		}
	}
	// Fewer than 4,000 lines, over the cap: still cut.
	trace := cut(3000*1500, 1500)
	out := renderReport(t, plainReport(trace), trace)
	if strings.Contains(out, trace) || !strings.Contains(out, omitText) {
		t.Errorf("3000 lines over the cap: want a cut page")
	}
}

// The cap is 4 MiB, pinned here by its value: the rows of the tests above are
// written in terms of maxInlineTrace and so would follow a changed constant.
// The template states it again as data-cap, for the script.
func TestReportTraceCapValue(t *testing.T) {
	for _, c := range []struct {
		n     int
		whole bool
	}{{4194303, true}, {4194304, true}, {4194305, false}} {
		trace := cut(c.n, 64)
		if got := strings.Contains(renderReport(t, plainReport(trace), trace), trace); got != c.whole {
			t.Errorf("%d bytes: whole trace on page = %v, want %v", c.n, got, c.whole)
		}
	}
	caps := regexp.MustCompile(`data-cap="([^"]*)"`).FindAllStringSubmatch(reportSource(t), -1)
	if len(caps) != 2 {
		t.Fatalf("%d data-cap attributes in report.html, want 2 (the shell's main and the server's)", len(caps))
	}
	for _, m := range caps {
		if m[1] != strconv.Itoa(maxInlineTrace) {
			t.Errorf("data-cap=%q, want %d", m[1], maxInlineTrace)
		}
	}
}

// A cut page shows the first lines, the omission line, then the last lines,
// in that order.
func TestReportCutOrder(t *testing.T) {
	trace := "FIRST-LINE\n" + cut(maxInlineTrace, 64) + "\nLAST-LINE\n"
	out := renderReport(t, plainReport(trace), trace)
	i, j, k := strings.Index(out, "FIRST-LINE"), strings.Index(out, "lines omitted here"), strings.Index(out, "LAST-LINE")
	if i < 0 || j < 0 || k < 0 || !(i < j && j < k) {
		t.Errorf("positions first=%d omitted=%d last=%d, want increasing", i, j, k)
	}
}

// refAttrs are the attributes that name another file: the page's links and
// the script's data-doc and data-file.
const refAttrs = `href|src|data-file|data-doc`

// checkLinks returns what is wrong with the references of a page source:
// every reference must be a quoted attr="..." (so none escapes the scan),
// anchors are "#name", and the rest, as a set, must equal want.
func checkLinks(src string, want []string) []string {
	var bad []string
	all := regexp.MustCompile(`(?i)\b(`+refAttrs+`)\s*=`).FindAllString(src, -1)
	quoted := regexp.MustCompile(`\b(`+refAttrs+`)="([^"]*)"`).FindAllStringSubmatch(src, -1)
	if len(all) != len(quoted) {
		bad = append(bad, fmt.Sprintf("%d references, %d of them in the form attr=\"...\"", len(all), len(quoted)))
	}
	anchor := regexp.MustCompile(`^#[A-Za-z0-9_-]+$`)
	got := map[string]bool{}
	for _, m := range quoted {
		if m[1] != "href" || !anchor.MatchString(m[2]) {
			got[m[2]] = true
		}
	}
	for g := range got {
		found := false
		for _, w := range want {
			found = found || w == g
		}
		if !found {
			bad = append(bad, "reference to "+g+" is not allowed")
		}
	}
	for _, w := range want {
		if !got[w] {
			bad = append(bad, "the page has no reference to "+w)
		}
	}
	sort.Strings(bad)
	return bad
}

func TestCheckLinksMalformed(t *testing.T) {
	want := []string{"a.txt", "b.txt"}
	for _, c := range []struct {
		name, src string
		ok        bool
	}{
		{"exact", `<a href="a.txt"></a><a href="b.txt"></a><a href="#x"></a>`, true},
		{"through every attribute", `<link href="a.txt"><script src="b.txt"></script><main data-doc="a.txt"><p data-file="b.txt">`, true},
		{"repeated link", `<a href="a.txt"></a><a href="a.txt"></a><a href="b.txt"></a>`, true},
		{"extra link", `<a href="a.txt"></a><a href="b.txt"></a><a href="c.txt"></a>`, false},
		{"extra data-file", `<a href="a.txt"></a><a href="b.txt"></a><p data-file="c.txt">`, false},
		{"extra data-doc", `<a href="a.txt"></a><a href="b.txt"></a><p data-doc="c.txt">`, false},
		{"extra src", `<a href="a.txt"></a><a href="b.txt"></a><script src="c.txt">`, false},
		{"anchor as a data-file", `<a href="a.txt"></a><a href="b.txt"></a><p data-file="#x">`, false},
		{"missing link", `<a href="a.txt"></a>`, false},
		{"external", `<a href="a.txt"></a><a href="b.txt"></a><a href="https://x">`, false},
		{"unquoted", `<a href="a.txt"></a><a href="b.txt"></a><a href=c.txt>`, false},
		{"unquoted data-file", `<a href="a.txt"></a><a href="b.txt"></a><p data-file=c.txt>`, false},
		{"single quoted", `<a href="a.txt"></a><a href="b.txt"></a><a href='c.txt'>`, false},
		{"upper case", `<a href="a.txt"></a><a href="b.txt"></a><a HREF="c.txt">`, false},
		{"upper case data-file", `<a href="a.txt"></a><a href="b.txt"></a><p DATA-FILE="c.txt">`, false},
		{"spaces around =", `<a href="a.txt"></a><a href="b.txt"></a><a href = "c.txt">`, false},
		{"empty", `<a href="a.txt"></a><a href="b.txt"></a><a href="">`, false},
		{"bare #", `<a href="a.txt"></a><a href="b.txt"></a><a href="#">`, false},
		{"anchor with a path", `<a href="a.txt"></a><a href="b.txt"></a><a href="#x/y">`, false},
		{"anchor with a colon", `<a href="a.txt"></a><a href="b.txt"></a><a href="javascript:#x">`, false},
		{"prefix of a name", `<a href="a.txt"></a><a href="b.tx"></a>`, false},
		{"extension of a name", `<a href="a.txt"></a><a href="b.txt.x"></a>`, false},
		{"two names", `<a href="a.txt b.txt"></a>`, false},
		{"trailing space in name", `<a href="a.txt "></a><a href="b.txt"></a>`, false},
		{"CRLF in name", "<a href=\"a.txt\r\n\"></a><a href=\"b.txt\"></a>", false},
		{"comment after name", `<a href="a.txt # c"></a><a href="b.txt"></a>`, false},
		{"no links", ``, false},
	} {
		if got := checkLinks(c.src, want); (len(got) == 0) != c.ok {
			t.Errorf("%s: problems %v, want ok=%v", c.name, got, c.ok)
		}
	}
}

// without returns list less the names in drop.
func without(list []string, drop ...string) []string {
	var out []string
	for _, l := range list {
		if !strings.Contains(" "+strings.Join(drop, " ")+" ", " "+l+" ") {
			out = append(out, l)
		}
	}
	return out
}

// The template's references are exactly ReportLinks, the server page's are
// all but the shell's two (index.html links to itself's sibling client.html
// and back), and the shell's are all but client.html.
func TestReportLinks(t *testing.T) {
	if bad := checkLinks(reportSource(t), ReportLinks); len(bad) > 0 {
		t.Errorf("report.html: %v", bad)
	}
	// The bundle-files sentence links noteLinks and no other file: the names
	// its list leaves out are the names it links (noteRows shows the rest).
	note := strings.SplitN(reportSource(t), "<p>Bundle files: ", 2)
	if len(note) != 2 {
		t.Fatal("report.html has no bundle-files paragraph")
	}
	var linked []string
	for _, m := range regexp.MustCompile(`href="([^"]*)"`).FindAllStringSubmatch(strings.SplitN(note[1], "</p>", 2)[0], -1) {
		linked = append(linked, m[1])
	}
	if strings.Join(linked, " ") != strings.Join(noteLinks, " ") {
		t.Errorf("the bundle-files sentence links %q, want noteLinks %q", linked, noteLinks)
	}
	r, trace := fixtureReport(t, reportFormats[0].fixture)
	if bad := checkLinks(renderReport(t, r, trace), without(ReportLinks, "index.html", "report.js")); len(bad) > 0 {
		t.Errorf("server page: %v", bad)
	}
	if bad := checkLinks(renderShell(t, ReportFormat), without(ReportLinks, "client.html")); len(bad) > 0 {
		t.Errorf("shell: %v", bad)
	}
	seen := map[string]bool{}
	for _, l := range ReportLinks {
		if l == "" || strings.ContainsAny(l, "/#:? \"") || seen[l] {
			t.Errorf("ReportLinks entry %q is not a plain, unique file name", l)
		}
		seen[l] = true
	}
}

var (
	tagRE    = regexp.MustCompile(`(?s)<[^>]*>`)
	actionRE = regexp.MustCompile(`(?s)\{\{.*?\}\}`)
	styleRE  = regexp.MustCompile(`(?is)<style\b.*?(?:</style>|$)`)
)

// dataPlacementProblems lists where a template action sits in a place that
// takes no data: inside a tag (an attribute, a tag name, an event handler), or
// inside a <style> element (CSS is a script-like context). The one allowed
// place besides element text is the <title>, which holds the test's name
// (SPEC.md, invariant 4).
func dataPlacementProblems(src string) []string {
	var out []string
	for _, tag := range tagRE.FindAllString(src, -1) {
		if strings.Contains(tag, "{{") {
			out = append(out, fmt.Sprintf("template action inside a tag: %q", tag))
		}
	}
	// A '<' with no '>' after it would hide the rest of the page from the scan.
	if n, tags := strings.Count(src, "<"), len(tagRE.FindAllString(src, -1)); n != tags {
		out = append(out, fmt.Sprintf("%d '<' but %d tags: a tag is not closed", n, tags))
	}
	// An action may not contain '>' either: it would end the tag early.
	for _, a := range actionRE.FindAllString(src, -1) {
		if strings.ContainsAny(a, "<>") {
			out = append(out, fmt.Sprintf("action with a tag character: %q", a))
		}
	}
	for _, s := range styleRE.FindAllString(src, -1) {
		if strings.Contains(s, "{{") {
			out = append(out, fmt.Sprintf("template action inside <style>: %q", s))
		}
	}
	return out
}

// No template action sits inside a tag or a <style>, so no data can reach an
// attribute, a tag name, a style or an event handler. The template has no
// <style> at all: the style is report.css, the policy allows no inline one.
func TestReportNoDataInAttributes(t *testing.T) {
	src := reportSource(t)
	if n := len(tagRE.FindAllString(src, -1)); n < 20 {
		t.Fatalf("found only %d tags; the scan is not reading the page", n)
	}
	if s := styleRE.FindString(src); s != "" {
		t.Errorf("report.html has an inline <style>: %.40q", s)
	}
	for _, p := range dataPlacementProblems(src) {
		t.Error(p)
	}
}

func TestReportDataPlacementMalformed(t *testing.T) {
	for _, c := range []struct {
		name string
		src  string
		ok   bool
	}{
		{"clean", `<style>a{color:red}</style><p>{{.A}}</p>`, true},
		{"title holds data", `<title>x {{.Test}}</title><p>y</p>`, true},
		{"action after the style", `<style>a{}</style>{{.A}}`, true},
		{"action in an attribute", `<p class="{{.A}}">x</p>`, false},
		{"action as a tag name", `<{{.A}}>x</p>`, false},
		{"action in an event handler", `<p onclick="{{.A}}">x</p>`, false},
		{"action in the style", `<style>a{content:"{{.Reason}}"}</style>`, false},
		{"action in the style, upper case", `<STYLE>a{content:"{{.Reason}}"}</STYLE>`, false},
		{"action in a style with attributes", `<style media=print>a{x:{{.A}}}</style>`, false},
		{"action in an unclosed style", `<style>a{x:{{.A}}}`, false},
		{"action in the second style", `<style>a{}</style><style>b{x:{{.A}}}</style>`, false},
		{"tag left open", `<p>x</p><p`, false},
		{"action with a tag character", `<p>{{if .A>0}}x{{end}}</p>`, false},
	} {
		if got := dataPlacementProblems(c.src); (len(got) == 0) != c.ok {
			t.Errorf("%s: problems %v, want ok=%v", c.name, got, c.ok)
		}
	}
}

// The two pages' content security policies, exactly as each must carry it.
// Neither has 'unsafe-inline' or a host source: the server page loads only
// report.css; the shell also its script and, with connect-src, the files it
// reads beside it.
const (
	serverPolicy = `<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'self'; base-uri 'none'; form-action 'none'">`
	shellPolicy  = `<meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'">`
)

// policyPrefixRE is the one allow-list for a page from its first byte through
// the end of the policy meta: the doctype, the html tag and <head> exactly as
// the template renders them, at most the charset meta, then the policy, with
// only white space between. Every other thing there either closes the head
// early (an element, a text character, a tag whose name only starts with
// html), or hides the policy (a comment, <noscript>, <template>), or is a head
// element that could shadow it. A form this file does not know is refused.
func policyPrefixRE(policy string) *regexp.Regexp {
	return regexp.MustCompile(`^` + regexp.QuoteMeta(`<!doctype html>`) +
		`\s*` + regexp.QuoteMeta(`<html lang="en">`) +
		`\s*` + regexp.QuoteMeta(`<head>`) +
		`\s*(` + regexp.QuoteMeta(`<meta charset="utf-8">`) + `\s*)?` +
		regexp.QuoteMeta(policy))
}

// policyProblems checks a rendered page against the policy it must carry: the
// page starts with policyPrefixRE, so the policy meta is exactly policy,
// directly in <head>, with only the charset meta before it; and the page names
// a content security policy exactly once, so no second policy sits beside it.
// A meta that is in the wrong place or spelled another way is not in effect,
// so the check is on the rendered bytes.
func policyProblems(out, policy string) []string {
	var p []string
	if n := strings.Count(strings.ToLower(out), "content-security-policy"); n != 1 {
		p = append(p, fmt.Sprintf("%d mentions of a content security policy, want 1", n))
	}
	if !policyPrefixRE(policy).MatchString(out) {
		p = append(p, "the page does not start with the doctype, <html lang=\"en\">, <head>, at most the charset meta and the exact policy meta")
	}
	return p
}

func TestReportPolicyMalformed(t *testing.T) {
	const htmlTag = `<html lang="en">`
	page := func(head, body string) string {
		return "<!doctype html>" + htmlTag + "<head>" + head + "</head><body>" + body + "</body></html>"
	}
	title := `<title>x</title>`
	charset := `<meta charset="utf-8">`
	sheet := `<link rel="stylesheet" href="report.css">`
	for name, policy := range map[string]string{"server": serverPolicy, "shell": shellPolicy} {
		peer := shellPolicy
		if policy == shellPolicy {
			peer = serverPolicy
		}
		other := strings.Replace(policy, "default-src 'none'", "default-src *", 1)
		more := strings.Replace(policy, `form-action 'none'">`, `form-action 'none'; img-src *">`, 1)
		inline := strings.Replace(policy, `style-src 'self'`, `style-src 'self' 'unsafe-inline'`, 1)
		if more == policy || inline == policy || other == policy {
			t.Fatal("a variant row is the policy itself")
		}
		html := func(tag string) string {
			return strings.Replace(page(charset+policy+title, "x"), htmlTag, tag, 1)
		}
		for _, c := range []struct {
			name string
			out  string
			ok   bool
			want string // a problem that must be among those reported, if not ""
		}{
			{"in place", page(policy+title+sheet, "x"), true, ""},
			{"the other page's policy", page(peer+title, "x"), false, ""},
			{"with unsafe-inline", page(inline+title, "x"), false, ""},
			{"policy last in head", page(title+policy, "x"), false, ""},
			{"charset then policy", page(charset+policy+title, "x"), true, ""},
			{"charset with white space", page("\n"+charset+"\n"+policy+title, "x"), true, ""},
			{"white space before the doctype", "\n" + page(policy, "x"), false, ""},
			{"white space between the pieces", "<!doctype html>\n" + htmlTag + "\n<head>\n" + charset + "\n" + policy + title + "</head><body>x</body></html>", true, ""},
			{"charset in upper case", page(strings.ToUpper(charset)+policy, "x"), false, ""},
			{"two charsets", page(charset+charset+policy, "x"), false, ""},
			{"body before head", "<!doctype html>" + htmlTag + "<body><head>" + policy + "</head>x</body></html>", false, ""},
			{"text before the doctype", "x" + page(policy, "x"), false, ""},
			{"element between the doctype and the html tag", strings.Replace(page(policy, "x"), htmlTag, "<p></p>"+htmlTag, 1), false, ""},
			{"doctype in upper case", strings.Replace(page(policy, "x"), "<!doctype html>", "<!DOCTYPE html>", 1), false, ""},
			{"html tag as rendered", html(htmlTag), true, ""},
			{"html tag name with a suffix", html(`<htmlx lang="en">`), false, ""},
			{"html tag name with a dash suffix", html(`<html-x lang="en">`), false, ""},
			{"html tag name with a colon suffix", html(`<html:x>`), false, ""},
			{"html tag without lang", html(`<html>`), false, ""},
			{"name instead of http-equiv", page(strings.Replace(policy, "http-equiv", "name", 1)+title, "x"), false, ""},
			{"in the body", page(title, policy), false, ""},
			{"after the head", "<!doctype html>" + htmlTag + "<head>" + title + "</head>" + policy + "<body>x</body></html>", false, ""},
			{"after the style sheet", page(sheet+policy, "x"), false, ""},
			{"missing", page(title+sheet, "x"), false, "0 mentions"},
			{"twice", page(policy+policy, "x"), false, "2 mentions"},
			{"another policy beside it", page(policy+other, "x"), false, "2 mentions"},
			{"another policy in the body", page(policy, other), false, "2 mentions"},
			{"a weaker policy only", page(other, "x"), false, ""},
			{"the policy with more directives", page(more+title, "x"), false, ""},
			{"the policy with more directives, after the charset", page(charset+more+title, "x"), false, ""},
			{"meta with a name before it", page(`<meta name="x">`+policy, "x"), false, ""},
			{"meta with an open quote before it", page(`<meta a="x>`+policy, "x"), false, ""},
			{"latin1 charset before it", page(`<meta charset="latin1">`+policy, "x"), false, ""},
			{"meta with a name after the charset", page(charset+`<meta name="x">`+policy, "x"), false, ""},
			{"upper case attribute", page(strings.Replace(policy, "http-equiv", "HTTP-EQUIV", 1), "x"), false, ""},
			{"inside a comment", page("<!--"+policy+"-->", "x"), false, ""},
			{"no head", "<!doctype html>" + htmlTag + policy + "<body>x</body></html>", false, ""},
			{"script before it", page(`<script>x</script>`+policy, "x"), false, ""},
			{"empty page", "", false, ""},
		} {
			got := policyProblems(c.out, policy)
			if (len(got) == 0) != c.ok {
				t.Errorf("%s, %s: problems %v, want ok=%v", name, c.name, got, c.ok)
			}
			if c.want != "" && !strings.Contains(strings.Join(got, "\n"), c.want) {
				t.Errorf("%s, %s: problems %v, want one with %q", name, c.name, got, c.want)
			}
		}
	}
}

// Each thing that can come between <head> and the policy and leave the policy
// meta present but not in effect is refused, at each position: before the
// charset meta, after it, and (for the kinds that wrap) around the policy. The
// pages a reader gets pass, with the charset meta and without it.
func TestReportPolicyPermutations(t *testing.T) {
	charset := `<meta charset="utf-8">`
	page := func(head string) string {
		return "<!doctype html><html lang=\"en\"><head>" + head + "<title>x</title></head><body>x</body></html>"
	}
	inserts := map[string]string{
		"element":  `<p></p>`,
		"text":     `x`,
		"title":    `<title>x</title>`,
		"comment":  `<!-- -->`,
		"noscript": `<noscript></noscript>`,
		"template": `<template></template>`,
	}
	wraps := map[string][2]string{
		"noscript": {"<noscript>", "</noscript>"},
		"template": {"<template>", "</template>"},
	}
	r, trace := fixtureReport(t, reportFormats[0].fixture)
	for name, pg := range map[string]struct{ policy, out string }{
		"server": {serverPolicy, renderReport(t, r, trace)},
		"shell":  {shellPolicy, renderShell(t, ReportFormat)},
	} {
		rows := 0
		refuse := func(row, head string) {
			rows++
			if got := policyProblems(page(head), pg.policy); len(got) == 0 {
				t.Errorf("%s, %s: %q was accepted", name, row, head)
			}
		}
		for kind, x := range inserts {
			refuse(kind+" before the policy, no charset", x+pg.policy)
			refuse(kind+" before the charset", x+charset+pg.policy)
			refuse(kind+" between the charset and the policy", charset+x+pg.policy)
		}
		for kind, w := range wraps {
			refuse(kind+" around the policy, no charset", w[0]+pg.policy+w[1])
			refuse(kind+" around the policy, after the charset", charset+w[0]+pg.policy+w[1])
			refuse(kind+" around the charset and the policy", w[0]+charset+pg.policy+w[1])
		}
		if rows != 24 {
			t.Errorf("%s: %d permutation rows, want 24", name, rows)
		}
		// The real page passes as rendered and with the charset meta removed
		// (and not otherwise: the charset must be what is removed).
		if !strings.Contains(pg.out, charset) {
			t.Fatalf("%s: the rendered page has no charset meta; the rows below would not test it", name)
		}
		bare := strings.Replace(pg.out, charset, "", 1)
		for row, o := range map[string]string{"as rendered": pg.out, "without charset": bare} {
			for _, pr := range policyProblems(o, pg.policy) {
				t.Errorf("%s, %s: %s", name, row, pr)
			}
		}
		// Control: the same page with a <p></p> where the charset was is refused.
		if got := policyProblems(strings.Replace(pg.out, charset, "<p></p>", 1), pg.policy); len(got) == 0 {
			t.Errorf("%s: the rendered page with an element before the policy was accepted", name)
		}
	}
}

// scriptTag is the one script element a page may hold: the shell's.
const scriptTag = `<script src="report.js"></script>`

// The policy is in effect on the pages a reader gets, with plain and with
// hostile data. The server page has no script; the shell has exactly
// scriptTag. Neither policy allows an inline source or a host.
func TestReportPolicyInEffect(t *testing.T) {
	for name, pol := range map[string]string{"server": serverPolicy, "shell": shellPolicy} {
		content := regexp.MustCompile(`content="([^"]*)"`).FindStringSubmatch(pol)[1]
		for _, d := range strings.Split(content, "; ") {
			f := strings.Fields(d)
			if len(f) != 2 || (f[1] != "'none'" && f[1] != "'self'") {
				t.Errorf("%s policy: directive %q allows more than 'none' or 'self'", name, d)
			}
		}
	}
	fix, trace := fixtureReport(t, reportFormats[0].fixture)
	for name, c := range map[string]struct {
		r     *Report
		trace string
	}{
		"fixture": {fix, trace},
		"plain":   {hostileReport(t, false, false, "x\n"), "x\n"},
		"release": {hostileReport(t, false, true, "x\n"), "x\n"},
		"hostile": {hostileReport(t, true, false, "<script>\n"), "<script>\n"},
	} {
		out := renderReport(t, c.r, c.trace)
		for _, p := range policyProblems(out, serverPolicy) {
			t.Errorf("%s: %s", name, p)
		}
		if strings.Contains(strings.ToLower(out), "<script") {
			t.Errorf("%s: the server page has a script", name)
		}
	}
	shell := renderShell(t, ReportFormat)
	for _, p := range policyProblems(shell, shellPolicy) {
		t.Errorf("shell: %s", p)
	}
	if n, m := strings.Count(strings.ToLower(shell), "<script"), strings.Count(shell, scriptTag); n != 1 || m != 1 {
		t.Errorf("shell: %d script tags, %d of them %s; want exactly that one", n, m, scriptTag)
	}
}

// fillFields walks a value built from structs, slices and scalars and calls
// set for each scalar leaf with its Go path ("Files[].Name"). A kind it does
// not know fails the test, so a new field of a new kind cannot go unnoticed.
func fillFields(t *testing.T, v reflect.Value, path string, set func(path string, v reflect.Value)) {
	t.Helper()
	switch v.Kind() {
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			p := v.Type().Field(i).Name
			if path != "" {
				p = path + "." + p
			}
			fillFields(t, v.Field(i), p, set)
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 2, 2))
		for i := 0; i < 2; i++ {
			fillFields(t, v.Index(i), path+"[]", set)
		}
	case reflect.String, reflect.Bool, reflect.Uint64, reflect.Int64:
		set(path, v)
	default:
		t.Fatalf("field %s has kind %s: teach the report tests about it", path, v.Kind())
	}
}

// hostileText is what every string field holds in a hostile report: it opens
// an element, a script, an image and a link, and ends the title, the style
// and the pre block the page puts text in.
const hostileText = "</pre><script src=//x>javascript:alert(1)<img src=http://x>{{.}}</title></style>\"'><a href=http://x>"

// fixedLeaves are the string leaves a renderable report cannot make hostile:
// the format and kind the reader requires, and the empty install version of
// a report that is not a release (hostile text in it is the release row).
func fixedLeaves(release bool) map[string]bool {
	return map[string]bool{"Format": true, "Kind": true, "Tool.InstallVersion": !release}
}

// hostileReport fills every field of a Report by reflection. Strings are
// hostile or plain; the cut is trace's. Tool.InstallVersion keeps its fill
// when release is true, which renders the install line (with hostile text in
// it), and is empty otherwise, which renders the build line.
func hostileReport(t *testing.T, hostile, release bool, trace string) *Report {
	t.Helper()
	return buildReport(t, hostile, release, trace, "")
}

// buildReport is hostileReport with one string leaf, plainPath, forced to a
// plain value (the property test of nonHostile uses it; "" = none).
func buildReport(t *testing.T, hostile, release bool, trace, plainPath string) *Report {
	t.Helper()
	var r Report
	n := 0
	fillFields(t, reflect.ValueOf(&r).Elem(), "", func(path string, v reflect.Value) {
		n++
		switch v.Kind() {
		case reflect.String:
			switch {
			case path == plainPath:
				v.SetString("plain")
			case hostile:
				v.SetString(fmt.Sprintf("%s%d", hostileText, n))
			default:
				v.SetString(fmt.Sprintf("plain%d", n))
			}
		case reflect.Bool:
			v.SetBool(true)
		case reflect.Uint64:
			v.SetUint(uint64(n))
		case reflect.Int64:
			v.SetInt(int64(n))
		}
	})
	r.Format, r.Kind, r.Trace = ReportFormat, "exec", Cut([]byte(trace))
	if !release {
		r.Tool.InstallVersion = ""
	}
	return &r
}

// stringLeaves returns every string leaf of v by path ("Files[].Name"), one
// entry per element.
func stringLeaves(v reflect.Value, path string, out map[string][]string) {
	switch v.Kind() {
	case reflect.Pointer:
		stringLeaves(v.Elem(), path, out)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			p := v.Type().Field(i).Name
			if path != "" {
				p = path + "." + p
			}
			stringLeaves(v.Field(i), p, out)
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			stringLeaves(v.Index(i), path+"[]", out)
		}
	case reflect.String:
		out[path] = append(out[path], v.String())
	}
}

// nonHostile lists the string leaves of a hostile report that do not hold
// hostile text, sorted, apart from fixedLeaves. A leaf that is not hostile is
// a leaf the hostile test does not test.
func nonHostile(r *Report, release bool) []string {
	leaves := map[string][]string{}
	stringLeaves(reflect.ValueOf(r), "", leaves)
	var bad []string
	for path, vals := range leaves {
		if fixedLeaves(release)[path] {
			continue
		}
		for _, s := range vals {
			if !strings.Contains(s, "<script") {
				bad = append(bad, path)
				break
			}
		}
	}
	sort.Strings(bad)
	return bad
}

// The guard that makes TestReportHostileData cover every field: one plain
// leaf, anywhere, is reported, and nothing else is.
func TestNonHostileGuard(t *testing.T) {
	for _, release := range []bool{false, true} {
		trace := "</pre><script>\n"
		if bad := nonHostile(buildReport(t, true, release, trace, ""), release); len(bad) != 0 {
			t.Errorf("release=%v: a fully hostile report has non-hostile leaves %v", release, bad)
		}
		leaves := map[string][]string{}
		stringLeaves(reflect.ValueOf(buildReport(t, true, release, trace, "")), "", leaves)
		if len(leaves) < 20 {
			t.Fatalf("only %d string leaves found; the walk is not reading the report", len(leaves))
		}
		for path := range leaves {
			if fixedLeaves(release)[path] {
				continue
			}
			got := nonHostile(buildReport(t, true, release, trace, path), release)
			if len(got) != 1 || got[0] != path {
				t.Errorf("release=%v: leaf %s made plain, nonHostile = %v", release, path, got)
			}
		}
	}
	// An empty string is not hostile either.
	if got := nonHostile(&Report{Test: hostileText}, false); len(got) == 0 {
		t.Error("a report with empty leaves has no non-hostile leaves")
	}
}

// inTag counts what an attacker would need: an href= or src= inside a tag of
// the output. Escaped hostile text can contain the letters "src=" in element
// text, so the count is of tag interiors only.
func inTag(out, attr string) int {
	n := 0
	for _, tag := range regexp.MustCompile(`(?s)<[^>]*>`).FindAllString(out, -1) {
		n += strings.Count(strings.ToLower(tag), attr)
	}
	return n
}

// Hostile values in every string field add no markup: the page has the same
// number of '<', in-tag href= and in-tag src= as with plain values, and no
// script. The two renderings share the same branches (release or not, trace
// cut or not), so each combination is run.
func TestReportHostileData(t *testing.T) {
	for _, release := range []bool{false, true} {
		for _, cutTrace := range []bool{false, true} {
			name := fmt.Sprintf("release=%v cut=%v", release, cutTrace)
			trace := func(unit string) string {
				if !cutTrace {
					return unit + "\n" + unit + "\n"
				}
				return strings.Repeat(unit+"\n", maxInlineTrace/len(unit)+1)
			}
			pt := trace("plain trace line")
			plain := renderReport(t, hostileReport(t, false, release, pt), pt)
			ht := trace("</pre><script src=//x>{{.}}<img src=http://x>")
			hr := hostileReport(t, true, release, ht)
			// Every string leaf holds hostile text, so a field that a new
			// template path or a cast leaves unchecked cannot hide behind a
			// plain value.
			if bad := nonHostile(hr, release); len(bad) != 0 {
				t.Fatalf("%s: leaves that are not hostile: %v", name, bad)
			}
			hostile := renderReport(t, hr, ht)
			if release != strings.Contains(plain, "go install") {
				t.Errorf("%s: the branch under test is not the one rendered", name)
			}
			if cutTrace && !strings.Contains(hostile, "lines omitted here") {
				t.Errorf("%s: the trace was not cut", name)
			}
			if p, h := strings.Count(plain, "<"), strings.Count(hostile, "<"); p != h {
				t.Errorf("%s: '<' count %d plain, %d hostile", name, p, h)
			}
			for _, attr := range []string{"href=", "src="} {
				if p, h := inTag(plain, attr), inTag(hostile, attr); p != h {
					t.Errorf("%s: in-tag %s count %d plain, %d hostile", name, attr, p, h)
				}
			}
			if strings.Contains(strings.ToLower(hostile), "<script") || strings.Contains(hostile, "<img") {
				t.Errorf("%s: hostile data produced an element", name)
			}
			if !strings.Contains(hostile, "&lt;/pre&gt;&lt;script") {
				t.Errorf("%s: hostile text is not shown escaped", name)
			}
		}
	}
}

// reportHidden names the Report leaves (by JSON path) the page does not show,
// with the reason. An entry must be a real leaf with a reason.
var reportHidden = map[string]string{
	"format":           "the page states the format it reads as data-format, not as text",
	"kind":             "exec is the only kind; nothing to tell the reader",
	"trace.head_bytes": "the cut's position: the page shows the bytes, not their count",
	"trace.tail_bytes": "the cut's position: the page shows the bytes, not their count",
}

// boolMarkers is the text a true bool leaf puts on the page; the test also
// requires the text to be absent when the leaf is false.
var boolMarkers = map[string]string{
	"dirty": "uncommitted changes",
}

// jsonLeaf maps a Go leaf path ("Tool.InstallVersion", "Files[].Name") to the
// document's path ("tool.install_version", "files[].name").
func jsonLeaf(goPath string) string {
	t := reflect.TypeOf(Report{})
	var out []string
	for _, part := range strings.Split(goPath, ".") {
		name, list := strings.CutSuffix(part, "[]")
		f, _ := t.FieldByName(name)
		t = f.Type
		if list {
			t = t.Elem()
		}
		j := jsonName(f)
		if list {
			j += "[]"
		}
		out = append(out, j)
	}
	return strings.Join(out, ".")
}

// Every leaf of Report, set to a distinct value, appears on the server page,
// or is in reportHidden with a reason. The trace's sizes are a real trace's,
// since RenderReport checks the cut.
func TestReportShowsEveryField(t *testing.T) {
	trace := strings.Repeat("t\n", 4938) // 9876 bytes
	r := plainReport(trace)
	type marker struct{ path, text string }
	var markers []marker
	n := 0
	fillFields(t, reflect.ValueOf(r).Elem(), "", func(path string, v reflect.Value) {
		n++
		jp := jsonLeaf(path)
		clean := strings.NewReplacer("[]", "L", ".", "_").Replace(path)
		switch v.Kind() {
		case reflect.String:
			m := fmt.Sprintf("MK%03d_%s", n, clean)
			v.SetString(m)
			markers = append(markers, marker{jp, m})
		case reflect.Uint64:
			v.SetUint(uint64(9100000 + n))
			markers = append(markers, marker{jp, fmt.Sprint(9100000 + n)})
		case reflect.Int64:
			v.SetInt(int64(9200000 + n))
			markers = append(markers, marker{jp, fmt.Sprint(9200000 + n)})
		case reflect.Bool:
			text, ok := boolMarkers[jp]
			if !ok {
				if _, hidden := reportHidden[jp]; !hidden {
					t.Errorf("bool leaf %s has no entry in boolMarkers or reportHidden", jp)
				}
				return
			}
			v.SetBool(true)
			markers = append(markers, marker{jp, text})
		}
	})
	r.Format, r.Kind = ReportFormat, "exec"
	r.Trace.Bytes, r.Trace.HeadBytes, r.Trace.TailBytes = 9876, 9876, 0
	for i, m := range markers {
		switch m.path {
		case "trace.bytes":
			markers[i].text = "9876"
		case "format", "kind", "trace.head_bytes", "trace.tail_bytes":
			markers[i].text = ""
		}
	}
	out := renderReport(t, r, trace)
	for _, m := range markers {
		if _, hidden := reportHidden[m.path]; hidden {
			continue
		}
		if _, isBool := boolMarkers[m.path]; isBool && strings.Contains(out, m.text) {
			continue
		}
		if m.text == "" || !strings.Contains(out, ">"+m.text+"<") {
			t.Errorf("leaf %s: marker %q is not on the page as an element's text", m.path, m.text)
		}
	}
	// A false bool shows nothing.
	r.Dirty = false
	if strings.Contains(renderReport(t, r, trace), boolMarkers["dirty"]) {
		t.Errorf("dirty false still shows %q", boolMarkers["dirty"])
	}
	// Every list entry names a leaf of Report.
	leaves := map[string]bool{}
	var probe Report
	fillFields(t, reflect.ValueOf(&probe).Elem(), "", func(path string, _ reflect.Value) { leaves[jsonLeaf(path)] = true })
	for path, why := range reportHidden {
		if !leaves[path] || why == "" {
			t.Errorf("reportHidden[%q] = %q: not a leaf, or no reason", path, why)
		}
	}
	for path := range boolMarkers {
		if !leaves[path] {
			t.Errorf("boolMarkers[%q]: not a leaf", path)
		}
	}
}

func TestReportDeterministic(t *testing.T) {
	trace := strings.Repeat("line\n", 10)
	r := hostileReport(t, true, true, trace)
	if renderReport(t, r, trace) != renderReport(t, r, trace) {
		t.Error("the same Report rendered twice gave different bytes")
	}
	if renderShell(t, ReportFormat) != renderShell(t, ReportFormat) {
		t.Error("the shell rendered twice gave different bytes")
	}
}

// The key/value lists keep the caller's order: no map, no sorting.
func TestReportListOrder(t *testing.T) {
	kv := []ReportKV{{"ZZ_first", "1"}, {"AA_second", "2"}, {"MM_third", "3"}}
	r := plainReport("")
	r.Args, r.Exec, r.Env, r.Files = kv, kv, kv, []ReportFile{{Name: "zz.bin"}, {Name: "aa.bin"}}
	out := renderReport(t, r, "")
	for _, section := range []string{"Args", "Exec", "Env"} {
		from := out[strings.Index(out, "<h3>"+section+"</h3>"):]
		i, j, k := strings.Index(from, "ZZ_first"), strings.Index(from, "AA_second"), strings.Index(from, "MM_third")
		if !(0 < i && i < j && j < k) {
			t.Errorf("%s rows are out of order: %d %d %d", section, i, j, k)
		}
	}
	if strings.Index(out, "zz.bin") > strings.Index(out, "aa.bin") {
		t.Error("file rows are out of order")
	}
}

// With a writer that fails, RenderReport returns the writer's error.
type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, fmt.Errorf("disk full") }

func TestRenderReportWriteError(t *testing.T) {
	if err := RenderReport(failWriter{}, plainReport(""), nil); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("err = %v, want the writer's error", err)
	}
	if err := RenderReportShell(failWriter{}, ReportFormat); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("shell: err = %v, want the writer's error", err)
	}
}

// A format this build does not read is refused by both renderers before they
// write anything, the same shapes the reader refuses.
func TestRenderReportFormat(t *testing.T) {
	for _, f := range malformedWords(ReportFormat) {
		var b bytes.Buffer
		r := plainReport("")
		r.Format = f
		if err := RenderReport(&b, r, nil); !errors.Is(err, ErrReportFormat) || b.Len() != 0 {
			t.Errorf("RenderReport format %q: err %v, wrote %d bytes; want ErrReportFormat and nothing", f, err, b.Len())
		}
		if err := RenderReportShell(&b, f); !errors.Is(err, ErrReportFormat) || b.Len() != 0 {
			t.Errorf("RenderReportShell format %q: err %v, wrote %d bytes; want ErrReportFormat and nothing", f, err, b.Len())
		}
	}
}

// ReportAsset serves exactly reportAssets, each the embedded file.
func TestReportAsset(t *testing.T) {
	for _, a := range []string{"report.js", "report.css"} {
		got, err := ReportAsset(a)
		want, _ := os.ReadFile(a)
		if err != nil || !bytes.Equal(got, want) || len(want) == 0 {
			t.Errorf("ReportAsset(%q): err %v, %d bytes, want the file's %d", a, err, len(got), len(want))
		}
	}
	bad := append(malformedWords("report.js"), malformedWords("report.css")...)
	bad = append(bad, "report.html", "../report.js", "./report.js", "REPORT.JS", "report.js report.css", "testdata")
	for _, a := range bad {
		if _, err := ReportAsset(a); err == nil {
			t.Errorf("ReportAsset(%q) succeeded, want a refusal", a)
		}
	}
}

// analysisLabel is the analysis section's label, fixed in the template and so
// the same in both renderers (RR3).
const analysisLabel = "AI-drafted analysis. Not checked by a person. Compare it with the evidence above."

// analysisMarks are what a page holds only with an analysis: the section's
// tag, its label and its text slot.
var analysisMarks = []string{`<section data-if="analysis">`, analysisLabel, `data-f="analysis"`}

// checkAnalysisSection requires page to hold every analysis mark when want,
// and none otherwise; it fails naming the first mark that is otherwise.
func checkAnalysisSection(t *testing.T, page string, want bool) {
	t.Helper()
	for _, m := range analysisMarks {
		if strings.Contains(page, m) != want {
			verb := "lacks"
			if !want {
				verb = "holds"
			}
			t.Errorf("the page %s the analysis mark %q", verb, m)
			return
		}
	}
}

// textOfBytes is a valid UTF-8 string of exactly n bytes: two-byte runes as
// far as they fit, so its rune count is about half its byte count.
func textOfBytes(n int) string {
	return strings.Repeat("é", n/2) + strings.Repeat("x", n%2)
}

// TestReportAnalysis is RR3 on the server page and in the document, in three
// parts: the page (analysisPage), CheckAnalysis at its limits (analysisLimits)
// and the same limits through DecodeReport, the reader of a hand-edited
// run.json (analysisReader).
func TestReportAnalysis(t *testing.T) {
	t.Run("page", analysisPage)
	t.Run("limits", analysisLimits)
	t.Run("reader", analysisReader)
}

// analysisPage: the section holds the label's exact text and the analysis as
// it is, only with the field and whatever the other optional parts say; it is
// the last element of main, after the trace; hostile analysis text adds no
// markup.
func analysisPage(t *testing.T) {
	trace := "a\nb\n"
	text := "line one\nline two <b>&amp;</b> é\n"
	for _, release := range []bool{false, true} {
		for _, dirty := range []bool{false, true} {
			for _, with := range []bool{false, true} {
				t.Run(fmt.Sprintf("release=%v dirty=%v analysis=%v", release, dirty, with), func(t *testing.T) {
					r := hostileReport(t, false, release, trace)
					r.Dirty, r.Analysis = dirty, ""
					if with {
						r.Analysis = text
					}
					out := renderReport(t, r, trace)
					checkAnalysisSection(t, out, with)
					if !with {
						return
					}
					if strings.Count(out, "<section") != 1 || !strings.Contains(out, `<div class="pre" data-f="analysis">`+html.EscapeString(text)+`</div>`) {
						t.Errorf("the analysis is not shown as it is, once:\n%s", out[strings.Index(out, `<h2 id="trace">`):])
					}
					// Last, after the trace: the section ends main.
					if main := mainRE.FindString(out); !strings.HasSuffix(main, "</section>\n</main>") {
						t.Errorf("the analysis section is not the last element of main:\n%s", main)
					}
					// The label is one element's whole text.
					if !strings.Contains(out, ">"+analysisLabel+"<") {
						t.Errorf("the label is not one element's exact text %q", analysisLabel)
					}
				})
			}
		}
	}
	// Hostile analysis text adds no markup: a tag only where the page with
	// plain text has one, no script, no image; the text is shown escaped. A
	// NUL becomes U+FFFD (html/template's rule).
	hostile := "</pre><script src=//x>alert(1)</script><img src=http://x><a href=http://x>'x'</a>"
	page := func(t *testing.T, analysis string) string {
		t.Helper()
		return renderReport(t, &Report{Format: ReportFormat, Kind: "exec", Trace: Cut([]byte(trace)), Analysis: analysis}, trace)
	}
	for _, c := range []struct{ name, analysis, shown string }{
		{"hostile text", hostile, html.EscapeString(hostile)},
		{"a NUL", "a\x00b", "a\ufffdb"},
	} {
		t.Run(c.name, func(t *testing.T) {
			plain := page(t, "plain analysis")
			out := page(t, c.analysis)
			if len(tagRE.FindAllString(out, -1)) != len(tagRE.FindAllString(plain, -1)) || strings.Contains(out, "<script") || strings.Contains(out, "<img") {
				t.Errorf("the analysis text added markup:\n%s", out)
			}
			if !strings.Contains(out, `<div class="pre" data-f="analysis">`+c.shown+`</div>`) {
				t.Errorf("the analysis is not shown as %q:\n%s", c.shown, out)
			}
		})
	}
}

// analysisLimits: CheckAnalysis at its limits. The limit's value; the size at
// -1, 0 and +1 bytes, in one-byte and two-byte runes (a byte count, not a
// rune count); text with no visible character; invalid UTF-8.
func analysisLimits(t *testing.T) {
	if MaxAnalysisBytes != 64<<10 {
		t.Errorf("MaxAnalysisBytes = %d, want 64 KiB", MaxAnalysisBytes)
	}
	empty := "is empty or holds no visible character"
	for _, c := range []struct {
		name, in, want string // want: "" = accepted, else in the refusal
	}{
		{"one byte", "x", ""},
		{"leading and trailing space", "  x \t\n", ""},
		{"a NUL beside text", "a\x00b", ""},
		{"a bidi override beside text", "a\u202eb", ""},
		{"limit - 1", strings.Repeat("x", MaxAnalysisBytes-1), ""},
		{"limit", strings.Repeat("x", MaxAnalysisBytes), ""},
		{"limit + 1", strings.Repeat("x", MaxAnalysisBytes+1), "is 65537 bytes, over the 65536-byte limit"},
		{"two-byte runes at limit - 1", textOfBytes(MaxAnalysisBytes - 1), ""},
		{"two-byte runes at the limit", textOfBytes(MaxAnalysisBytes), ""},
		{"two-byte runes at limit + 1", textOfBytes(MaxAnalysisBytes + 1), "is 65537 bytes, over the 65536-byte limit"},
		{"empty", "", empty},
		{"a space", " ", empty},
		{"a newline", "\n", empty},
		{"a tab, a space and CR LF", "\t \r\n", empty},
		{"a vertical tab and a form feed", "\v\f", empty},
		{"no-break space, ideographic space and NEL", "\u00a0\u3000\u0085", empty},
		{"a byte order mark", "\ufeff", empty},
		{"a zero-width space", "\u200b", empty},
		{"a bidi override", "\u202e", empty},
		{"a NUL alone", "\x00", empty},
		{"the text 0", "0", `is "0", which a page reads as no analysis`},
		{"0 and a newline", "0\n", ""},
		{"a space and 0", " 0", ""},
		{"00", "00", ""},
		{"1", "1", ""},
		{"a lone ff", "a\xffb", "is not valid UTF-8"},
		{"a truncated rune", "a\xc3", "is not valid UTF-8"},
		{"an encoded surrogate", "a\xed\xa0\x80b", "is not valid UTF-8"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := CheckAnalysis(c.in)
			switch {
			case c.want == "" && err != nil:
				t.Errorf("refused: %v", err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Errorf("err %v, want a refusal saying %q", err, c.want)
			}
		})
	}
}

// analysisReader: DecodeReport applies CheckAnalysis to a hand-edited
// run.json and keeps the text as it is; what it accepts is what the page
// shows. Invalid UTF-8 is spliced in raw: json.Marshal would replace each bad
// byte with U+FFFD.
func analysisReader(t *testing.T) {
	doc := func(val any) []byte { return setAt(t, "analysis", val) }
	esc := string(rune(0x1b))
	over := "analysis is 65537 bytes, over the 65536-byte limit"
	_, ftrace := fixtureReport(t, "testdata/report/v1")
	for _, c := range []struct {
		name string
		in   []byte
		text string // the analysis that arrives
		want string // "" = read; else in the refusal
	}{
		{"missing", editFixture(t, jpath{"analysis"}, func(m map[string]any, k string) { delete(m, k) }), "", ""},
		{"a text", doc(" x \n"), " x \n", ""},
		{"a multi-line text", doc("a\r\nb\nc\n"), "a\r\nb\nc\n", ""},
		{"an ESC byte (the run's own text)", doc("a" + esc + "[2K"), "a" + esc + "[2K", ""},
		{"limit - 1", doc(strings.Repeat("x", MaxAnalysisBytes-1)), strings.Repeat("x", MaxAnalysisBytes-1), ""},
		{"limit", doc(textOfBytes(MaxAnalysisBytes)), textOfBytes(MaxAnalysisBytes), ""},
		{"limit + 1", doc(strings.Repeat("x", MaxAnalysisBytes+1)), "", over},
		{"two-byte runes at limit + 1", doc(textOfBytes(MaxAnalysisBytes + 1)), "", over},
		{"empty", doc(""), "", "analysis is empty or holds no visible character"},
		{"white space only", doc(" \t\r\n"), "", "analysis is empty or holds no visible character"},
		{"the text 0", doc("0"), "", `analysis is "0", which a page reads as no analysis`},
		{"0 and a newline", doc("0\n"), "0\n", ""},
		{"null", doc(nil), "", "analysis is null"},
		{"a number", doc(1), "", "cannot unmarshal number"},
		{"a list", doc([]any{"x"}), "", "cannot unmarshal array"},
		{"an object", doc(map[string]any{"a": "b"}), "", "cannot unmarshal object"},
		{"a lone ff", bytes.Replace(doc("MARK"), []byte("MARK"), []byte("a\xffb"), 1), "", "is not valid UTF-8"},
		{"a lone surrogate escape", bytes.Replace(doc("MARK"), []byte("MARK"), []byte(`a\ud800b`), 1), "", "lone surrogate"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := DecodeReport(bytes.NewReader(c.in))
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("refused: %v", err)
			case c.want == "" && got.Analysis != c.text:
				t.Errorf("read as %q, want %q", got.Analysis, c.text)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Errorf("err %v, want a refusal saying %q", err, c.want)
			}
			if err == nil {
				checkAnalysisSection(t, renderReport(t, got, ftrace), c.text != "")
			}
		})
	}
}

// malformedWords are the malformed shapes of one valid word w: CR LF, a
// trailing space, a trailing comment, empty, a prefix, an extension, two
// words, another case.
func malformedWords(w string) []string {
	return []string{w + "\r\n", w + "\n", w + " ", " " + w, w + " # c", "", w[:len(w)-1], w + "x", w + "0", w + " " + w, strings.ToUpper(w)}
}
