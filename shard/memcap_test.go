package shard

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
)

// sealTarget answers every seed with a fresh outcome from mk.
type sealTarget struct {
	fakeTarget
	mk func() *Outcome // the seed's outcome; called once per Run
}

func (t sealTarget) Run(uint64) (*Outcome, error) { return t.mk(), nil }

// TestSealBoundaries: the boundary rows of the runner's seal. A FromRun
// outcome whose run the cap refused nothing is recorded exactly as before
// (byte-identical record); a capped one is never clean, each reason listed
// once after the target's own, the trace kept; a bad seed stays bad with
// the reasons alongside; a literal Outcome (no FromRun) is left alone.
func TestSealBoundaries(t *testing.T) {
	res := func(hit []string) *host.Result {
		return &host.Result{TraceHash: "abc", Trace: []byte("t\n"), Steps: 7, MemCapHit: hit}
	}
	for _, c := range []struct {
		name   string
		mk     func() *Outcome
		ok     bool
		bad    bool
		inconc string
		trace  bool
	}{
		{"nil hit, no reason", func() *Outcome { return FromRun(res(nil)) }, true, false, "[]", false},
		{"empty hit, no reason", func() *Outcome { return FromRun(res([]string{})) }, true, false, "[]", false},
		{"nil hit, target reason", func() *Outcome {
			o := FromRun(res(nil))
			o.Inconclusive, o.Trace = []string{"w"}, []byte("t\n")
			return o
		}, false, false, "[w]", true},
		{"hit, no reason", func() *Outcome { return FromRun(res([]string{"n0.0"})) }, false, false, "[memory cap: n0.0]", true},
		{"hit, target reason", func() *Outcome {
			o := FromRun(res([]string{"n0.0"}))
			o.Inconclusive = []string{"w"}
			return o
		}, false, false, "[w memory cap: n0.0]", true},
		{"hit, already listed", func() *Outcome {
			o := FromRun(res([]string{"n0.0"}))
			o.Inconclusive = []string{"w", "memory cap: n0.0"}
			return o
		}, false, false, "[w memory cap: n0.0]", true},
		{"two hits, bad", func() *Outcome {
			o := FromRun(res([]string{"n0.0", "n1.0"}))
			o.Bad, o.Violations = true, []checker.Violation{checker.NewViolation("v")}
			return o
		}, false, true, "[memory cap: n0.0 memory cap: n1.0]", true},
		{"literal, no reason", func() *Outcome { return &Outcome{TraceSHA256: "abc"} }, true, false, "[]", false},
		{"literal, bad", func() *Outcome {
			return &Outcome{TraceSHA256: "abc", Bad: true, Violations: []checker.Violation{checker.NewViolation("v")}, Trace: []byte("t\n")}
		}, false, true, "[]", true},
	} {
		ctx := context.Background()
		be := backends(t)["dir"]
		spec := Spec{Target: sealTarget{mk: c.mk}, Identity: id, A: 1, B: 1, Jobs: 1}
		if _, err := Run(ctx, spec, be); err != nil {
			t.Fatal(err)
		}
		sum, err := be.Get(ctx, spec.Prefix()+"summary.jsonl")
		if err != nil {
			t.Fatal(err)
		}
		recs, _ := ReadSummary(sum)
		r := recs[0]
		tr, terr := be.Get(ctx, spec.Prefix()+"fail/1/trace.txt")
		trace := terr == nil && len(tr) > 0
		if r.OK != c.ok || (r.Violations > 0) != c.bad || fmt.Sprint(r.Inconclusive) != c.inconc || trace != c.trace {
			t.Errorf("%s: ok=%v bad=%v inconclusive=%q trace %v, want ok=%v bad=%v %s trace %v", c.name, r.OK, r.Violations > 0, r.Inconclusive, trace, c.ok, c.bad, c.inconc, c.trace)
		}
		if b, _ := json.Marshal(r); c.ok && bytes.Contains(b, []byte(`"inconclusive"`)) {
			t.Errorf("%s: an uncapped clean record carries an inconclusive key: %s", c.name, b)
		}
	}
}

// memCapTarget: seed 3's guest hit the -mem cap (inconclusive), seed 4 hit
// it and has a violation (bad, the reason alongside), seed 5 is
// inconclusive for another reason, the rest are clean. Reasons come from
// MemCapReasons of a host.Result.MemCapHit, as the sweep targets build them.
type memCapTarget struct{ fakeTarget }

func (t memCapTarget) Run(seed uint64) (*Outcome, error) {
	o, err := t.fakeTarget.Run(seed)
	if err != nil {
		return nil, err
	}
	o.Bad, o.Violations, o.Trace = false, nil, nil
	hit := map[uint64][]string{3: {"n0.2"}, 4: {"n0.0", "n1.1"}}[seed]
	o.Inconclusive = MemCapReasons(hit)
	switch seed {
	case 4:
		o.Bad, o.Violations = true, []checker.Violation{checker.NewViolation("v")}
	case 5:
		o.Inconclusive = append(o.Inconclusive, "porcupine timed out")
	}
	if o.Bad || len(o.Inconclusive) > 0 {
		o.Trace = []byte(fmt.Sprintf("trace %d\n", seed))
	}
	return o, nil
}

// MemCapReasons names each refused incarnation and nothing else: no hit,
// no reason (a reason on a seed the cap never refused would make a clean
// seed inconclusive).
func TestMemCapReasons(t *testing.T) {
	if r := MemCapReasons(nil); r != nil {
		t.Fatalf("no hit gave reasons %q", r)
	}
	if r := MemCapReasons([]string{}); r != nil {
		t.Fatalf("an empty hit list gave reasons %q", r)
	}
	if got := fmt.Sprintf("%q", MemCapReasons([]string{"n0.3", "n1.0"})); got != `["memory cap: n0.3" "memory cap: n1.0"]` {
		t.Fatalf("reasons %s", got)
	}
	for _, tc := range []struct {
		reasons []string
		want    bool
	}{
		{nil, false},
		{[]string{"porcupine timed out"}, false},
		{[]string{"x memory cap: n0.1"}, false},
		{[]string{"memory cap n0.1"}, false},
		{[]string{"porcupine timed out", "memory cap: n0.1"}, true},
		{[]string{"memory cap: n0.1"}, true},
		{[]string{"memory cap: n0.1", "porcupine timed out"}, true},
	} {
		if got := MemCapped(tc.reasons); got != tc.want {
			t.Errorf("MemCapped(%q) = %v, want %v", tc.reasons, got, tc.want)
		}
	}
}

// A capped seed is not clean: its record carries the class, shard.json
// lists it under mem_cap_seeds (inconclusive or bad alike), and a seed
// inconclusive for another reason is not listed.
func TestMemCapSeeds(t *testing.T) {
	ctx := context.Background()
	be := backends(t)["dir"]
	spec := Spec{Target: memCapTarget{}, Identity: id, A: 1, B: 6, Jobs: 2}
	meta, err := Run(ctx, spec, be)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(meta.MemCap, meta.Inconclusive, meta.Bad); got != "[3 4] [3 5] [4]" {
		t.Fatalf("mem cap, inconclusive, bad = %s, want [3 4] [3 5] [4]", got)
	}
	sum, err := be.Get(ctx, spec.Prefix()+"summary.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	recs, _ := ReadSummary(sum)
	for _, r := range recs {
		if want := r.Seed < 3 || r.Seed > 5; r.OK != want {
			t.Errorf("seed %d ok=%v, want %v", r.Seed, r.OK, want)
		}
		if r.Seed == 3 && fmt.Sprint(r.Inconclusive) != "[memory cap: n0.2]" {
			t.Errorf("seed 3 reasons %q", r.Inconclusive)
		}
	}
}
