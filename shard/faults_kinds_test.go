package shard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestFaultCoverageExactLineEveryKind: one Meta with every fault kind non-zero
// at a distinct count, inside the workload and outside it, and the whole line
// compared byte for byte with an expected string written out by hand in the
// table's print order (never built from faultKindNames): the fixed prefix with
// all six of its rows, the ", <name> <n>" tail of the seven rows the prefix
// does not print, the outside list of all thirteen rows, the workload-window
// clause and the unknown-window clause, in that order and nothing else. A row
// dropped from the table, a loop that stops after its first print, an outside
// list that keeps only its last entry, or the tail printing a prefix row again
// all change the line and fail here.
func TestFaultCoverageExactLineEveryKind(t *testing.T) {
	c := map[string]int{}
	c[FaultPartition], c[FaultHeld], c[FaultDropped], c[FaultMsgLost] = 11, 12, 13, 14
	c[FaultKill], c[FaultPowerLoss], c[FaultDiskErr], c[FaultPause] = 15, 16, 17, 18
	c[FaultClock], c[FaultSlowDisk], c[FaultDiskFull], c[FaultBadRange] = 19, 20, 21, 22
	c[FaultFSRO], c[FaultFSShut], c[FaultDestructive], c[FaultNoWindow] = 23, 24, 99, 50
	c[FaultOutsidePrefix+FaultHeld], c[FaultOutsidePrefix+FaultDropped] = 31, 32
	c[FaultOutsidePrefix+FaultMsgLost], c[FaultOutsidePrefix+FaultKill] = 33, 34
	c[FaultOutsidePrefix+FaultPowerLoss], c[FaultOutsidePrefix+FaultDiskErr] = 35, 36
	c[FaultOutsidePrefix+FaultPause], c[FaultOutsidePrefix+FaultClock] = 37, 38
	c[FaultOutsidePrefix+FaultSlowDisk], c[FaultOutsidePrefix+FaultDiskFull] = 39, 40
	c[FaultOutsidePrefix+FaultBadRange], c[FaultOutsidePrefix+FaultFSRO] = 41, 42
	c[FaultOutsidePrefix+FaultFSShut] = 43
	c[FaultSlowIO], c[FaultOutsidePrefix+FaultSlowIO] = 25, 44
	c[FaultCrossFile], c[FaultOutsidePrefix+FaultCrossFile] = 26, 45
	m := &Meta{FaultRuns: 100, FaultSeeds: c, Work: &WorkWindow{Seeds: 2,
		StartMin: time.Second, StartMax: 1500 * time.Millisecond,
		EndMin: 2 * time.Second, EndMax: 2500 * time.Millisecond}}
	const want = `seeds where each fault hit during the workload (of 100): partition 11 (held traffic 12, dropped traffic 13), message lost 14, kill 15, power loss 16, disk error 17, pause 18, clock step 19, slow disk 20, disk full 21, bad range 22, fs read-only 23, fs shutdown 24, slow io 25, cross-file pick 26; fired only outside the workload, not counted: held traffic 31, dropped traffic 32, message lost 33, kill 34, power loss 35, disk error 36, pause 37, clock step 38, slow disk 39, disk full 40, bad range 41, fs read-only 42, fs shutdown 43, slow io 44, cross-file pick 45; workload window (first to last line a guest printed) starts 1s..1.5s, ends 2s..2.5s; workload window unknown in 50 seeds (the guest printed nothing)`
	if line, _ := m.FaultCoverage(); line != want {
		t.Fatalf("line:\n%s\nwant:\n%s", line, want)
	}
}

// TestFaultCoverageExactLineTwoTailKinds: the same whole-line check over every
// ordered pair of the rows the fixed prefix does not print (the seven tail
// rows, hand-copied here in the table's order), first with both kinds hitting
// inside the workload, then with both firing only outside it. With two kinds
// non-zero the line must hold exactly the zero-count prefix (compared as a
// whole, not with Contains) and the two entries, in table order whichever way
// round the pair names them: the tail and the outside list keep the table's
// order, not the map's.
func TestFaultCoverageExactLineTwoTailKinds(t *testing.T) {
	tail := []faultKindName{
		{FaultPause, "pause", false},
		{FaultClock, "clock step", false},
		{FaultSlowDisk, "slow disk", false},
		{FaultDiskFull, "disk full", false},
		{FaultBadRange, "bad range", false},
		{FaultFSRO, "fs read-only", false},
		{FaultFSShut, "fs shutdown", false},
		{FaultSlowIO, "slow io", false},
		{FaultCrossFile, "cross-file pick", false},
	}
	const zero = "seeds where each fault hit during the workload (of 30): partition 0 (held traffic 0, dropped traffic 0), message lost 0, kill 0, power loss 0, disk error 0"
	for i, a := range tail {
		for j, b := range tail {
			if a.k == b.k {
				continue
			}
			m := &Meta{FaultRuns: 30, FaultSeeds: map[string]int{a.k: 18 + i, b.k: 18 + j}}
			want := zero
			var out []string
			for k, e := range tail {
				if e.k != a.k && e.k != b.k {
					continue
				}
				want += fmt.Sprintf(", %s %d", e.name, 18+k)
				out = append(out, fmt.Sprintf("%s %d", e.name, 18+k))
			}
			if line, _ := m.FaultCoverage(); line != want {
				t.Errorf("inside %s and %s: line %q, want %q", a.k, b.k, line, want)
			}
			m = &Meta{FaultRuns: 30, FaultSeeds: map[string]int{FaultOutsidePrefix + a.k: 18 + i, FaultOutsidePrefix + b.k: 18 + j}}
			wantOut := zero + "; fired only outside the workload, not counted: " + strings.Join(out, ", ")
			if line, _ := m.FaultCoverage(); line != wantOut {
				t.Errorf("outside %s and %s: line %q, want %q", a.k, b.k, line, wantOut)
			}
		}
	}
}

// prefixOnlyKinds is the guard's one exception list: the kinds with no
// faultKindNames row that the summary's fixed prefix prints an inside count
// for (faults.go:294-295, "partition %d"). FaultCoverage prints no outside
// count for such a kind — the outside list is built only from the table's
// rows (faults.go:302-306) — so a hit that fires only outside the workload
// window would be counted into FaultSeeds["outside:"+kind] and printed
// nowhere. That is tolerable only while Analyze never records these kinds
// directly: FaultPartition is derived from held or dropped firing inside the
// window (faults.go:165-167), so an outside-only partition count cannot arise
// today. kindsWithoutRow still flags a prefix-only kind the moment Analyze
// records one directly (an add call or a hit literal), because a directly
// recorded hit can land outside the window. A new kind cannot join this list
// silently: TestFaultKindsPrefixOnlyListPinned asserts its exact contents,
// and a new row-less word in the fixed prefix changes the hand-written line
// TestFaultCoverageExactLineEveryKind compares before anything else does.
var prefixOnlyKinds = []string{"FaultPartition"}

// TestFaultKindsPrefixOnlyListPinned holds the exception list to exactly the
// one kind the comment above justifies, so extending it is never a silent
// edit: it takes a second change here, next to that justification.
func TestFaultKindsPrefixOnlyListPinned(t *testing.T) {
	if len(prefixOnlyKinds) != 1 || prefixOnlyKinds[0] != "FaultPartition" {
		t.Fatalf("prefixOnlyKinds = %v, want exactly [FaultPartition]: a kind may join only with an outside count FaultCoverage really prints, justified above", prefixOnlyKinds)
	}
}

// kindsWithoutRow parses src — faults.go's source, or a snippet shaped like
// the parts of it the guard reads — and returns, by const name, every fault
// kind Analyze records as a hit while no faultKindNames row prints it (rows
// holds the rows' kind values). A kind is collected from every way Analyze
// can record one: a direct add(K) call, and every hit{...} composite literal
// whose kind element is a const (a literal over the add closure's parameter
// is that closure's pass-through, not a new kind). It fails closed: an error,
// and no list, whenever it cannot see the whole recording — hits appended to
// or assigned outside the add closure, add used other than as a direct call
// (aliased, passed, stored, redefined), a kind that is not a plain
// string-literal const identifier, no Analyze at all, or no recorded kind at
// all. The file's string-literal consts come back too, for the anchor check
// in the real guard below. Its blind side, by design: kinds marked through
// other local names than add and hits (a seen[...] assignment) are not
// collected; the exact-line tests above pin today's whole line.
func kindsWithoutRow(src string, rows map[string]bool) ([]string, map[string]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "faults.go", src, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("parse src: %w", err)
	}
	consts, err := stringConsts(f)
	if err != nil {
		return nil, nil, err
	}
	analyze := findAnalyze(f)
	if analyze == nil {
		return nil, nil, fmt.Errorf("no top-level func Analyze with a body in src")
	}
	g := &kindGuard{fset: fset, body: analyze.Body, uses: map[token.Pos]bool{}, allowed: map[token.Pos]bool{}, consts: consts}
	g.scan()
	if len(g.violations) > 0 {
		return nil, nil, fmt.Errorf("Analyze records hits in a way this guard cannot see: %s", strings.Join(g.violations, "; "))
	}
	if len(g.kinds) == 0 {
		return nil, nil, fmt.Errorf("Analyze records no fault kind (no add call, no hit literal); this guard needs them")
	}
	missing, seen := []string{}, map[string]bool{}
	for _, name := range g.kinds {
		if seen[name] || rows[consts[name]] {
			continue
		}
		seen[name] = true
		missing = append(missing, name)
	}
	return missing, consts, nil
}

// stringConsts collects every string-literal const in the file, top-level or
// local, as a const-name -> value map (the values the guard compares with the
// rows, read from the source, never by hand).
func stringConsts(f *ast.File) (map[string]string, error) {
	vals := map[string]string{}
	var err error
	ast.Inspect(f, func(n ast.Node) bool {
		gd, ok := n.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			return true
		}
		for _, s := range gd.Specs {
			vs, ok := s.(*ast.ValueSpec)
			if !ok || len(vs.Names) != 1 || len(vs.Values) != 1 {
				continue
			}
			lit, ok := vs.Values[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				continue
			}
			v, uerr := strconv.Unquote(lit.Value)
			if uerr != nil {
				err = fmt.Errorf("const %s: %v", vs.Names[0].Name, uerr)
				return false
			}
			vals[vs.Names[0].Name] = v
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	return vals, nil
}

// findAnalyze returns the last top-level, receiver-less Analyze with a body.
func findAnalyze(f *ast.File) *ast.FuncDecl {
	var analyze *ast.FuncDecl
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == "Analyze" && fd.Recv == nil && fd.Body != nil {
			analyze = fd
		}
	}
	return analyze
}

// kindGuard walks one Analyze body, collecting the kinds it records and every
// use of add or hits that could hide a recording from the guard.
type kindGuard struct {
	// fset locates the parse, for violation positions.
	fset *token.FileSet
	// body is Analyze's body; it is the only scope walked.
	body *ast.BlockStmt
	// addBody is the add closure's body; nil until the closure is found.
	addBody *ast.BlockStmt
	// addParam is the add closure's parameter name; "" when it has none.
	addParam string
	// defines counts accepted add := func(...) definitions.
	defines int
	// calls counts direct add(K) calls.
	calls int
	// kinds holds the const names Analyze records, in source order.
	kinds []string
	// uses holds every occurrence of the identifier add, by position.
	uses map[token.Pos]bool
	// allowed holds the definition's target and each call's callee.
	allowed map[token.Pos]bool
	// violations holds one message per recording shape the guard cannot see.
	violations []string
	// consts maps a const name to its string value, from the parsed source.
	consts map[string]string
}

func (g *kindGuard) scan() {
	ast.Inspect(g.body, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == "add" {
			g.uses[id.Pos()] = true
		}
		switch x := n.(type) {
		case *ast.AssignStmt:
			g.assign(x)
		case *ast.CallExpr:
			g.call(x)
		case *ast.CompositeLit:
			g.hit(x)
		}
		return true
	})
	if g.defines == 0 && g.calls > 0 {
		g.violate("add is called but never defined here as the closure appending to hits")
	}
	if g.defines > 1 {
		g.violate("add is defined %d times; one closure expected", g.defines)
	}
	var left []string
	for pos := range g.uses {
		if !g.allowed[pos] {
			left = append(left, g.fset.Position(pos).String())
		}
	}
	sort.Strings(left)
	for _, p := range left {
		g.violate("add is used other than as a direct call (aliased, passed or stored) at %s", p)
	}
}

// assign accepts add := func(k string) {...} as the one definition and flags
// any assignment touching hits outside the closure's body.
func (g *kindGuard) assign(x *ast.AssignStmt) {
	for i, lhs := range x.Lhs {
		lid, ok := lhs.(*ast.Ident)
		if !ok || lid.Name != "add" {
			continue
		}
		if x.Tok == token.DEFINE && len(x.Rhs) == len(x.Lhs) {
			if fl, ok := x.Rhs[i].(*ast.FuncLit); ok && fl.Body != nil {
				g.addBody, g.defines = fl.Body, g.defines+1
				g.allowed[lid.Pos()] = true
				if ps := fl.Type.Params; ps != nil && len(ps.List) > 0 && len(ps.List[0].Names) > 0 {
					g.addParam = ps.List[0].Names[0].Name
				}
				continue
			}
		}
		g.violateAt(lid.Pos(), "add is assigned something other than the hit-appending closure")
	}
	for _, lhs := range x.Lhs {
		if hasIdent(lhs, "hits") && !g.inAdd(x.Pos()) {
			g.violateAt(x.Pos(), "hits is assigned outside the add closure")
		}
	}
}

// call collects the kind of every direct add(K) call and flags an append to
// hits that is not inside the closure's body.
func (g *kindGuard) call(x *ast.CallExpr) {
	id, ok := x.Fun.(*ast.Ident)
	if !ok {
		return
	}
	if id.Name == "add" {
		g.allowed[id.Pos()] = true
		if len(x.Args) != 1 {
			g.violateAt(x.Pos(), "add is called with %d arguments", len(x.Args))
			return
		}
		arg, ok := x.Args[0].(*ast.Ident)
		if !ok {
			g.violateAt(x.Pos(), "add is called with a non-identifier argument")
			return
		}
		g.calls++
		g.record(arg, "an add call")
		return
	}
	if id.Name == "append" && len(x.Args) > 0 {
		if aid, ok := x.Args[0].(*ast.Ident); ok && aid.Name == "hits" && !g.inAdd(x.Pos()) {
			g.violateAt(x.Pos(), "hits is appended to outside the add closure")
		}
	}
}

// hit collects the kind of every hit{...} composite literal; the closure's
// own hit{k, at} over its parameter is the pass-through, not a new kind.
func (g *kindGuard) hit(x *ast.CompositeLit) {
	id, ok := x.Type.(*ast.Ident)
	if !ok || id.Name != "hit" || len(x.Elts) == 0 {
		return
	}
	kind := x.Elts[0]
	if kv, ok := kind.(*ast.KeyValueExpr); ok {
		key, ok := kv.Key.(*ast.Ident)
		if !ok || key.Name != "kind" {
			g.violateAt(x.Pos(), "hit literal keyed by a field other than kind")
			return
		}
		kind = kv.Value
	}
	kid, ok := kind.(*ast.Ident)
	if !ok {
		g.violateAt(x.Pos(), "hit literal records a kind that is not a plain identifier")
		return
	}
	if g.addBody != nil && kid.Name == g.addParam && g.inAdd(kid.Pos()) {
		return
	}
	g.record(kid, "a hit literal")
}

func (g *kindGuard) record(id *ast.Ident, how string) {
	if _, ok := g.consts[id.Name]; ok {
		g.kinds = append(g.kinds, id.Name)
		return
	}
	g.violateAt(id.Pos(), "%s records %s, which is not a string-literal const in src", how, id.Name)
}

func (g *kindGuard) inAdd(pos token.Pos) bool {
	return g.addBody != nil && pos >= g.addBody.Pos() && pos <= g.addBody.End()
}

func (g *kindGuard) violateAt(pos token.Pos, format string, args ...any) {
	g.violations = append(g.violations, fmt.Sprintf(format, args...)+" at "+g.fset.Position(pos).String())
}

func (g *kindGuard) violate(format string, args ...any) {
	g.violations = append(g.violations, fmt.Sprintf(format, args...))
}

// hasIdent reports whether x mentions the identifier name anywhere.
func hasIdent(x ast.Node, name string) bool {
	found := false
	ast.Inspect(x, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == name {
			found = true
		}
		return !found
	})
	return found
}

const snippetRowed = `package shard

const FaultKill = "kill"

func Analyze(trace []byte) Coverage {
	var hits []hit
	add := func(k string) { hits = append(hits, hit{k, 0}) }
	add(FaultKill)
	return Coverage{}
}
`

const snippetRowlessAdd = `package shard

const FaultLatePause = "late-pause"

func Analyze(trace []byte) Coverage {
	var hits []hit
	add := func(k string) { hits = append(hits, hit{k, 0}) }
	add(FaultLatePause)
	return Coverage{}
}
`

const snippetHitLiteral = `package shard

const FaultKill = "kill"

const FaultLatePause = "late-pause"

func Analyze(trace []byte) Coverage {
	var hits []hit
	add := func(k string) {
		hits = append(hits, hit{k, 0})
		hits = append(hits, hit{FaultLatePause, 0})
	}
	add(FaultKill)
	return Coverage{}
}
`

const snippetDirectAppend = `package shard

const FaultKill = "kill"

const FaultNoWindow = "no-window"

func Analyze(trace []byte) Coverage {
	var hits []hit
	add := func(k string) { hits = append(hits, hit{k, 0}) }
	add(FaultKill)
	hits = append(hits, hit{FaultNoWindow, 0})
	return Coverage{}
}
`

const snippetAliasedAdd = `package shard

const FaultNoWindow = "no-window"

func Analyze(trace []byte) Coverage {
	var hits []hit
	add := func(k string) { hits = append(hits, hit{k, 0}) }
	count := add
	count(FaultNoWindow)
	return Coverage{}
}
`

const snippetLocalConst = `package shard

func Analyze(trace []byte) Coverage {
	const FaultLatePause = "late-pause"
	var hits []hit
	add := func(k string) { hits = append(hits, hit{k, 0}) }
	add(FaultLatePause)
	return Coverage{}
}
`

const snippetWrapperAnalyze = `package shard

const FaultKill = "kill"

func Analyze(trace []byte) Coverage { return analyzeLines(trace) }

func analyzeLines(trace []byte) Coverage {
	var hits []hit
	add := func(k string) { hits = append(hits, hit{k, 0}) }
	add(FaultKill)
	return Coverage{}
}
`

const snippetNoAnalyze = `package shard

func analyzeLines(trace []byte) Coverage { return Coverage{} }
`

const snippetNoKinds = `package shard

func Analyze(trace []byte) Coverage {
	return Coverage{}
}
`

const snippetComputedArg = `package shard

const FaultOutsidePrefix = "outside:"

func Analyze(trace []byte) Coverage {
	var hits []hit
	add := func(k string) { hits = append(hits, hit{k, 0}) }
	add(FaultOutsidePrefix + "kill")
	return Coverage{}
}
`

// TestKindsWithoutRowShapes feeds kindsWithoutRow one snippet per recording
// shape it must see or refuse: every kind with no row is flagged, and every
// shape it cannot see fails closed with an error instead of passing.
func TestKindsWithoutRowShapes(t *testing.T) {
	for _, tc := range []struct {
		// name is the case's label.
		name string
		// src is the snippet, parsed as Go source.
		src string
		// rows holds the kind values that have a faultKindNames row.
		rows map[string]bool
		// err is a wanted substring of the error; "" wants no error.
		err string
		// miss holds the const names wanted flagged as having no row.
		miss []string
	}{
		{name: "rowed kind passes", src: snippetRowed, rows: map[string]bool{"kill": true}},
		{name: "rowless add call flagged", src: snippetRowlessAdd, miss: []string{"FaultLatePause"}},
		{name: "rowless hit literal flagged", src: snippetHitLiteral, rows: map[string]bool{"kill": true}, miss: []string{"FaultLatePause"}},
		{name: "direct append outside the closure errors", src: snippetDirectAppend, rows: map[string]bool{"kill": true}, err: "appended to outside the add closure"},
		{name: "aliased closure errors", src: snippetAliasedAdd, err: "used other than as a direct call"},
		{name: "local const resolved and flagged", src: snippetLocalConst, miss: []string{"FaultLatePause"}},
		{name: "wrapper Analyze fails closed", src: snippetWrapperAnalyze, rows: map[string]bool{"kill": true}, err: "records no fault kind"},
		{name: "missing Analyze errors", src: snippetNoAnalyze, err: "no top-level func Analyze"},
		{name: "no recorded kind errors", src: snippetNoKinds, err: "records no fault kind"},
		{name: "non-identifier add argument errors", src: snippetComputedArg, err: "non-identifier argument"},
	} {
		missing, _, err := kindsWithoutRow(tc.src, tc.rows)
		if tc.err == "" && err != nil {
			t.Errorf("%s: unexpected error: %v", tc.name, err)
			continue
		}
		if tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%s: error %v, want one saying %q", tc.name, err, tc.err)
			continue
		}
		if tc.err == "" && !slices.Equal(missing, tc.miss) {
			t.Errorf("%s: flagged %v, want %v", tc.name, missing, tc.miss)
		}
	}
}

// TestFaultCoverageTableCoversEveryCountedKind pins the table from the other
// side: every fault kind Analyze can record must be printed by the summary
// both inside and outside the workload window, and the only kinds printed
// inside alone are the ones prefixOnlyKinds names, with the justification
// there. The recorded kinds are collected from the source, not by hand:
// kindsWithoutRow parses faults.go and takes the kind from every add(...)
// call and every hit{...} literal in Analyze, failing when a hit is recorded
// any other way. A new case whose kind has no row makes a fault that fired
// invisible in the summary — the positive control a negative sweep result
// relies on — and fails here. The guard refuses to pass vacuously: it fails
// when what it expects to find (Analyze, its recorded kinds, the string
// constants) is no longer there.
func TestFaultCoverageTableCoversEveryCountedKind(t *testing.T) {
	src, err := os.ReadFile("faults.go")
	if err != nil {
		t.Fatalf("read faults.go: %v", err)
	}
	rows := map[string]bool{}
	for _, e := range faultKindNames {
		rows[e.k] = true
	}
	missing, consts, err := kindsWithoutRow(string(src), rows)
	if err != nil {
		t.Fatalf("kindsWithoutRow(faults.go): %v", err)
	}
	for _, a := range []string{"FaultPartition", "FaultOutsidePrefix", "FaultFSShut"} {
		if _, ok := consts[a]; !ok {
			t.Fatalf("faults.go no longer declares %s as a string-literal const (found %d consts)", a, len(consts))
		}
	}
	for _, name := range missing {
		if slices.Contains(prefixOnlyKinds, name) {
			t.Errorf("Analyze records %s directly, but %s has no faultKindNames row and FaultCoverage prints no outside count for it: the fixed prefix prints its inside count (faults.go:294-295) while the outside list prints only the table's rows (faults.go:302-306), so a hit that fires outside the workload window would be counted and printed nowhere; prefixOnlyKinds tolerates %s only as a kind Analyze derives (faults.go:165-167), never one it records", name, name, name)
			continue
		}
		t.Errorf("Analyze records kind %q (%s), which has no faultKindNames row and no place in the fixed prefix: a fault that fired would be invisible in the summary", consts[name], name)
	}
}
