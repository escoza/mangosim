package checker

import (
	"strings"
	"testing"
)

func TestClass(t *testing.T) {
	for v, want := range map[string]string{
		"log matching: entry (index 62, term 4) stored as type/hash 0/ab by n0.1 and 0/cd by n1.0": "log matching (stored entries)",
		"log matching: n0 and n2 agree at index 80 (t5) but differ at 70: (t4,ab) vs (t3,cd)":      "log matching (final logs)",
		"election safety: term 3 won by n0.0 and n1.0":                                             "election safety",
		"linearizability: history of 12 ops is not linearizable":                                   "linearizability",
		"acked write lost: k0=v7 acknowledged at index 9, but n1.0 applied ff there":               "acked write lost",
		"state machine safety: index 5 applied as (t1,ab) by n0.0 and (t2,cd) by n1.0":             "state machine safety",
		"liveness: no core leader within 6s of 14s: core n0,n1 elected no leader":                  "liveness",
		"liveness: no progress: 0 \"ack\" events at or after 14s, want at least 1":                 "liveness",
	} {
		if got := Class(v); got != want {
			t.Errorf("Class(%q) = %q, want %q", v, got, want)
		}
	}
	r := &Report{Violations: []Violation{NewViolation("log matching: entry (index 1, term 1) x"), NewViolation("election safety: y"), NewViolation("log matching: entry (index 2, term 1) z")}}
	if got := strings.Join(r.Classes(), "|"); got != "log matching (stored entries)|election safety" {
		t.Fatalf("Classes = %q", got)
	}
	if !ClassIs("log matching (stored entries)", "log matching") || !ClassIs("election safety", "election safety") ||
		ClassIs("log matching (final logs)", "log matching (stored entries)") || ClassIs("log matchingX", "log matching") {
		t.Fatal("ClassIs")
	}
}
