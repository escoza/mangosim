package raft

import (
	"fmt"
	"testing"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/shard/shardtest"
)

// TestTargetOutcomeMemCap: the raft sweep target's record of a run whose
// guest the -mem cap refused memory is never clean through the shard
// runner, whether or not the report already carries the reason (scenario
// sets Report.HostBound, the target copies Report.Inconclusive()): each
// "memory cap: " reason is listed once, after the checker's own, and the
// trace is stored. A run the cap refused nothing is recorded as before.
func TestTargetOutcomeMemCap(t *testing.T) {
	tg := &target{noRelax: true}
	for _, c := range []struct {
		name      string
		hit       []string
		hostBound bool     // the report carries the reasons, as scenario sets them
		unread    []string // the checker's own inconclusive reasons
		viol      bool
		ok        bool
		inconc    string
	}{
		{"no hit", nil, true, nil, false, true, "[]"},
		{"empty hit", []string{}, true, nil, false, true, "[]"},
		{"no hit, checker reason", nil, true, []string{"w"}, false, false, "[w]"},
		{"hit, from the report", []string{"n0.0"}, true, nil, false, false, "[memory cap: n0.0]"},
		{"hit, report without it", []string{"n0.0"}, false, nil, false, false, "[memory cap: n0.0]"},
		{"hit, checker reason", []string{"n0.0"}, true, []string{"w"}, false, false, "[w memory cap: n0.0]"},
		{"two hits, violation", []string{"n0.0", "n1.0"}, true, nil, true, false, "[memory cap: n0.0 memory cap: n1.0]"},
	} {
		rep := &checker.Report{ClientOps: 5, Unreadable: c.unread}
		if c.hostBound {
			rep.HostBound = shard.MemCapReasons(c.hit)
		}
		if c.viol {
			rep.Violations = []checker.Violation{checker.NewViolation("log matching: x")}
		}
		out := &scenario.Outcome{Seed: 1, Result: &host.Result{TraceHash: "abc", Trace: []byte("t\n"), MemCapHit: c.hit}, Report: rep}
		r, err := tg.outcome(1, out)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		rec, trace := shardtest.Record(t, r)
		if rec.OK != c.ok || (rec.Violations > 0) != c.viol || fmt.Sprint(rec.Inconclusive) != c.inconc || trace == c.ok {
			t.Errorf("%s: ok=%v bad=%v inconclusive=%q trace stored %v, want ok=%v bad=%v %s", c.name, rec.OK, rec.Violations > 0, rec.Inconclusive, trace, c.ok, c.viol, c.inconc)
		}
	}
}
