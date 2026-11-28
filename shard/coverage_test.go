package shard

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"go.escoza.com/mangosim/coverage"
)

// coverFake reports coverage: seed s reaches "st:s%3" and "mk:all".
type coverFake struct{ fakeTarget }

func (t coverFake) Options() json.RawMessage { return json.RawMessage(`{"bug":false,"cover":true}`) }
func (t coverFake) Run(seed uint64) (*Outcome, error) {
	o, err := t.fakeTarget.Run(seed)
	if o != nil {
		o.Cover = coverage.Set{fmt.Sprintf("st:%d", seed%3): {}, "mk:all": {}}
	}
	return o, err
}

// Q2: each record carries its seed's counts, shard.json the counts of the
// union (distinct over the shard, not a sum); a target that reports no
// coverage writes no coverage key at all.
func TestCoverageInRecordsAndMeta(t *testing.T) {
	ctx := context.Background()
	for name, be := range backends(t) {
		t.Run(name, func(t *testing.T) {
			sp := Spec{Target: coverFake{}, Identity: id, A: 1, B: 8, Jobs: 3}
			m, err := Run(ctx, sp, be)
			if err != nil {
				t.Fatal(err)
			}
			if m.Coverage == nil || (*m.Coverage != coverage.Counts{Marks: 1, States: 3, Total: 4}) {
				t.Fatalf("meta coverage %+v", m.Coverage)
			}
			sum, _ := be.Get(ctx, sp.Prefix()+"summary.jsonl")
			recs, err := ReadSummary(sum)
			if err != nil || len(recs) != 8 {
				t.Fatalf("%d records, %v", len(recs), err)
			}
			for _, r := range recs {
				if r.Coverage == nil || (*r.Coverage != coverage.Counts{Marks: 1, States: 1, Total: 2}) {
					t.Errorf("seed %d: coverage %+v", r.Seed, r.Coverage)
				}
			}
			plain := Spec{Target: fakeTarget{}, Identity: id, A: 1, B: 8, Jobs: 2}
			if _, err := Run(ctx, plain, be); err != nil {
				t.Fatal(err)
			}
			sum, _ = be.Get(ctx, plain.Prefix()+"summary.jsonl")
			mj, _ := be.Get(ctx, plain.Prefix()+"shard.json")
			if strings.Contains(string(sum), "coverage") || strings.Contains(string(mj), "coverage") {
				t.Errorf("a target without coverage wrote it:\n%s\n%s", sum, mj)
			}
		})
	}
}
