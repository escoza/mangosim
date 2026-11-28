package viewer

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// The browser half of the run report's two renderers: report.js filling the
// shell in headless Chromium must give the same <main> as RenderReport, and
// on a document it cannot show it must keep main hidden and say why. The
// test needs a Chromium, named by MANGOSIM_CHROMIUM; without one it skips,
// and it runs with the scheduled end-to-end tests.

// chromium returns the browser to run, or skips the test.
func chromium(t *testing.T) string {
	t.Helper()
	p := os.Getenv("MANGOSIM_CHROMIUM")
	if p == "" {
		t.Skip("MANGOSIM_CHROMIUM is not set: no headless Chromium on this box, so report.js (the shell renderer) is not run; set it to a chromium binary to compare the two renderers")
	}
	return p
}

// dumpDOM loads url in headless Chromium and returns the DOM after scripts ran.
func dumpDOM(t *testing.T, browser, url string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, browser, "--headless", "--no-sandbox", "--disable-gpu",
		"--virtual-time-budget=5000", "--dump-dom", url).Output()
	if err != nil {
		t.Fatalf("%s %s: %v", browser, url, err)
	}
	return string(out)
}

var (
	mainRE   = regexp.MustCompile(`(?s)<main[^>]*>.*</main>`)
	statusRE = regexp.MustCompile(`(?s)<p id="status">(.*?)</p>`)
	gapRE    = regexp.MustCompile(`>\s+<`)
)

// mainOf is the page's <main>, with the white space between tags dropped
// (the shell's rows come from <template>s, so only that may differ).
func mainOf(page string) string {
	return gapRE.ReplaceAllString(mainRE.FindString(page), "><")
}

// docJSON encodes r as run.json, with nil lists as [] (DecodeReport refuses null).
func docJSON(t *testing.T, r *Report) []byte {
	t.Helper()
	c := *r
	v := reflect.ValueOf(&c).Elem()
	for i := 0; i < v.NumField(); i++ {
		if f := v.Field(i); f.Kind() == reflect.Slice && f.IsNil() {
			f.Set(reflect.MakeSlice(f.Type(), 0, 0))
		}
	}
	b, err := json.MarshalIndent(&c, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// bundleFiles is a bundle directory's contents: the two pages, the assets,
// run.json and the files beside it. index.html is there only when the server
// side takes the document (DecodeReport, then RenderReport); refused is why
// it is not, nil when it is.
func bundleFiles(t *testing.T, doc []byte, trace string) (files map[string][]byte, refused error) {
	t.Helper()
	var shell bytes.Buffer
	if err := RenderReportShell(&shell, ReportFormat); err != nil {
		t.Fatal(err)
	}
	files = map[string][]byte{"client.html": shell.Bytes(), "run.json": doc, "trace.txt": []byte(trace), "test.wasm": []byte("\x00asm\x01\x00\x00\x00")}
	r, refused := DecodeReport(bytes.NewReader(doc))
	if refused == nil {
		var page bytes.Buffer
		if refused = RenderReport(&page, r, []byte(trace)); refused == nil {
			files["index.html"] = page.Bytes()
		}
	}
	for _, a := range reportAssets {
		b, err := ReportAsset(a)
		if err != nil {
			t.Fatal(err)
		}
		files[a] = b
	}
	return files, refused
}

// serve serves files over HTTP and records every path asked for.
func serve(t *testing.T, files map[string][]byte) (*httptest.Server, func() []string) {
	var mu sync.Mutex
	var asked []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "favicon.ico" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		asked = append(asked, name)
		mu.Unlock()
		b, ok := files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(s.Close)
	return s, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), asked...) }
}

// rendererRow is one document of the agreement test.
type rendererRow struct {
	name  string
	doc   []byte
	trace string
	bad   string // "" = both renderers show it; else the shell's status says this and the server refuses it
}

// noteRow is one document of the bundle-files sentence: its agreement row and
// the text that follows the sentence.
type noteRow struct {
	rendererRow
	also string // the sentence's text after its links; "" = it ends with its links
}

// noteSentence is the text of the page's bundle-files sentence through its
// last link.
const noteSentence = "Bundle files: run.json, test.wasm, trace.txt."

// noteText is the text of the page's bundle-files paragraph, tags dropped.
func noteText(page string) string {
	from := strings.Index(page, "<p>Bundle files: ")
	if from < 0 {
		return ""
	}
	s := page[from:]
	return tagRE.ReplaceAllString(s[:strings.Index(s, "</p>")], "")
}

// servable is r with the fields DecodeReport's value rules hold to one shape
// (checkTool, checkHashes) set to values those rules take, so a row built
// from a Report reaches both renderers: no hostile or awkward text can sit in
// them in a document the server renders. A release report keeps an install
// version, so it still renders the install line, with module_version the
// release it follows from (InstallVersion); otherwise module_version keeps
// its text, which is no release, so its install_version stays empty.
func servable(r *Report) *Report {
	c := *r
	c.Tool.OS, c.Tool.Arch, c.Tool.Host, c.Tool.Go = "linux", "amd64", "host-7", "go1.25.0"
	if c.Tool.InstallVersion != "" {
		c.Tool.ModuleVersion, c.Tool.InstallVersion = "v0.1.0", "v0.1.0"
	}
	hex := strings.Repeat("0123456789abcdef", 4)
	c.Hashes = ReportHashes{Guest: hex, Mount: hex, Trace: hex}
	return &c
}

// rendererRows are the agreement test's documents. TestReportRendererRows
// runs them through the server side without a browser.
func rendererRows(t *testing.T) []rendererRow {
	t.Helper()
	fixture, fixtureTrace := fixtureReport(t, "testdata/report/v1")
	clean := *fixture
	clean.Dirty = false
	long := strings.Repeat("0.000000001 n0 | APPEND key=a value=1\n", maxInlineTrace/38+1000)
	awkward := plainReport("a\r\nb\rc\x00d \n")
	awkward.Reason = "cr lf\r\nlone cr\rnul\x00 trailing space \t<b>&amp;</b> é 世"
	leading := plainReport("\nx\n")
	leading.Reason = "\nleading newline"
	sep := plainReport("a b\n")
	sep.Reason = "a b c"
	rawMark := plainReport("a b c\n")
	rawMark.Reason = "MARK"
	midRune := plainReport("é\n") // bytes c3 a9 0a, shown as the first byte and the last
	midRune.Trace = ReportTrace{Bytes: 3, Lines: 1, HeadBytes: 1, TailBytes: 1}
	// The analysis section (RR3): the fixture with a hostile and awkward
	// analysis (bundleFiles writes index.html only for a document the reader
	// takes, so the row starts from the fixture), and the fixture with its key
	// removed, so the shell drops the section as the server page never had it.
	analysis := *fixture
	analysis.Analysis = "cr lf\r\nlone cr\rnul\x00 trailing space \t" + hostileText + " é 世\nsecond line\n"
	noAnalysis := editFixture(t, jpath{"analysis"}, func(m map[string]any, k string) { delete(m, k) })
	type row = rendererRow
	rows := []row{
		{"fixture", fixtureBytes(t), fixtureTrace, ""},
		{"clean tree", docJSON(t, &clean), fixtureTrace, ""},
		{"analysis hostile", docJSON(t, &analysis), fixtureTrace, ""},
		{"no analysis", noAnalysis, fixtureTrace, ""},
		{"hostile", docJSON(t, servable(hostileReport(t, true, false, "x\n"))), "x\n", ""},
		{"release", docJSON(t, servable(hostileReport(t, false, true, "x\n"))), "x\n", ""},
		{"awkward text", docJSON(t, servable(awkward)), "a\r\nb\rc\x00d \n", ""},
		{"cut trace", docJSON(t, servable(plainReport(long))), long, ""},
		{"leading newline", docJSON(t, servable(leading)), "\nx\n", ""},
		{"u2028 escaped", docJSON(t, servable(sep)), "a b\n", ""},
		{"u2028 raw in run.json", bytes.Replace(docJSON(t, servable(rawMark)), []byte("MARK"), []byte("a b c"), 1), "a b c\n", ""},
		{"invalid utf8 in trace.txt", docJSON(t, servable(plainReport("a\xe4\xb8b\xff\x80\x80\n"))), "a\xe4\xb8b\xff\x80\x80\n", ""},
		{"stored cut inside a rune", docJSON(t, servable(midRune)), "é\n", ""},
		{"another format", bytes.Replace(fixtureBytes(t), []byte(ReportFormat), []byte("mangosim-report/0"), 1), fixtureTrace, "has format"},
	}
	for _, n := range noteRows(t) {
		rows = append(rows, n.rendererRow)
	}
	for _, c := range cutGuardRows() {
		if c.fileLen > 2*maxInlineTrace || c.c.HeadBytes < 0 || c.c.TailBytes < 0 || c.c.Bytes < 0 || c.fileLen < 0 {
			continue
		}
		r := plainReport("")
		r.Trace = c.c
		bad := ""
		if !c.ok {
			bad = "cut does not fit"
		}
		rows = append(rows, row{"cut guard " + c.name, docJSON(t, servable(r)), strings.Repeat("t", int(c.fileLen)), bad})
	}
	return rows
}

// noteRows are the rows of the bundle-files sentence: it links three files
// and then names, as text and in the document's order, every listed file that
// is not one of them, and nothing when there is none. The comparison is
// exact, so a prefix, an extension or another case of a linked name is still
// named, and a listed run.json is not (it is linked). zoneinfo is the one
// file a bundle holds that the sentence does not link (cmd/mangosim's
// bundleFiles).
func noteRows(t *testing.T) []noteRow {
	t.Helper()
	fixture, trace := fixtureReport(t, "testdata/report/v1")
	zone := ReportFile{Name: "zoneinfo", SHA256: strings.Repeat("ab", 32), Size: 4096}
	var rows []noteRow
	for _, c := range []struct {
		name string
		file ReportFile // the one file added to the fixture's list; Name "" = none
		last bool       // listed after the linked files, where a bundle's zoneinfo is
		also string     // the sentence's text after its links
	}{
		{"no unlinked file", ReportFile{}, false, ""},
		{"zoneinfo bundle", zone, true, " This bundle also holds: zoneinfo."},
		{"zoneinfo listed first", zone, false, " This bundle also holds: zoneinfo."},
		{"run.json listed", ReportFile{Name: "run.json"}, true, ""},
		{"prefix of a linked name", ReportFile{Name: "trace.tx"}, true, " This bundle also holds: trace.tx."},
		{"extension of a linked name", ReportFile{Name: "trace.txt.x"}, true, " This bundle also holds: trace.txt.x."},
		{"another case of a linked name", ReportFile{Name: "TRACE.TXT"}, true, " This bundle also holds: TRACE.TXT."},
	} {
		r := *fixture
		if c.file.Name != "" {
			if c.last {
				r.Files = append(append([]ReportFile{}, fixture.Files...), c.file)
			} else {
				r.Files = append([]ReportFile{c.file}, fixture.Files...)
			}
		}
		rows = append(rows, noteRow{rendererRow{c.name, docJSON(t, &r), trace, ""}, c.also})
	}
	return rows
}

// The server side of every agreement row, with no browser, so the default
// go test runs it: a row the shell should show gets an index.html, and a row
// the shell refuses is refused by DecodeReport or RenderReport too. Without
// it, a value rule that refuses the rows' documents is seen only on a box
// with a Chromium.
func TestReportRendererRows(t *testing.T) {
	rows := rendererRows(t)
	if len(rows) < 20 {
		t.Fatalf("only %d agreement rows", len(rows))
	}
	for _, c := range rows {
		files, refused := bundleFiles(t, c.doc, c.trace)
		_, page := files["index.html"]
		switch {
		case c.bad == "" && (refused != nil || !page):
			t.Errorf("%s: the server side refused a row the shell should show: %v", c.name, refused)
		case c.bad != "" && (refused == nil || page):
			t.Errorf("%s: the server side renders a row the shell refuses (%q)", c.name, c.bad)
		}
	}
	// A note row's page has the sentence's text, as text: nothing follows the
	// links when no listed file is unlinked, and the page still references
	// only the files the template does.
	for _, c := range noteRows(t) {
		files, refused := bundleFiles(t, c.doc, c.trace)
		if refused != nil {
			t.Errorf("%s: the server side refused it: %v", c.name, refused)
			continue
		}
		page := string(files["index.html"])
		if got, want := noteText(page), noteSentence+c.also; got != want {
			t.Errorf("%s: the bundle-files sentence reads %q, want %q", c.name, got, want)
		}
		if bad := checkLinks(page, without(ReportLinks, "index.html", "report.js")); bad != nil {
			t.Errorf("%s: %v", c.name, bad)
		}
	}
}

func TestReportRenderersAgree(t *testing.T) {
	browser := chromium(t)
	rows := rendererRows(t)
	also := map[string]string{} // a note row's name: the text after its sentence
	for _, n := range noteRows(t) {
		also[n.name] = n.also
	}
	for _, c := range rows {
		t.Run(c.name, func(t *testing.T) {
			files, refused := bundleFiles(t, c.doc, c.trace)
			s, asked := serve(t, files)
			shell := dumpDOM(t, browser, s.URL+"/client.html")
			if c.bad != "" {
				st := statusRE.FindStringSubmatch(shell)
				if st == nil || !strings.Contains(st[1], c.bad) || !strings.Contains(mainRE.FindString(shell), "<main hidden") {
					t.Errorf("shell shows a document it cannot read: want main hidden and status %q, got %q", c.bad, shell)
				}
				if refused == nil {
					t.Errorf("the server renderer shows a document the shell refuses (%q)", c.bad)
				}
				return
			}
			if refused != nil {
				t.Fatalf("the server renderer refused a row the shell should show: %v", refused)
			}
			server := dumpDOM(t, browser, s.URL+"/index.html")
			if want, ok := also[c.name]; ok && noteText(shell) != noteSentence+want {
				t.Errorf("the shell's bundle-files sentence reads %q, want %q", noteText(shell), noteSentence+want)
			}
			if got, want := mainOf(shell), mainOf(server); got != want || want == "" {
				t.Errorf("renderers disagree:\nshell:  %s\nserver: %s", got, want)
			}
			for _, n := range asked() {
				if !contains(ReportLinks, n) {
					t.Errorf("a page asked for %q, not a bundle file", n)
				}
			}
		})
	}
	t.Run("file url", func(t *testing.T) {
		dir := t.TempDir()
		_, fixtureTrace := fixtureReport(t, "testdata/report/v1")
		files, refused := bundleFiles(t, fixtureBytes(t), fixtureTrace)
		if refused != nil {
			t.Fatal(refused)
		}
		for n, b := range files {
			if err := os.WriteFile(filepath.Join(dir, n), b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		page := dumpDOM(t, browser, "file://"+filepath.Join(dir, "client.html"))
		if st := statusRE.FindStringSubmatch(page); st == nil || !strings.Contains(st[1], "could not load run.json") || !strings.Contains(st[1], "a page opened from disk") {
			t.Errorf("a shell opened from disk does not say it could not load run.json and to serve it: %q", page)
		}
		if !strings.Contains(mainRE.FindString(page), "<main hidden") {
			t.Errorf("a shell opened from disk shows its main: %q", page)
		}
	})
}
