package check

import (
	"reflect"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
)

// Classes is pinned on a non-palindromic multiset of classes — a, b, b, c, a,
// with two different texts inside class a and inside class b — so a reversed
// walk, a reversed append and a dropped dedupe each produce a different
// answer (a palindrome fixture such as b, a, b passes a reversed walk).
func TestClassesFirstOccurrenceOrder(t *testing.T) {
	texts := []string{
		"a: first a",  // class a, first text
		"b: first b",  // class b, first text
		"b: second b", // class b again, a different text
		"c: only c",   // class c, once
		"a: second a", // class a again, a different text
	}
	vs := make([]checker.Violation, len(texts))
	for i, s := range texts {
		vs[i] = checker.NewViolation(s)
	}
	r := &Report{Violations: vs}
	if got := r.Classes(); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Errorf("Classes() = %q, want [a b c]", got)
	}
	const want = "ops=0 joins=0/0 events=0 members=0 failed=0 excused=0 afterleave=0 faults=0 leavers=0 live=0 heal=0s settle=0s end=0s: 5 violation(s): a, b, c"
	if got := r.Summary(); got != want {
		t.Errorf("Summary() = %q, want %q", got, want)
	}
}

// oracleClasses is this test's own first-occurrence oracle: the distinct
// class prefixes of texts (before the first colon) in first-seen order. It
// parses the fixture texts itself and calls no checker helper, so a bug in
// Classes cannot hide inside a shared class derivation.
func oracleClasses(texts []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range texts {
		c, _, _ := strings.Cut(s, ":")
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out
}

// permuteClasses yields every ordering of xs (duplicates included: a
// multiset yields its orderings more than once, which the compare below is
// indifferent to).
func permuteClasses(xs []string) [][]string {
	var out [][]string
	var rec func(k int)
	rec = func(k int) {
		if k == len(xs) {
			out = append(out, append([]string(nil), xs...))
			return
		}
		for i := k; i < len(xs); i++ {
			xs[k], xs[i] = xs[i], xs[k]
			rec(k + 1)
			xs[k], xs[i] = xs[i], xs[k]
		}
	}
	rec(0)
	return out
}

// Classes over every ordering of the class multiset {a, a, b, c} matches the
// first-occurrence oracle: order and dedupe are checked together, on shapes
// the single fixture above does not reach.
func TestClassesPermutations(t *testing.T) {
	for _, texts := range permuteClasses([]string{"a: 1", "a: 2", "b: 3", "c: 4"}) {
		vs := make([]checker.Violation, len(texts))
		for i, s := range texts {
			vs[i] = checker.NewViolation(s)
		}
		got := (&Report{Violations: vs}).Classes()
		if want := oracleClasses(texts); !reflect.DeepEqual(got, want) {
			t.Errorf("texts %q: Classes() = %q, want %q", texts, got, want)
		}
	}
}
