package codecheck

// Field-comment check (Code of Code C1-C3): every struct field in a non-test
// .go file under mangosim/ carries a doc or trailing comment that says more than
// the field's name. The check parses only (no type-checking), so it is fast.
//
// Exempt by path: any file under a _overlay/ or testdata/ directory, and files
// whose first comment is the standard "Code generated ... DO NOT EDIT." header.
// Blank (_) and embedded fields have no name and are skipped.
//
// Debt is held in fieldcomments_baseline.txt, one "path/file.go:Type.Field"
// per line, sorted, path relative to mangosim/. Anonymous struct fields are
// named through their parent ("Type.Outer.Inner"); anonymous structs outside a
// type declaration are named "Decl.structN" (N counts from 1 within Decl).
// The test fails on an uncommented field that is not in the baseline, and on a
// baseline line whose field is now commented or gone: delete that line, so the
// baseline only shrinks.
//
// To regenerate the baseline from the current tree (only to record a deliberate
// change; never to silence a new field):
//
//	go test ./internal/codecheck -run TestFieldComments -update

import (
	"flag"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

var update = flag.Bool("update", false, "rewrite the baseline of the selected test (fieldcomments, concrete_deps, spec_covers, size, deadcode) from the current tree")

// parseGoFile parses p with comments and without object resolution; scanTree
// uses it.
func parseGoFile(fset *token.FileSet, p string) (*ast.File, error) {
	return parser.ParseFile(fset, p, nil, parser.ParseComments|parser.SkipObjectResolution)
}

const baselineFile = "fieldcomments_baseline.txt"

var generatedRE = regexp.MustCompile(`^// Code generated .* DO NOT EDIT\.$`)

// finding is one struct field that lacks a useful comment.
type finding struct {
	Key  string // baseline key, "path/file.go:Type.Field"
	Line int    // 1-based source line of the field, for messages only
}

// exemptPath reports whether the slash-separated directory or file path
// (relative to the walk root) lies under _overlay/ or testdata/ (C3).
func exemptPath(rel string) bool {
	for _, part := range strings.Split(rel, "/") {
		if part == "_overlay" || part == "testdata" {
			return true
		}
	}
	return false
}

// isGenerated reports whether f carries the standard generated-code header
// before its package clause.
func isGenerated(f *ast.File) bool {
	for _, cg := range f.Comments {
		if cg.Pos() >= f.Package {
			break
		}
		for _, c := range cg.List {
			if generatedRE.MatchString(c.Text) {
				return true
			}
		}
	}
	return false
}

// commented reports whether field f has a doc or trailing comment that still
// has content once every name in f.Names is removed (C2). Names are matched as
// whole words, case-insensitively: the lowercased comment text is split into
// runs of letters, digits and underscores, underscores at either end of a word
// and of a lowercased name are trimmed off, and every remaining word equal to
// a remaining name is dropped. A word that is only underscores ("_", "__") is
// dropped too: it is not content. On a grouped field ("A, B int // a b") a
// comment that only repeats the names must not count; whole-word matching also
// stops a shorter name from eating part of a longer sibling's name ("OA, OAX
// int // oa oax" must not pass on the leftover "x").
func commented(f *ast.Field) bool {
	for _, cg := range []*ast.CommentGroup{f.Doc, f.Comment} {
		if cg == nil {
			continue
		}
		names := make(map[string]bool, len(f.Names))
		for _, id := range f.Names {
			names[strings.Trim(strings.ToLower(id.Name), "_")] = true
		}
		for _, w := range strings.FieldsFunc(strings.ToLower(cg.Text()), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' }) {
			w = strings.Trim(w, "_")
			if w == "" {
				continue
			}
			if !names[w] {
				return true
			}
		}
	}
	return false
}

// typeName returns the bare type name of a receiver expression.
func typeName(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.StarExpr:
		return typeName(e.X)
	case *ast.IndexExpr:
		return typeName(e.X)
	case *ast.IndexListExpr:
		return typeName(e.X)
	case *ast.Ident:
		return e.Name
	}
	return "?"
}

// declName names a top-level declaration, the prefix for anonymous structs
// that are not part of a type declaration.
func declName(d ast.Decl) string {
	switch d := d.(type) {
	case *ast.FuncDecl:
		if d.Recv != nil && len(d.Recv.List) == 1 {
			return typeName(d.Recv.List[0].Type) + "." + d.Name.Name
		}
		return d.Name.Name
	case *ast.GenDecl:
		for _, s := range d.Specs {
			switch s := s.(type) {
			case *ast.TypeSpec:
				return s.Name.Name
			case *ast.ValueSpec:
				if len(s.Names) > 0 {
					return s.Names[0].Name
				}
			}
		}
	}
	return "?"
}

// scanner collects the findings of one file.
type scanner struct {
	fset *token.FileSet
	rel  string    // file path relative to the walk root
	out  []finding // uncommented fields found so far
}

// scanFile appends the findings of one parsed file to s.out.
func (s *scanner) scanFile(f *ast.File) {
	for _, d := range f.Decls {
		decl, anon := declName(d), 0
		ast.Inspect(d, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.TypeSpec:
				if st, ok := n.Type.(*ast.StructType); ok {
					s.fields(st, n.Name.Name)
					return false
				}
			case *ast.StructType:
				anon++
				s.fields(n, decl+".struct"+strconv.Itoa(anon))
				return false
			}
			return true
		})
	}
}

// fields records the uncommented fields of st, whose name path is name, and
// descends into field types so nested anonymous structs are covered.
func (s *scanner) fields(st *ast.StructType, name string) {
	for _, f := range st.Fields.List {
		path := name
		if len(f.Names) > 0 {
			path = name + "." + f.Names[0].Name // anonymous struct types are named after the first field name
		}
		for _, id := range f.Names {
			if id.Name != "_" && !commented(f) {
				s.out = append(s.out, finding{Key: s.rel + ":" + name + "." + id.Name, Line: s.fset.Position(id.Pos()).Line})
			}
		}
		if inner, ok := f.Type.(*ast.StructType); ok {
			s.fields(inner, path)
			continue
		}
		// Anonymous structs nested in pointers, slices, maps, arrays.
		ast.Inspect(f.Type, func(n ast.Node) bool {
			if inner, ok := n.(*ast.StructType); ok {
				s.fields(inner, path)
				return false
			}
			return true
		})
	}
}

// scanTree walks root and returns the sorted, de-duplicated findings of every
// non-test .go file that is not exempt.
func scanTree(t testing.TB, root string) []finding {
	t.Helper()
	var all []finding
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && (exemptPath(rel) || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || exemptPath(rel) {
			return nil
		}
		f, err := parseGoFile(fset, p)
		if err != nil {
			return err
		}
		if isGenerated(f) {
			return nil
		}
		s := &scanner{fset: fset, rel: rel}
		s.scanFile(f)
		all = append(all, s.out...)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].Key < all[j].Key })
	uniq := all[:0]
	for _, f := range all {
		if len(uniq) == 0 || uniq[len(uniq)-1].Key != f.Key {
			uniq = append(uniq, f)
		}
	}
	return uniq
}

// readBaseline returns the baseline keys; blank lines and lines starting with
// # are ignored. A missing file is an empty baseline.
func readBaseline(t testing.TB, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var keys []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			keys = append(keys, l)
		}
	}
	return keys
}

// diffBaseline returns the findings missing from the baseline and the
// baseline keys that no longer have a finding.
func diffBaseline(found []finding, base []string) (newF []finding, stale []string) {
	inBase := make(map[string]bool, len(base))
	for _, k := range base {
		inBase[k] = true
	}
	inFound := make(map[string]bool, len(found))
	for _, f := range found {
		inFound[f.Key] = true
		if !inBase[f.Key] {
			newF = append(newF, f)
		}
	}
	for _, k := range base {
		if !inFound[k] {
			stale = append(stale, k)
		}
	}
	return newF, stale
}

// TestFieldComments checks mangosim/ against the baseline.
func TestFieldComments(t *testing.T) {
	found := scanTree(t, filepath.Join("..", ".."))
	if *update {
		var sb strings.Builder
		for _, f := range found {
			sb.WriteString(f.Key + "\n")
		}
		if err := os.WriteFile(baselineFile, []byte(sb.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %d entries to %s", len(found), baselineFile)
		return
	}
	newF, stale := diffBaseline(found, readBaseline(t, baselineFile))
	for _, f := range newF {
		t.Errorf("struct field has no comment (add one: what it holds, unit, zero value): %s (line %d)", f.Key, f.Line)
	}
	for _, k := range stale {
		t.Errorf("baseline entry is now commented or gone; delete this line from %s: %s", baselineFile, k)
	}
}
