package guide

import (
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

// Every fault-kind row (host.TimedKinds) is a timed fault guided search
// edits, and nothing else is: the op faults, the disk pick and an unknown
// kind fire at an op index (or never), so their times are not editable.
// The next timed row a PR appends is covered without a guide edit, and a
// hand-written kind list here that misses it fails this test. The op kinds
// are a literal list because host.OpKinds is gone (the dead-code rule B3
// keeps non-test exports off test-only tables); host's own table tests
// (TestOpKindGolden, TestOpKindsTable) pin that list, and a new op kind
// lands here with its row.
func TestMutableEveryTimedKind(t *testing.T) {
	kinds := host.TimedKinds()
	if len(kinds) < 14 {
		t.Fatalf("host.TimedKinds() = %v, want at least the 14 rows", kinds)
	}
	for _, k := range kinds {
		if !mutable(host.FaultEvent{Kind: k}) {
			t.Errorf("fault-kind row %q is not mutable", k)
		}
	}
	ops := []string{host.FDiskEIO, host.FDiskENOSPC, host.FNetDrop, host.FNetReset,
		host.FNetLoss, host.FUDPLoss, host.FUDPReorder, host.FUDPDup,
		host.FSYNDrop, host.FFINDrop, host.FNetProbe, host.FCrashPoint}
	for _, k := range append(ops, host.FDiskPick, "", "no-such-kind", "slow-io2", "slow") {
		if mutable(host.FaultEvent{Kind: k}) {
			t.Errorf("%q is mutable, want only fault-kind rows", k)
		}
	}
}

// slowFake is fake with plans that hold only slow-io windows (the -mix
// slowio=1 draw): a mutant of one must edit a slow-io event.
type slowFake struct{ fake }

func (slowFake) Plan(seed uint64) (*host.Plan, error) {
	return host.GeneratePlan(host.Config{
		RunSpec: host.RunSpec{
			Seed:       seed,
			Nodes:      4,
			Servers:    3,
			RandFaults: 3,
			FaultFrom:  2 * time.Second,
			FaultTo:    13 * time.Second,
			StopAt:     20 * time.Second,
			FaultMix:   host.FaultMix{SlowIO: 1},
		},
	})
}

// Guided search moves, stretches, retargets, splices, adds and drops
// slow-io windows: ops drawn on a slow-io-only plan (donors slow-io-only
// too) include every op kind that edits a fault, and a shift moves the
// slow-io event.
func TestGuideMutatesSlowIO(t *testing.T) {
	s := newState(slowFake{}, Config{Mode: ModeGuided, Seed: 7})
	p, err := s.t.Plan(1)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Faults) < 2 {
		t.Fatalf("slow-io plan has %d faults, want at least 2 (drop needs 2)", len(p.Faults))
	}
	for _, e := range p.Faults {
		if e.Kind != host.FSlowIO {
			t.Fatalf("plan fault %v, want only slow-io", e)
		}
	}
	seen := map[string]int{}
	for i := 0; i < 200; i++ {
		ops, err := s.drawOps(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, op := range ops {
			seen[op.Op]++
		}
	}
	for _, op := range []string{OpShift, OpDur, OpRetarget, OpSplice, OpAdd, OpDrop} {
		if seen[op] == 0 {
			t.Errorf("no %s op on a slow-io plan in 200 draws: %v", op, seen)
		}
	}
	q := p.Clone()
	if err := s.apply(q, Op{Op: OpShift, Fault: 0, At: host.Dur(9 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	moved := false
	for _, e := range q.Faults {
		moved = moved || e.Kind == host.FSlowIO && e.At == host.Dur(9*time.Second)
	}
	if !moved {
		t.Fatalf("shift did not move a slow-io event: %v", q.Faults)
	}
}
