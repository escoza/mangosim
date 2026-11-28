// Package shardtest runs a target's outcome through the shard runner for
// the target packages' tests: what summary.jsonl records for it, and the
// artifacts the runner stored.
package shardtest

import (
	"context"
	"encoding/json"
	"testing"

	"go.escoza.com/mangosim/shard"
)

// fixed is a one-seed target whose Run returns out.
type fixed struct {
	out *shard.Outcome // the outcome every seed returns; never nil
}

func (f fixed) Name() string { return "shardtest" }

func (f fixed) Options() json.RawMessage { return json.RawMessage(`{}`) }

func (f fixed) Run(uint64) (*shard.Outcome, error) { return f.out, nil }

func (f fixed) Artifacts(uint64, *shard.Outcome) map[string][]byte {
	return map[string][]byte{"trace.txt": f.out.Trace}
}

// Record runs out as seed 1 of a one-seed shard (shard.Run, a directory
// backend) and returns its summary.jsonl record and whether the runner
// stored a non-empty trace.txt for it.
func Record(t testing.TB, out *shard.Outcome) (shard.Record, bool) {
	t.Helper()
	ctx := context.Background()
	be, err := shard.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	spec := shard.Spec{Target: fixed{out}, Identity: shard.Identity{Image: "sha256:abc", GuestSHA256: "g"}, A: 1, B: 1, Jobs: 1}
	if _, err := shard.Run(ctx, spec, be); err != nil {
		t.Fatal(err)
	}
	b, err := be.Get(ctx, spec.Prefix()+"summary.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	recs, err := shard.ReadSummary(b)
	if err != nil || len(recs) != 1 {
		t.Fatalf("summary.jsonl: %d records, %v", len(recs), err)
	}
	tr, err := be.Get(ctx, spec.Prefix()+"fail/1/trace.txt")
	return recs[0], err == nil && len(tr) > 0
}
