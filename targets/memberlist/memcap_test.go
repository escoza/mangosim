package memberlist

import (
	"fmt"
	"testing"

	"go.escoza.com/mangosim/shard/shardtest"
	"go.escoza.com/mangosim/targets/memberlist/check"
)

// TestTargetOutcomeMemCap: a seed whose guest the -mem cap refused memory
// (host.Result.MemCapHit) is never clean through the shard runner, whatever
// the checker said: the record carries a "memory cap: " reason per
// incarnation after the target's own reasons, and the trace is stored. A run
// the cap refused nothing is recorded as before.
func TestTargetOutcomeMemCap(t *testing.T) {
	for _, c := range []struct {
		name   string
		hit    []string
		rep    check.Report
		ok     bool
		bad    bool
		inconc string
	}{
		{"no hit, clean", nil, check.Report{Stats: check.Stats{JoinsOK: 1}}, true, false, "[]"},
		{"empty hit, clean", []string{}, check.Report{Stats: check.Stats{JoinsOK: 1}}, true, false, "[]"},
		{"hit, clean", []string{"n0.0"}, check.Report{Stats: check.Stats{JoinsOK: 1}}, false, false, "[memory cap: n0.0]"},
		{"hit, warning", []string{"n0.0"}, check.Report{Warnings: []string{"convergence: z"}, Stats: check.Stats{JoinsOK: 1}}, false, false, "[convergence memory cap: n0.0]"},
		{"two hits, violation", []string{"n0.0", "n1.0"}, check.Report{Violations: viol("false-death: y"), Stats: check.Stats{JoinsOK: 1}}, false, true, "[memory cap: n0.0 memory cap: n1.0]"},
	} {
		out := fakeOut()
		out.Result.MemCapHit = c.hit
		r, err := noReg.Outcome(out, &c.rep)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		rec, trace := shardtest.Record(t, r)
		if rec.OK != c.ok || (rec.Violations > 0) != c.bad || fmt.Sprint(rec.Inconclusive) != c.inconc || trace == c.ok {
			t.Errorf("%s: ok=%v bad=%v inconclusive=%q trace stored %v, want ok=%v bad=%v %s", c.name, rec.OK, rec.Violations > 0, rec.Inconclusive, trace, c.ok, c.bad, c.inconc)
		}
	}
}
