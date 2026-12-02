package codecheck

// guestOut sink pin (a codecheck test, not a code-of-code rule; plan
// mangosim-020-test-json PR C): a guest's lines as written are
// test2json-framed (^V, ^O, ^N, ^[) whenever the run passed
// -test.v=test2json, and only go test -json's own test2json may see them.
// cmd/mangosim's guestOut is a struct so no []string sink takes them by
// accident, its Format prints the plain lines for every fmt verb, and its
// lines sit behind a func so fmt's reflection (an unexported holder field,
// %p, a bad verb on a holder) prints an address, never the bytes
// (TestGuestOutNoMarkerBytes proves that). The ways past it are its get
// field, its asWritten() method and its framed() method (get and
// asWritten() are used only in its own file,
// classification; framed only at the allowlisted print sink), and a print of
// the value itself: the outcome's Out field and the execRecord's rawOut field
// are read only at the sites of guestOutReads, an exact count each, so a new
// fmt print of either, or a print of rawOut instead of framed(), changes a
// count and fails. With the lines behind a func a print of the value is no
// longer a leak by reflection, so guestOutReads is now a second line of
// defence there; it still kills a print through the Format path of a value
// held in an exported field, and it is kept.

import (
	"go/ast"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	guestOutDir  = "cmd/mangosim"
	guestOutFile = "cmd/mangosim/exec_classify.go" // declares guestOut; the only file that may read .get or call asWritten()
)

// guestOutFramed is the complete allowlist of framed() sites: file ->
// enclosing function, each hit exactly once.
var guestOutFramed = map[string]string{
	"cmd/mangosim/exec_report.go": "report", // go test -json: its test2json reads the frames (execPlan.json)
}

// guestOutReads is the complete allowlist of reads of a guestOut value
// itself: "<selector> <file> <enclosing function>" -> the number of selectors
// there. Each site is the outcome's Out field or the execRecord's rawOut
// field; a site not listed, or a count that moved, fails.
var guestOutReads = map[string]int{
	"Out cmd/mangosim/exec_classify.go runErrOutcome": 1, // o.Out = the watchdog's lines
	"Out cmd/mangosim/exec_run.go runOne":             2, // oc.Out.plain() and oc.Out into the record
	"rawOut cmd/mangosim/exec_report.go report":       1, // .framed(): go test -json
	"Out cmd/mangosim/report.go reportWrite":          1, // oc.Out.plain()
	"Out cmd/mangosim/exec_shrink.go failKey":         1, // oc.Out.plain()
}

// guestOutSite is one .get, .asWritten, .framed, .Out or .rawOut selector in a
// non-test file of guestOutDir.
type guestOutSite struct {
	File string // slash path relative to the walk root
	Func string // enclosing top-level function; "" at package scope
	Sel  string // "get", "asWritten", "framed", "Out" or "rawOut"
	Line int    // 1-based line of the selector, for messages
}

// guestOutSites returns every .get selector, called or not (the field that
// holds the lines; no other type in guestOutDir has a get, so one that
// does fails closed), every .asWritten and .framed selector
// (called or a method value), and every .Out and .rawOut selector (the two
// fields that hold a guestOut) in guestOutDir's non-test files, and whether
// guestOutFile declares type guestOut (a rename would leave the check pinning
// nothing).
func guestOutSites(tr tree) (sites []guestOutSite, declared bool, nfiles int) {
	p := tr[guestOutDir]
	if p == nil {
		return nil, false, 0
	}
	for _, f := range p.Files {
		name := p.FileName(f)
		nfiles++
		for _, d := range f.Decls {
			fn := ""
			switch d := d.(type) {
			case *ast.FuncDecl:
				fn = d.Name.Name
			case *ast.GenDecl:
				for _, s := range d.Specs {
					if ts, ok := s.(*ast.TypeSpec); ok && ts.Name.Name == "guestOut" && name == guestOutFile {
						declared = true
					}
				}
			}
			ast.Inspect(d, func(n ast.Node) bool {
				se, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if se.Sel.Name == "get" || se.Sel.Name == "asWritten" || se.Sel.Name == "framed" || se.Sel.Name == "Out" || se.Sel.Name == "rawOut" {
					sites = append(sites, guestOutSite{File: name, Func: fn, Sel: se.Sel.Name, Line: p.Fset.Position(se.Pos()).Line})
				}
				return true
			})
		}
	}
	return sites, declared, nfiles
}

// checkGuestOut returns one message per problem: a vacuous scan, a missing
// guestOut declaration, a .get read outside guestOutFile, a framed site
// outside the allowlist, an allowlist entry hit zero or several times, and an
// Out or rawOut read count that differs from reads (a site not listed counts
// as want 0).
func checkGuestOut(sites []guestOutSite, declared bool, nfiles int, allowed map[string]string, reads map[string]int) []string {
	if nfiles == 0 {
		return []string{"the scan saw 0 non-test .go files in " + guestOutDir + ": the walk root is wrong and the check passes vacuously"}
	}
	var msgs []string
	if !declared {
		msgs = append(msgs, "type guestOut is not declared in "+guestOutFile+": the check pins nothing; update guestOutFile")
	}
	seen := map[string]int{}
	readSeen := map[string]int{}
	for _, s := range sites {
		at := s.File + ":" + strconv.Itoa(s.Line) + ": "
		switch {
		case s.Sel == "get" && s.File != guestOutFile:
			msgs = append(msgs, at+".get read in "+s.Func+" outside "+guestOutFile+": a sink takes guestOut.plain(), or framed() for go test -json")
		case s.Sel == "asWritten" && s.File != guestOutFile:
			msgs = append(msgs, at+".asWritten() called in "+s.Func+" outside "+guestOutFile+": a sink takes guestOut.plain(), or framed() for go test -json")
		case s.Sel == "Out" || s.Sel == "rawOut":
			readSeen[s.Sel+" "+s.File+" "+s.Func]++
		case s.Sel == "framed":
			seen[s.File+" "+s.Func]++
			if fn, ok := allowed[s.File]; !ok || fn != s.Func {
				msgs = append(msgs, at+"framed() in "+s.Func+" is outside the allowlist: framed lines reach only go test -json; use plain(), or add a guestOutFramed entry with a reason")
			}
		}
	}
	for _, f := range slices.Sorted(maps.Keys(allowed)) {
		fn := allowed[f]
		if n := seen[f+" "+fn]; n != 1 {
			msgs = append(msgs, "guestOutFramed entry hit "+strconv.Itoa(n)+" times, want exactly 1: "+f+" "+fn)
		}
	}
	keys := map[string]bool{}
	for k := range reads {
		keys[k] = true
	}
	for k := range readSeen {
		keys[k] = true
	}
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		if got, want := readSeen[k], reads[k]; got != want {
			msgs = append(msgs, "guestOut value read "+k+" hit "+strconv.Itoa(got)+" times, want "+strconv.Itoa(want)+": a guestOut prints only through plain() (or framed() at the allowlisted sink); update guestOutReads with a reason if the new read is one")
		}
	}
	return msgs
}

// TestGuestOutSinks checks cmd/mangosim: .get only in exec_classify.go,
// framed() only at the allowlisted sink, and the reads of the Out and rawOut
// fields exactly the allowlisted ones.
func TestGuestOutSinks(t *testing.T) {
	sites, declared, n := guestOutSites(loadTree(t, filepath.Join("..", "..")))
	for _, m := range checkGuestOut(sites, declared, n, guestOutFramed, guestOutReads) {
		t.Error(m)
	}
}

// TestGuestOutScan runs the scan and the check on testdata/guestout: a .get
// field read and a .get() call in another file, an asWritten() call in another file, a framed() call in another file, a framed method
// value, framed() in the wrong function of the allowed file and a second
// call in the allowed function fail; .get() in exec_classify.go passes. Out and rawOut reads: a count that matches
// passes, a read in an unlisted function (want 0), one more than listed and a
// listed site that is gone (want 1, got 0) fail. A tree that declares guestOut in another file
// (testdata/guestoutmoved) and an empty scan fail.
func TestGuestOutScan(t *testing.T) {
	sites, declared, n := guestOutSites(loadTree(t, filepath.Join("testdata", "guestout")))
	reads := map[string]int{
		"Out cmd/mangosim/exec_classify.go hold":  1, // hit once: passes
		"Out cmd/mangosim/gone.go gone":           1, // hit zero times
		"rawOut cmd/mangosim/exec_report.go show": 1, // hit twice
	}
	got := checkGuestOut(sites, declared, n, map[string]string{"cmd/mangosim/exec_report.go": "report", "cmd/mangosim/gone.go": "gone"}, reads)
	const readTail = ": a guestOut prints only through plain() (or framed() at the allowlisted sink); update guestOutReads with a reason if the new read is one"
	want := []string{
		"cmd/mangosim/exec_report.go:9: framed() in other is outside the allowlist: framed lines reach only go test -json; use plain(), or add a guestOutFramed entry with a reason",
		"cmd/mangosim/other.go:8: .get read in leak outside cmd/mangosim/exec_classify.go: a sink takes guestOut.plain(), or framed() for go test -json",
		"cmd/mangosim/other.go:9: .get read in leak outside cmd/mangosim/exec_classify.go: a sink takes guestOut.plain(), or framed() for go test -json",
		"cmd/mangosim/other.go:10: framed() in leak is outside the allowlist: framed lines reach only go test -json; use plain(), or add a guestOutFramed entry with a reason",
		"cmd/mangosim/other.go:11: framed() in leak is outside the allowlist: framed lines reach only go test -json; use plain(), or add a guestOutFramed entry with a reason",
		"cmd/mangosim/other.go:22: .asWritten() called in leak3 outside cmd/mangosim/exec_classify.go: a sink takes guestOut.plain(), or framed() for go test -json",
		"guestOutFramed entry hit 2 times, want exactly 1: cmd/mangosim/exec_report.go report",
		"guestOutFramed entry hit 0 times, want exactly 1: cmd/mangosim/gone.go gone",
		"guestOut value read Out cmd/mangosim/gone.go gone hit 0 times, want 1" + readTail,
		"guestOut value read Out cmd/mangosim/other.go leak2 hit 1 times, want 0" + readTail,
		"guestOut value read rawOut cmd/mangosim/exec_report.go show hit 2 times, want 1" + readTail,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("messages\n got: %q\nwant: %q", got, want)
	}
	if !declared {
		t.Errorf("testdata/guestout declares guestOut in %s, the scan says it does not", guestOutFile)
	}
	// guestOut declared in another file only: stale.
	s2, d2, n2 := guestOutSites(loadTree(t, filepath.Join("testdata", "guestoutmoved")))
	if msgs := checkGuestOut(s2, d2, n2, nil, nil); d2 || len(msgs) != 1 || !strings.Contains(msgs[0], "type guestOut is not declared") {
		t.Errorf("guestOut moved out of %s: declared %v, %q", guestOutFile, d2, msgs)
	}
	if msgs := checkGuestOut(nil, true, 0, nil, nil); len(msgs) != 1 || !strings.Contains(msgs[0], "vacuously") {
		t.Errorf("empty scan: %q", msgs)
	}
}
