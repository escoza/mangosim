package codecheck

// The generated part of TestShapeS (Code of Code B4, §7): every leaf type
// rule S refuses, under every wrapper the walk follows, and the import rows
// of the resolver (dot-import order, the qualifier fallback).

import (
	"strings"
	"testing"
)

// shapeLeaf is one leaf type of the product: a type expression with the
// imports and declarations it needs in the package that holds it.
type shapeLeaf struct {
	name  string // subtest name
	expr  string // the leaf type expression
	imp   string // import specs the leaf needs, one per line, "" for none
	decls string // declarations the leaf needs in its package, "" for none
	why   string // substring of the refusal, "" = the leaf passes
}

// shapeLeaves are the leaves of the product: every kind rule S refuses, and
// clean leaves that must pass under every wrapper.
func shapeLeaves() []shapeLeaf {
	ls := []shapeLeaf{
		{"chan", "chan int", "", "", "a chan type"},
		{"recv-chan", "<-chan int", "", "", "a chan type"},
		{"func", "func()", "", "", "a func type"},
		{"interface", "interface{ M() }", "", "", "an interface type"},
		{"error", "error", "", "", "the type error, an interface type"},
		{"any", "any", "", "", "the type any, an interface type"},
		{"sync-renamed", "s.Mutex", `s "sync"`, "", "the type s.Mutex"},
		{"dot-sync", "Mutex", `. "sync"`, "", "the type Mutex under a dot import of sync"},
		{"dot-atomic", "Value", `. "sync/atomic"`, "", "the type Value under a dot import of sync/atomic"},
		{"struct-unexported", "struct{ X int; y int }", "", "", "field y is unexported"},
		{"struct-bad-field", "struct{ C chan int }", "", "", "field C has a chan type"},
		{"named-unexported", "LeafU", "", "type LeafU struct{ y int }", "field y is unexported"},
		{"named-bad-field", "LeafB", `"sync"`, "type LeafB struct{ Mu sync.Mutex }", "field Mu has the type sync.Mutex"},
		{"generic-instance", "LeafG[int]", "", "type LeafG[K any] struct{ X K }", "a generic instantiation"},
		{"atomic-generic", "atomic.Pointer[int]", `"sync/atomic"`, "", "a generic instantiation"},
		{"unresolved", "Nope", "", "", "the type Nope, which resolves to no declaration"},
		{"clean-int", "int", "", "", ""},
		{"clean-std", "time.Duration", `"time"`, "", ""},
		{"clean-named", "LeafOK", "", "type LeafOK struct{ X int; Y []string }", ""},
	}
	for _, n := range []string{"Mutex", "RWMutex", "WaitGroup", "Once", "Cond", "Map", "Pool", "Locker"} {
		ls = append(ls, shapeLeaf{"sync." + n, "sync." + n, `"sync"`, "", "the type sync." + n})
	}
	for _, n := range []string{"Bool", "Int32", "Int64", "Uint32", "Uint64", "Uintptr", "Value"} {
		ls = append(ls, shapeLeaf{"atomic." + n, "atomic." + n, `"sync/atomic"`, "", "the type atomic." + n})
	}
	return ls
}

// shapeWrapper is one wrapper of the product: field type F of record T in
// package b, the declarations of b, and the files of the module packages c
// and e. The leaf lives in b when cross is false, else in c.
type shapeWrapper struct {
	name  string // subtest name
	cross bool   // the leaf is declared in package c, not in b
	field string // the field list of T, with L for the leaf
	decls string // declarations of the package that holds the leaf, with L for the leaf
	bdecl string // further declarations of b when cross is true
	bimp  string // further import specs of b
}

// shapeWrappers are the walk's paths from a field to a leaf.
var shapeWrappers = []shapeWrapper{
	{name: "direct", field: "X L"},
	{name: "pointer", field: "X *L"},
	{name: "slice", field: "X []L"},
	{name: "array", field: "X [2]L"},
	{name: "map-value", field: "X map[string]L"},
	{name: "map-key", field: "X map[L]bool"},
	{name: "paren", field: "X (L)"},
	{name: "pointer-paren", field: "X *([]L)"},
	{name: "struct-literal", field: "X struct{ F L }"},
	{name: "named-type", field: "X W1", decls: "type W1 L"},
	{name: "named-struct", field: "X W1", decls: "type W1 struct{ F L }"},
	{name: "named-struct-depth-2", field: "X *W2", decls: "type W2 struct{ F []W1 }\ntype W1 struct{ F L }"},
	{name: "alias", field: "X W1", decls: "type W1 = L"},
	{name: "alias-chain", field: "X W1", decls: "type W1 = W2\ntype W2 = W3\ntype W3 = L"},
	{name: "embedded-struct", field: "W1", decls: "type W1 struct{ F L }"},
	{name: "embedded-alias", field: "*W1", decls: "type W1 = L"},
	{name: "other-named-type", cross: true, field: "X c.W", decls: "type W L"},
	{name: "other-alias", cross: true, field: "X c.W", decls: "type W = L"},
	{name: "other-alias-chain", cross: true, field: "X []c.W", decls: "type W = V\ntype V = L"},
	{name: "other-named-struct-depth-1", cross: true, field: "X c.W", decls: "type W struct{ F L }"},
	{name: "other-named-struct-depth-2", cross: true, field: "X *e.W", decls: "type V struct{ F L }",
		bimp: `"go.escoza.com/mangosim/e"`},
	{name: "other-named-struct-depth-2-same", cross: true, field: "X c.W", decls: "type W struct{ F map[int]V }\ntype V struct{ F L }"},
	{name: "other-under-import-name", cross: true, field: "X k.W", decls: "type W struct{ F L }",
		bimp: `k "go.escoza.com/mangosim/c"`},
	{name: "other-dot-import", cross: true, field: "X W", decls: "type W struct{ F L }",
		bimp: `. "go.escoza.com/mangosim/c"`},
	{name: "local-alias-of-other", cross: true, field: "X A", decls: "type W struct{ F L }",
		bdecl: "type A = c.W"},
	{name: "local-named-of-other", cross: true, field: "X A", decls: "type W = L",
		bdecl: "type A c.W"},
}

// importBlock returns an import declaration of the specs, one per line.
func importBlock(specs ...string) string {
	var lines []string
	for _, s := range specs {
		for _, l := range strings.Split(s, "\n") {
			if l != "" {
				lines = append(lines, "\t"+l)
			}
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "import (\n" + strings.Join(lines, "\n") + "\n)\n"
}

// shapeProductFiles returns the module files of one cell of the product.
func shapeProductFiles(l shapeLeaf, w shapeWrapper) map[string]string {
	// "L" occurs in no wrapper's own names, so it marks the leaf.
	sub := func(s string) string { return strings.ReplaceAll(s, "L", l.expr) }
	field, decls := sub(w.field), sub(w.decls)
	files := map[string]string{}
	bimp := []string{w.bimp}
	bdecls := []string{w.bdecl}
	if w.cross {
		files["c/c.go"] = "package c\n\n" + importBlock(l.imp) + "\n" + l.decls + "\n" + decls + "\n"
		files["e/e.go"] = "package e\n\nimport \"go.escoza.com/mangosim/c\"\n\ntype W struct{ F c.V }\n"
		if w.bimp == "" {
			bimp = append(bimp, `"go.escoza.com/mangosim/c"`)
		}
	} else {
		bimp = append(bimp, l.imp)
		bdecls = append(bdecls, l.decls, decls)
	}
	files["b/b.go"] = "package b\n\n" + importBlock(bimp...) + "\n" + strings.Join(bdecls, "\n") +
		"\n\ntype T struct{ " + field + " }\n\nfunc (T) M() {}\n"
	return files
}

// testShapeSProduct crosses every leaf with every wrapper: a refused leaf is
// refused for its own reason under every wrapper, and a clean leaf passes
// under every wrapper (so the wrapper itself is a path S accepts).
func testShapeSProduct(t *testing.T) {
	n := 0
	for _, w := range shapeWrappers {
		for _, l := range shapeLeaves() {
			n++
			t.Run(w.name+"/"+l.name, func(t *testing.T) {
				files := shapeProductFiles(l, w)
				got := shapeS(fixtureTree(t, files), "b", "T")
				if l.why == "" && got != "" || l.why != "" && !strings.Contains(got, l.why) {
					t.Errorf("shapeS = %q, want %q\nfiles: %q", got, l.why, files)
				}
			})
		}
	}
	if want := len(shapeWrappers) * len(shapeLeaves()); n != want || n < 26*34 {
		t.Errorf("product has %d cells, want %d (at least 26 wrappers x 34 leaves)", n, want)
	}
}

// testShapeSImports pins the resolver's import paths: the order of dot
// imports, and the fallback for a qualifier no import names.
func testShapeSImports(t *testing.T) {
	c := "package c\n\nimport \"sync\"\n\ntype P struct{ Mu sync.Mutex }\n"
	tests := []struct {
		name, imp, field, fail string
	}{
		{"std dot import before sync", ". \"time\"\n. \"sync\"", "X Mutex", "the type Mutex under a dot import of sync"},
		{"sync dot import before std", ". \"sync\"\n. \"time\"", "X Mutex", "the type Mutex under a dot import of sync"},
		{"std dot import before sync/atomic", ". \"time\"\n. \"sync/atomic\"", "X *Int64", "the type Int64 under a dot import of sync/atomic"},
		{"sync/atomic dot import before std", ". \"sync/atomic\"\n. \"time\"", "X *Int64", "the type Int64 under a dot import of sync/atomic"},
		{"std dot import before a module dot import", ". \"time\"\n. \"go.escoza.com/mangosim/c\"", "X P", "the type c.P, whose field Mu"},
		{"module dot import before std", ". \"go.escoza.com/mangosim/c\"\n. \"time\"", "X P", "the type c.P, whose field Mu"},
		{"two std dot imports, opaque", ". \"time\"\n. \"net/netip\"", "X Duration", ""},
		{"std dot import, unexported name", ". \"time\"", "X duration", "the type duration, which resolves to no declaration"},
		// The fallback: an unknown qualifier is opaque only in a file with an
		// unnamed import from outside the module that is not sync or
		// sync/atomic (each conjunct false in turn).
		{"unknown qualifier, no imports", "", "X q.Y", "whose qualifier q is no import"},
		{"unknown qualifier, unnamed std import is opaque", "\"time\"", "X q.Y", ""},
		{"unknown qualifier, std import under a name", "tm \"time\"", "X q.Y", "whose qualifier q is no import"},
		{"unknown qualifier, std dot import", ". \"time\"", "X q.Y", "whose qualifier q is no import"},
		{"unknown qualifier, blank std import", "_ \"time\"", "X q.Y", "whose qualifier q is no import"},
		{"unknown qualifier, module import", "\"go.escoza.com/mangosim/c\"", "X q.Y", "whose qualifier q is no import"},
		{"unknown qualifier, sync import", "\"sync\"", "X q.Y", "whose qualifier q is no import"},
		{"unknown qualifier, sync/atomic import", "\"sync/atomic\"", "X q.Y", "whose qualifier q is no import"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := map[string]string{
				"c/c.go": c,
				"b/b.go": "package b\n\n" + importBlock(tt.imp) + "\ntype T struct{ " + tt.field + " }\n\nfunc (T) M() {}\n",
			}
			got := shapeS(fixtureTree(t, files), "b", "T")
			if tt.fail == "" && got != "" || tt.fail != "" && !strings.Contains(got, tt.fail) {
				t.Errorf("shapeS = %q, want %q", got, tt.fail)
			}
		})
	}
}
