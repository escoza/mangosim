package codecheck

// Stable-set check (release item X4; B3, B4, R28): the packages that
// docs/compatibility.md lists as stable, and the two file formats, are pinned
// by golden text files under testdata/apisurface/, compared both ways.
//
// TestAPISurface prints, for each package of the docs' package table, every
// exported declaration without an `Experimental:` doc paragraph (top-level
// funcs, types, vars and consts with their values; methods of those types;
// exported struct fields; interface methods and embeds), grouped by the
// file's //go:build constraint, then the "reaches:" list: each place a printed
// declaration names a type of a mangosim package that is not stable, or an
// experimental type of its own package. A declaration missing from the golden
// fails, a golden line with no declaration fails, and a new reach fails with
// the B4 message (the list only shrinks). Marking a listed declaration
// Experimental: drops its line, so it fails too: never both, never neither.
// The golden files must be exactly one per docs row, so this file holds no
// package-name literal.
//
// TestStableFormats prints the trace-header prefix, the plan's format and
// version, and one line per JSON field of Header and Plan and of every type
// they reach (key, Go type, every json tag option), plus each method that
// replaces encoding/json's default encoding or decoding of a reached type,
// its own or promoted from an embedded struct (jsonHooks), and compares it
// with formats.txt.
//
// Regenerate (only to record a deliberate change, which the reviewer reads):
//
//	go test ./internal/codecheck -run 'TestAPISurface$|TestStableFormats$' -update

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/printer"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const (
	apiDir        = "testdata/apisurface"                      // the goldens, relative to this package
	formatsGolden = "formats.txt"                              // the file-format golden in apiDir
	compatDoc     = "docs/compatibility.md"                    // the page whose package table is the stable set, relative to mangosim/
	stableSection = "## Stable Go API and file formats in 0.x" // the section of compatDoc holding the package table
	reachesHeader = "reaches:"                                 // the golden section after the declarations
	apiHeader     = "# Stable Go API (docs/compatibility.md). Regenerate: go test ./internal/codecheck -run TestAPISurface -update"
	formatsHeader = "# Stable file formats (docs/compatibility.md). Regenerate: go test ./internal/codecheck -run TestStableFormats -update"
)

// pkgCellRE is the first cell of a package row: one backticked package
// directory, relative to the module root ("sim", "mangosim/crashtest").
var pkgCellRE = regexp.MustCompile("^`([a-z][a-z0-9]*(?:/[a-z][a-z0-9]*)*)`$")

// expNameRE is a backticked name in an Experimental cell: a declaration of
// the row's package, or a method or field of one of its types.
var expNameRE = regexp.MustCompile(`^[A-Z][A-Za-z0-9_]*(?:\.[A-Z][A-Za-z0-9_]*)?$`)

// expColumn is the header cell whose column lists a package's experimental
// names (checked by checkExperimental).
const expColumn = "Experimental"

// stablePackages returns the package column of the "| Package |" table in
// md's stableSection, in order. It fails closed: no section, no table, an
// empty table, a carriage return, a first cell that is not exactly one
// backticked package directory, or a duplicate is an error.
func stablePackages(md string) ([]string, error) {
	pkgs, _, err := packageTable(md)
	return pkgs, err
}

// packageTable is stablePackages plus, per package, the backticked names of
// its Experimental cell. It fails closed on that column too: a header with
// no cell spelled exactly Experimental, or with two, a row with no such
// cell, unbalanced backticks, or a backticked token that is not a Go name or
// Type.Member (expNameRE) is an error, so a renamed or dropped header cannot
// turn the column check off.
func packageTable(md string) ([]string, map[string][]string, error) {
	var out []string
	exp := map[string][]string{}
	expCol := -1 // the Experimental column's index in strings.Split(row, "|")
	seen := map[string]bool{}
	in, table, found := false, false, false
	for i, l := range strings.Split(md, "\n") {
		if strings.HasPrefix(l, "## ") {
			in, table = l == stableSection, false
			found = found || in
			continue
		}
		if !in {
			continue
		}
		if strings.ContainsRune(l, '\r') {
			return nil, nil, fmt.Errorf("%s:%d: carriage return in the stable section", compatDoc, i+1)
		}
		switch {
		case strings.HasPrefix(l, "| Package |"):
			table, expCol = true, -1
			n := 0
			for j, c := range strings.Split(l, "|") {
				if strings.TrimSpace(c) == expColumn {
					expCol, n = j, n+1
				}
			}
			if n != 1 {
				return nil, nil, fmt.Errorf("%s:%d: the \"| Package |\" table has %d header cells spelled exactly %q, want 1", compatDoc, i+1, n, expColumn)
			}
		case table && strings.HasPrefix(l, "|---"):
		case table && strings.HasPrefix(l, "|"):
			cells := strings.Split(l, "|")
			cell := strings.TrimSpace(cells[1])
			m := pkgCellRE.FindStringSubmatch(cell)
			if m == nil {
				return nil, nil, fmt.Errorf("%s:%d: package cell %q is not one backticked package directory", compatDoc, i+1, cell)
			}
			if seen[m[1]] {
				return nil, nil, fmt.Errorf("%s:%d: package %s listed twice", compatDoc, i+1, m[1])
			}
			seen[m[1]] = true
			out = append(out, m[1])
			if expCol >= len(cells)-1 { // the last element of the split is what follows the closing "|"
				return nil, nil, fmt.Errorf("%s:%d: package %s has no %s cell", compatDoc, i+1, m[1], expColumn)
			}
			parts := strings.Split(cells[expCol], "`")
			if len(parts)%2 == 0 {
				return nil, nil, fmt.Errorf("%s:%d: unbalanced backticks in the %s cell of %s", compatDoc, i+1, expColumn, m[1])
			}
			for j := 1; j < len(parts); j += 2 {
				if !expNameRE.MatchString(parts[j]) {
					return nil, nil, fmt.Errorf("%s:%d: %q in the %s cell of %s is not a Go name or Type.Member", compatDoc, i+1, parts[j], expColumn, m[1])
				}
				exp[m[1]] = append(exp[m[1]], parts[j])
			}
		default:
			table = false
		}
	}
	if !found {
		return nil, nil, fmt.Errorf("%s: no section %q", compatDoc, stableSection)
	}
	if len(out) == 0 {
		return nil, nil, fmt.Errorf("%s: no rows in the \"| Package |\" table of %q", compatDoc, stableSection)
	}
	return out, exp, nil
}

// goldenName is the golden file name (without ".txt") of package directory
// pkg: its slashes turned into dots, so the goldens stay one flat directory.
func goldenName(pkg string) string { return strings.ReplaceAll(pkg, "/", ".") }

// checkExperimental returns a message unless name (expNameRE) is declared in
// p and marked Experimental: a top-level declaration with the paragraph in
// its own doc or its group's; or, for "T.M", a method or a struct field M
// declared on type T, with the paragraph on M or on T.
func checkExperimental(p *pkgInfo, name string) string {
	typ, member, dotted := strings.Cut(name, ".")
	found, exp := false, false
	note := func(docs ...*ast.CommentGroup) { found, exp = true, exp || experimental(docs...) }
	for _, f := range p.Files {
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				switch {
				case !dotted && d.Recv == nil && d.Name.Name == name:
					note(d.Doc)
				case dotted && d.Recv != nil && recvName(d) == typ && d.Name.Name == member:
					note(append(typeDocs(p, typ), d.Doc)...)
				}
			case *ast.GenDecl:
				for _, sp := range d.Specs {
					switch sp := sp.(type) {
					case *ast.TypeSpec:
						if !dotted && sp.Name.Name == name {
							note(d.Doc, sp.Doc)
						}
						if st, ok := sp.Type.(*ast.StructType); ok && dotted && sp.Name.Name == typ {
							for _, fl := range st.Fields.List {
								for _, n := range fl.Names {
									if n.Name == member {
										note(fl.Doc, d.Doc, sp.Doc)
									}
								}
							}
						}
					case *ast.ValueSpec:
						for _, n := range sp.Names {
							if !dotted && n.Name == name {
								note(d.Doc, sp.Doc)
							}
						}
					}
				}
			}
		}
	}
	switch {
	case !found:
		return fmt.Sprintf("%s: the %s column of %s names %s, which the package does not declare", compatDoc, expColumn, p.Dir, name)
	case !exp:
		return fmt.Sprintf("%s: the %s column of %s names %s, which has no Experimental: doc paragraph (B3: a name the docs call experimental says so where it is declared)", compatDoc, expColumn, p.Dir, name)
	}
	return ""
}

// typeDocs returns the docs of type name in p: its group's and its own.
func typeDocs(p *pkgInfo, name string) []*ast.CommentGroup {
	for _, f := range p.Files {
		for _, d := range f.Decls {
			if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.TYPE {
				for _, sp := range gd.Specs {
					if ts := sp.(*ast.TypeSpec); ts.Name.Name == name {
						return []*ast.CommentGroup{gd.Doc, ts.Doc}
					}
				}
			}
		}
	}
	return nil
}

// goldenPackages returns the package goldens in dir (every name but
// formatsGolden, without ".txt"), sorted. A directory or a file that does not
// end in ".txt" is an error.
func goldenPackages(dir string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		name, ok := strings.CutSuffix(e.Name(), ".txt")
		switch {
		case e.IsDir() || !e.Type().IsRegular():
			return nil, fmt.Errorf("%s/%s: not a regular file", dir, e.Name())
		case !ok:
			return nil, fmt.Errorf("%s/%s: not a .txt golden", dir, e.Name())
		case e.Name() != formatsGolden:
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out, nil
}

// experimental reports whether any of docs has a paragraph that starts with
// "Experimental:".
func experimental(docs ...*ast.CommentGroup) bool {
	for _, d := range docs {
		if d == nil {
			continue
		}
		for _, para := range strings.Split(d.Text(), "\n\n") {
			if strings.HasPrefix(para, "Experimental:") {
				return true
			}
		}
	}
	return false
}

// fileConstraint is f's //go:build expression, or "all" without one.
func fileConstraint(f *ast.File) string {
	for _, cg := range f.Comments {
		if cg.Pos() >= f.Package {
			break
		}
		for _, c := range cg.List {
			if constraint.IsGoBuild(c.Text) {
				if e, err := constraint.Parse(c.Text); err == nil {
					return e.String()
				}
				return c.Text
			}
		}
	}
	return "all"
}

var newlineRE = regexp.MustCompile(`\n\s*`)

// src prints n on one line.
func src(fset *token.FileSet, n any) string {
	var b bytes.Buffer
	if err := printer.Fprint(&b, fset, n); err != nil {
		return fmt.Sprintf("<%v>", err)
	}
	return newlineRE.ReplaceAllString(b.String(), " ")
}

// surface collects one package's golden lines.
type surface struct {
	fset    *token.FileSet
	stable  map[string]bool     // stable package directories (a reach is a module type outside them)
	exp     map[string]bool     // this package's exported types marked Experimental:
	groups  map[string][]string // build constraint to its declaration lines
	reaches map[string]bool     // "Decl -> pkg.Type" lines
}

// typeRefs calls fn for every type name e mentions: pkg is "" for a name of
// e's own package and the import name otherwise. e is a type expression or a
// type parameter list (constraints included). Parameter and field names are
// not visited.
func typeRefs(e ast.Node, fn func(pkg, name string)) {
	fields := func(fl *ast.FieldList) {
		if fl != nil {
			for _, f := range fl.List {
				typeRefs(f.Type, fn)
			}
		}
	}
	switch e := e.(type) {
	case *ast.Ident:
		fn("", e.Name)
	case *ast.SelectorExpr:
		if x, ok := e.X.(*ast.Ident); ok {
			fn(x.Name, e.Sel.Name)
		}
	case *ast.StarExpr:
		typeRefs(e.X, fn)
	case *ast.ParenExpr:
		typeRefs(e.X, fn)
	case *ast.Ellipsis:
		typeRefs(e.Elt, fn)
	case *ast.ArrayType:
		typeRefs(e.Elt, fn)
	case *ast.MapType:
		typeRefs(e.Key, fn)
		typeRefs(e.Value, fn)
	case *ast.ChanType:
		typeRefs(e.Value, fn)
	case *ast.FuncType:
		fields(e.TypeParams)
		fields(e.Params)
		fields(e.Results)
	case *ast.StructType:
		fields(e.Fields)
	case *ast.InterfaceType:
		fields(e.Methods)
	case *ast.IndexExpr:
		typeRefs(e.X, fn)
		typeRefs(e.Index, fn)
	case *ast.IndexListExpr:
		typeRefs(e.X, fn)
		for _, x := range e.Indices {
			typeRefs(x, fn)
		}
	case *ast.FieldList: // a type parameter list
		fields(e)
	case *ast.BinaryExpr: // a constraint union, A | B
		typeRefs(e.X, fn)
		typeRefs(e.Y, fn)
	case *ast.UnaryExpr: // a constraint term, ~A
		typeRefs(e.X, fn)
	}
}

// imports maps f's import names to their mangosim directories ("" for a
// package outside the module).
func imports(f *ast.File) map[string]string {
	m := map[string]string{}
	for _, im := range f.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		name := path.Base(p)
		if im.Name != nil {
			name = im.Name.Name
		}
		m[name] = importDir(p)
	}
	return m
}

// add records line in group g and the reaches of the type expressions in ns.
func (s *surface) add(g, key, line string, im map[string]string, ns ...ast.Node) {
	s.groups[g] = append(s.groups[g], line)
	for _, n := range ns {
		typeRefs(n, func(pkg, name string) {
			switch dir := im[pkg]; {
			case pkg == "" && s.exp[name]:
				s.reaches[key+" -> "+name+" (experimental)"] = true
			case pkg != "" && dir != "" && !s.stable[dir]:
				s.reaches[key+" -> "+path.Base(dir)+"."+name] = true
			}
		})
	}
}

// apiSurface is the golden text of p: the declarations by build constraint,
// then the reaches. stable holds the stable package directories.
func apiSurface(p *pkgInfo, stable map[string]bool) string {
	s := &surface{fset: p.Fset, stable: stable, exp: map[string]bool{}, groups: map[string][]string{}, reaches: map[string]bool{}}
	for _, f := range p.Files {
		for _, d := range f.Decls {
			if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.TYPE {
				for _, sp := range gd.Specs {
					if ts := sp.(*ast.TypeSpec); ts.Name.IsExported() && experimental(gd.Doc, ts.Doc) {
						s.exp[ts.Name.Name] = true
					}
				}
			}
		}
	}
	for _, f := range p.Files {
		g, im := fileConstraint(f), imports(f)
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				s.funcDecl(g, im, d)
			case *ast.GenDecl:
				s.genDecl(g, im, d)
			}
		}
	}
	var b strings.Builder
	b.WriteString(apiHeader + "\n")
	gs := make([]string, 0, len(s.groups))
	for g := range s.groups {
		gs = append(gs, g)
	}
	sort.Strings(gs)
	for _, g := range gs {
		sort.Strings(s.groups[g])
		b.WriteString("[" + g + "]\n" + strings.Join(s.groups[g], "\n") + "\n")
	}
	b.WriteString(reachesHeader + "\n")
	rs := make([]string, 0, len(s.reaches))
	for r := range s.reaches {
		rs = append(rs, r)
	}
	sort.Strings(rs)
	for _, r := range rs {
		b.WriteString(r + "\n")
	}
	return b.String()
}

// funcDecl records an exported func, or an exported method of an exported
// type that is not experimental.
func (s *surface) funcDecl(g string, im map[string]string, d *ast.FuncDecl) {
	if !d.Name.IsExported() || experimental(d.Doc) {
		return
	}
	cp := *d
	cp.Doc, cp.Body = nil, nil
	key := d.Name.Name
	if d.Recv != nil {
		r := recvName(d)
		if !ast.IsExported(r) || s.exp[r] {
			return
		}
		key = r + "." + key
		cp.Recv = &ast.FieldList{List: []*ast.Field{{Type: d.Recv.List[0].Type}}}
	}
	s.add(g, key, src(s.fset, &cp), im, d.Type)
}

// genDecl records the exported, non-experimental specs of d.
func (s *surface) genDecl(g string, im map[string]string, d *ast.GenDecl) {
	var typ ast.Expr
	var vals []ast.Expr
	usesIota := strings.Contains(src(s.fset, d), "iota")
	for i, sp := range d.Specs {
		switch sp := sp.(type) {
		case *ast.TypeSpec:
			if sp.Name.IsExported() && !s.exp[sp.Name.Name] {
				s.typeSpec(g, im, sp)
			}
		case *ast.ValueSpec:
			if sp.Type != nil || len(sp.Values) > 0 {
				typ, vals = sp.Type, sp.Values
			}
			for j, n := range sp.Names {
				if !n.IsExported() || experimental(d.Doc, sp.Doc) {
					continue
				}
				one := &ast.ValueSpec{Names: []*ast.Ident{n}, Type: typ}
				if j < len(vals) && (d.Tok == token.CONST || typ == nil) {
					one.Values = []ast.Expr{vals[j]}
				}
				line := d.Tok.String() + " " + src(s.fset, one)
				if d.Tok == token.CONST && usesIota {
					line += fmt.Sprintf(" (iota %d)", i)
				}
				s.add(g, n.Name, line, im, typ)
			}
		}
	}
}

// typeSpec records an exported type, its exported fields (struct) or its
// methods and embeds (interface).
func (s *surface) typeSpec(g string, im map[string]string, ts *ast.TypeSpec) {
	cp := *ts
	cp.Doc, cp.Comment = nil, nil
	name := ts.Name.Name
	var fl *ast.FieldList
	switch t := ts.Type.(type) {
	case *ast.StructType:
		cp.Type, fl = ast.NewIdent("struct"), t.Fields
	case *ast.InterfaceType:
		cp.Type, fl = ast.NewIdent("interface"), t.Methods
	}
	if fl == nil {
		s.add(g, name, "type "+src(s.fset, &cp), im, ts.TypeParams, ts.Type)
		return
	}
	s.add(g, name, "type "+src(s.fset, &cp), im, ts.TypeParams)
	_, iface := ts.Type.(*ast.InterfaceType)
	for _, f := range fl.List {
		if experimental(f.Doc) {
			continue
		}
		if len(f.Names) == 0 {
			s.add(g, name+"."+embedName(f.Type), "embed "+name+" "+src(s.fset, f.Type), im, f.Type)
			continue
		}
		for _, n := range f.Names {
			switch {
			case !n.IsExported():
			case iface:
				s.add(g, name+"."+n.Name, "method "+name+"."+n.Name+strings.TrimPrefix(src(s.fset, f.Type), "func"), im, f.Type)
			default:
				s.add(g, name+"."+n.Name, "field "+name+"."+n.Name+" "+src(s.fset, f.Type), im, f.Type)
			}
		}
	}
}

// goldenKeys returns the lines of a golden text, each prefixed by its
// section ("[group]" or reachesHeader) and a tab, header lines excluded.
func goldenKeys(text string) []string {
	var out []string
	sec := ""
	for _, l := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		switch {
		case strings.HasPrefix(l, "[") && strings.HasSuffix(l, "]"), l == reachesHeader:
			sec = l
		case strings.HasPrefix(l, "# "):
		default:
			out = append(out, sec+"\t"+l)
		}
	}
	return out
}

// diffGolden compares got (from the tree) with want (the golden named name)
// and returns one message per differing line; a difference in order, blank
// lines or the header alone gives one message too.
func diffGolden(name, got, want string) []string {
	if got == want {
		return nil
	}
	in := func(ls []string) map[string]bool {
		m := map[string]bool{}
		for _, l := range ls {
			m[l] = true
		}
		return m
	}
	g, w := goldenKeys(got), goldenKeys(want)
	gs, ws := in(g), in(w)
	at := func(sec string) string { // the message prefix: the golden, then the section if any
		if sec == "" {
			return name + ": "
		}
		return name + ": " + sec + " "
	}
	var msgs []string
	for _, k := range g {
		sec, l, _ := strings.Cut(k, "\t")
		switch {
		case ws[k]:
		case sec == reachesHeader:
			msgs = append(msgs, name+": new reach into an experimental package or type (B4: the reaches list only shrinks): "+l)
		default:
			msgs = append(msgs, at(sec)+"not in the golden (a new or changed declaration: mark it Experimental: or record it with -update): "+l)
		}
	}
	for _, k := range w {
		if sec, l, _ := strings.Cut(k, "\t"); !gs[k] {
			msgs = append(msgs, at(sec)+"golden line with no declaration (removed, renamed, changed or marked Experimental:): "+l)
		}
	}
	if len(msgs) == 0 {
		msgs = append(msgs, name+": golden differs from the tree in order, blank lines or the header only; regenerate it with -update")
	}
	return msgs
}

// checkGolden compares got with the golden file p, or rewrites it when
// write is set, and returns the problems.
func checkGolden(p, got string, write bool) []string {
	if write {
		if err := os.WriteFile(p, []byte(got), 0o644); err != nil {
			return []string{err.Error()}
		}
		return nil
	}
	want, err := os.ReadFile(p)
	if err != nil {
		return []string{fmt.Sprintf("%v (record it with -update)", err)}
	}
	return diffGolden(filepath.Base(p), got, string(want))
}

// checkAPITree checks every package of root's docs table against its golden
// in dir (rewriting it when write is set), and dir's goldens against the
// table, and returns the problems.
func checkAPITree(t testing.TB, root, dir string, write bool) []string {
	md, err := os.ReadFile(filepath.Join(root, compatDoc))
	if err != nil {
		return []string{err.Error()}
	}
	pkgs, exp, err := packageTable(string(md))
	if err != nil {
		return []string{err.Error()}
	}
	stable := map[string]bool{}
	for _, p := range pkgs {
		stable[p] = true
	}
	tr := loadTree(t, root)
	var msgs []string
	for _, pkg := range pkgs {
		p := tr[pkg]
		if p == nil || len(p.Files) == 0 {
			msgs = append(msgs, fmt.Sprintf("%s lists package %s, which has no non-test Go files in the tree", compatDoc, pkg))
			continue
		}
		msgs = append(msgs, checkGolden(filepath.Join(dir, goldenName(pkg)+".txt"), apiSurface(p, stable), write)...)
		for _, name := range exp[pkg] {
			if m := checkExperimental(p, name); m != "" {
				msgs = append(msgs, m)
			}
		}
	}
	have, err := goldenPackages(dir)
	if err != nil {
		return append(msgs, err.Error())
	}
	names := make([]string, len(pkgs))
	for i, p := range pkgs {
		names[i] = goldenName(p)
	}
	if want := sortedCopy(names); !reflect.DeepEqual(have, want) {
		msgs = append(msgs, fmt.Sprintf("goldens in %s are %v, the package table of %s lists %v: one golden per row, no other", dir, have, compatDoc, want))
	}
	return msgs
}

// TestAPISurface checks every stable package against its golden, and the
// golden files against the docs' package table.
func TestAPISurface(t *testing.T) {
	for _, m := range checkAPITree(t, filepath.Join("..", ".."), apiDir, *update) {
		t.Error(m)
	}
}

// embedName is the field name of an embedded field of type e.
func embedName(e ast.Expr) string {
	if st, ok := e.(*ast.StarExpr); ok {
		e = st.X
	}
	if se, ok := e.(*ast.SelectorExpr); ok {
		return se.Sel.Name
	}
	return typeName(e)
}

// sortedCopy returns a sorted copy of s.
func sortedCopy(s []string) []string {
	s = append([]string(nil), s...)
	sort.Strings(s)
	return s
}

// The file formats: the roots and the magic constants, all in package
// formatPkg (header.go, plan.go).
const formatPkg = "host"

var (
	formatRoots  = []string{"Header", "Plan"}                                             // the two files' top-level JSON structs
	formatConsts = []string{"headerPrefix", "HeaderVersion", "PlanFormat", "PlanVersion"} // the header prefix and version, the plan's format and version
	predeclared  = map[string]bool{                                                       // Go's predeclared types, which no package declares
		"any": true, "bool": true, "byte": true, "comparable": true, "complex64": true, "complex128": true,
		"error": true, "float32": true, "float64": true, "int": true, "int8": true, "int16": true, "int32": true,
		"int64": true, "rune": true, "string": true, "uint": true, "uint8": true, "uint16": true, "uint32": true,
		"uint64": true, "uintptr": true,
	}
)

// findType returns the type spec of name in p and its file.
func findType(p *pkgInfo, name string) (*ast.TypeSpec, *ast.File) {
	for _, f := range p.Files {
		for _, d := range f.Decls {
			if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.TYPE {
				for _, sp := range gd.Specs {
					if ts := sp.(*ast.TypeSpec); ts.Name.Name == name {
						return ts, f
					}
				}
			}
		}
	}
	return nil, nil
}

// findConst returns "const name = value" for a constant of p.
func findConst(p *pkgInfo, name string) (string, bool) {
	for _, f := range p.Files {
		for _, d := range f.Decls {
			if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.CONST {
				for _, sp := range gd.Specs {
					vs := sp.(*ast.ValueSpec)
					for i, n := range vs.Names {
						if n.Name == name && i < len(vs.Values) {
							return "const " + name + " = " + src(p.Fset, vs.Values[i]), true
						}
					}
				}
			}
		}
	}
	return "", false
}

// hasType reports whether p declares type name.
func hasType(p *pkgInfo, name string) bool {
	ts, _ := findType(p, name)
	return ts != nil
}

// hasMethod reports whether type name of p has method m: declared on it in
// p, or promoted from an embedded struct of p at any depth, embedded by value
// or through a pointer. A named field's type promotes nothing, and an
// embedded type of another package is not walked (p does not hold its
// declaration). As before, the receiver's pointerness is not compared.
func hasMethod(p *pkgInfo, name, m string) bool {
	return typeHasMethod(p, name, m, map[string]bool{})
}

// typeHasMethod is hasMethod over the types already visited: an embedding
// cycle (through a pointer) visits each type once.
func typeHasMethod(p *pkgInfo, name, m string, seen map[string]bool) bool {
	if seen[name] {
		return false
	}
	seen[name] = true
	for _, f := range p.Files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == m && recvName(fd) == name {
				return true
			}
		}
	}
	ts, _ := findType(p, name)
	if ts == nil {
		return false
	}
	st, ok := ts.Type.(*ast.StructType)
	if !ok {
		return false
	}
	for _, fl := range st.Fields.List {
		if len(fl.Names) > 0 { // a named field: its type's methods are not promoted
			continue
		}
		e := fl.Type
		if se, ok := e.(*ast.StarExpr); ok { // *T embeds T
			e = se.X
		}
		if id, ok := e.(*ast.Ident); ok && typeHasMethod(p, id.Name, m, seen) {
			return true
		}
	}
	return false
}

// formatRef is a type the format walk visits: its package directory and name.
type formatRef struct {
	dir  string // tree directory of the type's package
	name string // the type's name
}

// stableFormats is the formats golden text: the constants, then one line per
// JSON field of each root and of every module type it reaches, breadth first
// from the roots in field order. A type with a jsonHooks method of its own or
// promoted from an embedded struct says so; for PlanGen-style types (a JSON
// hook and a wire struct named <type>JSON, first letter lower) the wire
// struct is walked too.
func stableFormats(tr tree, dir string, roots, consts []string) (string, error) {
	p := tr[dir]
	if p == nil {
		return "", fmt.Errorf("no package %s", dir)
	}
	var b strings.Builder
	b.WriteString(formatsHeader + "\n")
	for _, c := range consts {
		l, ok := findConst(p, c)
		if !ok {
			return "", fmt.Errorf("%s declares no constant %s", dir, c)
		}
		b.WriteString(l + "\n")
	}
	var queue []formatRef
	seen := map[formatRef]bool{}
	push := func(r formatRef) {
		if !seen[r] {
			seen[r] = true
			queue = append(queue, r)
		}
	}
	for _, r := range roots {
		push(formatRef{dir, r})
	}
	for len(queue) > 0 {
		r := queue[0]
		queue = queue[1:]
		if err := formatType(tr, r, dir, &b, push); err != nil {
			return "", err
		}
	}
	return b.String(), nil
}

// jsonHooks are the methods that replace encoding/json's default encoding or
// decoding of a type (v1 and v2), with the formats golden note of each, in
// golden order. wire marks a hook whose type may have a <type>JSON wire struct.
var jsonHooks = []struct {
	method, note string
	wire         bool
}{
	{"MarshalJSON", "custom MarshalJSON", true},
	{"UnmarshalJSON", "custom UnmarshalJSON", true},
	{"MarshalJSONTo", "custom MarshalJSONTo", true},
	{"UnmarshalJSONFrom", "custom UnmarshalJSONFrom", true},
	{"MarshalText", "MarshalText (a JSON string)", false},
	{"AppendText", "AppendText (a JSON string)", false},
	{"UnmarshalText", "UnmarshalText (from a JSON string)", false},
}

// formatType writes r's lines and pushes the module types its fields name.
func formatType(tr tree, r formatRef, home string, b *strings.Builder, push func(formatRef)) (err error) {
	p := tr[r.dir]
	if p == nil {
		return fmt.Errorf("no package %s for type %s", r.dir, r.name)
	}
	ts, f := findType(p, r.name)
	if ts == nil {
		return fmt.Errorf("%s declares no type %s", r.dir, r.name)
	}
	q := r.name
	if r.dir != home {
		q = path.Base(r.dir) + "." + r.name
	}
	im := imports(f)
	var unknown []string // local type names that are neither declared nor predeclared
	refs := func(e ast.Expr) {
		typeRefs(e, func(pkg, name string) {
			switch d := im[pkg]; {
			case pkg == "" && hasType(p, name):
				push(formatRef{r.dir, name})
			case pkg == "" && !predeclared[name]:
				unknown = append(unknown, name)
			case pkg != "" && d != "":
				push(formatRef{d, name})
			}
		})
	}
	defer func() {
		if len(unknown) > 0 && err == nil {
			err = fmt.Errorf("%s.%s names types %s declares nowhere: %v", r.dir, r.name, r.dir, unknown)
		}
	}()
	custom := false
	for _, h := range jsonHooks {
		if hasMethod(p, r.name, h.method) {
			fmt.Fprintf(b, "%s: %s\n", q, h.note)
			custom = custom || h.wire
		}
	}
	if w := strings.ToLower(r.name[:1]) + r.name[1:] + "JSON"; custom && hasType(p, w) {
		fmt.Fprintf(b, "%s: wire form %s\n", q, w)
		push(formatRef{r.dir, w})
	}
	st, ok := ts.Type.(*ast.StructType)
	if !ok {
		fmt.Fprintf(b, "%s: type %s\n", q, src(p.Fset, ts.Type))
		refs(ts.Type)
		return nil
	}
	for _, fl := range st.Fields.List {
		tag := ""
		if fl.Tag != nil {
			s, _ := strconv.Unquote(fl.Tag.Value)
			tag = reflect.StructTag(s).Get("json")
		}
		key, opts, _ := strings.Cut(tag, ",")
		omit := "" // every tag option in tag order, each after a space
		for _, o := range strings.Split(opts, ",") {
			if o != "" {
				omit += " " + o
			}
		}
		typ := src(p.Fset, fl.Type)
		if len(fl.Names) == 0 {
			fmt.Fprintf(b, "%s.(embedded %s) json=%q%s\n", q, typ, key, omit)
		}
		for _, n := range fl.Names {
			if !n.IsExported() {
				continue
			}
			k := key
			if k == "" {
				k = n.Name
			}
			fmt.Fprintf(b, "%s.%s json=%q type=%s%s\n", q, n.Name, k, typ, omit)
		}
		if key != "-" {
			refs(fl.Type)
		}
	}
	return nil
}

// TestStableFormats checks the trace header and the fault plan against
// formats.txt.
func TestStableFormats(t *testing.T) {
	got, err := stableFormats(loadTree(t, filepath.Join("..", "..")), formatPkg, formatRoots, formatConsts)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range checkGolden(filepath.Join(apiDir, formatsGolden), got, *update) {
		t.Error(m)
	}
}

// headerReaders are the only non-test files allowed to spell the trace
// header magic: the host's reader and writer, and the viewer's reader, which
// keeps no dependency on host (B4). A third reader would skip the version
// check (host.CheckTraceVersion), so it must reach the header through host.
var headerReaders = map[string]bool{"host/header.go": true, "viewer/viewer.go": true}

// headerMagic is the part of the trace header prefix that a reader spells.
const headerMagic = "-trace-header"

// magicFiles lists the non-test files of tr with a string literal holding
// headerMagic, sorted.
func magicFiles(tr tree) []string {
	var out []string
	for _, dir := range tr.dirs() {
		p := tr[dir]
		for _, f := range p.Files {
			found := false
			ast.Inspect(f, func(n ast.Node) bool {
				if l, ok := n.(*ast.BasicLit); ok && l.Kind == token.STRING && strings.Contains(l.Value, headerMagic) {
					found = true
				}
				return !found
			})
			if found {
				out = append(out, p.names[f])
			}
		}
	}
	sort.Strings(out)
	return out
}

// TestTraceHeaderReaders checks that the trace header magic is spelled in
// headerReaders' files only, and in each of them (so a wrong walk root
// cannot pass).
func TestTraceHeaderReaders(t *testing.T) {
	got := magicFiles(loadTree(t, filepath.Join("..", "..")))
	var want []string
	for f := range headerReaders {
		want = append(want, f)
	}
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("files spelling %q: %v, want %v: read a trace header through host.ReadTraceFile or host.CheckTraceVersion", headerMagic, got, want)
	}
}

// TestTraceHeaderReadersFixtures checks magicFiles on a fixture tree: a
// literal counts, a comment and a test file do not.
func TestTraceHeaderReadersFixtures(t *testing.T) {
	tr := fixtureTree(t, map[string]string{
		"a/a.go":      "package a\n\nconst p = \"# x-trace-header \"\n",
		"b/b.go":      "package b\n\n// # x-trace-header in a comment\nvar s = `raw x-trace-header`\n",
		"c/c.go":      "package c\n\n// x-trace-header\nconst q = \"other\"\n",
		"d/d_test.go": "package d\n\nconst p = \"# x-trace-header \"\n",
	})
	if got, want := magicFiles(tr), []string{"a/a.go", "b/b.go"}; !reflect.DeepEqual(got, want) {
		t.Errorf("magicFiles = %v, want %v", got, want)
	}
}

// TestAPITreeFixtures checks checkAPITree on a fixture tree: a clean tree
// passes, and a stale golden, a missing golden, a listed package with no
// files, a broken docs table and a directory in the golden dir each fail.
func TestAPITreeFixtures(t *testing.T) {
	const pkgSrc = "package p\n\nfunc F() {}\n"
	golden := apiHeader + "\n[all]\nfunc F()\nreaches:\n"
	doc := func(rows string) string {
		return stableSection + "\n\n| Package | Stable | Experimental |\n|---|---|---|\n" + rows + "\n"
	}
	tests := []struct {
		name    string
		files   map[string]string // under the root; the goldens are under g/
		want    string            // prefix of the only message; "" = none
		wantAll int               // with want: the number of messages, 0 = 1
	}{
		{"clean", map[string]string{"p/f.go": pkgSrc, compatDoc: doc("| `p` | x | none |"), "g/p.txt": golden}, "", 0},
		{"stale golden", map[string]string{"p/f.go": pkgSrc, compatDoc: doc("| `p` | x | none |"), "g/p.txt": golden, "g/q.txt": golden}, "goldens in ", 0},
		{"formats golden is not a package golden", map[string]string{"p/f.go": pkgSrc, compatDoc: doc("| `p` | x | none |"), "g/p.txt": golden, "g/" + formatsGolden: "x"}, "", 0},
		{"missing golden", map[string]string{"p/f.go": pkgSrc, compatDoc: doc("| `p` | x | none |"), "g/" + formatsGolden: "x"}, "open ", 2},
		{"listed package with no files", map[string]string{"p/f.go": pkgSrc, compatDoc: doc("| `p` | x | none |\n| `q` | x | none |"), "g/p.txt": golden, "g/q.txt": golden}, compatDoc + " lists package q", 0},
		{"listed package with only tests", map[string]string{"p/f.go": pkgSrc, "q/q_test.go": "package q\n", compatDoc: doc("| `p` | x | none |\n| `q` | x | none |"), "g/p.txt": golden, "g/q.txt": golden}, compatDoc + " lists package q", 0},
		{"changed declaration", map[string]string{"p/f.go": "package p\n\nfunc F(int) {}\n", compatDoc: doc("| `p` | x | none |"), "g/p.txt": golden}, "p.txt: [all] not in the golden", 2},
		{"no package table", map[string]string{"p/f.go": pkgSrc, compatDoc: stableSection + "\n", "g/p.txt": golden}, compatDoc + ": no rows", 0},
		{"a directory in the golden dir", map[string]string{"p/f.go": pkgSrc, compatDoc: doc("| `p` | x | none |"), "g/p.txt": golden, "g/d.txt/x": ""}, "", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			for name, s := range tt.files {
				p := filepath.Join(root, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			msgs := checkAPITree(t, root, filepath.Join(root, "g"), false)
			want := tt.want
			if tt.name == "a directory in the golden dir" {
				want = filepath.Join(root, "g") + "/d.txt: not a regular file"
			}
			n := tt.wantAll
			if n == 0 && want != "" {
				n = 1
			}
			if len(msgs) != n || (n > 0 && !strings.HasPrefix(msgs[0], want)) {
				t.Fatalf("messages = %q, want %d with the first starting %q", msgs, n, want)
			}
		})
	}
}

// fixtureTree writes files (directory/name to source) under a temp root and
// parses it.
func fixtureTree(t *testing.T, files map[string]string) tree {
	t.Helper()
	root := t.TempDir()
	for name, s := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return loadTree(t, root)
}

// apiFixture is the stable package of the fixtures: every declaration shape
// the surface prints or skips.
const apiFixture = `package p

import (
	"time"

	"go.escoza.com/mangosim/host"
)

// T is stable.
type T struct {
	A int // a
	b int
	// C is experimental.
	//
	// Experimental: x.
	C string
	*host.Result
}

// M is a method.
func (t *T) M(d time.Duration) error { return nil }

func (t *T) m() {}

// E is experimental.
//
// Experimental: x.
type E struct{ X int }

func (E) N() {}

// F is stable.
func F(s string) int { return 0 }

type I interface {
	Helper()
	Name() string
}

type S int

const (
	S0 S = iota
	S1
)

const K = "k"

var V int

type u struct{ Z int }

func (u) Z2() {}
`

// apiFixtureGolden is apiSurface of apiFixture.
const apiFixtureGolden = apiHeader + `
[all]
const K = "k"
const S0 S = iota (iota 0)
const S1 S = iota (iota 1)
embed T *host.Result
field T.A int
func (*T) M(d time.Duration) error
func F(s string) int
method I.Helper()
method I.Name() string
type I interface
type S int
type T struct
var V int
reaches:
T.Result -> host.Result
`

// TestAPISurfaceFixtures pins apiSurface on apiFixture, then plants one edit
// per mutant class of release item X4 and checks the
// messages diffGolden gives against the fixture's golden, in order.
func TestAPISurfaceFixtures(t *testing.T) {
	surf := func(t *testing.T, s string) string {
		return apiSurface(fixtureTree(t, map[string]string{"p/f.go": s})["p"], map[string]bool{"p": true})
	}
	if got := surf(t, apiFixture); got != apiFixtureGolden {
		t.Fatalf("apiSurface(apiFixture) =\n%s\nwant\n%s", got, apiFixtureGolden)
	}
	const (
		newL  = "p.txt: [all] not in the golden"
		gone  = "p.txt: [all] golden line with no declaration"
		reach = "p.txt: new reach into an experimental package or type (B4"
	)
	tests := []struct {
		name     string
		old, new string   // the edit planted in apiFixture
		want     []string // message prefixes, in order; nil = no message
	}{
		{"new exported func without Experimental:", "var V int\n", "var V int\n\nfunc G() {}\n", []string{newL + " (a new or changed declaration: mark it Experimental: or record it with -update): func G()"}},
		{"new exported field", "\tA int // a\n", "\tA int // a\n\tD int\n", []string{newL}},
		{"new method on a stable type", "func (t *T) m() {}", "func (t *T) m() {}\n\nfunc (T) N2() {}", []string{newL}},
		{"new interface method", "\tHelper()\n", "\tHelper()\n\tLogf(string)\n", []string{newL}},
		{"new exported type", "type S int\n", "type S int\n\ntype S2 int\n", []string{newL}},
		{"new exported constant", "const K = \"k\"", "const K, K2 = \"k\", 2", []string{newL}},
		{"removed func", "// F is stable.\nfunc F(s string) int { return 0 }\n", "", []string{gone + " (removed, renamed, changed or marked Experimental:): func F(s string) int"}},
		{"removed field", "\tA int // a\n", "", []string{gone}},
		{"renamed func", "func F(s string) int", "func F2(s string) int", []string{newL, gone}},
		{"changed signature", "func F(s string) int", "func F(s string) int64", []string{newL, gone}},
		{"changed parameter type", "M(d time.Duration)", "M(d int64)", []string{newL, gone}},
		{"changed field type", "\tA int // a\n", "\tA int64 // a\n", []string{newL, gone}},
		{"changed constant value", "const K = \"k\"", "const K = \"k2\"", []string{newL, gone}},
		{"changed iota base", "S0 S = iota\n", "S0 S = iota + 1\n", []string{newL, newL, gone, gone}},
		{"reordered iota constants", "\tS0 S = iota\n\tS1\n", "\tS1 S = iota\n\tS0\n", []string{newL, newL, gone, gone}},
		{"changed underlying type", "type S int\n", "type S uint\n", []string{newL, gone}},
		{"Experimental: added to a listed func", "// F is stable.\n", "// F is stable.\n//\n// Experimental: now.\n", []string{gone}},
		{"Experimental: added to a listed field", "\tA int // a\n", "\t// Experimental: now.\n\tA int // a\n", []string{gone}},
		{"Experimental: added to a listed method", "// M is a method.\n", "// M is a method.\n//\n// Experimental: now.\n", []string{gone}},
		{"Experimental: added to a listed interface method", "\tName() string\n", "\t// Experimental: now.\n\tName() string\n", []string{gone}},
		{"Experimental: added to a listed embed drops its reach", "\t*host.Result\n", "\t// Experimental: now.\n\t*host.Result\n", []string{gone, "p.txt: reaches: golden line with no declaration"}},
		{"Experimental: in a field's line comment is not a marker", "\tA int // a\n", "\tA int // Experimental: no.\n", nil},
		{"Experimental: added to a listed type drops its fields and methods", "// T is stable.\n", "// T is stable.\n//\n// Experimental: now.\n", []string{gone, gone, gone, gone, "p.txt: reaches: golden line with no declaration"}},
		{"Experimental: inside a paragraph is not a marker", "// F is stable.\n", "// F is stable. Experimental: no.\n", nil},
		{"new reach into a module package", "\tA int // a\n", "\tA int // a\n\tCfg *host.Config\n", []string{newL, reach + ": the reaches list only shrinks): T.Cfg -> host.Config"}},
		{"new reach into an experimental type of the package", "var V int\n", "var V int\n\nfunc H() E { return E{} }\n", []string{newL, reach + ": the reaches list only shrinks): H -> E (experimental)"}},
		{"moved under a build constraint", "package p\n", "//go:build wasip1\n\npackage p\n", []string{"p.txt: [wasip1] not in the golden"}},
		{"new unexported func is not API", "var V int\n", "var V int\n\nfunc g() {}\n", nil},
		{"new method on an experimental type is not API", "func (E) N() {}", "func (E) N() {}\nfunc (E) N3() {}", nil},
		{"new method on an unexported type is not API", "func (u) Z2() {}", "func (u) Z2() {}\nfunc (u) Z3() {}", nil},
		{"changed experimental field is not API", "\tC string\n", "\tC int\n", nil},
		{"renamed parameter changes the line too (names are printed)", "M(d time.Duration)", "M(x time.Duration)", []string{newL, gone}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if strings.Count(apiFixture, tt.old) != 1 {
				t.Fatalf("edit %q is not unique in the fixture", tt.old)
			}
			msgs := diffGolden("p.txt", surf(t, strings.Replace(apiFixture, tt.old, tt.new, 1)), apiFixtureGolden)
			if tt.name == "moved under a build constraint" && len(msgs) > 1 {
				msgs = msgs[:1] // every line moves; the first message names the new group
			}
			if len(msgs) != len(tt.want) {
				t.Fatalf("messages = %q, want %d", msgs, len(tt.want))
			}
			for i, w := range tt.want {
				if !strings.HasPrefix(msgs[i], w) {
					t.Errorf("msgs[%d] = %q, want prefix %q", i, msgs[i], w)
				}
			}
		})
	}
}

// reachPrelude starts every TestAPISurfaceReachShapes file: host is a module
// package outside the stable set, stab a stable one, time outside the module.
const reachPrelude = `package p

import (
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/stab"
)

type g[T any] struct{}

type g2[T, U any] struct{}

// E is experimental.
//
// Experimental: x.
type E struct{}

`

// TestAPISurfaceReachShapes has one row per type-expression shape typeRefs
// walks, each with a host leaf that must give its reach line, and the shapes
// that must give none (a stable package, a package outside the module, an
// unexported declaration).
func TestAPISurfaceReachShapes(t *testing.T) {
	tests := []struct {
		name, decl string
		want       []string // the reaches lines, sorted; nil = none
	}{
		{"map key", "type A map[host.X]int", []string{"A -> host.X"}},
		{"map value", "type A map[int]host.X", []string{"A -> host.X"}},
		{"chan", "type A chan host.X", []string{"A -> host.X"}},
		{"receive chan", "type A <-chan host.X", []string{"A -> host.X"}},
		{"variadic", "func A(...host.X) {}", []string{"A -> host.X"}},
		{"func param", "func A(x host.X) {}", []string{"A -> host.X"}},
		{"first of two params", "func A(x host.X, n int) {}", []string{"A -> host.X"}},
		{"func result", "func A() (int, host.X) { return 0, nil }", []string{"A -> host.X"}},
		{"func type param", "type A func(host.X)", []string{"A -> host.X"}},
		{"func type result", "type A func() host.X", []string{"A -> host.X"}},
		{"generic index", "type A g[host.X]", []string{"A -> host.X"}},
		{"generic index list", "type A g2[int, host.X]", []string{"A -> host.X"}},
		{"generic index list, first", "type A g2[host.X, int]", []string{"A -> host.X"}},
		{"generic type of the package", "type A host.G[int]", []string{"A -> host.G"}},
		{"generic list type of the package", "type A host.G[int, string]", []string{"A -> host.G"}},
		{"pointer", "type A *host.X", []string{"A -> host.X"}},
		{"slice", "type A []host.X", []string{"A -> host.X"}},
		{"array", "type A [2]host.X", []string{"A -> host.X"}},
		{"paren", "type A (host.X)", []string{"A -> host.X"}},
		{"struct field", "type A struct{ F host.X }", []string{"A.F -> host.X"}},
		{"struct field, map of pointers", "type A struct{ F map[string]*host.X }", []string{"A.F -> host.X"}},
		{"struct field, inline struct", "type A struct{ F struct{ G host.X } }", []string{"A.F -> host.X"}},
		{"struct field, inline interface", "type A struct{ F interface{ M(host.X) } }", []string{"A.F -> host.X"}},
		{"interface method param", "type A interface{ M(host.X) }", []string{"A.M -> host.X"}},
		{"interface method result", "type A interface{ M() host.X }", []string{"A.M -> host.X"}},
		{"embedded field", "type A struct{ host.X }", []string{"A.X -> host.X"}},
		{"embedded pointer", "type A struct{ *host.X }", []string{"A.X -> host.X"}},
		{"embedded interface", "type A interface{ host.X }", []string{"A.X -> host.X"}},
		{"union in an interface", "type A interface{ int | host.X }", []string{"A.? -> host.X"}},
		{"constraint of a struct type", "type A[T host.X] struct{}", []string{"A -> host.X"}},
		{"constraint of a non-struct type", "type A[T host.X] []T", []string{"A -> host.X"}},
		{"constraint of an interface type", "type A[T host.X] interface{ M(T) }", []string{"A -> host.X"}},
		{"constraint of a func", "func A[T host.X]() {}", []string{"A -> host.X"}},
		{"constraint union, right", "type A[T int | host.X] []T", []string{"A -> host.X"}},
		{"constraint union, left", "type A[T host.X | int] []T", []string{"A -> host.X"}},
		{"approximate constraint", "type A[T ~host.X] []T", []string{"A -> host.X"}},
		{"second type parameter", "type A[T any, U host.X] []T", []string{"A -> host.X"}},
		{"var type", "var A map[string]host.X", []string{"A -> host.X"}},
		{"const type", "const A host.X = 1", []string{"A -> host.X"}},
		{"method param", "type A struct{}\n\nfunc (A) M(host.X) {}", []string{"A.M -> host.X"}},
		{"experimental type in a map value", "type A map[string]E", []string{"A -> E (experimental)"}},
		{"experimental type in a constraint", "type A[T E] []T", []string{"A -> E (experimental)"}},
		{"two shapes in one declaration", "type A map[host.X]host.Y", []string{"A -> host.X", "A -> host.Y"}},
		{"stable package", "type A map[string]stab.X", nil},
		{"stable package in a constraint", "type A[T stab.X] []T", nil},
		{"stable package as a field", "type A struct{ F stab.X }", nil},
		{"package outside the module", "type A map[string]time.Duration", nil},
		{"unexported declaration", "type a map[string]host.X", nil},
		{"parameter named like a package", "func A(host int) {}", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := fixtureTree(t, map[string]string{"p/f.go": reachPrelude + tt.decl + "\n"})["p"]
			got := apiSurface(p, map[string]bool{"p": true, "stab": true})
			_, rs, ok := strings.Cut(got, "\n"+reachesHeader+"\n")
			if !ok {
				t.Fatalf("no %q section in\n%s", reachesHeader, got)
			}
			var lines []string
			if rs != "" {
				lines = strings.Split(strings.TrimSuffix(rs, "\n"), "\n")
			}
			if !reflect.DeepEqual(lines, tt.want) {
				t.Fatalf("reaches = %q, want %q\n%s", lines, tt.want, got)
			}
		})
	}
}

// TestDiffGoldenShapes is the malformed-golden table: every shape a golden
// file can be bent into fails, and an identical golden passes.
func TestDiffGoldenShapes(t *testing.T) {
	g := apiFixtureGolden
	tests := []struct {
		name   string
		golden string
		want   string // prefix of the first message; "" = none
	}{
		{"identical", g, ""},
		{"CRLF line ends", strings.ReplaceAll(g, "\n", "\r\n"), "p.txt: [all] not in the golden"},
		{"trailing space on a line", strings.Replace(g, "type S int\n", "type S int \n", 1), "p.txt: [all] not in the golden"},
		{"trailing # comment on a line", strings.Replace(g, "type S int\n", "type S int # why\n", 1), "p.txt: [all] not in the golden"},
		{"empty line", strings.Replace(g, "type S int\n", "type S int\n\n", 1), "p.txt: [all] golden line with no declaration (removed, renamed, changed or marked Experimental:): "},
		{"prefix of a line", strings.Replace(g, "type S int\n", "type S in\n", 1), "p.txt: [all] not in the golden"},
		{"extension of a line", strings.Replace(g, "type S int\n", "type S int8\n", 1), "p.txt: [all] not in the golden"},
		{"two lines on one", strings.Replace(g, "type S int\ntype T struct\n", "type S int type T struct\n", 1), "p.txt: [all] not in the golden"},
		{"reordered lines", strings.Replace(g, "type S int\ntype T struct\n", "type T struct\ntype S int\n", 1), "p.txt: golden differs from the tree in order"},
		{"line in the wrong group", strings.Replace(g, "var V int\n", "[wasip1]\nvar V int\n", 1), "p.txt: [all] not in the golden"},
		{"reach listed as a declaration", strings.Replace(g, "reaches:\n", "", 1), "p.txt: new reach"},
		{"header changed", strings.Replace(g, "# Stable", "# stable", 1), "p.txt: golden differs from the tree in order"},
		{"empty golden", "", "p.txt: [all] not in the golden"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msgs := diffGolden("p.txt", g, tt.golden)
			switch {
			case tt.want == "" && len(msgs) != 0:
				t.Fatalf("messages = %q, want none", msgs)
			case tt.want != "" && (len(msgs) == 0 || !strings.HasPrefix(msgs[0], tt.want)):
				t.Fatalf("messages = %q, want first with prefix %q", msgs, tt.want)
			}
		})
	}
}

// TestStablePackagesShapes is the malformed-input table of the docs' package
// table parser, and of the golden directory listing.
func TestStablePackagesShapes(t *testing.T) {
	doc := func(rows ...string) string {
		return "# Page\n\n## Other\n\n| Package | x |\n|---|---|\n| `other` | x |\n\n" + stableSection + "\n\nText.\n\n### Go packages\n\n| Package | Stable | Experimental |\n|---|---|---|\n" +
			strings.Join(rows, "\n") + "\n\nAfter.\n\n## Next\n\n| `late` | x |\n"
	}
	tests := []struct {
		name string
		md   string
		want []string // nil = an error
	}{
		{"three rows in order", doc("| `sim` | a | b |", "| `simnet` | a | b |", "| `ev` | a | b |"), []string{"sim", "simnet", "ev"}},
		{"one row", doc("| `sim` | a | b |"), []string{"sim"}},
		{"no rows", doc(), nil},
		{"no Experimental column", strings.Replace(doc("| `sim` | a | b |"), "| Stable | Experimental |", "| Stable | Notes |", 1), nil},
		{"renamed Experimental column", strings.Replace(doc("| `sim` | a | b |"), "| Stable | Experimental |", "| Stable | Experimental names |", 1), nil},
		{"no section", strings.Replace(doc("| `sim` | a | b |"), stableSection, "## Elsewhere", 1), nil},
		{"section heading with a trailing space", strings.Replace(doc("| `sim` | a | b |"), stableSection, stableSection+" ", 1), nil},
		{"CRLF row", doc("| `sim` | a |\r"), nil},
		{"trailing space inside the backticks", doc("| `sim ` | a | b |"), nil},
		{"trailing # comment", doc("| `sim` # x | a | b |"), nil},
		{"two words", doc("| `sim` `simnet` | a | b |"), nil},
		{"no backticks", doc("| sim | a | b |"), nil},
		{"empty cell", doc("| | a | b |"), nil},
		{"nested path", doc("| `sim/x` | a | b |"), []string{"sim/x"}},
		{"nested path with a trailing slash", doc("| `sim/` | a | b |"), nil},
		{"nested path with an empty segment", doc("| `sim//x` | a | b |"), nil},
		{"absolute path", doc("| `/sim` | a | b |"), nil},
		{"capital letter in a nested segment", doc("| `sim/X` | a | b |"), nil},
		{"capital letter", doc("| `Sim` | a | b |"), nil},
		{"duplicate row", doc("| `sim` | a | b |", "| `sim` | b | c |"), nil},
		{"prefix of a package parses; the golden set check rejects it", doc("| `si` | a | b |"), []string{"si"}},
		{"padded cell is trimmed", doc("|  `sim`   | a | b |"), []string{"sim"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := stablePackages(tt.md)
			if tt.want == nil {
				if err == nil {
					t.Fatalf("stablePackages = %q, want an error", got)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("stablePackages = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
	dirs := []struct {
		name  string
		files []string // created under the golden dir; a name ending in "/" is a directory, in "@" a symlink to a regular file
		want  []string // nil = an error
	}{
		{"goldens and formats", []string{"sim.txt", "ev.txt", formatsGolden}, []string{"ev", "sim"}},
		{"only formats", []string{formatsGolden}, []string{}},
		{"a directory", []string{"sim.txt", "x.txt/"}, nil},
		{"a symlink to a file", []string{"sim.txt", "x.txt@"}, nil},
		{"not a .txt", []string{"sim.txt", "sim.txt.orig"}, nil},
	}
	for _, tt := range dirs {
		t.Run("dir "+tt.name, func(t *testing.T) {
			d := t.TempDir()
			for _, f := range tt.files {
				var err error
				switch {
				case strings.HasSuffix(f, "/"):
					err = os.Mkdir(filepath.Join(d, f), 0o755)
				case strings.HasSuffix(f, "@"):
					err = os.Symlink(filepath.Join(d, "sim.txt"), filepath.Join(d, strings.TrimSuffix(f, "@")))
				default:
					err = os.WriteFile(filepath.Join(d, f), nil, 0o644)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			got, err := goldenPackages(d)
			if tt.want == nil {
				if err == nil {
					t.Fatalf("goldenPackages = %q, want an error", got)
				}
				return
			}
			if err != nil || len(got) != len(tt.want) || (len(got) > 0 && !reflect.DeepEqual(got, tt.want)) {
				t.Fatalf("goldenPackages = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

// formatFixture is a host-like package: two roots, a reached struct, a
// self-marshalling type with a wire struct, a text type in another module
// package, a json:"-" field whose type nothing else reaches (never walked), an
// embedded struct, and the three constants.
var formatFixture = map[string]string{
	"h/h.go": `package h

import "go.escoza.com/mangosim/d"

const headerPrefix = "# hdr "

const (
	PlanFormat  = "plan"
	PlanVersion = 1
)

type Header struct {
	Seed uint64 ` + "`json:\"seed\"`" + `
	Note string ` + "`json:\"note,omitempty\"`" + `
	Fork *Fork  ` + "`json:\"fork,omitempty\"`" + `
	Skip Hidden ` + "`json:\"-\"`" + `
	x    int
}

type Hidden struct{ Z int }

type Plan struct {
	Format string ` + "`json:\"format\"`" + `
	Gen    *Gen   ` + "`json:\"generator,omitempty\"`" + `
	Mode   d.Mode ` + "`json:\"mode\"`" + `
	Plain  int
	Base
}

type Base struct {
	B int ` + "`json:\"b\"`" + `
}

type Fork struct {
	At Dur ` + "`json:\"at\"`" + `
}

type Gen struct {
	From Dur ` + "`json:\"-\"`" + `
}

type genJSON struct {
	From Dur ` + "`json:\"from\"`" + `
}

func (g Gen) MarshalJSON() ([]byte, error) { return nil, nil }

type Dur int64

func (x Dur) MarshalJSON() ([]byte, error) { return nil, nil }
`,
	"d/d.go": `package d

type Mode uint8

func (m Mode) MarshalText() ([]byte, error) { return nil, nil }
`,
}

// formatFixtureGolden is stableFormats of formatFixture.
const formatFixtureGolden = formatsHeader + `
const headerPrefix = "# hdr "
const PlanFormat = "plan"
const PlanVersion = 1
Header.Seed json="seed" type=uint64
Header.Note json="note" type=string omitempty
Header.Fork json="fork" type=*Fork omitempty
Header.Skip json="-" type=Hidden
Plan.Format json="format" type=string
Plan.Gen json="generator" type=*Gen omitempty
Plan.Mode json="mode" type=d.Mode
Plan.Plain json="Plain" type=int
Plan.(embedded Base) json=""
Fork.At json="at" type=Dur
Gen: custom MarshalJSON
Gen: wire form genJSON
Gen.From json="-" type=Dur
d.Mode: MarshalText (a JSON string)
d.Mode: type uint8
Base.B json="b" type=int
Dur: custom MarshalJSON
Dur: type int64
genJSON.From json="from" type=Dur
`

// TestStableFormatsFixtures pins stableFormats on formatFixture, then plants
// one edit per format mutant class and checks that the golden no longer
// matches, and that a missing root or constant is an error.
func TestStableFormatsFixtures(t *testing.T) {
	run := func(t *testing.T, files map[string]string) (string, error) {
		return stableFormats(fixtureTree(t, files), "h", []string{"Header", "Plan"}, []string{"headerPrefix", "PlanFormat", "PlanVersion"})
	}
	got, err := run(t, formatFixture)
	if err != nil || got != formatFixtureGolden {
		t.Fatalf("stableFormats(formatFixture) = %v\n%s\nwant\n%s", err, got, formatFixtureGolden)
	}
	// base is formatFixture's Base, which Plan embeds; durJSON is Dur's hook;
	// textM is a text hook on the receiver.
	const (
		base    = "type Base struct {\n\tB int " + "`json:\"b\"`" + "\n}\n"
		durJSON = "func (x Dur) MarshalJSON() ([]byte, error) { return nil, nil }\n"
		textM   = "func (%s) MarshalText() ([]byte, error) { return nil, nil }\n"
	)
	tests := []struct {
		name, file, old, new string
		want                 string // prefix of the first message; "" = no message; "error" = stableFormats fails
		has                  string // with want != "error": a line stableFormats must print, or with a leading "!" must not; "" = none
	}{
		{"renamed JSON key", "h/h.go", `json:"seed"`, `json:"seed2"`, "f.txt: not in the golden", ""},
		{"dropped omitempty", "h/h.go", `json:"note,omitempty"`, `json:"note"`, "f.txt: not in the golden", ""},
		{"added omitempty", "h/h.go", `json:"format"`, `json:"format,omitempty"`, "f.txt: not in the golden", ""},
		{"re-typed key", "h/h.go", "Seed uint64", "Seed int64", "f.txt: not in the golden", ""},
		{"new key", "h/h.go", "\tx    int\n", "\tx    int\n\tY int\n", "f.txt: not in the golden", ""},
		{"removed key", "h/h.go", "\tPlain  int\n", "", "f.txt: golden line with no declaration", ""},
		{"changed PlanVersion", "h/h.go", "PlanVersion = 1", "PlanVersion = 2", "f.txt: not in the golden", ""},
		{"changed format magic", "h/h.go", `PlanFormat  = "plan"`, `PlanFormat  = "plan2"`, "f.txt: not in the golden", ""},
		{"changed header prefix", "h/h.go", `"# hdr "`, `"# hdr2 "`, "f.txt: not in the golden", ""},
		{"renamed key of a reached struct", "h/h.go", `json:"at"`, `json:"at2"`, "f.txt: not in the golden", ""},
		{"renamed key of a wire struct", "h/h.go", `json:"from"`, `json:"from2"`, "f.txt: not in the golden", ""},
		{"dropped custom marshaller", "h/h.go", "func (x Dur) MarshalJSON() ([]byte, error) { return nil, nil }\n", "", "f.txt: golden line with no declaration", ""},
		{"dropped text marshaller in another package", "d/d.go", "func (m Mode) MarshalText() ([]byte, error) { return nil, nil }\n", "", "f.txt: golden line with no declaration", ""},
		{"changed underlying type", "h/h.go", "type Dur int64", "type Dur int32", "f.txt: not in the golden", ""},
		{"added string option", "h/h.go", `json:"seed"`, `json:"seed,string"`, "f.txt: not in the golden", `Header.Seed json="seed" type=uint64 string`},
		{"added string option after omitempty", "h/h.go", `json:"note,omitempty"`, `json:"note,omitempty,string"`, "f.txt: not in the golden", `Header.Note json="note" type=string omitempty string`},
		{"added omitzero", "h/h.go", `json:"format"`, `json:"format,omitzero"`, "f.txt: not in the golden", `Plan.Format json="format" type=string omitzero`},
		{"omitempty replaced by omitzero", "h/h.go", `json:"generator,omitempty"`, `json:"generator,omitzero"`, "f.txt: not in the golden", `Plan.Gen json="generator" type=*Gen omitzero`},
		{"added unknown option", "h/h.go", `json:"at"`, `json:"at,inline"`, "f.txt: not in the golden", `Fork.At json="at" type=Dur inline`},
		{"option on a key-less tag", "h/h.go", `json:"b"`, `json:",omitempty"`, "f.txt: not in the golden", `Base.B json="B" type=int omitempty`},
		{"option on an embedded field", "h/h.go", "\tBase\n", "\tBase `json:\",omitempty\"`\n", "f.txt: not in the golden", `Plan.(embedded Base) json="" omitempty`},
		{"dropped embedded field", "h/h.go", "\tBase\n", "", "f.txt: golden line with no declaration", ""},
		{"added MarshalJSON on a root", "h/h.go", "type Dur int64", "func (p *Plan) MarshalJSON() {}\n\ntype Dur int64", "f.txt: not in the golden", "Plan: custom MarshalJSON"},
		{"added UnmarshalJSON on a root", "h/h.go", "type Dur int64", "func (p *Plan) UnmarshalJSON() {}\n\ntype Dur int64", "f.txt: not in the golden", "Plan: custom UnmarshalJSON"},
		{"added MarshalJSONTo on a root", "h/h.go", "type Dur int64", "func (p *Plan) MarshalJSONTo() {}\n\ntype Dur int64", "f.txt: not in the golden", "Plan: custom MarshalJSONTo"},
		{"added UnmarshalJSONFrom on a root", "h/h.go", "type Dur int64", "func (p *Plan) UnmarshalJSONFrom() {}\n\ntype Dur int64", "f.txt: not in the golden", "Plan: custom UnmarshalJSONFrom"},
		{"added MarshalText on a root", "h/h.go", "type Dur int64", "func (p *Plan) MarshalText() {}\n\ntype Dur int64", "f.txt: not in the golden", "Plan: MarshalText (a JSON string)"},
		{"added AppendText on a root", "h/h.go", "type Dur int64", "func (p *Plan) AppendText() {}\n\ntype Dur int64", "f.txt: not in the golden", "Plan: AppendText (a JSON string)"},
		{"added UnmarshalText on a root", "h/h.go", "type Dur int64", "func (p *Plan) UnmarshalText() {}\n\ntype Dur int64", "f.txt: not in the golden", "Plan: UnmarshalText (from a JSON string)"},
		{"wire struct of a UnmarshalJSON-only type is walked", "h/h.go", "func (g Gen) MarshalJSON()", "func (g *Gen) UnmarshalJSON()", "f.txt: not in the golden", `genJSON.From json="from" type=Dur`},
		{"wire struct of a MarshalJSONTo-only type is walked", "h/h.go", "func (g Gen) MarshalJSON()", "func (g *Gen) MarshalJSONTo()", "f.txt: not in the golden", `genJSON.From json="from" type=Dur`},
		{"wire struct of a UnmarshalJSONFrom-only type is walked", "h/h.go", "func (g Gen) MarshalJSON()", "func (g *Gen) UnmarshalJSONFrom()", "f.txt: not in the golden", `genJSON.From json="from" type=Dur`},
		{"wire-named struct of a MarshalText-only type is not walked", "h/h.go", "type Dur int64", "func (p *Plan) MarshalText() {}\n\ntype planJSON struct{ Q int }\n\ntype Dur int64", "f.txt: not in the golden", "!Plan: wire form planJSON"},
		{"wire-named struct of a AppendText-only type is not walked", "h/h.go", "type Dur int64", "func (p *Plan) AppendText() {}\n\ntype planJSON struct{ Q int }\n\ntype Dur int64", "f.txt: not in the golden", "!Plan: wire form planJSON"},
		{"wire-named struct of a UnmarshalText-only type is not walked", "h/h.go", "type Dur int64", "func (p *Plan) UnmarshalText() {}\n\ntype planJSON struct{ Q int }\n\ntype Dur int64", "f.txt: not in the golden", "!Plan: wire form planJSON"},
		{"wire struct of a type with a text hook too is walked", "h/h.go", "type Dur int64", "func (g Gen) MarshalText() {}\n\ntype Dur int64", "f.txt: not in the golden", `genJSON.From json="from" type=Dur`},
		{"hook promoted from an embedded struct", "h/h.go", durJSON, durJSON + "\n" + fmt.Sprintf(textM, "b Base"), "f.txt: not in the golden", "Plan: MarshalText (a JSON string)"},
		{"hook promoted from an embedded pointer", "h/h.go", "\tBase\n}\n\n" + base, "\t*Base\n}\n\n" + base + "\n" + fmt.Sprintf(textM, "b *Base"), "f.txt: not in the golden", "Plan: MarshalText (a JSON string)"},
		{"hook promoted through two embedded structs", "h/h.go", base, "type Base struct {\n\tDeep\n\tB int " + "`json:\"b\"`" + "\n}\n\ntype Deep struct{ Q int }\n\n" + fmt.Sprintf(textM, "Deep"), "f.txt: not in the golden", "Plan: MarshalText (a JSON string)"},
		{"hook promoted through an embedded pointer at depth two", "h/h.go", base, "type Base struct {\n\t*Deep\n\tB int " + "`json:\"b\"`" + "\n}\n\ntype Deep struct{ Q int }\n\n" + fmt.Sprintf(textM, "Deep"), "f.txt: not in the golden", "Plan: MarshalText (a JSON string)"},
		{"hook promoted from the second of two embedded structs", "h/h.go", "\tBase\n}\n\n" + base, "\tBase\n\tOther\n}\n\n" + base + "\ntype Other struct{ O int }\n\n" + fmt.Sprintf(textM, "Other"), "f.txt: not in the golden", "Plan: MarshalText (a JSON string)"},
		{"hook promoted from the first of two embedded structs", "h/h.go", "\tBase\n}\n\n" + base, "\tBase\n\tOther\n}\n\n" + base + "\n" + fmt.Sprintf(textM, "b Base") + "\ntype Other struct{ O int }\n", "f.txt: not in the golden", "Plan: MarshalText (a JSON string)"},
		{"an embedded predeclared type is skipped", "h/h.go", "\tBase\n}\n\n" + base, "\tint\n\tBase\n}\n\n" + base + "\n" + fmt.Sprintf(textM, "b Base"), "f.txt: not in the golden", "Plan: MarshalText (a JSON string)"},
		{"hook shadowed by a method of the outer type", "h/h.go", durJSON, durJSON + "\nfunc (p *Plan) MarshalJSON() ([]byte, error) { return nil, nil }\n\nfunc (b Base) MarshalJSON() ([]byte, error) { return nil, nil }\n", "f.txt: not in the golden", "Plan: custom MarshalJSON"},
		{"a cycle through an embedded pointer", "h/h.go", base, "type Base struct {\n\t*Base\n\tB int " + "`json:\"b\"`" + "\n}\n\n" + fmt.Sprintf(textM, "b *Base"), "f.txt: not in the golden", "Plan: MarshalText (a JSON string)"},
		{"a cycle through two embedded pointers", "h/h.go", base, "type Base struct {\n\t*Plan\n\tB int " + "`json:\"b\"`" + "\n}\n\n" + fmt.Sprintf(textM, "b Base"), "f.txt: not in the golden", "Plan: MarshalText (a JSON string)"},
		{"an embedded type of another package is not walked", "h/h.go", "\tMode   d.Mode " + "`json:\"mode\"`" + "\n", "\td.Mode\n", "f.txt: not in the golden", "!Plan: MarshalText (a JSON string)"},
		{"wire-named struct of a type with no hook is not walked", "h/h.go", "type Dur int64", "type planJSON struct{ Q int }\n\ntype Dur int64", "", ""},
		{"a named field's hook is not promoted", "h/h.go", "type Hidden struct{ Z int }", "func (h Hidden) MarshalJSON() ([]byte, error) { return nil, nil }\n\ntype Hidden struct{ Z int }", "", "!Header: custom MarshalJSON"},
		{"new unexported field is not format", "h/h.go", "\tx    int\n", "\tx    int\n\ty int\n", "", ""},
		{"missing constant", "h/h.go", "const headerPrefix = \"# hdr \"\n", "", "error", ""},
		{"missing root", "h/h.go", "type Header struct", "type Header2 struct", "error", ""},
		{"missing reached type", "h/h.go", "type Fork struct", "type Fork2 struct", "error", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := map[string]string{}
			for k, v := range formatFixture {
				files[k] = v
			}
			if strings.Count(files[tt.file], tt.old) != 1 {
				t.Fatalf("edit %q is not unique in %s", tt.old, tt.file)
			}
			files[tt.file] = strings.Replace(files[tt.file], tt.old, tt.new, 1)
			got, err := run(t, files)
			if tt.want == "error" {
				if err == nil {
					t.Fatalf("stableFormats = %q, want an error", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if line, absent := strings.CutPrefix(tt.has, "!"); tt.has != "" && strings.Contains("\n"+got, "\n"+line+"\n") == absent {
				t.Fatalf("stableFormats line %q present = %v, want %v:\n%s", line, absent, !absent, got)
			}
			msgs := diffGolden("f.txt", got, formatFixtureGolden)
			switch {
			case tt.want == "" && len(msgs) != 0:
				t.Fatalf("messages = %q, want none", msgs)
			case tt.want != "" && (len(msgs) == 0 || !strings.HasPrefix(msgs[0], tt.want)):
				t.Fatalf("messages = %q, want first with prefix %q", msgs, tt.want)
			}
		})
	}
}
