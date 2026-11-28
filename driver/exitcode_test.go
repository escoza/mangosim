package driver

import "testing"

// TestExitCodeAllowlist pins ExitCode as an allowlist (fail closed): the
// sweep exits 0 only when every verdict with a count above 0 is Clean or
// Known. An unknown verdict (a target Verdict bug: record() files it as an
// error in summary.jsonl) or the empty string fails the sweep; a zero count
// of any verdict does not.
func TestExitCodeAllowlist(t *testing.T) {
	for _, c := range []struct {
		m    map[string]int
		want int
	}{
		{map[string]int{}, 0},
		{map[string]int{Clean: 5}, 0},
		{map[string]int{Known: 2}, 0},
		{map[string]int{"weird": 1}, 1},
		{map[string]int{"weird": 0}, 0},
		{map[string]int{Clean: 3, "weird": 1}, 1},
		{map[string]int{"": 1}, 1},
		{map[string]int{Violating: 1}, 1},
		{map[string]int{Inconclusive: 1}, 1},
		{map[string]int{Errored: 1}, 1},
		{map[string]int{KnownWarn: 1}, 1},
		{map[string]int{Clean: 1, Known: 1, Violating: 0, "weird": 0}, 0},
	} {
		if got := ExitCode(c.m); got != c.want {
			t.Errorf("ExitCode(%v) = %d, want %d", c.m, got, c.want)
		}
	}
	// The record and the exit code agree on an unknown verdict (the hunt's repro).
	r := record(fakeTarget(false, false), SeedResult[fakeReport]{Rep: &fakeReport{}, Verdict: "weird"})
	if r.OK || r.Error == "" {
		t.Fatalf("record of an unknown verdict: ok=%v error=%q, want an error", r.OK, r.Error)
	}
}
