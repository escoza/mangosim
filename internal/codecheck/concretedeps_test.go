package codecheck

// Concrete cross-package dependency ratchet (Code of Code B1, B4).
//
// B1: a dependency across a component boundary, in a function signature or a
// struct field, is on an interface or a plain data struct, not on a concrete
// type with behaviour. This check lists every such dependency that exists and
// fails on a new one.
//
// An edge is "importer -> pkg.Type": a non-test file in directory importer
// (slash path relative to mangosim/) names the type pkg.Type, where pkg is
// another mangosim directory and Type is a struct type that has at least one
// method declared in pkg. Only these positions count: a top-level function's
// or method's receiver, type parameters, parameters and results, and anything
// inside a top-level type declaration (struct fields, interface method
// signatures, func types, aliases). Bodies do not count: building a
// host.Config inside a function is a call, not a coupling of signatures.
//
// The edges are held in concrete_deps_baseline.txt, one per line, sorted:
//
//	cmd/mangosim -> host.Sim  # why: <reason the concrete type is needed>
//
// Every line needs a non-empty reason after "# why:" (not "TODO"). The test
// fails on an edge missing from the baseline (fix: depend on an interface or a
// plain data struct; or justify the edge with a new line), on a baseline line
// whose edge no longer occurs (delete it, so the baseline only shrinks), and on
// a line without a reason.
//
// Two kinds of target are classified once, not per importer, and their edges
// do not count:
//   - a data record, listed in concrete_deps_records.txt as
//     "pkg.Type  # why: reason". The type must pass shape rule S (shapeS:
//     field types resolved at any depth through the module's named types,
//     aliases and dot imports reach no unexported field and no chan, func,
//     interface, sync or sync/atomic type; other standard-library types
//     and types from outside the module are opaque and pass); a row that
//     fails S, names no edge's target, or names a stable declaration fails,
//     and the edges stay counted.
//   - a stable declaration of docs/compatibility.md: an exported type of a
//     package of its package table with no Experimental: paragraph, the rule
//     of apisurface_test.go. A user's guest holds these types directly.
//
// A baseline line whose target is either kind fails (delete it).
// TestConcreteDepsPublic allows a baseline line with a public package on
// either side only in the closed table publicRows.
//
// To regenerate after a deliberate change (keeps existing reasons; new lines
// get "# why: TODO", which fails until a reason is written; records rows that
// no longer exempt are dropped):
//
//	go test ./internal/codecheck -run TestConcreteDeps -update

import (
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/exporttree"
)

var itoa = strconv.Itoa

const (
	depsBaselineFile = "concrete_deps_baseline.txt" // edges that count, each with a reason
	depsRecordsFile  = "concrete_deps_records.txt"  // data record types, each with a reason; their edges do not count
)

// depEdge is one concrete cross-package dependency.
type depEdge struct {
	Key string // baseline key, "importer -> pkg.Type"
	Pos string // first occurrence, "file.go:line", for messages only
}

// structsWithMethods returns the names of p's struct types that have at least
// one method declared in p.
func structsWithMethods(p *pkgInfo) map[string]bool {
	structs := map[string]bool{}
	for _, f := range p.Files {
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, s := range gd.Specs {
				if ts, ok := s.(*ast.TypeSpec); ok && !ts.Assign.IsValid() {
					if _, ok := ts.Type.(*ast.StructType); ok {
						structs[ts.Name.Name] = true
					}
				}
			}
		}
	}
	out := map[string]bool{}
	for _, f := range p.Files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok {
				if r := recvName(fd); structs[r] {
					out[r] = true
				}
			}
		}
	}
	return out
}

// signatureNodes returns the parts of a top-level declaration whose types
// count as a dependency: the receiver, type parameters, parameters and
// results of a function, or the whole of a type declaration.
func signatureNodes(d ast.Decl) []ast.Node {
	var out []ast.Node
	switch d := d.(type) {
	case *ast.FuncDecl:
		if d.Recv != nil {
			out = append(out, d.Recv)
		}
		out = append(out, d.Type) // TypeParams, Params, Results; not the body
	case *ast.GenDecl:
		for _, s := range d.Specs {
			if ts, ok := s.(*ast.TypeSpec); ok {
				out = append(out, ts)
			}
		}
	}
	return out
}

// concreteDeps returns the sorted edges of the tree.
func concreteDeps(tr tree) []depEdge {
	methods := map[string]map[string]bool{} // target dir to its structs with methods, filled lazily
	first := map[string]string{}            // edge key to its first position
	for _, dir := range tr.dirs() {
		p := tr[dir]
		for _, f := range p.Files {
			local := map[string]string{} // import name in f to target dir
			for _, im := range f.Imports {
				path := strings.Trim(im.Path.Value, `"`)
				td := importDir(path)
				if td == "" || td == dir || tr[td] == nil {
					continue
				}
				name := tr[td].Name
				if name == "" {
					name = path[strings.LastIndex(path, "/")+1:]
				}
				if im.Name != nil {
					name = im.Name.Name // "_" and "." never appear as a selector's X
				}
				local[name] = td
			}
			if len(local) == 0 {
				continue
			}
			for _, d := range f.Decls {
				for _, n := range signatureNodes(d) {
					ast.Inspect(n, func(n ast.Node) bool {
						se, ok := n.(*ast.SelectorExpr)
						if !ok {
							return true
						}
						x, ok := se.X.(*ast.Ident)
						if !ok {
							return true
						}
						td, ok := local[x.Name]
						if !ok {
							return true
						}
						if methods[td] == nil {
							methods[td] = structsWithMethods(tr[td])
						}
						if methods[td][se.Sel.Name] {
							key := dir + " -> " + td + "." + se.Sel.Name
							if _, seen := first[key]; !seen {
								first[key] = p.FileName(f) + ":" + itoa(p.Fset.Position(se.Pos()).Line)
							}
						}
						return false
					})
				}
			}
		}
	}
	out := make([]depEdge, 0, len(first))
	for k, pos := range first {
		out = append(out, depEdge{Key: k, Pos: pos})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// reasonLine is one parsed baseline line of a file whose lines carry
// "# why:" reasons.
type reasonLine struct {
	Key  string // text before "# why:", trimmed
	Why  string // text after "# why:", trimmed; "" if the line has none
	Line int    // 1-based line number in the file, for messages
}

// readReasoned parses a reason-carrying baseline. Blank lines and lines
// starting with # are ignored. A missing file is an empty baseline.
func readReasoned(t testing.TB, path string) []reasonLine {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var out []reasonLine
	for i, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		key, why, _ := strings.Cut(l, "# why:")
		out = append(out, reasonLine{Key: strings.TrimSpace(key), Why: strings.TrimSpace(why), Line: i + 1})
	}
	return out
}

// checkDeps compares the edges with the baseline lines and returns one
// message per problem, in a fixed order.
func checkDeps(found []depEdge, base []reasonLine) []string {
	var msgs []string
	inBase := map[string]bool{}
	for _, b := range base {
		if inBase[b.Key] {
			msgs = append(msgs, "duplicate line "+itoa(b.Line)+" in "+depsBaselineFile+": "+b.Key)
		}
		inBase[b.Key] = true
		if b.Why == "" || b.Why == "TODO" {
			msgs = append(msgs, "line "+itoa(b.Line)+" of "+depsBaselineFile+" needs a reason: \""+b.Key+"  # why: <why the concrete type is needed here>\"")
		}
	}
	inFound := map[string]bool{}
	for _, e := range found {
		inFound[e.Key] = true
		if !inBase[e.Key] {
			msgs = append(msgs, "new concrete cross-package dependency "+e.Key+" (first at "+e.Pos+"). "+
				"Fix: take an interface (or a plain data struct) at this boundary, Code of Code B1. "+
				"Or, if the concrete type is really needed, add the line \""+e.Key+"  # why: <reason>\" to "+depsBaselineFile)
		}
	}
	for _, b := range base {
		if !inFound[b.Key] {
			msgs = append(msgs, "baseline edge no longer occurs; delete line "+itoa(b.Line)+" from "+depsBaselineFile+": "+b.Key)
		}
	}
	return msgs
}

// edgeTarget returns the "pkg.Type" side of an edge key.
func edgeTarget(key string) string {
	_, tgt, _ := strings.Cut(key, " -> ")
	return tgt
}

// splitTarget splits "pkg.Type" at its last dot into the directory and the
// type name; dir is "" without a dot.
func splitTarget(tgt string) (dir, name string) {
	i := strings.LastIndex(tgt, ".")
	if i < 0 {
		return "", tgt
	}
	return tgt[:i], tgt[i+1:]
}

// shapeS returns why the type name of directory dir of tr fails shape rule
// S, or "" if every declaration of it passes. Rule S judges a field's type
// after resolution, at any depth, and fails closed:
//   - A record is a struct type (not an alias, not generic) declared in dir;
//     a name with no struct declaration there fails. Every declaration counts
//     (build-tagged files each declare one).
//   - No struct the walk reaches, the record or one inside it, has an
//     unexported field (named, blank or embedded; an embedded field is named
//     by its type).
//   - A field's type is followed through pointers, slices, arrays, maps,
//     parentheses, struct types, and the named types and aliases of the
//     module: of the same package, or of another package of tr through an
//     import or a dot import. Every declaration of a followed name counts.
//   - A chan, func or interface type fails anywhere on that walk, and so do
//     the predeclared error and any, every type of sync or sync/atomic (a
//     dot import of either counts: an exported name the package does not
//     declare fails in a file with such an import), a generic type or
//     instantiation, a type parameter, a name that resolves to no
//     declaration, and a qualifier that is no import of the file.
//   - Types of the standard library other than sync and sync/atomic, and of
//     packages outside the module, are opaque: accepted without looking
//     inside (time.Time, netip.Addr).
//
// A named type the walk has reached is not followed again, so a recursive
// type ends; every name reached is still judged once.
func shapeS(tr tree, dir, name string) string {
	p := tr[dir]
	if p == nil {
		return "no directory " + dir
	}
	w := &shapeWalk{tr: tr, seen: map[string]bool{dir + "." + name: true}}
	n := 0
	for _, f := range p.Files {
		for _, ts := range typeSpecs(f, name) {
			if ts.Assign.IsValid() {
				continue
			}
			n++
			st, ok := ts.Type.(*ast.StructType)
			if !ok {
				return p.FileName(f) + ": " + name + " is not a struct"
			}
			if ts.TypeParams != nil {
				return p.FileName(f) + ": " + name + " is generic"
			}
			if why := w.structShape(p, f, st); why != "" {
				return p.FileName(f) + ": " + why
			}
		}
	}
	if n == 0 {
		return "no struct declaration of " + name + " in " + p.Dir
	}
	return ""
}

// typeSpecs returns the type declarations of name in f.
func typeSpecs(f *ast.File, name string) []*ast.TypeSpec {
	var out []*ast.TypeSpec
	for _, d := range f.Decls {
		if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.TYPE {
			for _, sp := range gd.Specs {
				if ts := sp.(*ast.TypeSpec); ts.Name.Name == name {
					out = append(out, ts)
				}
			}
		}
	}
	return out
}

// shapeWalk is one walk of rule S from a record.
type shapeWalk struct {
	tr   tree            // the module tree that names resolve in
	seen map[string]bool // "dir.Name" of every named type the walk has reached
}

// basicTypes are the predeclared types that are not interfaces.
var basicTypes = map[string]bool{
	"bool": true, "byte": true, "rune": true, "string": true, "uintptr": true,
	"int": true, "int8": true, "int16": true, "int32": true, "int64": true,
	"uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true,
	"float32": true, "float64": true, "complex64": true, "complex128": true,
}

// structShape is rule S on one struct type of file f of p.
func (w *shapeWalk) structShape(p *pkgInfo, f *ast.File, st *ast.StructType) string {
	for _, fl := range st.Fields.List {
		var names []string
		for _, id := range fl.Names {
			names = append(names, id.Name)
		}
		if len(fl.Names) == 0 {
			names = append(names, embedName(fl.Type))
		}
		for _, nm := range names {
			if !ast.IsExported(nm) {
				return "field " + nm + " is unexported"
			}
		}
		if why := w.expr(p, f, fl.Type); why != "" {
			return "field " + strings.Join(names, ", ") + " has " + why
		}
	}
	return ""
}

// expr returns what in type expression e of file f of p fails rule S, as a
// noun phrase ("a chan type"), or "" if it passes.
func (w *shapeWalk) expr(p *pkgInfo, f *ast.File, e ast.Expr) string {
	switch e := e.(type) {
	case *ast.ParenExpr:
		return w.expr(p, f, e.X)
	case *ast.StarExpr:
		return w.expr(p, f, e.X)
	case *ast.ArrayType:
		return w.expr(p, f, e.Elt)
	case *ast.MapType:
		if why := w.expr(p, f, e.Key); why != "" {
			return why
		}
		return w.expr(p, f, e.Value)
	case *ast.StructType:
		if why := w.structShape(p, f, e); why != "" {
			return "a struct type whose " + why
		}
		return ""
	case *ast.ChanType:
		return "a chan type"
	case *ast.FuncType:
		return "a func type"
	case *ast.InterfaceType:
		return "an interface type"
	case *ast.IndexExpr, *ast.IndexListExpr:
		return "a generic instantiation"
	case *ast.Ident:
		return w.ident(p, f, e.Name)
	case *ast.SelectorExpr:
		return w.selector(f, e)
	}
	return "an unsupported type expression"
}

// ident resolves a name of file f of p: a declaration of p, then the dot
// imports of f, then a predeclared type.
func (w *shapeWalk) ident(p *pkgInfo, f *ast.File, name string) string {
	if why, ok := w.named(p, name); ok {
		return why
	}
	opaque := false
	for _, im := range f.Imports {
		if im.Name == nil || im.Name.Name != "." || !ast.IsExported(name) {
			continue
		}
		path, _ := strconv.Unquote(im.Path.Value)
		d := importDir(path)
		switch {
		case path == "sync" || path == "sync/atomic":
			return "the type " + name + " under a dot import of " + path
		case d == "":
			opaque = true
		case w.tr[d] != nil:
			if why, ok := w.named(w.tr[d], name); ok {
				return why
			}
		}
	}
	switch {
	case opaque || basicTypes[name]:
		return ""
	case name == "error" || name == "any":
		return "the type " + name + ", an interface type"
	}
	return "the type " + name + ", which resolves to no declaration (a type parameter, or a name rule S cannot follow)"
}

// selector resolves pkg.Name of file f through f's imports.
func (w *shapeWalk) selector(f *ast.File, e *ast.SelectorExpr) string {
	x, ok := e.X.(*ast.Ident)
	if !ok {
		return "an unsupported type expression"
	}
	q := x.Name + "." + e.Sel.Name
	for _, im := range f.Imports {
		path, _ := strconv.Unquote(im.Path.Value)
		d := importDir(path)
		local := path[strings.LastIndex(path, "/")+1:]
		if d != "" && w.tr[d] != nil && w.tr[d].Name != "" {
			local = w.tr[d].Name
		}
		if im.Name != nil {
			local = im.Name.Name
		}
		if local != x.Name {
			continue
		}
		switch {
		case path == "sync" || path == "sync/atomic":
			return "the type " + q
		case d == "":
			return "" // the standard library or outside the module: opaque
		case w.tr[d] == nil:
			return "the type " + q + ", whose package " + d + " is not in the tree"
		}
		if why, ok := w.named(w.tr[d], e.Sel.Name); ok {
			return why
		}
		return "the type " + q + ", which " + d + " does not declare"
	}
	// The file compiles, so x names an import whose package name is not its
	// path's last element; module packages of tr and sync have known names.
	for _, im := range f.Imports {
		path, _ := strconv.Unquote(im.Path.Value)
		if d := importDir(path); im.Name == nil && d == "" && path != "sync" && path != "sync/atomic" {
			return "" // opaque, whichever of these it is
		}
	}
	return "the type " + q + ", whose qualifier " + x.Name + " is no import of the file"
}

// named judges every declaration of name in p; ok is false if p declares
// none. A name the walk has reached before passes here: its first visit
// judges it.
func (w *shapeWalk) named(p *pkgInfo, name string) (why string, ok bool) {
	key := p.Dir + "." + name
	type decl struct {
		f  *ast.File
		ts *ast.TypeSpec
	}
	var ds []decl
	for _, f := range p.Files {
		for _, ts := range typeSpecs(f, name) {
			ds = append(ds, decl{f, ts})
		}
	}
	if len(ds) == 0 {
		return "", false
	}
	if w.seen[key] {
		return "", true
	}
	w.seen[key] = true
	for _, d := range ds {
		if d.ts.TypeParams != nil {
			return "the type " + key + ", which is generic", true
		}
		if st, isStruct := d.ts.Type.(*ast.StructType); isStruct {
			if inner := w.structShape(p, d.f, st); inner != "" {
				return "the type " + key + ", whose " + inner, true
			}
		} else if inner := w.expr(p, d.f, d.ts.Type); inner != "" {
			return "the type " + key + ", which is " + inner, true
		}
	}
	return "", true
}

// stableDecls returns "dir.Type" for every exported type of the stable
// packages pkgs that no declaration marks Experimental: (the rule of
// apiSurface, apisurface_test.go). A package missing from the tree adds
// nothing, so its edges stay counted.
func stableDecls(tr tree, pkgs []string) map[string]bool {
	out, exp := map[string]bool{}, map[string]bool{}
	for _, dir := range pkgs {
		p := tr[dir]
		if p == nil {
			continue
		}
		for _, f := range p.Files {
			for _, d := range f.Decls {
				gd, ok := d.(*ast.GenDecl)
				if !ok || gd.Tok != token.TYPE {
					continue
				}
				for _, sp := range gd.Specs {
					ts := sp.(*ast.TypeSpec)
					if !ts.Name.IsExported() {
						continue
					}
					key := dir + "." + ts.Name.Name
					if experimental(gd.Doc, ts.Doc) {
						exp[key] = true
					} else {
						out[key] = true
					}
				}
			}
		}
	}
	for k := range exp {
		delete(out, k)
	}
	return out
}

// depsInput is what classifyDeps judges.
type depsInput struct {
	Found   []depEdge         // every edge of the scan, sorted by key
	Records []reasonLine      // lines of concrete_deps_records.txt
	Base    []reasonLine      // lines of concrete_deps_baseline.txt
	Stable  map[string]bool   // "dir.Type" of each stable declaration of compatDoc; nil = none
	ShapeS  map[string]string // records key to why it fails rule S; absent = passes
}

// loadDepsInput scans the tree at root and reads its compatDoc for the
// stable declarations. A missing or malformed compatDoc is an error: the
// exemption never applies without the table.
func loadDepsInput(t testing.TB, root string, recs, base []reasonLine) (depsInput, error) {
	t.Helper()
	tr := loadTree(t, root)
	md, err := os.ReadFile(filepath.Join(root, compatDoc))
	if err != nil {
		return depsInput{}, err
	}
	pkgs, err := stablePackages(string(md))
	if err != nil {
		return depsInput{}, err
	}
	in := depsInput{Found: concreteDeps(tr), Records: recs, Base: base, Stable: stableDecls(tr, pkgs), ShapeS: map[string]string{}}
	for _, r := range recs {
		dir, name := splitTarget(r.Key)
		if why := shapeS(tr, dir, name); why != "" {
			in.ShapeS[r.Key] = why
		}
	}
	return in, nil
}

// classifyDeps takes out the edges whose target is a record (a passing
// records row) or a stable declaration, and returns the edges that still
// count, the records rows that exempt (first of duplicates), and the
// messages: about the records rows (duplicate, no reason, stable, stale,
// failing S), about baseline rows whose edge is exempt, then checkDeps on the
// rest.
func classifyDeps(in depsInput) (counted []depEdge, kept []reasonLine, msgs []string) {
	named := map[string]bool{}
	for _, e := range in.Found {
		named[edgeTarget(e.Key)] = true
	}
	record, seen := map[string]bool{}, map[string]bool{}
	for _, r := range in.Records {
		dup := seen[r.Key]
		if dup {
			msgs = append(msgs, "duplicate line "+itoa(r.Line)+" in "+depsRecordsFile+": "+r.Key)
		}
		seen[r.Key] = true
		if r.Why == "" || r.Why == "TODO" {
			msgs = append(msgs, "line "+itoa(r.Line)+" of "+depsRecordsFile+" needs a reason: \""+r.Key+"  # why: <why this is a plain data record>\"")
		}
		switch {
		case in.Stable[r.Key]:
			msgs = append(msgs, "line "+itoa(r.Line)+" of "+depsRecordsFile+" names "+r.Key+", a stable declaration of "+compatDoc+", whose edges are exempt: delete the line")
		case !named[r.Key]:
			msgs = append(msgs, "line "+itoa(r.Line)+" of "+depsRecordsFile+" is no longer named by any edge; delete it: "+r.Key)
		case in.ShapeS[r.Key] != "":
			msgs = append(msgs, "line "+itoa(r.Line)+" of "+depsRecordsFile+": "+r.Key+" fails shape rule S ("+in.ShapeS[r.Key]+"). "+
				"A record reaches no unexported field and no chan, func, interface or sync type (Code of Code B1, B4): delete the line and justify its edges in "+depsBaselineFile)
		case !dup:
			record[r.Key] = true
			kept = append(kept, r)
		}
	}
	exempt := map[string]string{} // edge key to why it is not counted
	for _, e := range in.Found {
		switch tgt := edgeTarget(e.Key); {
		case in.Stable[tgt]:
			exempt[e.Key] = "a stable declaration of " + compatDoc
		case record[tgt]:
			exempt[e.Key] = "a record in " + depsRecordsFile
		default:
			counted = append(counted, e)
		}
	}
	var base []reasonLine
	for _, b := range in.Base {
		if why, ok := exempt[b.Key]; ok {
			msgs = append(msgs, "baseline edge "+b.Key+" is not counted (its target is "+why+"): delete line "+itoa(b.Line)+" from "+depsBaselineFile)
			continue
		}
		base = append(base, b)
	}
	return counted, kept, append(msgs, checkDeps(counted, base)...)
}

// publicRows is the closed table of baseline rows with a package of the
// docs' package table on either side (A3): types with behaviour, and types
// that fail rule S, that experimental sim declarations hold, and the edges to
// sim.RaftOptions, which fails rule S through its experimental Prof and Wakes
// fields. A new row with a public side fails TestConcreteDepsPublic, and so
// does an entry here whose row is gone.
var publicRows = map[string]string{
	"adapters/badger/internal/harness -> sim.RaftOptions": "the raft run options, which fail rule S through the experimental Prof and Wakes fields (host.Prof and host.WakeStats hold unexported mutexes)",
	"adapters/paxi -> sim.RaftOptions":                    "the raft run options, which fail rule S through the experimental Prof and Wakes fields (host.Prof and host.WakeStats hold unexported mutexes)",
	"adapters/paxi/cmd/paxisim -> sim.RaftOptions":        "the raft run options, which fail rule S through the experimental Prof and Wakes fields (host.Prof and host.WakeStats hold unexported mutexes)",
	"cmd/mangosim -> sim.RaftOptions":                     "the raft run options, which fail rule S through the experimental Prof and Wakes fields (host.Prof and host.WakeStats hold unexported mutexes)",
	"driver -> sim.RaftOptions":                           "the raft run options, which fail rule S through the experimental Prof and Wakes fields (host.Prof and host.WakeStats hold unexported mutexes)",
	"internal/raftcmd -> sim.RaftOptions":                 "the raft run options, which fail rule S through the experimental Prof and Wakes fields (host.Prof and host.WakeStats hold unexported mutexes)",
	"raftguest/scenario -> sim.RaftOptions":               "the raft run options, which fail rule S through the experimental Prof and Wakes fields (host.Prof and host.WakeStats hold unexported mutexes)",
	"sim -> host.Compiler":                                "compile cache with behaviour in the experimental RaftOptions fields and sim's compiler helper; the host.Compiler interface removes it after the release",
	"sim -> host.Config":                                  "run input record that fails rule S (RunSpec.Args is a func) in sim's harness signatures",
	"sim -> host.GuestProf":                               "guest profiler with behaviour in an experimental RaftOptions field; a profiler interface removes it after the release",
	"sim -> host.Prof":                                    "profile accumulator with an unexported mutex (fails rule S) in the experimental RaftOptions.Prof field",
	"sim -> host.WakeStats":                               "wake-counter accumulator with an unexported mutex (fails rule S) in the experimental RaftOptions.Wakes field",
	"targets/memberlist -> sim.RaftOptions":               "the raft run options, which fail rule S through the experimental Prof and Wakes fields (host.Prof and host.WakeStats hold unexported mutexes)",
	"targets/nsq -> sim.RaftOptions":                      "the raft run options, which fail rule S through the experimental Prof and Wakes fields (host.Prof and host.WakeStats hold unexported mutexes)",
	"targets/pebble -> sim.RaftOptions":                   "the raft run options, which fail rule S through the experimental Prof and Wakes fields (host.Prof and host.WakeStats hold unexported mutexes)",
	"targets/raft -> sim.RaftOptions":                     "the raft run options, which fail rule S through the experimental Prof and Wakes fields (host.Prof and host.WakeStats hold unexported mutexes)",
}

// checkPublic returns one message per baseline row with a public directory
// (exact match) on either side that allowed does not hold, per row that is
// not an edge key, and per allowed entry with no row.
func checkPublic(base []reasonLine, public map[string]bool, allowed map[string]string) []string {
	var msgs []string
	have := map[string]bool{}
	for _, b := range base {
		have[b.Key] = true
		imp, tgt, ok := strings.Cut(b.Key, " -> ")
		dir, _ := splitTarget(tgt)
		switch {
		case !ok || imp == "" || dir == "":
			msgs = append(msgs, "line "+itoa(b.Line)+" of "+depsBaselineFile+" is not \"importer -> pkg.Type\": "+b.Key)
		case (public[imp] || public[dir]) && allowed[b.Key] == "":
			msgs = append(msgs, "line "+itoa(b.Line)+" of "+depsBaselineFile+": "+b.Key+" has a public package ("+compatDoc+") on a side and is not in publicRows. "+
				"Code of Code B1: take an interface or a plain data struct (a records row, if the type passes rule S), or keep the type out of the public package")
		}
	}
	keys := make([]string, 0, len(allowed))
	for k := range allowed {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !have[k] {
			msgs = append(msgs, "publicRows entry "+k+" has no line in "+depsBaselineFile+": delete the entry (Code of Code B1)")
		}
	}
	return msgs
}

// keepFiles holds the entries directly in this package's directory that are
// neither .go files nor list files named by their kind, each with its kind
// and why it is kept (A3). The merge-time ratchet guard keys on its own list
// of guarded files; this table is the second layer.
var keepFiles = map[string]keepEntry{
	"spec_pilot.txt": {false, "the spec pilot's package list: a row adds checks, it is not debt"},
	"testdata":       {true, "fixture trees of the checks, outside loadTree's walk"},
}

// keepEntry is one entry of keepFiles.
type keepEntry struct {
	Dir bool   // the entry is a directory; false = a regular file
	Why string // why the entry is not a ratchet list
}

// listSuffixes name the ratchet lists by kind: a baseline (only shrinks), a
// records list and an allow list.
var listSuffixes = []string{"_baseline.txt", "_records.txt", "_allow.txt"}

// dirEntry is one entry of a directory listing.
type dirEntry struct {
	Name    string // base name
	Dir     bool   // a directory
	Regular bool   // a regular file; false with Dir false = a symlink or other
}

// classifyFiles returns one message per entry that is not a regular .go
// file, a regular file named <stem><suffix> with a suffix of listSuffixes and
// a non-empty stem, or an entry of keep (keepFiles) of its kind; then one
// per entry of keep with no directory entry.
func classifyFiles(ents []dirEntry, keep map[string]keepEntry) []string {
	var msgs []string
	seen := map[string]bool{}
	for _, e := range ents {
		if k, ok := keep[e.Name]; ok {
			seen[e.Name] = true
			if e.Dir != k.Dir || !e.Dir && !e.Regular {
				msgs = append(msgs, e.Name+": keepFiles lists it with another kind (directory: "+strconv.FormatBool(k.Dir)+")")
			}
			continue
		}
		if e.Regular && !e.Dir && (strings.HasSuffix(e.Name, ".go") || hasListSuffix(e.Name)) {
			continue
		}
		msgs = append(msgs, e.Name+": not a .go file, not a list file (<name>"+strings.Join(listSuffixes, ", <name>")+") and not in keepFiles. "+
			"Name a ratchet list by its kind and add it to the merge guard's list of ratchet files, or add a keepFiles entry with the reason")
	}
	keys := make([]string, 0, len(keep))
	for k := range keep {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !seen[k] {
			msgs = append(msgs, "keepFiles entry "+k+" names no entry of this directory: delete it")
		}
	}
	return msgs
}

// hasListSuffix reports whether name is a non-empty stem and a suffix of
// listSuffixes.
func hasListSuffix(name string) bool {
	for _, s := range listSuffixes {
		if stem, ok := strings.CutSuffix(name, s); ok && stem != "" {
			return true
		}
	}
	return false
}

// TestConcreteDeps checks mangosim/ against concrete_deps_records.txt and
// concrete_deps_baseline.txt.
func TestConcreteDeps(t *testing.T) {
	reportDeps(t, filepath.Join("..", ".."), depsRecordsFile, depsBaselineFile, *update, !*update && exporttree.Exported(t))
}

// reportDeps reports on t each message of classifyDeps for the tree at root
// and the records and baseline files recsFile and baseFile; with update it
// rewrites both files instead. With exported (the export tree), the rows for
// what the export does not ship are dropped first (shippedRows, namedRecords).
func reportDeps(t testing.TB, root, recsFile, baseFile string, update, exported bool) {
	t.Helper()
	in, err := loadDepsInput(t, root, readReasoned(t, recsFile), readReasoned(t, baseFile))
	if err != nil {
		t.Fatal(err)
	}
	in.Base = shippedRows(t, exported, root, in.Base, func(b reasonLine) string { return importerPath(b.Key) })
	in.Records = namedRecords(t, exported, in.Found, in.Records)
	counted, kept, msgs := classifyDeps(in)
	if update {
		writeDeps(t, in, counted, kept, recsFile, baseFile)
		return
	}
	for _, m := range msgs {
		t.Error(m)
	}
}

// writeDeps rewrites both files for -update: the records rows that still
// exempt (stale, stable and S-failing rows are dropped, so their edges move to
// the baseline), and one baseline line per counted edge, keeping reasons; a
// new line gets "TODO", which fails until a reason is written.
func writeDeps(t testing.TB, in depsInput, counted []depEdge, kept []reasonLine, recsFile, baseFile string) {
	t.Helper()
	why := map[string]string{}
	for _, b := range in.Base {
		why[b.Key] = b.Why
	}
	var rb strings.Builder
	rb.WriteString("# Data records (Code of Code B1, B4); see concretedeps_test.go. An edge to a type listed here is not counted.\n")
	rb.WriteString("# One \"pkg.Type  # why: reason\" per line; the type passes shape rule S (shapeS).\n")
	sort.Slice(kept, func(i, j int) bool { return kept[i].Key < kept[j].Key })
	for _, r := range kept {
		rb.WriteString(r.Key + "  # why: " + r.Why + "\n")
	}
	var sb strings.Builder
	sb.WriteString("# Concrete cross-package dependencies (Code of Code B4); see concretedeps_test.go.\n")
	sb.WriteString("# One \"importer -> pkg.Type  # why: reason\" per line. Only shrinks.\n")
	for _, e := range counted {
		w := why[e.Key]
		if w == "" {
			w = "TODO"
		}
		sb.WriteString(e.Key + "  # why: " + w + "\n")
	}
	for f, b := range map[string]string{recsFile: rb.String(), baseFile: sb.String()} {
		if err := os.WriteFile(f, []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("wrote %d records to %s and %d edges to %s", len(kept), recsFile, len(counted), baseFile)
}

// TestConcreteDepsScan runs the scan on testdata/deps: a struct with methods
// in a field and a parameter, and a result through an import alias, are
// edges; a plain data struct, an interface, a body-only use and a test file
// are not. The scan does not classify: d's edges to records and to stable
// declarations are listed here and judged by classifyDeps.
func TestConcreteDepsScan(t *testing.T) {
	var got []string
	for _, e := range concreteDeps(loadTree(t, filepath.Join("testdata", "deps"))) {
		got = append(got, e.Key+" @"+e.Pos)
	}
	want := []string{
		"a -> b.Svc @a/a.go:8",
		"c -> b.Other @c/c.go:6",
		"d -> b.RecBad @d/d.go:17",
		"d -> b.RecOK @d/d.go:16",
		"d -> pub.ExpBad @d/d.go:15",
		"d -> pub.ExpOK @d/d.go:14",
		"d -> pub.StableBad @d/d.go:13",
		"d -> pub.StableOK @d/d.go:12",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("edges\n got: %q\nwant: %q", got, want)
	}
}

// TestCheckDeps checks the ratchet: a new edge, a stale line and a line
// without a reason each fail with a message that says what to do; an exact
// match with reasons is clean.
func TestCheckDeps(t *testing.T) {
	found := []depEdge{{Key: "a -> b.Svc", Pos: "a/a.go:8"}}
	if msgs := checkDeps(found, []reasonLine{{Key: "a -> b.Svc", Why: "needed", Line: 1}}); len(msgs) != 0 {
		t.Errorf("exact match: %q", msgs)
	}
	msgs := checkDeps(found, []reasonLine{{Key: "c -> b.Other", Why: "gone", Line: 3}, {Key: "a -> b.Svc", Why: "TODO", Line: 4}})
	want := []string{"line 4 of " + depsBaselineFile + " needs a reason", "baseline edge no longer occurs; delete line 3"}
	if len(msgs) != len(want) {
		t.Fatalf("msgs = %q, want %d", msgs, len(want))
	}
	for i, w := range want {
		if !strings.HasPrefix(msgs[i], w) {
			t.Errorf("msgs[%d] = %q, want prefix %q", i, msgs[i], w)
		}
	}
	msgs = checkDeps(found, nil)
	if len(msgs) != 1 || !strings.Contains(msgs[0], "new concrete cross-package dependency a -> b.Svc (first at a/a.go:8)") ||
		!strings.Contains(msgs[0], "take an interface") || !strings.Contains(msgs[0], "# why: <reason>") {
		t.Errorf("new edge: %q", msgs)
	}
}
