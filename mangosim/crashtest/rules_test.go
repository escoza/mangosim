package crashtest

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
)

// TestRuleIDs pins the four rule ids and their evaluation order: scripts
// and reports match the ids, and the order decides which rule a run with
// several violations fails on.
func TestRuleIDs(t *testing.T) {
	want := [...]string{"opens-after-crash", "prefix-consistency", "acked-survives", "no-resurrection"}
	if got := [...]string{RuleOpensAfterCrash, RulePrefixConsistency, RuleAckedSurvives, RuleNoResurrection}; got != want {
		t.Errorf("rule ids = %q, want %q", got, want)
	}
	if ruleOrder != want {
		t.Errorf("rule order = %q, want %q", ruleOrder, want)
	}
}

// TestFailingRuleOrder: over every subset of the four rules, each with two
// subjects, in every rotation and in shuffled orders, the failing
// violation is the first rule of ruleOrder present, with its smallest
// subject.
func TestFailingRuleOrder(t *testing.T) {
	if _, ok := failing(nil); ok {
		t.Error("failing(nil) reported a violation")
	}
	r := rand.New(rand.NewPCG(1, 2))
	for mask := 1; mask < 1<<len(ruleOrder); mask++ {
		var vs []violation
		want := ""
		for i := len(ruleOrder) - 1; i >= 0; i-- {
			if mask&(1<<i) != 0 {
				vs = append(vs, violation{rule: ruleOrder[i], subject: "key k2"}, violation{rule: ruleOrder[i], subject: "key k1"})
				want = ruleOrder[i] + ": key k1: "
			}
		}
		for n := range 2 * len(vs) {
			if n < len(vs) {
				vs = append(vs[1:], vs[0])
			} else {
				r.Shuffle(len(vs), func(i, j int) { vs[i], vs[j] = vs[j], vs[i] })
			}
			in := fmt.Sprint(vs)
			v, ok := failing(vs)
			if !ok || v.String() != want {
				t.Errorf("failing(%s) = %q, %v; want %q", in, v, ok, want)
			}
			if fmt.Sprint(vs) != in {
				t.Errorf("failing reordered its argument")
			}
		}
	}
}

// TestViolationLinesSortedCapped: the report lists the violations sorted
// by rule order, then subject, then detail, at most 10, then one line
// counting the rest; 10 or fewer get no count line.
func TestViolationLinesSortedCapped(t *testing.T) {
	var vs, want []violation
	for _, rule := range ruleOrder {
		for _, s := range []string{"key k1", "key k2", "key k3"} {
			want = append(want, violation{rule: rule, subject: s, detail: "a"}, violation{rule: rule, subject: s, detail: "b"})
		}
	}
	vs = append(vs, want...)
	rand.New(rand.NewPCG(3, 4)).Shuffle(len(vs), func(i, j int) { vs[i], vs[j] = vs[j], vs[i] })
	got := violationLines(vs)
	var wantLines []string
	for _, v := range want[:maxLoggedViolations] {
		wantLines = append(wantLines, v.String())
	}
	wantLines = append(wantLines, fmt.Sprintf("and %d more violations", len(want)-maxLoggedViolations))
	if !reflect.DeepEqual(got, wantLines) {
		t.Errorf("lines =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(wantLines, "\n"))
	}
	if got := violationLines(want[:maxLoggedViolations]); len(got) != maxLoggedViolations || strings.HasPrefix(got[len(got)-1], "and ") {
		t.Errorf("exactly %d violations: lines = %q, want them all and no count", maxLoggedViolations, got)
	}
	if got := violationLines(want[:maxLoggedViolations+1]); len(got) != maxLoggedViolations+1 || got[maxLoggedViolations] != "and 1 more violations" {
		t.Errorf("%d violations: lines = %q, want %d and a count of 1", maxLoggedViolations+1, got, maxLoggedViolations)
	}
	if got := violationLines(nil); len(got) != 0 {
		t.Errorf("no violations: lines = %q", got)
	}
}
