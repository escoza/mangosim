package compat_test

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// sameFunc is goFunc on both sides with the absence made an error: nil is
// not "equal", it is "not there". TestReachFixGPins compares the added
// xruntime_wasip1.go's Parallelism with upstream's, and neither file having
// the function must fail, not pass as bytes.Equal(nil, nil) did.
func sameFunc(up, ov []byte, name string) error {
	uf, of := goFunc(up, name), goFunc(ov, name)
	if len(uf) == 0 || len(of) == 0 {
		switch {
		case len(uf) == 0 && len(of) == 0:
			return fmt.Errorf("%s not found in upstream or overlay", name)
		case len(uf) == 0:
			return fmt.Errorf("%s not found in upstream", name)
		default:
			return fmt.Errorf("%s not found in overlay", name)
		}
	}
	if !bytes.Equal(uf, of) {
		return fmt.Errorf("%s differs:\n--- upstream:\n%s\n--- overlay:\n%s", name, uf, of)
	}
	return nil
}

// xruntimeWasip1Shape is the problems in src, the added
// _overlay/<theinePath>@v0.6.2/internal/xruntime/xruntime_wasip1.go, when it
// is read as the entry's Note describes it: one //go:build wasip1 line,
// package xruntime, and exactly, in order, import "runtime", const
// CacheLineSize = 64 and func Parallelism. The guest run cannot see the
// constant's value or an extra declaration, so the shape is pinned here.
func xruntimeWasip1Shape(src []byte) []string {
	var probs []string
	var builds []string
	for _, l := range strings.Split(string(src), "\n") {
		if strings.HasPrefix(l, "//go:build") {
			builds = append(builds, l)
		}
	}
	if len(builds) != 1 || builds[0] != "//go:build wasip1" {
		probs = append(probs, fmt.Sprintf("build constraint: %d lines %q, want exactly %q", len(builds), builds, "//go:build wasip1"))
	}
	f, err := parser.ParseFile(token.NewFileSet(), "xruntime_wasip1.go", src, parser.ParseComments)
	if err != nil {
		return append(probs, "parse: "+err.Error())
	}
	if f.Name.Name != "xruntime" {
		probs = append(probs, fmt.Sprintf("package %s, want xruntime", f.Name.Name))
	}
	if len(f.Imports) != 1 || f.Imports[0].Path.Value != strconv.Quote("runtime") {
		probs = append(probs, fmt.Sprintf("import: %v, want exactly \"runtime\"", importPaths(f)))
	}
	i := 0
	decls := f.Decls
	if i < len(decls) && isImportDecl(decls[i]) {
		i++
	} else {
		probs = append(probs, "import: the first declaration is not an import")
	}
	if i < len(decls) && isConstDecl(decls[i]) {
		if p := cacheLineSizeProblem(decls[i]); p != "" {
			probs = append(probs, p)
		}
		i++
	} else {
		probs = append(probs, "CacheLineSize: no const declaration")
	}
	if i < len(decls) && isParallelismFunc(decls[i]) {
		if p := parallelismProblem(decls[i]); p != "" {
			probs = append(probs, p)
		}
		i++
	} else {
		probs = append(probs, "Parallelism: no top-level function")
	}
	if len(decls) > i {
		for _, d := range decls[i:] {
			probs = append(probs, fmt.Sprintf("%s: extra top-level declaration", declName(d)))
		}
	}
	return probs
}

func isImportDecl(d ast.Decl) bool {
	gd, ok := d.(*ast.GenDecl)
	return ok && gd.Tok == token.IMPORT
}

func isConstDecl(d ast.Decl) bool {
	gd, ok := d.(*ast.GenDecl)
	return ok && gd.Tok == token.CONST
}

func isParallelismFunc(d ast.Decl) bool {
	fd, ok := d.(*ast.FuncDecl)
	return ok && fd.Name.Name == "Parallelism"
}

func importPaths(f *ast.File) []string {
	var paths []string
	for _, im := range f.Imports {
		if p, err := strconv.Unquote(im.Path.Value); err == nil {
			paths = append(paths, p)
		} else {
			paths = append(paths, im.Path.Value)
		}
	}
	return paths
}

// cacheLineSizeProblem is the problem with d as the one constant, or "".
func cacheLineSizeProblem(d ast.Decl) string {
	gd := d.(*ast.GenDecl)
	if len(gd.Specs) != 1 {
		return fmt.Sprintf("CacheLineSize: %d const specs, want exactly one", len(gd.Specs))
	}
	vs, ok := gd.Specs[0].(*ast.ValueSpec)
	if !ok {
		return "CacheLineSize: the const spec is not a value spec"
	}
	var names []string
	for _, n := range vs.Names {
		names = append(names, n.Name)
	}
	if len(vs.Names) != 1 || vs.Names[0].Name != "CacheLineSize" {
		return fmt.Sprintf("CacheLineSize: const names %v, want exactly CacheLineSize", names)
	}
	if vs.Type != nil {
		return fmt.Sprintf("CacheLineSize: has type %s, want the literal 64", exprText(vs.Type))
	}
	if len(vs.Values) != 1 {
		return fmt.Sprintf("CacheLineSize: %d values, want the literal 64", len(vs.Values))
	}
	bl, ok := vs.Values[0].(*ast.BasicLit)
	if !ok || bl.Kind != token.INT || bl.Value != "64" {
		return fmt.Sprintf("CacheLineSize: value %s, want the literal 64", exprText(vs.Values[0]))
	}
	return ""
}

// parallelismProblem is the problem with d as the one function, or "".
func parallelismProblem(d ast.Decl) string {
	fd := d.(*ast.FuncDecl)
	if fd.Recv != nil {
		return "Parallelism: has a receiver, want a top-level function"
	}
	return ""
}

// exprText is a declaration value's source text, for a problem message.
func exprText(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.BasicLit:
		return e.Value
	case *ast.Ident:
		return e.Name
	}
	return fmt.Sprintf("%T", e)
}

// declName is an extra top-level declaration's name, for a problem message.
func declName(d ast.Decl) string {
	switch d := d.(type) {
	case *ast.FuncDecl:
		return d.Name.Name
	case *ast.GenDecl:
		if d.Tok == token.IMPORT {
			return "import"
		}
		if len(d.Specs) > 0 {
			switch s := d.Specs[0].(type) {
			case *ast.ValueSpec:
				if len(s.Names) > 0 {
					return s.Names[0].Name
				}
			case *ast.TypeSpec:
				return s.Name.Name
			}
		}
	}
	return "declaration"
}

// parallelismFunc is the body of the added file's Parallelism, the part the
// theine-go entry claims is upstream's verbatim.
const parallelismFunc = `// Parallelism returns the maximum possible number of concurrently running goroutines.
func Parallelism() uint32 {
	maxProcs := uint32(runtime.GOMAXPROCS(0))
	numCPU := uint32(runtime.NumCPU())
	if maxProcs < numCPU {
		return maxProcs
	}
	return numCPU
}
`

// goodXruntimeWasip1 is a short copy of the added file's shape, without the
// licence and comment blocks.
const goodXruntimeWasip1 = `//go:build wasip1

package xruntime

import "runtime"

// CacheLineSize is useful for preventing false sharing.
const CacheLineSize = 64

` + parallelismFunc

// TestXruntimeWasip1Shape plants one wrong shape of the added file per row
// and wants the named problem; the good row wants none.
func TestXruntimeWasip1Shape(t *testing.T) {
	rows := []struct {
		name string
		src  string
		want string
	}{
		{"good", goodXruntimeWasip1, ""},
		{"CacheLineSize 32", strings.Replace(goodXruntimeWasip1, "const CacheLineSize = 64", "const CacheLineSize = 32", 1), "CacheLineSize"},
		{"extra func", goodXruntimeWasip1 + "\nfunc Extra() uint32 { return 0 }\n", "Extra"},
		{"extra var", goodXruntimeWasip1 + "\nvar X = 1\n", "X"},
		{"second import", strings.Replace(goodXruntimeWasip1, "import \"runtime\"", "import (\n\t\"runtime\"\n\t\"os\"\n)", 1), "import"},
		{"constraint || js", strings.Replace(goodXruntimeWasip1, "//go:build wasip1", "//go:build wasip1 || js", 1), "build constraint"},
		{"no constraint", strings.Replace(goodXruntimeWasip1, "//go:build wasip1\n", "", 1), "build constraint"},
		{"two constraints", strings.Replace(goodXruntimeWasip1, "//go:build wasip1\n", "//go:build wasip1\n//go:build wasip1\n", 1), "build constraint"},
		{"no Parallelism", strings.Replace(goodXruntimeWasip1, parallelismFunc, "", 1), "Parallelism"},
		{"two const names", strings.Replace(goodXruntimeWasip1, "const CacheLineSize = 64", "const CacheLineSize, Other = 64, 1", 1), "CacheLineSize"},
		{"grouped const, second spec", strings.Replace(goodXruntimeWasip1, "const CacheLineSize = 64", "const (\n\tCacheLineSize = 64\n\tOther = 1\n)", 1), "CacheLineSize"},
		{"two const names, one value", strings.Replace(goodXruntimeWasip1, "const CacheLineSize = 64", "const CacheLineSize, Other = 64", 1), "CacheLineSize"},
		{"wrong import", strings.Replace(goodXruntimeWasip1, "import \"runtime\"", "import \"os\"", 1), "import"},
		{"receiver", strings.Replace(goodXruntimeWasip1, "func Parallelism() uint32 {", "func (r *Recv) Parallelism() uint32 {", 1), "receiver"},
		{"renamed Parallelism", strings.Replace(goodXruntimeWasip1, "func Parallelism() uint32 {", "func ParallelismX() uint32 {", 1), "Parallelism"},
		{"var for const", strings.Replace(goodXruntimeWasip1, "const CacheLineSize = 64", "var CacheLineSize = 64", 1), "CacheLineSize"},
		{"typed const", strings.Replace(goodXruntimeWasip1, "const CacheLineSize = 64", "const CacheLineSize uint8 = 64", 1), "CacheLineSize"},
		{"syntax error", goodXruntimeWasip1 + "\nfunc Broken( {\n", "parse"},
		{"package other", strings.Replace(goodXruntimeWasip1, "package xruntime", "package other", 1), "package"},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			probs := xruntimeWasip1Shape([]byte(r.src))
			if r.want == "" {
				if len(probs) != 0 {
					t.Fatalf("problems in the good source: %v", probs)
				}
				return
			}
			for _, p := range probs {
				if strings.Contains(p, r.want) {
					return
				}
			}
			t.Fatalf("no problem holds %q: %v", r.want, probs)
		})
	}
}

// TestXruntimeWasip1File pins the checked-in added file's shape: the guest
// run cannot see CacheLineSize's value or a declaration added after
// Parallelism.
func TestXruntimeWasip1File(t *testing.T) {
	const wasip1File = "internal/xruntime/xruntime_wasip1.go"
	src, err := os.ReadFile(filepath.Join("_overlay", theinePath+"@v0.6.2", filepath.FromSlash(wasip1File)))
	if err != nil {
		t.Fatal(err)
	}
	if probs := xruntimeWasip1Shape(src); len(probs) != 0 {
		t.Fatalf("%s: %v", wasip1File, probs)
	}
}

// TestSameFunc is the five cases of sameFunc: equal, absent from both, absent
// from one side, and different bodies.
func TestSameFunc(t *testing.T) {
	one := "func Parallelism() uint32 {\n\treturn 1\n}\n"
	two := "func Parallelism() uint32 {\n\treturn 2\n}\n"
	none := "package x\n"
	rows := []struct {
		name string
		up   string
		ov   string
		want string
	}{
		{"equal", one, one, ""},
		{"neither", none, none, "not found in upstream or overlay"},
		{"only upstream", one, none, "not found"},
		{"only overlay", none, one, "not found"},
		{"bodies differ", one, two, "differ"},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			err := sameFunc([]byte(r.up), []byte(r.ov), "Parallelism")
			if r.want == "" {
				if err != nil {
					t.Fatalf("error %q, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("nil error, want one holding %q", r.want)
			}
			if !strings.Contains(err.Error(), r.want) {
				t.Fatalf("error %q does not hold %q", err, r.want)
			}
		})
	}
}
