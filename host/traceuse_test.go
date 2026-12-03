package host

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// treeSources lists the non-test Go files of the gosim2 tree (host's parent
// directory: every module, the adapters' included), by slash path relative
// to gosim2/, with their sources, and fails t when the walk did not see the
// tree (checkTree). testdata, vendor, hidden and "_"-prefixed directories
// are skipped (the last hold the stdlib overlay's patch fragments, which are
// not Go files).
func treeSources(t *testing.T) map[string]string {
	t.Helper()
	files, err := sourcesUnder("..")
	if err != nil {
		t.Fatal(err)
	}
	if err := checkTree(files); err != nil {
		t.Fatal(err)
	}
	return files
}

// sourcesUnder is the walk of treeSources over root: the non-test Go files
// under it, by slash path relative to root, with their sources.
func sourcesUnder(root string) (map[string]string, error) {
	files := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (d.Name() == "testdata" || d.Name() == "vendor" || strings.HasPrefix(d.Name(), ".") || strings.HasPrefix(d.Name(), "_")) { // "_": stdoverlay/_overlay holds patch fragments, not files
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[name] = string(b)
		return nil
	})
	return files, err
}

// treeAnchors are files the walk of treeSources must find: one the scans'
// rows name (host/header.go: ReadTraceFile), and the command's entry point.
// They hold in this repository and in the public export alike.
var treeAnchors = [...]string{"host/header.go", "cmd/mangosim/main.go"}

// minTreeSources is how many non-test Go files the walk must find at least.
// It is far under both counts so that it holds in the public export too
// (scripts/export.sh): 351 in the repository, 295 in the export, at the
// change that lowered it from 300 (397 when it was written), where the
// export's 295 failed three tests of this file. A walk from an empty or a
// wrong root is caught by treeAnchors, which a count alone cannot: a wrong
// root may hold many Go files and none of ours.
const minTreeSources = 150

// checkTree is treeSources's guard over what the walk found: nil when it
// saw this tree, else the reason it did not. Every scan that reads the
// tree goes through it (TestTreeSourcesGuard pins each reason).
func checkTree(files map[string]string) error {
	if len(files) < minTreeSources {
		return fmt.Errorf("the walk found %d non-test Go files, want at least %d: it is not seeing the tree", len(files), minTreeSources)
	}
	for _, a := range treeAnchors {
		if _, ok := files[a]; !ok {
			return fmt.Errorf("the walk found %d non-test Go files but not %s: it is not seeing the tree", len(files), a)
		}
	}
	return nil
}

// TestTreeSourcesGuard: checkTree refuses a walk that saw too few files, one
// that saw enough but is missing an anchor (a wrong root with many Go files:
// the first and the last anchor are judged, so a loop over the anchors that
// stops early is caught), and passes this tree's own walk; and sourcesUnder
// of an empty root finds nothing and reports no error, which is what the
// floor then refuses.
func TestTreeSourcesGuard(t *testing.T) {
	real, err := sourcesUnder("..")
	if err != nil {
		t.Fatal(err)
	}
	if err := checkTree(real); err != nil {
		t.Fatal(err)
	}
	if len(real) < minTreeSources {
		t.Fatalf("this tree holds %d non-test Go files, under the floor %d: lower minTreeSources", len(real), minTreeSources)
	}
	empty, err := sourcesUnder(t.TempDir())
	if err != nil || len(empty) != 0 {
		t.Fatalf("sourcesUnder of an empty dir = %d files, %v; want 0, nil", len(empty), err)
	}
	if err := checkTree(empty); err == nil || !strings.Contains(err.Error(), "found 0 non-test Go files") {
		t.Errorf("checkTree of an empty walk = %v, want the floor error", err)
	}
	// Enough files for the floor, no anchor: a wrong root.
	fake := map[string]string{}
	for i := 0; i < minTreeSources; i++ {
		fake[fmt.Sprintf("other/pkg%d/x.go", i)] = "package other\n"
	}
	for i := 0; i <= len(treeAnchors); i++ { // 0: no anchor; k: the first k anchors only
		for _, a := range treeAnchors[:i] {
			fake[a] = "package x\n"
		}
		err := checkTree(fake)
		if i == len(treeAnchors) {
			if err != nil {
				t.Errorf("checkTree with every anchor = %v, want nil", err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "but not "+treeAnchors[i]) {
			t.Errorf("checkTree with %d of %d anchors = %v, want the error naming %s", i, len(treeAnchors), err, treeAnchors[i])
		}
	}
	// One short of the floor, anchors or not.
	short := map[string]string{}
	for name := range real {
		if len(short) == minTreeSources-1 {
			break
		}
		short[name] = real[name]
	}
	if err := checkTree(short); err == nil || !strings.Contains(err.Error(), "want at least") {
		t.Errorf("checkTree of %d files = %v, want the floor error", len(short), err)
	}
}

// sortedNames returns the keys of files in order, so a scan reports the
// same lines wherever it starts.
func sortedNames(files map[string]string) []string {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// traceViewSites are the non-test sites that may name TraceForView, by file
// and enclosing top-level func; the "" func is the variable's own
// declaration. A caller of ReadTraceFile that forgets the use passes the
// zero TraceUse, which is refused, and one that wants a view has to come here
// and say why (TestTraceForViewSites). At an allowed site the view may only
// be an argument of a traceUseParams function or an operand of == or !=
// (viewScan.passes), outside any function literal: any other parent is
// reported wherever the site is, since a rerun site that reads a copy skips
// Header.CheckStreams.
var traceViewSites = map[string]bool{
	"host/header.go:":                  true,
	"host/header.go:ReadTraceFile":     true,
	"cmd/mangosim/serve.go:serveParse": true, // serve shows a bundle; it runs nothing
}

// traceUseParams are the non-test functions, by file and name, whose
// parameter list alone may name the type TraceUse (TestTraceForViewSites
// reports the type anywhere else: a field, a result, a variable, an
// element, an assertion, the signature of a function that is not a row, and
// a row whose function has no parameter of the type). Each takes the use as
// one parameter, and the scan takes every identifier of that name in the
// function for the use: it may be an argument of a function of this table
// or an operand of == or != only, never inside a function literal (a
// capture), and any other declaration of the name in the function (a
// local, a nested function literal's parameter) is reported as a shadow,
// so the name is never another variable's. A method is (*T).name for a pointer
// receiver and T.name for a value one.
var traceUseParams = map[string]bool{
	"host/header.go:ReadTraceFile":               true,
	"cmd/mangosim/bundle.go:loadBundle":          true,
	"cmd/mangosim/bundle.go:parseTraceChecked":   true,
	"cmd/mangosim/bundle.go:loadBundleChecked":   true,
	"cmd/mangosim/bundle.go:(*bundle).takeTrace": true,
}

// TestTraceForViewSites: in the tree's non-test code TraceForView is named
// at the sites of traceViewSites only, the type TraceUse in the parameter
// lists of traceUseParams only, and a TraceUse value (the view, or a use
// parameter of one of those functions) is nowhere but an argument of a
// traceUseParams function and an operand of == or !=, and never inside a
// function literal. A rerun site switched to TraceForView, or reading a
// stored copy of it, would skip Header.CheckStreams, so a 0.2 replay of a
// 0.1 trace would compare two runs that never happened. Every call the
// value may enter is a function whose use parameter the scan follows in
// turn, so a copy is reported at its first hop out of that chain: a store,
// a send, a return, a capture, or a call of anything else (a helper typed
// any, append, a conversion to any type). The scan reads the syntax, so it
// takes a call for a row's by its name (rowCall): that holds only where no
// other declaration of that name is in scope, so it refuses a local of a
// function row's name in the row's directory; a method, a struct field or an
// interface method named as a method row, other than on the row's receiver
// (viewScan.shadow, viewScan.method); and in a file that imports a package
// host, every binding of the name host but the host package's own import,
// bare or as host: a declaration of the name, and an import that binds it to
// another path (viewScan.shadow, hostImportOf). host.ReadTraceFile is the
// row's only where the file binds host to the package and to nothing else; a
// file that imports no package host (the host package's own files among
// them) may declare the name, and no call of host there is the row's. Every other
// TraceUse value is TestTraceUseConstructors's.
func TestTraceForViewSites(t *testing.T) {
	errs, sites := traceViewSiteErrors(token.NewFileSet(), treeSources(t))
	for _, e := range errs {
		t.Error(e)
	}
	if sites < len(traceViewSites) {
		t.Errorf("the scan saw %d TraceForView names, want at least the %d allow-list rows: it has gone vacuous", sites, len(traceViewSites))
	}
}

// traceViewSiteErrors reports, in the non-test files (sources by slash
// path):
//   - every name TraceForView outside traceViewSites, and a row of that
//     table with no such name in the tree (its site moved, was renamed or
//     was removed);
//   - every TraceUse value outside an allowed parent (viewScan.passes):
//     TraceForView, or an identifier of a use parameter's name in its
//     function, as anything but an argument of a traceUseParams function
//     or an operand of == or !=, or inside a function literal (a capture);
//   - every declaration of a use parameter's name inside its function: a
//     shadow, after which that name would be another variable's there;
//   - a declaration that would turn a call the scan matches by name into
//     another callee: in a function row's directory, a local of the row's
//     name; a method, a struct field or an interface method named as a
//     method row, on another receiver; and in a file that imports a package
//     host, a declaration of the name host, and an import that binds it to
//     another path (viewScan.shadow,
//     viewScan.method, hostImportOf);
//   - the type TraceUse outside the parameter list of a traceUseParams
//     function, beyond the type's own name and the two constructor literals
//     in host/header.go (TestTraceUseConstructors pins those), and a row of
//     that table whose function has no parameter of the type.
//
// sites counts the names seen, the declaration included. A file that does
// not parse is reported.
func traceViewSiteErrors(fset *token.FileSet, files map[string]string) (errs []string, sites int) {
	used := map[string]bool{}
	listed := map[string]bool{}
	for _, name := range sortedNames(files) {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, files[name], 0)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		report := func(pos token.Pos, format string, args ...any) {
			errs = append(errs, fmt.Sprintf("%s: %s", fset.Position(pos), fmt.Sprintf(format, args...)))
		}
		v := viewScan{fset: fset, name: name, report: report, used: used, listed: listed}
		v.scan(f)
		sites += v.sites
	}
	var stale []string
	for site := range traceViewSites {
		if !used[site] {
			stale = append(stale, fmt.Sprintf("traceViewSites row %q: no TraceForView at that site in the tree (moved, renamed or removed: the list follows the code)", site))
		}
	}
	for fn := range traceUseParams {
		if !listed[fn] {
			stale = append(stale, fmt.Sprintf("traceUseParams row %q: no parameter of type TraceUse in that function (moved, renamed or removed: the list follows the code)", fn))
		}
	}
	sort.Strings(stale)
	return append(errs, stale...), sites
}

// useParam is a parameter of type TraceUse: its declaring identifier and
// its function, a declaration or a literal. Every identifier of its name in
// the function is the use, and every other declaration of the name there is
// a shadow (viewScan.use).
type useParam struct {
	id *ast.Ident
	fn ast.Node
}

// viewScan is traceViewSiteErrors's state over one non-test file: the
// file set and the file's name; report appends an error; used and listed
// collect the rows of traceViewSites and traceUseParams the file shows;
// sites counts the TraceForView names; hostPkg: the file binds the name host
// to the host package and to nothing else, the one case in which rowCall
// takes host.ReadTraceFile for the row; hostImp: the file imports a package
// host (the host package under any name, or another path under the name),
// so a local named host there shadows it; declared
// holds TraceForView's own declaring identifier; typeDecl the type TraceUse
// where it is declared (its name, the two constructor literals); paramType
// the type as the parameter type of a listed function; params the parameters
// of the type; stack the ancestors of the node being visited, that node last.
type viewScan struct {
	fset      *token.FileSet
	name      string
	report    func(pos token.Pos, format string, args ...any)
	used      map[string]bool
	listed    map[string]bool
	sites     int
	hostPkg   bool
	hostImp   bool
	declared  map[*ast.Ident]bool
	typeDecl  map[ast.Node]bool
	paramType map[ast.Node]bool
	params    []useParam
	stack     []ast.Node
}

// scan collects f's declarations and use parameters, then walks f.
func (v *viewScan) scan(f *ast.File) {
	v.declared = map[*ast.Ident]bool{}
	v.typeDecl = map[ast.Node]bool{}
	v.paramType = map[ast.Node]bool{}
	pkg, imp, other := hostImportOf(f)
	v.hostPkg = pkg && !declaresIn(f, "host")
	v.hostImp = imp
	if other != nil {
		v.report(other.Pos(), "the import %s binds the name host, which a call of host.ReadTraceFile in this file passes for the host package's, so the compiler would call that package's: the host package is imported as %s, bare or as host, and each other path under its own name (TestTraceForViewSites)", other.Path.Value, hostImport)
	}
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, sp := range gd.Specs {
			switch s := sp.(type) {
			case *ast.TypeSpec:
				if isTraceUse(s.Name) {
					v.typeDecl[s.Name] = true
				}
			case *ast.ValueSpec:
				if gd.Tok != token.VAR {
					continue
				}
				for i, id := range s.Names {
					if id.Name == "TraceForView" {
						v.declared[id] = true
					}
					if isUseVar(id) {
						if lit := constructorLit(s, i); lit != nil && isTraceUse(lit.Type) {
							v.typeDecl[lit.Type] = true
						}
					}
				}
			}
		}
	}
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		v.method(fd)
		key := funcKey(v.name, fd)
		var ids []*ast.Ident
		for _, field := range fd.Type.Params.List {
			if !isTraceUse(field.Type) {
				continue
			}
			ids = append(ids, field.Names...)
			if traceUseParams[key] {
				v.paramType[field.Type] = true
			}
		}
		if len(ids) == 0 {
			continue
		}
		v.listed[key] = true
		for _, id := range ids {
			v.params = append(v.params, useParam{id: id, fn: fd})
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			v.stack = v.stack[:len(v.stack)-1]
			return false
		}
		v.stack = append(v.stack, n)
		v.visit()
		return true
	})
}

// visit checks the node on top of the stack: a name TraceForView, the type
// TraceUse, an identifier of a use parameter's name, a declaration of a name
// the scan's callee match relies on, or a function literal with a parameter
// of the type.
func (v *viewScan) visit() {
	i := len(v.stack) - 1
	switch x := v.stack[i].(type) {
	case *ast.Ident:
		if v.declared[x] {
			v.sites++
			v.used[v.name+":"] = true // the declaration itself: the "" row
			return
		}
		if sel, ok := v.parent(i).(*ast.SelectorExpr); ok && sel.Sel == x {
			return // a selector's field: its selector is checked
		}
		switch x.Name {
		case "TraceForView":
			v.view(i, x)
		case "TraceUse":
			v.typeName(i, x)
		default:
			if p := v.param(x); p != nil {
				v.use(i, x, p)
				return
			}
			v.shadow(i, x)
		}
	case *ast.SelectorExpr:
		switch x.Sel.Name {
		case "TraceForView":
			v.view(i, x)
		case "TraceUse":
			v.typeName(i, x)
		}
	case *ast.FuncLit:
		for _, field := range x.Type.Params.List {
			if isTraceUse(field.Type) {
				for _, id := range field.Names {
					v.params = append(v.params, useParam{id: id, fn: x})
				}
			}
		}
	}
}

// view checks the name TraceForView at stack index i: its site, the file
// and the enclosing top-level function, is a row of traceViewSites, and it
// passes.
func (v *viewScan) view(i int, x ast.Expr) {
	fn := ""
	for _, a := range v.stack[:i] {
		if fd, ok := a.(*ast.FuncDecl); ok {
			fn = fd.Name.Name
		}
	}
	v.sites++
	site := v.name + ":" + fn
	v.used[site] = true
	if fn == "" || !traceViewSites[site] {
		v.report(x.Pos(), "%s names TraceForView: a rerun passes host.TraceForRerun; a caller that only shows the trace is listed in traceViewSites (TestTraceForViewSites)", site)
	}
	if v.inLit(i, nil) {
		v.report(x.Pos(), "%s names TraceForView inside a function literal: a closure keeps the view past its site's call and hands it to any later caller; name it at the site only (TestTraceForViewSites)", site)
		return
	}
	v.passes(i, x)
}

// use checks the identifier x of the use parameter p: a declaration of the
// name inside the function is a shadow, the name inside a function literal
// in the function is a capture, and anything else is the use, which passes.
func (v *viewScan) use(i int, x *ast.Ident, p *useParam) {
	if v.declares(x) {
		v.report(x.Pos(), "%s shadows the use parameter of %s: every identifier of that name in the function is the use; give the new variable another name (TestTraceForViewSites)", x.Name, v.fnName(p.fn))
		return
	}
	if v.inLit(i, p.fn) {
		v.report(x.Pos(), "%s names the use parameter of %s inside a function literal: a closure keeps the use past the call and hands it to any later caller; pass it at the call only (TestTraceForViewSites)", x.Name, v.fnName(p.fn))
		return
	}
	v.passes(i, x)
}

// inLit reports whether an ancestor of the node at stack index i is a
// function literal that starts after fn (nil: any literal), so one inside
// fn and not fn itself.
func (v *viewScan) inLit(i int, fn ast.Node) bool {
	for _, a := range v.stack[:i] {
		if lit, ok := a.(*ast.FuncLit); ok && (fn == nil || lit.Pos() > fn.Pos()) {
			return true
		}
	}
	return false
}

// param returns the use parameter that x names: one of that name whose
// function holds x. The parameter's own declaring identifier is not a use.
func (v *viewScan) param(x *ast.Ident) *useParam {
	for k := range v.params {
		p := &v.params[k]
		if p.id != x && p.id.Name == x.Name && p.fn.Pos() <= x.Pos() && x.Pos() < p.fn.End() {
			return p
		}
	}
	return nil
}

// declares reports whether the identifier x, on top of the stack, declares
// a variable, a constant or a type: a short declaration, a var, const or
// type specification, a range clause's variable, or a parameter or result.
func (v *viewScan) declares(x *ast.Ident) bool {
	if len(v.stack) == 0 || v.stack[len(v.stack)-1] != x {
		return false
	}
	return scopeDeclares(v.stack)
}

// scopeDeclares reports whether the identifier on top of stack declares a
// variable, a constant or a type: a short declaration, a var, const or type
// specification, a range clause's variable, or a parameter or result.
func scopeDeclares(stack []ast.Node) bool {
	i := len(stack) - 1
	if i == 0 {
		return false
	}
	x, _ := stack[i].(*ast.Ident)
	switch p := stack[i-1].(type) {
	case *ast.AssignStmt:
		if p.Tok != token.DEFINE {
			return false
		}
		for _, e := range p.Lhs {
			if e == x {
				return true
			}
		}
	case *ast.RangeStmt:
		return p.Tok == token.DEFINE && (p.Key == x || p.Value == x)
	case *ast.ValueSpec:
		for _, id := range p.Names {
			if id == x {
				return true
			}
		}
	case *ast.TypeSpec:
		return p.Name == x
	case *ast.Field:
		for _, id := range p.Names {
			if id == x {
				return true
			}
		}
	}
	return false
}

// declaresIn reports whether f declares name in a scope anywhere, at any
// depth: a local, a parameter or a result. A struct field's or an interface
// method's name declares nothing in a scope (scopeField), so it does not
// count.
func declaresIn(f *ast.File, name string) bool {
	var stack []ast.Node
	declared := false
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return false
		}
		stack = append(stack, n)
		if id, ok := n.(*ast.Ident); ok && id.Name == name && scopeDeclares(stack) && !scopeField(stack) {
			declared = true
		}
		return !declared
	})
	return declared
}

// shadow reports the identifier x, on top of the stack, that declares a name
// the scan's callee match (rowCall) relies on, so the compiler would see
// another callee: in a function row's directory, a local of the row's name;
// a struct field or an interface method named as a method row, in any file,
// which answers a call of the name in the row's directory as a method does;
// and in a file that imports a package host, a local named host, which
// answers a call of host.ReadTraceFile. A file that imports none may declare
// the name: no call of host there is the row's (rowCall), and the tree names
// a host string, a split host and a host flag in three such files. A struct field's or an interface method's name of
// another kind of row declares nothing in a scope: it shadows nothing.
func (v *viewScan) shadow(i int, x *ast.Ident) {
	if !v.declares(x) {
		return
	}
	if row, _ := rowMethod(x.Name); row != "" && v.fieldName(i) {
		v.report(x.Pos(), "%s names a struct field or an interface method of the name of traceUseParams row %q: a call of that name in the row's directory passes for the row's whatever the receiver's type, so the compiler would call this one; rename it (TestTraceForViewSites)", x.Name, row)
		return
	}
	if v.fieldName(i) {
		return
	}
	if row := rowInDir(path.Dir(v.name), x.Name); row != "" {
		v.report(x.Pos(), "%s is a declaration of the name of traceUseParams row %q in the row's directory: a call of that name there passes for the row's function, so the compiler would call this declaration; give it another name (TestTraceForViewSites)", x.Name, row)
		return
	}
	if x.Name == "host" && v.hostImp {
		v.report(x.Pos(), "host is a declaration of the host package's name in a file that imports a package host: a call of host.ReadTraceFile in this file passes for the package's, so the compiler would call this declaration's method; give it another name (TestTraceForViewSites)")
	}
}

// fieldName reports whether the identifier at stack index i names a struct
// field or an interface method: its Field hangs off a StructType or an
// InterfaceType, where a param's or a result's hangs off a FuncType.
func (v *viewScan) fieldName(i int) bool {
	return scopeField(v.stack[:i+1])
}

// scopeField reports whether the identifier on top of stack names a struct
// field or an interface method (viewScan.fieldName).
func scopeField(stack []ast.Node) bool {
	if len(stack) < 4 {
		return false
	}
	switch stack[len(stack)-4].(type) {
	case *ast.StructType, *ast.InterfaceType:
		return true
	}
	return false
}

// passes reports the TraceUse value at stack index i unless its parent,
// the parentheses around the value skipped, is a call of a traceUseParams
// function (rowCall) that takes it as an argument, or a comparison == or
// != that takes it as an operand. Any other call (a helper, a builtin such
// as append, a method, a conversion to any type) is not a pass: its
// parameter is not a use parameter the scan follows, so the value would
// leave the scan there.
func (v *viewScan) passes(i int, x ast.Expr) {
	node, j := v.value(i)
	switch p := v.parent(j).(type) {
	case *ast.CallExpr:
		if rowCall(v.name, p.Fun, v.hostPkg) {
			for _, a := range p.Args {
				if a == node {
					return
				}
			}
		}
	case *ast.BinaryExpr:
		if p.Op == token.EQL || p.Op == token.NEQ {
			if p.X == node || p.Y == node {
				return
			}
		}
	}
	v.report(x.Pos(), "%s carries a TraceUse value as %s: the view, and a use parameter of a traceUseParams function, may only be an argument of a traceUseParams function or an operand of == or !=; a copy stored, sent, returned or handed to another call anywhere reaches a rerun site and skips Header.CheckStreams (TestTraceForViewSites)", types.ExprString(x), v.usePlace(j, node))
}

// typeName checks the type TraceUse at stack index i: it is the type of a
// parameter of a listed function, or a place it is declared in.
func (v *viewScan) typeName(i int, x ast.Expr) {
	node, j := v.value(i)
	if v.typeDecl[node] || v.paramType[node] {
		return
	}
	v.report(x.Pos(), "the type TraceUse in %s: it is named only as the type of a parameter of a traceUseParams function (a function literal cannot be one); no field, result, variable, element, assertion, conversion or other signature holds a use, since a stored copy of the view reaches a rerun site under another name (TestTraceForViewSites)", v.typePlace(j))
}

// value returns the node at stack index i with the parentheses around it
// skipped (the outermost parenthesised wrapper of it, or it itself), and
// that node's index.
func (v *viewScan) value(i int) (ast.Expr, int) {
	for i > 1 {
		if _, ok := v.stack[i-1].(*ast.ParenExpr); !ok {
			break
		}
		i--
	}
	return v.stack[i].(ast.Expr), i
}

// parent returns the parent of the node at stack index i, nil for the file.
func (v *viewScan) parent(i int) ast.Node {
	if i == 0 {
		return nil
	}
	return v.stack[i-1]
}

// usePlace names the parent the TraceUse value node has at stack index j.
func (v *viewScan) usePlace(j int, node ast.Expr) string {
	switch p := v.parent(j).(type) {
	case nil:
		return "the file's top level"
	case *ast.AssignStmt:
		for _, e := range p.Lhs {
			if e == node {
				return "the target of an assignment"
			}
		}
		return "the right-hand side of an assignment"
	case *ast.CallExpr:
		if isIface(p.Fun) {
			return "an argument of the conversion " + types.ExprString(p.Fun)
		}
		return "an argument of " + types.ExprString(p.Fun) + ", not a traceUseParams function"
	case *ast.UnaryExpr:
		return "the operand of " + p.Op.String()
	case *ast.IncDecStmt:
		return "the target of " + p.Tok.String()
	case *ast.SendStmt:
		return "a channel send"
	case *ast.ReturnStmt:
		return "a return value"
	case *ast.CompositeLit:
		return "an element of a composite literal"
	case *ast.KeyValueExpr:
		return "the value of a key-value pair"
	case *ast.ValueSpec:
		return "the value of a declaration"
	case *ast.RangeStmt:
		return "a range clause"
	case *ast.CaseClause:
		return "a case value"
	case *ast.CommClause:
		return "a comm clause"
	case *ast.TypeAssertExpr:
		return "the operand of a type assertion"
	case *ast.SelectorExpr:
		return "the operand of a selector"
	case *ast.IfStmt, *ast.ForStmt, *ast.SwitchStmt:
		return "the condition or tag of a statement"
	case *ast.LabeledStmt:
		return "a label"
	case *ast.BranchStmt:
		return "a label reference"
	case *ast.Ellipsis:
		return "the argument of a ... call"
	}
	if e, ok := v.parent(j).(ast.Expr); ok {
		return "an operand of " + types.ExprString(e)
	}
	return "a " + strings.TrimPrefix(fmt.Sprintf("%T", v.parent(j)), "*ast.")
}

// typePlace names where the type TraceUse at stack index j sits: its
// parent, and for a field the signature, struct or interface it is in.
func (v *viewScan) typePlace(j int) string {
	switch p := v.parent(j).(type) {
	case nil:
		return "the file's top level"
	case *ast.Field:
		for k := j - 2; k >= 0; k-- {
			switch v.stack[k].(type) {
			case *ast.FuncType:
				return "the signature of " + v.owner(k-1)
			case *ast.FuncDecl: // a receiver's or a type parameter's field list hangs off the declaration
				return "the signature of " + v.owner(k)
			case *ast.StructType:
				return "a struct field"
			case *ast.InterfaceType:
				return "an interface method"
			}
		}
		return "a field"
	case *ast.ValueSpec:
		return "a variable's type"
	case *ast.TypeSpec:
		return "another type's definition"
	case *ast.CallExpr:
		return "the conversion " + types.ExprString(p)
	case *ast.TypeAssertExpr:
		return "the assertion " + types.ExprString(p)
	}
	if e, ok := v.parent(j).(ast.Expr); ok {
		return "the type " + types.ExprString(e)
	}
	return "a " + strings.TrimPrefix(fmt.Sprintf("%T", v.parent(j)), "*ast.")
}

// owner names the function at stack index k: its traceUseParams row, a
// function literal, or, for a field or a specification, an interface method
// or a function type.
func (v *viewScan) owner(k int) string {
	if k < 0 {
		return "the file"
	}
	switch f := v.stack[k].(type) {
	case *ast.FuncDecl:
		return funcKey(v.name, f)
	case *ast.FuncLit:
		return "a function literal"
	case *ast.Field:
		return "an interface method"
	}
	return "a function type"
}

// funcKey is the row of traceUseParams of function fd in file name: the
// name, a method's prefixed by its receiver type in parentheses.
func funcKey(name string, fd *ast.FuncDecl) string {
	if fd.Recv != nil && len(fd.Recv.List) > 0 {
		return name + ":(" + types.ExprString(fd.Recv.List[0].Type) + ")." + fd.Name.Name
	}
	return name + ":" + fd.Name.Name
}

// fnName names the function fn of a use parameter, for a report: its
// traceUseParams row, or a function literal.
func (v *viewScan) fnName(fn ast.Node) string {
	if fd, ok := fn.(*ast.FuncDecl); ok {
		return funcKey(v.name, fd)
	}
	return "a function literal"
}

// rowCall reports whether fun, the function of a call in file name, is a
// traceUseParams row by its syntax: a function bare in its row's
// directory and by its package's name (host.ReadTraceFile) outside it, a
// method by its name after a selector in its row's directory. Nothing is
// unparenthesised: the tree calls each row plainly. The package's name is
// taken for the host package only where hostPkg says the file binds that
// name to the package and to nothing else (viewScan.hostPkg); any other
// binding of the name is refused at its declaration (viewScan.shadow). The
// cmd/mangosim rows are unexported: no other package can call them by a
// selector, so the compiler refuses what the scan would take for a row there.
func rowCall(name string, fun ast.Expr, hostPkg bool) bool {
	for row := range traceUseParams {
		file, fn, _ := strings.Cut(row, ":")
		dir, here := path.Dir(file), path.Dir(name) == path.Dir(file)
		if _, m, ok := strings.Cut(fn, ")."); ok { // a method: (T).m or (*T).m
			if sel, ok := fun.(*ast.SelectorExpr); ok && here && sel.Sel.Name == m {
				return true
			}
			continue
		}
		switch f := fun.(type) {
		case *ast.Ident:
			if here && f.Name == fn {
				return true
			}
		case *ast.SelectorExpr:
			if pkg, ok := f.X.(*ast.Ident); ok && !here && f.Sel.Name == fn && pkg.Name == path.Base(dir) && (pkg.Name != "host" || hostPkg) {
				return true
			}
		}
	}
	return false
}

// rowInDir is the function row of traceUseParams named fn whose file is in
// directory dir, "" if there is none: there, and only there, rowCall takes a
// bare call of the name for the row's function. A method's row is skipped: a
// method's name answers a selector, never a bare call.
func rowInDir(dir, fn string) string {
	for row := range traceUseParams {
		file, name, _ := strings.Cut(row, ":")
		if _, _, ok := strings.Cut(name, ")."); ok {
			continue
		}
		if name == fn && path.Dir(file) == dir {
			return row
		}
	}
	return ""
}

// rowMethod is the row of traceUseParams whose method is named m, and that
// row's receiver type as written, "*bundle"; "", "" if there is none.
func rowMethod(m string) (string, string) {
	for row := range traceUseParams {
		_, name, _ := strings.Cut(row, ":")
		if recv, method, ok := strings.Cut(name, ")."); ok && method == m {
			return row, strings.TrimPrefix(recv, "(")
		}
	}
	return "", ""
}

// hostImport is the host package's import path.
const hostImport = "go.escoza.com/mangosim/host"

// hostImportOf reports f's imports of a package host: pkg, whether the host
// package's import binds the name host, bare or as host; imp, whether the
// file imports one at all (the host package under another name included);
// and other, the first import that binds the name to another path: a spec
// named host, or a bare import of a path whose last element is host, which
// the compiler takes for a package of that name. Both bindings in one file
// cannot compile; the scan only parses, so other is reported and pkg is
// false. An import under another name binds that name, not host.
func hostImportOf(f *ast.File) (pkg, imp bool, other *ast.ImportSpec) {
	for _, s := range f.Imports {
		p, err := strconv.Unquote(s.Path.Value)
		isHost := err == nil && p == hostImport
		name := path.Base(p)
		if s.Name != nil {
			name = s.Name.Name
		}
		imp = imp || isHost
		if name != "host" {
			continue
		}
		imp = true
		if isHost {
			pkg = true
			continue
		}
		return false, true, s
	}
	return pkg, imp, nil
}

// method reports fd, a method named as a traceUseParams method row, on a
// receiver of another type: rowCall takes a call of the name in the row's
// directory for the row's whatever the receiver's type, so the use passed to
// this method would pass.
func (v *viewScan) method(fd *ast.FuncDecl) {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return
	}
	row, recv := rowMethod(fd.Name.Name)
	if row != "" && types.ExprString(fd.Recv.List[0].Type) != recv {
		v.report(fd.Name.Pos(), "the method %s has the name of traceUseParams row %q and another receiver: a call of that name in the row's directory passes for the row's whatever the receiver's type, so the compiler would call this one; rename the method or its type (TestTraceForViewSites)", funcKey(v.name, fd), row)
	}
}

// isIface reports whether fun is the type of a conversion to an interface:
// any, or a literal interface type.
func isIface(fun ast.Expr) bool {
	switch f := ast.Unparen(fun).(type) {
	case *ast.InterfaceType:
		return true
	case *ast.Ident:
		return f.Name == "any"
	}
	return false
}

// TestTraceForViewSitesCatchMutations feeds traceViewSiteErrors the tree's
// shape and mutations of it, and requires the verdict of each, so
// TestTraceForViewSites is not vacuous. n is the exact number of errors a
// row reports (0: not checked). The base is host/header.go (the reader),
// cmd/mangosim/serve.go (the view call) and a cmd/mangosim/bundle.go with
// the four listed functions in the tree's shape. The rows of a stored copy
// are review 3814's six escapes, F1 to F6, each of which the scan at
// 05324476 passed: a local (F1, F3, F5, F6), a channel (F2) and a field
// (F4) receive the view or the use, and each is reported at that first
// hop, by the value rule or the type rule. No local copy is allowed: the
// local is where a store starts. The rows of a copy through a call or a
// closure are review 3823's, G1 to G7, each of which the scan at 2a1d0f64
// passed (G4, a conversion to any, was the control it refused): a closure
// captures the use (G1) or the view (G5), append (G2, G7), a conversion to
// a named interface (G3) and a helper typed any (G6) take it; each is
// reported where the value enters the closure or the call. The rows kept
// allowed are what the tree does (the view and the use as arguments of
// traceUseParams functions: serve.go, bundle.go; in comparisons:
// header.go) and a comparison's result, a bool that carries no use. A passing
// row uses every row of both tables. The rows of a name the scan's callee
// match relies on, declared where it would turn a matched call into another
// callee, are S1, S2 and S5 (each passed the scan at c26c2cfd6): a takeTrace
// method on another type (S1), a local function value of a row's name (S2)
// and a local named host under the package's import (S5) take the use, typed
// any, so the type rule does not catch them first; each is reported at its
// declaration. Review 3846's are refused with them (each passed the scan at
// 093aa0430): a struct field or an interface method named as a method row,
// which answers a selector as a method does, in any file; and every binding
// of host that is not the host package's own import, bare or as host, in a
// file that imports a package host: a declaration of the name, and an import
// that binds it to another path. rowCall takes host.ReadTraceFile for the row
// only where the file binds host to the package and to nothing else, so in
// every other file the two reader calls that pass the use are reported as
// well; a local of the name in a file that imports none is thereby refused
// as a callee, not at its declaration (the tree has three such locals).
// Their near misses are kept allowed: the row's own receiver, a local of
// another name, a struct field or an interface method of a function row's
// name (no selector matches it), a parameter of a method row's name, and a
// local named host in a file that imports no package host, the host package's
// own files among them. The scope table is generated
// below: every declaration kind of the use parameter's name, declared inside
// its function (reported: a shadow) and outside it (not reported), then under
// a row's name inside the listed function (reported: a declaration the callee
// match would take for the row's); and the host table: every import form,
// with and without a local named host.
func TestTraceForViewSitesCatchMutations(t *testing.T) {
	const header = "package host\n\nvar (\n\tTraceForRerun = TraceUse{useKind: useRerun}\n\tTraceForView = TraceUse{useKind: useView}\n)\n\n" +
		"func ReadTraceFile(b []byte, use TraceUse) error {\n\tif use != TraceForRerun && use != TraceForView {\n\t\treturn nil\n\t}\n\treturn nil\n}\n"
	const serve = "package main\n\nfunc serveParse() {\n\tb, err := loadBundle(p.dir, host.TraceForView)\n\t_, _ = b, err\n}\n"
	// head is header.go with extra (package-level declarations) before the
	// reader and the reader's body replaced by body; check is the reader's
	// body in the tree.
	head := func(extra, body string) string {
		return "package host\n\nvar (\n\tTraceForRerun = TraceUse{useKind: useRerun}\n\tTraceForView = TraceUse{useKind: useView}\n)\n\n" + extra + "func ReadTraceFile(b []byte, use TraceUse) error {\n" + body + "}\n"
	}
	const check = "\tif use != TraceForRerun && use != TraceForView {\n\t\treturn nil\n\t}\n\treturn nil\n"
	// tab indents every line of s, a statement or more, by one tab.
	tab := func(s string) string {
		if s == "" {
			return ""
		}
		return "\t" + strings.ReplaceAll(s, "\n", "\n\t") + "\n"
	}
	// importHost is the host package's import as the tree's bundle.go has it.
	const importHost = "import \"" + hostImport + "\"\n\n"
	// bundle is the tree's bundle.go in miniature, the host package imported
	// as the tree has it, its use parameter named pname: before and after are
	// package-level declarations (the latter after every function), first and
	// last the first and last statements of loadBundle, and other a
	// declaration after the functions.
	bundle := func(pname, before, first, last, after, other string) string {
		return "package main\n\n" + importHost + before +
			"func loadBundle(dir string, " + pname + " host.TraceUse) (*bundle, error) {\n" + tab(first) +
			"\tb, err := loadBundleChecked(dir, " + pname + ")\n" + tab(last) + "\treturn b, err\n}\n\n" +
			"func parseTraceChecked(raw []byte, " + pname + " host.TraceUse) (host.Header, []byte, error) {\n" +
			"\th, body, err := host.ReadTraceFile(raw, " + pname + ")\n\treturn h, body, err\n}\n\n" +
			"func loadBundleChecked(dir string, " + pname + " host.TraceUse) (*bundle, error) {\n" +
			"\tb := &bundle{dir: dir}\n\treturn b, b.takeTrace(f, data, " + pname + ")\n}\n\n" +
			"func (b *bundle) takeTrace(f bundleFile, data []byte, " + pname + " host.TraceUse) error {\n" +
			"\tvar err error\n\tif b.h, b.body, err = host.ReadTraceFile(data, " + pname + "); err != nil {\n\t\treturn err\n\t}\n\treturn nil\n}\n\n" +
			after + other
	}
	// s5 is bundle.go with a reader of another type, fakeReader, and a local
	// named host of it before parseTraceChecked's call of the reader through
	// the package's name, which the local's method answers.
	s5 := strings.Replace(bundle("use", "type fakeReader struct{}\n\nvar keptAny any\n\n", "", "", "", "func (fakeReader) ReadTraceFile(_ []byte, u any) (host.Header, []byte, error) {\n\tkeptAny = u\n\treturn host.Header{}, nil, nil\n}\n"), "\th, body, err := host.ReadTraceFile(raw, use)", "\thost := fakeReader{}\n\th, body, err := host.ReadTraceFile(raw, use)", 1)
	const loadSig = "func loadBundle(dir string, use host.TraceUse) (*bundle, error) {"
	const carries = "carries a TraceUse value as"
	const shadow = "use shadows the use parameter of cmd/mangosim/bundle.go:loadBundle"
	const typ = "the type TraceUse in"
	const capture = "use names the use parameter of "
	const declaresName = "is a declaration of the name of traceUseParams row"
	const otherRecv = "has the name of traceUseParams row"
	const fieldOfRow = "names a struct field or an interface method of the name of traceUseParams row"
	const hostShadow = "host is a declaration of the host package's name in a file that imports a package host"
	const hostImportOther = "binds the name host"
	const notRow = "an argument of host.ReadTraceFile, not a traceUseParams function"
	base := map[string]string{"host/header.go": header, "cmd/mangosim/serve.go": serve, "cmd/mangosim/bundle.go": bundle("use", "", "", "", "", "")}
	// run scans base with the files of extra over it and requires the
	// verdict: bad, a substring of the errors, and the exact count n when
	// it is not 0.
	run := func(t *testing.T, extra map[string]string, bad bool, names string, n int) {
		t.Helper()
		files := map[string]string{}
		for k, v := range base {
			files[k] = v
		}
		for k, v := range extra {
			files[k] = v
		}
		errs, sites := traceViewSiteErrors(token.NewFileSet(), files)
		if (len(errs) > 0) != bad {
			t.Errorf("errors %q, want failure=%v", errs, bad)
		}
		if names != "" && !strings.Contains(strings.Join(errs, "\n"), names) {
			t.Errorf("errors %q, want one naming %q", errs, names)
		}
		if n > 0 && len(errs) != n {
			t.Errorf("errors %d %q, want %d", len(errs), errs, n)
		}
		// A passing case uses every row: the declaration, the reader, serve.
		if !bad && sites != len(traceViewSites) {
			t.Errorf("sites %d, want %d", sites, len(traceViewSites))
		}
	}
	for _, c := range []struct {
		name  string
		set   map[string]string // files over base
		bad   bool
		names string // "" or a substring of the joined errors
		n     int    // the exact number of errors, or 0 not to check it
	}{
		{"the tree's shape: the view and the use as arguments, the use in comparisons", nil, false, "", 0},
		// The name outside its sites, and stale rows of traceViewSites.
		{"a rerun site switched to view", map[string]string{"cmd/mangosim/replay.go": "package main\n\n" + importHost + "func replayCmd() {\n\thost.ReadTraceFile(raw, host.TraceForView)\n}\n"}, true, "cmd/mangosim/replay.go:replayCmd names TraceForView", 1},
		{"the view call in another func", map[string]string{"cmd/mangosim/serve.go": "package main\n\nfunc serveRun() {\n\tloadBundle(p.dir, host.TraceForView)\n}\n"}, true, "cmd/mangosim/serve.go:serveRun names TraceForView", 2}, // and the serveParse row is stale
		{"the view call in another file", map[string]string{"cmd/mangosim/view.go": "package main\n\nfunc serveParse() {\n\tloadBundle(p.dir, host.TraceForView)\n}\n"}, true, "cmd/mangosim/view.go:serveParse names TraceForView", 1},
		{"a package-level alias", map[string]string{"cmd/mangosim/serve.go": "package main\n\nvar view = host.TraceForView\n\nfunc serveParse() {\n\tloadBundle(p.dir, view)\n}\n"}, true, "host.TraceForView " + carries + " the value of a declaration", 3},
		{"a package-level alias in header.go", map[string]string{"host/header.go": header + "\nvar viewUse = TraceForView\n"}, true, "host/header.go: names TraceForView: a rerun passes", 2},
		{"the reader's check moved to another func", map[string]string{"host/header.go": "package host\n\nvar (\n\tTraceForRerun = TraceUse{useKind: useRerun}\n\tTraceForView = TraceUse{useKind: useView}\n)\n\nfunc read(b []byte, use TraceUse) error {\n\tif use != TraceForView {\n\t\treturn nil\n\t}\n\treturn nil\n}\n"}, true, "", 4},
		{"a comment and a string spelling the name", map[string]string{"cmd/mangosim/replay.go": "package main\n\n// TraceForView is not used here.\nfunc replayCmd() {\n\t_ = \"host.TraceForView\"\n}\n"}, false, "", 0},
		{"a test file is not scanned", map[string]string{"cmd/mangosim/replay_test.go": "package main\n\nfunc TestX() {\n\thost.ReadTraceFile(raw, host.TraceForView)\n}\n"}, false, "", 0},
		{"a file that does not parse", map[string]string{"cmd/mangosim/broken.go": "package main\n\nfunc (\n"}, true, "cmd/mangosim/broken.go:", 1},
		{"the serve call removed: a stale row", map[string]string{"cmd/mangosim/serve.go": "package main\n\nfunc serveParse() {\n\tloadBundle(p.dir, host.TraceForRerun)\n}\n"}, true, `traceViewSites row "cmd/mangosim/serve.go:serveParse": no TraceForView`, 1},
		{"the constant moved to another file: stale rows", map[string]string{"host/header.go": "package host\n\nvar TraceForRerun = TraceUse{useKind: useRerun}\n"}, true, `traceViewSites row "host/header.go:ReadTraceFile": no TraceForView`, 3},
		// The type outside the parameter list of a listed function.
		{"a function with a use parameter that is not a row", map[string]string{"host/header.go": header + "\nfunc show(use TraceUse) {}\n"}, true, typ + " the signature of host/header.go:show", 1},
		{"a function literal's parameter of type TraceUse", map[string]string{"host/header.go": head("", "\tf := func(u TraceUse) {}\n\t_ = f\n"+check)}, true, typ + " the signature of a function literal", 1},
		{"a method's parameter of type TraceUse, in another function", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "", "", "", "", "func (b *bundle) other(use host.TraceUse) error {\n\treturn nil\n}\n")}, true, typ + " the signature of cmd/mangosim/bundle.go:(*bundle).other", 1},
		{"a receiver of type TraceUse", map[string]string{"host/header.go": header + "\nfunc (use TraceUse) show() {}\n"}, true, typ + " the signature of host/header.go:(TraceUse).show", 1},
		{"a named result of a listed function", map[string]string{"cmd/mangosim/bundle.go": strings.Replace(bundle("use", "", "", "", "", ""), loadSig, "func loadBundle(dir string, use host.TraceUse) (b *bundle, u host.TraceUse) {", 1)}, true, typ + " the signature of cmd/mangosim/bundle.go:loadBundle", 1},
		{"a pointer to a TraceUse", map[string]string{"host/header.go": head("var p *TraceUse\n\n", "\t*p = TraceForView\n"+check)}, true, typ + " the type *TraceUse", 2},
		{"a slice of TraceUse", map[string]string{"host/header.go": head("var uses []TraceUse\n\n", check)}, true, typ + " the type []TraceUse", 1},
		{"a map of TraceUse", map[string]string{"host/header.go": head("var uses = map[string]TraceUse{}\n\n", check)}, true, typ + " the type map[string]TraceUse", 1},
		{"a struct field of type TraceUse", map[string]string{"host/header.go": head("var s struct{ use TraceUse }\n\n", check)}, true, typ + " a struct field", 1},
		{"a local variable of type TraceUse", map[string]string{"host/header.go": head("", "\tvar u TraceUse\n\tu = TraceForView\n\tif u != use {\n\t\treturn nil\n\t}\n\treturn nil\n")}, true, typ + " a variable's type", 2},
		{"a type assertion", map[string]string{"host/header.go": head("var x any\n\n", "\tif _, ok := x.(TraceUse); ok {\n\t}\n"+check)}, true, typ + " the assertion x.(TraceUse)", 1},
		{"a conversion to TraceUse", map[string]string{"host/header.go": head("", "\t_ = TraceUse(1)\n"+check)}, true, typ + " the conversion TraceUse(1)", 1},
		{"a generic call's type argument", map[string]string{"host/header.go": head("", "\t_ = zero[TraceUse]()\n"+check)}, true, typ + " the type zero[TraceUse]", 1},
		{"a type alias", map[string]string{"host/header.go": header + "\ntype U = TraceUse\n"}, true, typ + " another type's definition", 1},
		{"a listed function's parameter renamed: still found by its type", map[string]string{"cmd/mangosim/bundle.go": bundle("u", "", "", "", "", "")}, false, "", 0},
		{"a listed function's parameter of another type: a stale param row", map[string]string{"cmd/mangosim/bundle.go": strings.Replace(bundle("use", "", "", "", "", ""), loadSig, "func loadBundle(dir string, use int) (*bundle, error) {", 1)}, true, `traceUseParams row "cmd/mangosim/bundle.go:loadBundle": no parameter of type TraceUse`, 1},
		// Review 3814's six escapes: each is reported at its first hop.
		{"F1: a local of the view, stored into a field", map[string]string{"host/header.go": head("var TraceShown struct{ Use TraceUse }\n\n", "\tu := TraceForView\n\tTraceShown.Use = u\n"+check)}, true, "TraceForView " + carries + " the right-hand side of an assignment", 2},
		{"F2: the view sent on a channel", map[string]string{"host/header.go": head("var TraceShownCh = make(chan TraceUse, 1)\n\n", "\tselect {\n\tcase TraceShownCh <- TraceForView:\n\tdefault:\n\t}\n"+check)}, true, "TraceForView " + carries + " a channel send", 2},
		{"F3: the address of a local of the view, stored in a pointer", map[string]string{"host/header.go": head("var TraceShownP *TraceUse\n\n", "\tu := TraceForView\n\tTraceShownP = &u\n"+check)}, true, "TraceForView " + carries + " the right-hand side of an assignment", 2},
		{"F4: a field assigned from the use parameter", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "var lastUse struct{ u host.TraceUse }\n\n", "lastUse.u = use", "", "", "")}, true, "use " + carries + " the right-hand side of an assignment", 2},
		{"F5: a local of the view, returned from a closure", map[string]string{"host/header.go": head("var TraceShownFn func() TraceUse\n\n", "\tu := TraceForView\n\tTraceShownFn = func() TraceUse { return u }\n"+check)}, true, "TraceForView " + carries + " the right-hand side of an assignment", 3},
		{"F6: a local of the view, stored in an any", map[string]string{"host/header.go": head("var TraceShownAny any\n\n", "\tu := TraceForView\n\tTraceShownAny = u\n"+check)}, true, "TraceForView " + carries + " the right-hand side of an assignment", 1},
		// The view, and the use, in every other parent.
		{"the view returned", map[string]string{"host/header.go": head("", "\treturn TraceForView\n")}, true, "TraceForView " + carries + " a return value", 1},
		{"the view in a composite literal", map[string]string{"host/header.go": head("var s struct{ u TraceUse }\n\n", "\ts = struct{ u TraceUse }{TraceForView}\n"+check)}, true, "TraceForView " + carries + " an element of a composite literal", 3},
		{"the address of the view", map[string]string{"host/header.go": head("", "\tp := &TraceForView\n\t_ = p\n"+check)}, true, "TraceForView " + carries + " the operand of &", 1},
		{"the view assigned to the blank identifier", map[string]string{"host/header.go": head("", "\t_ = TraceForView\n"+check)}, true, "TraceForView " + carries + " the right-hand side of an assignment", 1},
		{"the view in a local of an if's init", map[string]string{"host/header.go": head("", "\tif u := TraceForView; u == use {\n\t\treturn nil\n\t}\n\treturn nil\n")}, true, "TraceForView " + carries + " the right-hand side of an assignment", 1},
		{"the view in a range variable", map[string]string{"host/header.go": head("", "\tfor u := range []TraceUse{TraceForRerun} {\n\t\tu = TraceForView\n\t\t_ = u\n\t}\n\treturn nil\n")}, true, "TraceForView " + carries + " the right-hand side of an assignment", 2},
		{"the view as a map key", map[string]string{"host/header.go": head("var m = map[TraceUse]int{}\n\n", "\tm[TraceForView] = 1\n"+check)}, true, "TraceForView " + carries + " an operand of m[TraceForView]", 2},
		{"the use parameter assigned to", map[string]string{"host/header.go": head("", "\tuse = TraceForRerun\n"+check)}, true, "use " + carries + " the target of an assignment", 1},
		{"the use parameter incremented", map[string]string{"host/header.go": head("", "\tuse++\n"+check)}, true, "use " + carries + " the target of ++", 1},
		{"the use parameter sent", map[string]string{"host/header.go": head("var ch = make(chan TraceUse, 1)\n\n", "\tch <- use\n"+check)}, true, "use " + carries + " a channel send", 2},
		{"the use parameter returned", map[string]string{"host/header.go": head("", "\treturn use\n"+check)}, true, "use " + carries + " a return value", 1},
		{"the address of the use parameter", map[string]string{"host/header.go": head("var p *TraceUse\n\n", "\tp = &use\n"+check)}, true, "use " + carries + " the operand of &", 2},
		{"the use parameter converted to any in a call", map[string]string{"host/header.go": head("", "\tsink(any(use))\n"+check)}, true, "use " + carries + " an argument of the conversion any", 1},
		{"the use parameter converted to interface{} in a call", map[string]string{"host/header.go": head("", "\tsink(interface{}(use))\n"+check)}, true, "use " + carries + " an argument of the conversion interface{}", 1},
		{"the use parameter in a condition", map[string]string{"host/header.go": head("", "\tif use {\n\t\treturn nil\n\t}\n"+check)}, true, "use " + carries + " the condition or tag of a statement", 1},
		{"the use parameter as an index", map[string]string{"host/header.go": head("var m = map[TraceUse]int{}\n\n", "\t_ = m[use]\n"+check)}, true, "use " + carries + " an operand of m[use]", 2},
		{"the use parameter in a type switch", map[string]string{"host/header.go": head("", "\tswitch use.(type) {\n\tdefault:\n\t}\n"+check)}, true, "use " + carries + " the operand of a type assertion", 1},
		{"the use parameter in a case value", map[string]string{"host/header.go": head("", "\tswitch 1 {\n\tcase use:\n\t}\n"+check)}, true, "use " + carries + " a case value", 1},
		{"the use parameter captured by a closure that stores it", map[string]string{"host/header.go": head("var s struct{ use TraceUse }\n\n", "\tf := func() { s.use = use }\n\t_ = f\n"+check)}, true, capture + "host/header.go:ReadTraceFile inside a function literal", 2},
		// Review 3823's escapes through a call or a closure, and the
		// calls of the scan's syntax match (rowCall) on each side of a row.
		{"G1: a closure that captures the use, kept in a package variable", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "var keptRead func([]byte) (host.Header, []byte, error)\n\n", "keptRead = func(raw []byte) (host.Header, []byte, error) { return host.ReadTraceFile(raw, use) }", "", "", "")}, true, capture + "cmd/mangosim/bundle.go:loadBundle inside a function literal", 1},
		{"G2: the use appended to a []any", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "var keptUses []any\n\n", "keptUses = append(keptUses, use)", "", "", "")}, true, "use " + carries + " an argument of append, not a traceUseParams function", 1},
		{"G3: the use converted to a named interface", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "type anyBox interface{}\n\nvar keptBox anyBox\n\n", "keptBox = anyBox(use)", "", "", "")}, true, "use " + carries + " an argument of anyBox, not a traceUseParams function", 1},
		{"G5: a closure that captures the view at its site", map[string]string{"cmd/mangosim/serve.go": "package main\n\nvar viewRead func() (*bundle, error)\n\nfunc serveParse() {\n\tviewRead = func() (*bundle, error) { return loadBundle(p.dir, host.TraceForView) }\n\tb, err := loadBundle(p.dir, host.TraceForView)\n\t_, _ = b, err\n}\n"}, true, "cmd/mangosim/serve.go:serveParse names TraceForView inside a function literal", 1},
		{"G6: the view through a helper typed any into a variable", map[string]string{"host/header.go": head("var TraceShownAny any\n\nfunc keepAny(x any) any { return x }\n\n", "\tTraceShownAny = keepAny(TraceForView)\n"+check)}, true, "TraceForView " + carries + " an argument of keepAny, not a traceUseParams function", 1},
		{"G7: the view appended to a []any", map[string]string{"host/header.go": head("var TraceShownList []any\n\n", "\tTraceShownList = append(TraceShownList, TraceForView)\n"+check)}, true, "TraceForView " + carries + " an argument of append, not a traceUseParams function", 1},
		{"the view through a helper typed TraceUse into a field", map[string]string{"host/header.go": head("var TraceShown struct{ Use TraceUse }\n\nfunc keep(u TraceUse) TraceUse { return u }\n\n", "\tTraceShown.Use = keep(TraceForView)\n"+check)}, true, "TraceForView " + carries + " an argument of keep, not a traceUseParams function", 5}, // and the struct field, keep's parameter and result, and keep's return of u
		{"the use given to a method that is not a row", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "", "b0.keep(use)", "", "", "")}, true, "use " + carries + " an argument of b0.keep, not a traceUseParams function", 1},
		{"the use given to a row's method name in another directory", map[string]string{"host/header.go": head("", "\tb0.takeTrace(f, b, use)\n"+check)}, true, "use " + carries + " an argument of b0.takeTrace, not a traceUseParams function", 1},
		{"the use given to the reader named bare outside host", map[string]string{"cmd/mangosim/bundle.go": strings.Replace(bundle("use", "", "", "", "", ""), "host.ReadTraceFile(raw, use)", "ReadTraceFile(raw, use)", 1)}, true, "use " + carries + " an argument of ReadTraceFile, not a traceUseParams function", 1},
		{"the use given to the reader under another package's name", map[string]string{"cmd/mangosim/bundle.go": strings.Replace(bundle("use", "", "", "", "", ""), "host.ReadTraceFile(raw, use)", "other.ReadTraceFile(raw, use)", 1)}, true, "use " + carries + " an argument of other.ReadTraceFile, not a traceUseParams function", 1},
		{"the use given to another function of host", map[string]string{"cmd/mangosim/bundle.go": strings.Replace(bundle("use", "", "", "", "", ""), "host.ReadTraceFile(raw, use)", "host.ReadTrace(raw, use)", 1)}, true, "use " + carries + " an argument of host.ReadTrace, not a traceUseParams function", 1},
		{"the use given to the reader by its package's name inside host", map[string]string{"host/header.go": head("", "\thost.ReadTraceFile(b, use)\n"+check)}, true, "use " + carries + " an argument of host.ReadTraceFile, not a traceUseParams function", 1},
		{"the use given to a parenthesised row", map[string]string{"cmd/mangosim/bundle.go": strings.Replace(bundle("use", "", "", "", "", ""), "loadBundleChecked(dir, use)", "(loadBundleChecked)(dir, use)", 1)}, true, "use " + carries + " an argument of (loadBundleChecked), not a traceUseParams function", 1},
		{"a second use parameter in one field: tracked as well", map[string]string{"cmd/mangosim/bundle.go": strings.Replace(bundle("use", "", "_ = other", "", "", ""), loadSig, "func loadBundle(dir string, use, other host.TraceUse) (*bundle, error) {", 1)}, true, "other " + carries + " the right-hand side of an assignment", 1},
		{"a shadow as the second name of a short declaration", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "", "", "a, use := 1, 2", "", "")}, true, shadow, 1},
		{"a shadow as the second name of a var", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "", "", "var a, use int", "", "")}, true, shadow, 1},
		{"a shadow as the second parameter of a function literal", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "", "", "_ = func(a, use int) {}", "", "")}, true, shadow, 1},
		// Allowed: what the tree does, and a comparison's result.
		{"the view passed to a row, the results kept in locals", map[string]string{"host/header.go": head("", "\t_, _, err := ReadTraceFile(b, TraceForView)\n\treturn err\n")}, false, "", 0},
		{"a function literal's use parameter passed to a row: the literal's own, not a capture", map[string]string{"host/header.go": head("", "\tf := func(u TraceUse) { ReadTraceFile(nil, u) }\n\t_ = f\n"+check)}, true, typ + " the signature of a function literal", 1},
		{"the view parenthesised as an argument", map[string]string{"cmd/mangosim/serve.go": "package main\n\nfunc serveParse() {\n\tb, err := loadBundle(p.dir, (host.TraceForView))\n\t_, _ = b, err\n}\n"}, false, "", 0},
		{"the use parameter parenthesised as an argument", map[string]string{"cmd/mangosim/bundle.go": strings.Replace(bundle("use", "", "", "", "", ""), "loadBundleChecked(dir, use)", "loadBundleChecked(dir, (use))", 1)}, false, "", 0},
		{"a comparison into a local", map[string]string{"host/header.go": head("", "\tsame := use == TraceForView\n\tif same {\n\t\treturn nil\n\t}\n\treturn nil\n")}, false, "", 0},
		{"a comparison with the view into a field: a bool carries no use", map[string]string{"host/header.go": head("var s struct{ view bool }\n\n", "\ts.view = use == TraceForView\n\treturn nil\n")}, false, "", 0},
		{"a call given a comparison of the use parameter", map[string]string{"host/header.go": head("", "\tsink(use == TraceForRerun)\n"+check)}, false, "", 0},
		{"two comparisons of the use parameter joined", map[string]string{"host/header.go": head("", "\t_ = use != TraceForRerun || use != TraceForView\n\treturn nil\n")}, false, "", 0},
		// The function's boundaries: a shadow as its first and its last
		// statement are inside; a package variable of the name just before
		// it and just after its last function, a function literal's
		// parameter at package level and a later method's receiver are
		// outside.
		{"a shadow as the function's first statement", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "", "use := 1", "", "", "")}, true, shadow, 1},
		{"a shadow as the function's last statement", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "", "", "use := 1", "", "")}, true, shadow, 1},
		{"a shadowed name used after its declaration: the shadow and the use", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "", "", "use := 1\n_ = use", "", "")}, true, "", 2},
		{"a package variable of the name just before the function", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "var use int\n\n", "", "", "", "")}, false, "", 0},
		{"a package variable of the name just after the last function", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "", "", "", "var use int\n", "")}, false, "", 0},
		{"a function literal's parameter of the name at package level", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "var f = func(use int) {}\n\n", "", "", "", "")}, false, "", 0},
		{"a method's receiver of the name after it", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "", "", "", "", "func (use *bundle) other() {\n\t_ = use\n}\n")}, false, "", 0},
		// A name the scan's callee match (rowCall) relies on, declared where
		// it turns a matched call into another callee. The receiver's type, the
		// row's directory and the import are the comparisons: each has its far
		// side here too. A struct field answers a selector as a method does,
		// so for a method row's name it is refused, in any file (a type of
		// another package may be embedded in the row's directory); for a
		// function row's name, which no selector matches, it is kept allowed.
		{"S1: a takeTrace method on another type, the use passed to it", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "type other struct{}\n\nvar x *other\n\nvar keptAny any\n\n", "x.takeTrace(use)", "", "", "func (o *other) takeTrace(u any) {\n\tkeptAny = u\n}\n")}, true, "cmd/mangosim/bundle.go:(*other).takeTrace " + otherRecv, 1},
		{"S1 with a host.TraceUse parameter: its signature and its store are reported too", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "type other struct{}\n\nvar x *other\n\nvar keptAny any\n\n", "x.takeTrace(use)", "", "", "func (o *other) takeTrace(u host.TraceUse) {\n\tkeptAny = u\n}\n")}, true, "cmd/mangosim/bundle.go:(*other).takeTrace " + otherRecv, 3}, // and the type in its signature, and keptAny = u
		{"a takeTrace method on a value bundle receiver: not the row's", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "", "", "", "", "func (o bundle) takeTrace() {}\n")}, true, "cmd/mangosim/bundle.go:(bundle).takeTrace " + otherRecv, 1},
		{"a struct field takeTrace of func type on another type, the use passed to it", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "type other struct{ takeTrace func(u any) }\n\nvar x other\n\nvar keptAny any\n\n", "x.takeTrace = func(u any) {\n\tkeptAny = u\n}\n\tx.takeTrace(use)", "", "", "")}, true, "takeTrace " + fieldOfRow, 1},
		{"an interface method takeTrace, the use passed to it", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "var keptAny any\n\n", "var x interface{ takeTrace(u any) }\n\tx.takeTrace(use)", "", "", "")}, true, "takeTrace " + fieldOfRow, 1},
		{"a struct field takeTrace in another directory: a type of that package may be embedded in the row's", map[string]string{"host/header.go": header + "\ntype holder struct{ takeTrace func(u any) }\n"}, true, "takeTrace " + fieldOfRow, 1},
		{"an interface method takeTrace in another directory", map[string]string{"host/header.go": header + "\ntype holder interface{ takeTrace(u any) }\n"}, true, "takeTrace " + fieldOfRow, 1},
		{"a takeTrace method on the row's receiver, the receiver renamed", map[string]string{"cmd/mangosim/bundle.go": strings.Replace(bundle("use", "", "", "", "", ""), "func (b *bundle) takeTrace(", "func (recv *bundle) takeTrace(", 1)}, false, "", 0},
		{"a method of another name on another type", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "", "", "", "", "type other struct{}\n\nfunc (o *other) keep(u any) {}\n")}, false, "", 0},
		{"S2: a local function value of a row's name, the use passed to it", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "var keptAny any\n\nvar b0 *bundle\n\n", "loadBundleChecked := func(dir string, u any) (*bundle, error) {\n\tkeptAny = u\n\treturn b0, nil\n}", "", "", "")}, true, "loadBundleChecked " + declaresName, 1},
		{"S2 as a var declaration", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "var keptAny any\n\nvar b0 *bundle\n\n", "var loadBundleChecked = func(dir string, u any) (*bundle, error) {\n\tkeptAny = u\n\treturn b0, nil\n}", "", "", "")}, true, "loadBundleChecked " + declaresName, 1},
		{"S2 as a parameter of the listed function", map[string]string{"cmd/mangosim/bundle.go": strings.Replace(bundle("use", "", "", "", "", ""), loadSig, "func loadBundle(loadBundleChecked string, use host.TraceUse) (*bundle, error) {", 1)}, true, "loadBundleChecked " + declaresName, 1},
		{"a package variable of a row's name in the row's directory", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "var loadBundleChecked int\n\n", "", "", "", "")}, true, "loadBundleChecked " + declaresName, 1},
		{"a local function value of another name", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "var b0 *bundle\n\n", "loadChecked := func(dir string) (*bundle, error) {\n\treturn b0, nil\n}", "", "", "")}, false, "", 0},
		{"a local of the reader's name in the reader's directory", map[string]string{"host/header.go": header + "\nfunc read() {\n\tReadTraceFile := 1\n\t_ = ReadTraceFile\n}\n"}, true, "ReadTraceFile " + declaresName, 1},
		{"a local of a row's name outside the row's directory", map[string]string{"host/header.go": head("", "\tloadBundleChecked := 1\n\t_ = loadBundleChecked\n"+check)}, false, "", 0},
		{"a struct field of a function row's name: no selector matches it", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "type holder struct{ loadBundleChecked func(u any) }\n\n", "", "", "", "")}, false, "", 0},
		{"an interface method of a function row's name: no selector matches it", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "type holder interface{ loadBundleChecked(u any) }\n\n", "", "", "", "")}, false, "", 0},
		{"a parameter of a method row's name in another method: it answers no selector", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "", "", "", "", "func (b *bundle) keep(takeTrace int) {\n\t_ = takeTrace\n}\n")}, false, "", 0},
		{"S5: a local named host in a file that imports it, the use passed to its method", map[string]string{"cmd/mangosim/bundle.go": s5}, true, hostShadow, 3}, // and the two reader calls of the use, then not the row's
		{"a local named host in a file that does not import it: its calls of host are not the row's", map[string]string{"cmd/mangosim/bundle.go": strings.Replace(s5, importHost, "", 1)}, true, notRow, 2},
		{"a local named host under an import of host under another name: refused as under the bare import", map[string]string{"cmd/mangosim/bundle.go": strings.Replace(s5, "\""+hostImport+"\"", "h \""+hostImport+"\"", 1)}, true, hostShadow, 3},
		{"a local named host inside the host package", map[string]string{"host/header.go": head("", "\thost := 1\n\t_ = host\n"+check)}, false, "", 0},
		{"a struct field named host in a file that imports it: it shadows nothing", map[string]string{"cmd/mangosim/bundle.go": bundle("use", "type target struct{ host string }\n\n", "", "", "", "")}, false, "", 0},
	} {
		t.Run(c.name, func(t *testing.T) { run(t, c.set, c.bad, c.names, c.n) })
	}
	// The host table, generated (review 3846): every import form that binds
	// or may bind the name host, with and without a local of the name before
	// parseTraceChecked's call of the reader. The file's binding has its
	// parts, each with its far side here: the import's path is the host
	// package's or another's, its name none, host or another's, and the file
	// declares the name in a scope or does not. Only the host package's
	// import, bare or as host, with no declaration of the name lets rowCall
	// take host.ReadTraceFile for the row. In a file that imports a package
	// host, every other binding of the name is refused at its declaration or
	// its import; in a file that imports none, a local of the name is not,
	// since no call of host there is the row's. Either way the two reader
	// calls that pass the use are then not the row's, so they are reported
	// as well.
	for _, form := range []struct {
		name, imp string
		pkg       bool // the host package's import: the name is the row's where no local declares it
		other     bool // a binding of the name to another path: the import is reported
	}{
		{"no import", "", false, false},
		{"the host package's import, bare", importHost, true, false},
		{"the host package's import, as host", "import host \"" + hostImport + "\"\n\n", true, false},
		{"the host package's import, under another name", "import h \"" + hostImport + "\"\n\n", false, false},
		{"another path, as host", "import host \"go.escoza.com/mangosim/internal/other\"\n\n", false, true},
		{"another path ending in host, bare", "import \"go.escoza.com/mangosim/internal/other/host\"\n\n", false, true},
	} {
		for _, c := range []struct {
			name, file string
			local      bool
		}{
			{"without a local named host", strings.Replace(s5, "\thost := fakeReader{}\n", "", 1), false},
			{"with a local named host", s5, true},
		} {
			n, names := 2, notRow // the two reader calls of the use are not the row's
			if form.pkg && !c.local {
				n, names = 0, ""
			}
			if form.other {
				n++
				names = hostImportOther
			}
			if c.local && form.imp != "" {
				n++
				names = hostShadow
			}
			t.Run("host bound by "+form.name+", "+c.name, func(t *testing.T) {
				run(t, map[string]string{"cmd/mangosim/bundle.go": strings.Replace(c.file, importHost, form.imp, 1)}, n > 0, names, n)
			})
		}
	}
	// The scope table, generated: every declaration kind of the use
	// parameter's name, as loadBundle's last statement (inside its
	// function: reported, a shadow) and outside it, as the only statement
	// of a function declared after takeTrace and, for the kinds legal
	// there, at package level before loadBundle and after takeTrace (not
	// reported). The declarations do not use the name: a use after a
	// shadow is a second error, the use, since the scan takes every
	// identifier of the name in the function for the parameter.
	type cell struct {
		where string
		file  string
		bad   bool
	}
	kinds := []struct {
		name string
		decl string
		pkg  bool // legal at package level too
	}{
		{"a short variable declaration", "use := 1", false},
		{"a var declaration", "var use int", true},
		{"a const declaration", "const use = 1", true},
		{"a type declaration", "type use int", true},
		{"an if's init", "if use := 1; x {\n}", false},
		{"a switch's init", "switch use := 1; {\n}", false},
		{"a for's init", "for use := 0; ; {\n}", false},
		{"a select's comm clause", "select {\ncase use := <-ch:\n}", false},
		{"a type switch's guard", "switch use := x.(type) {\ndefault:\n}", false},
		{"a range key", "for use := range s {\n}", false},
		{"a range value", "for _, use := range s {\n}", false},
		{"a function literal's parameter", "f := func(use int) {}", false},
		{"a function literal's result", "f := func() (use int) { return }", false},
		{"a nested function literal's parameter", "f := func() { g := func(use int) {}; _ = g }", false},
	}
	for _, k := range kinds {
		cells := []cell{
			{"inside the function", bundle("use", "", "", k.decl, "", ""), true},
			{"in a function after it", bundle("use", "", "", "", "", "func other() {\n\t"+k.decl+"\n}\n"), false},
		}
		if k.pkg {
			cells = append(cells,
				cell{"at package level before it", bundle("use", k.decl+"\n\n", "", "", "", ""), false},
				cell{"at package level after the last function", bundle("use", "", "", "", k.decl+"\n", ""), false},
			)
		}
		for _, c := range cells {
			names, n := "", 0
			if c.bad {
				names, n = shadow, 1
			}
			t.Run(k.name+" "+c.where, func(t *testing.T) {
				run(t, map[string]string{"cmd/mangosim/bundle.go": c.file}, c.bad, names, n)
			})
		}
	}
	// The same kinds under a function row's name, as loadBundle's last
	// statement: in the row's directory each is a declaration the scan's
	// callee match would take for the row's, reported once (the call of the
	// name that follows still passes).
	for _, k := range kinds {
		t.Run(k.name+" of a row's name inside the listed function", func(t *testing.T) {
			run(t, map[string]string{"cmd/mangosim/bundle.go": bundle("use", "", "", strings.ReplaceAll(k.decl, "use", "loadBundleChecked"), "", "")}, true, "loadBundleChecked "+declaresName, 1)
		})
	}
	// The listed function's own signature: a second parameter, a named
	// result or a receiver of the name is a shadow there too (the compiler
	// refuses the duplicate; the scan only parses), and a function declared
	// after it may have them. A receiver makes the function a method, so
	// its row is stale too and the type of its parameter sits in a function
	// that is no longer listed: three errors where the others have one, and
	// the shadow names the method.
	for _, s := range []struct {
		name, inside, after string
		n                   int
	}{
		{"a second parameter", "func loadBundle(dir string, use host.TraceUse, use int) (*bundle, error) {", "func other(use int) {\n}\n", 1},
		{"a named result", "func loadBundle(dir string, use host.TraceUse) (b *bundle, use int) {", "func other() (use int) {\n\treturn\n}\n", 1},
		{"a receiver", "func (use *bundle) loadBundle(dir string, use host.TraceUse) (*bundle, error) {", "func (use *bundle) other() {\n}\n", 3},
	} {
		t.Run(s.name+" of the name inside the listed function", func(t *testing.T) {
			run(t, map[string]string{"cmd/mangosim/bundle.go": strings.Replace(bundle("use", "", "", "", "", ""), loadSig, s.inside, 1)}, true, "use shadows the use parameter of cmd/mangosim/bundle.go:", s.n)
		})
		t.Run(s.name+" of the name in a function after it", func(t *testing.T) {
			run(t, map[string]string{"cmd/mangosim/bundle.go": bundle("use", "", "", "", "", s.after)}, false, "", 0)
		})
	}
}

// TestTraceUseConstructors: in the tree's non-test code the only TraceUse
// with a value is TraceForRerun or TraceForView, each declared once in
// host/header.go as TraceUse{useKind: useRerun} and TraceUse{useKind: useView},
// and no other package-level variable is of that type or initialised from a
// TraceUse value (a place a stored copy of the view could live under another
// name; TestTraceForViewSites refuses the store itself). Outside package host
// the unexported field makes any other literal, a conversion or arithmetic
// fail to compile; the scan pins what the compiler cannot: inside host no
// other literal, no write or read of useKind, no conversion, and nowhere an
// assignment to either variable (they are variables, so a reassignment would
// compile). R1: a caller cannot forge or forget the use; R30: the invariant
// is stated and pinned here. A use made by reflect or unsafe is not scanned
// for.
func TestTraceUseConstructors(t *testing.T) {
	errs, sites := traceUseConstructorErrors(token.NewFileSet(), treeSources(t))
	for _, e := range errs {
		t.Error(e)
	}
	if sites != traceUseDecls {
		t.Errorf("the scan saw %d declarations (the type and the two variables), want %d: it has gone vacuous", sites, traceUseDecls)
	}
}

// traceUseDecls counts the declarations traceUseConstructorErrors expects: the
// type TraceUse and the two variables.
const traceUseDecls = 3

// traceUseConstructorErrors reports, in the non-test files (sources by slash
// path), every way to make or change a TraceUse other than the two
// declarations in host/header.go: a literal with elements, any use of the
// field useKind or the kinds useRerun and useView outside those
// declarations, a conversion TraceUse(x), an assignment, increment, range
// target or address-of on TraceForRerun or TraceForView, and any other
// package-level variable of type TraceUse, declared with that type or
// initialised from a TraceUse value (traceUseSlot). It also reports a
// missing, repeated or differently shaped declaration of the type (one
// field, useKind) or of either variable. sites counts the declarations
// found. A file that does not parse is reported.
func traceUseConstructorErrors(fset *token.FileSet, files map[string]string) (errs []string, sites int) {
	const hdr = "host/header.go"
	vars := map[string]int{}
	typeDecls := 0
	report := func(pos token.Pos, format string, args ...any) {
		errs = append(errs, fmt.Sprintf("%s: %s", fset.Position(pos), fmt.Sprintf(format, args...)))
	}
	for _, name := range sortedNames(files) {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, files[name], 0)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		okIdent := map[*ast.Ident]bool{}
		okLit := map[*ast.CompositeLit]bool{}
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, sp := range gd.Specs {
				switch s := sp.(type) {
				case *ast.TypeSpec:
					if s.Name.Name != "TraceUse" {
						continue
					}
					st, isStruct := s.Type.(*ast.StructType)
					switch {
					case name != hdr:
						report(s.Pos(), "type TraceUse is declared outside %s", hdr)
					case !isStruct || len(st.Fields.List) != 1 || len(st.Fields.List[0].Names) != 1 || st.Fields.List[0].Names[0].Name != "useKind":
						report(s.Pos(), "type TraceUse must be a struct with the one field useKind (an exported field or a second one lets a caller build a use)")
					default:
						okIdent[st.Fields.List[0].Names[0]] = true
						typeDecls++
					}
				case *ast.ValueSpec:
					for i, id := range s.Names {
						switch {
						case gd.Tok == token.CONST && name == hdr && (id.Name == "useRerun" || id.Name == "useView"):
							okIdent[id] = true
						case gd.Tok == token.VAR && (id.Name == "TraceForRerun" || id.Name == "TraceForView"):
							kind := "use" + strings.TrimPrefix(id.Name, "TraceFor")
							lit := constructorLit(s, i)
							if name != hdr || lit == nil || len(s.Names) != 1 || !isKind(lit, kind) {
								report(id.Pos(), "%s must be declared once in %s as TraceUse{useKind: %s}", id.Name, hdr, kind)
								continue
							}
							okLit[lit] = true
							okIdent[lit.Elts[0].(*ast.KeyValueExpr).Key.(*ast.Ident)] = true
							okIdent[lit.Elts[0].(*ast.KeyValueExpr).Value.(*ast.Ident)] = true
							vars[id.Name]++
						case gd.Tok == token.VAR && traceUseSlot(s, i):
							report(id.Pos(), "the package-level variable %s holds a TraceUse: the only TraceUse variables are TraceForRerun and TraceForView, and a stored copy of the view reaches a rerun site under another name (TestTraceUseConstructors)", id.Name)
						}
					}
				}
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.Ident:
				if (x.Name == "useKind" || x.Name == "useRerun" || x.Name == "useView") && !okIdent[x] {
					report(x.Pos(), "%s outside the declarations of TraceForRerun and TraceForView: a TraceUse is built only there (TestTraceUseConstructors)", x.Name)
				}
			case *ast.CompositeLit:
				if isTraceUse(x.Type) && len(x.Elts) > 0 && !okLit[x] {
					report(x.Pos(), "a TraceUse literal with elements: pass host.TraceForRerun or host.TraceForView (TestTraceUseConstructors)")
				}
			case *ast.CallExpr:
				if isTraceUse(x.Fun) {
					report(x.Pos(), "a conversion to TraceUse: pass host.TraceForRerun or host.TraceForView (TestTraceUseConstructors)")
				}
			case *ast.AssignStmt:
				for _, l := range x.Lhs {
					if isUseVar(l) {
						report(l.Pos(), "an assignment to %s: the uses are never reassigned (TestTraceUseConstructors)", types.ExprString(l))
					}
				}
			case *ast.IncDecStmt:
				if isUseVar(x.X) {
					report(x.Pos(), "%s on %s: the uses are never changed (TestTraceUseConstructors)", x.Tok, types.ExprString(x.X))
				}
			case *ast.UnaryExpr:
				if x.Op == token.AND && isUseVar(x.X) {
					report(x.Pos(), "the address of %s: a pointer can reassign it (TestTraceUseConstructors)", types.ExprString(x.X))
				}
			case *ast.RangeStmt:
				for _, e := range []ast.Expr{x.Key, x.Value} {
					if e != nil && isUseVar(e) {
						report(e.Pos(), "a range target %s (TestTraceUseConstructors)", types.ExprString(e))
					}
				}
			}
			return true
		})
	}
	if typeDecls != 1 {
		errs = append(errs, fmt.Sprintf("type TraceUse: %d valid declarations in %s, want 1", typeDecls, hdr))
	}
	for _, v := range []string{"TraceForRerun", "TraceForView"} {
		if vars[v] != 1 {
			errs = append(errs, fmt.Sprintf("%s: %d valid declarations in %s, want 1", v, vars[v], hdr))
		}
	}
	return errs, typeDecls + vars["TraceForRerun"] + vars["TraceForView"]
}

// constructorLit returns the composite literal that initialises the i-th name
// of s, or nil if it has none.
func constructorLit(s *ast.ValueSpec, i int) *ast.CompositeLit {
	if i >= len(s.Values) {
		return nil
	}
	lit, _ := ast.Unparen(s.Values[i]).(*ast.CompositeLit)
	return lit
}

// isKind reports whether lit is TraceUse{useKind: kind}.
func isKind(lit *ast.CompositeLit, kind string) bool {
	id, ok := lit.Type.(*ast.Ident)
	if !ok || id.Name != "TraceUse" || len(lit.Elts) != 1 {
		return false
	}
	kv, ok := lit.Elts[0].(*ast.KeyValueExpr)
	if !ok {
		return false
	}
	k, kok := kv.Key.(*ast.Ident)
	v, vok := kv.Value.(*ast.Ident)
	return kok && vok && k.Name == "useKind" && v.Name == kind
}

// isTraceUse reports whether e names the type TraceUse, qualified or not.
func isTraceUse(e ast.Expr) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		return x.Name == "TraceUse"
	case *ast.SelectorExpr:
		return x.Sel.Name == "TraceUse"
	}
	return false
}

// isUseVar reports whether e names TraceForRerun or TraceForView, qualified
// or not.
func isUseVar(e ast.Expr) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		return x.Name == "TraceForRerun" || x.Name == "TraceForView"
	case *ast.SelectorExpr:
		return x.Sel.Name == "TraceForRerun" || x.Sel.Name == "TraceForView"
	}
	return false
}

// traceUseSlot reports whether the i-th name of a package-level var spec s
// is a place a TraceUse can be stored under another name: declared with that
// type, or initialised from a TraceUse value (a use variable or a TraceUse
// literal). TraceForRerun and TraceForView are not passed here.
func traceUseSlot(s *ast.ValueSpec, i int) bool {
	if isTraceUse(s.Type) {
		return true
	}
	if i >= len(s.Values) {
		return false
	}
	if lit, ok := ast.Unparen(s.Values[i]).(*ast.CompositeLit); ok {
		return isTraceUse(lit.Type)
	}
	return isUseVar(s.Values[i])
}

// TestTraceUseConstructorsCatchMutations feeds traceUseConstructorErrors the
// tree's shape and one mutation per way to make or change a TraceUse, and
// requires the verdict of each, so TestTraceUseConstructors is not vacuous.
// The review's three mutants of round 1 (parseTraceChecked(raw, 1),
// host.TraceUse(1), host.TraceForRerun+1) do not compile outside host, since
// the field is unexported; the rows here are the forms that do compile (inside
// host, or as an assignment) and the conversion the compiler also refuses.
func TestTraceUseConstructorsCatchMutations(t *testing.T) {
	const typ = "type TraceUse struct{ useKind uint8 }\n\nconst (\n\tuseRerun uint8 = iota + 1\n\tuseView\n)\n\n"
	const vars = "var (\n\tTraceForRerun = TraceUse{useKind: useRerun}\n\tTraceForView = TraceUse{useKind: useView}\n)\n\n"
	const read = "func ReadTraceFile(b []byte, use TraceUse) error {\n\tif use != TraceForRerun && use != TraceForView {\n\t\treturn nil\n\t}\n\treturn nil\n}\n"
	hdr := func(typ, vars, rest string) map[string]string {
		return map[string]string{"host/header.go": "package host\n\n" + typ + vars + read + rest}
	}
	cmd := func(body string) map[string]string {
		return map[string]string{"cmd/mangosim/x.go": "package main\n\nfunc f() {\n\t" + body + "\n}\n"}
	}
	hostFn := func(body string) map[string]string {
		return map[string]string{"host/x.go": "package host\n\nfunc g(use TraceUse) {\n\t" + body + "\n}\n"}
	}
	for _, c := range []struct {
		name  string
		files map[string]string // added to the tree's shape, replacing its files of the same name
		bad   bool
		names string // "" or a substring of the joined errors
		n     int    // the exact number of errors, or 0 not to check it
	}{
		{"the tree's shape", nil, false, "", 0},
		{"the empty literal outside host", cmd("use := host.TraceUse{}\n\t_ = use"), false, "", 0},
		{"a copy of a use", cmd("use := host.TraceForView\n\t_ = use"), false, "", 0},
		{"a comment and a string spelling the names", cmd("_ = \"TraceUse(1) useKind\" // TraceForView = x"), false, "", 0},
		{"a test file is not scanned", map[string]string{"host/x_test.go": "package host\n\nfunc TestX() {\n\t_ = TraceUse{useKind: 7}\n}\n"}, false, "", 0},
		{"a conversion (the review's L2)", cmd("host.ReadTraceFile(raw, host.TraceUse(1))"), true, "a conversion to TraceUse", 0},
		{"a conversion in host", hostFn("_ = TraceUse(use)"), true, "a conversion to TraceUse", 0},
		{"a keyed literal in host", hostFn("_ = TraceUse{useKind: 1}"), true, "a TraceUse literal with elements", 0},
		{"a positional literal in host", hostFn("_ = TraceUse{1}"), true, "a TraceUse literal with elements", 0},
		{"a keyed literal of a kind in host", hostFn("_ = TraceUse{useKind: useView}"), true, "a TraceUse literal with elements", 0},
		{"a literal outside host", cmd("_ = host.TraceUse{useKind: 1}"), true, "a TraceUse literal with elements", 0},
		{"a write of the field", hostFn("use.useKind = useView"), true, "useKind outside the declarations", 0},
		{"an increment of the field", hostFn("use.useKind++"), true, "useKind outside the declarations", 0},
		{"a read of the field", hostFn("_ = use.useKind == useView"), true, "useKind outside the declarations", 0},
		{"a kind named elsewhere", hostFn("_ = useView"), true, "useView outside the declarations", 0},
		{"a third use in header.go", hdr(typ, vars, "\nvar third = TraceUse{useKind: useView}\n"), true, "a TraceUse literal with elements", 0},
		{"the variables swapped", hdr(typ, "var (\n\tTraceForRerun = TraceUse{useKind: useView}\n\tTraceForView = TraceUse{useKind: useRerun}\n)\n\n", ""), true, "TraceForRerun must be declared once", 0},
		{"a raw kind in a variable", hdr(typ, "var (\n\tTraceForRerun = TraceUse{useKind: useRerun}\n\tTraceForView = TraceUse{useKind: 2}\n)\n\n", ""), true, "TraceForView must be declared once", 0},
		{"a zero literal in a variable", hdr(typ, "var (\n\tTraceForRerun = TraceUse{useKind: useRerun}\n\tTraceForView = TraceUse{}\n)\n\n", ""), true, "TraceForView must be declared once", 0},
		{"a variable made from the other", hdr(typ, "var (\n\tTraceForRerun = TraceUse{useKind: useRerun}\n\tTraceForView = TraceForRerun\n)\n\n", ""), true, "TraceForView must be declared once", 0},
		{"both variables in one spec", hdr(typ, "var TraceForRerun, TraceForView = TraceUse{useKind: useRerun}, TraceUse{useKind: useView}\n\n", ""), true, "must be declared once", 0},
		{"a variable declared in another file", map[string]string{"host/other.go": "package host\n\nvar TraceForView = TraceUse{useKind: useView}\n"}, true, "TraceForView must be declared once", 0},
		{"a variable removed", hdr(typ, "var TraceForRerun = TraceUse{useKind: useRerun}\n\n", ""), true, "TraceForView: 0 valid declarations", 0},
		{"a variable declared twice", hdr(typ, vars+"var TraceForView = TraceUse{useKind: useView}\n\n", ""), true, "TraceForView: 2 valid declarations", 0},
		{"the type gets an exported field", hdr("type TraceUse struct {\n\tuseKind uint8\n\tKind    int\n}\n\nconst (\n\tuseRerun uint8 = iota + 1\n\tuseView\n)\n\n", vars, ""), true, "type TraceUse must be a struct with the one field useKind", 0},
		{"the field renamed", hdr("type TraceUse struct{ kind uint8 }\n\nconst (\n\tuseRerun uint8 = iota + 1\n\tuseView\n)\n\n", vars, ""), true, "type TraceUse must be a struct with the one field useKind", 0},
		{"the field exported", hdr("type TraceUse struct{ UseKind uint8 }\n\nconst (\n\tuseRerun uint8 = iota + 1\n\tuseView\n)\n\n", vars, ""), true, "type TraceUse must be a struct with the one field useKind", 0},
		{"the type is a number again", hdr("type TraceUse uint8\n\nconst (\n\tuseRerun uint8 = iota + 1\n\tuseView\n)\n\n", vars, ""), true, "type TraceUse must be a struct with the one field useKind", 0},
		{"the type declared outside header.go", map[string]string{"host/other.go": "package host\n\ntype TraceUse struct{ useKind uint8 }\n"}, true, "type TraceUse is declared outside", 0},
		{"an assignment to a use", cmd("host.TraceForRerun = host.TraceForView"), true, "an assignment to host.TraceForRerun", 0},
		{"an assignment inside host", hostFn("TraceForView = TraceForRerun"), true, "an assignment to TraceForView", 0},
		{"a parenthesised assignment", hostFn("(TraceForView) = TraceForRerun"), true, "an assignment to (TraceForView)", 0},
		{"a tuple assignment", hostFn("a, TraceForView = 1, TraceForRerun\n\t_ = a"), true, "an assignment to TraceForView", 0},
		{"an op-assignment", hostFn("TraceForView += 1"), true, "an assignment to TraceForView", 0},
		{"an increment of a use", hostFn("TraceForView++"), true, "++ on TraceForView", 0},
		{"the address of a use", cmd("p := &host.TraceForRerun\n\t_ = p"), true, "the address of host.TraceForRerun", 0},
		{"a range over a use", hostFn("for TraceForView = range []int{1} {\n\t}"), true, "a range target TraceForView", 0},
		{"a file that does not parse", map[string]string{"cmd/mangosim/broken.go": "package main\n\nfunc (\n"}, true, "cmd/mangosim/broken.go:", 0},
		// A package-level variable of type TraceUse other than the two: the
		// review's mutant declares one for the view to be stored in. One
		// error each unless noted.
		{"a second package variable of type TraceUse", hdr(typ, vars, "\nvar TraceForShow TraceUse\n"), true, "the package-level variable TraceForShow", 1},
		{"a second package variable of type TraceUse in another file", map[string]string{"host/other.go": "package host\n\nvar slot TraceUse\n"}, true, "the package-level variable slot", 1},
		{"a package variable of type TraceUse outside host", map[string]string{"cmd/mangosim/x.go": "package main\n\nvar slot host.TraceUse\n"}, true, "the package-level variable slot", 1},
		{"two package variables in one spec", hdr(typ, vars, "\nvar a, b TraceUse\n"), true, "the package-level variable a", 2},
		{"a package variable with the type and a value", hdr(typ, vars, "\nvar slot TraceUse = TraceForRerun\n"), true, "the package-level variable slot", 1},
		{"a package variable initialised from the view", hdr(typ, vars, "\nvar show = TraceForView\n"), true, "the package-level variable show", 1},
		{"a package variable initialised from the view outside host", map[string]string{"cmd/mangosim/x.go": "package main\n\nvar show = host.TraceForView\n"}, true, "the package-level variable show", 1},
		{"a package variable initialised from the rerun use", hdr(typ, vars, "\nvar again = TraceForRerun\n"), true, "the package-level variable again", 1},
		{"a package variable initialised from an empty literal", hdr(typ, vars, "\nvar slot = TraceUse{}\n"), true, "the package-level variable slot", 1},
		{"a package variable initialised from an empty literal outside host", map[string]string{"cmd/mangosim/x.go": "package main\n\nvar slot = host.TraceUse{}\n"}, true, "the package-level variable slot", 1},
		{"a conversion in a package variable", hdr(typ, vars, "\nvar slot = TraceUse(TraceForRerun)\n"), true, "a conversion to TraceUse", 1},
		// Every name of a spec is checked, at each position: a TraceUse value
		// on the second, the middle, the last or the first name only, of a
		// spec with no type (review 3814's K15 read the first name only).
		{"a second name initialised from the rerun use", hdr(typ, vars, "\nvar a, b = 1, TraceForRerun\n"), true, "the package-level variable b", 1},
		{"a middle name initialised from an empty literal", hdr(typ, vars, "\nvar a, b, c = 1, TraceUse{}, 1\n"), true, "the package-level variable b", 1},
		{"a last name initialised from the view", hdr(typ, vars, "\nvar a, b, c = 1, 1, TraceForView\n"), true, "the package-level variable c", 1},
		{"a first name initialised from the rerun use", hdr(typ, vars, "\nvar a, b = TraceForRerun, 1\n"), true, "the package-level variable a", 1},
		// The constructor scan alone does not report a local variable of type
		// TraceUse: the site scan's type rule and value rule do
		// (TestTraceForViewSitesCatchMutations, "a local variable of type
		// TraceUse"). A local is where a store starts (review 3814, F1).
		{"a local variable of type TraceUse", hostFn("var u TraceUse\n\tu = TraceForView\n\t_ = u"), false, "", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			files := hdr(typ, vars, "")
			for k, v := range c.files {
				files[k] = v
			}
			errs, sites := traceUseConstructorErrors(token.NewFileSet(), files)
			if (len(errs) > 0) != c.bad {
				t.Errorf("errors %q, want failure=%v", errs, c.bad)
			}
			if c.names != "" && !strings.Contains(strings.Join(errs, "\n"), c.names) {
				t.Errorf("errors %q, want one naming %q", errs, c.names)
			}
			if c.n > 0 && len(errs) != c.n {
				t.Errorf("errors %d %q, want %d", len(errs), errs, c.n)
			}
			if !c.bad && sites != traceUseDecls {
				t.Errorf("sites %d, want %d", sites, traceUseDecls)
			}
		})
	}
}

// minParsePlanCallers is how many non-test callers of ParsePlan the tree
// must hold at least. The plan the scan came from lists 8; the public export
// (scripts/export.sh) ships 7 of them (adapters/nats/cmd/natsim is not
// shipped), and this repository 8, so the floor is the shipped count: it
// holds in both trees, and a caller removed from either still fails here.
const minParsePlanCallers = 7

// TestParsePlanNoteHandled: every call of ParsePlan in the tree's non-test
// code keeps the note (its second result): a caller that drops it with the
// blank identifier is refused here, since the compiler cannot tell a dropped
// note from a printed one.
func TestParsePlanNoteHandled(t *testing.T) {
	errs, sites := planNoteErrors(token.NewFileSet(), treeSources(t))
	for _, e := range errs {
		t.Error(e)
	}
	if sites < minParsePlanCallers {
		t.Errorf("the scan saw %d ParsePlan calls, want at least %d: it has gone vacuous", sites, minParsePlanCallers)
	}
}

// planNoteErrors reports every call of ParsePlan in the non-test files
// (sources by slash path) that drops the note, ParsePlan's second result. A
// call keeps it as the one right-hand side of an assignment to three
// operands whose second is not the blank identifier, or as the one result
// of a return; any other shape is reported (an argument, a go or defer, an
// assignment to two operands). sites counts the calls seen. A file that does
// not parse is reported.
func planNoteErrors(fset *token.FileSet, files map[string]string) (errs []string, sites int) {
	for _, name := range sortedNames(files) {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, files[name], 0)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		kept := map[*ast.CallExpr]bool{}
		ast.Inspect(f, func(n ast.Node) bool {
			switch s := n.(type) {
			case *ast.AssignStmt:
				if len(s.Rhs) == 1 {
					if call, ok := ast.Unparen(s.Rhs[0]).(*ast.CallExpr); ok && isPlanParse(call) {
						kept[call] = len(s.Lhs) == 3 && !isBlank(s.Lhs[1])
					}
				}
			case *ast.ReturnStmt:
				if len(s.Results) == 1 {
					if call, ok := ast.Unparen(s.Results[0]).(*ast.CallExpr); ok && isPlanParse(call) {
						kept[call] = true
					}
				}
			}
			return true
		})
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || !isPlanParse(call) {
				return true
			}
			sites++
			if !kept[call] {
				errs = append(errs, fmt.Sprintf("%s: %s drops the plan's note (ParsePlan's second result): assign it and print it before the plan runs (PlanNote)", fset.Position(call.Pos()), types.ExprString(call)))
			}
			return true
		})
	}
	return errs, sites
}

// isPlanParse reports whether call calls ParsePlan, qualified or not.
func isPlanParse(call *ast.CallExpr) bool {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		return fn.Name == "ParsePlan"
	case *ast.SelectorExpr:
		return fn.Sel.Name == "ParsePlan"
	}
	return false
}

// isBlank reports whether e is the blank identifier.
func isBlank(e ast.Expr) bool {
	id, ok := ast.Unparen(e).(*ast.Ident)
	return ok && id.Name == "_"
}

// TestParsePlanNoteHandledCatchMutations feeds planNoteErrors one caller in
// each shape ParsePlan's results can take, and requires the verdict of each,
// so TestParsePlanNoteHandled is not vacuous.
func TestParsePlanNoteHandledCatchMutations(t *testing.T) {
	for _, c := range []struct {
		name, body string // body: the statements of the caller
		bad        bool
	}{
		{"three new variables", "p, note, err := host.ParsePlan(b)", false},
		{"assigned", "var p *host.Plan\nvar note host.PlanNote\nvar err error\np, note, err = host.ParsePlan(b)", false},
		{"a field", "c.plan, note, err = host.ParsePlan(b)", false},
		{"in an if", "if p, note, err := host.ParsePlan(b); err != nil {\n\treturn err\n}\nreturn nil", false},
		{"returned", "return host.ParsePlan(b)", false},
		{"parenthesised", "p, note, err := (host.ParsePlan(b))", false},
		{"in package host", "p, note, err := ParsePlan(b)", false},
		{"the plan dropped, the note kept", "_, note, err := host.ParsePlan(b)", false},
		{"the note dropped", "p, _, err := host.ParsePlan(b)", true},
		{"the note dropped, assigned", "p, _, err = host.ParsePlan(b)", true},
		{"the note dropped in an if", "if p, _, err := host.ParsePlan(b); err != nil {\n\treturn err\n}\nreturn nil", true},
		{"two results", "p, err := host.ParsePlan(b)", true},
		{"one result", "p := host.ParsePlan(b)", true},
		{"four results", "p, note, err, x := host.ParsePlan(b)", true},
		{"a second right-hand side", "p, note, err, x := host.ParsePlan(b), 1", true},
		{"an expression statement", "host.ParsePlan(b)", true},
		{"in a go statement", "go host.ParsePlan(b)", true},
		{"in a defer", "defer host.ParsePlan(b)", true},
		{"an argument", "use(host.ParsePlan(b))", true},
		{"returned with another result", "return host.ParsePlan(b), nil", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			files := map[string]string{"cmd/mangosim/x.go": "package main\n\nfunc f(b []byte) error {\n\t" + c.body + "\n\treturn nil\n}\n"}
			errs, sites := planNoteErrors(token.NewFileSet(), files)
			if sites != 1 || (len(errs) > 0) != c.bad {
				t.Errorf("sites %d, errors %q: want 1 site, failure=%v", sites, errs, c.bad)
			}
		})
	}
	// A test file is not scanned, and a file that does not parse is reported.
	errs, sites := planNoteErrors(token.NewFileSet(), map[string]string{
		"cmd/mangosim/x_test.go": "package main\n\nfunc f(b []byte) {\n\tp, _, err := host.ParsePlan(b)\n\t_, _ = p, err\n}\n",
		"cmd/mangosim/y.go":      "package main\n\nfunc (\n",
	})
	if sites != 0 || len(errs) != 1 || !strings.Contains(errs[0], "cmd/mangosim/y.go") {
		t.Errorf("sites %d, errors %q: want 0 sites and the parse error of y.go", sites, errs)
	}
}
