package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/shard"
)

// verdictTarget is a small in-memory target for `mangosim hashes -verdict`: seed
// 1 ok, seed 2 violating with two classes, seed 3 inconclusive, seed 4
// errored (Collect refuses an errored seed, so the fixture stops at 3 and the
// errored kind is pinned by shard's TestVerdicts).
type verdictTarget struct{}

func (verdictTarget) Name() string                                       { return "verdictfake" }
func (verdictTarget) Options() json.RawMessage                           { return json.RawMessage(`{}`) }
func (verdictTarget) Artifacts(uint64, *shard.Outcome) map[string][]byte { return nil }

func (verdictTarget) Run(seed uint64) (*shard.Outcome, error) {
	switch seed {
	case 2:
		return &shard.Outcome{TraceSHA256: fmt.Sprintf("sha%d", seed), Bad: true,
			Violations: []checker.Violation{checker.NewViolation("b: two"), checker.NewViolation("a: one")}, Summary: "bad"}, nil
	case 3:
		return &shard.Outcome{TraceSHA256: fmt.Sprintf("sha%d", seed),
			Inconclusive: []string{"why"}, Summary: "inconclusive"}, nil
	case 4:
		return nil, errors.New("boom")
	}
	return &shard.Outcome{TraceSHA256: fmt.Sprintf("sha%d", seed), Summary: "ok"}, nil
}

// `mangosim hashes -verdict` prints the four columns of targethash.sh's hash
// files from a real summary.jsonl (shard.Run wrote it); without -verdict the
// two-column shape is unchanged.
func TestHashesVerdict(t *testing.T) {
	dir := t.TempDir()
	be, err := shard.Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	spec := shard.Spec{Target: verdictTarget{}, Identity: shard.Identity{Image: digest, GuestSHA256: "g"}, A: 1, B: 3, Jobs: 2}
	if _, err := shard.Run(context.Background(), spec, be); err != nil {
		t.Fatal(err)
	}
	rc, got, se := hashes("-seeds", "1:3", "-verdict", dir)
	if rc != 0 {
		t.Fatalf("hashes -verdict rc=%d: %s", rc, se)
	}
	want := "1 sha1 ok -\n2 sha2 violating a,b\n3 sha3 inconclusive -\n"
	if got != want {
		t.Fatalf("hashes -verdict:\n%s\nwant:\n%s", got, want)
	}
	rc, got, _ = hashes("-seeds", "1:3", dir)
	if rc != 0 || got != "1 sha1\n2 sha2\n3 sha3\n" {
		t.Fatalf("hashes without -verdict: rc=%d\n%s", rc, got)
	}
	// a bad flag value still exits 2
	if rc, _, _ := hashes("-verdict=maybe", dir); rc != 2 {
		t.Fatalf("-verdict=maybe rc=%d, want 2", rc)
	}
}
