package viewer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/trace"
)

func fixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/fixture.txt")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func render(t *testing.T, trace []byte) string {
	t.Helper()
	var buf bytes.Buffer
	if err := Render(&buf, trace, "fixture.txt", Recorded{}); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// The page has the key elements and the model carries lanes, segments,
// faults and invariant hits.
func TestRenderFixture(t *testing.T) {
	trace := fixture(t)
	page := render(t, trace)
	for _, want := range []string{
		"<canvas", "<!DOCTYPE html>", "fixture.txt",
		`"label":"log matching (7-8, t2)"`, // hit chip data
		`"kind":"election safety"`,
		`"kind":"state machine safety"`,
		`"kind":"partition"`, `"kind":"isolate"`, `"kind":"pause"`, `"kind":"down"`,
		"n1.1", // second incarnation
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(page, "/*MANGOSIM_DATA*/") || strings.Contains(page, "{{TITLE}}") {
		t.Error("template slots left unfilled")
	}

	m := Parse(trace, "fixture.txt")
	if got := len(m.Lanes); got != 4 {
		t.Errorf("lanes = %d, want 4", got)
	}
	if !m.Lanes[3].Client || m.Lanes[0].Client {
		t.Errorf("client lane wrong: %+v", m.Lanes)
	}
	if len(m.Segs) != 2 || m.Segs[0].From != 0 || m.Segs[0].To != 1 || m.Segs[1].From != 1 || m.Segs[1].To != 0 {
		t.Errorf("segments: %+v", m.Segs)
	}
	if len(m.Incs) != 5 {
		t.Errorf("incarnations = %d, want 5", len(m.Incs))
	}
	if len(m.Ops) != 2 || m.Ops[0].Status != "ok" || m.Ops[1].Status != "fail" {
		t.Errorf("ops: %+v", m.Ops)
	}
	// The kill of n1 ends when n1.1 spawns.
	for _, b := range m.Bands {
		if b.Kind == "down" && (b.Lane != 1 || b.From != 3e9 || b.To != 3.5e9) {
			t.Errorf("down band: %+v", b)
		}
	}
	var kinds []string
	for _, g := range m.Groups {
		kinds = append(kinds, g.Label)
	}
	want := []string{"election safety (term 2)", "log matching (7-8, t2)", "acked write lost (7)", "state machine safety (7)"}
	if fmt.Sprint(kinds) != fmt.Sprint(want) {
		t.Errorf("groups = %q, want %q", kinds, want)
	}
	// Every APPEND of a violated (index, term) is highlighted: 2 per index.
	hot := 0
	for _, k := range m.Marks {
		if k.Kind == "append" && k.Hit {
			hot++
		}
	}
	if hot != 4 {
		t.Errorf("highlighted appends = %d, want 4", hot)
	}
}

// A kill that found the process in an fsync (host/sim.go kill, dieKilled):
// the deferred line marks the fault, and the down band opens at the death
// line "KILL (after fsync)", not before; one band in all. The same for each
// spelling pair of trace.KillDeferred and trace.KillAfter (a disk-op wait's
// "KILL (deferred: disk op)" and "KILL (after disk op)").
func TestDeferredKillBandStartsAtDeath(t *testing.T) {
	for i := range trace.KillDeferred {
		t.Run(trace.KillDeferred[i], func(t *testing.T) { deferredKillBand(t, trace.KillDeferred[i], trace.KillAfter[i]) })
	}
}

func deferredKillBand(t *testing.T, deferredLine, afterLine string) {
	tr := []byte("0.000000000 n0.0  spawn\n" +
		"0.500000000 n0.0  " + deferredLine + "\n" +
		"0.515000000 n0.0  " + afterLine + "\n" +
		"0.515000000 n0.0  exit 137\n" +
		"2.000000000 n0.1  spawn\n" +
		"3.000000000 n0.1  | step ok\n")
	m := Parse(tr, "deferred")
	var down []Band
	for _, b := range m.Bands {
		if b.Kind == "down" {
			down = append(down, b)
		}
	}
	if len(down) != 1 || down[0].From != 515e6 || down[0].To != 2e9 || down[0].Label != "killed" {
		t.Errorf("down bands = %+v, want one killed band 0.515s..2s", down)
	}
	marked := false
	for _, k := range m.Marks {
		marked = marked || k.Kind == "fault" && k.T == 5e8
	}
	if !marked {
		t.Error("no fault mark at the deferred kill's instant")
	}
}

// A power loss on a node whose process is already down ("KILL (power loss,
// process down)", host/sim.go kill's dead path: the disk crashes, the process
// state does not change) marks a fault but opens no second down band: the
// node's band stays the one its kill opened, closing at its restart.
func TestDeadPowerLossKeepsOneDownBand(t *testing.T) {
	trace := []byte("0.000000000 n0.0  spawn\n" +
		"0.500000000 n0.0  KILL\n" +
		"0.500000000 n0.0  exit 137\n" +
		"0.800000000 n0.0  KILL (power loss, process down)\n" +
		"0.800000000 n0.0  disk crash: sectors kept 0/0, journal ops kept 0/0, files 0\n" +
		"2.000000000 n0.1  spawn\n" +
		"3.000000000 n0.1  | step ok\n")
	m := Parse(trace, "dead")
	var down []Band
	for _, b := range m.Bands {
		if b.Kind == "down" {
			down = append(down, b)
		}
	}
	if len(down) != 1 || down[0].Lane != 0 || down[0].From != 5e8 || down[0].To != 2e9 || down[0].Label != "killed" {
		t.Errorf("down bands = %+v, want one killed band 0.5s..2s", down)
	}
	// Two fault marks at 0.8s: the dead power loss and its disk crash line.
	faults := 0
	for _, k := range m.Marks {
		if k.Kind == "fault" && k.T == 8e8 && k.Lane == 0 {
			faults++
		}
	}
	if faults != 2 {
		t.Errorf("fault marks at 0.8s = %d, want 2 (the dead power loss and the disk crash)", faults)
	}
}

// forbidden is what no embedded page may contain: a reference to anything
// outside the page. Every template is checked against it; a page that links to
// its bundle siblings has those links removed first (allowedLinks).
var forbidden = regexp.MustCompile(`(?i)<script[^>]*\ssrc=|<link\b|<img\b|<iframe|<base\b|\bhref=|@import|url\(|https?://|//cdn|\bfetch\(|XMLHttpRequest|WebSocket|sendBeacon|importScripts|\bimport\(`)

// forbiddenStrict is added for every template that has no script: no element
// or attribute that can load or send anything, no event-handler attribute
// (onclick=, onload=, ...) and no javascript: URL, which run script without a
// <script tag.
var forbiddenStrict = regexp.MustCompile(`(?i)\bon[a-z]+\s*=|javascript:|\bsrc\s*=|\bsrcset\s*=|\bposter\s*=|\baction\s*=|\bping\s*=|<object\b|<embed\b|<form\b|<frame|<audio\b|<video\b|<source\b|<track\b|http-equiv\s*=\s*["']?refresh`)

// allowedLinks matches exactly the links a report page may have: href="#name"
// and href="<name>" for the names in ReportLinks, with the closing quote.
func allowedLinks() *regexp.Regexp {
	names := []string{`#[A-Za-z0-9_-]+`}
	for _, n := range ReportLinks {
		names = append(names, regexp.QuoteMeta(n))
	}
	return regexp.MustCompile(`\bhref="(` + strings.Join(names, "|") + `)"`)
}

// embeddedTemplates lists every *.html a //go:embed line of the package's
// non-test sources names, so a template added later is checked without a
// change to the tests that walk this list.
func embeddedTemplates(t *testing.T) []string {
	t.Helper()
	srcs, err := filepath.Glob("*.go")
	if err != nil || len(srcs) == 0 {
		t.Fatalf("no sources found: %v", err)
	}
	var out []string
	seen := map[string]bool{}
	fset := token.NewFileSet()
	for _, src := range srcs {
		if strings.HasSuffix(src, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, src, nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		for _, cg := range f.Comments {
			for _, c := range cg.List {
				rest, ok := strings.CutPrefix(c.Text, "//go:embed ")
				if !ok {
					continue
				}
				for _, pat := range strings.Fields(rest) {
					if u, err := strconv.Unquote(pat); err == nil {
						pat = u
					}
					ms, err := filepath.Glob(pat)
					if err != nil {
						t.Fatalf("%s: embed pattern %q: %v", src, pat, err)
					}
					for _, m := range ms {
						filepath.WalkDir(m, func(p string, d os.DirEntry, err error) error {
							if err == nil && !d.IsDir() && strings.HasSuffix(p, ".html") && !seen[p] {
								seen[p] = true
								out = append(out, p)
							}
							return nil
						})
					}
				}
			}
		}
	}
	return out
}

// Every .html file in the package directory is embedded (so checked), and the
// walk finds the two templates the package has today.
func TestEmbeddedTemplatesFound(t *testing.T) {
	got := map[string]bool{}
	for _, p := range embeddedTemplates(t) {
		got[p] = true
	}
	for _, want := range []string{"template.html", "report.html"} {
		if !got[want] {
			t.Errorf("embed walk missed %s (found %v)", want, got)
		}
	}
	files, _ := filepath.Glob("*.html")
	for _, f := range files {
		if !got[f] {
			t.Errorf("%s is in the package but no //go:embed line names it", f)
		}
	}
}

// reportLoads are the tags report.html holds that load a file, each exactly
// once: the style sheet both pages use, and the shell's script, which only
// the shell branch renders.
var reportLoads = []string{`<link rel="stylesheet" href="report.css">`, `{{if $.Shell}}<script src="report.js"></script>{{end}}`}

// selfContainedProblems is the check for a template with no inline script
// (report.html and any later one): for report.html, each of reportLoads once
// and nothing else that loads a file; for any other, no script at all; and
// only the allowed links, which are removed before the scan.
func selfContainedProblems(name, src string) []string {
	var out []string
	if name != "report.html" && strings.Contains(src, "href=") {
		out = append(out, name+" has a link and no rule that allows one")
	}
	if name == "report.html" {
		for _, l := range reportLoads {
			if n := strings.Count(src, l); n != 1 {
				out = append(out, fmt.Sprintf("%s: %d of %s, want 1", name, n, l))
			}
			src = strings.Replace(src, l, "", 1)
		}
	}
	if n := strings.Count(strings.ToLower(src), "<script"); n != 0 {
		out = append(out, fmt.Sprintf("%s: want no script, got %d", name, n))
	}
	rest := allowedLinks().ReplaceAllString(src, "")
	if m := forbidden.FindString(rest); m != "" {
		out = append(out, fmt.Sprintf("%s references the outside world: %q", name, m))
	}
	if m := forbiddenStrict.FindString(rest); m != "" {
		out = append(out, fmt.Sprintf("%s references the outside world: %q", name, m))
	}
	return out
}

// Each malformed page below is refused, and the clean page is not (so the
// table does not pass by refusing everything).
func TestSelfContainedMalformed(t *testing.T) {
	for _, c := range []struct {
		name, src string
		ok        bool
	}{
		{"clean", `<h1>x</h1><a href="run.json">r</a><a href="#top">t</a>`, true},
		{"script", `<script>1</script>`, false},
		{"upper-case script", `<SCRIPT>1</SCRIPT>`, false},
		{"onclick", `<h1 onclick="alert(1)">x</h1>`, false},
		{"onload upper case", `<body ONLOAD="x">`, false},
		{"handler with spaces", `<h1 onmouseover = "x">`, false},
		{"handler unquoted", `<h1 onfocus=x>`, false},
		{"javascript url", `<a href="javascript:alert(1)">x</a>`, false},
		{"javascript url upper case", `<a href="JavaScript:x">x</a>`, false},
		{"ping on a link", `<a href="#x" ping="//x">x</a>`, false},
		{"ping upper case", `<a href="#x" PING = "//x">x</a>`, false},
		{"word ending in ping", `<p>shopping, mapping</p>`, true},
		{"javascript in text", `<p>javascript: is not allowed</p>`, false},
		{"external href", `<a href="https://x">x</a>`, false},
		{"unlisted sibling link", `<a href="other.txt">x</a>`, false},
		{"img", `<img src="a">`, false},
		{"style import", `<style>@import "x";</style>`, false},
		{"style url", `<style>a{background:url(x)}</style>`, false},
		{"meta refresh", `<meta http-equiv="refresh" content="0;url=x">`, false},
		{"word starting with on", `<p>online, one, only</p>`, true},
		{"a second script", `{{if $.Shell}}<script src="x.js"></script>{{end}}`, false},
		{"the script again, outside the shell branch", `<script src="report.js"></script>`, false},
		{"a second style sheet", `<link rel="stylesheet" href="x.css">`, false},
		{"the style sheet twice", reportLoads[0], false},
		{"an inline script", `<script>1</script>`, false},
	} {
		// Every row is a report.html, so each holds the two loads once.
		if got := selfContainedProblems("report.html", strings.Join(reportLoads, "")+c.src); (len(got) == 0) != c.ok {
			t.Errorf("%s: problems %v, want ok=%v", c.name, got, c.ok)
		}
	}
	for i, l := range reportLoads {
		if got := selfContainedProblems("report.html", reportLoads[1-i]); len(got) == 0 {
			t.Errorf("report.html without %s was accepted", l)
		}
		if got := selfContainedProblems("other.html", l); len(got) == 0 {
			t.Errorf("another template with %s was accepted", l)
		}
	}
}

// The page is self-contained: nothing outside the page can be fetched. Every
// embedded template is checked; one with no rule below gets the strictest:
// no script, no link.
func TestSelfContained(t *testing.T) {
	for _, name := range embeddedTemplates(t) {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		switch name {
		case "template.html":
			if m := forbidden.FindString(src); m != "" {
				t.Errorf("%s references the outside world: %q", name, m)
			}
			if n := strings.Count(src, "<script"); n != 1 {
				t.Errorf("%s: want exactly one inline script, got %d", name, n)
			}
		default:
			for _, p := range selfContainedProblems(name, src) {
				t.Error(p)
			}
		}
	}
	// The style sheet the report pages load fetches nothing either.
	css, err := os.ReadFile("report.css")
	if err != nil {
		t.Fatal(err)
	}
	if m := forbidden.FindString(string(css)); m != "" || len(css) == 0 {
		t.Errorf("report.css references the outside world: %q", m)
	}
	// A hostile trace must not break out of the script or the title.
	evil := "0.000000000 n0.0  | APPEND 1 1 0 </script><script>alert(1)</script>\n"
	var buf bytes.Buffer
	if err := Render(&buf, []byte(evil), "<b>x</b>", Recorded{}); err != nil {
		t.Fatal(err)
	}
	page := buf.String()
	if strings.Count(page, "<script") != 1 || strings.Count(page, "</script>") != 1 {
		t.Error("trace text escaped the data script")
	}
	if strings.Contains(page, "<b>x</b>") {
		t.Error("title not escaped")
	}
}

func TestEmptyTrace(t *testing.T) {
	page := render(t, nil)
	if !strings.Contains(page, "<canvas") {
		t.Error("no canvas for an empty trace")
	}
}

// An 8k-line trace parses and renders in well under a second.
func TestLargeTrace(t *testing.T) {
	var b strings.Builder
	b.WriteString("0.000000000 n0.0  spawn\n0.000000000 n1.0  spawn\n0.000000000 n0.0  dial n1:7000 conn=1 fd=12 syn@1ms\n")
	for i := 0; i < 8400; i++ {
		ts := fmt.Sprintf("%d.%09d", i/1000, (i%1000)*1_000_000)
		switch i % 4 {
		case 0:
			fmt.Fprintf(&b, "%s net   conn=1 deliver 100B abcd1234 to n1.0\n", ts)
		case 1:
			fmt.Fprintf(&b, "%s n0.0  | APPEND %d 1 0 %08x\n", ts, i, i)
		case 2:
			fmt.Fprintf(&b, "%s n1.0  | APPLY %d 1 %08x\n", ts, i, i)
		default:
			fmt.Fprintf(&b, "%s net   held seg n0->n1 by partition until 9s\n", ts)
		}
	}
	trace := []byte(b.String())
	t0 := time.Now()
	page := render(t, trace)
	d := time.Since(t0)
	if n := strings.Count(string(trace), "\n"); n < 8000 {
		t.Fatalf("synthetic trace has %d lines", n)
	}
	if d > 2*time.Second {
		t.Errorf("render of %d lines took %v", strings.Count(string(trace), "\n"), d)
	}
	if !strings.Contains(page, "<canvas") {
		t.Error("no canvas")
	}
}

// With MANGOSIM_TRACE_695 pointing at the raft seed 1 trace (4c8f61a guest), the
// #695 log-matching events at (131-133, term 4) are the one highlighted group.
func TestTrace695(t *testing.T) {
	path := os.Getenv("MANGOSIM_TRACE_695")
	if path == "" {
		t.Skip("set MANGOSIM_TRACE_695 to the seed 1 trace of the 4c8f61a guest")
	}
	trace, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Files written by raftsim start with a "# mangosim-trace-header" line that
	// is not part of the hashed body.
	body, hdr := trace, 0
	if bytes.HasPrefix(body, []byte(headerPrefix)) {
		_, body, _ = bytes.Cut(body, []byte("\n"))
		hdr = 1
	}
	sum := sha256.Sum256(body)
	if got := hex.EncodeToString(sum[:]); !strings.HasPrefix(got, "20f889") || !strings.HasSuffix(got, "e7f9") {
		t.Fatalf("not the #695 trace: sha256 %s", got)
	}
	m := Parse(trace, "t.txt")
	if len(m.Lines) != 8322+hdr {
		t.Errorf("lines = %d, want %d", len(m.Lines), 8322+hdr)
	}
	if len(m.Groups) != 1 || m.Groups[0].Label != "log matching (131-133, t4)" {
		t.Fatalf("groups: %+v", m.Groups)
	}
	for _, l := range m.Groups[0].Lines {
		if !regexp.MustCompile(`\| APPEND 13[123] 4 `).MatchString(m.Lines[l]) {
			t.Errorf("highlighted line %d is not a (131-133, t4) append: %s", l+1, m.Lines[l])
		}
	}
	if len(m.Groups[0].Lines) != 12 {
		t.Errorf("highlighted lines = %d, want 12", len(m.Groups[0].Lines))
	}
	t0 := time.Now()
	render(t, trace)
	t.Logf("render of the 8322-line trace: %v", time.Since(t0))
}

// A trace file written with host.Header keeps the line numbers of the file
// and shows the header.
func TestHeaderLine(t *testing.T) {
	hdr := `# mangosim-trace-header {"guest_sha256":"abcdef0123456789","host":"h","go":"go1.27.3","seed":7,"args":["-x"],"trace_sha256":"0011223344"}` + "\n"
	trace := append([]byte(hdr), fixture(t)...)
	m := Parse(trace, "t.txt")
	if m.Header == nil || m.Header.Seed != 7 || m.Header.GuestSHA256 != "abcdef0123456789" {
		t.Fatalf("header: %+v", m.Header)
	}
	plain := Parse(fixture(t), "t.txt")
	if len(m.Groups) != len(plain.Groups) || m.Groups[0].Lines[0] != plain.Groups[0].Lines[0]+1 {
		t.Errorf("line numbers should shift by the header line: %v vs %v", m.Groups[0].Lines, plain.Groups[0].Lines)
	}
	if !strings.Contains(render(t, trace), `"seed":7`) {
		t.Error("header not in page")
	}
}

// line formats one trace line as the host writes it.
func line(t float64, who, msg string) string {
	ns := int64(t * 1e9)
	return fmt.Sprintf("%d.%09d %-5s | %s", ns/1e9, ns%1e9, who, msg)
}

// missingClasses is a hand-built trace with a violation of every class that
// checker/checker.go reports (TestEveryCheckerClass fails if a class has none).
func missingClasses() []byte {
	h := checker.CmdHash("k0", "0.1")
	ls := []string{
		line(0.4, "n0.0", "LEADER 2"),
		line(0.41, "n1.0", "LEADER 2"), // election safety
		line(1.0, "n3.0", "H inv 1 0 put k0 0.1 n0"),
		line(1.01, "n0.0", "APPEND 5 2 0 "+h),
		line(1.01, "n1.0", "APPEND 5 2 0 "+h),
		line(1.011, "n2.0", "APPEND 5 2 0 abcde"), // log matching on a stored entry (hashes are hex: the checker refuses others)
		line(1.02, "n0.0", "APPLY 5 2 deadbeef"),  // acked write applied as something else
		line(1.03, "n3.0", "H ok 1 5"),
		line(1.04, "n1.0", "APPLY 5 2 deadbeef"),
		line(1.05, "n2.0", "APPLY 5 3 ff"), // state machine safety
		line(1.06, "n0.0", "CHAIN 5 aa"),
		line(1.07, "n1.0", "CHAIN 5 bb"), // state machine chain
		line(1.08, "n3.0", "H inv 4 0 put k1 0.2 n0"),
		line(1.09, "n0.0", "APPEND 7 3 0 "+checker.CmdHash("k1", "0.2")),
		line(1.10, "n3.0", "H ok 4 7"), // acked at index 7, never applied
		line(1.3, "n3.0", "H inv 3 1 get k0 barrier n1"),
		line(1.4, "n3.0", "H ok 3 0 -"), // missing after a completed write: not linearizable
		line(1.5, "n3.0", "H inv 5 0 put k2 0.3 n0"),
		line(1.51, "n0.0", "APPEND 9 2 0 "+checker.CmdHash("k2", "0.3")),
		line(1.52, "n0.0", "APPLY 9 2 "+checker.CmdHash("k2", "0.3")),
		line(1.53, "n3.0", "H ok 5 9"), // acked at index 9, which no final dump holds or covers
		line(1.54, "n2.0", "APPEND 10 2 0 "+checker.CmdHash("k3", "0.4")),
		line(1.55, "n2.0", "APPLY 10 2 "+checker.CmdHash("k3", "0.4")),
		line(1.56, "n1.0", "APPEND 10 4 1 abcd"), // leader completeness: another entry at an applied index, term 4 above the bound 3
		line(19, "n0.0", "DUMP first=4 last=6 commit=6 applied=6 snap=0 term=2 state=Follower"),
		line(19, "n0.0", "LOG 4 2 0 aaaa"),
		line(19, "n0.0", "LOG 5 2 0 aaaa"), // acked write lost in the final log, and a committed entry lost
		line(19, "n0.0", "LOG 6 2 0 cccc"),
		line(19, "n0.0", "FSM {}"),
		line(19, "n1.0", "DUMP first=4 last=6 commit=6 applied=6 snap=0 term=2 state=Leader"),
		line(19, "n1.0", "LOG 4 2 0 bbbb"), // differs from n0 below an agreeing index 6
		line(19, "n1.0", "LOG 5 2 0 deadbeef"),
		line(19, "n1.0", "LOG 6 2 0 cccc"),
		line(19, "n1.0", "FSM {}"),
	}
	return []byte(strings.Join(ls, "\n") + "\n")
}

// One source of truth: the viewer shows every violation checker.Check
// reports, and it shows the classes it once missed.
func TestEveryCheckerClass(t *testing.T) {
	trace := missingClasses()
	want := checker.Check(trace, 3).Violations
	m := Parse(trace, "t.txt")
	// The classes come from the checker's source, never from a list here.
	classes := map[string]bool{}
	for _, f := range checkerFormats(t) {
		classes[checker.Class(sample(f))] = true
	}
	if len(classes) < 8 {
		t.Fatalf("parsed only %d checker classes: %v", len(classes), classes)
	}
	if len(m.Hits) != len(want) {
		t.Fatalf("viewer shows %d hits, checker.Check reports %d:\n%+v\n%q", len(m.Hits), len(want), m.Hits, checker.Texts(want))
	}
	for i, h := range m.Hits {
		if h.Msg != want[i].Text() {
			t.Errorf("hit %d = %q, want %q", i, h.Msg, want[i].Text())
		}
		delete(classes, checker.Class(h.Msg))
	}
	for c := range classes {
		t.Errorf("test trace has no violation of class %q", c)
	}
	for _, class := range []string{
		"acked write lost: k0=0.1 acknowledged at index 5, but", "acked write lost: k0=0.1 at index 5, final log of n0",
		"log matching: n0 and n1 agree at index 6",
	} {
		found := false
		for _, h := range m.Hits {
			found = found || strings.Contains(h.Msg, class)
		}
		if !found {
			t.Errorf("no hit of class %q", class)
		}
	}
	for _, h := range m.Hits {
		localized := len(h.Lines) > 0
		if strings.HasPrefix(h.Msg, "linearizability") {
			if localized {
				t.Errorf("linearizability cannot be localized: %+v", h)
			}
			continue
		}
		if !localized {
			t.Errorf("not localized: %q", h.Msg)
		}
		for _, l := range h.Lines {
			if l < 0 || l >= len(m.Lines) {
				t.Errorf("bad line %d for %q", l, h.Msg)
			}
		}
	}
	// A localized hit points at the lines it is about.
	for _, h := range m.Hits {
		if strings.HasPrefix(h.Msg, "committed entry lost") {
			var got []string
			for _, l := range h.Lines {
				got = append(got, strings.Fields(m.Lines[l])[3]+" "+strings.Fields(m.Lines[l])[4])
			}
			if len(got) == 0 || !strings.Contains(strings.Join(got, ","), "LOG 5") {
				t.Errorf("committed entry lost lines: %v", got)
			}
		}
	}
	// "Never applied" points at the ACK and at what sits at its index instead.
	for _, h := range m.Hits {
		if strings.HasPrefix(h.Msg, "acked write never applied") {
			var got []string
			for _, l := range h.Lines {
				got = append(got, strings.Fields(m.Lines[l])[3]+" "+strings.Fields(m.Lines[l])[4])
			}
			if g := strings.Join(got, ","); g != "APPEND 7,H ok" {
				t.Errorf("never applied lines = %q, want the APPEND at index 7 and the H ok", g)
			}
		}
	}
	// Unlocalized violations still get a chip, flagged as such.
	var nl int
	for _, g := range m.Groups {
		if len(g.Lines) == 0 {
			nl++
			if !strings.Contains(g.Label, "not localized") {
				t.Errorf("label %q", g.Label)
			}
		}
	}
	if nl != 1 {
		t.Errorf("unlocalized groups = %d, want 1 (linearizability)", nl)
	}
	// The page lists them all too.
	page := render(t, trace)
	for _, w := range []string{`"checks":`, "linearizability (porcupine)", "log matching on final log dumps", "committed entry lost", "acked write never applied"} {
		if !strings.Contains(page, w) {
			t.Errorf("page lacks %q", w)
		}
	}
}

// A trace with no violations still says what was and was not checked.
func TestChecksAlwaysStated(t *testing.T) {
	m := Parse(nil, "empty")
	if m.Checks.Verified || len(m.Checks.Ran) == 0 {
		t.Errorf("empty trace must not read as verified: %+v", m.Checks)
	}
	kv := []byte("0.000000000 n0.0  spawn\n1.000000000 sim   stop\n")
	if m := Parse(kv, "kv"); m.Checks.Verified || len(m.Hits) != 0 {
		t.Errorf("a trace without raft events must read as not checked: %+v", m.Checks)
	}
	clean := []byte(strings.Join([]string{
		line(0.4, "n0.0", "LEADER 2"), line(0.5, "n0.0", "APPEND 5 2 0 aa"), line(0.6, "n3.0", "H inv 1 0 get k0 log n0"), line(0.7, "n3.0", "H ok 1 0 -"),
	}, "\n") + "\n")
	m = Parse(clean, "clean")
	if len(m.Hits) != 0 || !m.Checks.Verified || m.Checks.Servers != 3 || len(m.Checks.Ran) != len(ranChecks()) || len(m.Checks.Warnings) == 0 {
		t.Errorf("clean trace: %+v", m.Checks)
	}
}

// Neither the title nor the trace text can be mistaken for a placeholder.
func TestPlaceholderCollision(t *testing.T) {
	title := "/*MANGOSIM_DATA*/null {{TITLE}}"
	trace := []byte("0.000000000 n0.0  | APPEND 1 1 0 {{TITLE}} /*MANGOSIM_DATA*/null\n")
	page := render2(t, trace, title)
	if strings.Count(page, "const M = {") != 1 || strings.Contains(page, "const M = /*MANGOSIM_DATA*/null") {
		t.Error("data slot not filled exactly once")
	}
	if !strings.Contains(page, "<title>mangosim trace: /*MANGOSIM_DATA*/null {{TITLE}}</title>") {
		t.Error("title not rendered verbatim")
	}
}

func render2(t *testing.T, trace []byte, title string) string {
	t.Helper()
	var buf bytes.Buffer
	if err := Render(&buf, trace, title, Recorded{}); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// checkerFormats returns the format string of every viol(...) or x.viol(...) call in the
// checker package's sources: the violation formats of the raft checks. They
// are read from the source, so a new class cannot be forgotten here. viol
// takes the evidence refs first (viol(refs, "format", ...)), so the format is
// the first string literal among its arguments, not Args[0]; and every
// non-test file is read, so a check moved to another file is still found.
func checkerFormats(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("../checker/*.go")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			// viol is called bare (viol(...)) or as a method (p.viol(...)).
			switch fn := c.Fun.(type) {
			case *ast.Ident:
				if fn.Name != "viol" {
					return true
				}
			case *ast.SelectorExpr:
				if fn.Sel.Name != "viol" {
					return true
				}
			default:
				return true
			}
			for _, arg := range c.Args {
				lit, ok := arg.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				s, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.HasPrefix(s, "%") { // viol(nil, "%s", v) forwards the store rules
					out = append(out, s)
				}
				break
			}
			return true
		})
	}
	return out
}

// sample fills a violation format with numbers and words.
func sample(format string) string {
	return strings.NewReplacer("%d", "1", "%s", "x").Replace(format)
}

// A new violation format in the checker must get a viewer localizer and a
// "checks run" entry, or this fails.
func TestEveryViolationFormatLocalized(t *testing.T) {
	formats := checkerFormats(t)
	if len(formats) < 10 {
		t.Fatalf("parsed only %d violation formats from checker.go", len(formats))
	}
	ran := ranChecks()
	for _, f := range formats {
		msg := sample(f)
		r, _ := match(msg)
		if r == nil {
			t.Errorf("no viewer rule for %q", f)
			continue
		}
		if r.class != checker.Class(msg) {
			t.Errorf("%q: rule class %q, checker class %q", f, r.class, checker.Class(msg))
		}
		if r.find == nil && r.class != "linearizability" {
			t.Errorf("%q: no localization (only linearizability may lack one)", f)
		}
		listed := false
		for _, x := range rules {
			if x.class == r.class && x.ran != "" {
				for _, y := range ran {
					listed = listed || y == x.ran
				}
			}
		}
		if !listed {
			t.Errorf("class %q is not in the checks run", r.class)
		}
	}
}
