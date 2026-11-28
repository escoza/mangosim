package shard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// boundTarget: seed 3 is stopped by the step-boundary wall limit, seed 5 by
// the preempting one (the nightly's class), seed 6 errors for another
// reason; fakeTarget makes seed 7 bad and the rest clean. runs counts calls.
type boundTarget struct {
	fakeTarget
	runs *atomic.Int64 // Run calls so far; 0 = the target has not run a seed
}

func (t boundTarget) Run(seed uint64) (*Outcome, error) {
	t.runs.Add(1)
	switch seed {
	case 3:
		return nil, errors.New("wall limit: seed 3 did not finish within 10m0s of wall time and was stopped at a scheduler step (-seed-timeout): host: run stopped")
	case 5:
		return nil, errors.New("timeout: seed 5 did not finish within 10m0s of wall time (a guest spinning without yielding?): host: run stopped")
	case 6:
		return nil, errors.New("boom")
	}
	return t.fakeTarget.Run(seed)
}

// putLog records the order of the Puts it passes on.
type putLog struct {
	Backend
	mu   sync.Mutex // guards keys
	keys []string   // the keys Put was called with, in order; empty = no Put
}

func (p *putLog) Put(ctx context.Context, key string, data []byte) error {
	p.mu.Lock()
	p.keys = append(p.keys, key)
	p.mu.Unlock()
	return p.Backend.Put(ctx, key, data)
}

// A seed a wall-time bound stopped is an errored seed: never ok, in
// Meta.Errors, also listed in Meta.WallLimit (both bound classes, nothing
// else), named by the errored warning; shard.json is still written, and last.
func TestBoundsCountedAsErrors(t *testing.T) {
	ctx := context.Background()
	be := &putLog{Backend: backends(t)["dir"]}
	spec := Spec{Target: boundTarget{runs: new(atomic.Int64)}, Identity: id, A: 1, B: 8, Jobs: 3}
	meta, err := Run(ctx, spec, be)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(meta.Errors, meta.WallLimit, meta.Bad, meta.Runs); got != "[3 5 6] [3 5] [7] 8" {
		t.Fatalf("meta errors, wall limit, bad, runs = %s, want [3 5 6] [3 5] [7] 8", got)
	}
	sum, err := be.Get(ctx, spec.Prefix()+"summary.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	recs, err := ReadSummary(sum)
	if err != nil {
		t.Fatal(err)
	}
	ok := 0
	for _, r := range recs {
		if r.OK {
			ok++
		}
		if (r.Seed == 3 || r.Seed == 5) && (r.OK || r.TraceSHA256 != "" || !WallStopped(r.Error)) {
			t.Errorf("seed %d stopped by a bound: %+v, want not ok, no trace hash, a wall stop error", r.Seed, r)
		}
	}
	if ok != 4 {
		t.Errorf("%d ok records, want 4 (seeds 1 2 4 8)", ok)
	}
	if n := len(be.keys); n == 0 || be.keys[n-1] != spec.Prefix()+"shard.json" {
		t.Fatalf("puts %v: shard.json is not the last", be.keys)
	}
	sj, err := be.Get(ctx, spec.Prefix()+"shard.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(sj, []byte("\"wall_limit_seeds\": [\n    3,\n    5\n  ]")) {
		t.Errorf("shard.json lacks wall_limit_seeds [3, 5]:\n%s", sj)
	}
	w := ErroredWarning(len(meta.Errors), len(meta.WallLimit), meta.Runs)
	if !strings.HasPrefix(w, "WARNING: 3 of 8 seeds errored (37.5%, over 1%) (2 of them stopped by the wall limit") {
		t.Errorf("errored warning %q does not name the 2 wall-limit seeds", w)
	}
}

// A shard with no bound stop has no wall_limit_seeds key (omitempty), so
// older shard.json files and their readers are unchanged.
func TestBoundsAbsentWhenNone(t *testing.T) {
	ctx := context.Background()
	be := backends(t)["dir"]
	spec := Spec{Target: fakeTarget{errSeed: 2}, Identity: id, A: 1, B: 4}
	meta, err := Run(ctx, spec, be)
	if err != nil {
		t.Fatal(err)
	}
	sj, err := be.Get(ctx, spec.Prefix()+"shard.json")
	if err != nil {
		t.Fatal(err)
	}
	if meta.WallLimit != nil || bytes.Contains(sj, []byte("wall_limit")) {
		t.Fatalf("a plain error is counted as a wall stop: %v\n%s", meta.WallLimit, sj)
	}
	if w := ErroredWarning(1, 0, 4); strings.Contains(w, "wall limit") {
		t.Fatalf("warning without wall stops names them: %q", w)
	}
}

// The warning names a single wall-limit seed too (the boundary: wallLimit
// counts from one, not from two — every other fixture has exactly two).
func TestErroredWarningOneWallSeed(t *testing.T) {
	w := ErroredWarning(1, 1, 2)
	if !strings.HasPrefix(w, "WARNING: 1 of 2 seeds errored (50.0%, over 1%) (1 of them stopped by the wall limit") {
		t.Fatalf("warning with exactly one wall-limit seed: %q", w)
	}
}

// Resuming a shard whose seeds a bound stopped does not run any seed again:
// the shard is complete (shard.json), so Run refuses the key.
func TestBoundsResumeNotRerun(t *testing.T) {
	ctx := context.Background()
	be := backends(t)["dir"]
	tgt := boundTarget{runs: new(atomic.Int64)}
	spec := Spec{Target: tgt, Identity: id, A: 1, B: 8, Jobs: 2}
	if _, err := Run(ctx, spec, be); err != nil {
		t.Fatal(err)
	}
	if n := tgt.runs.Load(); n != 8 {
		t.Fatalf("first run ran %d seeds, want 8", n)
	}
	_, err := Run(ctx, spec, be)
	if !errors.Is(err, ErrShardExists) {
		t.Fatalf("resume of a shard with wall-limit seeds: err %v, want ErrShardExists", err)
	}
	if n := tgt.runs.Load(); n != 8 {
		t.Fatalf("resume ran %d more seeds, want 0", n-8)
	}
}

// WallStopped is an allowlist of the two bound classes, matched as a
// prefix: the other error classes, a class named mid-text, and a near miss
// are not wall stops.
func TestWallStopped(t *testing.T) {
	for _, tc := range []struct {
		err  string
		want bool
	}{
		{"wall limit: seed 1 did not finish", true},
		{"timeout: seed 1 did not finish", true},
		{"wall limit:", true},
		{"", false},
		{"boom", false},
		{"watchdog: seed 1 stopped by the D4 watchdog", false},
		{"panic: wall limit: x", false},
		{"seed 1: timeout: x", false},
		{"wall limit seed 1", false},
		{"Wall limit: seed 1", false},
		{" timeout: x", false},
	} {
		if got := WallStopped(tc.err); got != tc.want {
			t.Errorf("WallStopped(%q) = %v, want %v", tc.err, got, tc.want)
		}
	}
}
