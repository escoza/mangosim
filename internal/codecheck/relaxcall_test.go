package codecheck

// RelaxCheck caller pin (#866 r1 F4; R1): scenario.RelaxCheck has no wall bound of its own; relaxAllowed is the complete caller set.

import (
	"go/ast"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const relaxDir = "raftguest/scenario"

var relaxAllowed = map[string]string{ // the complete allowlist: site file -> enclosing function
	"targets/raft/target.go": "RelaxBounded", // sweep path: Bounds.Apply builds the replay options, which carry the bound
	"cmd/mangosim/replay.go": "printRelax",   // replay -relax on one hand-run seed with the trace's own options
}

type relaxSite struct { // one occurrence of scenario.RelaxCheck in a non-test file
	File string // slash path relative to the walk root
	Func string // enclosing top-level function; "" at package scope
	Line int    // 1-based line of the selector, for messages
}

// relaxCalls returns every scenario.RelaxCheck occurrence in the tree's non-test files, under any import name (dot imports unresolved; none exist).
func relaxCalls(tr tree) []relaxSite {
	var out []relaxSite
	for _, dir := range tr.dirs() {
		p := tr[dir]
		for _, f := range p.Files {
			local := map[string]bool{} // names the scenario import goes by in f
			for _, im := range f.Imports {
				path := strings.Trim(im.Path.Value, `"`)
				if importDir(path) == relaxDir {
					name := path[strings.LastIndex(path, "/")+1:]
					if im.Name != nil {
						name = im.Name.Name // "_" never appears as a selector's X
					}
					local[name] = true
				}
			}
			for _, d := range f.Decls {
				fn := ""
				if fd, ok := d.(*ast.FuncDecl); ok {
					fn = fd.Name.Name
				}
				ast.Inspect(d, func(n ast.Node) bool {
					se, ok := n.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					if x, ok := se.X.(*ast.Ident); ok && se.Sel.Name == "RelaxCheck" && local[x.Name] {
						out = append(out, relaxSite{File: p.FileName(f), Func: fn, Line: p.Fset.Position(se.Pos()).Line})
					}
					return true
				})
			}
		}
	}
	return out
}

// checkRelaxCalls returns one message per problem: a site outside the allowlist, a stale entry, or a vacuous scan.
func checkRelaxCalls(nfiles int, found []relaxSite, allowed map[string]string) []string {
	if nfiles == 0 {
		return []string{"the scan saw 0 non-test .go files: the walk root is wrong and the check passes vacuously"}
	}
	var msgs []string
	seen := map[string]int{}
	for _, s := range found {
		seen[s.File+" "+s.Func]++
		if fn, ok := allowed[s.File]; !ok || fn != s.Func {
			msgs = append(msgs, s.File+":"+itoa(s.Line)+": "+relaxDir+".RelaxCheck in "+s.Func+" is outside the allowlist; use targets/raft.RelaxBounded (it applies the sweep bounds) or add a relaxAllowed entry with a reason")
		}
	}
	for f, fn := range allowed {
		switch {
		case seen[f+" "+fn] == 0:
			msgs = append(msgs, "allowlist entry no longer occurs; delete it: "+f+" "+fn)
		case seen[f+" "+fn] > 1:
			msgs = append(msgs, "allowed site hit "+itoa(seen[f+" "+fn])+" times, want exactly 1: "+f+" "+fn)
		}
	}
	return msgs
}

// TestRelaxCheckCallers checks the whole module: the two allowed sites and no others.
func TestRelaxCheckCallers(t *testing.T) {
	tr := loadTree(t, filepath.Join("..", ".."))
	nfiles := 0
	for _, p := range tr {
		nfiles += len(p.Files)
	}
	for _, m := range checkRelaxCalls(nfiles, relaxCalls(tr), relaxAllowed) {
		t.Error(m)
	}
}

// TestRelaxCheckScan runs the scan and matcher on testdata/relax: each planted
// bypass — other package, renamed import, method value, wrong function in the
// allowed file, doubled allowed call, package-scope var — fails, not passes.
func TestRelaxCheckScan(t *testing.T) {
	found := relaxCalls(loadTree(t, filepath.Join("testdata", "relax")))
	const msg = " is outside the allowlist; use targets/raft.RelaxBounded (it applies the sweep bounds) or add a relaxAllowed entry with a reason"
	want := []string{
		"sweep/sweep.go:8: " + relaxDir + ".RelaxCheck in " + msg,
		"sweep/sweep.go:10: " + relaxDir + ".RelaxCheck in Direct" + msg,
		"sweep/sweep.go:11: " + relaxDir + ".RelaxCheck in Aliased" + msg,
		"sweep/sweep.go:12: " + relaxDir + ".RelaxCheck in Value" + msg,
		"targets/raft/target.go:8: " + relaxDir + ".RelaxCheck in Other" + msg,
		"targets/raft/target.go:10: " + relaxDir + ".RelaxCheck in " + msg,
		"allowed site hit 2 times, want exactly 1: targets/raft/target.go RelaxBounded",
	}
	got := checkRelaxCalls(3, found, map[string]string{"targets/raft/target.go": "RelaxBounded"})
	if !reflect.DeepEqual(got, want) {
		t.Errorf("messages\n got: %q\nwant: %q", got, want)
	}
	if msgs := checkRelaxCalls(0, nil, nil); len(msgs) != 1 || !strings.Contains(msgs[0], "vacuously") {
		t.Errorf("empty scan: %q", msgs)
	}
}
