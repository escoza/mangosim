package shard

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
)

// knownTarget is a target that judges: seeds 1 and 4 are known-bad (ids
// "k1","k2"; 4 also warns, the known-warn shape), seed 2 plain bad, seed 3
// ok, seed 5 inconclusive with Known set (a target that judges an outcome
// it did not mark bad: Known on a record is data, Meta.Known holds bad
// seeds only), seed 6 errored.
type knownTarget struct{}

func (knownTarget) Name() string             { return "known" }
func (knownTarget) Options() json.RawMessage { return json.RawMessage(`{}`) }
func (knownTarget) Run(seed uint64) (*Outcome, error) {
	if seed == 6 {
		return nil, errors.New("boom")
	}
	o := &Outcome{TraceSHA256: "sha", Summary: "s"}
	switch seed {
	case 1, 4:
		o.Bad, o.Violations, o.Known = true, []checker.Violation{checker.NewViolation("v")}, []string{"k1", "k2"}
	case 2:
		o.Bad, o.Violations = true, []checker.Violation{checker.NewViolation("v")}
	case 5:
		o.Inconclusive, o.Known = []string{"w"}, []string{"k1"}
	}
	if seed == 4 {
		o.Inconclusive = []string{"w"} // known-warn: bad, known, never ok
	}
	return o, nil
}
func (knownTarget) Artifacts(seed uint64, o *Outcome) map[string][]byte {
	return map[string][]byte{"trace.txt": []byte("t")}
}

// TestRecordKnownRoundTrip pins Outcome.Known's path into the shard's
// files: the record's known field in summary.jsonl (ReadSummary keeps it),
// and Meta.Known in shard.json, the bad seeds a row explains, as a subset
// of Bad (a known seed is a bad seed), never an inconclusive or errored one.
func TestRecordKnownRoundTrip(t *testing.T) {
	ctx := context.Background()
	be, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	spec := Spec{Target: knownTarget{}, Identity: id, A: 1, B: 6, Jobs: 2}
	meta, err := Run(ctx, spec, be)
	if err != nil {
		t.Fatal(err)
	}
	if want := []uint64{1, 4}; !slices.Equal(meta.Known, want) {
		t.Fatalf("meta.Known = %v, want the known bad seeds %v", meta.Known, want)
	}
	if want := []uint64{1, 2, 4}; !slices.Equal(meta.Bad, want) {
		t.Fatalf("meta.Bad = %v, want %v (the known seeds stay bad)", meta.Bad, want)
	}
	if want := []uint64{5}; !slices.Equal(meta.Inconclusive, want) {
		t.Fatalf("meta.Inconclusive = %v, want %v", meta.Inconclusive, want)
	}
	if want := []uint64{6}; !slices.Equal(meta.Errors, want) {
		t.Fatalf("meta.Errors = %v, want %v", meta.Errors, want)
	}
	sum, err := be.Get(ctx, spec.Prefix()+"summary.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	shardJSON, err := be.Get(ctx, spec.Prefix()+"shard.json")
	if err != nil {
		t.Fatal(err)
	}
	var onDisk Meta
	if err := json.Unmarshal(shardJSON, &onDisk); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(onDisk.Known, []uint64{1, 4}) {
		t.Errorf("shard.json known_seeds = %v, want [1 4]", onDisk.Known)
	}
	recs, err := ReadSummary(sum)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 6 || recs[0].Seed != 1 {
		t.Fatalf("records %d (first seed %d), want 6 from seed 1", len(recs), recs[0].Seed)
	}
	for _, c := range []struct {
		seed  uint64
		known []string
	}{
		{1, []string{"k1", "k2"}},
		{2, nil},
		{3, nil},
		{4, []string{"k1", "k2"}},
		{5, []string{"k1"}}, // copied to the record even off a bad seed
		{6, nil},
	} {
		i := int(c.seed) - 1
		if !slices.Equal(recs[i].Known, c.known) {
			t.Errorf("record %d known %v, want %v", c.seed, recs[i].Known, c.known)
		}
	}
	// The jsonl form: a record with ids carries "known":[...], one without
	// omits the field (every earlier summary.jsonl stays byte-identical).
	// Each want is its own substring: the record's field order is the
	// struct's, not the assertion's.
	lines := strings.Split(strings.TrimRight(string(sum), "\n"), "\n")
	for _, c := range []struct {
		seed uint64
		want []string // nil = the field must be absent
	}{
		{1, []string{`"known":["k1","k2"]`}},
		{2, nil},
		{4, []string{`"inconclusive":["w"]`, `"known":["k1","k2"]`}},
	} {
		line := lines[c.seed-1]
		if len(c.want) == 0 {
			if strings.Contains(line, `"known":`) {
				t.Errorf("record %d carries a known field: %s", c.seed, line)
			}
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(line, w) {
				t.Errorf("record %d is missing %s: %s", c.seed, w, line)
			}
		}
	}
}

// oneKnownTarget is a target whose every bad seed is explained by exactly
// one known-bug row (Known of length 1).
type oneKnownTarget struct{}

func (oneKnownTarget) Name() string             { return "oneknown" }
func (oneKnownTarget) Options() json.RawMessage { return json.RawMessage(`{}`) }
func (oneKnownTarget) Run(seed uint64) (*Outcome, error) {
	o := &Outcome{TraceSHA256: "sha", Summary: "s", Bad: true,
		Violations: []checker.Violation{checker.NewViolation("v")}, Known: []string{"only"}}
	return o, nil
}
func (oneKnownTarget) Artifacts(seed uint64, o *Outcome) map[string][]byte {
	return map[string][]byte{"trace.txt": []byte("t")}
}

// TestRecordKnownSingleRow pins that a seed explained by exactly one
// known-bug row lands in Meta.Known (shard.json "known_seeds"): the guard
// is len(r.Known) > 0, not > 1 (review #884 r1 item 3; the round-trip test
// above only used seeds with two ids, so "> 1" survived it).
func TestRecordKnownSingleRow(t *testing.T) {
	ctx := context.Background()
	be, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	spec := Spec{Target: oneKnownTarget{}, Identity: id, A: 1, B: 3, Jobs: 2}
	meta, err := Run(ctx, spec, be)
	if err != nil {
		t.Fatal(err)
	}
	want := []uint64{1, 2, 3}
	if !slices.Equal(meta.Known, want) {
		t.Fatalf("meta.Known = %v, want every bad seed %v (one known row each)", meta.Known, want)
	}
	shardJSON, err := be.Get(ctx, spec.Prefix()+"shard.json")
	if err != nil {
		t.Fatal(err)
	}
	var onDisk Meta
	if err := json.Unmarshal(shardJSON, &onDisk); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(onDisk.Known, want) {
		t.Errorf("shard.json known_seeds = %v, want %v", onDisk.Known, want)
	}
}

// fieldsTarget writes the PR-4 record fields: seed 1 clean with ops, seed 2
// bad with none (a violation with no op: the field is omitempty, the tag
// counts are not), seed 3 clean with a damaged liveness violation.
type fieldsTarget struct{}

func (fieldsTarget) Name() string             { return "fields" }
func (fieldsTarget) Options() json.RawMessage { return json.RawMessage(`{}`) }
func (fieldsTarget) Run(seed uint64) (*Outcome, error) {
	o := &Outcome{TraceSHA256: "sha", Summary: "s", ClientOps: 9, LivenessDamaged: seed == 3}
	if seed == 2 {
		o.Bad = true
		o.Violations = []checker.Violation{checker.NewViolation("v")}
		o.ClientOps = 0 // a violation with no op: omitempty drops the field
	}
	return o, nil
}
func (fieldsTarget) Artifacts(seed uint64, o *Outcome) map[string][]byte {
	return nil
}

// TestRecordFieldsRoundTrip pins the PR-4 record fields' path into
// summary.jsonl: client_ops omitempty (present on a clean seed, absent at 0),
// amnesia_tagged/amnesia_untagged/liveness_damaged always present, so a
// reader can tell a record written before refactor step 15 PR-4 (no fields)
// from a zero count.
func TestRecordFieldsRoundTrip(t *testing.T) {
	ctx := context.Background()
	be, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	spec := Spec{Target: fieldsTarget{}, Identity: id, A: 1, B: 3, Jobs: 2}
	if _, err := Run(ctx, spec, be); err != nil {
		t.Fatal(err)
	}
	sum, err := be.Get(ctx, spec.Prefix()+"summary.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	want := map[uint64]map[string]any{
		1: {"client_ops": 9.0, "amnesia_tagged": 0.0, "amnesia_untagged": 0.0, "liveness_damaged": false},
		2: {"amnesia_tagged": 0.0, "amnesia_untagged": 0.0, "liveness_damaged": false},
		3: {"client_ops": 9.0, "liveness_damaged": true},
	}
	for _, ln := range strings.Split(strings.TrimRight(string(sum), "\n"), "\n") {
		var rec struct {
			Seed            uint64 `json:"seed"`
			ClientOps       int    `json:"client_ops"`
			AmnesiaTagged   int    `json:"amnesia_tagged"`
			AmnesiaUntagged int    `json:"amnesia_untagged"`
			LivenessDamaged bool   `json:"liveness_damaged"`
			Raw             map[string]any
		}
		if err := json.Unmarshal([]byte(ln), &rec); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(ln), &rec.Raw); err != nil {
			t.Fatal(err)
		}
		for k, w := range want[rec.Seed] {
			if rec.Raw[k] != w {
				t.Errorf("seed %d: %s = %v, want %v (line: %s)", rec.Seed, k, rec.Raw[k], w, ln)
			}
		}
		if _, ok := rec.Raw["client_ops"]; rec.Seed == 2 && ok {
			t.Errorf("seed 2: client_ops present at 0, want omitted (omitempty)")
		}
	}
}

// bucketsTarget's seed 1 has two tagged state machine safety violations
// (around an untagged one: the labels are sorted and distinct, not adjacent
// duplicates) and an untagged election safety; seed 2 a damaged no core leader and an
// undamaged client stuck; seed 3 is clean.
type bucketsTarget struct{}

func (bucketsTarget) Name() string             { return "bkt" }
func (bucketsTarget) Options() json.RawMessage { return json.RawMessage(`{}`) }
func (bucketsTarget) Run(seed uint64) (*Outcome, error) {
	o := &Outcome{TraceSHA256: "sha", Summary: "s", ClientOps: 9}
	switch seed {
	case 1:
		o.Violations = []checker.Violation{
			checker.NewViolation("state machine safety: index 5 applied twice [node-amnesia: n0.1 at 2.1s]"),
			checker.NewViolation("election safety: term 3 won by n1.0 and n2.1"),
			checker.NewViolation("state machine safety: index 6 applied twice"),
			checker.NewViolation("state machine safety: index 7 applied twice [node-amnesia: n0.1 at 2.1s]"),
		}
	case 2:
		o.Violations = []checker.Violation{
			checker.NewViolation("liveness: no core leader within 1s of 10s [core-damaged-before-at: n0 disk: EIO at 2s]"),
			checker.NewViolation("liveness: client stuck within 1s of 10s"),
		}
	}
	o.Bad = len(o.Violations) > 0
	return o, nil
}
func (bucketsTarget) Artifacts(seed uint64, o *Outcome) map[string][]byte { return nil }

// TestRecordBuckets pins Record.Buckets through summary.jsonl: every class
// maps to the sorted distinct labels of its own violations (a mixed seed's
// classes are not smeared over by its tag), and a clean record has none.
func TestRecordBuckets(t *testing.T) {
	ctx := context.Background()
	be, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	spec := Spec{Target: bucketsTarget{}, Identity: id, A: 1, B: 3, Jobs: 2}
	if _, err := Run(ctx, spec, be); err != nil {
		t.Fatal(err)
	}
	sum, err := be.Get(ctx, spec.Prefix()+"summary.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	recs, err := ReadSummary(sum)
	if err != nil {
		t.Fatal(err)
	}
	want := map[uint64]string{
		1: `{"election safety":["-"],"state machine safety":["-","[amnesia]"]}`,
		2: `{"liveness":["client stuck","no core leader [damaged]"]}`,
		3: `null`,
	}
	if len(recs) != len(want) {
		t.Fatalf("%d records, want %d:\n%s", len(recs), len(want), sum)
	}
	for _, r := range recs {
		got, _ := json.Marshal(r.Buckets)
		if string(got) != want[r.Seed] {
			t.Errorf("seed %d: buckets = %s, want %s", r.Seed, got, want[r.Seed])
		}
	}
	if !strings.Contains(string(sum), `"classes":["election safety","state machine safety"],"buckets":{"election safety":["-"],"state machine safety":["-","[amnesia]"]}`) {
		t.Errorf("summary.jsonl lacks seed 1's buckets beside its classes:\n%s", sum)
	}
	if strings.Count(string(sum), `"buckets"`) != 2 {
		t.Errorf("want buckets on the 2 bad records only (omitted on clean seed 3):\n%s", sum)
	}
}
