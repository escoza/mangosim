package trace

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// sitesGolden pins every host tracef call site (refactor step 11, layer 1).
const sitesGolden = "testdata/tracef-sites.golden"

// tracefSite is one host tracef call: where it is and what it prints.
type tracefSite struct {
	Func   string // enclosing declaration: "name", "(*T).name", "(T).name" or "var name"
	Ord    int    // index among Func's tracef calls, in source order, from 0
	File   string // base name of the host file (logged, not in the golden)
	Line   int    // the call's line in File (logged, not in the golden)
	Who    string // the who argument, as types.ExprString prints it
	Format string // the format, resolved: a literal's value or a disk or trace constant's
	Const  bool   // the format is a disk.X or trace.X constant, not a literal
	Args   string // the remaining arguments, ExprString each, joined by ", "; "-" for none
}

// row is the site's golden line: function, ordinal, who, quoted format,
// arguments, tab-separated. File and Const are left out, so a site moved to
// another file, or a literal replaced by a constant of the same value, keeps
// its row.
func (s tracefSite) row() string {
	return strings.Join([]string{s.Func, strconv.Itoa(s.Ord), s.Who, strconv.Quote(s.Format), s.Args}, "\t")
}

// funcKey names a function declaration as the sites golden keys it.
func funcKey(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	return "(" + types.ExprString(fd.Recv.List[0].Type) + ")." + fd.Name.Name
}

// declBody is a top-level declaration that may hold tracef calls: a
// function's body, keyed by funcKey, or a package var's value ("var name",
// as host/faultkinds.go's faultKinds table holds its plan lines).
type declBody struct {
	key  string   // funcKey, or "var " and the var's name
	node ast.Node // the body or the value expression
}

// declBodies is every function body and package var value of f, in source
// order.
func declBodies(f *ast.File) []declBody {
	var out []declBody
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Body != nil {
				out = append(out, declBody{funcKey(d), d.Body})
			}
		case *ast.GenDecl:
			if d.Tok != token.VAR {
				continue
			}
			for _, sp := range d.Specs {
				vs := sp.(*ast.ValueSpec)
				for i, v := range vs.Values {
					out = append(out, declBody{"var " + vs.Names[i].Name, v})
				}
			}
		}
	}
	return out
}

// isTracefSel reports whether n is a selector of a method or field named
// tracef (s.tracef, n.sim.tracef), called or not.
func isTracefSel(n ast.Node) (*ast.SelectorExpr, bool) {
	sel, ok := n.(*ast.SelectorExpr)
	return sel, ok && sel.Sel.Name == "tracef"
}

// elided names the part of e that types.ExprString shortens, so the golden
// could not pin it: a func literal (printed "(func() T literal)") or a
// composite literal (its elements printed "…"); "" when e prints in full.
// Those are the printer's only shortening cases (go/types exprstring.go);
// its other fallback, "(ast: T)", prints a BadExpr, which a parse error
// reports first, or a KeyValueExpr, which only a composite literal holds.
func elided(e ast.Expr) string {
	why := ""
	ast.Inspect(e, func(n ast.Node) bool {
		switch n.(type) {
		case *ast.FuncLit:
			why = "a func literal"
		case *ast.CompositeLit:
			why = "a composite literal"
		}
		return why == ""
	})
	return why
}

// tracefScan is what scanTracef reads from one package directory.
type tracefScan struct {
	sites  []tracefSite // every tracef call site, sorted by function and ordinal
	header string       // the first string literal of the tracef method's body: the line prefix format
	errs   []string     // one per refused shape: "<file>:<line>:<col>: <why>", or "<dir>: <why>"
}

// scanTracef parses dir/*.go (not its tests) and returns every tracef call
// site; consts resolves a pkg.Name format (the disk and trace string
// constants, by package name). It refuses each shape the golden could not
// pin, with its own message: no .go file; no site; a tracef selector that
// is not the direct callee of a call (a method value, f := s.tracef); a
// call through parentheses, (s.tracef)(...), refused rather than stripped
// since the host writes none; a call with under 2 arguments; a format that
// is not a string literal or a known constant (the message names the
// node, so a concat and a local const differ); a who or argument holding
// a func or composite literal; a tracef selector outside a function or
// package var declaration.
func scanTracef(dir string, consts map[string]map[string]string) tracefScan {
	var sc tracefScan
	fset := token.NewFileSet()
	errf := func(n ast.Node, format string, args ...any) {
		sc.errs = append(sc.errs, fset.Position(n.Pos()).String()+": "+fmt.Sprintf(format, args...))
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	nfiles := 0
	for _, fn := range files {
		if strings.HasSuffix(fn, "_test.go") {
			continue
		}
		nfiles++
		f, err := parser.ParseFile(fset, fn, nil, 0)
		if err != nil {
			sc.errs = append(sc.errs, err.Error())
			continue
		}
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == "tracef" && fd.Recv != nil && fd.Body != nil {
				ast.Inspect(fd.Body, func(m ast.Node) bool {
					if lit, ok := m.(*ast.BasicLit); ok && lit.Kind == token.STRING && sc.header == "" {
						sc.header, _ = strconv.Unquote(lit.Value)
					}
					return true
				})
			}
		}
		inDecl := map[*ast.SelectorExpr]bool{} // tracef selectors inside a declBody
		for _, b := range declBodies(f) {
			ord := 0
			callee := map[*ast.SelectorExpr]bool{} // selectors that are a call's Fun, refused or not
			ast.Inspect(b.node, func(n ast.Node) bool {
				if sel, ok := isTracefSel(n); ok {
					inDecl[sel] = true
					if !callee[sel] {
						errf(sel, "tracef referenced, not called (a method value)")
					}
					return true
				}
				c, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				fun := c.Fun
				for p, isParen := fun.(*ast.ParenExpr); isParen; p, isParen = fun.(*ast.ParenExpr) {
					fun = p.X
				}
				sel, ok := isTracefSel(fun)
				if !ok {
					return true
				}
				callee[sel] = true
				if fun != c.Fun {
					errf(c, "tracef called through parentheses")
					return true
				}
				s, ok := tracefCall(c, errf, consts)
				s.Func, s.Ord, s.File, s.Line = b.key, ord, filepath.Base(fn), fset.Position(c.Pos()).Line
				ord++
				if ok {
					sc.sites = append(sc.sites, s)
				}
				return true
			})
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := isTracefSel(n); ok && !inDecl[sel] {
				errf(sel, "tracef outside a function or package var declaration")
			}
			return true
		})
	}
	switch {
	case nfiles == 0:
		sc.errs = append(sc.errs, dir+": no .go file")
	case len(sc.sites) == 0:
		sc.errs = append(sc.errs, dir+": no tracef call")
	}
	sort.SliceStable(sc.sites, func(i, j int) bool {
		if sc.sites[i].Func != sc.sites[j].Func {
			return sc.sites[i].Func < sc.sites[j].Func
		}
		return sc.sites[i].Ord < sc.sites[j].Ord
	})
	return sc
}

// tracefCall reads one direct tracef call's who, format and arguments
// into a site (Func, Ord, File and Line left to the caller); ok is false
// when the call has under 2 arguments or its format does not resolve.
// A who or argument holding an elided literal is reported but kept.
func tracefCall(c *ast.CallExpr, errf func(ast.Node, string, ...any), consts map[string]map[string]string) (tracefSite, bool) {
	s := tracefSite{Args: "-"}
	if len(c.Args) < 2 {
		errf(c, "tracef with %d arguments", len(c.Args))
		return s, false
	}
	switch a := c.Args[1].(type) {
	case *ast.BasicLit:
		if a.Kind != token.STRING {
			errf(c, "tracef format %s is not a string literal but %v", a.Value, a.Kind)
			return s, false
		}
		s.Format, _ = strconv.Unquote(a.Value)
	case *ast.SelectorExpr:
		x, ok := a.X.(*ast.Ident)
		if ok {
			s.Format, ok = consts[x.Name][a.Sel.Name]
		}
		if !ok {
			errf(c, "tracef format %s is not a disk or trace string constant", types.ExprString(a))
			return s, false
		}
		s.Const = true
	default:
		errf(c, "tracef format is a %T, not a string literal or a disk or trace constant", a)
		return s, false
	}
	s.Who = types.ExprString(c.Args[0])
	if why := elided(c.Args[0]); why != "" {
		errf(c, "tracef who %q holds %s, which types.ExprString elides", s.Who, why)
	}
	var args []string
	for _, a := range c.Args[2:] {
		x := types.ExprString(a)
		if why := elided(a); why != "" {
			errf(c, "tracef argument %q holds %s, which types.ExprString elides", x, why)
		}
		args = append(args, x)
	}
	if c.Ellipsis.IsValid() && len(args) > 0 {
		args[len(args)-1] += "..."
	}
	if len(args) > 0 {
		s.Args = strings.Join(args, ", ")
	}
	return s, true
}

// reporter is the part of *testing.T that scanOrFail uses, so a test can
// record what it reports.
type reporter interface {
	Helper()
	Error(args ...any)
	FailNow()
}

// scanOrFail is scanTracef(dir, consts) with every refused shape an error
// on t; a scan with no site stops t.
func scanOrFail(t reporter, dir string, consts map[string]map[string]string) tracefScan {
	t.Helper()
	sc := scanTracef(dir, consts)
	for _, e := range sc.errs {
		t.Error(e)
	}
	if len(sc.sites) == 0 {
		t.FailNow()
	}
	return sc
}

// hostTracef is scanOrFail of ../host with the disk and trace constants.
func hostTracef(t *testing.T) tracefScan {
	t.Helper()
	fset := token.NewFileSet()
	return scanOrFail(t, "../host", map[string]map[string]string{"disk": pkgConsts(t, fset, "../disk"), "trace": pkgConsts(t, fset, "../trace")})
}

// tracefSites is every host tracef call site (hostTracef's sites).
func tracefSites(t *testing.T) []tracefSite {
	t.Helper()
	return hostTracef(t).sites
}

// sitesText is the golden file's text for sites: one row per line.
func sitesText(sites []tracefSite) string {
	var b strings.Builder
	for _, s := range sites {
		b.WriteString(s.row())
		b.WriteByte('\n')
	}
	return b.String()
}

// lineDiff lists the lines of want that got lacks ("-") and the lines of
// got that want lacks ("+"), each in its file's order, counted as
// multisets; "" when the two hold the same lines.
func lineDiff(got, want string) string {
	count := func(s string) map[string]int {
		m := map[string]int{}
		for _, l := range strings.SplitAfter(s, "\n") {
			m[l]++
		}
		return m
	}
	g, w := count(got), count(want)
	var b strings.Builder
	for _, side := range []struct {
		text      string
		mine, oth map[string]int
		mark      string
	}{{want, w, g, "-"}, {got, g, w, "+"}} {
		seen := map[string]int{}
		for _, l := range strings.SplitAfter(side.text, "\n") {
			seen[l]++
			if seen[l] > side.oth[l] && l != "" {
				fmt.Fprintf(&b, "%s %q\n", side.mark, strings.TrimSuffix(l, "\n"))
			}
		}
	}
	return b.String()
}

// TestTracefSitesGolden: every host tracef site's function, ordinal, who,
// resolved format and arguments equal the golden file
// (the plan document layer 1). A literal replaced by a
// constant of the same value, or a function moved to another file, keeps
// the file; a changed format, who or argument, or an added or removed
// site, is a diff. MANGOSIM_UPDATE_TRACEF_SITES=1 rewrites the file.
func TestTracefSitesGolden(t *testing.T) {
	sites := tracefSites(t)
	got := sitesText(sites)
	perFile, consts, formats := map[string]int{}, 0, map[string]bool{}
	for _, s := range sites {
		perFile[s.File]++
		formats[s.Format] = true
		if s.Const {
			consts++
		}
	}
	names := make([]string, 0, len(perFile))
	for f := range perFile {
		names = append(names, f)
	}
	sort.Strings(names)
	var pf []string
	for _, f := range names {
		pf = append(pf, fmt.Sprintf("%s %d", f, perFile[f]))
	}
	t.Logf("%d sites (%d constant formats), %d distinct formats; per file: %s", len(sites), consts, len(formats), strings.Join(pf, ", "))
	if os.Getenv("MANGOSIM_UPDATE_TRACEF_SITES") == "1" {
		if err := os.WriteFile(sitesGolden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(sitesGolden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("host tracef sites differ from %s (MANGOSIM_UPDATE_TRACEF_SITES=1 re-records):\n%s", sitesGolden, lineDiff(got, string(want)))
	}
}

// TestLineDiff pins lineDiff on the shapes a golden diff meets: equal,
// changed, added, removed, a duplicated line, and a missing final newline.
func TestLineDiff(t *testing.T) {
	for _, c := range []struct{ got, want, diff string }{
		{"a\nb\n", "a\nb\n", ""},
		{"a\nc\n", "a\nb\n", "- \"b\"\n+ \"c\"\n"},
		{"a\nb\nc\n", "a\nb\n", "+ \"c\"\n"},
		{"a\n", "a\nb\n", "- \"b\"\n"},
		{"a\na\n", "a\n", "+ \"a\"\n"},
		{"a\nb", "a\nb\n", "- \"b\"\n+ \"b\"\n"},
		{"", "", ""},
	} {
		if d := lineDiff(c.got, c.want); d != c.diff {
			t.Errorf("lineDiff(%q, %q) = %q, want %q", c.got, c.want, d, c.diff)
		}
	}
}

// TestScanTracefRefuses runs scanTracef on testdata/tracefbad: each
// refused shape fails with its own message on its own line, nothing else
// fails, and the accepted sites (also the ones whose literal argument is
// refused) and the header read as written.
func TestScanTracefRefuses(t *testing.T) {
	const dir = "testdata/tracefbad"
	file := filepath.Join(dir, "bad.go")
	src, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	marks := map[string]int{} // fixture row -> line of its shape
	for i, l := range strings.Split(string(src), "\n") {
		if r, ok := strings.CutPrefix(strings.TrimSpace(l), "// bad: "); ok {
			marks[r] = i + 2
		}
	}
	rows := []struct{ row, msg string }{
		{"outside", "tracef outside a function or package var declaration"},
		{"method value", "tracef referenced, not called (a method value)"},
		{"paren", "tracef called through parentheses"},
		{"func literal", `tracef argument "(func() string literal)()" holds a func literal, which types.ExprString elides`},
		{"composite literal", `tracef argument "[]int{…}" holds a composite literal, which types.ExprString elides`},
		{"who func literal", `tracef who "(func() string literal)()" holds a func literal, which types.ExprString elides`},
		{"concat", "tracef format is a *ast.BinaryExpr, not a string literal or a disk or trace constant"},
		{"local const", "tracef format is a *ast.Ident, not a string literal or a disk or trace constant"},
		{"one arg", "tracef with 1 arguments"},
		{"int literal", "tracef format 5 is not a string literal but INT"},
		{"unknown package", "tracef format other.Name is not a disk or trace string constant"},
		{"unknown constant", "tracef format disk.Missing is not a disk or trace string constant"},
		{"call format", "tracef format is a *ast.CallExpr, not a string literal or a disk or trace constant"},
		{"deep selector", "tracef format a.b.Name is not a disk or trace string constant"},
	}
	if len(marks) != len(rows) {
		t.Fatalf("%s marks %d shapes, the table has %d rows", file, len(marks), len(rows))
	}
	sc := scanTracef(dir, map[string]map[string]string{"disk": {"Known": "KNOWN %s"}})
	byLine := map[int][]string{}
	for _, e := range sc.errs {
		rest, ok := strings.CutPrefix(e, file+":")
		line, _ := strconv.Atoi(strings.SplitN(rest, ":", 2)[0])
		if !ok || line == 0 {
			t.Errorf("an error at no fixture line: %q", e)
			continue
		}
		byLine[line] = append(byLine[line], e)
	}
	for _, r := range rows {
		l, ok := marks[r.row]
		if got := byLine[l]; !ok || len(got) != 1 || !strings.HasSuffix(got[0], ": "+r.msg) {
			t.Errorf("%s (line %d): errors %q, want one ending %q", r.row, l, got, r.msg)
		}
		delete(byLine, l)
	}
	for l, e := range byLine {
		t.Errorf("line %d: an error no row expects: %q", l, e)
	}
	want := `(*sim).bad	0	"sim"	"FUNC %s"	(func() string literal)()
(*sim).bad	1	"sim"	"COMP %v"	[]int{…}
(*sim).bad	2	(func() string literal)()	"WHO"	-
(*sim).good	0	"sim"	"GOOD %d"	1
(*sim).good	1	"n0"	"KNOWN %s"	s.args...
`
	if got := sitesText(sc.sites); got != want {
		t.Errorf("sites:\n%s\nwant:\n%s", got, want)
	}
	if want := "%d HDR %-5s "; sc.header != want {
		t.Errorf("header %q, want %q", sc.header, want)
	}
	// The literal ban (trace_test.go's literalErrors) on the scanner's own
	// output, not hand-built sites: good holds one literal site and one
	// constant site, so the ban wants exactly one error, naming the
	// literal; this pins the ban's Const bit, which only the SelectorExpr
	// case sets, on what scanTracef resolved.
	var good []tracefSite
	for _, s := range sc.sites {
		if s.Func == "(*sim).good" {
			good = append(good, s)
		}
	}
	errs := literalErrors(good)
	if len(errs) != 1 || !strings.HasPrefix(errs[0], "bad.go:") ||
		!strings.Contains(errs[0], ` holds a literal tracef format "GOOD %d"; a literal format in host/ is not allowed: move it to a trace.Kinds constant`) {
		t.Errorf("literalErrors on good's scanned sites: %q, want exactly one error naming the %q literal", errs, "GOOD %d")
	}
}

// TestScanTracefNoSites: a directory with no .go file, one whose only
// tracef is in a _test.go file, and one that does not parse each fail.
func TestScanTracefNoSites(t *testing.T) {
	write := func(dir string, files map[string]string) string {
		for n, s := range files {
			if err := os.WriteFile(filepath.Join(dir, n), []byte(s), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	for _, c := range []struct {
		name  string
		files map[string]string
		want  []string // a substring of each error, in order
	}{
		{"empty", nil, []string{": no .go file"}},
		{"test file only", map[string]string{"a.go": "package a\n", "a_test.go": "package a\n\nfunc f() { s.tracef(\"w\", \"T\") }\n"}, []string{": no tracef call"}},
		{"unparsable", map[string]string{"a.go": "package a\n\nfunc {\n"}, []string{"expected 'IDENT', found '{'", ": no tracef call"}},
	} {
		dir := write(t.TempDir(), c.files)
		sc := scanTracef(dir, nil)
		ok := len(sc.errs) == len(c.want)
		for i := 0; ok && i < len(c.want); i++ {
			ok = strings.Contains(sc.errs[i], c.want[i])
		}
		if !ok {
			t.Errorf("%s: errors %q, want ones holding %q", c.name, sc.errs, c.want)
		}
	}
}

// recorder is a reporter that keeps what it is told.
type recorder struct {
	errs    []string // each Error call's text, in order
	stopped bool     // FailNow was called
}

// Helper does nothing: a recorder has no call stack to trim.
func (r *recorder) Helper() {}

// Error records args as fmt.Sprint prints them.
func (r *recorder) Error(args ...any) {
	r.errs = append(r.errs, fmt.Sprint(args...))
}

// FailNow records the stop; the caller keeps running.
func (r *recorder) FailNow() {
	r.stopped = true
}

// TestScanOrFail: each refused shape is an error on t, in scan order; a
// scan with no site stops t; a clean scan reports nothing.
func TestScanOrFail(t *testing.T) {
	consts := map[string]map[string]string{"disk": {"Known": "KNOWN %s"}}
	var bad recorder
	sc := scanOrFail(&bad, "testdata/tracefbad", consts)
	if len(bad.errs) == 0 || strings.Join(bad.errs, "\n") != strings.Join(sc.errs, "\n") || bad.stopped {
		t.Errorf("fixture: reported %q (stopped %v), want the scan's %q, not stopped", bad.errs, bad.stopped, sc.errs)
	}
	var empty recorder
	scanOrFail(&empty, t.TempDir(), nil)
	if len(empty.errs) != 1 || !empty.stopped {
		t.Errorf("empty dir: reported %q (stopped %v), want one error and a stop", empty.errs, empty.stopped)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n\nfunc (s *S) f() { s.tracef(\"sim\", \"OK %d\", 1) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var clean recorder
	if sc := scanOrFail(&clean, dir, nil); len(clean.errs) != 0 || clean.stopped || len(sc.sites) != 1 {
		t.Errorf("clean dir: reported %q (stopped %v), %d sites; want nothing and 1 site", clean.errs, clean.stopped, len(sc.sites))
	}
}
