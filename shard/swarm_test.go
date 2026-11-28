package shard

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// swarmFake reports a per-seed swarm choice, as a -swarm raft target does.
type swarmFake struct{ fakeTarget }

func (t swarmFake) Options() json.RawMessage { return json.RawMessage(`{"bug":false,"swarm":true}`) }
func (t swarmFake) Run(seed uint64) (*Outcome, error) {
	o, err := t.fakeTarget.Run(seed)
	if o != nil {
		o.Swarm = json.RawMessage(fmt.Sprintf(`{"faults":%d}`, seed))
	}
	return o, err
}

// Q6: a swarm shard's records carry each seed's choice and shard.json says
// the shard is swarm; a plain shard's files have no swarm key at all (the
// fields are omitempty, so older results keep their bytes).
func TestSwarmChoiceInRecordsAndMeta(t *testing.T) {
	ctx := context.Background()
	for name, be := range backends(t) {
		t.Run(name, func(t *testing.T) {
			sw := Spec{Target: swarmFake{}, Identity: id, A: 1, B: 8, Jobs: 2}
			plain := Spec{Target: fakeTarget{}, Identity: id, A: 1, B: 8, Jobs: 2}
			if sw.RunID() == plain.RunID() {
				t.Fatal("swarm and plain shards share a run id")
			}
			m, err := Run(ctx, sw, be)
			if err != nil || !m.Swarm {
				t.Fatalf("swarm shard: %+v %v", m, err)
			}
			sum, _ := be.Get(ctx, sw.Prefix()+"summary.jsonl")
			recs, err := ReadSummary(sum)
			if err != nil || len(recs) != 8 {
				t.Fatalf("%d records, %v", len(recs), err)
			}
			for _, r := range recs {
				if canon(r.Swarm) != fmt.Sprintf(`{"faults":%d}`, r.Seed) {
					t.Errorf("seed %d: swarm %s", r.Seed, r.Swarm)
				}
			}
			mj, _ := be.Get(ctx, sw.Prefix()+"shard.json")
			if !strings.Contains(string(mj), `"swarm": true`) {
				t.Errorf("shard.json lacks swarm: %s", mj)
			}

			m, err = Run(ctx, plain, be)
			if err != nil || m.Swarm {
				t.Fatalf("plain shard: %+v %v", m, err)
			}
			sum, _ = be.Get(ctx, plain.Prefix()+"summary.jsonl")
			mj, _ = be.Get(ctx, plain.Prefix()+"shard.json")
			if strings.Contains(string(sum), "swarm") || strings.Contains(string(mj), "swarm") {
				t.Errorf("a plain shard mentions swarm:\n%s\n%s", sum, mj)
			}
		})
	}
}
