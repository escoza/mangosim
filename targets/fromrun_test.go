package targets

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// outcomeLits lists, as "file:line:col", every place src builds a
// shard.Outcome itself (a composite literal or new()) instead of through
// shard.FromRun, under the name the file imports shard as.
func outcomeLits(t *testing.T, name, src string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	pkg := ""
	for _, im := range f.Imports {
		if p, _ := strconv.Unquote(im.Path.Value); p == "go.escoza.com/mangosim/shard" {
			pkg = "shard"
			if im.Name != nil {
				pkg = im.Name.Name
			}
		}
	}
	isOutcome := func(e ast.Expr) bool {
		sel, ok := e.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Outcome" {
			return false
		}
		id, ok := sel.X.(*ast.Ident)
		return ok && pkg != "" && id.Name == pkg
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CompositeLit:
			if isOutcome(x.Type) {
				out = append(out, fset.Position(x.Pos()).String())
			}
		case *ast.CallExpr:
			if fn, ok := x.Fun.(*ast.Ident); ok && fn.Name == "new" && len(x.Args) == 1 && isOutcome(x.Args[0]) {
				out = append(out, fset.Position(x.Pos()).String())
			}
		}
		return true
	})
	return out
}

// TestTargetsBuildOutcomeThroughFromRun: no non-test file under targets/
// builds a shard.Outcome itself. shard.FromRun is the one constructor that
// carries the run's host bounds (the -mem cap) to the runner's seal, so a
// target that wrote a literal could record a capped seed as clean.
func TestTargetsBuildOutcomeThroughFromRun(t *testing.T) {
	n := 0
	err := filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "testdata" {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		n++
		for _, l := range outcomeLits(t, p, string(b)) {
			t.Errorf("a shard.Outcome built outside shard.FromRun: %s", l)
		}
		return nil
	})
	if err != nil || n < 4 {
		t.Fatalf("walked %d files (want at least the 4 target.go): %v", n, err)
	}
	planted := "package p\nimport sh \"go.escoza.com/mangosim/shard\"\nvar a = &sh.Outcome{}\nvar b = sh.Outcome{Bad: true}\nvar c = new(sh.Outcome)\nvar d = sh.FromRun(nil)\nvar e = shard.Outcome{}\n"
	if got := outcomeLits(t, "planted.go", planted); len(got) != 3 {
		t.Errorf("planted source: found %q, want the two sh literals and the new()", got)
	}
}
