package shard

import (
	"context"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
)

// classesTarget is fakeTarget with, on seed 2, two violations of two classes
// (given unsorted and with a duplicate) and, on seed 3, an inconclusive
// reason instead, so Run's record fill and Verdicts are pinned on every
// verdict kind at once.
type classesTarget struct {
	fakeTarget
}

func (t classesTarget) Run(seed uint64) (*Outcome, error) {
	o, err := t.fakeTarget.Run(seed)
	if err != nil {
		return nil, err
	}
	if seed == 2 {
		o.Bad, o.Trace = true, []byte("trace of 2\n")
		o.Violations = []checker.Violation{checker.NewViolation("z-class: second"), checker.NewViolation("a-class: first"), checker.NewViolation("z-class: again")}
	}
	if seed == 3 {
		o.Bad, o.Violations, o.Trace = false, nil, nil
		o.Inconclusive = []string{"checker ran out of time"}
	}
	return o, nil
}

// Run fills each record's Classes with the distinct classes of its
// violations, sorted (an unsorted or duplicated input changes nothing), and
// leaves it nil on a clean, inconclusive or errored seed.
func TestRunFillsClasses(t *testing.T) {
	be, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	spec := Spec{Target: classesTarget{fakeTarget{errSeed: 13}}, Identity: id, A: 1, B: 13, Jobs: 2}
	if _, err := Run(context.Background(), spec, be); err != nil {
		t.Fatal(err)
	}
	recs, err := ReadSummary(mustGet(t, be, spec.Prefix()+"summary.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	bySeed := map[uint64]Record{}
	for _, r := range recs {
		bySeed[r.Seed] = r
	}
	if got := bySeed[2].Classes; strings.Join(got, ",") != "a-class,z-class" {
		t.Errorf("seed 2: Classes = %q, want [a-class z-class] (sorted, distinct)", got)
	}
	if got := bySeed[7].Classes; strings.Join(got, ",") != "v" { // fakeTarget's own failing seed
		t.Errorf("seed 7: Classes = %q, want [v]", got)
	}
	for _, s := range []uint64{1, 3, 13} { // clean, inconclusive, errored: no class
		if got := bySeed[s].Classes; got != nil {
			t.Errorf("seed %d: Classes = %q, want nil", s, got)
		}
	}
	if bySeed[13].Error != "boom" {
		t.Errorf("seed 13: %+v", bySeed[13])
	}
}

func mustGet(t *testing.T, be Backend, key string) []byte {
	t.Helper()
	b, err := be.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Verdicts is 'seed sha verdict classes' per record, with the precedence of
// Run's meta switch (errored, then violating, then inconclusive, else ok) and
// '-' for no classes.
func TestVerdicts(t *testing.T) {
	recs := []Record{
		{Seed: 1, TraceSHA256: "aaa", OK: true},
		{Seed: 2, TraceSHA256: "bbb", Violations: 2, Classes: []string{"a-class", "z-class"}},
		{Seed: 3, TraceSHA256: "ccc", Inconclusive: []string{"checker ran out of time"}},
		{Seed: 4, Error: "boom"},
	}
	want := "1 aaa ok -\n2 bbb violating a-class,z-class\n3 ccc inconclusive -\n4  errored -\n"
	if got := Verdicts(recs); got != want {
		t.Fatalf("Verdicts:\n%s\nwant:\n%s", got, want)
	}
	// Hashes keeps its two-column shape (raftsim -hashes, hashcheck.sh).
	if got, want := Hashes(recs), "1 aaa\n2 bbb\n3 ccc\n4 \n"; got != want {
		t.Fatalf("Hashes:\n%s\nwant:\n%s", got, want)
	}
}

// A violating seed that also has inconclusive reasons is violating (the
// precedence order, not the field order, decides); a violation-less seed
// with an error is errored even though OK is false.
func TestVerdictsPrecedence(t *testing.T) {
	recs := []Record{
		{Seed: 1, TraceSHA256: "h", OK: false, Violations: 1, Inconclusive: []string{"why"}, Classes: []string{"c"}},
		{Seed: 2, OK: false, Error: "boom", Inconclusive: []string{"why"}},
		// Run never fills both (the Classes fill is in the non-error branch),
		// but the precedence contract still pins errored over violating.
		{Seed: 3, TraceSHA256: "x", Violations: 1, Classes: []string{"c"}, Error: "boom"},
	}
	want := "1 h violating c\n2  errored -\n3 x errored c\n"
	if got := Verdicts(recs); got != want {
		t.Fatalf("Verdicts:\n%s\nwant:\n%s", got, want)
	}
}

// RowVerdict maps every judge host verdict name into the file's vocabulary:
// clean is ok, a knownbug-explained seed is violating, the rest unchanged.
func TestRowVerdict(t *testing.T) {
	for _, c := range []struct{ v, want string }{
		{"clean", "ok"}, {"known", "violating"}, {"known-warn", "violating"},
		{"violating", "violating"}, {"inconclusive", "inconclusive"}, {"errored", "errored"},
	} {
		if got := RowVerdict(c.v); got != c.want {
			t.Errorf("RowVerdict(%q) = %q, want %q", c.v, got, c.want)
		}
	}
}

// HashRows sorts by seed whatever the input order (the first and the last
// input row both move), sorts and dedupes each row's classes, writes "-" for
// none, keeps an errored row's empty sha column and leaves its input alone.
func TestHashRows(t *testing.T) {
	rows := []HashRow{
		{Seed: 10, SHA: "j", Verdict: "ok"},
		{Seed: 2, SHA: "b", Verdict: "violating", Classes: []string{"z", "a", "z"}},
		{Seed: 3, Verdict: "errored"},
		{Seed: 1, SHA: "a", Verdict: "inconclusive", Classes: []string{}},
	}
	want := "1 a inconclusive -\n2 b violating a,z\n3  errored -\n10 j ok -\n"
	if got := HashRows(rows); got != want {
		t.Fatalf("HashRows:\n%s\nwant:\n%s", got, want)
	}
	if rows[0].Seed != 10 || strings.Join(rows[1].Classes, ",") != "z,a,z" {
		t.Fatalf("HashRows changed its input: %+v", rows)
	}
}
