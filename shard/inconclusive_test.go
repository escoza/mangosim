package shard

import (
	"context"
	"fmt"
	"testing"

	"go.escoza.com/mangosim/checker"
)

// inconcTarget: seed 5 has only a reason (inconclusive), seed 6 has a
// violation and a reason (bad), seed 7 is clean.
type inconcTarget struct{ fakeTarget }

func (t inconcTarget) Run(seed uint64) (*Outcome, error) {
	o, err := t.fakeTarget.Run(seed)
	if err != nil {
		return nil, err
	}
	o.Bad, o.Violations, o.Trace = false, nil, nil
	switch seed {
	case 5:
		o.Inconclusive, o.Trace = []string{"porcupine timed out"}, []byte("trace 5\n")
	case 6:
		o.Bad, o.Violations, o.Inconclusive, o.Trace = true, []checker.Violation{checker.NewViolation("v")}, []string{"also unreadable"}, []byte("trace 6\n")
	}
	return o, nil
}

// An inconclusive seed is neither clean (record not ok) nor violating: it has
// its own list in shard.json, and its artifacts are kept.
func TestInconclusiveSeeds(t *testing.T) {
	ctx := context.Background()
	be := backends(t)["dir"]
	spec := Spec{Target: inconcTarget{}, Identity: id, A: 1, B: 8, Jobs: 3}
	meta, err := Run(ctx, spec, be)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(meta.Bad) != "[6]" || fmt.Sprint(meta.Inconclusive) != "[5]" || len(meta.Errors) != 0 {
		t.Fatalf("meta: bad %v inconclusive %v errors %v", meta.Bad, meta.Inconclusive, meta.Errors)
	}
	sum, err := be.Get(ctx, spec.Prefix()+"summary.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	recs, _ := ReadSummary(sum)
	for _, r := range recs {
		want := r.Seed != 5 && r.Seed != 6
		if r.OK != want {
			t.Errorf("seed %d ok=%v, want %v", r.Seed, r.OK, want)
		}
		if (r.Seed == 5 || r.Seed == 6) && len(r.Inconclusive) != 1 {
			t.Errorf("seed %d lost its reason: %+v", r.Seed, r)
		}
	}
	if _, err := be.Get(ctx, spec.Prefix()+"fail/5/trace.txt"); err != nil {
		t.Errorf("inconclusive seed has no trace: %v", err)
	}
	if _, err := be.Get(ctx, spec.Prefix()+"fail/7/trace.txt"); err == nil {
		t.Error("clean seed has artifacts")
	}
}
