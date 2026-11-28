package codecheck

// Code map check: docs/codemap.md holds a generated block between the
// "<!-- codemap:begin -->" and "<!-- codemap:end -->" markers (one row per Go
// package directory of mangosim/, sorted by path) that TestCodemap regenerates
// from a parse of the tree and compares, so the map cannot go stale; the text
// outside the markers (Start here, Task → where to look, Hot files) is
// hand-written and is kept verbatim by the update path. A malformed marker
// set (a marker missing, reversed or appearing more than once, for example a
// marker quoted in hand-written text) fails closed: the check reports it and
// the update path refuses to write.
//
// A row is any directory with a .go file, test-only directories included, and
// any module root (a directory with a go.mod, even one with no .go files of
// its own, so every module boundary is visible); _overlay/, testdata/ and dot
// directories are not in the walk (C3), and vendor/ trees are skipped here.
// Columns: path (module roots are marked "(module)") | purpose (the first
// sentence of the package doc comment, or MISSING) | SPEC*.md links, SPEC.md
// first. No sizes, line counts or file rankings: they change on every edit,
// and the block must hold still across them, so an edit inside an existing
// .go file never changes the block.
//
// A module root with no .go files of its own is not a package, so it can
// never have a doc comment: its purpose cell is the fixed text "(module root;
// no package)", it is never reported MISSING and never enters the baseline. A
// module root with .go files is a package like any other and can be MISSING.
//
// Packages whose doc is MISSING are held in codemap_missingdoc_baseline.txt
// (diffBaseline, like fieldcomments): a new package without a doc fails, and a
// baseline line whose package now has a doc fails too. The update path never
// adds a baseline line: it writes the old baseline intersected with the
// current missing (it can only delete lines), so growing the baseline stays a
// manual, reviewed edit.
//
// To regenerate after a deliberate change (a package, module, doc sentence or
// SPEC.md added, removed or moved):
//
//	go test ./internal/codecheck/ -run TestCodemap -args -update-codemap
//
// The update path only fills an existing docs/codemap.md between its markers;
// it never creates the file and never touches the hand-written sections.

import (
	"flag"
	"fmt"
	"go/ast"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/exporttree"
)

var updateCodemap = flag.Bool("update-codemap", false, "rewrite the generated block of docs/codemap.md and codemap_missingdoc_baseline.txt from the current tree")

const (
	codemapDoc        = "docs/codemap.md" // relative to mangosim/, the map itself
	codemapBaseline   = "codemap_missingdoc_baseline.txt"
	codemapBegin      = "<!-- codemap:begin -->"
	codemapEnd        = "<!-- codemap:end -->"
	moduleOnlyPurpose = "(module root; no package)" // the fixed purpose cell of a go.mod-only row
)

// codemapRow is one row of the generated table.
type codemapRow struct {
	Dir        string   // slash path relative to mangosim/, "." for the root
	Purpose    string   // first sentence of the package doc comment; "" when missing
	Specs      []string // SPEC*.md file names present, SPEC.md first then sorted
	Module     bool     // the directory holds a go.mod (a module root)
	ModuleOnly bool     // a module root with no .go files: not a package, so no doc is expected and none is reported missing
}

// vendored reports whether the slash path has a vendor component (vendored
// trees are not mangosim packages).
func vendored(dir string) bool {
	for _, part := range strings.Split(dir, "/") {
		if part == "vendor" {
			return true
		}
	}
	return false
}

// firstSentence returns the first sentence of a doc comment (see
// firstSentenceText for the cut).
func firstSentence(doc *ast.CommentGroup) string {
	if doc == nil {
		return ""
	}
	return firstSentenceText(doc.Text())
}

// firstSentenceText returns the first sentence of text: the first paragraph,
// cut at the first sentence terminator ('.', '!' or '?') followed by a space
// or the end of the text (a '.' inside a word, as in file names, does not end
// a sentence), with whitespace folded to single spaces. A first paragraph
// with no terminator is returned whole.
func firstSentenceText(s string) string {
	if i := strings.Index(s, "\n\n"); i >= 0 {
		s = s[:i] // the summary is the first paragraph
	}
	s = strings.Join(strings.Fields(s), " ")
	for i := 0; i < len(s); i++ {
		if s[i] != '.' && s[i] != '!' && s[i] != '?' {
			continue
		}
		if i+1 == len(s) || s[i+1] == ' ' {
			return s[:i+1]
		}
	}
	return s
}

// pkgDoc returns p's package doc comment: the first doc comment on a package
// clause, preferring non-test files, in file-name order within each group.
func pkgDoc(p *pkgInfo) *ast.CommentGroup {
	for _, f := range p.Files {
		if f.Doc != nil {
			return f.Doc
		}
	}
	for _, f := range p.Tests {
		if f.Doc != nil {
			return f.Doc
		}
	}
	return nil
}

// specNames returns p's SPEC*.md file names, SPEC.md first, the rest sorted.
func specNames(p *pkgInfo) []string {
	names := make([]string, 0, len(p.Specs))
	for n := range p.Specs {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		if names[i] == "SPEC.md" {
			return names[j] != "SPEC.md"
		}
		if names[j] == "SPEC.md" {
			return false
		}
		return names[i] < names[j]
	})
	return names
}

// codemapRows returns one row per package directory of tr (a directory with a
// .go file) and one row per module root (a directory with a go.mod, even one
// with no .go files of its own, marked ModuleOnly), sorted by path.
func codemapRows(tr tree) []codemapRow {
	var rows []codemapRow
	for _, dir := range tr.dirs() {
		p := tr[dir]
		if vendored(dir) || (len(p.Files) == 0 && len(p.Tests) == 0 && !p.HasMod) {
			continue
		}
		rows = append(rows, codemapRow{
			Dir:        dir,
			Purpose:    firstSentence(pkgDoc(p)),
			Specs:      specNames(p),
			Module:     p.HasMod,
			ModuleOnly: p.HasMod && len(p.Files) == 0 && len(p.Tests) == 0,
		})
	}
	return rows
}

// mdCell escapes text for one table cell.
func mdCell(s string) string {
	return strings.ReplaceAll(s, "|", "\\|")
}

// renderCodemap renders the generated block: the table for rows, one row per
// line, ending in a newline.
func renderCodemap(rows []codemapRow) string {
	var sb strings.Builder
	sb.WriteString("| Package | Purpose | Spec |\n")
	sb.WriteString("|---|---|---|\n")
	for _, r := range rows {
		dir := r.Dir
		if r.Module {
			dir += " (module)"
		}
		purpose := mdCell(r.Purpose)
		if r.ModuleOnly {
			purpose = moduleOnlyPurpose
		} else if purpose == "" {
			purpose = "MISSING"
		}
		specs := "—"
		var links []string
		for _, s := range r.Specs {
			links = append(links, fmt.Sprintf("[%s](../%s/%s)", s, r.Dir, s))
		}
		if len(links) > 0 {
			specs = strings.Join(links, ", ")
		}
		sb.WriteString("| " + dir + " | " + purpose + " | " + specs + " |\n")
	}
	return sb.String()
}

// findMarkers locates the generated block in doc and returns its content
// offsets: start is just past the begin marker (skipping the one newline that
// may follow it), end is at the end marker. The doc must hold exactly one of
// each marker, the begin before the end: anything else (a marker missing,
// reversed or duplicated, for example a marker quoted inside hand-written
// text) is an error, so neither path can splice out or compare the wrong
// span. The same search backs the check (codemapBlock) and the update path
// (spliceCodemap), so both fail closed the same way.
func findMarkers(doc string) (start, end int, err error) {
	bi := strings.Index(doc, codemapBegin)
	ei := strings.Index(doc, codemapEnd)
	if strings.Count(doc, codemapBegin) != 1 || strings.Count(doc, codemapEnd) != 1 || bi < 0 || ei < 0 || ei < bi {
		return 0, 0, fmt.Errorf("%s needs exactly one %s and one %s, in that order", codemapDoc, codemapBegin, codemapEnd)
	}
	start = bi + len(codemapBegin)
	if strings.HasPrefix(doc[start:], "\n") {
		start++
	}
	return start, ei, nil
}

// codemapBlock returns the text between the markers of doc, neither marker
// included, so it equals renderCodemap's output for the same rows.
func codemapBlock(doc string) (string, error) {
	start, end, err := findMarkers(doc)
	if err != nil {
		return "", err
	}
	return doc[start:end], nil
}

// spliceCodemap returns doc with the text between the markers replaced by
// block (which must end in a newline), keeping everything outside the markers
// verbatim.
func spliceCodemap(doc, block string) (string, error) {
	start, end, err := findMarkers(doc)
	if err != nil {
		return "", err
	}
	return doc[:start] + block + doc[end:], nil
}

// missingDoc returns the rows' dirs whose package has no doc comment, as
// findings for diffBaseline.
func missingDoc(rows []codemapRow) []finding {
	var out []finding
	for _, k := range missingKeys(rows) {
		out = append(out, finding{Key: k})
	}
	return out
}

// missingKeys returns the dirs of rows whose package has no doc comment. A
// module-only row is not a package, so no doc is ever expected of it and it
// never appears here (or in the baseline).
func missingKeys(rows []codemapRow) []string {
	var out []string
	for _, r := range rows {
		if r.Purpose == "" && !r.ModuleOnly {
			out = append(out, r.Dir)
		}
	}
	return out
}

// updateBaseline returns the baseline lines an update run writes: the old
// baseline restricted to packages that are still missing their doc, in the old
// file's order. It can only drop lines (a package that gained a doc, or is
// gone, leaves); a package newly missing its doc is NOT added, so it keeps
// failing TestCodemap until someone adds its line by hand.
func updateBaseline(old, missing []string) []string {
	cur := make(map[string]bool, len(missing))
	for _, k := range missing {
		cur[k] = true
	}
	var out []string
	for _, k := range old {
		if cur[k] {
			out = append(out, k)
		}
	}
	return out
}

// checkCodemap returns one message per problem with docs/codemap.md and the
// missing-doc baseline: a generated block that differs from a fresh
// regeneration (a stale, removed, changed or extra row), a package without a
// doc comment that is not baselined, and a baseline line whose package now has
// one or is gone.
func checkCodemap(rows []codemapRow, doc string, base []string) []string {
	var msgs []string
	got, err := codemapBlock(doc)
	if err != nil {
		return append(msgs, err.Error()+"; regenerate with: go test ./internal/codecheck/ -run TestCodemap -args -update-codemap")
	}
	if want := renderCodemap(rows); got != want {
		i := 0
		for i < len(got) && i < len(want) && got[i] == want[i] {
			i++
		}
		line := 1 + strings.Count(got[:i], "\n")
		msgs = append(msgs, codemapDoc+" generated block is stale (first difference at block line "+itoa(line)+"); a package, module, doc sentence or SPEC.md was added, removed or moved; regenerate with: go test ./internal/codecheck/ -run TestCodemap -args -update-codemap")
	}
	newF, stale := diffBaseline(missingDoc(rows), base)
	for _, f := range newF {
		msgs = append(msgs, "package "+f.Key+" has no doc comment (Code of Code R29): write one, or add "+f.Key+" to "+codemapBaseline)
	}
	for _, k := range stale {
		msgs = append(msgs, "baseline entry now has a doc comment or is gone; delete this line from "+codemapBaseline+": "+k)
	}
	return msgs
}

// updateCodemapFiles is the -update-codemap path, split out so a test can run
// it on a scratch tree: it rewrites the generated block of the doc at docPath
// from a fresh parse of root, keeping the text outside the markers verbatim,
// and rewrites the baseline at basePath with updateBaseline (old ∩ current
// missing-doc packages; it can only delete lines). It never creates the doc:
// an unreadable doc or a malformed marker set is an error and nothing is
// written. It returns the number of baseline entries written.
func updateCodemapFiles(t testing.TB, root, docPath, basePath string) (int, error) {
	rows := codemapRows(loadTree(t, root))
	doc, err := os.ReadFile(docPath)
	if err != nil {
		return 0, fmt.Errorf("read %s: %v (the update path only fills an existing file: create it with the hand-written sections and the two markers)", docPath, err)
	}
	out, err := spliceCodemap(string(doc), renderCodemap(rows))
	if err != nil {
		return 0, err
	}
	if err := os.WriteFile(docPath, []byte(out), 0o644); err != nil {
		return 0, err
	}
	base := updateBaseline(readBaseline(t, basePath), missingKeys(rows))
	var sb strings.Builder
	for _, k := range base {
		sb.WriteString(k + "\n")
	}
	if err := os.WriteFile(basePath, []byte(sb.String()), 0o644); err != nil {
		return 0, err
	}
	return len(base), nil
}

// TestCodemap checks mangosim/ against docs/codemap.md and the baseline.
func TestCodemap(t *testing.T) {
	docPath := filepath.Join("..", "..", codemapDoc)
	if *updateCodemap {
		n, err := updateCodemapFiles(t, filepath.Join("..", ".."), docPath, codemapBaseline)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote the generated block of %s and %d entries of %s", codemapDoc, n, codemapBaseline)
		return
	}
	rows := codemapRows(loadTree(t, filepath.Join("..", "..")))
	doc, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatalf("read %s: %v", codemapDoc, err)
	}
	exp, root := exporttree.Exported(t), filepath.Join("..", "..")
	base := shippedRows(t, exp, root, readBaseline(t, codemapBaseline), func(k string) string { return k })
	for _, m := range checkCodemap(rows, shippedCodemapDoc(t, exp, root, string(doc)), base) {
		t.Error(m)
	}
}

// TestCodemapRows checks the scan on testdata/codemap: rows sorted by path,
// one per directory with a .go file (a test-only directory included) and one
// per module root (modonly/ holds only a go.mod), vendor/ skipped; purpose is
// the first sentence of the doc comment and empty for a package without one;
// a go.mod marks a module root and a go.mod-only one also sets ModuleOnly;
// SPEC.md is listed.
func TestCodemapRows(t *testing.T) {
	rows := codemapRows(loadTree(t, filepath.Join("testdata", "codemap")))
	var got []string
	for _, r := range rows {
		got = append(got, fmt.Sprintf("%s|mod=%v|nopkg=%v|%s|%s", r.Dir, r.Module, r.ModuleOnly, r.Purpose, strings.Join(r.Specs, ",")))
	}
	want := []string{
		"a|mod=false|nopkg=false|Package a amplifies apples.|",
		"b|mod=false|nopkg=false||",
		"d|mod=false|nopkg=false|Package d is driven only by tests.|",
		"m|mod=true|nopkg=false|Package m measures many modules.|SPEC.md,SPEC-x.md",
		"mmod|mod=true|nopkg=false||",
		"modonly|mod=true|nopkg=true||",
		"z|mod=false|nopkg=false|Package z zips.|",
		"z/inner|mod=false|nopkg=false|Package inner isolates.|",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("rows\n got: %q\nwant: %q", got, want)
	}
}

// TestCodemapEditStable pins what the generated block holds still across: an
// edit inside an existing .go file (here, one fixture file's body grown until
// it is by far the largest file of the tree) leaves the rendered block
// byte-identical, because a row carries no size, line count or file ranking.
func TestCodemapEditStable(t *testing.T) {
	before := renderCodemap(codemapRows(loadTree(t, filepath.Join("testdata", "codemap"))))
	grown := t.TempDir()
	copyCodemapFixture(t, grown)
	p := filepath.Join(grown, "a", "a.go")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	// Long enough that a/a.go is past every other file of the fixture (the
	// previous largest is m/zz.go), so a hidden size or ranking would move.
	b = append(b, []byte("\n// grown by TestCodemapEditStable: enough body that this file is\n// now the largest of the fixture tree, which a size column, a line\n// count or a file ranking would see (the previous largest file was\n// m/zz.go at 364 bytes; this comment alone is far past that), while\n// the rendered block must hold still byte for byte\n")...)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	after := renderCodemap(codemapRows(loadTree(t, grown)))
	if before != after {
		t.Errorf("growing one file changed the block\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// copyCodemapFixture copies the testdata/codemap fixture tree to dst.
func copyCodemapFixture(t *testing.T, dst string) {
	t.Helper()
	src := filepath.Join("testdata", "codemap")
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		out := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(out, 0o755)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(out, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestUpdateBaseline pins the update path's baseline write: it drops baseline
// lines whose package now has a doc (or is gone) and never adds a line for a
// package that is missing its doc but was never baselined, so that one keeps
// failing TestCodemap until someone adds the line by hand.
func TestUpdateBaseline(t *testing.T) {
	old := []string{"b", "gone", "z"}
	missing := []string{"a", "b", "z"}
	got := updateBaseline(old, missing)
	want := []string{"b", "z"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("updateBaseline(%q, %q) = %q, want %q (gone dropped, a not added)", old, missing, got, want)
	}
}

// TestUpdateCodemapFiles runs the real -update-codemap path (updateCodemapFiles)
// on a scratch copy of the fixture tree, with b/ (baselined, missing its doc)
// removed, c/ and y/ (packages without a doc) added and baselined, and zz/ (a
// new package without a doc, never baselined) added; the baseline up front is
// b, c, mmod, y:
//   - the doc is rewritten with a fresh block and everything outside the
//     markers byte-identical;
//   - the baseline keeps c, mmod and y (still missing, baselined: three kept
//     keys, so a write loop that keeps only the first or only the last one
//     is seen), drops b (removed) and does NOT gain zz (new and
//     undocumented: growing the baseline stays a manual, reviewed edit);
//   - a doc with a duplicate marker is refused: nothing is written.
func TestUpdateCodemapFiles(t *testing.T) {
	root := t.TempDir()
	copyCodemapFixture(t, root)
	if err := os.RemoveAll(filepath.Join(root, "b")); err != nil {
		t.Fatal(err)
	}
	for _, pkg := range []string{"c", "y", "zz"} {
		if err := os.MkdirAll(filepath.Join(root, pkg), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, pkg, pkg+".go"), []byte("package "+pkg+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	hand := "# Code map\n\nStart here: read this first.\n\n"
	tail := "\n## Hot files\n- sim.go\n"
	docPath := filepath.Join(root, "docs", "codemap.md")
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	stale := hand + codemapBegin + "\n| old |\n" + codemapEnd + "\n" + tail
	if err := os.WriteFile(docPath, []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	basePath := filepath.Join(root, "baseline.txt")
	if err := os.WriteFile(basePath, []byte("b\nc\nmmod\ny\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	n, err := updateCodemapFiles(t, root, docPath, basePath)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("updateCodemapFiles wrote %d baseline entries, want 3 (c, mmod, y)", n)
	}
	wantDoc := hand + codemapBegin + "\n" + renderCodemap(codemapRows(loadTree(t, root))) + codemapEnd + "\n" + tail
	gotDoc, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotDoc) != wantDoc {
		t.Errorf("updated doc\n got:\n%s\nwant:\n%s", gotDoc, wantDoc)
	}
	gotBase, err := os.ReadFile(basePath)
	if err != nil {
		t.Fatal(err)
	}
	if want := "c\nmmod\ny\n"; string(gotBase) != want {
		t.Errorf("updated baseline = %q, want %q (c, mmod, y kept in order; b dropped; zz not added)", gotBase, want)
	}

	// Every refusal input is refused and neither file is written: a missing
	// doc (it is never created), no markers, reversed markers, a duplicate
	// begin or end, and a marker quoted in the hand-written text. The seeded
	// baseline is one a successful update WOULD change (b and stale are not
	// missing-doc packages), so a write or truncation of the baseline on any
	// refusal path shows up as a difference.
	const seededBase = "b\nmmod\nstale\n"
	block := "\n| old |\n"
	for _, c := range []struct {
		name string // the refusal input
		doc  string // the doc's contents; "" with noDoc means no file at all
		// noDoc is true when the doc file is absent; false writes doc first.
		noDoc bool
	}{
		{name: "missing doc", noDoc: true},
		{name: "no markers", doc: hand + tail},
		{name: "reversed markers", doc: hand + codemapEnd + block + codemapBegin + "\n" + tail},
		{name: "duplicate begin", doc: hand + codemapBegin + "\n" + codemapBegin + block + codemapEnd + "\n" + tail},
		{name: "second end", doc: hand + codemapBegin + block + codemapEnd + "\n" + tail + codemapEnd + "\n"},
		{name: "quoted begin", doc: hand + "quoted `" + codemapBegin + "` here\n" + codemapBegin + block + codemapEnd + "\n" + tail},
	} {
		if err := os.Remove(docPath); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if !c.noDoc {
			if err := os.WriteFile(docPath, []byte(c.doc), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(basePath, []byte(seededBase), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := updateCodemapFiles(t, root, docPath, basePath); err == nil {
			t.Errorf("%s: updateCodemapFiles = no error, want one", c.name)
		}
		after, err := os.ReadFile(docPath)
		switch {
		case c.noDoc && err == nil:
			t.Errorf("%s: doc created despite the refusal: %q", c.name, after)
		case c.noDoc && !os.IsNotExist(err):
			t.Fatal(err)
		case !c.noDoc && err != nil:
			t.Fatal(err)
		case !c.noDoc && string(after) != c.doc:
			t.Errorf("%s: doc rewritten despite the refusal\n got: %q\nwant: %q", c.name, after, c.doc)
		}
		afterBase, err := os.ReadFile(basePath)
		if err != nil {
			t.Fatal(err)
		}
		if string(afterBase) != seededBase {
			t.Errorf("%s: baseline rewritten despite the refusal: got %q, want %q", c.name, afterBase, seededBase)
		}
	}
}

// TestCodemapModuleOnly pins the module-root rule: a go.mod-only root
// (modonly/) is not a package — its purpose cell is fixed text, it is never
// reported as missing its doc and never enters the baseline — while a module
// root with .go files and no doc comment (mmod/) still is MISSING and
// baselined.
func TestCodemapModuleOnly(t *testing.T) {
	rows := codemapRows(loadTree(t, filepath.Join("testdata", "codemap")))
	block := renderCodemap(rows)
	if !strings.Contains(block, "| modonly (module) | "+moduleOnlyPurpose+" | — |\n") {
		t.Errorf("go.mod-only row not rendered with its fixed purpose cell:\n%s", block)
	}
	if !strings.Contains(block, "| mmod (module) | MISSING | — |\n") {
		t.Errorf("module root with .go files and no doc not rendered MISSING:\n%s", block)
	}
	var got []string
	for _, k := range missingKeys(rows) {
		if k == "modonly" || k == "mmod" {
			got = append(got, k)
		}
	}
	if len(got) != 1 || got[0] != "mmod" {
		t.Errorf("missingKeys holds %q for the two module roots, want just [mmod] (modonly is not a package)", got)
	}
}

// TestFirstSentence checks the sentence cut of doc comments: '.', '!' and '?'
// end a sentence only when followed by a space or the end (a '.' inside a
// word, as in file names, does not), the first paragraph bounds the summary,
// and whitespace is folded.
func TestFirstSentence(t *testing.T) {
	for _, c := range []struct {
		in, want string
	}{
		{"Package a amplifies apples. It also sands them.", "Package a amplifies apples."},
		{"Does it crash? The trace says no. Details follow.", "Does it crash?"},
		{"Watch out! Then file a bug. More.", "Watch out!"},
		{"Reads sim.go and m.go as one.", "Reads sim.go and m.go as one."},
		{"Ends with a question?", "Ends with a question?"},
		{"No terminator at all", "No terminator at all"},
		{"First paragraph only. Second sentence.\n\nSecond paragraph.", "First paragraph only."},
		{"  Folded\t over\nlines.  ", "Folded over lines."},
	} {
		if got := firstSentenceText(c.in); got != c.want {
			t.Errorf("firstSentenceText(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestRenderCodemap checks the table rendering of hand-built rows: the header,
// the module mark, MISSING, escaping of '|' in a purpose, and spec links
// relative to docs/.
func TestRenderCodemap(t *testing.T) {
	rows := []codemapRow{
		{Dir: "a", Purpose: "Package a apples."},
		{Dir: "host", Purpose: "has a | pipe", Specs: []string{"SPEC.md", "SPEC-sched.md"}, Module: true},
	}
	want := "| Package | Purpose | Spec |\n" +
		"|---|---|---|\n" +
		"| a | Package a apples. | — |\n" +
		"| host (module) | has a \\| pipe | [SPEC.md](../host/SPEC.md), [SPEC-sched.md](../host/SPEC-sched.md) |\n"
	if got := renderCodemap(rows); got != want {
		t.Errorf("render\n got:\n%s\nwant:\n%s", got, want)
	}
}

// TestCodemapBlock checks block extraction: exact inner text between the
// markers, and an error on a malformed marker set — a marker missing,
// reversed, or appearing more than once, including a begin marker quoted
// inside hand-written text (malformed input fails closed).
func TestCodemapBlock(t *testing.T) {
	doc := "before\n" + codemapBegin + "\n| a |\n| b |\n" + codemapEnd + "\nafter\n"
	got, err := codemapBlock(doc)
	if err != nil {
		t.Fatal(err)
	}
	if got != "| a |\n| b |\n" {
		t.Errorf("block = %q, want the two rows", got)
	}
	for _, bad := range []string{
		"no markers",
		codemapBegin + "\n| a |\n",              // no end
		"| a |\n" + codemapEnd + "\n",           // no begin
		codemapEnd + "\n| a |\n" + codemapBegin, // reversed
		codemapBegin + "\n| a |\n" + codemapBegin + "\n| b |\n" + codemapEnd + "\n",                        // duplicate begin
		codemapBegin + "\n| a |\n" + codemapEnd + "\n| b |\n" + codemapEnd + "\n",                          // duplicate end
		"The block starts at `" + codemapBegin + "`.\n\n" + codemapBegin + "\n| a |\n" + codemapEnd + "\n", // begin quoted in text
	} {
		if _, err := codemapBlock(bad); err == nil {
			t.Errorf("codemapBlock(%q) = no error, want one", bad)
		}
	}
}

// TestSpliceCodemap checks that the update path keeps the hand-written text
// outside the markers verbatim and replaces only the block between them, and
// fails on a malformed marker set — missing, reversed or duplicated, a quoted
// marker included — exactly like the check path, so a duplicate can never
// make the update splice out hand-written text (malformed input fails
// closed).
func TestSpliceCodemap(t *testing.T) {
	doc := "# Code map\n\nStart here: read this first.\n\n" + codemapBegin + "\n| old |\n" + codemapEnd + "\n\n## Hot files\n- sim.go\n"
	out, err := spliceCodemap(doc, "| new |\n| new2 |\n")
	if err != nil {
		t.Fatal(err)
	}
	want := "# Code map\n\nStart here: read this first.\n\n" + codemapBegin + "\n| new |\n| new2 |\n" + codemapEnd + "\n\n## Hot files\n- sim.go\n"
	if out != want {
		t.Errorf("splice\n got:  %q\nwant: %q", out, want)
	}
	for _, bad := range []string{
		"no markers\n",
		codemapEnd + "\n| a |\n" + codemapBegin,
		codemapBegin + "\n| a |\n" + codemapBegin + "\n| b |\n" + codemapEnd + "\n",                                                             // duplicate begin
		codemapBegin + "\n| a |\n" + codemapEnd + "\n| b |\n" + codemapEnd + "\n",                                                               // duplicate end
		"Start here: the block opens at `" + codemapBegin + "`.\n\n" + codemapBegin + "\n| a |\n" + codemapEnd + "\n\n## Hot files\n- sim.go\n", // begin quoted in hand-written text
	} {
		if _, err := spliceCodemap(bad, "| new |\n"); err == nil {
			t.Errorf("spliceCodemap(%q) = no error, want one", bad)
		}
	}
}

// TestCheckCodemap checks the comparison: a matching block and baseline are
// clean, and each single problem fails: a removed package still listed in the
// doc, a changed row, a missing doc that is not baselined, a baseline line
// whose package now has a doc, a doc without markers, and an added package
// missing from the doc.
func TestCheckCodemap(t *testing.T) {
	rows := []codemapRow{{Dir: "a", Purpose: "A."}, {Dir: "b"}, {Dir: "z", Purpose: "Z."}}
	good := codemapBegin + "\n" + renderCodemap(rows) + codemapEnd + "\n"
	if msgs := checkCodemap(rows, good, []string{"b"}); len(msgs) != 0 {
		t.Errorf("clean doc and baseline: %q", msgs)
	}
	// A package removed from the tree but still listed in the doc.
	msgs := checkCodemap(rows[:2], good, []string{"b"})
	if len(msgs) != 1 || !strings.Contains(msgs[0], "generated block is stale") {
		t.Errorf("removed package still listed: %q, want one stale-block message", msgs)
	}
	// A row whose content changed (doc comment rewritten).
	changed := []codemapRow{{Dir: "a", Purpose: "A2."}, rows[1], rows[2]}
	if msgs := checkCodemap(changed, good, []string{"b"}); len(msgs) != 1 || !strings.Contains(msgs[0], "generated block is stale") {
		t.Errorf("changed row: %q, want one stale-block message", msgs)
	}
	// A package without a doc that is not in the baseline.
	if msgs := checkCodemap(rows, good, nil); len(msgs) != 1 || !strings.Contains(msgs[0], "package b has no doc comment") {
		t.Errorf("unbaselined missing doc: %q, want one missing-doc message", msgs)
	}
	// A baseline line whose package now has a doc.
	if msgs := checkCodemap(rows, good, []string{"a", "b"}); len(msgs) != 1 || !strings.Contains(msgs[0], "now has a doc comment or is gone") {
		t.Errorf("stale baseline: %q, want one ratchet message", msgs)
	}
	// A doc without markers.
	if msgs := checkCodemap(rows, "no markers", []string{"b"}); len(msgs) != 1 || !strings.Contains(msgs[0], "exactly one") {
		t.Errorf("malformed doc: %q, want one marker message", msgs)
	}
	// A doc with a duplicate begin marker (one quoted in hand-written text).
	dup := "Start here: opens at `" + codemapBegin + "`.\n" + codemapBegin + "\n" + renderCodemap(rows) + codemapEnd + "\n"
	if msgs := checkCodemap(rows, dup, []string{"b"}); len(msgs) != 1 || !strings.Contains(msgs[0], "exactly one") {
		t.Errorf("duplicate begin marker: %q, want one marker message", msgs)
	}
	// A new package missing from the doc.
	added := append(append([]codemapRow{}, rows...), codemapRow{Dir: "zz", Purpose: "ZZ."})
	if msgs := checkCodemap(added, good, []string{"b"}); len(msgs) != 1 || !strings.Contains(msgs[0], "generated block is stale") {
		t.Errorf("added package: %q, want one stale-block message", msgs)
	}
}
