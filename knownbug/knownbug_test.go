package knownbug

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"go.escoza.com/mangosim/internal/exporttree"
)

// fixture is a small registry covering every Status, two targets and a
// divergent-capable Canon.
func fixture() Registry {
	return Registry{
		{ID: "a-root", Target: "nats", Sig: Signature{Class: "undelivered"},
			Canon: `^undelivered: .+ ack floor \d+`, Status: StatusKnown, Mask: "m1",
			Repro: Repro{Seed: 1}},
		{ID: "b-redeliv", Target: "nats", Sig: Signature{Class: "redelivery", Detail: `seq \d+`},
			Status: StatusKnown, Repro: Repro{Seed: 9}},
		{ID: "c-ours", Target: "nats", Sig: Signature{Class: "ours class"},
			Status: StatusOurs, Repro: Repro{Seed: 3}},
		{ID: "d-fixed", Target: "nats", Sig: Signature{Class: "fixed class"},
			Status: StatusFixedUpstream, Repro: Repro{Seed: 4}},
		{ID: "e-raft", Target: "raft", Sig: Signature{Class: "undelivered"},
			Status: StatusKnown, Repro: Repro{Seed: 5}},
	}
}

const (
	rootCanon = "undelivered: seq 5 not delivered, ack floor 7"
	rootOdd   = "undelivered: seq 5 vanished"
)

// TestRegistry proves the embedded registry loads and validates, and that
// every malformed registry fails closed.
func TestRegistry(t *testing.T) {
	r, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	// Rows are only appended (see Registry), so the pinned list is a prefix:
	// a new row at the end must not break this test. bugs.json's rows come
	// first; bugsHeld's follow (held_test.go pins them).
	wantIDs := []string{"raft-695"}
	if len(r) < len(wantIDs) {
		t.Fatalf("Load: %d rows, want at least %d", len(r), len(wantIDs))
	}
	for i, id := range wantIDs {
		if b := r[i]; b.ID != id {
			t.Errorf("row %d id %q, want %q (order is part of the contract)", i, b.ID, id)
		} else if b.Mask != "" || b.Rule != "" {
			t.Errorf("%s: Mask/Rule %q/%q, want none", b.ID, b.Mask, b.Rule)
		}
	}
	if got := r.For("raft"); len(got) != 1 || got[0].ID != "raft-695" {
		t.Errorf("For(raft) = %v", got)
	}
	if got := r.For("nope"); got != nil {
		t.Errorf("For(unknown target) = %v, want nil", got)
	}
	if got := r.Masks("raft"); got != nil {
		t.Errorf("Masks(raft) = %v, want none", got)
	}

	t.Run("canon matches the checker text", func(t *testing.T) {
		// A hand-written stand-in in the checker's format.
		b := byID(t, r, "raft-695")
		text := "log matching: entry (index 4, term 2) stored as a on n1 and b on n2"
		if !canonMatches(b, text) || !sigDetailMatches(b, text) {
			t.Errorf("raft-695: canon does not match %q", text)
		}
	})

	t.Run("validate with all checks passing", func(t *testing.T) {
		if err := Validate(r, okChecks()); err != nil {
			t.Fatalf("Validate: %v", err)
		}
	})

	t.Run("validate reports each callback failure", func(t *testing.T) {
		tests := []struct {
			name string
			mod  func(*Checks)
			rows func(Registry) Registry
			want string
		}{
			{"unknown class", func(c *Checks) { c.ClassKnown = func(string, string) bool { return false } }, nil, "is not a class of target"},
			{"bad repro", func(c *Checks) { c.ParseRepro = func(string, []string) error { return errors.New("boom") } }, nil, "repro args: boom"},
			{"nil ClassKnown", func(c *Checks) { c.ClassKnown = nil }, nil, "no ClassKnown check"},
			{"nil ParseRepro", func(c *Checks) { c.ParseRepro = nil }, nil, "no ParseRepro check"},
			{"missing mask file", func(c *Checks) { c.MaskExists = func(string, string) bool { return false } },
				func(r Registry) Registry { r[0].Mask = "m"; return r }, "has no overlay file"},
			{"nil MaskExists with mask", func(c *Checks) { c.MaskExists = nil },
				func(r Registry) Registry { r[0].Mask = "m"; return r }, "no MaskExists check"},
			{"bad rule", func(c *Checks) { c.ParseRule = func(string) error { return errors.New("syntax") } },
				func(r Registry) Registry { r[0].Rule = "x"; return r }, "rule: syntax"},
			{"nil ParseRule with rule", func(c *Checks) { c.ParseRule = nil },
				func(r Registry) Registry { r[0].Rule = "x"; return r }, "no ParseRule check"},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				rr := append(Registry(nil), r...)
				if tc.rows != nil {
					rr = tc.rows(rr)
				}
				c := okChecks()
				tc.mod(&c)
				err := Validate(rr, c)
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("Validate = %v, want error containing %q", err, tc.want)
				}
			})
		}
	})

	t.Run("validate runs the intrinsic checks", func(t *testing.T) {
		// A Registry built by hand never went through Parse, so Validate's own
		// call to Check is the only thing that catches these.
		dup := Registry{
			{ID: "x", Target: "nats", Sig: Signature{Class: "c"}, Status: StatusKnown, Repro: Repro{Seed: 1}},
			{ID: "x", Target: "nats", Sig: Signature{Class: "d"}, Status: StatusKnown, Repro: Repro{Seed: 2}},
		}
		if err := Validate(dup, okChecks()); err == nil || !strings.Contains(err.Error(), "duplicate") {
			t.Errorf("duplicate id: Validate = %v, want a duplicate error", err)
		}
		badStatus := Registry{{ID: "x", Target: "nats", Sig: Signature{Class: "c"}, Status: "maybe", Repro: Repro{Seed: 1}}}
		if err := Validate(badStatus, okChecks()); err == nil || !strings.Contains(err.Error(), "status") {
			t.Errorf("unknown status: Validate = %v, want a status error", err)
		}
		if err := Validate(nil, okChecks()); err == nil {
			t.Errorf("empty registry: Validate accepted it")
		}
		good := Registry{{ID: "x", Target: "nats", Sig: Signature{Class: "c"}, Status: StatusKnown, Repro: Repro{Seed: 1}}}
		if err := Validate(good, okChecks()); err != nil {
			t.Errorf("good hand-built registry: %v", err)
		}
	})

	t.Run("validate errors wrap the callback error", func(t *testing.T) {
		sentinel := errors.New("sentinel")
		c := okChecks()
		c.ParseRepro = func(string, []string) error { return sentinel }
		if err := Validate(r, c); !errors.Is(err, sentinel) {
			t.Errorf("Validate = %v, want it to wrap the callback error", err)
		}
		c = okChecks()
		c.ParseRule = func(string) error { return sentinel }
		rr := append(Registry(nil), r...)
		rr[0].Rule = "x"
		if err := Validate(rr, c); !errors.Is(err, sentinel) {
			t.Errorf("Validate = %v, want it to wrap the rule error", err)
		}
	})

	t.Run("unverified rows parse, validate and still match", func(t *testing.T) {
		row := `{"id":"x","target":"nats","sig":{"class":"c"},"canon":"","status":"known","unverified":true,"mask":"","rule":"","repro":{"seed":1,"args":[]},"upstream":""}`
		rr, err := Parse([]byte("[" + row + "]"))
		if err != nil || len(rr) != 1 || !rr[0].Unverified {
			t.Fatalf("Parse = %+v, %v; want one Unverified row", rr, err)
		}
		if err := Validate(rr, okChecks()); err != nil {
			t.Errorf("Validate rejected an unverified row: %v", err)
		}
		c := okChecks()
		c.ClassKnown = func(string, string) bool { return false }
		if err := Validate(rr, c); err == nil {
			t.Errorf("an unverified row must still need a known class")
		}
		if got := rr.Match("nats", runOf([]string{"c"}, []string{"c: x"})); len(got) != 1 {
			t.Errorf("unverified row does not match: %+v", got)
		}
		for _, b := range r {
			if b.Unverified {
				t.Errorf("%s: shipped row marked unverified; verify it from a real trace or say why", b.ID)
			}
		}
	})

	t.Run("fail closed on malformed data", func(t *testing.T) {
		row := `{"id":"x","target":"nats","sig":{"class":"c"},"canon":"","status":"known","mask":"","rule":"","repro":{"seed":1,"args":[]},"upstream":""}`
		if _, err := Parse([]byte("[" + row + "]")); err != nil {
			t.Fatalf("baseline row rejected: %v", err)
		}
		bad := map[string]string{
			"empty input":      ``,
			"empty array":      `[]`,
			"null":             `null`,
			"not json":         `[{`,
			"trailing data":    `[` + row + `] x`,
			"unknown field":    `[` + strings.Replace(row, `"rule":""`, `"rule":"","bogus":1`, 1) + `]`,
			"unknown status":   `[` + strings.Replace(row, `"known"`, `"maybe"`, 1) + `]`,
			"empty status":     `[` + strings.Replace(row, `"known"`, `""`, 1) + `]`,
			"unknown target":   `[` + strings.Replace(row, `"nats"`, `"etcd"`, 1) + `]`,
			"empty class":      `[` + strings.Replace(row, `"class":"c"`, `"class":""`, 1) + `]`,
			"bad canon":        `[` + strings.Replace(row, `"canon":""`, `"canon":"("`, 1) + `]`,
			"bad sig detail":   `[` + strings.Replace(row, `"class":"c"`, `"class":"c","detail":"["`, 1) + `]`,
			"seed zero":        `[` + strings.Replace(row, `"seed":1`, `"seed":0`, 1) + `]`,
			"missing seed":     `[` + strings.Replace(row, `"seed":1,`, ``, 1) + `]`,
			"bad id":           `[` + strings.Replace(row, `"id":"x"`, `"id":"X y"`, 1) + `]`,
			"duplicate id":     `[` + row + `,` + row + `]`,
			"bad mask name":    `[` + strings.Replace(row, `"mask":""`, `"mask":"a/b"`, 1) + `]`,
			"upstream not url": `[` + strings.Replace(row, `"upstream":""`, `"upstream":"issue 5"`, 1) + `]`,
			"upstream http":    `[` + strings.Replace(row, `"upstream":""`, `"upstream":"http://x.org/1"`, 1) + `]`,
		}
		for name, data := range bad {
			if _, err := Parse([]byte(data)); err == nil {
				t.Errorf("%s: Parse accepted %s", name, data)
			}
		}
		good := `[` + strings.Replace(row, `"upstream":""`, `"upstream":"https://github.com/o/r/issues/1"`, 1) + `]`
		if _, err := Parse([]byte(good)); err != nil {
			t.Errorf("https upstream rejected: %v", err)
		}
	})

	t.Run("Masks lists known rows once", func(t *testing.T) {
		rr := fixture()
		rr[1].Mask = "m1" // duplicate name on another known row
		rr[2].Mask = "ours_mask"
		rr[3].Mask = "fixed_mask"
		if got, want := rr.Masks("nats"), []string{"m1"}; !reflect.DeepEqual(got, want) {
			t.Errorf("Masks(nats) = %v, want %v (known rows only, deduplicated)", got, want)
		}
		if got := rr.Masks("raft"); got != nil {
			t.Errorf("Masks(raft) = %v", got)
		}
	})

	t.Run("tables are well formed", func(t *testing.T) {
		for name, tab := range map[string][]Entry{"Statuses": Statuses, "States": States, "Reasons": Reasons} {
			seen := map[string]bool{}
			for _, e := range tab {
				if e.Name == "" || e.Doc == "" || seen[e.Name] {
					t.Errorf("%s: bad or duplicate entry %+v", name, e)
				}
				seen[e.Name] = true
			}
		}
		seen := map[string]bool{}
		for _, e := range Targets {
			if e.Name == "" || e.Doc == "" || e.Judge == "" || seen[e.Name] {
				t.Errorf("Targets: bad or duplicate entry %+v", e)
			}
			seen[e.Name] = true
		}
	})
}

// TestMatchStates walks a candidate through every state.
func TestMatchStates(t *testing.T) {
	r := fixture()

	t.Run("candidate", func(t *testing.T) {
		got := r.Match("nats", runOf([]string{"undelivered"}, []string{rootCanon}))
		want := []Candidate{{ID: "a-root", Classes: []string{"undelivered"}, State: StateCandidate}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Match = %+v, want %+v", got, want)
		}
	})

	t.Run("confirmed", func(t *testing.T) {
		c := r.Match("nats", runOf([]string{"undelivered"}, []string{rootCanon}))[0].Resolve(true, "")
		if c.State != StateConfirmed || c.Reason != "" || c.Divergent {
			t.Fatalf("got %+v", c)
		}
	})

	t.Run("confirmed-divergent", func(t *testing.T) {
		cs := r.Match("nats", runOf([]string{"undelivered"}, []string{rootOdd}))
		if len(cs) != 1 || !cs[0].Divergent || cs[0].State != StateCandidate {
			t.Fatalf("Match = %+v, want one divergent candidate", cs)
		}
		c := cs[0].Resolve(true, "")
		if c.State != StateConfirmedDivergent || c.Reason != "" {
			t.Fatalf("got %+v", c)
		}
	})

	t.Run("unconfirmed", func(t *testing.T) {
		c := r.Match("nats", runOf([]string{"undelivered"}, []string{rootCanon}))[0].Resolve(false, ReasonSurvivedMask)
		if c.State != StateUnconfirmed || c.Reason != ReasonSurvivedMask {
			t.Fatalf("got %+v", c)
		}
	})

	t.Run("unconfirmed divergent keeps the divergent reason", func(t *testing.T) {
		c := r.Match("nats", runOf([]string{"undelivered"}, []string{rootOdd}))[0].Resolve(false, ReasonSurvivedMask)
		if c.State != StateUnconfirmed || c.Reason != ReasonDivergent {
			t.Fatalf("got %+v", c)
		}
	})

	t.Run("resolve fails closed", func(t *testing.T) {
		cand := r.Match("nats", runOf([]string{"undelivered"}, []string{rootCanon}))[0]
		mustPanic(t, "unknown reason", func() { cand.Resolve(false, "whatever") })
		mustPanic(t, "empty reason", func() { cand.Resolve(false, "") })
		done := cand.Resolve(true, "")
		mustPanic(t, "already resolved", func() { done.Resolve(true, "") })
	})

	t.Run("every Reason resolves", func(t *testing.T) {
		for _, e := range Reasons {
			c := r.Match("nats", runOf([]string{"undelivered"}, []string{rootCanon}))[0].Resolve(false, Reason(e.Name))
			if c.State != StateUnconfirmed || string(c.Reason) != e.Name {
				t.Errorf("reason %s: got %+v", e.Name, c)
			}
		}
	})

	t.Run("sig detail narrows the match", func(t *testing.T) {
		if got := r.Match("nats", runOf([]string{"redelivery"}, []string{"redelivery: seq 4"})); len(got) != 1 || got[0].ID != "b-redeliv" {
			t.Errorf("matching detail: %+v", got)
		}
		if got := r.Match("nats", runOf([]string{"redelivery"}, []string{"redelivery: no number"})); got != nil {
			t.Errorf("non-matching Sig.Detail made a candidate: %+v", got)
		}
	})

	t.Run("a row without Canon is never divergent", func(t *testing.T) {
		got := r.Match("nats", runOf([]string{"redelivery"}, []string{"redelivery: seq 4"}))
		if got[0].Divergent {
			t.Errorf("Divergent with empty Canon: %+v", got[0])
		}
	})

	t.Run("target scopes the rows", func(t *testing.T) {
		if got := r.Match("raft", runOf([]string{"undelivered"}, []string{rootCanon})); len(got) != 1 || got[0].ID != "e-raft" {
			t.Errorf("raft: %+v", got)
		}
		if got := r.Match("raft", runOf([]string{"fixed class"}, []string{"x"})); got != nil {
			t.Errorf("nats row matched a raft seed: %+v", got)
		}
		if got := r.Match("", runOf([]string{"undelivered"}, []string{rootCanon})); got != nil {
			t.Errorf("empty target matched: %+v", got)
		}
	})

	t.Run("fixed-upstream rows are candidates", func(t *testing.T) {
		got := r.Match("nats", runOf([]string{"fixed class"}, []string{"x"}))
		if len(got) != 1 || got[0].ID != "d-fixed" {
			t.Errorf("got %+v", got)
		}
	})

	t.Run("ours rows are never candidates", func(t *testing.T) {
		if got := r.Match("nats", runOf([]string{"ours class"}, []string{"x"})); got != nil {
			t.Errorf("ours row became a candidate: %+v", got)
		}
		if got := r.Match("nats", runOf([]string{"undelivered", "ours class"}, []string{rootCanon, "x"})); got != nil {
			t.Errorf("known beside ours became a candidate: %+v", got)
		}
	})

	t.Run("an ours row narrowing a known class kills the seed", func(t *testing.T) {
		// Same target and class as a-root, listed after it, with a Detail:
		// the realistic way an ours row is added. Every matching row counts,
		// not just the first.
		rr := append(fixture(), Bug{ID: "f-ours-narrow", Target: "nats",
			Sig: Signature{Class: "undelivered", Detail: `ack floor 7`}, Status: StatusOurs, Repro: Repro{Seed: 6}})
		if got := rr.Match("nats", runOf([]string{"undelivered"}, []string{rootCanon})); got != nil {
			t.Errorf("ours row behind a known row was ignored: %+v", got)
		}
		// The ours row does not apply to a line outside its Detail.
		if got := rr.Match("nats", runOf([]string{"undelivered"}, []string{"undelivered: 5(x) ack floor 9"})); len(got) != 1 || got[0].ID != "a-root" {
			t.Errorf("ours row with a non-matching Detail changed the result: %+v", got)
		}
		// Listed before the known row it must behave the same.
		rev := Registry{rr[5], rr[0]}
		if got := rev.Match("nats", runOf([]string{"undelivered"}, []string{rootCanon})); got != nil {
			t.Errorf("ours row before a known row was ignored: %+v", got)
		}
	})

	t.Run("divergence covers every violation, in any order", func(t *testing.T) {
		for name, details := range map[string][]string{
			"odd last":  {rootCanon, rootOdd},
			"odd first": {rootOdd, rootCanon},
			"odd only":  {rootOdd},
		} {
			classes := make([]string, len(details))
			for i := range classes {
				classes[i] = "undelivered"
			}
			got := r.Match("nats", runOf(classes, details))
			if len(got) != 1 || !got[0].Divergent {
				t.Fatalf("%s: Match = %+v, want one divergent candidate", name, got)
			}
			if c := got[0].Resolve(true, ""); c.State != StateConfirmedDivergent {
				t.Errorf("%s: resolved to %s, want %s", name, c.State, StateConfirmedDivergent)
			}
		}
		got := r.Match("nats", runOf([]string{"undelivered", "undelivered"}, []string{rootCanon, rootCanon}))
		if len(got) != 1 || got[0].Divergent {
			t.Errorf("all canonical: %+v, want one non-divergent candidate", got)
		}
	})

	t.Run("fail closed on empty or ragged input", func(t *testing.T) {
		for name, run := range map[string]Run{
			"zero run":         {},
			"no violations":    {FirstFault: -1},
			"empty violations": {Violations: []Violation{}, FirstFault: -1},
			"empty class":      {Violations: []Violation{{Text: rootCanon, At: -1}}, FirstFault: -1},
		} {
			if got := r.Match("nats", run); got != nil {
				t.Errorf("%s: %+v", name, got)
			}
		}
		if got := (Registry(nil)).Match("nats", runOf([]string{"undelivered"}, []string{"x"})); got != nil {
			t.Errorf("empty registry matched: %+v", got)
		}
	})

	t.Run("a broken pattern never makes a violation known", func(t *testing.T) {
		rr := Registry{{ID: "bad", Target: "nats", Sig: Signature{Class: "c", Detail: "["}, Status: StatusKnown, Repro: Repro{Seed: 1}}}
		if got := rr.Match("nats", runOf([]string{"c"}, []string{"anything"})); got != nil {
			t.Errorf("uncompilable Sig.Detail matched: %+v", got)
		}
		rr = Registry{{ID: "bad", Target: "nats", Sig: Signature{Class: "c"}, Canon: "(", Status: StatusKnown, Repro: Repro{Seed: 1}}}
		got := rr.Match("nats", runOf([]string{"c"}, []string{"anything"}))
		if len(got) != 1 || !got[0].Divergent {
			t.Errorf("uncompilable Canon must read as divergent: %+v", got)
		}
	})

	t.Run("one row covering several violations is one candidate", func(t *testing.T) {
		got := r.Match("nats", runOf([]string{"undelivered", "undelivered"}, []string{rootCanon, rootOdd}))
		want := []Candidate{{ID: "a-root", Classes: []string{"undelivered"}, Divergent: true, State: StateCandidate}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %+v, want %+v", got, want)
		}
	})

	t.Run("candidates come in registry order", func(t *testing.T) {
		got := r.Match("nats", runOf([]string{"redelivery", "undelivered"}, []string{"seq 1", rootCanon}))
		if len(got) != 2 || got[0].ID != "a-root" || got[1].ID != "b-redeliv" {
			t.Errorf("got %+v", got)
		}
	})
}

// TestMatchKnownPlusNewIsNew is the soundness property of the masking plan: a
// seed with one known class and one unmatched class is a new bug, so the known
// one cannot hide it.
func TestMatchKnownPlusNewIsNew(t *testing.T) {
	r := fixture()
	if got := r.Match("nats", runOf([]string{"undelivered"}, []string{rootCanon})); len(got) != 1 {
		t.Fatalf("precondition: the known class alone must match, got %+v", got)
	}
	for name, in := range map[string][2][]string{
		"known then new": {{"undelivered", "brand new class"}, {rootCanon, "x"}},
		"new then known": {{"brand new class", "undelivered"}, {"x", rootCanon}},
		"known, new, known": {{"undelivered", "brand new class", "redelivery"},
			{rootCanon, "x", "seq 1"}},
		"known class, detail outside Sig.Detail": {{"redelivery", "redelivery"}, {"seq 1", "no digits"}},
	} {
		if got := r.Match("nats", runOf(in[0], in[1])); got != nil {
			t.Errorf("%s: %+v, want no candidate (the seed is new)", name, got)
		}
	}
	// Two different known rows together are still all known.
	got := r.Match("nats", runOf([]string{"undelivered", "redelivery"}, []string{rootCanon, "seq 1"}))
	if len(got) != 2 {
		t.Errorf("two known rows: %+v", got)
	}
}

// runOf is a Run of violations with no recorded time, in a run with no
// faults: the shape of a judge that rows without PreFault or Consequences
// see.
func runOf(classes, texts []string) Run {
	r := Run{FirstFault: -1}
	for i, c := range classes {
		text := ""
		if i < len(texts) {
			text = texts[i]
		}
		r.Violations = append(r.Violations, Violation{Class: c, Text: text, At: -1})
	}
	return r
}

func byID(t *testing.T, r Registry, id string) Bug {
	t.Helper()
	for _, b := range r {
		if b.ID == id {
			return b
		}
	}
	t.Fatalf("no row %q", id)
	return Bug{}
}

func okChecks() Checks {
	return Checks{
		ClassKnown: func(string, string) bool { return true },
		MaskExists: func(string, string) bool { return true },
		ParseRule:  func(string) error { return nil },
		ParseRepro: func(string, []string) error { return nil },
	}
}

func mustPanic(t *testing.T, what string, f func()) {
	t.Helper()
	defer func() {
		if r := recover(); r != ErrResolve {
			t.Errorf("%s: recovered %v, want ErrResolve", what, r)
		}
	}()
	f()
}

// noAdapterTest lists the targets with no adapters/<target>/scenario module:
// raft is validated by the host callbacks in this module. Allowlist: any other
// target needs an adapter test.
var noAdapterTest = map[string]bool{"raft": true}

// missingAdapterTests returns the targets of r whose
// adapters/<target>/scenario/knownbug_test.go (targets/<target>/knownbug_test.go
// for a registry target) under root is missing or does
// not call knownbug.Validate. Each adapter is a separate Go module, so
// `go test ./...` here does not run its test; this keeps it from being deleted
// unnoticed.
func missingAdapterTests(root string, r Registry) []string {
	var missing []string
	seen := map[string]bool{}
	for _, b := range r {
		if seen[b.Target] || noAdapterTest[b.Target] {
			continue
		}
		seen[b.Target] = true
		// A registry target (targets/<target>, refactor step 6) holds its test in
		// its own package dir, in the root module; an adapter in its scenario dir.
		p := filepath.Join(root, "adapters", b.Target, "scenario", "knownbug_test.go")
		if st, err := os.Stat(filepath.Join(root, "targets", b.Target)); err == nil && st.IsDir() {
			p = filepath.Join(root, "targets", b.Target, "knownbug_test.go")
		}
		src, err := os.ReadFile(p)
		if err != nil || !strings.Contains(string(src), "knownbug.Validate(") {
			missing = append(missing, b.Target)
		}
	}
	return missing
}

// shippedRegistry returns the rows of r whose target root holds, as
// adapters/<target> or targets/<target>. Only the export tree calls it: the
// export leaves out some adapters (scripts/export-deny.txt), so a target
// absent there is unshipped, while in the private tree its test is missing.
func shippedRegistry(root string, r Registry) Registry {
	var kept Registry
	for _, b := range r {
		for _, d := range []string{"adapters", "targets"} {
			if _, err := os.Lstat(filepath.Join(root, d, b.Target)); err == nil {
				kept = append(kept, b)
				break
			}
		}
	}
	return kept
}

// TestLoadFS proves load's merge of bugs.json and bugsHeld fails closed:
// with no held file it loads the public rows (the export's shape); with one,
// the held rows follow the public ones; a malformed, empty or invalid held
// file, or an ID in both files, is an error and never a public-rows-only or
// partial registry.
func TestLoadFS(t *testing.T) {
	row := func(id string, seed int) string {
		return fmt.Sprintf(`{"id": %q, "target": "raft", "sig": {"class": "log matching"}, "status": "known", "repro": {"seed": %d}}`, id, seed)
	}
	arr := func(rows ...string) *fstest.MapFile {
		return &fstest.MapFile{Data: []byte("[" + strings.Join(rows, ",") + "]")}
	}
	pub := arr(row("p-one", 1), row("p-two", 2))
	tests := []struct {
		name    string
		fsys    fstest.MapFS
		wantIDs []string // nil: want an error
		wantErr string
	}{
		{"held absent", fstest.MapFS{"bugs.json": pub}, []string{"p-one", "p-two"}, ""},
		{"held rows follow", fstest.MapFS{"bugs.json": pub, bugsHeld: arr(row("h-one", 3), row("h-two", 4))},
			[]string{"p-one", "p-two", "h-one", "h-two"}, ""},
		{"duplicate id across files", fstest.MapFS{"bugs.json": pub, bugsHeld: arr(row("h-one", 3), row("p-two", 4))},
			nil, `duplicate id "p-two"`},
		{"held malformed", fstest.MapFS{"bugs.json": pub, bugsHeld: {Data: []byte(`[{"id": "h-one",`)}},
			nil, bugsHeld + ": knownbug: parse"},
		{"held unknown field", fstest.MapFS{"bugs.json": pub, bugsHeld: {Data: []byte(`[{"id": "h-one", "nope": 1}]`)}},
			nil, bugsHeld + ": knownbug: parse"},
		{"held invalid row", fstest.MapFS{"bugs.json": pub, bugsHeld: arr(`{"id": "h-one", "target": "nope", "sig": {"class": "c"}, "status": "known", "repro": {"seed": 3}}`)},
			nil, `unknown target "nope"`},
		{"held empty", fstest.MapFS{"bugs.json": pub, bugsHeld: arr()}, nil, "empty registry"},
		{"held is a directory", fstest.MapFS{"bugs.json": pub, bugsHeld + "/x": {}}, nil, "knownbug: "},
		{"public absent", fstest.MapFS{bugsHeld: arr(row("h-one", 3))}, nil, "bugs.json"},
		{"public malformed", fstest.MapFS{"bugs.json": {Data: []byte(`[`)}, bugsHeld: arr(row("h-one", 3))}, nil, "knownbug: parse"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r, err := load(tc.fsys)
			if tc.wantIDs == nil {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("load = %d rows, err %v; want an error containing %q", len(r), err, tc.wantErr)
				}
				if r != nil {
					t.Errorf("load returned %d rows with its error, want none", len(r))
				}
				return
			}
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			var ids []string
			for _, b := range r {
				ids = append(ids, b.ID)
			}
			if !slices.Equal(ids, tc.wantIDs) {
				t.Errorf("load ids %v, want %v", ids, tc.wantIDs)
			}
		})
	}
}

// TestShippedRegistry: shippedRegistry keeps a row whose target root holds
// as adapters/<target> or as targets/<target>, and drops the others (the
// first and the last row are absent).
func TestShippedRegistry(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"adapters/a", "targets/b"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r := Registry{{Target: "gone"}, {Target: "a"}, {Target: "b"}, {Target: "gone2"}}
	if got, want := shippedRegistry(root, r), (Registry{{Target: "a"}, {Target: "b"}}); !reflect.DeepEqual(got, want) {
		t.Errorf("shippedRegistry = %v, want %v", got, want)
	}
}

// Every non-raft target in the registry has an adapter test that validates its
// rows. The nats one is run by hand: cd adapters/nats && go test ./...
func TestAdapterRegistryTestsExist(t *testing.T) {
	r, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if exporttree.Exported(t) {
		r = shippedRegistry("..", r)
	}
	if m := missingAdapterTests("..", r); len(m) != 0 {
		t.Errorf("targets with no adapters/<target>/scenario/knownbug_test.go calling knownbug.Validate: %v", m)
	}
	// The check fails when the file is absent or lacks Validate, and passes when present.
	dir := t.TempDir()
	sc := filepath.Join(dir, "adapters", "nats", "scenario")
	if err := os.MkdirAll(sc, 0o755); err != nil {
		t.Fatal(err)
	}
	nats := Registry{{ID: "x", Target: "nats"}}
	if m := missingAdapterTests(dir, nats); len(m) != 1 {
		t.Errorf("absent file: missing %v, want [nats]", m)
	}
	f := filepath.Join(sc, "knownbug_test.go")
	if err := os.WriteFile(f, []byte("package scenario\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if m := missingAdapterTests(dir, nats); len(m) != 1 {
		t.Errorf("file without Validate: missing %v, want [nats]", m)
	}
	if err := os.WriteFile(f, []byte("package scenario\nvar _ = knownbug.Validate(r, c)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if m := missingAdapterTests(dir, nats); len(m) != 0 {
		t.Errorf("good file: missing %v, want none", m)
	}
	// A registry target (a targets/<target> dir) is held to its own
	// targets/<target>/knownbug_test.go, never skipped: absent, without
	// Validate, then good.
	tg := filepath.Join(dir, "targets", "pebble")
	if err := os.MkdirAll(tg, 0o755); err != nil {
		t.Fatal(err)
	}
	peb := Registry{{ID: "y", Target: "pebble"}}
	if m := missingAdapterTests(dir, peb); !slices.Equal(m, []string{"pebble"}) {
		t.Errorf("registry target, absent file: missing %v, want [pebble]", m)
	}
	f = filepath.Join(tg, "knownbug_test.go")
	if err := os.WriteFile(f, []byte("package pebble\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if m := missingAdapterTests(dir, peb); !slices.Equal(m, []string{"pebble"}) {
		t.Errorf("registry target, file without Validate: missing %v, want [pebble]", m)
	}
	if err := os.WriteFile(f, []byte("package pebble\nvar _ = knownbug.Validate(r, c)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if m := missingAdapterTests(dir, peb); len(m) != 0 {
		t.Errorf("registry target, good file: missing %v, want none", m)
	}
}
