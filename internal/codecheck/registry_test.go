package codecheck

// Registry guards (follow-up #869 r2 F3; Code of Code R7: targetstest.With is
// the one owner of targets.All): production code never imports targetstest,
// and nothing outside it writes targets.All or an element — by assignment,
// op-assign, ++/--, an =-range or taking its address. Reads, like range
// targets.All, are free. No baseline: a violation is fixed, not allowlisted.

import (
	"fmt"
	"go/ast"
	"go/token"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// targetsNames returns the names that refer to package targets in f:
// each import's alias, or "targets" itself.
func targetsNames(f *ast.File) map[string]bool {
	names := map[string]bool{}
	for _, im := range f.Imports {
		path := strings.Trim(im.Path.Value, `"`)
		if importDir(path) != "targets" {
			continue
		}
		name := path[strings.LastIndex(path, "/")+1:]
		if im.Name != nil {
			name = im.Name.Name // "_" never appears as a selector's X
		}
		names[name] = true
	}
	return names
}

// regRoot strips e's ParenExpr, IndexExpr, IndexListExpr, SliceExpr, StarExpr
// and field SelectorExpr layers from the outside and reports the registry root
// of the write: "<alias>.All", "All" in package targets, or "" when e does not
// root at the registry. index reports a direct index of the root (only parens
// between the index and the root: targets.All[i]).
func regRoot(e ast.Expr, names map[string]bool, plain bool) (root string, index bool) {
	first := true // no layer stripped yet beyond parens
	for {
		switch x := e.(type) {
		case *ast.ParenExpr:
			e = x.X
		case *ast.IndexExpr:
			index, first, e = index || first, false, x.X
		case *ast.IndexListExpr:
			index, first, e = index || first, false, x.X
		case *ast.SliceExpr:
			first, e = false, x.X
		case *ast.StarExpr:
			first, e = false, x.X
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok && x.Sel.Name == "All" && names[id.Name] {
				return id.Name + ".All", index
			}
			first, e = false, x.X // a field layer: targets.All[0].Name
		case *ast.Ident:
			if plain && x.Name == "All" {
				return "All", index
			}
			return "", false
		default:
			return "", false
		}
	}
}

// registryViolations returns one sorted message per registry violation.
func registryViolations(tr tree) []string {
	var msgs []string
	for _, dir := range tr.dirs() {
		p := tr[dir]
		if dir == "targets/targetstest" {
			continue // the one owner of the registry swap
		}
		for _, f := range p.Files { // rule 1: production files only
			for _, im := range f.Imports {
				if strings.Trim(im.Path.Value, `"`) == "go.escoza.com/mangosim/targets/targetstest" {
					msgs = append(msgs, fmt.Sprintf("%s:%d: go.escoza.com/mangosim/targets/targetstest imported by production code: targetstest is test-only (Code of Code R7); test entries go through targetstest.With in a _test.go file", p.FileName(f), p.Fset.Position(im.Pos()).Line))
				}
			}
		}
		files := append(append([]*ast.File{}, p.Files...), p.Tests...) // rule 2: _test.go too
		for _, f := range files {
			names := targetsNames(f)
			plain := dir == "targets"
			ast.Inspect(f, func(n ast.Node) bool {
				var lhs []ast.Expr // the written expressions, or the addressed one
				addr := false
				switch st := n.(type) {
				case *ast.AssignStmt: // = and op-assign; := cannot write the registry
					lhs = st.Lhs
				case *ast.IncDecStmt:
					lhs = []ast.Expr{st.X}
				case *ast.RangeStmt: // for k, v = range writes; := defines
					if st.Tok == token.ASSIGN {
						lhs = append(lhs, st.Key, st.Value)
					}
				case *ast.UnaryExpr:
					if st.Op == token.AND {
						lhs, addr = []ast.Expr{st.X}, true
					}
				default:
					return true
				}
				for _, e := range lhs { // a nil range Key or Value hits regRoot's default
					w, i := regRoot(e, names, plain)
					if w == "" {
						continue
					}
					act := "assignment to "
					if addr {
						act, w = "address of ", w+" taken"
					} else if i {
						w += "[i]"
					}
					msgs = append(msgs, fmt.Sprintf("%s:%d: %s%s outside targets/targetstest: use targetstest.With (Code of Code R7)", p.FileName(f), p.Fset.Position(e.Pos()).Line, act, w))
				}
				return true
			})
		}
	}
	sort.Strings(msgs)
	return msgs
}

// TestRegistry runs both guards on the mangosim tree with no allowlist.
func TestRegistry(t *testing.T) {
	tr := loadTree(t, filepath.Join("..", ".."))
	if tr["targets"] == nil || tr["targets/targetstest"] == nil {
		t.Fatalf("registry scan found no targets or targetstest package: the tree is empty or wrong")
	}
	for _, m := range registryViolations(tr) {
		t.Error(m)
	}
}

// TestRegistryScan runs the guards on testdata/registry: one violation per
// case below, and nothing for the clean reads, the All declaration and the
// non-registry writes (a local All, another package's All field).
func TestRegistryScan(t *testing.T) {
	got := registryViolations(loadTree(t, filepath.Join("testdata", "registry")))
	want := []string{
		"prod/a.go:4: go.escoza.com/mangosim/targets/targetstest imported by production code: targetstest is test-only (Code of Code R7); test entries go through targetstest.With in a _test.go file",
		"prod/a.go:6: go.escoza.com/mangosim/targets/targetstest imported by production code: targetstest is test-only (Code of Code R7); test entries go through targetstest.With in a _test.go file",
		"prod/d.go:6: assignment to tgts.All outside targets/targetstest: use targetstest.With (Code of Code R7)",
		"targets/targets.go:6: assignment to All outside targets/targetstest: use targetstest.With (Code of Code R7)",
		"user/b_test.go:10: assignment to targets.All outside targets/targetstest: use targetstest.With (Code of Code R7)",
		"user/b_test.go:11: assignment to targets.All[i] outside targets/targetstest: use targetstest.With (Code of Code R7)",
		"user/b_test.go:12: assignment to targets.All outside targets/targetstest: use targetstest.With (Code of Code R7)",
		"user/b_test.go:13: assignment to targets.All outside targets/targetstest: use targetstest.With (Code of Code R7)",
		"user/b_test.go:14: assignment to targets.All outside targets/targetstest: use targetstest.With (Code of Code R7)",
		"user/b_test.go:15: assignment to targets.All[i] outside targets/targetstest: use targetstest.With (Code of Code R7)",
		"user/b_test.go:16: assignment to targets.All outside targets/targetstest: use targetstest.With (Code of Code R7)",
		"user/b_test.go:16: assignment to targets.All[i] outside targets/targetstest: use targetstest.With (Code of Code R7)",
		"user/b_test.go:18: address of targets.All taken outside targets/targetstest: use targetstest.With (Code of Code R7)",
		"user/b_test.go:18: address of targets.All taken outside targets/targetstest: use targetstest.With (Code of Code R7)",
		"user/b_test.go:27: assignment to targets.All[i] outside targets/targetstest: use targetstest.With (Code of Code R7)",
		"user/b_test.go:6: assignment to targets.All outside targets/targetstest: use targetstest.With (Code of Code R7)",
		"user/b_test.go:7: assignment to targets.All[i] outside targets/targetstest: use targetstest.With (Code of Code R7)",
		"user/b_test.go:8: assignment to targets.All outside targets/targetstest: use targetstest.With (Code of Code R7)",
		"user/b_test.go:9: assignment to targets.All outside targets/targetstest: use targetstest.With (Code of Code R7)",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("violations\n got: %q\nwant: %q", got, want)
	}
}
