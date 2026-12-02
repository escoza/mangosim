package diag

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// fxPath is the import path of the fixtures, from this package's own.
var fxPath = reflect.TypeOf(Options{}).PkgPath() + "/testdata/fixtures/"

// The class table has exactly one row per Class constant declared in
// diag.go, each with a fix, an anchor that resolves in DocsFile, and a
// fixture.
func TestClassTable(t *testing.T) {
	af, err := parser.ParseFile(token.NewFileSet(), "diag.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var consts []Class
	for _, d := range af.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.CONST {
			for _, sp := range g.Specs {
				vs := sp.(*ast.ValueSpec)
				if id, ok := vs.Type.(*ast.Ident); ok && id.Name == "Class" {
					v, _ := strconv.Unquote(vs.Values[0].(*ast.BasicLit).Value)
					consts = append(consts, Class(v))
				}
			}
		}
	}
	if len(consts) < 11 {
		t.Fatalf("found %d Class constants in diag.go: %v", len(consts), consts)
	}
	rows := map[Class]int{}
	for _, r := range classes {
		rows[r.class]++
		if r.anchor == "" || r.fix == "" {
			t.Errorf("row %s: empty anchor or fix", r.class)
		}
		if r.limit != (r.class != Pattern && r.class != Vet) {
			t.Errorf("row %s: limit %v; only pattern and vet are not limits", r.class, r.limit)
		}
	}
	// fixture per class: a directory under testdata, or why there is none.
	fixtures := map[Class]string{
		CGO: "fixtures/cgoonly", Mmap: "fixtures/mmap", Flock: "fixtures/flock", UDP: "fixtures/udp",
		Exec: "fixtures/exec", Syscall: "fixtures/syscall", NoPort: "extmod/sqlite", Arch: "fixtures/arch",
		OSHelper: "fixtures/oshelper", Pattern: "", Vet: "fixtures/vettest", Other: "fixtures/realerror",
	}
	for _, c := range consts {
		if rows[c] != 1 {
			t.Errorf("class %s has %d rows in the class table, want 1", c, rows[c])
		}
		dir, ok := fixtures[c]
		if !ok {
			t.Errorf("class %s has no fixture entry", c)
		} else if dir != "" {
			if _, err := os.Stat(filepath.Join("testdata", dir)); err != nil {
				t.Errorf("class %s: %v", c, err)
			}
		}
	}
	if len(rows) != len(consts) {
		t.Errorf("%d rows for %d classes", len(rows), len(consts))
	}
	// Read the page relative to this package, not the repository root: the module is
	// also built as the root of its own tree (the unit gate, a release export).
	const pageRel = "docs/troubleshooting.md"
	// Before the export DocsFile starts with the module dir's name; after it the module root is the
	// repository root, and DocsFile is the page's path itself.
	if DocsFile != pageRel && !strings.HasSuffix(DocsFile, "/"+pageRel) {
		t.Fatalf("DocsFile %q is neither %s nor ends in /%s", DocsFile, pageRel, pageRel)
	}
	doc, err := os.ReadFile(filepath.Join("..", pageRel))
	if err != nil {
		t.Fatal(err)
	}
	heads := map[string]bool{}
	for sc := bufio.NewScanner(strings.NewReader(string(doc))); sc.Scan(); {
		if h, ok := strings.CutPrefix(sc.Text(), "### "); ok {
			heads[strings.TrimSpace(h)] = true
		}
	}
	for _, r := range classes {
		if !heads[r.anchor] {
			t.Errorf("anchor %q: no \"### %s\" heading in %s", r.anchor, r.anchor, DocsFile)
		}
	}
	if Fix("no-such-class", "x") != row(Other).fix {
		t.Error("a class without a row does not read as other")
	}
}

// arch and oshelper: a name declared only in files wasip1 leaves out. The
// arch fixture has both compiler forms (an array length and a plain use) and
// must give one arch finding with both messages; realerror's name is declared
// nowhere and stays other.
func TestLeftOutFixtures(t *testing.T) {
	for _, c := range []struct {
		pkg   string
		class Class
		msgs  int
		tests bool
	}{
		{"arch", Arch, 2, false},
		{"arch", Arch, 2, true},
		{"oshelper", OSHelper, 1, true},
		{"oshelper/unixonly", OSHelper, 1, false}, // build constraints exclude all Go files
		{"realerror", Other, 1, true},
		{"syscall", Syscall, 2, false},
		{"mixedpkg", Pattern, 1, true},  // a load error in p and in its test variant is one message
		{"testcycle", Pattern, 1, true}, // a load error in the test variant only is reported
		{"ignfile", Other, 1, false},    // declared only in a //go:build ignore file: no build reads it
		{"ignfile", Other, 1, true},
	} {
		t.Run(c.pkg+map[bool]string{true: "-tests"}[c.tests], func(t *testing.T) {
			rep, err := Diagnose(Options{Tests: c.tests}, []string{fx + c.pkg})
			if err != nil {
				t.Fatal(err)
			}
			f := find(rep.Failures, c.class, "fixtures/"+c.pkg)
			if f == nil || len(rep.Failures) != 1 || len(f.Msgs) != c.msgs {
				t.Fatalf("want one %s failure with %d messages, got %+v\nraw:\n%s", c.class, c.msgs, rep.Failures, rep.Raw)
			}
			if !strings.Contains(f.Fix, row(c.class).fix) {
				t.Errorf("fix %q", f.Fix)
			}
		})
	}
}

// leftOut over hand-made directories: each guard's boundary.
func TestLeftOutRules(t *testing.T) {
	other := map[string]string{"linux": "darwin", "darwin": "linux"}[runtime.GOOS]
	if other == "" {
		other = "linux"
	}
	otherArch := "s390x"
	if runtime.GOARCH == otherArch {
		otherArch = "amd64"
	}
	dir := t.TempDir()
	for _, f := range []struct{ name, body string }{
		{"use.go", "package p\n\nfunc Use() int { return 1 }\n"},
		// sorts before the declaring files and does not parse: skipped, not the end of the search
		{"a0broken_" + other + ".go", "package p\n\nvar archName int\n\nfunc (\n"},
		{"arch_" + runtime.GOARCH + ".go", "package p\n\nconst archName = 1\n\nvar firstName, secondName int\n"},
		{"farch_" + otherArch + ".go", "package p\n\nconst farArchName = 1\n"},
		// also declare archName and hostName, first and last: every declaring file counts
		{"a1far_" + other + ".go", "package p\n\nconst archName = 2\n\nfunc hostName() {}\n"},
		{"zfar_" + other + ".go", "package p\n\nconst archName = 2\n\nfunc hostName() {}\n"},
		{"wasmoff.go", "//go:build !wasm\n\npackage p\n\nvar tagName int\n"},
		{"host_" + runtime.GOOS + ".go", "package p\n\nfunc hostName() {}\n\ntype T struct{}\n\nfunc (T) methodName() {}\n"},
		{"far_" + other + ".go", "package p\n\ntype farName int\n"},
		{"wasip1only_wasip1.go", "package p\n\nvar wasiName int\n"},
		{"ign.go", "//go:build ignore\n\npackage p\n\nvar ignName int\n"},
		{"_under.go", "package p\n\nvar underName int\n"},
		{"tag.go", "//go:build integration\n\npackage p\n\nvar tagOnly int\n"},
		// cgo is off natively too: a cgo-tagged file without import "C" is read by no build
		{"cgotag.go", "//go:build cgo\n\npackage p\n\nvar cgoName int\n"},
	} {
		if err := os.WriteFile(filepath.Join(dir, f.name), []byte(f.body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// a package whose every file is for one processor type: not an OS helper.
	archOnly := t.TempDir()
	if err := os.WriteFile(filepath.Join(archOnly, "a_amd64.go"), []byte("package q\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p, q := lpkg{ImportPath: "p", Dir: dir}, lpkg{ImportPath: "q", Dir: archOnly}
	d := &differ{by: map[string]*lpkg{"p": &p, "q": &q}}
	for _, c := range []struct {
		pkg, msg string
		want     Class
	}{
		{"p", "undefined: archName", Arch},
		{"p", "undefined array length archName or missing type constraint", Arch},
		{"p", "undefined: tagName", Arch},
		{"p", "undefined: firstName", Arch},
		{"p", "undefined: secondName", Arch}, // not the first name of its spec
		{"p", "undefined: hostName", OSHelper},
		{"p", "undefined array length hostName or missing type constraint", OSHelper},
		// files no native build reads: the package fails natively too, so not a limit
		{"p", "undefined: farName", ""},     // another OS's file
		{"p", "undefined: farArchName", ""}, // another processor type's file
		{"p", "undefined: ignName", ""},     // //go:build ignore
		{"p", "undefined: underName", ""},   // _name.go
		{"p", "undefined: tagOnly", ""},     // a custom tag
		{"p", "undefined: cgoName", ""},     // //go:build cgo, and cgo is off
		{"p", "undefined: Use", ""},         // declared in a file wasip1 builds: something else is wrong
		{"p", "undefined: wasiName", ""},    // likewise
		{"p", "undefined: methodName", ""},
		{"p", "undefined: nowhere", ""},
		{"p", "undefined: x.archName", ""},
		{"p", "xundefined: archName", ""},
		{"p", "undefined: archName (and more)", ""},
		{"p", "undefined array length archName", ""},
		{"p", "build constraints exclude all Go files in " + dir, OSHelper},
		{"q", "build constraints exclude all Go files in " + archOnly, ""},
		{"nosuch", "undefined: archName", ""},
	} {
		if got := d.leftOut(c.pkg, c.msg); got != c.want {
			t.Errorf("leftOut(%s, %q) = %q, want %q", c.pkg, c.msg, got, c.want)
		}
	}
}

// Test-binary mode builds the _test.go files: testonly builds as a package
// and fails as a test binary, in its internal test (flock) and in its
// external test package (arch, which needs the -test listing to find the
// external package's directory). The "# p [p.test]" header names p.
func TestTestBinaryMode(t *testing.T) {
	if rep := diagnose(t, "", fx+"testonly"); !rep.Ok() {
		t.Fatalf("without Tests the package builds: %+v", rep.Failures)
	}
	rep, err := Diagnose(Options{Tests: true}, []string{fx + "testonly"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rep.Raw, "# "+fxPath+"testonly [") {
		t.Errorf("no test-binary header in:\n%s", rep.Raw)
	}
	in, ext := find(rep.Failures, Flock, "fixtures/testonly"), find(rep.Failures, Arch, "fixtures/testonly_test")
	if in == nil || ext == nil || len(rep.Failures) != 2 || rep.Unparsed != "" {
		t.Fatalf("want flock in testonly and arch in testonly_test, got %+v\nraw:\n%s", rep.Failures, rep.Raw)
	}
	for _, f := range rep.Failures {
		if strings.Contains(f.Package, "[") || len(f.Via) > 0 {
			t.Errorf("test-variant name or chain in the report: %+v", f)
		}
	}
	dep := find(rep.Warnings, UDP, "fixtures/udp")
	if want := []string{fxPath + "testonly_test"}; dep == nil || len(rep.Warnings) != 1 || !reflect.DeepEqual(dep.Via, want) {
		t.Errorf("udp is imported by the external test only: warnings %+v, want one with via %q", rep.Warnings, want)
	}
	// The run-time scan reads each package once, not once more as its test variant.
	rep, err = Diagnose(Options{Tests: true}, []string{fx + "udp"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Warnings) != 1 || rep.Warnings[0].Package != fxPath+"udp" || len(rep.Warnings[0].Msgs) != 3 {
		t.Errorf("udp warnings in test mode: %+v", rep.Warnings)
	}
}

// TestVetBlock: go test -c prints go vet's findings under a "# [p]" header.
// The finding lands on p itself, class vet, in the main module (Own), with
// no "[" in the name; Compare's native half names p for vettest (the test
// file builds natively too) and nothing for vetwasip1 (only wasip1 reads the
// file).
func TestVetBlock(t *testing.T) {
	c, err := Compare(Options{Tests: true}, []string{fx + "vettest", fx + "vetwasip1"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.Wasip1.Raw, "# ["+fxPath+"vettest]") {
		t.Fatalf("no vet header in:\n%s", c.Wasip1.Raw)
	}
	if len(c.Wasip1.Failures) != 2 {
		t.Fatalf("want one vet finding per package, got %+v\nraw:\n%s", c.Wasip1.Failures, c.Wasip1.Raw)
	}
	for _, name := range []string{"vettest", "vetwasip1"} {
		f := find(c.Wasip1.Failures, Vet, "fixtures/"+name)
		if f == nil || f.Package != fxPath+name || !f.Own || !strings.Contains(f.Msgs[0], "fmt.Printf format %d") {
			t.Errorf("%s: want a vet finding on %s in the main module, got %+v", name, fxPath+name, c.Wasip1.Failures)
		}
	}
	if want := []string{fxPath + "vettest"}; c.Native == nil || !reflect.DeepEqual(c.Native.Failed, want) {
		t.Errorf("native: %+v, want failed %v", c.Native, want)
	}
}

// TestVetFindingDoesNotTaint: beside a load error (vetuser's test imports
// plan9only), vetuser is built as a package after the first group. Its
// import vetdep compiled there with only a go vet finding in a non-test
// file, so vetuser is not left out: its own Flock error is read.
func TestVetFindingDoesNotTaint(t *testing.T) {
	rep, err := Diagnose(Options{Tests: true}, []string{fx + "vetdep", fx + "vetuser"})
	if err != nil {
		t.Fatal(err)
	}
	if find(rep.Failures, Vet, "fixtures/vetdep") == nil {
		t.Errorf("no vet finding on vetdep: %+v\nraw:\n%s", rep.Failures, rep.Raw)
	}
	if f := find(rep.Failures, Flock, "fixtures/vetuser"); f == nil || len(f.Msgs) != 1 {
		t.Errorf("want vetuser's one Flock message: %+v\nraw:\n%s", rep.Failures, rep.Raw)
	}
}

// TestBlock: every header form go prints over a package's errors names the
// package; only "# [p]" is vet's; any other line is not a header.
func TestBlock(t *testing.T) {
	for _, c := range []struct {
		line    string
		pkg     string
		vet, ok bool
	}{
		{"# a/b", "a/b", false, true},
		{"# a/b [a/b.test]", "a/b", false, true},
		{"# [a/b]", "a/b", true, true},
		{"# [a/b_test]", "a/b_test", true, true},
		{"# a/b_test [a/b.test]", "a/b_test", false, true},
		{"#a/b", "", false, false},
		{"# ", "", false, false},
		{"# []", "", false, false},
		{"a.go:1: x", "", false, false},
		{" # a/b", "", false, false},
	} {
		pkg, vet, ok := Block(c.line)
		if pkg != c.pkg || vet != c.vet || ok != c.ok {
			t.Errorf("Block(%q) = %q, %v, %v; want %q, %v, %v", c.line, pkg, vet, ok, c.pkg, c.vet, c.ok)
		}
	}
}

// Compare builds natively only after the wasip1 build fails, and the natively
// failing set comes from the native build: arch and oshelper are limits,
// both and realerror fail natively too.
func TestCompare(t *testing.T) {
	c, err := Compare(Options{Tests: true}, []string{fx + "clean"})
	if err != nil || c.Native != nil || !c.Wasip1.Ok() {
		t.Fatalf("clean: %+v, %v", c, err)
	}
	pkgs := []string{fx + "arch", fx + "oshelper", fx + "both", fx + "realerror", fx + "plan9only", fx + "ignfile"}
	c, err = Compare(Options{Tests: true}, pkgs)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(c.Wasip1.Failures); n != 7 { // arch, oshelper, both (flock and other), realerror, plan9only, ignfile
		t.Errorf("wasip1 failures: %+v", c.Wasip1.Failures)
	}
	if f := find(c.Wasip1.Failures, Other, "fixtures/ignfile"); f == nil {
		t.Errorf("ignfile is not other: %+v", c.Wasip1.Failures)
	}
	want := []string{fxPath + "both", fxPath + "ignfile", fxPath + "plan9only", fxPath + "realerror"}
	if c.Native == nil || !reflect.DeepEqual(c.Native.Failed, want) {
		t.Fatalf("native: %+v, want failed %v", c.Native, want)
	}
}

// The native half runs with the host's GOOS and GOARCH, NativeEnv's GOFLAGS
// (the caller's -tags), and nothing from Env or an exported GOFLAGS. A go
// shim logs the environment of each go command and runs the real one.
func TestCompareNativeEnv(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	shim := goShim(t, `echo "$1|$GOOS|$GOARCH|$GOFLAGS|$MANGOSIM_DIAG_MARK" >> "`+log+`"`, "")
	t.Setenv("GOFLAGS", "-tags=exported")
	o := Options{Go: shim, Tests: true, Env: []string{"MANGOSIM_DIAG_MARK=wasip1", "GOFLAGS=-tags=overlay"}, NativeEnv: []string{"GOFLAGS=-tags=usertag"}}
	if _, err := Compare(o, []string{fx + "realerror"}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	native := "|" + runtime.GOOS + "|" + runtime.GOARCH + "|-tags=usertag|"
	if n := len(lines); n < 2 || lines[n-2] != "test"+native || lines[n-1] != "list"+native {
		t.Errorf("native go commands: want test%s, then list%s (the native package graph)\nall:\n%s", native, native, b)
	}
	if first := lines[0]; first != "list|wasip1|wasm|-tags=overlay|wasip1" {
		t.Errorf("wasip1 go list: %q", first)
	}
	o.NativeEnv = nil
	if _, err := Compare(o, []string{fx + "realerror"}); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(log)
	lines = strings.Split(strings.TrimSpace(string(b)), "\n")
	native = "|" + runtime.GOOS + "|" + runtime.GOARCH + "||"
	if n := len(lines); lines[n-2] != "test"+native || lines[n-1] != "list"+native {
		t.Errorf("no NativeEnv: the native go commands saw %q", lines[n-2:])
	}
}

// A native go command that fails and prints nothing to blame is an error,
// never "builds natively" (which would read as a limit).
func TestCompareNativeUnjudged(t *testing.T) {
	shim := goShim(t, "", `if [ "$GOOS" != wasip1 ] && [ "$1" = test ]; then echo "go: something broke" >&2; exit 1; fi`)
	c, err := Compare(Options{Go: shim, Tests: true}, []string{fx + "arch"})
	if err == nil || c != nil || !strings.Contains(err.Error(), "something broke") {
		t.Fatalf("Compare = %+v, %v; want an error", c, err)
	}
}

// TestComparePatternOnly (hunt 11-26 C2): when every wasip1 failure is a
// pattern not found, a native half that blames no package (go's "# ./nosuch"
// and "FAIL ./nosuch [setup failed]" block, or any output) is no error, so
// check judges 1; beside any other failure it stays the error (check's 2).
func TestComparePatternOnly(t *testing.T) {
	broke := goShim(t, "", `if [ "$GOOS" != wasip1 ] && [ "$1" = test ]; then echo "go: something broke" >&2; exit 1; fi`)
	for _, c := range []struct {
		name string
		goc  string
		pkgs []string
		ok   bool
	}{
		{"nosuch", "", []string{"./testdata/nosuch"}, true},
		{"clean and nosuch", "", []string{fx + "clean", "./testdata/nosuch"}, true},
		{"nosuch, native blames nothing", broke, []string{"./testdata/nosuch"}, true},
		{"limit and nosuch, native blames nothing", broke, []string{fx + "arch", "./testdata/nosuch"}, false},
		{"nosuch and limit, native blames nothing", broke, []string{"./testdata/nosuch", fx + "arch"}, false},
		{"limit and nosuch", "", []string{fx + "arch", "./testdata/nosuch"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			cmp, err := Compare(Options{Go: c.goc, Tests: true}, c.pkgs)
			if !c.ok {
				if err == nil || cmp != nil || !strings.Contains(err.Error(), "no package could be blamed") {
					t.Fatalf("Compare = %+v, %v; want the native half's error", cmp, err)
				}
				return
			}
			if err != nil || cmp == nil || cmp.Native == nil || cmp.Native.Failed != nil || !onlyPattern(cmp.Wasip1.Failures) {
				t.Fatalf("Compare = %+v, %v; want only pattern failures and a native half that blames nothing", cmp, err)
			}
		})
	}
}

// TestOnlyPattern: true only for a non-empty list of Pattern failures, so a
// scan of the first or the last failure alone is wrong somewhere.
func TestOnlyPattern(t *testing.T) {
	p, m, v := Finding{Class: Pattern}, Finding{Class: Mmap}, Finding{Class: Vet}
	for _, c := range []struct {
		fs   []Finding
		want bool
	}{
		{nil, false},
		{[]Finding{}, false},
		{[]Finding{p}, true},
		{[]Finding{p, p}, true},
		{[]Finding{m}, false},
		{[]Finding{v}, false},
		{[]Finding{p, m}, false},
		{[]Finding{m, p}, false},
		{[]Finding{p, v, p}, false},
		{[]Finding{{Class: "pattern "}}, false},
	} {
		if got := onlyPattern(c.fs); got != c.want {
			t.Errorf("onlyPattern(%+v) = %v, want %v", c.fs, got, c.want)
		}
	}
}

// nativeFailed blames every package a failing native build names, and
// fails closed (nil) on any line it cannot place.
func TestNativeFailed(t *testing.T) {
	for _, c := range []struct {
		raw  string
		want []string
	}{
		{"# a\na.go:1:2: x\n", []string{"a"}},
		{"# b\nb.go:1: y\n# a [a.test]\na_test.go:1: x\n\thave int\n", []string{"a", "b"}},
		{"package c: build constraints exclude all Go files in /x\n", []string{"c"}},
		{"package c\n\timports d: build constraints exclude all Go files in /x\n", []string{"c"}},
		{"go: downloading x v1\n# a\na.go:1: x\n", []string{"a"}},
		{"# a\na.go:1: x\n# a\na.go:2: y\n", []string{"a"}},
		{"", nil},
		{"\n\n", nil},
		{"go: something broke\n", nil},
		{"# a\na.go:1: x\nsomething else\n", nil},
		{"a.go:1: x\n# a\na.go:1: x\n", nil},
		{"\tstray\n# a\na.go:1: x\n", nil},
		{"# a\na.go:1: x\npackage\n", nil},
		{"packages c: x\n", nil},
		{"# c\npackage c: build constraints exclude all Go files in /x\nFAIL\tc [setup failed]\nFAIL\td [build failed]\n", []string{"c", "d"}},
		{"FAIL\tc [run failed]\n", nil},
		{"FAIL\tc\n", nil},
		// go test's no-test line: that package built; every other unknown line still fails closed
		{"?   \ta\t[no test files]\n# b\nb.go:1: x\n", []string{"b"}},
		{"# b\nb.go:1: x\n?   \ta\t[no test files]\n", []string{"b"}},
		{"?   \ta\t[no test files]\n", nil},
		{"# b\nb.go:1: x\n?   \ta\t[no test files]\n\tstray\n", nil}, // no longer under b's block
		{"?   \ta\t[no tests to run]\n# b\nb.go:1: x\n", nil},
		{"?   \ta b\t[no test files]\n# b\nb.go:1: x\n", nil},
		{"?\ta\t[no test files]\n# b\nb.go:1: x\n", nil},
		{"ok  \ta\t0.1s\n# b\nb.go:1: x\n", nil},
		{"x?   \ta\t[no test files]\n# b\nb.go:1: x\n", nil},
		{"?   \ta\t[no test files] x\n# b\nb.go:1: x\n", nil},
		{"?   \ta\t[no test files] \n# b\nb.go:1: x\n", nil},
		{" ?   \ta\t[no test files]\n# b\nb.go:1: x\n", nil},
		{"?   \tother\t[no test files]\n# b\nb.go:1: x\n", []string{"b"}}, // any package: the wasip1 list may drop it
		{"# b\nb.go:1: x\n?   \tother\t[no test files]\n", []string{"b"}},
		// go test -c's bare FAIL summary blames nothing; look-alikes fail closed
		{"# b\nb.go:1: x\nFAIL\tb [build failed]\n?   \ta\t[no test files]\nFAIL\n", []string{"b"}},
		{"FAIL\n# b\nb.go:1: x\n", []string{"b"}},
		{"FAIL\n", nil},
		{"# b\nb.go:1: x\nFAIL \n", nil},
		{"# b\nb.go:1: x\nFAIL x\n", nil},
		{"# b\nb.go:1: x\n FAIL\n", nil},
		{"# b\nb.go:1: x\nFAIL\n\tstray\n", nil}, // no longer under b's block
		// go vet's "# [p]" header names p, as go test -c prints it after "# p"
		{"# ex.com/a\n# [ex.com/a]\n./a_test.go:3:39: fmt.Printf format %d has arg \"s\" of wrong type string\n", []string{"ex.com/a"}},
		{"# ex.com/a_test\n# [ex.com/a_test]\n./a_test.go:3:39: x\n", []string{"ex.com/a_test"}},
		{"# [ex.com/b]\nb.go:1: x\n", []string{"ex.com/b"}},
	} {
		if got, _, _ := nativeFailed(c.raw); !reflect.DeepEqual(got, c.want) {
			t.Errorf("nativeFailed(%q) = %q, want %q", c.raw, got, c.want)
		}
	}
}

// TestNativeSetup: nativeFailed's setup is the packages of go test's
// "FAIL\tp [setup failed]" lines, and never those of a "[build failed]"
// line, a "# p" block or a "package p" load error alone, which name a
// package that may have compiled. A line it cannot place makes it nil, as
// it makes failed nil.
func TestNativeSetup(t *testing.T) {
	for _, c := range []struct {
		raw  string
		want []string
	}{
		{"# fx/imp\nimp/a_linux.go:3:8: no required module provides package nonexist.example/x; to add it:\n\tgo get nonexist.example/x\nFAIL\tfx/imp [setup failed]\nFAIL\n", []string{"fx/imp"}},
		{"FAIL\tb [setup failed]\nFAIL\ta [setup failed]\n", []string{"a", "b"}},
		{"# c\npackage c: build constraints exclude all Go files in /x\nFAIL\tc [setup failed]\nFAIL\td [build failed]\n", []string{"c"}},
		{"# d\nd.go:1: x\nFAIL\td [build failed]\n", nil},
		{"package c: build constraints exclude all Go files in /x\n", nil},
		{"# a\na.go:1: x\n", nil},
		{"FAIL\ta [a.test] [setup failed]\n", nil}, // not go's form: fails closed
		{"FAIL\ta [setup failed]\nsomething else\n", nil},
		{"FAIL\ta [setup failed] \n", nil},
	} {
		if failed, got, _ := nativeFailed(c.raw); !reflect.DeepEqual(got, c.want) {
			t.Errorf("nativeFailed(%q) setup = %q (failed %q), want %q", c.raw, got, failed, c.want)
		}
	}
}

// TestUnbuilt: the packages go never compiled because of a setup failure,
// from the native package graph. go names the failure by the target, so a
// dependency of a setup-failed target is unbuilt (dep), unless a target past
// setup reaches it too (shared); with Tests the test binary's packages
// (ForTest) count; a setup target's external test is unbuilt even when the
// graph lacks it; a setup target the graph does not hold fails closed.
func TestUnbuilt(t *testing.T) {
	pkg := func(path string, deps ...string) lpkg { return lpkg{ImportPath: path, Imports: deps} }
	dep := func(path string, deps ...string) lpkg { return lpkg{ImportPath: path, Imports: deps, DepOnly: true} }
	forTest := func(path, target string, deps ...string) lpkg {
		return lpkg{ImportPath: path, ForTest: target, Imports: deps}
	}
	for _, c := range []struct {
		name  string
		ps    []lpkg
		tests bool
		setup []string
		want  []string
		bad   []string
	}{
		{"none", []lpkg{pkg("fx/a", "fx/b"), dep("fx/b")}, true, nil, nil, nil},
		{"dep", []lpkg{dep("nonexist.example/x"), dep("fx/dep/c", "nonexist.example/x"), pkg("fx/dep", "fx/dep/c")}, true, []string{"fx/dep"}, []string{"fx/dep", "fx/dep/c", "fx/dep_test", "nonexist.example/x"}, nil},
		{"dep, two deep", []lpkg{dep("fx/d/e"), dep("fx/d/c", "fx/d/e"), pkg("fx/d", "fx/d/c")}, false, []string{"fx/d"}, []string{"fx/d", "fx/d/c", "fx/d/e", "fx/d_test"}, nil},
		{"shared", []lpkg{dep("fx/f"), pkg("fx/t", "fx/f"), pkg("fx/u", "fx/f")}, true, []string{"fx/t"}, []string{"fx/t", "fx/t_test"}, nil},
		{"unrelated", []lpkg{pkg("fx/a"), pkg("fx/c")}, true, []string{"fx/c"}, []string{"fx/c", "fx/c_test"}, nil},
		{"setup target imported by a target past setup", []lpkg{pkg("fx/t"), forTest("fx/t_test [fx/t.test]", "fx/t", "nonexist.example/x"), dep("nonexist.example/x"), pkg("fx/u", "fx/t")}, true, []string{"fx/t"}, []string{"fx/t_test", "nonexist.example/x"}, nil},
		{"test binary", []lpkg{
			pkg("fx/e"), forTest("fx/e [fx/e.test]", "fx/e"), forTest("fx/e_test [fx/e.test]", "fx/e", "fx/e [fx/e.test]", "fx/q"),
			{ImportPath: "fx/e.test", Name: "main", Imports: []string{"fx/e [fx/e.test]", "fx/e_test [fx/e.test]", "testing"}},
			dep("fx/q"), dep("testing"), pkg("fx/p", "testing"),
		}, true, []string{"fx/e"}, []string{"fx/e", "fx/e_test", "fx/q"}, nil},
		{"test binary, no Tests", []lpkg{pkg("fx/e"), forTest("fx/e_test [fx/e.test]", "fx/e", "fx/q"), dep("fx/q")}, false, []string{"fx/e"}, []string{"fx/e", "fx/e_test"}, nil},
		{"external test not listed", []lpkg{pkg("fx/x")}, true, []string{"fx/x"}, []string{"fx/x", "fx/x_test"}, nil},
		{"setup target not in the graph", []lpkg{pkg("fx/a", "fx/b"), dep("fx/b"), dep("fx/h")}, true, []string{"fx/gone"}, []string{"fx/gone_test", "fx/h"}, nil},
		// bad: go compiles a package only after its imports compiled, so every
		// importer of a failed package, directly or not, is unbuilt; the failed
		// package itself and its own imports are not
		{"dependency fails", []lpkg{dep("fx/d/e"), dep("fx/d"), dep("fx/c", "fx/d", "fx/d/e"), pkg("fx/a", "fx/c"), pkg("fx/u", "fx/d/e")}, true, nil, []string{"fx/a", "fx/c"}, []string{"fx/d"}},
		{"failed package above a target", []lpkg{dep("fx/c"), pkg("fx/a", "fx/c"), pkg("fx/top", "fx/a")}, true, nil, []string{"fx/top"}, []string{"fx/a"}},
		{"failed test variant", []lpkg{
			pkg("fx/a"), forTest("fx/a [fx/a.test]", "fx/a"), forTest("fx/a_test [fx/a.test]", "fx/a", "fx/a [fx/a.test]"),
			{ImportPath: "fx/a.test", Name: "main", Imports: []string{"fx/a [fx/a.test]", "fx/a_test [fx/a.test]"}},
			pkg("fx/u", "fx/a"),
		}, true, nil, []string{"fx/a.test", "fx/a_test"}, []string{"fx/a [fx/a.test]"}},
		{"two failed packages", []lpkg{dep("fx/d"), dep("fx/x"), pkg("fx/a", "fx/d"), pkg("fx/b", "fx/x"), pkg("fx/u")}, true, nil, []string{"fx/a", "fx/b"}, []string{"fx/d", "fx/x"}},
		{"failed package not in the graph", []lpkg{pkg("fx/a", "fx/b"), dep("fx/b")}, true, nil, []string{"fx/a", "fx/b"}, []string{"fx/b", "fx/gone"}},
		{"setup and a failed dependency", []lpkg{dep("fx/x"), pkg("fx/s", "fx/x"), dep("fx/d"), dep("fx/c", "fx/d"), pkg("fx/a", "fx/c")}, true, []string{"fx/s"}, []string{"fx/a", "fx/c", "fx/s", "fx/s_test", "fx/x"}, []string{"fx/d"}},
	} {
		if got := unbuilt(c.ps, c.tests, c.setup, c.bad); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: unbuilt = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestCompareSetupDep: go ends the target setupdep "[setup failed]" for a
// native-only import in its dependency inner, whose shared type error the
// native build never reaches. Compare lists the native package graph, with
// the native half's environment, and finds inner unbuilt.
func TestCompareSetupDep(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	shim := goShim(t, `echo "$1|$GOOS|$GOFLAGS" >> "`+log+`"`, "")
	c, err := Compare(Options{Go: shim, Tests: true, NativeEnv: []string{"GOFLAGS=-tags=usertag"}}, []string{fx + "setupdep"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Native == nil || !reflect.DeepEqual(c.Native.Setup, []string{fxPath + "setupdep"}) {
		t.Fatalf("native: %+v", c.Native)
	}
	if !slices.Contains(c.Native.Unbuilt, fxPath+"setupdep/inner") {
		t.Errorf("Unbuilt = %q, want it to hold %s", c.Native.Unbuilt, fxPath+"setupdep/inner")
	}
	b, _ := os.ReadFile(log)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if want := "list|" + runtime.GOOS + "|-tags=usertag"; lines[len(lines)-1] != want || !slices.Contains(lines, "test|"+runtime.GOOS+"|-tags=usertag") {
		t.Errorf("go commands:\n%s\nwant the native test -c, then a native %q", b, want)
	}
}

// TestUnbuiltProduct: f is unbuilt exactly when a setup-failed target
// reaches it and no target past setup does, or a package f imports failed
// natively, over 0, 1 and 2 targets of each kind reaching f, directly or
// through a package of their own, and a natively failed package that is
// none, below f, f itself or above f.
func TestUnbuiltProduct(t *testing.T) {
	for stop := range 3 {
		for past := range 3 {
			for _, deep := range []bool{false, true} {
				for _, at := range []string{"none", "below", "f", "above"} {
					ps := []lpkg{{ImportPath: "fx/f", DepOnly: true}}
					var setup, bad []string
					switch at {
					case "below":
						ps[0].Imports = []string{"fx/b"}
						ps = append(ps, lpkg{ImportPath: "fx/b", DepOnly: true})
						bad = []string{"fx/b"}
					case "f":
						bad = []string{"fx/f"}
					case "above":
						ps = append(ps, lpkg{ImportPath: "fx/up", DepOnly: true, Imports: []string{"fx/f"}})
						bad = []string{"fx/up"}
					}
					add := func(name string, reaches bool) {
						var imps []string
						if reaches && deep {
							ps = append(ps, lpkg{ImportPath: name + "/mid", DepOnly: true, Imports: []string{"fx/f"}})
							imps = []string{name + "/mid"}
						} else if reaches {
							imps = []string{"fx/f"}
						}
						ps = append(ps, lpkg{ImportPath: name, Imports: imps})
					}
					for i := range 2 {
						name := fmt.Sprintf("fx/s%d", i)
						add(name, i < stop)
						setup = append(setup, name)
					}
					for i := range 2 {
						add(fmt.Sprintf("fx/p%d", i), i < past)
					}
					want := stop > 0 && past == 0 || at == "below"
					if got := slices.Contains(unbuilt(ps, true, setup, bad), "fx/f"); got != want {
						t.Errorf("%d setup targets reach f, %d past setup (deep %v), failed package %s: f unbuilt = %v, want %v", stop, past, deep, at, got, want)
					}
				}
			}
		}
	}
}

// TestCompareBuildDep: inner's shared type error fails the wasip1 build,
// and natively go fails first in inner's dependency d (a native-only type
// error) with "[build failed]", so it never compiles inner or the target
// builddep. Compare lists the native package graph although no target
// ended "[setup failed]", and finds both unbuilt, and d not.
func TestCompareBuildDep(t *testing.T) {
	c, err := Compare(Options{Tests: true}, []string{fx + "builddep"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Native == nil || len(c.Native.Setup) != 0 || !reflect.DeepEqual(c.Native.Failed, []string{fxPath + "builddep", fxPath + "builddep/inner/d"}) {
		t.Fatalf("native: %+v", c.Native)
	}
	if want := []string{fxPath + "builddep", fxPath + "builddep/inner"}; !reflect.DeepEqual(c.Native.Unbuilt, want) {
		t.Errorf("Unbuilt = %q, want %q", c.Native.Unbuilt, want)
	}
}

// TestCompareListFails: when the native build fails and its package graph
// cannot be listed, Compare fails closed with an error (check exits 2),
// never a Native whose Unbuilt is empty, for a setup failure and for a
// failed dependency.
func TestCompareListFails(t *testing.T) {
	shim := goShim(t, "", `if [ "$GOOS" != wasip1 ] && [ "$1" = list ]; then exit 1; fi`)
	for _, pkg := range []string{"setupdep", "builddep"} {
		c, err := Compare(Options{Go: shim, Tests: true}, []string{fx + pkg})
		if err == nil || c != nil || !strings.Contains(err.Error(), "its packages could not be listed") {
			t.Errorf("%s: Compare = %+v, %v; want the list error", pkg, c, err)
		}
	}
	// A graph go listed in part before it exited non-zero is not listed
	// either: never a Comparison whose Unbuilt was read from half of it.
	shim = goShim(t, "", `if [ "$GOOS" != wasip1 ] && [ "$1" = list ]; then printf '%s\n' '{"ImportPath":"example.com/a","Name":"a"}'; exit 1; fi`)
	c, err := Compare(Options{Go: shim, Tests: true}, []string{fx + "setupdep"})
	if err == nil || c != nil || !strings.Contains(err.Error(), "its packages could not be listed") || !strings.Contains(err.Error(), "partial output") {
		t.Errorf("Compare on a half-listed graph = %+v, %v; want the list error", c, err)
	}
}

// TestPartialListIsAnError: through the API too, a go list that exited
// non-zero after some packages is an error, never a report or a scan read
// from the packages it did print (before list's rule, one printed package
// made the load count as complete). The lazy cgo go list has no error to
// return: its packages are used only when it exited 0, so one it cut short
// leaves the finding without the cgo note.
func TestPartialListIsAnError(t *testing.T) {
	one := `printf '%s\n' '{"ImportPath":"example.com/a","Name":"a"}'; exit 1`
	shim := goShim(t, "", `if [ "$GOOS" = wasip1 ] && [ "$1" = list ]; then `+one+`; fi`)
	if rep, err := Diagnose(Options{Go: shim}, []string{fx + "clean"}); err == nil || rep != nil || !strings.Contains(err.Error(), "partial output: 1 package(s) read before it exited") {
		t.Errorf("Diagnose = %+v, %v; want no report and the partial-output error", rep, err)
	}
	if fs, err := Scan(Options{Go: shim}, []string{fx + "clean"}); err == nil || fs != nil || !strings.Contains(err.Error(), "partial output") {
		t.Errorf("Scan = %v, %v; want no findings and the partial-output error", fs, err)
	}
	shim = goShim(t, "", `if [ "$CGO_ENABLED" = 1 ] && [ "$1" = list ]; then printf '%s\n' '{"ImportPath":"`+fxPath+`cgomixed","Dir":"x","CgoFiles":["a.go"]}'; exit 1; fi`)
	rep, err := Diagnose(Options{Go: shim}, []string{fx + "cgomixed"})
	if err != nil || len(rep.Failures) == 0 {
		t.Fatalf("cgomixed with a cut-short cgo go list: %+v, %v", rep, err)
	}
	if strings.Contains(rep.Format(false), CgoNote) {
		t.Errorf("the cgo note was read from a go list that exited non-zero:\n%s", rep.Format(false))
	}
}

// TestNativeBad: nativeFailed's bad is each compile block's header as go
// prints it and each load error's package, in output order; never a vet
// block's package, the bare "# p" go test prints above it, a FAIL line's
// package, or the "# p" over a block that "FAIL\tp [setup failed]" ends;
// nil, as failed, on a line it cannot place.
func TestNativeBad(t *testing.T) {
	for _, c := range []struct {
		raw  string
		want []string
	}{
		{"# fx/a [fx/a.test]\na_test.go:1: x\n", []string{"fx/a [fx/a.test]"}},
		{"# fx/b\nb.go:1: x\n# fx/a\na.go:1: y\n", []string{"fx/b", "fx/a"}},
		{"package fx/p: build constraints exclude all Go files in /x\n", []string{"fx/p"}},
		{"package fx/p\n\timports fx/q: x\n", []string{"fx/p"}},
		{"# [fx/v]\nv.go:1: x\n", nil},
		{"# fx/v\n# [fx/v]\nv_test.go:1: x\n", nil},
		{"# fx/w\nw.go:1: x\n# [fx/w]\nw.go:2: y\n", []string{"fx/w"}},
		{"# fx/u\n# [fx/v]\nv.go:1: x\n", []string{"fx/u"}},
		{"# fx/b\nb.go:1: x\nFAIL\tfx/b [build failed]\nFAIL\tfx/t [build failed]\n", []string{"fx/b"}},
		{"FAIL\tfx/t [build failed]\n", nil},
		// the "# p" over a load error go ends [setup failed] compiled nothing:
		// p's external (extu) or internal (intu) test file does not load, and
		// plain p still compiled for its importer u (review round 6)
		{"# fx/s\ns.go:1: x\nFAIL\tfx/s [setup failed]\n", nil},
		{"# fx/extu/e\nextu/e/x_linux_test.go:3:8: no required module provides package nonexist.example/x; to add it:\n\tgo get nonexist.example/x\nFAIL\tfx/extu/e [setup failed]\n?   \tfx/extu/u\t[no test files]\nFAIL\n", nil},
		{"?   \tfx/extu/u\t[no test files]\n# fx/extu/e\nextu/e/x_linux_test.go:3:8: no required module provides package nonexist.example/x; to add it:\n\tgo get nonexist.example/x\nFAIL\tfx/extu/e [setup failed]\nFAIL\n", nil},
		{"# fx/intu/e\nintu/e/x_linux_test.go:3:8: no required module provides package nonexist.example/x; to add it:\n\tgo get nonexist.example/x\nFAIL\tfx/intu/e [setup failed]\n?   \tfx/intu/u\t[no test files]\nFAIL\n", nil},
		// only that header goes: a load error's package line, another
		// package's header, and another "# p" block that compiled p stay
		{"# fx/c\npackage fx/c: build constraints exclude all Go files in /x\nFAIL\tfx/c [setup failed]\n", []string{"fx/c"}},
		{"# fx/t\nt.go:1: x\nFAIL\tfx/s [setup failed]\n", []string{"fx/t"}},
		{"# fx/s\ns_linux.go:1: x\n# fx/s\nx_test.go:1: y\nFAIL\tfx/s [setup failed]\n", []string{"fx/s"}},
		{"# fx/s\nx_test.go:1: y\nFAIL\tfx/s [setup failed]\n# fx/s\ns_linux.go:1: x\n", []string{"fx/s"}},
		// go's order for extd (TestGoldenCheck): the load error, then p's
		// compile block, then the setup FAIL line
		{"# fx/extd/e\nextd/e/x_linux_test.go:3:8: no required module provides package nonexist.example/x; to add it:\n\tgo get nonexist.example/x\n# fx/extd/e\nextd/e/e_linux.go:3:13: cannot use \"x\" (untyped string constant) as int value in variable declaration\nFAIL\tfx/extd/e [setup failed]\nFAIL\tfx/extd/u [build failed]\nFAIL\n", []string{"fx/extd/e"}},
		// another package's block between: the header stays (fails closed)
		{"# fx/s\nx_test.go:1: y\n# fx/x\nx.go:1: z\nFAIL\tfx/s [setup failed]\n", []string{"fx/s", "fx/x"}},
		{"# fx/s\ns_linux.go:1: x\nFAIL\tfx/s [build failed]\nFAIL\tfx/s [setup failed]\n", []string{"fx/s"}},
		{"# fx/s\ns_linux.go:1: x\n?   \tfx/u\t[no test files]\nFAIL\tfx/s [setup failed]\n", []string{"fx/s"}},
		{"# fx/s\ns_linux.go:1: x\nFAIL\nFAIL\tfx/s [setup failed]\n", []string{"fx/s"}},
		{"# fx/s\ns.go:1: x\n# [fx/v]\nv.go:1: y\nFAIL\tfx/s [setup failed]\n", []string{"fx/s"}},
		{"# fx/s\n# [fx/s]\nv.go:1: y\nFAIL\tfx/s [setup failed]\n", nil},
		{"# fx/b\nb.go:1: x\n# fx/s\nx_test.go:1: y\nFAIL\tfx/s [setup failed]\n", []string{"fx/b"}},
		{"FAIL\tfx/s [setup failed]\n", nil},
		{"# fx/a\na.go:1: x\nsomething else\n", nil},
	} {
		if _, _, got := nativeFailed(c.raw); !slices.Equal(got, c.want) {
			t.Errorf("nativeFailed(%q) bad = %q, want %q", c.raw, got, c.want)
		}
	}
}

// A wasip1 build that fails with nothing to blame is an error: no native
// build runs, and nothing reads as a limit.
func TestCompareWasip1Unjudged(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	shim := goShim(t, `echo "$1|$GOOS" >> "`+log+`"`, `if [ "$GOOS" = wasip1 ] && [ "$1" = test ]; then echo "go: something broke" >&2; exit 1; fi`)
	c, err := Compare(Options{Go: shim, Tests: true}, []string{fx + "arch"})
	if err == nil || c != nil || !strings.Contains(err.Error(), "something broke") {
		t.Fatalf("Compare = %+v, %v; want an error", c, err)
	}
	if b, _ := os.ReadFile(log); strings.Contains(string(b), "test|"+runtime.GOOS) {
		t.Errorf("a native build ran:\n%s", b)
	}
}

// goShim writes a go tool that runs pre, then intercept, then the real go.
func goShim(t *testing.T, pre, intercept string) string {
	t.Helper()
	real, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool")
	}
	shim := filepath.Join(t.TempDir(), "go")
	script := "#!/bin/sh\n" + pre + "\n" + intercept + "\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(shim, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return shim
}

// In test mode only the requested packages are built as test binaries; a
// dependency is built as a package, so its own failing _test.go is never
// blamed. deptop's other import, plan9only, does not load, which is the path
// that builds the dependencies one by one.
func TestTestModeDependencies(t *testing.T) {
	rep, err := Diagnose(Options{Tests: true}, []string{fx + "deptop"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Failures) != 1 || find(rep.Failures, Other, "fixtures/plan9only") == nil {
		t.Fatalf("want one failure, in plan9only: %+v\nraw:\n%s", rep.Failures, rep.Raw)
	}
	if strings.Contains(rep.Raw, "deptest [") {
		t.Errorf("deptest's test binary was built:\n%s", rep.Raw)
	}
	// Requested, its own test is built and fails, beside the same load error.
	// The go command gets the plain package, never its test variant or test
	// main (go would only print a setup failure for those): a go shim logs
	// the package arguments of each wasip1 compile.
	log := filepath.Join(t.TempDir(), "log")
	shim := goShim(t, `if [ "$GOOS" = wasip1 ] && [ "$1" != list ]; then for a in "$@"; do case "$a" in -*|test|build|`+os.DevNull+`) ;; *) echo "$1 $a" >> "`+log+`";; esac; done; fi`, "")
	rep, err = Diagnose(Options{Go: shim, Tests: true}, []string{fx + "deptest", fx + "plan9only"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Failures) != 2 || find(rep.Failures, Flock, "fixtures/deptest") == nil || find(rep.Failures, Other, "fixtures/plan9only") == nil {
		t.Errorf("deptest requested: %+v", rep.Failures)
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(string(b)), "test "+fxPath+"deptest"; got != want {
		t.Errorf("compiled %q, want %q", got, want)
	}
}

// A main package in the patterns is scanned like any other, in both modes:
// only the generated test main is left out.
func TestMainPackageScanned(t *testing.T) {
	for _, tests := range []bool{false, true} {
		rep, err := Diagnose(Options{Tests: tests}, []string{fx + "mainudp"})
		if err != nil {
			t.Fatal(err)
		}
		if !rep.Ok() || len(rep.Warnings) != 1 || find(rep.Warnings, UDP, "fixtures/mainudp") == nil {
			t.Errorf("tests %v: failures %+v warnings %+v", tests, rep.Failures, rep.Warnings)
		}
	}
}

// cgo is found in test mode too: the lazy go list with cgo on gets the plain
// packages as roots, never a test variant or test main (which it cannot
// load). A go shim logs that go list's arguments.
func TestCgoTestMode(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	shim := goShim(t, `if [ "$CGO_ENABLED" = 1 ]; then echo "$*" >> "`+log+`"; fi`, "")
	rep, err := Diagnose(Options{Go: shim, Tests: true}, []string{fx + "cgomixed"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Failures) != 1 || find(rep.Failures, CGO, "fixtures/cgomixed") == nil {
		t.Errorf("cgomixed in test mode: %+v", rep.Failures)
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if args := strings.TrimSpace(string(b)); !strings.HasSuffix(args, "-- "+fxPath+"cgomixed") {
		t.Errorf("cgo go list: %q, want the one root %scgomixed", args, fxPath)
	}
}

// variant over every combination of its three inputs.
func TestVariant(t *testing.T) {
	for _, forTest := range []string{"", "p"} {
		for _, name := range []string{"main", "p"} {
			for _, path := range []string{"p.test", "p"} {
				p := lpkg{ImportPath: path, Name: name, ForTest: forTest}
				want := forTest != "" || (name == "main" && path == "p.test")
				if got := variant(p); got != want {
					t.Errorf("variant(%+v) = %v, want %v", p, got, want)
				}
				if got, want := testMain(p), name == "main" && path == "p.test"; got != want {
					t.Errorf("testMain(%+v) = %v, want %v", p, got, want)
				}
			}
		}
	}
}

// dupLoadErr over {variant, plain} x {the plain package has a load error, not}.
func TestDupLoadErr(t *testing.T) {
	for _, plainErr := range []bool{false, true} {
		plain := lpkg{ImportPath: "p"}
		if plainErr {
			plain.Error = &listErr{Err: "x"}
		}
		ps := []lpkg{plain, {ImportPath: "p [p.test]", ForTest: "p", Error: &listErr{Err: "x"}}, {ImportPath: "q_test [q.test]", ForTest: "q", Error: &listErr{Err: "y"}}}
		by := index(ps)
		for _, c := range []struct {
			p    lpkg
			want bool
		}{
			{ps[1], plainErr}, // variant: skipped only if the plain package's error is reported
			{ps[0], false},    // the plain package itself
			{ps[2], false},    // an external test variant: no plain package of its name
		} {
			if got := dupLoadErr(by, c.p); got != c.want {
				t.Errorf("plain error %v: dupLoadErr(%s) = %v, want %v", plainErr, c.p.ImportPath, got, c.want)
			}
		}
	}
}

// index finds a test variant under its stripped name only when no package
// has that name, whichever comes first in go list's order.
func TestIndex(t *testing.T) {
	for _, ps := range [][]lpkg{
		{{ImportPath: "p"}, {ImportPath: "p [p.test]"}, {ImportPath: "p_test [p.test]"}},
		{{ImportPath: "p_test [p.test]"}, {ImportPath: "p [p.test]"}, {ImportPath: "p"}},
	} {
		by := index(ps)
		for name, want := range map[string]string{"p": "p", "p [p.test]": "p [p.test]", "p_test": "p_test [p.test]", "p_test [p.test]": "p_test [p.test]"} {
			if got := by[name]; got == nil || got.ImportPath != want {
				t.Errorf("index(%v)[%q] = %v, want %q", ps, name, got, want)
			}
		}
		if len(by) != 4 {
			t.Errorf("index(%v) has %d names", ps, len(by))
		}
	}
}

// Beside a load error, the requested packages and the dependencies they do
// not compile are built by two go commands, and each package by one of them:
// depuser compiles flockdep, so flockdep's one error is read once; mmap is
// reached only through taintuser, which imports plan9only and is not built,
// so mmap is built on its own and its block is kept in Raw beside flockdep's.
func TestLoadErrorBuildsEachPackageOnce(t *testing.T) {
	alone, err := Diagnose(Options{}, []string{fx + "mmap"})
	if err != nil {
		t.Fatal(err)
	}
	mm := find(alone.Failures, Mmap, "fixtures/mmap")
	if mm == nil {
		t.Fatalf("mmap alone: %+v", alone.Failures)
	}
	for _, tests := range []bool{false, true} {
		t.Run(map[bool]string{false: "build", true: "tests"}[tests], func(t *testing.T) {
			rep, err := Diagnose(Options{Tests: tests}, []string{fx + "depuser", fx + "taintuser", fx + "plan9only"})
			if err != nil {
				t.Fatal(err)
			}
			f := find(rep.Failures, Flock, "fixtures/flockdep")
			if f == nil || len(f.Msgs) != 1 {
				t.Errorf("want flockdep's one message once: %+v\nraw:\n%s", rep.Failures, rep.Raw)
			}
			if m := find(rep.Failures, Mmap, "fixtures/mmap"); m == nil || !reflect.DeepEqual(m.Msgs, mm.Msgs) {
				t.Errorf("mmap: want %q: %+v\nraw:\n%s", mm.Msgs, rep.Failures, rep.Raw)
			}
			if len(rep.Failures) != 3 || find(rep.Failures, Other, "fixtures/plan9only") == nil {
				t.Errorf("want flockdep, mmap and plan9only: %+v", rep.Failures)
			}
			for _, h := range []string{"# " + fxPath + "flockdep\n", "# " + fxPath + "mmap\n"} {
				if n := strings.Count(rep.Raw, h); n != 1 {
					t.Errorf("raw holds %q %d times:\n%s", h, n, rep.Raw)
				}
			}
		})
	}
}

// With Tests, what a requested test binary compiles includes its test's
// imports (testimp: flockdep is imported by the test only, read once), and a
// test binary whose test does not load compiles nothing (xtaint: flockdep is
// then built on its own, never left out).
func TestLoadErrorTestImports(t *testing.T) {
	for _, pkg := range []string{"testimp", "xtaint"} {
		t.Run(pkg, func(t *testing.T) {
			rep, err := Diagnose(Options{Tests: true}, []string{fx + pkg, fx + "plan9only"})
			if err != nil {
				t.Fatal(err)
			}
			if f := find(rep.Failures, Flock, "fixtures/flockdep"); f == nil || len(f.Msgs) != 1 {
				t.Errorf("want flockdep's one message once: %+v\nraw:\n%s", rep.Failures, rep.Raw)
			}
		})
	}
}

// go test's line for a package with no _test.go file names a package that
// built natively: notests builds everywhere and has no test, and the native
// half blames realerror alone.
func TestCompareNoTestFiles(t *testing.T) {
	c, err := Compare(Options{Tests: true}, []string{fx + "notests", fx + "realerror"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{fxPath + "realerror"}; c.Native == nil || !reflect.DeepEqual(c.Native.Failed, want) {
		t.Fatalf("native: %+v, want failed %v", c.Native, want)
	}
	if !strings.Contains(c.Native.Raw, "[no test files]") {
		t.Errorf("the native run printed no no-test-files line:\n%s", c.Native.Raw)
	}
}

// A no-test package that fails natively ends go test -c's output with a bare
// FAIL line, which blames nothing: notestbad alone and beside notests.
func TestCompareNoTestFailsNatively(t *testing.T) {
	for _, pkgs := range [][]string{{fx + "notestbad"}, {fx + "notestbad", fx + "notests"}} {
		c, err := Compare(Options{Tests: true}, pkgs)
		if err != nil {
			t.Fatalf("%v: %v", pkgs, err)
		}
		if want := []string{fxPath + "notestbad"}; c.Native == nil || !reflect.DeepEqual(c.Native.Failed, want) {
			t.Errorf("%v: native %+v, want failed %v", pkgs, c.Native, want)
		}
	}
}

// A wildcard matches oshelper/unixonly, which has only unix files and no
// test: the wasip1 go list drops it, and the native go test -c prints its
// no-test line. That line names a package that built natively, so the native
// half still blames the package that fails there (realerror, or notestbad,
// whose go test -c output also ends with a bare FAIL).
func TestCompareWildcardUnixOnly(t *testing.T) {
	for _, c := range []struct {
		pkgs []string
		want string
	}{
		{[]string{"realerror", "oshelper/..."}, "realerror"},
		{[]string{"realerror", "oshelper/unixonly/..."}, "realerror"},
		{[]string{"notestbad", "oshelper/..."}, "notestbad"},
	} {
		t.Run(strings.Join(c.pkgs, ","), func(t *testing.T) {
			var pkgs []string
			for _, p := range c.pkgs {
				pkgs = append(pkgs, fx+p)
			}
			cmp, err := Compare(Options{Tests: true}, pkgs)
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{fxPath + c.want}; cmp.Native == nil || !reflect.DeepEqual(cmp.Native.Failed, want) {
				t.Fatalf("native %+v, want failed %v", cmp.Native, want)
			}
			if line := "?   \t" + fxPath + "oshelper/unixonly\t[no test files]\n"; !strings.Contains(cmp.Native.Raw, line) {
				t.Errorf("the native run printed no %q:\n%s", line, cmp.Native.Raw)
			}
		})
	}
}

// With Tests, a requested package whose test binary does not load gets a
// setup failure from go test -c, and is then built as a package, so its own
// error is read once; without Tests it is built as a package first.
// selftaint: its internal test imports plan9only, and its clean external
// test comes after that one; requested alone and beside plan9only.
// testerruser: the same, beside testonly, whose test files alone fail
// (testonly's plain package still builds, so testerruser is not left out).
func TestLoadErrorRequestedTestDoesNotLoad(t *testing.T) {
	for _, c := range []struct {
		pkgs   []string
		target string // the package whose one Flock error is read once
	}{
		{[]string{"selftaint"}, "selftaint"},
		{[]string{"selftaint", "plan9only"}, "selftaint"},
		{[]string{"testonly", "testerruser"}, "testerruser"},
	} {
		for _, tests := range []bool{false, true} {
			var pkgs []string
			for _, p := range c.pkgs {
				pkgs = append(pkgs, fx+p)
			}
			rep, err := Diagnose(Options{Tests: tests}, pkgs)
			if err != nil {
				t.Fatal(err)
			}
			if f := find(rep.Failures, Flock, "fixtures/"+c.target); f == nil || len(f.Msgs) != 1 {
				t.Errorf("tests %v %v: want %s's one message once: %+v\nraw:\n%s", tests, c.pkgs, c.target, rep.Failures, rep.Raw)
			}
			if n := strings.Count(rep.Raw, c.target+".go:"); n != 1 {
				t.Errorf("tests %v %v: raw holds %s's error %d times:\n%s", tests, c.pkgs, c.target, n, rep.Raw)
			}
			if tests && find(rep.Failures, Other, "fixtures/plan9only") == nil { // without Tests only a request loads plan9only
				t.Errorf("tests %v %v: plan9only's load error is missing: %+v", tests, c.pkgs, rep.Failures)
			}
		}
	}
}

// Beside a load error flockdep, which fails, is compiled by one go command
// and its one message is read once, in both modes, whichever requested
// package reaches it: two clean ones (depuser, depuser2), a clean one and
// one whose test does not load (xtaint, selfdep: built as a package after
// the first group, unless it imports a package that group failed to
// compile), a test-only import (testimp, extimp: Tests only), a package with
// no test (notestuse).
func TestLoadErrorSharedDependency(t *testing.T) {
	for _, c := range []struct {
		pkgs     []string
		testOnly bool // only a _test.go file imports flockdep
	}{
		{pkgs: []string{"depuser", "depuser2", "plan9only"}},
		{pkgs: []string{"depuser", "xtaint", "plan9only"}},
		{pkgs: []string{"depuser", "selfdep", "plan9only"}},
		{pkgs: []string{"selfdep", "plan9only"}},
		{pkgs: []string{"selfdep"}},
		{pkgs: []string{"notestuse", "plan9only"}},
		{pkgs: []string{"notestuse"}},
		{pkgs: []string{"testimp", "plan9only"}, testOnly: true},
		{pkgs: []string{"extimp", "plan9only"}, testOnly: true},
	} {
		for _, tests := range []bool{false, true} {
			var pkgs []string
			for _, p := range c.pkgs {
				pkgs = append(pkgs, fx+p)
			}
			rep, err := Diagnose(Options{Tests: tests}, pkgs)
			if err != nil {
				t.Fatal(err)
			}
			want := 1
			if c.testOnly && !tests {
				want = 0
			}
			f := find(rep.Failures, Flock, "fixtures/flockdep")
			if (want == 0) != (f == nil) || (f != nil && len(f.Msgs) != want) {
				t.Errorf("tests %v %v: want flockdep's message %d times: %+v\nraw:\n%s", tests, c.pkgs, want, rep.Failures, rep.Raw)
			}
			if n := strings.Count(rep.Raw, "# "+fxPath+"flockdep\n"); n != want {
				t.Errorf("tests %v %v: raw holds flockdep's block %d times:\n%s", tests, c.pkgs, n, rep.Raw)
			}
		}
	}
}

// Beside a load error, the second go command builds only what the first does
// not compile: here every requested package is clean and compiles its own
// imports, so no second command runs, whichever of them is first or last. A
// go shim logs each wasip1 compile.
func TestLoadErrorSecondGroupEmpty(t *testing.T) {
	for _, tests := range []bool{false, true} {
		log := filepath.Join(t.TempDir(), "log")
		shim := goShim(t, `if [ "$GOOS" = wasip1 ] && [ "$1" != list ]; then echo "$*" >> "`+log+`"; fi`, "")
		rep, err := Diagnose(Options{Go: shim, Tests: tests}, []string{fx + "clean", fx + "depuser", fx + "notests", fx + "plan9only"})
		if err != nil {
			t.Fatal(err)
		}
		if f := find(rep.Failures, Flock, "fixtures/flockdep"); f == nil || len(f.Msgs) != 1 {
			t.Errorf("tests %v: want flockdep's one message once: %+v", tests, rep.Failures)
		}
		b, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		if lines := strings.Split(strings.TrimSpace(string(b)), "\n"); len(lines) != 1 {
			t.Errorf("tests %v: %d compiles, want 1:\n%s", tests, len(lines), b)
		}
	}
}

// Beside a load error (rdtop imports plan9only), flockdep and realerror both
// fail in the first go command, and each is imported by a package that is
// otherwise left for the second (depuser, erruser: rdtop is their only
// importer). Both importers are left out, so each failing package is compiled
// once: one message per error and one block per package in Raw, in both modes.
func TestLoadErrorTwoFailedInFirstGroup(t *testing.T) {
	for _, tests := range []bool{false, true} {
		rep, err := Diagnose(Options{Tests: tests}, []string{fx + "flockdep", fx + "realerror", fx + "rdtop"})
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			class Class
			pkg   string
		}{{Flock, "flockdep"}, {Other, "realerror"}} {
			if f := find(rep.Failures, c.class, "fixtures/"+c.pkg); f == nil || len(f.Msgs) != 1 {
				t.Errorf("tests %v: want %s's one message once: %+v\nraw:\n%s", tests, c.pkg, rep.Failures, rep.Raw)
			}
			h := "# " + fxPath + c.pkg
			if n := strings.Count(rep.Raw, h+"\n") + strings.Count(rep.Raw, h+" ["); n != 1 {
				t.Errorf("tests %v: raw holds %s's block %d times:\n%s", tests, c.pkg, n, rep.Raw)
			}
			if n := strings.Count(rep.Raw, c.pkg+".go:"); n != 1 {
				t.Errorf("tests %v: raw holds %s's error %d times:\n%s", tests, c.pkg, n, rep.Raw)
			}
		}
		if find(rep.Failures, Other, "fixtures/plan9only") == nil {
			t.Errorf("tests %v: plan9only's load error is missing: %+v", tests, rep.Failures)
		}
	}
}
