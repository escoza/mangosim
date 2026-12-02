package guide

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"reflect"
	"testing"
	"time"

	"go.escoza.com/mangosim/coverage"
	"go.escoza.com/mangosim/host"
)

// fake runs no guest: its "trace" is the plan, its coverage the faults'
// (node, kind, second) and a run is bad with a kill of node 2 in [7s, 7.5s).
type fake struct{}

func (fake) Servers() int { return 3 }

func (fake) Plan(seed uint64) (*host.Plan, error) {
	return host.GeneratePlan(host.Config{
		RunSpec: host.RunSpec{
			Seed:       seed,
			Nodes:      4,
			Servers:    3,
			RandFaults: 6,
			FaultFrom:  2 * time.Second,
			FaultTo:    13 * time.Second,
			StopAt:     20 * time.Second,
		},
	})
}

func (fake) Run(p *host.Plan) (*Result, error) {
	if err := p.Validate(3); err != nil {
		return nil, err
	}
	h := sha256.Sum256(p.Marshal())
	r := &Result{TraceSHA256: hex.EncodeToString(h[:]), Cover: coverage.Set{}}
	for _, e := range p.Faults {
		r.Cover[fmt.Sprintf("ft:%v:%s:%d", e.Nodes, e.Kind, e.At.D()/time.Second)] = struct{}{}
		if e.Kind == host.FKill && e.Nodes[0] == 2 && e.At.D() >= 7*time.Second && e.At.D() < 7500*time.Millisecond {
			r.Bad, r.Classes = true, []string{"fake"}
		}
	}
	return r, nil
}

func search(t *testing.T, cfg Config, prior []Record) []Record {
	t.Helper()
	if cfg.Clock == nil {
		cfg.Clock = func() time.Duration { return 0 }
	}
	recs, err := Search(context.Background(), fake{}, cfg, prior, nil)
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

// The log does not depend on the number of workers, and a second search with
// the same config draws the same choices and gets the same results.
func TestSearchDeterministic(t *testing.T) {
	cfg := Config{Mode: ModeGuided, Seed: 7, First: 1, Runs: 120, Batch: 12}
	a := search(t, cfg, nil)
	cfg.Jobs = 5
	b := search(t, cfg, nil)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("jobs=1 and jobs=5 logs differ")
	}
	muts := 0
	for _, r := range a {
		if r.Kind == Mutate {
			muts++
		}
	}
	if len(a) != 120 || muts < 60 {
		t.Fatalf("%d runs, %d mutants", len(a), muts)
	}
}

// Every run replays exactly from its recorded choices: the plans are rebuilt
// without the search's generator, and each re-run has the logged trace hash.
// A tampered choice is caught.
func TestReplayFromChoices(t *testing.T) {
	recs := search(t, Config{Mode: ModeGuided, Seed: 3, First: 100, Runs: 96, Batch: 16}, nil)
	ms, err := Replay(context.Background(), fake{}, recs, nil, 4)
	if err != nil || len(ms) != 0 {
		t.Fatalf("replay: %v %v", ms, err)
	}
	k := -1
	for i, r := range recs {
		// a mutant whose one op is the shift: no later op of the same
		// mutant can overwrite the tampered time, so the plan must change
		if r.Kind == Mutate && len(r.Ops) == 1 && r.Ops[0].Op == OpShift {
			k = i
			break
		}
	}
	if k < 0 {
		t.Fatal("no shift mutant to tamper with")
	}
	bad := append([]Record(nil), recs...)
	bad[k].Ops = append([]Op(nil), bad[k].Ops...)
	bad[k].Ops[0].At += host.Dur(time.Millisecond)
	ms, err = Replay(context.Background(), fake{}, bad, []int{k}, 1)
	if err != nil || len(ms) != 1 || ms[0].I != k {
		t.Fatalf("tampered replay: %v %v", ms, err)
	}
}

// A search continued from its own first chunk (Resume) gives the log of an
// uninterrupted search; a log from another config is refused.
func TestResume(t *testing.T) {
	cfg := Config{Mode: ModeGuided, Seed: 11, First: 1, Runs: 96, Batch: 16, Clock: func() time.Duration { return 0 }}
	whole := search(t, cfg, nil)
	cfg.Runs = 40 // 2.5 batches: the torn third batch is re-run on resume
	part := search(t, cfg, nil)
	cfg.Runs = 96
	var emitted []Record
	got, err := Search(context.Background(), fake{}, cfg, part, func(r Record, _ *host.Plan) error { emitted = append(emitted, r); return nil })
	if err != nil || !reflect.DeepEqual(got, whole) {
		t.Fatalf("resumed log differs (%v)", err)
	}
	if !reflect.DeepEqual(emitted, whole) {
		t.Fatalf("emitted %d records, want the whole log", len(emitted))
	}
	cfg.Seed = 12
	if _, err := Search(context.Background(), fake{}, cfg, part, nil); err == nil {
		t.Fatal("resume with another seed accepted")
	}
}

// Random mode is a sweep: fresh seeds in order, the seeds' own plans.
func TestRandomMode(t *testing.T) {
	recs := search(t, Config{Mode: ModeRandom, First: 5, Runs: 30, Batch: 8}, nil)
	for i, r := range recs {
		p, _ := fake{}.Plan(r.Seed)
		want, _ := fake{}.Run(p)
		if r.Kind != Fresh || r.Seed != uint64(5+i) || r.TraceSHA256 != want.TraceSHA256 {
			t.Fatalf("run %d: %+v", i, r)
		}
	}
}

// Rebuilt mutants are valid plans, keep their faults sorted with ids 0..n-1
// (a fresh plan keeps its draw's ids, so it still matches its seed),
// and the coverage totals only grow.
func TestMutantsValid(t *testing.T) {
	recs := search(t, Config{Mode: ModeGuided, Seed: 5, First: 1, Runs: 200, Batch: 20}, nil)
	plans, err := Rebuild(fake{}, recs)
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for i, p := range plans {
		if err := p.Validate(3); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		for j, e := range p.Faults {
			if recs[i].Kind == Mutate && e.ID != j || (j > 0 && e.At < p.Faults[j-1].At) {
				t.Fatalf("run %d: faults not sorted/renumbered: %v", i, p.Faults)
			}
		}
		if recs[i].Total < total || recs[i].Total != total+len(recs[i].NewKeys) {
			t.Fatalf("run %d: total %d after %d with %d new", i, recs[i].Total, total, len(recs[i].NewKeys))
		}
		total = recs[i].Total
	}
}

// A CPU budget stops at a batch boundary.
func TestCPUBudget(t *testing.T) {
	var calls time.Duration
	clock := func() time.Duration { calls += time.Second; return calls }
	recs := search(t, Config{Mode: ModeRandom, First: 1, CPU: 5 * time.Second, Batch: 4, Clock: clock}, nil)
	if len(recs) == 0 || len(recs)%4 != 0 || len(recs) > 16 {
		t.Fatalf("%d runs", len(recs))
	}
}
