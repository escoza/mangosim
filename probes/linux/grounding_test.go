package linux

// TestGroundingComplete is the completeness gate for docs/grounding.md:
// every fault-model row is accounted for, every claim of "measured" has a fixture
// that validates and a test, every fixture has a row. The checker (checkDoc)
// fails closed: an unknown row, status or verdict, an empty cell, an unlinked
// fixture or a dangling link is a problem, and checkDoc is itself tested
// against broken documents (TestGroundingCheckerRejects).

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"go.escoza.com/mangosim/probes/linux/probe"
)

// groundingRows is the closed allowlist of inventory row ids (plan section 3).
// Adding a model or option to the sim's fault surface means adding its row
// here and in the doc in the same change.
var groundingRows = []string{
	"D1", "D2", "D3", "D4", "D5", "D6", "D7", "D8", "D9", "D10", "D11", "D12", "D13", "D14", "D15", "D16",
	"D17", "D18", "D19", "D20", "D21", "D22",
	"L1",
	"N1", "N2", "N3", "N4", "N5", "N6", "N7", "N8", "N9",
	"C1", "P1", "P2", "P3",
}

var (
	verdicts = map[string]bool{"matches": true, "stricter": true, "kinder": true}
	statuses = map[string]bool{"M": true, "C": true, "A": true, "C+A": true, "pending": true}

	rowIDRe  = regexp.MustCompile(`^[A-Z]+[0-9]+$`)
	linkRe   = regexp.MustCompile(`\]\(([^)]*)\)`)
	goPathRe = regexp.MustCompile("`([^`\\s]*\\.go)(:[0-9]+)?`")
)

type row struct {
	id, model, verdict, status, evidence string
}

// parseDoc extracts the inventory table rows: lines whose first cell is a row id.
func parseDoc(doc string) ([]row, []string) {
	var rows []row
	var problems []string
	for n, line := range strings.Split(doc, "\n") {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "| \t"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		if len(cells) == 0 || !rowIDRe.MatchString(cells[0]) {
			continue
		}
		if len(cells) != 6 {
			problems = append(problems, fmt.Sprintf("line %d: row %s has %d cells, want 6", n+1, cells[0], len(cells)))
			continue
		}
		rows = append(rows, row{cells[0], cells[1], cells[2], cells[3], cells[4]})
	}
	return rows, problems
}

// goTests returns the names of the Test functions declared in dir/*_test.go.
func goTests(dir string) (map[string]bool, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	fset := token.NewFileSet()
	for _, f := range files {
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			return nil, err
		}
		for _, d := range af.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && strings.HasPrefix(fd.Name.Name, "Test") {
				out[fd.Name.Name] = true
			}
		}
	}
	return out, nil
}

// isModuleFile reports whether p, a code path a row cites, is the
// module-root-relative slash path of a regular file under modRoot. The
// checkout directory's name never appears in it, and every other shape
// fails: a bare file name that is not at the module root, a path with the
// old checkout prefix (the module holds no such directory), an absolute
// path, one that climbs out with "..", one that is not clean ("./x",
// "a/../x"), and a file that is gone or a directory.
func isModuleFile(modRoot, p string) bool {
	if !filepath.IsLocal(filepath.FromSlash(p)) || path.Clean(p) != p {
		return false
	}
	fi, err := os.Stat(filepath.Join(modRoot, filepath.FromSlash(p)))
	return err == nil && fi.Mode().IsRegular()
}

// checkDoc returns every problem it finds in the grounding doc at docPath,
// given the closed row list, and the probes/linux directory holding testdata/
// and the test files; the module root is the directory two levels above
// linuxDir. An empty result means the doc is complete.
func checkDoc(docPath string, want []string, linuxDir string) []string {
	raw, err := os.ReadFile(docPath)
	if err != nil {
		return []string{err.Error()}
	}
	modRoot := filepath.Dir(filepath.Dir(linuxDir))
	doc := string(raw)
	rows, problems := parseDoc(doc)
	bad := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }

	// Row set: exactly the allowlist, each once.
	wantSet := map[string]bool{}
	for _, w := range want {
		wantSet[w] = true
	}
	seen := map[string]bool{}
	for _, r := range rows {
		if !wantSet[r.id] {
			bad("row %s is not in the inventory allowlist", r.id)
		}
		if seen[r.id] {
			bad("row %s appears twice", r.id)
		}
		seen[r.id] = true
	}
	for _, w := range want {
		if !seen[w] {
			bad("row %s is missing", w)
		}
	}

	tests, err := goTests(linuxDir)
	if err != nil {
		bad("scan tests: %v", err)
	}
	linked := map[string]string{} // fixture file (base name) -> row id that links it
	for _, r := range rows {
		first, _, _ := strings.Cut(r.verdict, " ")
		first = strings.TrimRight(first, ";,:")
		if !verdicts[first] {
			bad("row %s: sim-vs-Linux verdict %q must start with matches, stricter or kinder", r.id, r.verdict)
		}
		if !statuses[r.status] {
			bad("row %s: grounding status %q not one of M, C, A, C+A, pending", r.id, r.status)
		}
		if strings.TrimSpace(r.model) == "" || strings.TrimSpace(r.evidence) == "" {
			bad("row %s: empty model or evidence cell", r.id)
		}
		for _, m := range goPathRe.FindAllStringSubmatch(r.model+" "+r.evidence, -1) {
			if !isModuleFile(modRoot, m[1]) {
				bad("row %s: code path %q is not the module-root-relative path of a file in the module", r.id, m[1])
			}
		}
		links := linkRe.FindAllStringSubmatch(r.evidence, -1)
		switch r.status {
		case "pending":
			reason, ok := strings.CutPrefix(r.evidence, "pending:")
			if !ok || len(strings.Fields(reason)) < 3 {
				bad("row %s: pending needs 'pending: <reason>' with a reason", r.id)
			}
			if len(links) > 0 {
				bad("row %s: pending row links a fixture; mark it M", r.id)
			}
		case "M":
			if len(links) == 0 {
				bad("row %s: M row has no fixture link", r.id)
			}
			if !tests["TestGrounding_"+r.id] {
				bad("row %s: M row has no test TestGrounding_%s in %s", r.id, r.id, linuxDir)
			}
		default:
			if len(links) > 0 {
				bad("row %s: status %s links a fixture; a measured row is M", r.id, r.status)
			}
		}
		for _, l := range links {
			target := filepath.Join(filepath.Dir(docPath), l[1])
			if filepath.Clean(filepath.Dir(target)) != filepath.Join(linuxDir, "testdata") || filepath.Ext(target) != ".json" {
				bad("row %s: fixture link %q is not under probes/linux/testdata/*.json", r.id, l[1])
				continue
			}
			fx, err := loadFixture(target)
			if err != nil {
				bad("row %s: fixture %s: %v", r.id, l[1], err)
				continue
			}
			if !containsID(fx.Row, r.id) {
				bad("row %s: fixture %s names rows %q, not this one", r.id, l[1], fx.Row)
			}
			linked[filepath.Base(target)] = r.id
		}
	}

	// Every fixture on disk has a row linking it.
	// Directories are per-kernel re-runs of these fixtures (kernels_test.go checks them).
	files, _ := filepath.Glob(filepath.Join(linuxDir, "testdata", "*"))
	for _, f := range files {
		if fi, err := os.Stat(f); err == nil && fi.IsDir() {
			continue
		}
		if b := filepath.Base(f); b == "kernel-sets.txt" || b == "profile-sets.txt" { // kernels_test.go's, computed from the directories; disk TestProfileSets', from the sim
			continue
		}
		if _, ok := linked[filepath.Base(f)]; !ok {
			bad("fixture %s is not linked from any M row", filepath.Base(f))
		}
	}
	sort.Strings(problems)
	return problems
}

func containsID(rowField, id string) bool {
	for _, p := range strings.Split(rowField, ",") {
		if strings.TrimSpace(p) == id {
			return true
		}
	}
	return false
}

func loadFixture(path string) (probe.Fixture, error) {
	var fx probe.Fixture
	b, err := os.ReadFile(path)
	if err != nil {
		return fx, err
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&fx); err != nil {
		return fx, err
	}
	return fx, fx.Validate()
}

func TestGroundingComplete(t *testing.T) {
	for _, p := range checkDoc(filepath.Join("..", "..", "docs", "grounding.md"), groundingRows, filepath.Join("..", "..", "probes", "linux")) {
		t.Error(p)
	}
}

// TestGroundingCheckerRejects feeds checkDoc broken documents, so the gate
// cannot pass vacuously: each mutation of a good document must be reported.
func TestGroundingCheckerRejects(t *testing.T) {
	need, err := probe.RequiredEnv("ext4")
	must(t, err)
	envJSON := map[string]string{}
	for _, k := range need {
		envJSON[k] = "v"
	}
	envB, err := json.Marshal(envJSON)
	must(t, err)
	fixtureJSON := `{"row":"D1","fs":"ext4","kernel":"6.1","mkfs":"m","mount":"rw","tool":"t","date":"2026-11-04","env":` + string(envB) + `,` +
		`"obs":[{"id":"d2","kv":{"a":"b"}},{"id":"d2","status":"OK"}]}`
	good := map[string]string{
		"D1": "| D1 | model `disk/disk.go` | stricter; detail | M | [x](../probes/linux/testdata/x.json) | claim |",
		"D2": "| D2 | model | matches | C | cited C1 | claim |",
		"D3": "| D3 | model | kinder | pending | pending: needs a probe not yet written | claim |",
	}
	order := []string{"D1", "D2", "D3"}
	build := func(edit func(rows map[string]string) map[string]string, fixture string, withTest bool) []string {
		// The module is the directory "mod" of a checkout, so a path that
		// climbs out of the module and back in ("../mod/disk/disk.go")
		// names a file that exists and only the local-path rule rejects
		// it, and the checkout-relative spelling ("mod/disk/disk.go") is
		// the old form the rule replaced.
		dir := filepath.Join(t.TempDir(), "mod")
		linuxDir := filepath.Join(dir, "probes", "linux")
		must(t, os.MkdirAll(filepath.Join(linuxDir, "testdata"), 0o755))
		must(t, os.MkdirAll(filepath.Join(dir, "docs"), 0o755))
		must(t, os.MkdirAll(filepath.Join(dir, "disk"), 0o755))
		must(t, os.WriteFile(filepath.Join(dir, "disk", "disk.go"), []byte("package disk\n"), 0o644))
		must(t, os.MkdirAll(filepath.Join(dir, "disk", "gone.go"), 0o755)) // a directory, not a file
		rows := map[string]string{}
		for k, v := range good {
			rows[k] = v
		}
		if edit != nil {
			rows = edit(rows)
		}
		var b strings.Builder
		b.WriteString("| ID | Model | Sim | Status | Evidence | Claim |\n|---|---|---|---|---|---|\n")
		for _, id := range order {
			if r, ok := rows[id]; ok {
				b.WriteString(r + "\n")
			}
		}
		for id, r := range rows { // extra rows outside `order`
			if id != "D1" && id != "D2" && id != "D3" {
				b.WriteString(r + "\n")
			}
		}
		must(t, os.WriteFile(filepath.Join(dir, "docs", "grounding.md"), []byte(b.String()), 0o644))
		if fixture != "" {
			must(t, os.WriteFile(filepath.Join(linuxDir, "testdata", "x.json"), []byte(fixture), 0o644))
		}
		src := "package linux\nimport \"testing\"\n"
		if withTest {
			src += "func TestGrounding_D1(t *testing.T) {}\n"
		}
		must(t, os.WriteFile(filepath.Join(linuxDir, "g_test.go"), []byte(src), 0o644))
		return checkDoc(filepath.Join(dir, "docs", "grounding.md"), order, linuxDir)
	}

	if ps := build(nil, fixtureJSON, true); len(ps) != 0 {
		t.Fatalf("good doc rejected: %v", ps)
	}
	cases := []struct {
		name    string
		edit    func(map[string]string) map[string]string
		fixture string
		test    bool
		want    string
	}{
		{"missing row", func(r map[string]string) map[string]string { delete(r, "D2"); return r }, fixtureJSON, true, "row D2 is missing"},
		{"unknown row", func(r map[string]string) map[string]string {
			r["D9"] = "| D9 | m | matches | C | c | c |"
			return r
		}, fixtureJSON, true, "row D9 is not in the inventory allowlist"},
		{"bad verdict", func(r map[string]string) map[string]string {
			r["D2"] = "| D2 | model | similar | C | cited | claim |"
			return r
		}, fixtureJSON, true, "verdict"},
		{"bad status", func(r map[string]string) map[string]string {
			r["D2"] = "| D2 | model | matches | maybe | cited | claim |"
			return r
		}, fixtureJSON, true, "grounding status"},
		{"empty evidence", func(r map[string]string) map[string]string {
			r["D2"] = "| D2 | model | matches | C |  | claim |"
			return r
		}, fixtureJSON, true, "empty model or evidence"},
		{"pending without reason", func(r map[string]string) map[string]string {
			r["D3"] = "| D3 | model | kinder | pending | pending: | claim |"
			return r
		}, fixtureJSON, true, "pending needs"},
		{"M without link", func(r map[string]string) map[string]string {
			r["D1"] = "| D1 | model | stricter | M | none | claim |"
			return r
		}, fixtureJSON, true, "M row has no fixture link"},
		{"M without test", nil, fixtureJSON, false, "no test TestGrounding_D1"},
		{"dangling link", nil, "", true, "no such file"},
		{"invalid fixture", nil, strings.Replace(fixtureJSON, `{"id":"d2","status":"OK"}`, `{"id":"d2","status":"FAIL"}`, 1), true, "reported FAIL"},
		{"fixture without settings", nil, strings.Replace(fixtureJSON, `"env":`+string(envB)+`,`, "", 1), true, "not recorded"},
		{"fixture for another row", nil, strings.Replace(fixtureJSON, `"row":"D1"`, `"row":"D2"`, 1), true, "names rows"},
		{"unlinked fixture", func(r map[string]string) map[string]string {
			r["D1"] = "| D1 | model | stricter | C | cited | claim |"
			return r
		}, fixtureJSON, true, "not linked from any M row"},
		{"bare go path", func(r map[string]string) map[string]string {
			r["D2"] = "| D2 | model `disk.go` | matches | C | cited | claim |"
			return r
		}, fixtureJSON, true, "not the module-root-relative path"},
		{"bare go path in evidence", func(r map[string]string) map[string]string {
			r["D2"] = "| D2 | model | matches | C | cited at `disk.go:12` | claim |"
			return r
		}, fixtureJSON, true, "not the module-root-relative path"},
		{"old checkout prefix", func(r map[string]string) map[string]string {
			r["D2"] = "| D2 | model `mod/disk/disk.go` | matches | C | cited | claim |"
			return r
		}, fixtureJSON, true, "not the module-root-relative path"},
		{"old checkout prefix in evidence", func(r map[string]string) map[string]string {
			r["D2"] = "| D2 | model | matches | C | cited at `mod/disk/disk.go:12` | claim |"
			return r
		}, fixtureJSON, true, "not the module-root-relative path"},
		{"absolute path", func(r map[string]string) map[string]string {
			r["D2"] = "| D2 | model `/disk/disk.go` | matches | C | cited | claim |"
			return r
		}, fixtureJSON, true, "not the module-root-relative path"},
		{"climbs out", func(r map[string]string) map[string]string {
			r["D2"] = "| D2 | model `../mod/disk/disk.go` | matches | C | cited | claim |"
			return r
		}, fixtureJSON, true, "not the module-root-relative path"},
		{"unclean path", func(r map[string]string) map[string]string {
			r["D2"] = "| D2 | model `disk/../disk/disk.go` | matches | C | cited | claim |"
			return r
		}, fixtureJSON, true, "not the module-root-relative path"},
		{"dot-slash path", func(r map[string]string) map[string]string {
			r["D2"] = "| D2 | model `./disk/disk.go` | matches | C | cited | claim |"
			return r
		}, fixtureJSON, true, "not the module-root-relative path"},
		{"backslash path", func(r map[string]string) map[string]string {
			r["D2"] = "| D2 | model `disk\\disk.go` | matches | C | cited | claim |"
			return r
		}, fixtureJSON, true, "not the module-root-relative path"},
		{"missing file", func(r map[string]string) map[string]string {
			r["D2"] = "| D2 | model `disk/nosuch.go` | matches | C | cited | claim |"
			return r
		}, fixtureJSON, true, "not the module-root-relative path"},
		{"directory, not a file", func(r map[string]string) map[string]string {
			r["D2"] = "| D2 | model `disk/gone.go` | matches | C | cited | claim |"
			return r
		}, fixtureJSON, true, "not the module-root-relative path"},
		{"wrong cell count", func(r map[string]string) map[string]string {
			r["D2"] = "| D2 | model | matches | C | cited |"
			return r
		}, fixtureJSON, true, "has 5 cells"},
	}
	for _, c := range cases {
		ps := build(c.edit, c.fixture, c.test)
		if !anyContains(ps, c.want) {
			t.Errorf("%s: want a problem containing %q, got %v", c.name, c.want, ps)
		}
	}
	// A document with no rows at all must not pass.
	if ps := checkDocText(t, "no table here\n"); len(ps) == 0 {
		t.Error("empty document accepted")
	}
}

func checkDocText(t *testing.T, doc string) []string {
	dir := t.TempDir()
	p := filepath.Join(dir, "g.md")
	must(t, os.WriteFile(p, []byte(doc), 0o644))
	return checkDoc(p, []string{"D1"}, dir)
}

func anyContains(ps []string, sub string) bool {
	for _, p := range ps {
		if strings.Contains(strings.ToLower(p), strings.ToLower(sub)) { // errno text differs in case under mangosim exec ("No such file")
			return true
		}
	}
	return false
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
