package codecheck

// Shared parse of the mangosim tree for the spec checks (specs_test.go) and the
// concrete-dependency ratchet (concretedeps_test.go). Parse-only, no build and
// no go list, so the checks run in well under a second.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

// modulePath is the mangosim module path from go.mod. An import path with this
// prefix names a directory of the tree.
const modulePath = "go.escoza.com/mangosim"

// pkgInfo is one directory of the tree: it holds .go files, a go.mod (a module
// root, with no .go files of its own) or SPEC*.md files, so a directory can
// have an entry with an empty Files and Tests.
type pkgInfo struct {
	Dir    string               // slash path relative to the walk root, "." for the root
	Name   string               // package name of the first non-test file; "" if the directory has only tests
	Files  []*ast.File          // non-test files, in file-name order
	Tests  []*ast.File          // _test.go files (internal and external test packages), in file-name order
	Specs  map[string]string    // SPEC*.md file name to its content
	HasMod bool                 // the directory holds a go.mod (a module root)
	Fset   *token.FileSet       // file set of Files and Tests, for positions in messages
	names  map[*ast.File]string // file to its slash path relative to the walk root
}

// FileName returns f's slash path relative to the walk root.
func (p *pkgInfo) FileName(f *ast.File) string { return p.names[f] }

// tree is a parsed walk root: directory to package.
type tree map[string]*pkgInfo

var (
	treeMu    sync.Mutex
	treeCache = map[string]tree{} // walk root to its parse, so -count=N parses each root once
)

// loadTree parses every .go file under root that is not under _overlay/,
// testdata/ or a dot directory (the field-comment check's exemptions, C3), and
// reads every SPEC*.md next to them. Nested modules are included: they are in
// the tree, and their mangosim imports are coupling like any other.
func loadTree(t testing.TB, root string) tree {
	t.Helper()
	treeMu.Lock()
	defer treeMu.Unlock()
	if tr, ok := treeCache[root]; ok {
		return tr
	}
	tr := tree{}
	fset := token.NewFileSet()
	get := func(dir string) *pkgInfo {
		p := tr[dir]
		if p == nil {
			p = &pkgInfo{Dir: dir, Specs: map[string]string{}, Fset: fset, names: map[*ast.File]string{}}
			tr[dir] = p
		}
		return p
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && (exemptPath(rel) || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		dir := filepath.ToSlash(filepath.Dir(rel))
		base := d.Name()
		if base == "go.mod" {
			get(dir).HasMod = true
			return nil
		}
		if strings.HasPrefix(base, "SPEC") && strings.HasSuffix(base, ".md") {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			get(dir).Specs[base] = string(b)
			return nil
		}
		if !strings.HasSuffix(base, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		p := get(dir)
		p.names[f] = rel
		if strings.HasSuffix(base, "_test.go") {
			p.Tests = append(p.Tests, f)
		} else {
			p.Files = append(p.Files, f)
			if p.Name == "" {
				p.Name = f.Name.Name
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	treeCache[root] = tr
	return tr
}

// dirs returns the tree's directories in sorted order.
func (tr tree) dirs() []string {
	ds := make([]string, 0, len(tr))
	for d := range tr {
		ds = append(ds, d)
	}
	sort.Strings(ds)
	return ds
}

// importDir maps an import path to a tree directory, or "" if the path is not
// in the mangosim module.
func importDir(path string) string {
	if path == modulePath {
		return "."
	}
	if rest, ok := strings.CutPrefix(path, modulePath+"/"); ok {
		return rest
	}
	return ""
}

// recvName returns the receiver type name of a method, or "" for a function.
func recvName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) != 1 {
		return ""
	}
	return typeName(fd.Recv.List[0].Type)
}
