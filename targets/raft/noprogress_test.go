package raft

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/shard/shardtest"
)

func npLine(t float64, who, msg string) string {
	ns := int64(t * 1e9)
	return fmt.Sprintf("%d.%09d %-5s | %s", ns/1e9, ns%1e9, who, msg)
}

// Hunt 11-26 (sweep): a seed in which every client op was refused or timed
// out and no server dumped its log has nothing for any check to judge. It
// is not vacuous (ClientOps counts the failed ops), and before the fix its
// record was ok:true (Report.Inconclusive left both raft warnings out).
// It must be recorded inconclusive, never ok, with its trace kept.
func TestNoProgressNoDumpSeedIsNotOK(t *testing.T) {
	tr := strings.Join([]string{
		npLine(1.0, "n3.0", "H inv 1 0 put k0 0.1 n0"),
		npLine(1.5, "n3.0", "H fail 1 notleader n0"),
		npLine(2.0, "n3.0", "H inv 2 0 put k0 0.2 n1"),
		npLine(4.0, "n3.0", "H info 2 0 timeout"),
		npLine(5.0, "n3.0", "H inv 3 1 get k0 log n2"),
		npLine(5.5, "n3.0", "H fail 3 notleader n2"),
	}, "\n") + "\n"
	rep := checker.Check([]byte(tr), 3)
	tg := &target{noRelax: true}
	out := &scenario.Outcome{Seed: 1, Result: &host.Result{TraceHash: "abc", Trace: []byte(tr)}, Report: rep}
	r, err := tg.outcome(1, out)
	if err != nil {
		t.Fatalf("outcome: %v (not vacuous: want an inconclusive record, not an error)", err)
	}
	rec, trace := shardtest.Record(t, r)
	want := []string{checker.NoAckedOp} // no DUMPREQ line: 0/3 stays a warning
	if rec.OK || rec.Violations != 0 || !slices.Equal(rec.Inconclusive, want) || rec.ClientOps != 3 {
		t.Errorf("record ok=%v violations=%d inconclusive=%q client_ops=%d, want ok=false 0 %q 3", rec.OK, rec.Violations, rec.Inconclusive, rec.ClientOps, want)
	}
	if !trace {
		t.Errorf("an inconclusive seed's trace is kept under fail/: none stored")
	}
}
