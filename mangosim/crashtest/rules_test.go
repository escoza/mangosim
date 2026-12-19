package crashtest

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
)

// TestRuleIDs pins the seven rule ids and their evaluation order: scripts
// and reports match the ids, and the order decides which rule a run with
// several violations fails on.
func TestRuleIDs(t *testing.T) {
	want := [...]string{"opens-after-crash", "readable-after-crash", "prefix-consistency", "acked-survives", "no-resurrection", "atomic-batch", "writes-after-recovery"}
	if got := [...]string{RuleOpensAfterCrash, RuleReadableAfterCrash, RulePrefixConsistency, RuleAckedSurvives, RuleNoResurrection, RuleAtomicBatch, RuleWritesAfterRecovery}; got != want {
		t.Errorf("rule ids = %q, want %q", got, want)
	}
	if ruleOrder != want {
		t.Errorf("rule order = %q, want %q", ruleOrder, want)
	}
}

// TestAtomicBatchRuleOrderLast: atomic-batch is the last rule, so a run
// whose split batch also lost an acked write fails on the earlier rule.
// Against the rule before it, a violation of no-resurrection and of
// atomic-batch together fails on no-resurrection.
func TestAtomicBatchRuleOrderLast(t *testing.T) {
	vs := []violation{
		{rule: RuleNoResurrection, subject: "key k000001", detail: "d"},
		{rule: RuleAtomicBatch, subject: "batch 1 of client 0", detail: "d"},
	}
	if v, ok := failing(vs); !ok || v.rule != RuleNoResurrection {
		t.Errorf("failing = %q, %v; want %s first", v.String(), ok, RuleNoResurrection)
	}
}

// TestReadableRuleOrderNeighbours: one case per neighbour of
// readable-after-crash in ruleOrder. Against the rule before it, a store
// that does not open still fails opens-after-crash; against the rule after
// it, a store that opens but cannot be read fails readable-after-crash
// before any bytes are judged.
func TestReadableRuleOrderNeighbours(t *testing.T) {
	for _, tt := range []struct {
		name string
		vs   []violation
		want string
	}{
		{"after opens-after-crash", []violation{
			{rule: RuleOpensAfterCrash, subject: "Open", detail: "d"},
			{rule: RuleReadableAfterCrash, subject: "Records", detail: "d"},
		}, RuleOpensAfterCrash},
		{"before prefix-consistency", []violation{
			{rule: RuleReadableAfterCrash, subject: "Records", detail: "d"},
			{rule: RulePrefixConsistency, subject: "key k000001", detail: "d"},
		}, RuleReadableAfterCrash},
	} {
		v, ok := failing(tt.vs)
		if !ok || v.rule != tt.want {
			t.Errorf("%s: failing = %q, %v; want %s", tt.name, v.String(), ok, tt.want)
		}
	}
}

// TestFailingRuleOrder: over every subset of the five rules, each with two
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
