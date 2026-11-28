package artifactreg

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// good is a valid row; the table tests below break one field at a time.
func good() Artifact {
	return Artifact{
		ID: "pebble-1-x", Target: "pebble", Trace: "targets/pebble/testdata/x.txt.gz",
		Seed: 1, Faults: 4, Expect: ExpectClean, Cause: CauseCheckerStricter,
		Evidence: "triage.md bucket B", FixedBy: "#440",
	}
}

func marshal(t *testing.T, rows ...Artifact) []byte {
	t.Helper()
	b, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestLoad(t *testing.T) {
	r, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(r) == 0 {
		t.Fatal("empty registry")
	}
}

// consts returns the names of the string constants of type typ declared in
// artifactreg.go, parsed from source so a constant missing from its table
// fails (the pattern of checker.TestKitClassesComplete).
func consts(t *testing.T, typ string) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "artifactreg.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, s := range g.Specs {
			v := s.(*ast.ValueSpec)
			id, ok := v.Type.(*ast.Ident)
			if !ok || id.Name != typ {
				continue
			}
			for _, val := range v.Values {
				out = append(out, strings.Trim(val.(*ast.BasicLit).Value, `"`))
			}
		}
	}
	return out
}

func names(tab []Entry) []string {
	var out []string
	for _, e := range tab {
		out = append(out, e.Name)
	}
	return out
}

func TestTablesComplete(t *testing.T) {
	for _, c := range []struct {
		name string
		tab  []Entry
		typ  string
	}{{"Causes", Causes, "Cause"}, {"Expects", Expects, "Expect"}} {
		seen := map[string]bool{}
		for _, e := range c.tab {
			if e.Name == "" || e.Doc == "" {
				t.Errorf("%s: row %+v has an empty field", c.name, e)
			}
			if seen[e.Name] {
				t.Errorf("%s: duplicate %q", c.name, e.Name)
			}
			seen[e.Name] = true
		}
		want := consts(t, c.typ)
		if !slices.Equal(names(c.tab), want) {
			t.Errorf("%s = %v, constants of type %s in source order = %v", c.name, names(c.tab), c.typ, want)
		}
	}
	// TestCausesComplete (plan R1): the closed set the plan names.
	for _, must := range []string{"checker-stricter", "model-unlike-linux", "harness-failure", "harness-perturbed-schedule", "settle-time"} {
		if !hasName(Causes, must) {
			t.Errorf("Causes lacks %q", must)
		}
	}
	seen := map[string]bool{}
	for _, tg := range Targets {
		if tg.Name == "" || tg.Doc == "" || seen[tg.Name] || (tg.Dir != "adapters/"+tg.Name && tg.Dir != "targets/"+tg.Name) {
			t.Errorf("Targets: bad or duplicate row %+v", tg)
		}
		seen[tg.Name] = true
	}
}

// TestValidateRejectsBad: a registry never pins a violation (that is
// knownbug's job), so expect "bad" fails Validate with a message that says so.
func TestValidateRejectsBad(t *testing.T) {
	a := good()
	a.Expect = ExpectBad
	err := Validate(Registry{a})
	if err == nil || !strings.Contains(err.Error(), "knownbug") {
		t.Fatalf("Validate(expect bad) = %v, want an error naming knownbug", err)
	}
}

func TestParseRejects(t *testing.T) {
	mod := func(f func(*Artifact)) []byte {
		a := good()
		f(&a)
		return marshal(t, a)
	}
	dupA, dupB := good(), good()
	dupB.Trace = "targets/pebble/testdata/y.txt.gz"
	foundA, foundB := good(), good()
	foundA.FoundIn = &FoundIn{Job: "j", Seeds: 10, Flagged: 2, Tally: "t.md:1"}
	foundB.ID = "pebble-2-x"
	foundB.FoundIn = &FoundIn{Job: "j", Seeds: 10, Flagged: 3, Tally: "t.md:1"}
	citeA, citeB := good(), good()
	citeA.FoundIn = &FoundIn{Job: "j", Seeds: 10, Flagged: 1, Tally: "t.md:1"}
	citeB.ID, citeB.Trace, citeB.FoundIn = "pebble-2-x", "targets/pebble/testdata/y.txt.gz", citeA.FoundIn
	cases := []struct {
		name string
		data []byte
		want string // substring of the error
	}{
		{"empty input", nil, "parse"},
		{"not json", []byte("rows"), "parse"},
		{"not an array", []byte(`{}`), "parse"},
		{"empty array", []byte(`[]`), "empty registry"},
		{"trailing data", append(marshal(t, good()), []byte(` []`)...), "trailing data"},
		{"unknown field", []byte(`[{"id":"a","bogus":1}]`), "bogus"},
		{"bad id", mod(func(a *Artifact) { a.ID = "Pebble_1" }), "id must match"},
		{"empty id", mod(func(a *Artifact) { a.ID = "" }), "id must match"},
		{"duplicate id", marshal(t, dupA, dupB), "duplicate id"},
		{"unknown target", mod(func(a *Artifact) { a.Target = "etcd" }), "unknown target"},
		{"empty target", mod(func(a *Artifact) { a.Target = "" }), "unknown target"},
		{"unknown cause", mod(func(a *Artifact) { a.Cause = "bad-luck" }), "unknown cause"},
		{"empty cause", mod(func(a *Artifact) { a.Cause = "" }), "unknown cause"},
		{"unknown expect", mod(func(a *Artifact) { a.Expect = "inconclusive" }), "unknown expect"},
		{"empty expect", mod(func(a *Artifact) { a.Expect = "" }), "unknown expect"},
		{"expect bad", mod(func(a *Artifact) { a.Expect = ExpectBad }), "knownbug"},
		{"clean with reason", mod(func(a *Artifact) { a.Reason = "x" }), "no reason"},
		{"excused without reason", mod(func(a *Artifact) { a.Expect = ExpectExcused }), "needs a reason"},
		{"excused with blank reason", mod(func(a *Artifact) { a.Expect = ExpectExcused; a.Reason = "  " }), "needs a reason"},
		{"empty trace", mod(func(a *Artifact) { a.Trace = "" }), "trace is empty"},
		{"absolute trace", mod(func(a *Artifact) { a.Trace = "/targets/pebble/x" }), "clean relative"},
		{"dotdot trace", mod(func(a *Artifact) { a.Trace = "targets/pebble/../nats/x" }), "clean relative"},
		{"backslash trace", mod(func(a *Artifact) { a.Trace = `targets\pebble\x` }), "clean relative"},
		{"trace in another target", mod(func(a *Artifact) { a.Trace = "adapters/nats/testdata/x" }), "inside targets/pebble/"},
		{"trace under the old adapter dir", mod(func(a *Artifact) { a.Trace = "adapters/pebble/testdata/x" }), "inside targets/pebble/"},
		{"trace outside the target dir", mod(func(a *Artifact) { a.Trace = "testdata/x" }), "inside targets/pebble/"},
		{"negative seed", mod(func(a *Artifact) { a.Seed = -1 }), "negative"},
		{"negative faults", mod(func(a *Artifact) { a.Faults = -1 }), "negative"},
		{"empty evidence", mod(func(a *Artifact) { a.Evidence = " " }), "evidence is empty"},
		{"empty fixed_by", mod(func(a *Artifact) { a.FixedBy = "" }), "fixed_by"},
		{"fixed_by without #", mod(func(a *Artifact) { a.FixedBy = "440" }), "fixed_by"},
		{"fixed_by #0", mod(func(a *Artifact) { a.FixedBy = "#0" }), "fixed_by"},
		{"found_in empty job", mod(func(a *Artifact) { a.FoundIn = &FoundIn{Seeds: 10, Tally: "t.md:1"} }), "found_in"},
		{"found_in zero seeds", mod(func(a *Artifact) { a.FoundIn = &FoundIn{Job: "j", Tally: "t.md:1"} }), "found_in"},
		{"found_in flagged > seeds", mod(func(a *Artifact) { a.FoundIn = &FoundIn{Job: "j", Seeds: 2, Flagged: 3, Tally: "t.md:1"} }), "found_in"},
		{"found_in without tally", mod(func(a *Artifact) { a.FoundIn = &FoundIn{Job: "j", Seeds: 10, Flagged: 1} }), "no tally"},
		{"found_in blank tally", mod(func(a *Artifact) { a.FoundIn = &FoundIn{Job: "j", Seeds: 10, Flagged: 1, Tally: " "} }), "no tally"},
		{"more rows cite the job than it flagged", marshal(t, citeA, citeB), "flagged only 1"},
		{"found_in conflicting job", marshal(t, foundA, foundB), "differs from an earlier row"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, err := Parse(c.data)
			if err == nil {
				t.Fatalf("Parse accepted %s: %+v", c.data, r)
			}
			if r != nil {
				t.Errorf("Parse returned a partial registry with an error: %+v", r)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %q lacks %q", err, c.want)
			}
		})
	}
	// The accepted forms: a good clean row, an excused row, found_in shared
	// by two rows of one job.
	exc := good()
	exc.ID, exc.Expect, exc.Reason = "pebble-2-x", ExpectExcused, "fail-stopped"
	foundB.FoundIn = foundA.FoundIn
	citeB.FoundIn = &FoundIn{Job: "j", Seeds: 10, Flagged: 2, Tally: "t.md:1"}
	citeA.FoundIn = citeB.FoundIn
	for name, data := range map[string][]byte{
		"clean": marshal(t, good()), "excused": marshal(t, good(), exc), "shared job": marshal(t, foundA, foundB), "rows equal to flagged": marshal(t, citeA, citeB),
	} {
		if _, err := Parse(data); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestVerify(t *testing.T) {
	clean := good()
	exc := good()
	exc.Expect, exc.Reason = ExpectExcused, "fail-stopped on an injected disk error"
	bad := good()
	bad.Expect = ExpectBad
	unknown := good()
	unknown.Expect = "maybe"
	warn := []string{"server 0: fail-stopped on an injected disk error and did not come back"}
	cases := []struct {
		name  string
		a     Artifact
		viol  []string
		warns []string
		ok    bool
	}{
		{"clean, nothing", clean, nil, nil, true},
		{"clean, warning", clean, nil, warn, false},
		{"clean, violation", clean, []string{"lost ack"}, nil, false},
		{"excused, matching warning", exc, nil, warn, true},
		{"excused, second warning matches", exc, nil, append([]string{"other"}, warn...), true},
		{"excused, other warning", exc, nil, []string{"server 0: marker move"}, false},
		{"excused, no warning", exc, nil, nil, false},
		{"excused, violation beats a matching warning", exc, []string{"lost ack"}, warn, false},
		{"bad row", bad, nil, nil, false},
		{"unknown expect", unknown, nil, nil, false},
	}
	for _, c := range cases {
		err := Verify(c.a, c.viol, c.warns)
		if (err == nil) != c.ok {
			t.Errorf("%s: Verify = %v, want ok=%v", c.name, err, c.ok)
		}
	}
	// Fail closed: an excused row whose reason went empty matches nothing.
	empty := exc
	empty.Reason = ""
	if err := Verify(empty, nil, warn); err == nil {
		t.Error("excused row with an empty reason verified; strings.Contains(w, \"\") is always true")
	}
}

func TestShare(t *testing.T) {
	a, b, c := good(), good(), good()
	a.FoundIn = &FoundIn{Job: "j1", Seeds: 2000, Flagged: 4, Tally: "t.md:1"}
	b.ID, b.Cause, b.FoundIn = "pebble-2-x", CauseModelUnlikeLinux, &FoundIn{Job: "j1", Seeds: 2000, Flagged: 4, Tally: "t.md:1"}
	c.ID, c.Target, c.Trace = "nats-1-x", "nats", "adapters/nats/testdata/x"
	r := Registry{a, b, c}
	if err := Validate(r); err != nil {
		t.Fatal(err)
	}
	got := r.Share("pebble")
	if got.Entries != 2 || got.ByCause[CauseCheckerStricter] != 1 || got.ByCause[CauseModelUnlikeLinux] != 1 {
		t.Errorf("Share(pebble) = %+v", got)
	}
	if want := []JobShare{{"j1", 2000, 4, 2}}; !slices.Equal(got.Jobs, want) {
		t.Errorf("Jobs = %+v, want %+v", got.Jobs, want)
	}
	if got := r.Share("nats"); got.Entries != 1 || len(got.Jobs) != 0 {
		t.Errorf("Share(nats) = %+v", got)
	}
	if got := r.Share("paxi"); got.Entries != 0 || len(got.ByCause) != 0 {
		t.Errorf("Share(paxi) = %+v, want zero", got)
	}
}

// causeProblems returns what is wrong with the closed set of causes against
// the rows of r and the reservations: a cause with neither a row nor a
// reservation, a reservation without a reason, a reservation for a cause that
// has a row (stale) and a reservation for a name that is not a cause.
func causeProblems(r Registry, reserved map[Cause]string) []string {
	var out []string
	used := map[Cause]int{}
	for _, a := range r {
		used[a.Cause]++
	}
	for _, c := range Causes {
		why, res := reserved[Cause(c.Name)]
		switch {
		case res && strings.TrimSpace(why) == "":
			out = append(out, c.Name+": reserved without a reason")
		case res && used[Cause(c.Name)] > 0:
			out = append(out, c.Name+": reserved but a row uses it; remove the reservation")
		case !res && used[Cause(c.Name)] == 0:
			out = append(out, c.Name+": no row uses it and it is not reserved with a reason")
		}
	}
	for c := range reserved {
		if !hasName(Causes, string(c)) {
			out = append(out, string(c)+": reserved but not a cause")
		}
	}
	slices.Sort(out)
	return out
}

// TestCausesUsedOrReserved: every cause of the closed set has a row or a
// documented reservation, so no cause is a bare name with no meaning.
func TestCausesUsedOrReserved(t *testing.T) {
	r, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if p := causeProblems(r, Reserved); len(p) > 0 {
		t.Errorf("%s", strings.Join(p, "\n"))
	}
}

// TestCauseProblemsFixtures plants each fault once so a check that stopped
// checking fails here while the real registry stays green.
func TestCauseProblemsFixtures(t *testing.T) {
	var all []Artifact
	for i, c := range Causes {
		a := good()
		a.ID, a.Cause = "pebble-"+strconv.Itoa(i+1)+"-x", Cause(c.Name)
		all = append(all, a)
	}
	first := Cause(Causes[0].Name)
	cases := []struct {
		name     string
		rows     Registry
		reserved map[Cause]string
		want     string // substring of the single problem; "" = none
	}{
		{"all used", all, nil, ""},
		{"one reserved, no row", all[1:], map[Cause]string{first: "why"}, ""},
		{"unused, not reserved", all[1:], nil, Causes[0].Name + ": no row uses it"},
		{"reserved without reason", all[1:], map[Cause]string{first: " "}, "reserved without a reason"},
		{"stale reservation", all, map[Cause]string{first: "why"}, "remove the reservation"},
		{"reservation for a non-cause", all, map[Cause]string{"spec-class-1": "why"}, "not a cause"},
	}
	for _, c := range cases {
		got := causeProblems(c.rows, c.reserved)
		switch {
		case c.want == "" && len(got) != 0:
			t.Errorf("%s: unexpected problems: %v", c.name, got)
		case c.want != "" && (len(got) != 1 || !strings.Contains(got[0], c.want)):
			t.Errorf("%s: problems = %v, want one containing %q", c.name, got, c.want)
		}
	}
}
