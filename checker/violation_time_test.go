package checker

// Tests of Violation.At (SPEC.md "Violation time"): the constructors, the
// source scan that makes every violation site of the package state its time,
// and the time of each timed class on a hand-written trace.

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker/internal/violation"
	"go.escoza.com/mangosim/trace"
)

// TestViolationTime: the zero value, NewViolation, Violationsf, noTime, a
// negative NewAt time and a JSON decode are untimed (-1); NewAt with at >= 0
// keeps at, 0 included; the JSON bytes of a timed violation are those of the
// untimed one, {"Class","Text"} with no time.
func TestViolationTime(t *testing.T) {
	const text = "store recovery: n0.1 exited 1 after a restart, with no disk error injected on n0: FATAL x at 5.000000000"
	const wantJSON = `{"Class":"store recovery","Text":"` + text + `"}`
	var dec Violation
	if err := json.Unmarshal([]byte(wantJSON), &dec); err != nil {
		t.Fatal(err)
	}
	var zero Violation
	for name, v := range map[string]Violation{
		"zero": zero, "NewViolation": NewViolation(text), "Violationsf": Violationsf("%s", text),
		"noTime": violationAt(noTime, "%s", text), "NewAt -1ns": violation.NewAt(text, -1),
		"NewAt -5s": violation.NewAt(text, -5*time.Second), "decoded": dec,
	} {
		if got := v.At(); got != -1 {
			t.Errorf("%s: At() = %v, want -1 (untimed)", name, got)
		}
	}
	for _, at := range []time.Duration{0, 1, 5 * time.Second} {
		for name, v := range map[string]Violation{"NewAt": violation.NewAt(text, at), "violationAt": violationAt(at, "%s", text)} {
			if v.At() != at || v.Text() != text || v.Class() != "store recovery" {
				t.Errorf("%s(%v): At %v, Text %q, Class %q", name, at, v.At(), v.Text(), v.Class())
			}
			b, err := json.Marshal(v)
			if err != nil || string(b) != wantJSON {
				t.Errorf("%s(%v): JSON %s (%v), want %s", name, at, b, err, wantJSON)
			}
			var back Violation
			if err := json.Unmarshal(b, &back); err != nil || back.At() != -1 || back.Text() != text {
				t.Errorf("%s(%v): decoded At %v Text %q (%v), want untimed", name, at, back.At(), back.Text(), err)
			}
		}
	}
	if b, _ := json.Marshal(NewViolation(text)); string(b) != wantJSON {
		t.Errorf("untimed JSON %s, want %s", b, wantJSON)
	}
}

// TestLineAt: a time field that parses is its virtual time; one that does
// not is noTime, never 0 (a violation whose line time cannot be read stays
// untimed).
func TestLineAt(t *testing.T) {
	for s, want := range map[string]time.Duration{
		"0.000000000": 0, "1.500000000": 1500 * ms, "9.750000000": 9750 * ms,
		"": noTime, "x": noTime, "1.5": noTime, "-1.000000000": noTime, "1.50000000x": noTime,
	} {
		if got := lineAt(s); got != want {
			t.Errorf("lineAt(%q) = %v, want %v", s, got, want)
		}
	}
}

// violationScan is what scanViolationSites found in package checker.
type violationScan struct {
	scanned  []string          // the non-test .go files scanned, violation.go excepted
	findings []string          // "file:line what": a way past the site scan (an untimed constructor, a name of the violation package other than Class, violationAt or viol not called directly, a timed forwarder other than (*parsed).viol's one)
	sites    map[string]string // class of a site's format -> its at expression ("" when two sites differ); "noTime" only for the package constant itself
	seen     map[string]int    // class -> number of sites
	forward  []string          // "file encl format at" of each timed site whose format names no class (a forwarder)
}

// violationPkgPath is the import path of checker/internal/violation.
const violationPkgPath = "go.escoza.com/mangosim/checker/internal/violation"

// scanFset holds every file the scan parses and every package it imports.
var scanFset = token.NewFileSet()

// checkerImports is the importer of package checker's dependencies, made once
// per test binary.
var checkerImports struct {
	once sync.Once
	imp  types.Importer
	err  error
}

// checkerImporter imports package checker's dependencies from the export
// data `go list -export -deps` names (the go command builds them into the
// build cache; no network). An error fails the test, never skips it.
func checkerImporter(t *testing.T) types.Importer {
	t.Helper()
	ci := &checkerImports
	ci.once.Do(func() {
		out, err := exec.Command("go", "list", "-export", "-deps", "-f", "{{if .Export}}{{.ImportPath}}\t{{.Export}}{{end}}", ".").Output()
		if ee, ok := err.(*exec.ExitError); ok {
			err = fmt.Errorf("%v: %s", err, ee.Stderr)
		}
		if err != nil {
			ci.err = fmt.Errorf("go list -export -deps .: %v", err)
			return
		}
		exp := map[string]string{}
		for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if path, file, ok := strings.Cut(l, "\t"); ok {
				exp[path] = file
			}
		}
		ci.imp = importer.ForCompiler(scanFset, "gc", func(path string) (io.ReadCloser, error) {
			f, ok := exp[path]
			if !ok {
				return nil, fmt.Errorf("no export data for %q", path)
			}
			return os.Open(f)
		})
	})
	if ci.err != nil {
		t.Fatal(ci.err)
	}
	return ci.imp
}

// scanEdit is a plant: in file, replace old (which must occur exactly once)
// with new; old "" adds file, which must not exist, with source new.
type scanEdit struct{ file, old, new string }

// scanParsed caches the parse of each file by name and source.
var scanParsed = map[string]struct {
	src string
	f   *ast.File
}{}

// checkPackage type-checks package checker from dir's non-test .go files
// (violation.go included), with plant applied when not nil. It returns the
// file names in order, their syntax, the package and the type information.
// A source that does not type-check fails the test.
func checkPackage(t *testing.T, dir string, plant *scanEdit) ([]string, map[string]*ast.File, *types.Package, *types.Info) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	src := map[string]string{}
	for _, e := range ents {
		if !e.IsDir() {
			b, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			src[e.Name()] = string(b)
		}
	}
	if plant != nil {
		old, ok := src[plant.file]
		switch {
		case plant.old == "" && ok, plant.old != "" && strings.Count(old, plant.old) != 1:
			t.Fatalf("plant %s: %q does not occur exactly once (or the new file exists)", plant.file, plant.old)
		case plant.old == "":
			src[plant.file] = plant.new
		default:
			src[plant.file] = strings.Replace(old, plant.old, plant.new, 1)
		}
	}
	var names []string
	files := map[string]*ast.File{}
	for _, name := range slices.Sorted(maps.Keys(src)) {
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		names = append(names, name)
		if c, ok := scanParsed[name]; ok && c.src == src[name] {
			files[name] = c.f
			continue
		}
		f, err := parser.ParseFile(scanFset, filepath.Join(dir, name), src[name], 0)
		if err != nil {
			t.Fatal(err)
		}
		scanParsed[name] = struct {
			src string
			f   *ast.File
		}{src[name], f}
		files[name] = f
	}
	var errs []string
	conf := types.Config{Importer: checkerImporter(t), Error: func(err error) { errs = append(errs, err.Error()) }}
	info := &types.Info{Uses: map[*ast.Ident]types.Object{}, Defs: map[*ast.Ident]types.Object{},
		Types: map[ast.Expr]types.TypeAndValue{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	var list []*ast.File
	for _, name := range names {
		list = append(list, files[name])
	}
	pkg, err := conf.Check("go.escoza.com/mangosim/checker", scanFset, list, info)
	if err != nil {
		t.Fatalf("type check of package checker (plant %+v):\n%s", plant, strings.Join(errs, "\n"))
	}
	return names, files, pkg, info
}

// siteScanner holds the objects the scan compares by identity, never by name.
type siteScanner struct {
	info     *types.Info
	vAt      types.Object          // the package func violationAt
	noTime   types.Object          // the package const noTime
	viol     types.Object          // the method (*parsed).viol
	violAt   types.Object          // viol's at parameter
	ctor     map[types.Object]bool // NewViolation, Violationsf
	vpkg     *types.Package        // checker/internal/violation
	vClass   types.Object          // violation.Class, the one name of vpkg allowed
	violFwd  bool                  // (*parsed).viol's forwarder was seen
	fileName string                // the file being scanned
}

// scanViolationSites type-checks package checker from dir (with plant, see
// checkPackage) and scans every file but violation.go. Every reference is
// judged by the object it denotes: a reference to NewViolation, Violationsf
// or a package-level name of checker/internal/violation other than Class is
// a finding; a reference to violationAt or (*parsed).viol is a site when it
// is the direct callee of a call (viol as a method value call), and a finding
// otherwise; a site's at is untimed only when it is the identifier of the
// package constant noTime.
func scanViolationSites(t *testing.T, dir string, plant *scanEdit) violationScan {
	t.Helper()
	names, files, pkg, info := checkPackage(t, dir, plant)
	scope := pkg.Scope()
	lookup := func(s *types.Scope, name string) types.Object {
		o := s.Lookup(name)
		if o == nil {
			t.Fatalf("no %s in %s", name, s)
		}
		return o
	}
	sc := siteScanner{info: info, vAt: lookup(scope, "violationAt"), noTime: lookup(scope, "noTime"),
		ctor: map[types.Object]bool{lookup(scope, "NewViolation"): true, lookup(scope, "Violationsf"): true}}
	sc.viol, _, _ = types.LookupFieldOrMethod(types.NewPointer(lookup(scope, "parsed").Type()), false, pkg, "viol")
	vf, ok := sc.viol.(*types.Func)
	if !ok {
		t.Fatalf("(*parsed).viol is %v, not a method", sc.viol)
	}
	sc.violAt = vf.Signature().Params().At(0)
	for _, p := range pkg.Imports() {
		if p.Path() == violationPkgPath {
			sc.vpkg = p
		}
	}
	if sc.vpkg == nil {
		t.Fatalf("package checker does not import %s", violationPkgPath)
	}
	sc.vClass = lookup(sc.vpkg.Scope(), "Class")
	s := violationScan{sites: map[string]string{}, seen: map[string]int{}}
	for _, name := range names {
		if name == "violation.go" {
			continue
		}
		s.scanned = append(s.scanned, name)
		sc.fileName = name
		sc.scanFile(&s, files[name])
	}
	return s
}

// scanFile scans one file: see scanViolationSites.
func (sc *siteScanner) scanFile(s *violationScan, f *ast.File) {
	callOf := map[*ast.Ident]*ast.CallExpr{} // the call whose Fun is the ident, or a selector whose Sel is the ident
	ast.Inspect(f, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			switch fn := c.Fun.(type) {
			case *ast.Ident:
				callOf[fn] = c
			case *ast.SelectorExpr:
				callOf[fn.Sel] = c
			}
		}
		return true
	})
	for _, decl := range f.Decls {
		enclName := "" // the enclosing top-level function, for the finding's text
		if fd, ok := decl.(*ast.FuncDecl); ok {
			enclName = fd.Name.Name
			if fd.Recv != nil && len(fd.Recv.List) == 1 {
				enclName = "(" + types.ExprString(fd.Recv.List[0].Type) + ")." + enclName
			}
		}
		ast.Inspect(decl, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !ok {
				return true
			}
			obj, c := sc.info.Uses[id], callOf[id]
			pos := sc.fileName + ":" + strconv.Itoa(scanFset.Position(id.Pos()).Line)
			if sc.otherViol(sc.info.Defs[id]) {
				s.findings = append(s.findings, pos+" viol method declared on another type or interface")
			}
			switch {
			case obj == nil:
			case obj == sc.vAt:
				if c == nil || c.Fun != id {
					s.findings = append(s.findings, pos+" violationAt not called directly")
					break
				}
				sc.site(s, c, 1, pos, enclName)
			case obj == sc.viol:
				var sel *ast.SelectorExpr
				if c != nil {
					sel, _ = c.Fun.(*ast.SelectorExpr)
				}
				if sel == nil || sc.info.Selections[sel] == nil || sc.info.Selections[sel].Kind() != types.MethodVal {
					s.findings = append(s.findings, pos+" viol not called as a method")
					break
				}
				sc.site(s, c, 2, pos, enclName)
			case sc.otherViol(obj):
				s.findings = append(s.findings, pos+" viol of another type or interface (dispatch that does not name (*parsed).viol)")
			case sc.ctor[obj]:
				s.findings = append(s.findings, pos+" "+obj.Name())
			case obj.Pkg() == sc.vpkg && obj.Parent() == sc.vpkg.Scope() && obj != sc.vClass:
				s.findings = append(s.findings, pos+" violation."+obj.Name())
			}
			return true
		})
	}
}

// otherViol reports whether o is a method named viol other than
// (*parsed).viol: an interface's or a type constraint's viol (a call through
// it dispatches to (*parsed).viol without denoting it), or another type's.
// The name only widens what is flagged: the one viol allowed is the object.
func (sc *siteScanner) otherViol(o types.Object) bool {
	f, ok := o.(*types.Func)
	return ok && f.Name() == "viol" && o != sc.viol
}

// site records the call c to violationAt (format argument 1) or viol
// (format argument 2) at pos, inside the top-level function enclName.
func (sc *siteScanner) site(s *violationScan, c *ast.CallExpr, fmtArg int, pos, enclName string) {
	if len(c.Args) <= fmtArg {
		s.findings = append(s.findings, pos+" site with no format argument")
		return
	}
	class, format := "(non-literal)", "(non-literal)"
	if tv := sc.info.Types[c.Args[fmtArg]]; tv.Value != nil && tv.Value.Kind() == constant.String {
		format = constant.StringVal(tv.Value)
		class = Class(format)
	}
	at := types.ExprString(c.Args[0])
	atID, _ := c.Args[0].(*ast.Ident)
	untimed := atID != nil && sc.info.Uses[atID] == sc.noTime
	if !untimed && at == "noTime" {
		at = "noTime (not the package constant)"
	}
	if strings.Contains(class, "%") || class == "(non-literal)" {
		// No class in the format: the class comes from an argument the
		// scan does not read. Untimed, it can give no class a time;
		// timed, it is a forwarder: the one allowed passes viol's own at
		// parameter (so it is inside (*parsed).viol), and every other is
		// a finding.
		if !untimed {
			ownAt := atID != nil && sc.info.Uses[atID] == sc.violAt
			if !ownAt || sc.violFwd {
				s.findings = append(s.findings, pos+" timed forwarder "+enclName+" "+format+" "+at+" (only one, in (*parsed).viol with its own at, is allowed)")
			} else {
				sc.violFwd = true
			}
			s.forward = append(s.forward, sc.fileName+" "+enclName+" "+format+" "+at)
			return
		}
		class = "(no class in the format)"
	}
	if prev, ok := s.sites[class]; ok && prev != at {
		at = ""
	}
	s.sites[class] = at
	s.seen[class]++
}

// problems is every reason TestViolationSitesDeclareTime fails on s.
func (s violationScan) problems() []string {
	out := slices.Clone(s.findings)
	if !slices.Equal(s.forward, violForward) {
		out = append(out, fmt.Sprintf("timed sites whose format names no class (forwarders): %q, want exactly %q", s.forward, violForward))
	}
	for _, class := range slices.Sorted(maps.Keys(s.sites)) {
		w, timed := timedSites[class]
		if !timed {
			w = "noTime"
		}
		if at := s.sites[class]; at != w {
			out = append(out, fmt.Sprintf("class %q: sites pass at %q, want %q (SPEC.md \"Violation time\")", class, at, w))
		}
	}
	for _, class := range slices.Sorted(maps.Keys(timedSites)) {
		if s.seen[class] == 0 {
			out = append(out, fmt.Sprintf("timed class %q: no site found", class))
		}
	}
	if n := len(s.sites); n < 23 {
		out = append(out, fmt.Sprintf("%d site classes, want at least 23: %v", n, s.seen))
	}
	return out
}

// timedSites is SPEC.md's timed-class table as the sites spell it: class ->
// the at expression of every site of that class. Every class not listed
// here passes noTime.
var timedSites = map[string]string{
	"ack-without-effect":            "e.At",
	"lease exclusivity":             "lo",
	"log matching (stored entries)": "time.Duration(t)",
	"store recovery":                "c.exitAt",
	"guest fatal":                   "lineAt(f[0])",
	"store unreadable":              "r.t",
}

// violForward is the one forwarding site allowed: (*parsed).viol passes its
// own at and the text it built (its callers are scanned as sites by class).
var violForward = []string{"parse.go (*parsed).viol %s%s at"}

// fencingSite is the start of kit.go's fencing site, an untimed class the
// plants below try to give a time.
const fencingSite = `violationAt(noTime, "fencing: lease %q granted`

// violationPlants are edits of package checker, each type-checked with the
// package: want "" means the scan must find nothing (the edit is allowed, or
// a file the scan does not read), else one problem must contain want. (A dot
// import of the violation package does not type-check in package checker:
// its Violation and Class collide with the package's own.)
var violationPlants = []struct {
	name string
	edit scanEdit
	want string
}{
	{"NewViolation call", scanEdit{"a.go", "", "package checker\nfunc a() { _ = NewViolation(\"x\") }\n"}, "a.go:2 NewViolation"},
	{"Violationsf call", scanEdit{"b.go", "", "package checker\nfunc b() { _ = Violationsf(\"x: %d\", 1) }\n"}, "b.go:2 Violationsf"},
	{"renamed violation import", scanEdit{"c.go", "", "package checker\nimport v \"" + violationPkgPath + "\"\nfunc c() { _ = v.New(\"x\") }\n"}, "c.go:3 violation.New"},
	{"NewViolation value", scanEdit{"d.go", "", "package checker\nvar d = NewViolation\n"}, "d.go:2 NewViolation"},
	{"violation.Class allowed", scanEdit{"e.go", "", "package checker\nimport \"" + violationPkgPath + "\"\nfunc e() string { return violation.Class(\"x\") }\n"}, ""},
	{"violation.NewAt", scanEdit{"f.go", "", "package checker\nimport \"" + violationPkgPath + "\"\nfunc f() { _ = violation.NewAt(\"x\", 1) }\n"}, "f.go:3 violation.NewAt"},
	{"paren call", scanEdit{"h.go", "", "package checker\nfunc h() { _ = (violationAt)(1, \"fencing: x\") }\n"}, "h.go:2 violationAt not called directly"},
	{"func value", scanEdit{"i.go", "", "package checker\nvar mk = violationAt\n"}, "i.go:2 violationAt not called directly"},
	{"func argument", scanEdit{"j.go", "", "package checker\nimport \"time\"\nfunc j(func(time.Duration, string, ...any) Violation) {}\nfunc j2() { j(violationAt) }\n"}, "j.go:4 violationAt not called directly"},
	{"alias", scanEdit{"al.go", "", "package checker\nfunc al() { f := violationAt; _ = f(1, \"fencing: x\") }\n"}, "al.go:2 violationAt not called directly"},
	{"method value", scanEdit{"k.go", "", "package checker\nfunc (p *parsed) k() { v := p.viol; v(1, nil, \"fencing: x\") }\n"}, "k.go:2 viol not called as a method"},
	{"paren method call", scanEdit{"l.go", "", "package checker\nfunc (p *parsed) l() { (p.viol)(1, nil, \"fencing: x\") }\n"}, "l.go:2 viol not called as a method"},
	{"method expression (Z3)", scanEdit{"parse.go", "p.viol(noTime, []ref{whoRef(prev, p.leaderAt[term])", "(*parsed).viol(p, 0, []ref{whoRef(prev, p.leaderAt[term])"}, "viol not called as a method"},
	{"untimed sites allowed", scanEdit{"ok.go", "", "package checker\nfunc ok() { _ = violationAt(noTime, \"fencing: x\") }\nfunc (p *parsed) ok2() { p.viol(noTime, nil, \"fencing: y\") }\nfunc ok3() { _ = violationAt(noTime, \"%s\", \"x\") }\n"}, ""},
	{"violation.go not scanned", scanEdit{"violation.go", "func Texts(", "var _ = NewViolation(\"x\")\n\nfunc Texts("}, ""},
	{"test file not read", scanEdit{"plant_test.go", "", "package checker\nvar p = NewViolation(\"x\")\n"}, ""},
	{"non-go file not read", scanEdit{"notgo.go.txt", "", "NewViolation(\"x\")\n"}, ""},
	{"last file read", scanEdit{"zz_lastfile.go", "", "package checker\nfunc z() { _ = Violationsf(\"y\") }\n"}, "zz_lastfile.go:2 Violationsf"},
	{"func literal forwarder (Y1)", scanEdit{"kit.go", fencingSite, `func(at time.Duration, f string, a ...any) Violation { return violationAt(at, "%s%s", fmt.Sprintf(f, a...), "") }(e.At, "fencing: lease %q granted`}, "timed forwarder Fencing %s%s at"},
	{"func literal parameter named noTime (Z1)", scanEdit{"kit.go", fencingSite, `func(noTime time.Duration, f string, a ...any) Violation { return violationAt(noTime, "%s%s", fmt.Sprintf(f, a...), "") }(e.At, "fencing: lease %q granted`}, "timed forwarder Fencing %s%s noTime (not the package constant)"},
	{"noTime := before a site (Z2)", scanEdit{"kit.go", "violations = append(violations, " + fencingSite, "noTime := e.At\n\t\t\t\tviolations = append(violations, " + fencingSite}, `class "fencing": sites pass at`},
	{"var noTime in a block", scanEdit{"kit.go", "violations = append(violations, " + fencingSite, "var noTime = e.At\n\t\t\t\tviolations = append(violations, " + fencingSite}, `class "fencing": sites pass at`},
	{"another constant equal to noTime", scanEdit{"nt.go", "", "package checker\nconst nt = noTime\nfunc nt1() { _ = violationAt(nt, \"fencing: x\") }\n"}, `class "fencing": sites pass at`},
	{"named helper forwarder", scanEdit{"n.go", "", "package checker\nimport (\n\"fmt\"\n\"time\"\n)\nfunc w(at time.Duration, f string, a ...any) Violation { return violationAt(at, \"%s%s\", fmt.Sprintf(f, a...), \"\") }\n"}, "n.go:6 timed forwarder w %s%s at"},
	{"non-literal format forwarder", scanEdit{"o.go", "", "package checker\nimport \"time\"\nfunc o(at time.Duration, f string, a ...any) Violation { return violationAt(at, f, a...) }\n"}, "o.go:3 timed forwarder o (non-literal) at"},
	{"named constant format is its class", scanEdit{"nc.go", "", "package checker\nconst fencingFmt = \"fencing: x\"\nfunc nc(e KitEvent) { _ = violationAt(e.At, fencingFmt) }\n"}, `class "fencing": sites pass at`},
	{"second forwarder in viol", scanEdit{"parse.go", `violationAt(at, "%s%s", fmt.Sprintf(f, a...), p.am.tagFor(refs...)))`, `violationAt(at, "%s%s", fmt.Sprintf(f, a...), p.am.tagFor(refs...)), violationAt(at, "%s%s", "x", ""))`}, "timed forwarder (*parsed).viol %s%s at"},
	{"viol forwards a shadowed at", scanEdit{"parse.go", "\tp.rep.Violations = append(p.rep.Violations, violationAt(at, \"%s%s\", fmt.Sprintf(f, a...), p.am.tagFor(refs...)))", "\tif at := time.Duration(p.last); at >= 0 {\n\t\tp.rep.Violations = append(p.rep.Violations, violationAt(at, \"%s%s\", fmt.Sprintf(f, a...), p.am.tagFor(refs...)))\n\t}"}, "timed forwarder (*parsed).viol %s%s at"},
	{"viol forwards a closure's at", scanEdit{"parse.go", `p.rep.Violations = append(p.rep.Violations, violationAt(at, "%s%s", fmt.Sprintf(f, a...), p.am.tagFor(refs...)))`, `p.rep.Violations = append(p.rep.Violations, func(at time.Duration) Violation { return violationAt(at, "%s%s", fmt.Sprintf(f, a...), p.am.tagFor(refs...)) }(time.Duration(p.last)))`}, "timed forwarder (*parsed).viol %s%s at"},
	{"shadowed violationAt forwards", scanEdit{"sv.go", "", "package checker\nimport \"time\"\nfunc sv(e KitEvent) Violation {\n\tviolationAt := func(_ time.Duration, f string, a ...any) Violation { return violationAt(e.At, f, a...) }\n\treturn violationAt(noTime, \"fencing: x\")\n}\n"}, "sv.go:4 timed forwarder sv (non-literal) e.At"},
	{"shadowed violationAt is no site", scanEdit{"sv2.go", "", "package checker\nimport \"time\"\nfunc sv2(e KitEvent) Violation {\n\tviolationAt := func(time.Duration, string, ...any) Violation { return Violation{} }\n\treturn violationAt(e.At, \"fencing: x\")\n}\n"}, ""},
	{"anonymous interface conversion, several-site class (N1b)", scanEdit{"checker.go", `p.viol(noTime, []ref{whoRef(a.who, a.t), nodeRef(o.Node, o.Ret)}, "acked write lost`, `interface{ viol(time.Duration, []ref, string, ...any) }(p).viol(1, []ref{whoRef(a.who, a.t), nodeRef(o.Node, o.Ret)}, "acked write lost`}, "checker.go:694 viol of another type or interface"},
	{"anonymous interface conversion, one-site class (N1)", scanEdit{"parse.go", `p.viol(noTime, []ref{whoRef(prev.who, prev.t), whoRef(who, t)}, "state machine chain`, `interface{ viol(time.Duration, []ref, string, ...any) }(p).viol(1, []ref{whoRef(prev.who, prev.t), whoRef(who, t)}, "state machine chain`}, "viol of another type or interface"},
	{"generic constraint (N2)", scanEdit{"parse.go", "func (p *parsed) viol(", "func gviol[P interface{ viol(time.Duration, []ref, string, ...any) }](p P, at time.Duration) { p.viol(at, nil, \"election safety: x\") }\n\nfunc (p *parsed) viol("}, "viol of another type or interface"},
	{"named interface", scanEdit{"ni.go", "", "package checker\nimport \"time\"\ntype violer interface{ viol(time.Duration, []ref, string, ...any) }\nfunc (p *parsed) ni() { var v violer = p; v.viol(1, nil, \"election safety: x\") }\n"}, "ni.go:4 viol of another type or interface"},
	{"interface declaring viol, unused", scanEdit{"nd.go", "", "package checker\nimport \"time\"\ntype violer interface{ viol(time.Duration, []ref, string, ...any) }\n"}, "nd.go:3 viol method declared on another type or interface"},
	{"embedded interface", scanEdit{"ne.go", "", "package checker\nimport \"time\"\ntype violer interface{ viol(time.Duration, []ref, string, ...any) }\ntype violer2 interface{ violer }\nfunc (p *parsed) ne() { var v violer2 = p; v.viol(1, nil, \"election safety: x\") }\n"}, "ne.go:5 viol of another type or interface"},
	{"multi-value argument", scanEdit{"mv.go", "", "package checker\nimport \"time\"\nfunc two() (time.Duration, string) { return noTime, \"fencing: x\" }\nfunc mv() { _ = violationAt(two()) }\n"}, "mv.go:4 site with no format argument"},
}

// TestViolationSitesDeclareTime: no non-test file of package checker other
// than violation.go reaches an untimed constructor, so every violation the
// package makes goes through violationAt or viol, and each such site passes
// the at the timed-class table names, or noTime. The scan type-checks the
// package and compares objects, not names; it reads every file (the list is
// checked), and each plant shows it flags one form, or allows it.
func TestViolationSitesDeclareTime(t *testing.T) {
	s := scanViolationSites(t, ".", nil)
	all, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, f := range all {
		if !strings.HasSuffix(f, "_test.go") && f != "violation.go" {
			want = append(want, f)
		}
	}
	sort.Strings(want)
	if !slices.Equal(s.scanned, want) || len(want) < 10 {
		t.Fatalf("scanned %q, want every non-test file but violation.go: %q", s.scanned, want)
	}
	for _, p := range s.problems() {
		t.Error(p)
	}
	for _, pl := range violationPlants {
		got := scanViolationSites(t, ".", &pl.edit).problems()
		t.Logf("plant %q: %q", pl.name, got)
		hit := slices.ContainsFunc(got, func(p string) bool { return pl.want != "" && strings.Contains(p, pl.want) })
		if pl.want == "" && len(got) > 0 || pl.want != "" && !hit {
			t.Errorf("plant %q: problems %q, want one containing %q", pl.name, got, pl.want)
		}
	}
}

// lineTimes is the virtual time of every line of tr whose time field parses.
func lineTimes(tr []byte) map[time.Duration]bool {
	out := map[time.Duration]bool{}
	for _, l := range strings.Split(string(tr), "\n") {
		if f := strings.Fields(l); len(f) > 0 {
			if ns, ok := trace.ParseTime(f[0]); ok {
				out[time.Duration(ns)] = true
			}
		}
	}
	return out
}

// TestViolationTimesGolden: on each timeFixtures trace, Check's violations
// have exactly the classes and times listed (the time of the named line, not
// an earlier line's); on every trace TestReportsUnchanged reads (the corpus
// included), a violation of a timed class has the time of a line of its trace
// and every other class is untimed (-1).
func TestViolationTimesGolden(t *testing.T) {
	type cv struct {
		class string
		at    time.Duration
	}
	want := map[string][]cv{
		"ack-without-effect":             {{"ack-without-effect", 4 * ms}},
		"lease exclusivity":              {{"lease exclusivity", 50 * ms}},
		"log matching (stored entries)":  {{"log matching (stored entries)", 1500 * ms}},
		"store recovery":                 {{"store recovery", 9750 * ms}},
		"guest fatal":                    {{"guest fatal", 5000 * ms}},
		"store unreadable (restart)":     {{"ack-without-effect", 19000 * ms}, {"store unreadable", 7001 * ms}},
		"store unreadable (dump reopen)": {{"ack-without-effect", 19000 * ms}, {"store unreadable", 18000 * ms}},
	}
	fx := timeFixtures()
	if len(fx) != len(want) {
		t.Fatalf("%d fixtures, %d expectations", len(fx), len(want))
	}
	for _, f := range fx {
		var got []cv
		for _, v := range Check(f.trace, 3).Violations {
			got = append(got, cv{v.Class(), v.At()})
		}
		if w, ok := want[f.name]; !ok || !slices.Equal(got, w) {
			t.Errorf("%s: (class, At) %v, want %v", f.name, got, w)
		}
	}
	timedClass := map[string]bool{}
	for c := range timedSites {
		timedClass[c] = true
	}
	n := 0
	for name, tr := range reportTraces(t) {
		lt := lineTimes(tr)
		for _, v := range Check(tr, 3).Violations {
			n++
			switch at := v.At(); {
			case timedClass[v.Class()] && (at < 0 || !lt[at]):
				t.Errorf("%s: %q: At %v is not the time of a line of the trace", name, v.Text(), at)
			case !timedClass[v.Class()] && at != -1:
				t.Errorf("%s: %q: class %q is untimed, At %v", name, v.Text(), v.Class(), at)
			}
		}
	}
	if n < 100 {
		t.Fatalf("%d violations over the traces, want at least 100", n)
	}
}
