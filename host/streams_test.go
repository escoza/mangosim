package host

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// streamParams are the consts in streams.go that are not streams themselves:
// the computed ranges' parameters (bases, stride, tag, counts) and the
// layout number. Every other const in streams.go is a fixed stream, whatever
// its name: the disjointness check covers all of them, so a new const either
// joins this list on purpose or is proven not to collide.
var streamParams = map[string]bool{
	"nodeStreamBase":   true,
	"nodeStreamStride": true,
	"diskStreamBase":   true,
	"childStreamTag":   true,
	"crashImageTag":    true,
	"crashImageBits":   true,
	"maxStreamNodes":   true,
	"maxStreamIncs":    true,
	"StreamLayout":     true,
}

// streamFuncs are the funcs in streams.go that compute streams. Each is
// enumerated by TestStreamsDisjoint over the supported range, so these and
// only these may appear as a stream argument; streams.go declaring any other
// func fails TestStreamLiterals until it is added here and to that test.
var streamFuncs = map[string]bool{
	"nodeStream":   true,
	"diskStream":   true,
	"childStream":  true,
	"crashImageAt": true,
}

// registryConsts parses streams.go and evaluates every constant it declares
// (all const blocks), so the tests below see exactly what the file says and
// not a hand-kept copy of it.
func registryConsts(t *testing.T) map[string]uint64 {
	t.Helper()
	out, err := parseRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// parseRegistry evaluates every const of streams.go; src nil reads the file,
// otherwise src is its contents (the self-tests feed mutated copies).
func parseRegistry(src any) (map[string]uint64, error) {
	fset := token.NewFileSet()
	af, err := parser.ParseFile(fset, "streams.go", src, 0)
	if err != nil {
		return nil, err
	}
	conf := types.Config{}
	pkg, err := conf.Check("host", fset, []*ast.File{af}, nil)
	if err != nil {
		return nil, fmt.Errorf("type-checking streams.go: %v", err)
	}
	out := map[string]uint64{}
	for _, name := range pkg.Scope().Names() {
		c, ok := pkg.Scope().Lookup(name).(*types.Const)
		if !ok {
			continue
		}
		v, exact := constant.Uint64Val(constant.ToInt(c.Val()))
		if !exact {
			return nil, fmt.Errorf("streams.go: const %s = %v is not a uint64", name, c.Val())
		}
		out[name] = v
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no consts found in streams.go")
	}
	return out, nil
}

// streamSpanErrors checks that every streamParams name is declared and that
// every fixed stream (every const not in streamParams) and every computed
// range (node, disk, child) are pairwise disjoint.
func streamSpanErrors(consts map[string]uint64) []string {
	var errs []string
	for name := range streamParams {
		if _, ok := consts[name]; !ok {
			errs = append(errs, fmt.Sprintf("range parameter %s is missing from streams.go", name))
		}
	}
	if len(errs) > 0 {
		return errs
	}
	type span struct {
		who    string
		lo, hi uint64 // [lo, hi)
	}
	var spans []span
	for name, v := range consts {
		if !streamParams[name] {
			spans = append(spans, span{name, v, v + 1})
		}
	}
	nodes := consts["maxStreamNodes"]
	spans = append(spans,
		span{"node streams", consts["nodeStreamBase"], consts["nodeStreamBase"] + nodes*consts["nodeStreamStride"]},
		span{"disk streams", consts["diskStreamBase"], consts["diskStreamBase"] + nodes},
		span{"child streams", consts["childStreamTag"], 2 * consts["childStreamTag"]},
		span{"crash image streams", consts["crashImageTag"], consts["crashImageTag"] + 1<<consts["crashImageBits"]},
	)
	slices.SortFunc(spans, func(a, b span) int { return strings.Compare(a.who, b.who) })
	for i, a := range spans {
		for _, b := range spans[i+1:] {
			if a.lo < b.hi && b.lo < a.hi {
				errs = append(errs, fmt.Sprintf("%s [%d,%d) overlaps %s [%d,%d)", a.who, a.lo, a.hi, b.who, b.lo, b.hi))
			}
		}
	}
	return errs
}

// TestStreamsGolden pins every registry value: a renumbered stream changes
// every trace that draws from it (H1), so a change here must be deliberate.
// The pinned set must equal the consts parsed from streams.go exactly, so a
// new const fails until it is added here on purpose.
func TestStreamsGolden(t *testing.T) {
	golden := map[string]uint64{
		"schedStream":       1,
		"netStream":         2,
		"schedChaosStream":  4,
		"swarmStream":       5,
		"clockChargeStream": 6,
		"swarmSchedStream":  7,
		"yieldStream":       8,
		"livenessStream":    9,
		"pctcpStream":       10,
		"clockPhaseStream":  11,
		"faultPlanStream":   12,
		"legacyPlanStream":  13,
		"netDropStream":     14,
		"netLossStream":     15,
		"netResetStream":    16,
		"udpLossStream":     17,
		"udpReorderStream":  18,
		"udpDupStream":      19,
		"crashPickStream":   20,
		"crashImageStream":  21,
		"netProbeStream":    22,
		"netHalfOpenStream": 23,
		"nodeStreamBase":    1000,
		"nodeStreamStride":  100,
		"diskStreamBase":    3000,
		"childStreamTag":    1 << 48,
		"crashImageTag":     21 << 40,
		"crashImageBits":    40,
		"maxStreamNodes":    20,
		"maxStreamIncs":     100,
		"StreamLayout":      3,
	}
	got := registryConsts(t)
	for name, want := range golden {
		if v, ok := got[name]; !ok {
			t.Errorf("golden const %s is missing from streams.go", name)
		} else if v != want {
			t.Errorf("%s = %d, want %d", name, v, want)
		}
	}
	for name, v := range got {
		if _, ok := golden[name]; !ok {
			t.Errorf("streams.go declares %s = %d, not in the golden list; add it to TestStreamsGolden on purpose", name, v)
		}
	}
	for _, c := range []struct {
		name      string
		got, want uint64
	}{
		{"nodeStream(2,3)", nodeStream(2, 3), 1203},
		{"diskStream(2)", diskStream(2), 3002},
		{"childStream(2,3,4)", childStream(2, 3, 4), 1<<48 | 2<<32 | 3<<20 | 4},
		{"crashImageAt(7)", crashImageAt(7), 21<<40 | 7},
	} {
		if c.got != c.want {
			t.Errorf("%s = %d, want %d", c.name, c.got, c.want)
		}
	}
}

// TestStreamsDisjoint: every const in streams.go is either a range parameter
// (streamParams) or a fixed stream, and the fixed streams and the computed
// ranges (node, disk, child) are pairwise disjoint; then the actual node,
// disk and child streams in the supported range are enumerated and checked
// distinct.
func TestStreamsDisjoint(t *testing.T) {
	consts := registryConsts(t)
	for _, e := range streamSpanErrors(consts) {
		t.Error(e)
	}
	if t.Failed() {
		return
	}
	nodes, incs := consts["maxStreamNodes"], consts["maxStreamIncs"]

	seen := map[uint64]string{}
	add := func(v uint64, who string) {
		t.Helper()
		if prev, ok := seen[v]; ok {
			t.Fatalf("stream %d used by %s and %s", v, prev, who)
		}
		seen[v] = who
	}
	for name, v := range consts {
		if !streamParams[name] {
			add(v, name)
		}
	}
	for id := 0; id < int(nodes); id++ {
		for inc := 0; inc < int(incs); inc++ {
			add(nodeStream(id, inc), fmt.Sprintf("node %d.%d", id, inc))
		}
		add(diskStream(id), fmt.Sprintf("disk %d", id))
	}
	for id := 0; id < int(nodes); id++ {
		for _, inc := range []int{0, 1, int(incs) - 1, 1<<12 - 1} {
			for _, pid := range []int{0, 1, 2, maxPid} {
				add(childStream(id, inc, pid), fmt.Sprintf("child %d.%d.%d", id, inc, pid))
			}
		}
	}
	for _, k := range []uint64{1, 2, 1000, 1<<crashImageBits - 1} {
		add(crashImageAt(k), fmt.Sprintf("crash image %d", k))
	}
	// The supported range ends exactly where node streams reach disk 0's.
	if nodeStream(int(nodes), 0) != diskStream(0) {
		t.Errorf("maxStreamNodes %d is not the first node id that reaches diskStreamBase", nodes)
	}
	if nodeStream(0, int(incs)) != nodeStream(1, 0) {
		t.Errorf("maxStreamIncs %d is not the first incarnation that reaches the next node's slot", incs)
	}
}

// TestStreamLiterals: the stream argument of every newRand, rand.NewPCG or
// PCG Seed call in the package's non-test code is exactly a fixed-stream
// const declared in streams.go (not a streamParams range parameter), or a
// call of a streamFuncs func (nodeStream, diskStream, childStream) whose
// every argument is a parameter or local variable of the enclosing func, or
// a field selector rooted in one (n.id). A literal, a range parameter, a
// package or local var as the stream, any other expression, or a helper
// defined elsewhere fails, so a new stream has to be named in streams.go;
// a new func in streams.go fails until streamFuncs lists it.
func TestStreamLiterals(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var reg *ast.File
	var parsed []*ast.File
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		if f == "streams.go" {
			reg = af
		}
		parsed = append(parsed, af)
	}
	if reg == nil {
		t.Fatal("streams.go not found")
	}
	errs, sites := streamSiteErrors(fset, reg, parsed)
	for _, e := range errs {
		t.Error(e)
	}
	if sites < 10 {
		t.Fatalf("found %d stream call sites, want >= 10: the scan is not matching", sites)
	}
}

// streamSiteErrors scans files for stream calls (isStreamCall) and reports
// every stream argument that is not a fixed-stream const of streams.go (a
// const there that is not in streamParams) or a call of a streamFuncs func
// whose arguments all pass localValue; sites counts the calls seen. A func in streams.go outside streamFuncs is reported too.
// The body of the newRand wrapper itself is skipped (it forwards its
// parameter).
//
// The package is not type-checked here (that needs wazero and the other
// imports); the parser's per-file resolution is enough. An identifier that
// refers to a declaration in another file of the package stays unresolved
// (Obj nil), while one that refers to a local or same-file declaration is
// resolved to it. So an identifier with a streams.go name that resolves to
// nothing, or to the streams.go declaration itself, is the registry entry;
// one resolved to anything else (a shadowing local) fails. For streamFuncs
// arguments the same resolution is an allowlist: a local is declared in the
// same file as its use, so it always resolves, to a declaration that is not
// a top-level spec; an unresolved identifier is package-level (another
// file) or predeclared, and fails.
func streamSiteErrors(fset *token.FileSet, reg *ast.File, files []*ast.File) (errs []string, sites int) {
	consts := map[string]bool{} // fixed-stream consts: streams.go consts minus streamParams
	funcs := map[string]bool{}
	decls := map[any]bool{} // streams.go top-level const ValueSpec and FuncDecl nodes
	for _, d := range reg.Decls {
		switch d := d.(type) {
		case *ast.GenDecl:
			if d.Tok != token.CONST {
				continue
			}
			for _, sp := range d.Specs {
				decls[sp] = true
				for _, id := range sp.(*ast.ValueSpec).Names {
					if !streamParams[id.Name] {
						consts[id.Name] = true
					}
				}
			}
		case *ast.FuncDecl:
			if d.Recv != nil {
				continue
			}
			if !streamFuncs[d.Name.Name] {
				errs = append(errs, fmt.Sprintf("%s: streams.go declares func %s, which TestStreamsDisjoint does not enumerate; add it to streamFuncs and to that test", fset.Position(d.Pos()), d.Name.Name))
				continue
			}
			funcs[d.Name.Name] = true
			decls[d] = true
		}
	}
	isReg := func(id *ast.Ident, names map[string]bool) bool {
		return names[id.Name] && (id.Obj == nil || decls[id.Obj.Decl])
	}
	// Top-level var and const specs of every file. The parser resolves an
	// identifier to a same-file package-level declaration too, so a resolved
	// Var is a local only if its declaration is not one of these.
	topSpecs := map[any]bool{}
	var all []ast.Decl
	for _, af := range files {
		all = append(all, af.Decls...)
		for _, d := range af.Decls {
			if gd, ok := d.(*ast.GenDecl); ok {
				for _, sp := range gd.Specs {
					topSpecs[sp] = true
				}
			}
		}
	}
	// localValue reports whether e is an identifier that resolves to a
	// parameter, receiver or local variable of the enclosing func, or a
	// selector chain rooted in one (n.id, a.b.c). Everything else is not:
	// literals of every kind, consts, package-level vars (same file: resolved
	// to a top-level spec; other file: unresolved), builtins, calls,
	// conversions, index, unary and binary expressions.
	var localValue func(e ast.Expr) bool
	localValue = func(e ast.Expr) bool {
		switch e := ast.Unparen(e).(type) {
		case *ast.Ident:
			return e.Obj != nil && e.Obj.Kind == ast.Var && !topSpecs[e.Obj.Decl]
		case *ast.SelectorExpr:
			return localValue(e.X)
		}
		return false
	}
	for _, d := range all {
		// The newRand wrapper passes its parameter on to rand.NewPCG; its
		// callers are the call sites, and they are checked.
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == "newRand" {
			continue
		}
		ast.Inspect(d, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 || !isStreamCall(call.Fun) {
				return true
			}
			sites++
			pos := fset.Position(call.Args[1].Pos())
			switch arg := ast.Unparen(call.Args[1]).(type) {
			case *ast.Ident:
				if isReg(arg, streamParams) {
					errs = append(errs, fmt.Sprintf("%s: stream argument %s is a range parameter (streamParams), not a stream", pos, arg.Name))
				} else if !isReg(arg, consts) {
					errs = append(errs, fmt.Sprintf("%s: stream argument %s is not a fixed-stream const declared in streams.go", pos, arg.Name))
				}
			case *ast.CallExpr:
				fn, ok := arg.Fun.(*ast.Ident)
				if !ok || !isReg(fn, funcs) {
					errs = append(errs, fmt.Sprintf("%s: stream argument calls %s, not a func declared in streams.go", pos, types.ExprString(arg.Fun)))
					break
				}
				for _, a := range arg.Args {
					if !localValue(a) {
						errs = append(errs, fmt.Sprintf("%s: argument %s of %s is not a parameter or local variable (or a field of one); pass the node, disk or process value", fset.Position(a.Pos()), types.ExprString(a), fn.Name))
					}
				}
			default:
				errs = append(errs, fmt.Sprintf("%s: stream argument %s is not a streams.go const or func call", pos, types.ExprString(call.Args[1])))
			}
			return true
		})
	}
	return errs, sites
}

// TestStreamChecksCatchMutations feeds the two checks mutated sources and
// requires each to fail, so the checks above are not vacuous: a const with a
// non-*Stream name that collides, a local var, a package var, a shadowing
// local, an expression, a helper func defined outside streams.go, a range
// parameter as a stream, a streamFuncs argument that is not a parameter or
// local var (any literal, const, package var, call, conversion or
// expression), and a new func in streams.go not in streamFuncs.
func TestStreamChecksCatchMutations(t *testing.T) {
	src, err := os.ReadFile("streams.go")
	if err != nil {
		t.Fatal(err)
	}
	t.Run("consts", func(t *testing.T) {
		// The free control takes one above the highest fixed stream the
		// registry declares: read from streams.go, since a literal stays free
		// only until the next stream appends (23 was free until
		// netHalfOpenStream took it).
		reg, err := parseRegistry(src)
		if err != nil {
			t.Fatal(err)
		}
		var top uint64
		for name, v := range reg {
			if !streamParams[name] && v < reg["nodeStreamBase"] && v > top {
				top = v
			}
		}
		for _, c := range []struct {
			name, add string
			bad       bool
		}{
			{"unchanged", "", false},
			{"fooSeed collides with netStream", "const fooSeed = 2\n", true},
			{"fooSeed inside node range", "const fooSeed = 1005\n", true},
			{"fooSeed inside disk range", "const fooSeed = 3001\n", true},
			{"fooSeed collides with udpDupStream", "const fooSeed = 19\n", true},
			{"fooSeed collides with netHalfOpenStream", "const fooSeed = 23\n", true},
			{"fooSeed free", fmt.Sprintf("const fooSeed = %d\n", top+1), false},
		} {
			consts, err := parseRegistry(string(src) + c.add)
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			if errs := streamSpanErrors(consts); (len(errs) > 0) != c.bad {
				t.Errorf("%s: errors %q, want failure=%v", c.name, errs, c.bad)
			}
		}
		consts, _ := parseRegistry(src)
		delete(consts, "diskStreamBase")
		if len(streamSpanErrors(consts)) == 0 {
			t.Errorf("a missing range parameter passed")
		}
	})
	t.Run("sites", func(t *testing.T) {
		for _, c := range []struct {
			name, body string
			bad        bool
			reg        string // appended to streams.go
		}{
			{"registry const", "s.newRand(1, netStream)", false, ""},
			{"registry func", "s.newRand(1, nodeStream(id, inc))", false, ""},
			{"registry const via NewPCG", "rand.NewPCG(1, swarmStream)", false, ""},
			{"parenthesised const", "s.newRand(1, (netStream))", false, ""},
			{"literal", "s.newRand(1, 9)", true, ""},
			{"literal in helper args", "s.newRand(1, diskStream(3))", true, ""},
			{"local var", "x := netStream; s.newRand(1, x)", true, ""},
			{"shadowing local", "netStream := uint64(9); s.newRand(1, netStream)", true, ""},
			{"package var", "s.newRand(1, pkgStream)", true, ""},
			{"other-file var", "s.newRand(1, elsewhere)", true, ""},
			{"helper outside streams.go", "s.newRand(1, myStream(id))", true, ""},
			{"method helper", "s.newRand(1, s.nodeStream(id, inc))", true, ""},
			{"expression", "s.newRand(1, netStream+1)", true, ""},
			{"conversion", "s.newRand(1, uint64(netStream))", true, ""},
			{"Seed with var", "p.Seed(1, x)", true, ""},
			{"range parameter (diskStreamBase == diskStream(0))", "s.newRand(1, diskStreamBase)", true, ""},
			{"range parameter via Seed", "p.Seed(1, nodeStreamBase)", true, ""},
			{"field args", "s.newRand(1, nodeStream(n.id, n.inc))", false, ""},
			{"other-file const in func args", "s.newRand(1, diskStream(otherN))", true, ""},
			{"local const in func args", "const k = 25; s.newRand(1, nodeStream(k, inc))", true, ""},
			{"streams.go const in func args", "s.newRand(1, nodeStream(maxStreamNodes, 0))", true, ""},
			{"float literal in func args", "s.newRand(1, nodeStream(20.0, inc))", true, ""},
			{"char literal in func args", "s.newRand(1, nodeStream('\\x14', inc))", true, ""},
			{"string literal via builtin in func args", `s.newRand(1, nodeStream(len("12345678901234567890"), inc))`, true, ""},
			{"other-file package var in func args", "s.newRand(1, nodeStream(spareNode, inc))", true, ""},
			{"same-file package var in func args", "s.newRand(1, nodeStream(spareLocal, inc))", true, ""},
			{"selector on package var in func args", "s.newRand(1, nodeStream(spareCfg.id, inc))", true, ""},
			{"qualified identifier in func args", "s.newRand(1, nodeStream(math.MaxInt8, inc))", true, ""},
			{"binary expression in func args", "s.newRand(1, nodeStream(id+1, inc))", true, ""},
			{"unary expression in func args", "s.newRand(1, nodeStream(-id, inc))", true, ""},
			{"conversion in func args", "s.newRand(1, diskStream(int(x)))", true, ""},
			{"call in func args", "s.newRand(1, diskStream(myN()))", true, ""},
			{"index in func args", "s.newRand(1, diskStream(ids[0]))", true, ""},
			{"predeclared in func args", "s.newRand(1, diskStream(iota))", true, ""},
			{"local var in func args", "k := id; s.newRand(1, nodeStream(k, inc))", false, ""},
			{"parenthesised param in func args", "s.newRand(1, nodeStream((id), inc))", false, ""},
			{"range var in func args", "for i := range ids { s.newRand(1, diskStream(i)) }", false, ""},
			{"closure param in func args", "func(j int) { s.newRand(1, diskStream(j)) }(id)", false, ""},
			{"local shadowing a package var", "spareLocal := id; s.newRand(1, diskStream(spareLocal))", false, ""},
			{"new func in streams.go", "s.newRand(1, fooStream(id))", true,
				"\nfunc fooStream(i int) uint64 { return uint64(netStream + i) }\n"},
			{"new unused func in streams.go", "s.newRand(1, netStream)", true,
				"\nfunc fooStream(i int) uint64 { return uint64(netStream + i) }\n"},
		} {
			fset := token.NewFileSet()
			reg, err := parser.ParseFile(fset, "streams.go", string(src)+c.reg, 0)
			if err != nil {
				t.Fatal(err)
			}
			user := "package host\n\nvar pkgStream uint64 = 9\n\nvar spareLocal = 20\n\n" +
				"var spareCfg = struct{ id int }{20}\n\n" +
				"func myStream(i int) uint64 { return uint64(i) }\n\n" +
				"func f(s *Sim, p *rand.PCG, n *node, id, inc int, x uint64, ids []int) {\n\t" + c.body + "\n}\n"
			af, err := parser.ParseFile(fset, "user.go", user, 0)
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			other, err := parser.ParseFile(fset, "other.go", "package host\n\nconst otherN = 3\n\nvar spareNode = 20\n\nfunc myN() int { return 20 }\n", 0)
			if err != nil {
				t.Fatal(err)
			}
			errs, sites := streamSiteErrors(fset, reg, []*ast.File{reg, af, other})
			if sites != 1 {
				t.Errorf("%s: %d sites, want 1", c.name, sites)
			}
			if (len(errs) > 0) != c.bad {
				t.Errorf("%s: errors %q, want failure=%v", c.name, errs, c.bad)
			}
		}
	})
}

// isStreamCall reports whether fun is newRand, s.newRand, rand.NewPCG or a
// .Seed method (the PCG re-seed in applyBranch).
func isStreamCall(fun ast.Expr) bool {
	switch f := fun.(type) {
	case *ast.Ident:
		return f.Name == "newRand"
	case *ast.SelectorExpr:
		switch f.Sel.Name {
		case "newRand", "Seed":
			return true
		case "NewPCG":
			x, ok := f.X.(*ast.Ident)
			return ok && x.Name == "rand"
		}
	}
	return false
}
