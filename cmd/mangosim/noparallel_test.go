package main

// The guard for code-of-code R27 in this package: no test here may call
// t.Parallel while execRuns (exec_shrink.go) is one package-wide counter
// that cmd_small_bughunt_test.go reads as a per-call delta. A parallel
// sibling would run a guest between the two Loads and make that delta count
// someone else's runs, so the budget check would pass or fail by luck.
//
// The scan is over the parsed AST, not the source text: a comment, a string
// literal or an identifier named Parallel is not a use, and a method value
// (f := t.Parallel) is one. The test's own table holds t.Parallel() inside
// strings on purpose; it must not flag itself.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// parallelUses returns the "<file>:<line>" of every use of a method named
// Parallel in f, in source order. A call (t.Parallel()) and a method value
// (f := t.Parallel) are both *ast.SelectorExpr, so both are found.
func parallelUses(fset *token.FileSet, f *ast.File) []string {
	var uses []string
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Parallel" {
			return true
		}
		pos := fset.Position(sel.Sel.Pos())
		uses = append(uses, fmt.Sprintf("%s:%d", pos.Filename, pos.Line))
		return true
	})
	return uses
}

// TestNoParallelInPackage fails on a t.Parallel in any test file of this
// package. The directory scan is the pattern target_test.go uses: testdata/
// is a directory, so it is skipped, and only *_test.go files are read. The
// scanned count must equal the *_test.go glob, so a walk that skips a file
// fails.
func TestNoParallelInPackage(t *testing.T) {
	const dir = "."
	fset := token.NewFileSet()
	dirents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	scanned := 0
	for _, e := range dirents {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		scanned++
		for _, use := range parallelUses(fset, f) {
			t.Errorf("%s: t.Parallel in a cmd/mangosim test: execRuns (exec_shrink.go) is one package counter that cmd_small_bughunt_test.go reads as a delta, so it counts only this test's guest runs while no test runs in parallel; make that count per test before turning t.Parallel on (code-of-code R27)", use)
		}
	}
	t.Logf("scanned %d _test.go files in %s", scanned, dir)
	if scanned == 0 {
		t.Fatalf("scanned no _test.go files in %s", dir)
	}
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	if scanned != len(files) {
		t.Fatalf("scanned %d _test.go files, the directory has %d: the walk skipped a file", scanned, len(files))
	}
}

// TestParallelUses pins what the guard counts. Each row is one wrong matcher
// it must not be: a matcher that never fires (call, subtest), a text grep
// (line comment, block comment, string, raw string), a call-only matcher
// (method value), a first-hit-only matcher (two uses) and an *ast.Ident
// matcher (bare ident).
func TestParallelUses(t *testing.T) {
	cases := []struct {
		name string
		body string
		want []string
	}{
		{name: "call", body: "func TestA(t *testing.T) {\n\tt.Parallel()\n}\n", want: []string{"x_test.go:4"}},
		{name: "subtest", body: "func TestA(t *testing.T) {\n\tt.Run(\"s\", func(t *testing.T) {\n\t\tt.Parallel()\n\t})\n}\n", want: []string{"x_test.go:5"}},
		{name: "other receiver", body: "func TestA(tt *testing.T) {\n\ttt.Parallel()\n}\n", want: []string{"x_test.go:4"}},
		{name: "method value", body: "func TestA(t *testing.T) {\n\tf := t.Parallel\n\tf()\n}\n", want: []string{"x_test.go:4"}},
		{name: "two uses", body: "func TestA(t *testing.T) {\n\tt.Parallel()\n\tt.Parallel()\n}\n", want: []string{"x_test.go:4", "x_test.go:5"}},
		{name: "line comment", body: "// t.Parallel()\nfunc TestA(t *testing.T) {}\n"},
		{name: "block comment", body: "/* t.Parallel() */\nfunc TestA(t *testing.T) {}\n"},
		{name: "string", body: "var s = \"t.Parallel()\"\n"},
		{name: "raw string", body: "var s = `t.Parallel()`\n"},
		{name: "bare ident", body: "func Parallel() {}\nfunc TestA(t *testing.T) { Parallel() }\n"},
		{name: "empty", body: "var _ = testing.T{}\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "x_test.go", "package p\nimport \"testing\"\n"+c.body, 0)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			got := parallelUses(fset, f)
			if !(len(got) == 0 && len(c.want) == 0) && !slices.Equal(got, c.want) {
				t.Errorf("parallelUses = %q, want %q", got, c.want)
			}
		})
	}
}
