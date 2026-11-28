package codecheck

// Tests of the type classification in concretedeps_test.go (Code of Code B1,
// B4): the records list, shape rule S, the stable-target exemption, the
// closed table of public rows, and the naming rule for the list files of
// this package.

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestShapeS pins rule S on one struct per row: the walk over a field's type
// resolves the module's named types and aliases (same package, other
// packages, dot imports) at any depth, and reaches no unexported field and no
// chan, func, interface, sync or sync/atomic type; the standard library and
// packages outside the module are opaque.
func TestShapeS(t *testing.T) {
	tests := []struct {
		name string
		src  string // declarations of package b after the imports; T is the type judged
		imp  string // import block of the file, "" for none
		fail string // substring of the reason, "" = passes
	}{
		{"exported fields pass", "type T struct{ X int; Y []string; Z map[string]*int; A [3]uint8; P (*bool) }", "", ""},
		{"func field", "type T struct{ F func() }", "", "field F has a func type"},
		{"interface field", "type T struct{ I interface{ M() } }", "", "field I has an interface type"},
		{"error field", "type T struct{ E error }", "", "field E has the type error, an interface type"},
		{"any field", "type T struct{ A []any }", "", "field A has the type any, an interface type"},
		{"named chan", "type C chan int\ntype T struct{ X C }", "", "field X has the type b.C, which is a chan type"},
		{"alias of sync.Mutex", "type M = sync.Mutex\ntype T struct{ X M }", `import "sync"`, "field X has the type b.M, which is the type sync.Mutex"},
		{"defined from sync.Mutex", "type M sync.Mutex\ntype T struct{ X M }", `import "sync"`, "field X has the type b.M, which is the type sync.Mutex"},
		{"dot import of sync", "type T struct{ X Mutex }", `import . "sync"`, "field X has the type Mutex under a dot import of sync"},
		{"dot import of sync/atomic", "type T struct{ X *Int64 }", `import . "sync/atomic"`, "field X has the type Int64 under a dot import of sync/atomic"},
		{"dot import of sync, a basic type passes", "type T struct{ X int }", `import . "sync"`, ""},
		{"dot import of another std package is opaque", "type T struct{ X Duration }", `import . "time"`, ""},
		{"unexported named struct", "type in struct{ y int }\ntype T struct{ X in }", "", "field X has the type b.in, whose field y is unexported"},
		{"pointer to an exported struct with a mutex", "type In struct{ mu sync.Mutex }\ntype T struct{ X *In }", `import "sync"`, "field X has the type b.In, whose field mu is unexported"},
		{"named struct two levels down", "type A struct{ B []B }\ntype B struct{ C map[int]C }\ntype C struct{ Ch chan int }\ntype T struct{ X A }", "", "whose field Ch has a chan type"},
		{"exported named struct passes", "type In struct{ Y int; Z *In }\ntype T struct{ X In; P *T }", "", ""},
		{"named basic type passes", "type D int\ntype L = []D\ntype T struct{ X D; Y L }", "", ""},
		{"standard library types are opaque", "type T struct{ X time.Time; Y rand.Rand }", "import (\n\t\"math/rand/v2\"\n\t\"time\"\n)", ""},
		{"generic instantiation", "type G[K any] struct{ X K }\ntype T struct{ X G[int] }", "", "field X has a generic instantiation"},
		{"generic record", "type T[K any] struct{ X K }", "", "T is generic"},
		{"unresolved name", "type T struct{ X Nope }", "", "field X has the type Nope, which resolves to no declaration"},
		{"qualifier with no import", "type T struct{ X q.Y }", "", "field X has the type q.Y, whose qualifier q is no import"},
		{"no fields pass", "type T struct{}", "", ""},
		{"exported embedded type passes", "type E struct{ X int }\ntype T struct{ E; Y int }", "", ""},
		{"unexported field", "type T struct{ X int; y int }", "", "field y is unexported"},
		{"second name of a field list unexported", "type T struct{ X, y int }", "", "field y is unexported"},
		{"blank field", "type T struct{ X int; _ int }", "", "field _ is unexported"},
		{"embedded unexported type", "type e struct{ X int }\ntype T struct{ e; Y int }", "", "field e is unexported"},
		{"embedded pointer to unexported type", "type e struct{ X int }\ntype T struct{ *e }", "", "field e is unexported"},
		{"nested struct with an unexported field", "type T struct{ X struct{ y int } }", "", "field y is unexported"},
		{"nested struct with exported fields passes", "type T struct{ X struct{ Y int } }", "", ""},
		{"chan field", "type T struct{ C chan int }", "", "field C has a chan type"},
		{"receive-only chan field", "type T struct{ C <-chan int }", "", "field C has a chan type"},
		{"slice of chan", "type T struct{ C []chan int }", "", "field C has a chan type"},
		{"map of chan", "type T struct{ C map[string]chan int }", "", "field C has a chan type"},
		{"func taking a chan", "type T struct{ F func(chan int) }", "", "field F has a func type"},
		{"sync.Mutex field", "type T struct{ Mu sync.Mutex }", `import "sync"`, "field Mu has the type sync.Mutex"},
		{"pointer to sync type", "type T struct{ Mu *sync.RWMutex }", `import "sync"`, "field Mu has the type sync.RWMutex"},
		{"embedded sync.Mutex", "type T struct{ sync.Mutex; X int }", `import "sync"`, "field Mutex has the type sync.Mutex"},
		{"sync under an alias", "type T struct{ Mu s.Mutex }", `import s "sync"`, "field Mu has the type s.Mutex"},
		{"sync/atomic field", "type T struct{ N atomic.Int64 }", `import "sync/atomic"`, "field N has the type atomic.Int64"},
		{"slice of sync.Once", "type T struct{ O []sync.Once }", `import "sync"`, "field O has the type sync.Once"},
		{"package named sync2 passes", "type T struct{ X sync2.Thing }", `import "example.com/sync2"`, ""},
		{"local package aliased sync passes", "type T struct{ X sync.Thing }", `import sync "example.com/notsync"`, ""},
		{"not a struct", "type T int", "", "T is not a struct"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := fixtureTree(t, map[string]string{"b/b.go": "package b\n\n" + tt.imp + "\n\n" + tt.src + "\n\nfunc (T) M() {}\n"})
			got := shapeS(tr, "b", "T")
			if tt.fail == "" && got != "" || tt.fail != "" && !strings.Contains(got, tt.fail) {
				t.Errorf("shapeS = %q, want %q", got, tt.fail)
			}
		})
	}
	tr := fixtureTree(t, map[string]string{
		"b/x.go": "//go:build !wasip1\n\npackage b\n\ntype T struct{ X int }\n\nfunc (T) M() {}\n",
		"b/y.go": "//go:build wasip1\n\npackage b\n\ntype T struct{ x int }\n",
	})
	if got := shapeS(tr, "b", "T"); !strings.Contains(got, "field x is unexported") {
		t.Errorf("one of two build-tagged declarations fails S: shapeS = %q", got)
	}
	tr2 := fixtureTree(t, map[string]string{
		"b/x.go": "//go:build !wasip1\n\npackage b\n\ntype T struct{ x int }\n\nfunc (T) M() {}\n",
		"b/y.go": "//go:build wasip1\n\npackage b\n\ntype T struct{ X int }\n",
	})
	if got := shapeS(tr2, "b", "T"); !strings.Contains(got, "field x is unexported") {
		t.Errorf("the first of two build-tagged declarations fails S: shapeS = %q", got)
	}
	if got := shapeS(tr, "b", "Missing"); !strings.Contains(got, "no struct declaration of Missing") {
		t.Errorf("a missing type: shapeS = %q", got)
	}
	// A followed name with two build-tagged declarations: either one failing
	// fails the record (first-only and last-only walks).
	for _, bad := range []string{"x", "y"} {
		files := map[string]string{"b/t.go": "package b\n\ntype T struct{ X In }\n\nfunc (T) M() {}\n"}
		for _, f := range []string{"x", "y"} {
			field, tag := "Y int", "!wasip1"
			if f == "y" {
				tag = "wasip1"
			}
			if f == bad {
				field = "Y chan int"
			}
			files["b/"+f+".go"] = "//go:build " + tag + "\n\npackage b\n\ntype In struct{ " + field + " }\n"
		}
		if got := shapeS(fixtureTree(t, files), "b", "T"); !strings.Contains(got, "field X has the type b.In, whose field Y has a chan type") {
			t.Errorf("followed In failing in %s.go: shapeS = %q", bad, got)
		}
	}
	if got := shapeS(tr, "nodir", "T"); got != "no directory nodir" {
		t.Errorf("a missing directory: shapeS = %q", got)
	}
	// Names of other packages of the module.
	other := map[string]string{
		"c/c.go": "package c\n\nimport \"sync\"\n\ntype P struct{ Mu sync.Mutex }\n\ntype OK struct{ X int }\n\ntype A = P\n",
		"e/e.go": "package e\n\nimport \"go.escoza.com/mangosim/c\"\n\ntype Deep struct{ X *c.P }\n",
		"v/v.go": "package renamed\n\ntype W struct{ F func() }\n",
	}
	cross := []struct {
		name, imp, src, fail string
	}{
		{"other package's struct with a mutex", `import "go.escoza.com/mangosim/c"`, "type T struct{ X *c.P }", "field X has the type c.P, whose field Mu has the type sync.Mutex"},
		{"other package's alias", `import "go.escoza.com/mangosim/c"`, "type T struct{ X []c.A }", "field X has the type c.A, which is the type c.P, whose field Mu"},
		{"through a third package", `import "go.escoza.com/mangosim/e"`, "type T struct{ X e.Deep }", "field X has the type e.Deep, whose field X has the type c.P"},
		{"under an import name", `import k "go.escoza.com/mangosim/c"`, "type T struct{ X k.P }", "field X has the type c.P"},
		{"package name differs from the directory", `import "go.escoza.com/mangosim/v"`, "type T struct{ X renamed.W }", "field X has the type v.W, whose field F has a func type"},
		{"dot import of a module package", `import . "go.escoza.com/mangosim/c"`, "type T struct{ X P }", "field X has the type c.P"},
		{"other package's clean struct passes", `import "go.escoza.com/mangosim/c"`, "type T struct{ X c.OK }", ""},
		{"module package not in the tree", `import "go.escoza.com/mangosim/gone"`, "type T struct{ X gone.P }", "whose package gone is not in the tree"},
		{"name the package does not declare", `import "go.escoza.com/mangosim/c"`, "type T struct{ X c.Nope }", "which c does not declare"},
	}
	for _, tt := range cross {
		t.Run(tt.name, func(t *testing.T) {
			files := map[string]string{"b/b.go": "package b\n\n" + tt.imp + "\n\n" + tt.src + "\n\nfunc (T) M() {}\n"}
			for k, v := range other {
				files[k] = v
			}
			got := shapeS(fixtureTree(t, files), "b", "T")
			if tt.fail == "" && got != "" || tt.fail != "" && !strings.Contains(got, tt.fail) {
				t.Errorf("shapeS = %q, want %q", got, tt.fail)
			}
		})
	}
	t.Run("product", testShapeSProduct)
	t.Run("imports", testShapeSImports)
}

// TestStableDecls checks the exemption's lookup: exported types of a stable
// package without an Experimental: paragraph, on the TypeSpec or on its
// group; never an unexported type, never a type of another package.
func TestStableDecls(t *testing.T) {
	tr := fixtureTree(t, map[string]string{
		"pub/a.go": "package pub\n\ntype A struct{}\n\n// B is new.\n//\n// Experimental: x.\ntype B struct{}\n\ntype c struct{}\n\n" +
			"// Experimental: the group.\ntype (\n\tD struct{}\n)\n\ntype (\n\t// E is new.\n\t//\n\t// Experimental: x.\n\tE struct{}\n\tF struct{}\n)\n",
		"pub/w.go":   "//go:build wasip1\n\npackage pub\n\n// Experimental: one of two declarations.\ntype G struct{}\n",
		"pub/n.go":   "//go:build !wasip1\n\npackage pub\n\ntype G struct{}\n",
		"pub/m.go":   "//go:build wasip1\n\npackage pub\n\n// Experimental: the first of two declarations.\ntype H struct{}\n",
		"pub/z.go":   "//go:build !wasip1\n\npackage pub\n\ntype H struct{}\n",
		"other/o.go": "package other\n\ntype A struct{}\n",
	})
	got := stableDecls(tr, []string{"pub", "missing"})
	want := map[string]bool{"pub.A": true, "pub.F": true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("stableDecls = %v, want %v", got, want)
	}
}

// depsFixture is the testdata/deps fixture's input with the given records
// and baseline lines.
func depsFixture(t *testing.T, recs, base []reasonLine) depsInput {
	t.Helper()
	in, err := loadDepsInput(t, filepath.Join("testdata", "deps"), recs, base)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// TestDepsStateMatrix runs every cell of {listed in the records, not
// listed} x {passes S, fails S} x {stable, experimental, not public} through
// the fixture (testdata/deps/d names one target per cell) and checks the
// messages about that cell's edge. The other edges of the fixture are in the
// baseline, so only the cell's messages appear.
func TestDepsStateMatrix(t *testing.T) {
	all := depsFixture(t, nil, nil)
	cells := []struct {
		target string
		listed bool
		want   []string // message prefixes, in order; nil = no message
	}{
		{"pub.StableOK", false, nil},
		{"pub.StableBad", false, nil},
		{"pub.StableOK", true, []string{"line 1 of " + depsRecordsFile + " names pub.StableOK, a stable declaration"}},
		{"pub.StableBad", true, []string{"line 1 of " + depsRecordsFile + " names pub.StableBad, a stable declaration"}},
		{"pub.ExpOK", false, []string{"new concrete cross-package dependency d -> pub.ExpOK"}},
		{"pub.ExpOK", true, nil},
		{"pub.ExpBad", false, []string{"new concrete cross-package dependency d -> pub.ExpBad"}},
		{"pub.ExpBad", true, []string{"line 1 of " + depsRecordsFile + ": pub.ExpBad fails shape rule S", "new concrete cross-package dependency d -> pub.ExpBad"}},
		{"b.RecOK", false, []string{"new concrete cross-package dependency d -> b.RecOK"}},
		{"b.RecOK", true, nil},
		{"b.RecBad", false, []string{"new concrete cross-package dependency d -> b.RecBad"}},
		{"b.RecBad", true, []string{"line 1 of " + depsRecordsFile + ": b.RecBad fails shape rule S", "new concrete cross-package dependency d -> b.RecBad"}},
	}
	for _, c := range cells {
		name := c.target
		if c.listed {
			name += "/listed"
		}
		t.Run(name, func(t *testing.T) {
			var base, recs []reasonLine
			for _, e := range all.Found {
				if tgt := edgeTarget(e.Key); tgt != c.target && !all.Stable[tgt] {
					base = append(base, reasonLine{Key: e.Key, Why: "r", Line: 1})
				}
			}
			if c.listed {
				recs = []reasonLine{{Key: c.target, Why: "a record", Line: 1}}
			}
			_, _, msgs := classifyDeps(depsFixture(t, recs, base))
			if len(msgs) != len(c.want) {
				t.Fatalf("msgs = %q, want prefixes %q", msgs, c.want)
			}
			for i, w := range c.want {
				if !strings.HasPrefix(msgs[i], w) {
					t.Errorf("msgs[%d] = %q, want prefix %q", i, msgs[i], w)
				}
			}
		})
	}
}

// TestClassifyDeps checks the records list and the exemption as pure
// functions: duplicates, reasons, stale rows, a row that matches by type name
// only, and baseline rows whose target is exempt.
func TestClassifyDeps(t *testing.T) {
	found := []depEdge{
		{Key: "a -> b.Rec", Pos: "a/a.go:1"},
		{Key: "a -> c.Rec", Pos: "a/a.go:2"},
		{Key: "a -> s.Pub", Pos: "a/a.go:3"},
		{Key: "x -> b.Rec", Pos: "x/x.go:1"},
	}
	stable := map[string]bool{"s.Pub": true}
	base := []reasonLine{{Key: "a -> c.Rec", Why: "r", Line: 1}}
	rec := func(key, why string, line int) reasonLine { return reasonLine{Key: key, Why: why, Line: line} }
	tests := []struct {
		name    string
		recs    []reasonLine
		base    []reasonLine
		shapeS  map[string]string
		want    []string // message prefixes, in order
		counted []string // keys of the counted edges
	}{
		{"one records row covers every importer", []reasonLine{rec("b.Rec", "a record", 1)}, base, nil, nil, []string{"a -> c.Rec"}},
		{"no records: every edge to b.Rec counts", nil, base, nil,
			[]string{"new concrete cross-package dependency a -> b.Rec", "new concrete cross-package dependency x -> b.Rec"},
			[]string{"a -> b.Rec", "a -> c.Rec", "x -> b.Rec"}},
		{"the row names the package: c.Rec stays counted", []reasonLine{rec("b.Rec", "a record", 1)}, nil, nil,
			[]string{"new concrete cross-package dependency a -> c.Rec"}, []string{"a -> c.Rec"}},
		{"type name alone is stale", []reasonLine{rec("Rec", "a record", 1)}, base, nil,
			[]string{"line 1 of " + depsRecordsFile + " is no longer named by any edge", "new concrete cross-package dependency a -> b.Rec", "new concrete cross-package dependency x -> b.Rec"},
			[]string{"a -> b.Rec", "a -> c.Rec", "x -> b.Rec"}},
		{"stale row", []reasonLine{rec("b.Rec", "a record", 1), rec("b.Gone", "a record", 2)}, base, nil,
			[]string{"line 2 of " + depsRecordsFile + " is no longer named by any edge"}, []string{"a -> c.Rec"}},
		{"duplicate row", []reasonLine{rec("b.Rec", "a record", 1), rec("b.Rec", "a record", 2)}, base, nil,
			[]string{"duplicate line 2 in " + depsRecordsFile}, []string{"a -> c.Rec"}},
		{"row without a reason", []reasonLine{rec("b.Rec", "", 1)}, base, nil,
			[]string{"line 1 of " + depsRecordsFile + " needs a reason"}, []string{"a -> c.Rec"}},
		{"row with TODO", []reasonLine{rec("b.Rec", "TODO", 1)}, base, nil,
			[]string{"line 1 of " + depsRecordsFile + " needs a reason"}, []string{"a -> c.Rec"}},
		{"row failing S does not exempt", []reasonLine{rec("b.Rec", "a record", 1)}, base, map[string]string{"b.Rec": "field y is unexported"},
			[]string{"line 1 of " + depsRecordsFile + ": b.Rec fails shape rule S (field y is unexported)", "new concrete cross-package dependency a -> b.Rec", "new concrete cross-package dependency x -> b.Rec"},
			[]string{"a -> b.Rec", "a -> c.Rec", "x -> b.Rec"}},
		{"S of another row does not matter", []reasonLine{rec("b.Rec", "a record", 1)}, base, map[string]string{"c.Rec": "field y is unexported"}, nil, []string{"a -> c.Rec"}},
		{"records row naming a stable target", []reasonLine{rec("b.Rec", "a record", 1), rec("s.Pub", "a record", 2)}, base, nil,
			[]string{"line 2 of " + depsRecordsFile + " names s.Pub, a stable declaration"}, []string{"a -> c.Rec"}},
		{"baseline row for a record target", []reasonLine{rec("b.Rec", "a record", 1)}, append([]reasonLine{rec("a -> b.Rec", "r", 3)}, base...), nil,
			[]string{"baseline edge a -> b.Rec is not counted (its target is a record in " + depsRecordsFile + "): delete line 3"}, []string{"a -> c.Rec"}},
		{"baseline row for a stable target", []reasonLine{rec("b.Rec", "a record", 1)}, append([]reasonLine{rec("a -> s.Pub", "r", 3)}, base...), nil,
			[]string{"baseline edge a -> s.Pub is not counted (its target is a stable declaration of " + compatDoc + "): delete line 3"}, []string{"a -> c.Rec"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			counted, _, msgs := classifyDeps(depsInput{Found: found, Records: tt.recs, Base: tt.base, Stable: stable, ShapeS: tt.shapeS})
			var keys []string
			for _, e := range counted {
				keys = append(keys, e.Key)
			}
			if !reflect.DeepEqual(keys, tt.counted) {
				t.Errorf("counted = %q, want %q", keys, tt.counted)
			}
			if len(msgs) != len(tt.want) {
				t.Fatalf("msgs = %q, want prefixes %q", msgs, tt.want)
			}
			for i, w := range tt.want {
				if !strings.HasPrefix(msgs[i], w) {
					t.Errorf("msgs[%d] = %q, want prefix %q", i, msgs[i], w)
				}
			}
		})
	}
	// The first of duplicate rows is the one kept (and written by -update).
	_, kept, _ := classifyDeps(depsInput{Found: found, Records: []reasonLine{rec("b.Rec", "first", 1), rec("b.Rec", "second", 2)}, Stable: stable})
	if len(kept) != 1 || kept[0].Why != "first" {
		t.Errorf("kept = %+v, want only line 1", kept)
	}
}

// TestRecordsMalformed reads records files through readReasoned: only the
// exact "pkg.Type  # why: reason" row (outer spaces and a CR trimmed)
// exempts the edge; every other shape leaves the edge counted and fails.
func TestRecordsMalformed(t *testing.T) {
	found := []depEdge{{Key: "a -> b.Rec", Pos: "a/a.go:1"}}
	tests := []struct {
		name string
		text string
		ok   bool
	}{
		{"valid", "b.Rec  # why: a record\n", true},
		{"valid after comments and blank lines", "# header\n\n   \nb.Rec  # why: a record\n", true},
		{"CRLF", "b.Rec  # why: a record\r\n", true},
		{"trailing space", "b.Rec  # why: a record   \n", true},
		{"no reason", "b.Rec\n", false},
		{"empty reason", "b.Rec  # why:\n", false},
		{"trailing # comment instead of a reason", "b.Rec  # a record\n", false},
		{"prefix of the type", "b.Re  # why: a record\n", false},
		{"extension of the type", "b.Recs  # why: a record\n", false},
		{"two words", "b.Rec c.Rec  # why: a record\n", false},
		{"an edge key instead of a type", "a -> b.Rec  # why: a record\n", false},
		{"empty file", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), depsRecordsFile)
			if err := os.WriteFile(p, []byte(tt.text), 0o644); err != nil {
				t.Fatal(err)
			}
			counted, _, msgs := classifyDeps(depsInput{Found: found, Records: readReasoned(t, p)})
			if ok := len(msgs) == 0 && len(counted) == 0; ok != tt.ok {
				t.Errorf("ok = %v, want %v: counted %v, msgs %q", ok, tt.ok, counted, msgs)
			}
		})
	}
}

// TestConcreteDepsPublic checks concrete_deps_baseline.txt against the
// closed table publicRows: no row has a package of the docs' package table on
// either side, except the table's rows.
func TestConcreteDepsPublic(t *testing.T) {
	reportPublic(t, filepath.Join("..", ".."), depsBaselineFile, publicRows)
}

// reportPublic reports on t each message of checkPublic for the baseline
// file baseFile, the package table of root's compatDoc and the table
// allowed.
func reportPublic(t testing.TB, root, baseFile string, allowed map[string]string) {
	t.Helper()
	md, err := os.ReadFile(filepath.Join(root, compatDoc))
	if err != nil {
		t.Fatal(err)
	}
	pkgs, err := stablePackages(string(md))
	if err != nil {
		t.Fatal(err)
	}
	public := map[string]bool{}
	for _, p := range pkgs {
		public[p] = true
	}
	for _, m := range checkPublic(readReasoned(t, baseFile), public, allowed) {
		t.Error(m)
	}
}

// recordTB records what a report function reports with Error, so a fixture
// test pins the report loop of a real-tree test.
type recordTB struct {
	testing.TB
	msgs []string // each Error call's message
}

// Error records the message instead of failing the test.
func (r *recordTB) Error(args ...any) { r.msgs = append(r.msgs, fmt.Sprint(args...)) }

// TestReportLoops pins the report loops of TestConcreteDeps,
// TestConcreteDepsPublic and TestBaselineFilesClassified: on a fixture with
// one planted violation each reports exactly that message, and on a clean
// fixture nothing.
func TestReportLoops(t *testing.T) {
	dir := t.TempDir()
	write := func(name, s string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	root := filepath.Join("testdata", "deps")
	recs := write("recs.txt", "b.RecOK  # why: r\n")
	rest := "c -> b.Other  # why: r\nd -> b.RecBad  # why: r\nd -> pub.ExpBad  # why: r\nd -> pub.ExpOK  # why: r\n"
	clean := write("clean.txt", "a -> b.Svc  # why: r\n"+rest)
	missing := write("missing.txt", rest)
	stray := t.TempDir()
	for _, n := range []string{"a.go", "x.txt"} {
		if err := os.WriteFile(filepath.Join(stray, n), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	public := write("public.txt", "a -> b.Svc  # why: r\nd -> pub.ExpOK  # why: r\n")
	tests := []struct {
		name string
		run  func(r *recordTB)
		want string // prefix of the one message; "" = none
	}{
		{"deps clean", func(r *recordTB) { reportDeps(r, root, recs, clean, false, false) }, ""},
		{"deps new edge", func(r *recordTB) { reportDeps(r, root, recs, missing, false, false) }, "new concrete cross-package dependency a -> b.Svc"},
		{"public clean", func(r *recordTB) { reportPublic(r, root, public, map[string]string{"d -> pub.ExpOK": "r"}) }, ""},
		{"public row not in the table", func(r *recordTB) { reportPublic(r, root, public, nil) }, "line 2 of " + depsBaselineFile + ": d -> pub.ExpOK has a public package"},
		{"files clean", func(r *recordTB) { reportFiles(r, filepath.Join(root, "b"), nil) }, ""},
		{"files stray entry", func(r *recordTB) { reportFiles(r, stray, nil) }, "x.txt: not a .go file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &recordTB{TB: t}
			tt.run(r)
			if tt.want == "" && len(r.msgs) != 0 || tt.want != "" && (len(r.msgs) != 1 || !strings.HasPrefix(r.msgs[0], tt.want)) {
				t.Errorf("reported %q, want one message with prefix %q", r.msgs, tt.want)
			}
		})
	}
}

// TestCheckPublic pins checkPublic: either side public fails unless the row
// is in the table; a package is public by its exact directory; a table entry
// with no row fails; a row that is not an edge key fails.
func TestCheckPublic(t *testing.T) {
	public := map[string]bool{"sim": true, "simnet": true}
	allowed := map[string]string{"sim -> host.Compiler": "r"}
	row := func(key string) reasonLine { return reasonLine{Key: key, Why: "r", Line: 7} }
	tests := []struct {
		name string
		base []reasonLine
		want []string // message prefixes, in order
	}{
		{"table row present, nothing else", []reasonLine{row("sim -> host.Compiler")}, nil},
		{"importer public", []reasonLine{row("sim -> host.Compiler"), row("sim -> host.Other")}, []string{"line 7 of " + depsBaselineFile + ": sim -> host.Other has a public package"}},
		{"public row before the table row", []reasonLine{row("cmd/x -> simnet.Net"), row("sim -> host.Compiler")}, []string{"line 7 of " + depsBaselineFile + ": cmd/x -> simnet.Net has a public package"}},
		{"target public", []reasonLine{row("sim -> host.Compiler"), row("cmd/x -> simnet.Net")}, []string{"line 7 of " + depsBaselineFile + ": cmd/x -> simnet.Net has a public package"}},
		{"target in a public package's subdirectory is not public", []reasonLine{row("sim -> host.Compiler"), row("cmd/x -> simnet/udpprobe.T")}, nil},
		{"importer in a public package's subdirectory is not public", []reasonLine{row("sim -> host.Compiler"), row("simnet/udpprobe -> host.T")}, nil},
		{"a prefix of a public package is not public", []reasonLine{row("sim -> host.Compiler"), row("si -> host.T"), row("cmd/x -> simn.T")}, nil},
		{"an extension of a public package is not public", []reasonLine{row("sim -> host.Compiler"), row("simx -> host.T")}, nil},
		{"neither side public", []reasonLine{row("sim -> host.Compiler"), row("cmd/x -> host.Plan")}, nil},
		{"table entry without its row", []reasonLine{row("cmd/x -> host.Plan")}, []string{"publicRows entry sim -> host.Compiler has no line in " + depsBaselineFile}},
		{"not an edge key", []reasonLine{row("sim -> host.Compiler"), row("sim host.Other")}, []string{"line 7 of " + depsBaselineFile + " is not \"importer -> pkg.Type\""}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msgs := checkPublic(tt.base, public, allowed)
			if len(msgs) != len(tt.want) {
				t.Fatalf("msgs = %q, want prefixes %q", msgs, tt.want)
			}
			for i, w := range tt.want {
				if !strings.HasPrefix(msgs[i], w) {
					t.Errorf("msgs[%d] = %q, want prefix %q", i, msgs[i], w)
				}
			}
		})
	}
	if msgs := checkPublic([]reasonLine{row("sim -> host.Other")}, public, allowed); len(msgs) == 0 || !strings.Contains(msgs[0], "B1") {
		t.Errorf("the public-row message names B1: %q", msgs)
	}
	// Every entry of a 3-entry table missing in turn: first, middle, last.
	three := map[string]string{"sim -> host.A": "r", "sim -> host.M": "r", "sim -> host.Z": "r"}
	all := []reasonLine{row("sim -> host.A"), row("sim -> host.M"), row("sim -> host.Z")}
	if msgs := checkPublic(all, public, three); len(msgs) != 0 {
		t.Errorf("every table row present: %q", msgs)
	}
	for i, b := range all {
		base := append(append([]reasonLine(nil), all[:i]...), all[i+1:]...)
		msgs := checkPublic(base, public, three)
		if len(msgs) != 1 || !strings.HasPrefix(msgs[0], "publicRows entry "+b.Key+" has no line in ") {
			t.Errorf("table entry %s without its row: %q", b.Key, msgs)
		}
	}
}

// TestBaselineFilesClassified checks this package's directory: every entry
// is a .go file, a list file named by its kind, or an entry of keepFiles.
func TestBaselineFilesClassified(t *testing.T) {
	reportFiles(t, ".", keepFiles)
}

// reportFiles reports on t each message of classifyFiles for the entries of
// directory dir and the table keep.
func reportFiles(t testing.TB, dir string, keep map[string]keepEntry) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var es []dirEntry
	for _, e := range ents {
		es = append(es, dirEntry{Name: e.Name(), Dir: e.IsDir(), Regular: e.Type().IsRegular()})
	}
	for _, m := range classifyFiles(es, keep) {
		t.Error(m)
	}
}

// TestClassifyFiles pins the naming rule on each suffix and its boundaries,
// and the keep table's kind and stale checks.
func TestClassifyFiles(t *testing.T) {
	file := func(n string) dirEntry { return dirEntry{Name: n, Regular: true} }
	keep := []dirEntry{file("spec_pilot.txt"), {Name: "testdata", Dir: true}}
	tests := []struct {
		name string
		ents []dirEntry
		bad  []string // entries named by a message, in order
	}{
		{"keep entries only", nil, nil},
		{"go file", []dirEntry{file("a_test.go"), file("doc.go")}, nil},
		{"each list suffix", []dirEntry{file("x_baseline.txt"), file("x_records.txt"), file("x_allow.txt")}, nil},
		{"bare suffix has no stem", []dirEntry{file("_baseline.txt"), file("_records.txt"), file("_allow.txt")}, []string{"_baseline.txt", "_records.txt", "_allow.txt"}},
		{"other txt", []dirEntry{file("x.txt"), file("x_baselines.txt"), file("xbaseline.txt")}, []string{"x.txt", "x_baselines.txt", "xbaseline.txt"}},
		{"suffix extended", []dirEntry{file("x_baseline.txt.bak"), file("x_records.txtx")}, []string{"x_baseline.txt.bak", "x_records.txtx"}},
		{"other extension", []dirEntry{file("concrete_deps.list"), file("x_baseline.tsv"), file("x.gox"), file("xgo")}, []string{"concrete_deps.list", "x_baseline.tsv", "x.gox", "xgo"}},
		{"directory with a list name", []dirEntry{{Name: "x_baseline.txt", Dir: true}, {Name: "x.go", Dir: true}}, []string{"x_baseline.txt", "x.go"}},
		{"symlink with a list name", []dirEntry{{Name: "x_baseline.txt"}, {Name: "x.go"}}, []string{"x_baseline.txt", "x.go"}},
		{"another directory", []dirEntry{{Name: "sub", Dir: true}}, []string{"sub"}},
		{"keep file name as a symlink", []dirEntry{{Name: "spec_pilot.txt"}, {Name: "testdata", Dir: true}}, []string{"spec_pilot.txt"}},
		{"keep name of the wrong kind", []dirEntry{{Name: "spec_pilot.txt", Dir: true}, file("testdata")}, []string{"spec_pilot.txt", "testdata"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ents := tt.ents
			if !strings.HasPrefix(tt.name, "keep name ") && !strings.HasPrefix(tt.name, "keep file ") {
				ents = append(append([]dirEntry(nil), keep...), ents...)
			}
			msgs := classifyFiles(ents, keepFiles)
			var bad []string
			for _, m := range msgs {
				bad = append(bad, strings.SplitN(m, ":", 2)[0])
			}
			if !reflect.DeepEqual(bad, tt.bad) {
				t.Errorf("flagged %q, want %q (msgs %q)", bad, tt.bad, msgs)
			}
		})
	}
	// Every entry of a 3-entry table missing in turn: first, middle, last.
	three := map[string]keepEntry{"a.txt": {false, "r"}, "m": {true, "r"}, "z.txt": {false, "r"}}
	all := []dirEntry{file("a.txt"), {Name: "m", Dir: true}, file("z.txt")}
	if msgs := classifyFiles(all, three); len(msgs) != 0 {
		t.Errorf("every keep entry present: %q", msgs)
	}
	for i, e := range all {
		ents := append(append([]dirEntry(nil), all[:i]...), all[i+1:]...)
		msgs := classifyFiles(ents, three)
		if len(msgs) != 1 || msgs[0] != "keepFiles entry "+e.Name+" names no entry of this directory: delete it" {
			t.Errorf("keep entry %s missing: %q", e.Name, msgs)
		}
	}
}
