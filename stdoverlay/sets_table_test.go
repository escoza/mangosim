package stdoverlay

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestSetsTable pins the registry (A2, A3): Sets lists every Set value
// declared in the package and every _overlay/<name> directory exactly once,
// names are unique and non-empty, and the order is the golden one (cmd/mangosim
// iterates it; the former init() registry produced this order).
func TestSetsTable(t *testing.T) {
	golden := []string{"fastpath", "net", "exec", "sched", "syscall", "yield", "leak", "cleanup"}
	var got []string
	seen := map[string]bool{}
	for _, s := range Sets {
		if s.Name == "" || s.Desc == "" {
			t.Errorf("set %+v: empty Name or Desc", s)
		}
		if seen[s.Name] {
			t.Errorf("duplicate set name %q", s.Name)
		}
		seen[s.Name] = true
		got = append(got, s.Name)
	}
	if !slices.Equal(got, golden) {
		t.Errorf("Sets order = %v, want %v (append only; update the golden list with the new line)", got, golden)
	}

	// Every `var X = Set{Name: "n", …}` in the package source is in Sets.
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(fi fs.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	declared := map[string]bool{}
	for _, pkg := range pkgs {
		for fname, f := range pkg.Files {
			for _, d := range f.Decls {
				gd, ok := d.(*ast.GenDecl)
				if !ok || gd.Tok != token.VAR {
					continue
				}
				for _, sp := range gd.Specs {
					vs := sp.(*ast.ValueSpec)
					for _, v := range vs.Values {
						cl, ok := v.(*ast.CompositeLit)
						if !ok {
							continue
						}
						if id, ok := cl.Type.(*ast.Ident); !ok || id.Name != "Set" {
							continue
						}
						for _, el := range cl.Elts {
							kv, ok := el.(*ast.KeyValueExpr)
							if !ok || kv.Key.(*ast.Ident).Name != "Name" {
								continue
							}
							n, err := strconv.Unquote(kv.Value.(*ast.BasicLit).Value)
							if err != nil {
								t.Fatal(err)
							}
							declared[n] = true
							if !seen[n] {
								t.Errorf("%s declares set %q (var %s), which is not in Sets", fname, n, vs.Names[0].Name)
							}
						}
					}
				}
			}
		}
	}
	for n := range seen {
		if !declared[n] {
			t.Errorf("Sets has %q, which no var declaration of the package defines", n)
		}
	}

	// Every embedded _overlay/<name> directory belongs to a set in Sets.
	ents, err := fs.ReadDir(files, "_overlay")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if !seen[e.Name()] {
			t.Errorf("_overlay/%s has no set in Sets", e.Name())
		}
	}
	if len(ents) != len(Sets) {
		t.Errorf("_overlay has %d directories, Sets has %d entries", len(ents), len(Sets))
	}
}
