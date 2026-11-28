package check

import (
	"reflect"
	"strconv"
	"testing"

	"go.escoza.com/mangosim/checker"
)

// TestClassesOrderDedupe pins the exact slice Classes() returns for
// violations whose classes repeat and are not created in sorted order:
// first-occurrence order, deduped by class even when the texts of one class
// differ. The fixture is deliberately not a palindrome (alpha, beta, beta,
// gamma, alpha): read in reverse it is a different sequence, so a Classes()
// that walks the violations backwards fails here, not only in the module
// root's slow A/B test. The per-class tables assert counts through a map,
// which hides both the order and a duplicate, and Summary() prints
// Classes() joined, so a wrong slice changes the run line too.
func TestClassesOrderDedupe(t *testing.T) {
	r := &Report{Violations: []checker.Violation{
		checker.NewViolation("alpha: first trouble"),
		checker.NewViolation("beta: second trouble"),
		checker.NewViolation("beta: different trouble"), // beta again, different text
		checker.NewViolation("gamma: third trouble"),
		checker.NewViolation("alpha: other trouble"), // alpha again, different text
	}}
	// The classes are synthetic; the slice is the one Classes() produced
	// before the checker.Violation refactor, whose only change was reading
	// the class off the violation instead of the text.
	want := []string{"alpha", "beta", "gamma"}
	if got := r.Classes(); !reflect.DeepEqual(got, want) {
		t.Errorf("Classes() = %q, want %q", got, want)
	}
	wantSum := "puts=0 acked=0 (in trace 0) gets=0 effects=0 dumped=false done=false: 5 violation(s): alpha, beta, gamma"
	if got := r.Summary(); got != wantSum {
		t.Errorf("Summary() = %q, want %q", got, wantSum)
	}
}

// firstClasses is the oracle for TestClassesPermutations: the contract,
// restated as a plain loop with a seen set over the classes the test itself
// chose — each class once, at the position of its first occurrence. It
// calls neither Classes() nor any checker helper, so it cannot inherit a
// bug from the code under test.
func firstClasses(classes []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, c := range classes {
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out
}

// orderings returns every ordering of s as a new slice (n! of them for n
// elements; with a repeated class each distinct ordering appears more than
// once, which only re-runs the same assertion).
func orderings(s []string) [][]string {
	if len(s) == 0 {
		return [][]string{{}}
	}
	var out [][]string
	for i := range s {
		rest := append(append([]string{}, s[:i]...), s[i+1:]...)
		for _, tail := range orderings(rest) {
			out = append(out, append([]string{s[i]}, tail...))
		}
	}
	return out
}

// TestClassesPermutations builds a Report for every ordering of the class
// multiset {a, a, b, c} and requires Classes() to equal firstClasses on
// that same ordering: order and dedupe together, on every input shape the
// multiset admits (none of which is a palindrome), not on one hand-picked
// fixture. The texts carry the position, so the two violations of class a
// never share a text and a dedupe keyed by text cannot agree with one
// keyed by class by accident.
func TestClassesPermutations(t *testing.T) {
	for _, p := range orderings([]string{"a", "a", "b", "c"}) {
		vs := make([]checker.Violation, len(p))
		for i, c := range p {
			vs[i] = checker.NewViolation(c + ": text " + strconv.Itoa(i))
		}
		r := &Report{Violations: vs}
		want := firstClasses(p)
		if got := r.Classes(); !reflect.DeepEqual(got, want) {
			t.Errorf("order %q: Classes() = %q, want %q", p, got, want)
		}
	}
}
