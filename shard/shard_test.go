package shard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
)

// fakeTarget is deterministic in the seed. Without bug, seeds divisible by 7
// "fail"; with bug, seeds 2, 3 and 7 fail. Seed errSeed (if non-zero) errors.
type fakeTarget struct {
	bug     bool
	errSeed uint64
}

func (fakeTarget) Name() string { return "fake" }
func (t fakeTarget) Options() json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"bug":%v}`, t.bug))
}
func (t fakeTarget) Run(seed uint64) (*Outcome, error) {
	if seed == t.errSeed {
		return nil, errors.New("boom")
	}
	h := sha256.Sum256([]byte(fmt.Sprint("trace", seed)))
	o := &Outcome{TraceSHA256: hex.EncodeToString(h[:]), Steps: int64(seed), Summary: "ok"}
	if t.bug && (seed == 2 || seed == 3 || seed == 7) || !t.bug && seed%7 == 0 {
		o.Bad, o.Violations, o.Trace = true, []checker.Violation{checker.NewViolation("v")}, []byte(fmt.Sprintf("trace of %d\n", seed))
	}
	return o, nil
}
func (t fakeTarget) Artifacts(seed uint64, o *Outcome) map[string][]byte {
	return map[string][]byte{"trace.txt": o.Trace, "faults.json": []byte(fmt.Sprintf(`{"seed":%d}`, seed))}
}

var id = Identity{Image: "sha256:abc123", GuestSHA256: "guestsha", Host: "h", Go: "go1.27.3"}

func backends(t *testing.T) map[string]Backend {
	be, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	obj, err := Open("gs://bkt/some/prefix", &MemClient{})
	if err != nil {
		t.Fatal(err)
	}
	return map[string]Backend{"dir": be, "object": obj}
}

// Both backends satisfy one contract.
func TestBackendContract(t *testing.T) {
	ctx := context.Background()
	for name, be := range backends(t) {
		t.Run(name, func(t *testing.T) {
			if _, err := be.Get(ctx, "a/missing"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("Get missing: %v", err)
			}
			for k, v := range map[string]string{"a/1": "one", "a/b/2": "two", "a2/3": "x", "c/3": "three"} {
				if err := be.Put(ctx, k, []byte(v)); err != nil {
					t.Fatal(err)
				}
			}
			if err := be.Put(ctx, "a/1", []byte("uno")); err != nil { // replace
				t.Fatal(err)
			}
			if b, err := be.Get(ctx, "a/1"); err != nil || string(b) != "uno" {
				t.Fatalf("Get after replace: %q %v", b, err)
			}
			keys, err := be.List(ctx, "a/")
			if err != nil || strings.Join(keys, ",") != "a/1,a/b/2" {
				t.Fatalf("List a/: %v %v", keys, err)
			}
			for _, bad := range []string{"", "/abs", "../x", "a/../../x", "a//b", "a/./b"} {
				if err := be.Put(ctx, bad, nil); err == nil {
					t.Errorf("Put(%q) accepted", bad)
				}
			}
			if err := be.DeletePrefix(ctx, "a/"); err != nil {
				t.Fatal(err)
			}
			if err := be.DeletePrefix(ctx, "nothing/"); err != nil {
				t.Fatalf("DeletePrefix of nothing: %v", err)
			}
			all, _ := be.List(ctx, "")
			if strings.Join(all, ",") != "a2/3,c/3" {
				t.Fatalf("after DeletePrefix(a/): %v (a2/3 must survive)", all)
			}
		})
	}
}

func TestOpenObjectStubWithoutClient(t *testing.T) {
	const want = "shard: object storage client not linked in (cloud backends are not built yet); use a directory" // in words: no plan code (it said "W2")
	if _, err := Open("gs://bkt/p", nil); !errors.Is(err, ErrNoObjectClient) || err.Error() != want {
		t.Fatalf("got %v, want ErrNoObjectClient with the text %q", err, want)
	}
	if _, err := Open("gs:///p", &MemClient{}); err == nil {
		t.Fatal("bucketless URL accepted")
	}
}

func TestRunWritesRecordsAndFailureArtifacts(t *testing.T) {
	ctx := context.Background()
	for name, be := range backends(t) {
		t.Run(name, func(t *testing.T) {
			spec := Spec{Target: fakeTarget{errSeed: 13}, Identity: id, A: 1, B: 30, Jobs: 4}
			meta, err := Run(ctx, spec, be)
			if err != nil {
				t.Fatal(err)
			}
			p := spec.Prefix()
			if !strings.HasPrefix(p, "fake/sha256-abc123/1-30-") || len(p) != len("fake/sha256-abc123/1-30-")+16+1 {
				t.Fatalf("prefix %q", p)
			}
			sum, err := be.Get(ctx, p+"summary.jsonl")
			if err != nil {
				t.Fatal(err)
			}
			recs, err := ReadSummary(sum)
			if err != nil || len(recs) != 30 {
				t.Fatalf("%d records, %v", len(recs), err)
			}
			for i, r := range recs {
				if r.Seed != uint64(i+1) {
					t.Fatalf("record %d has seed %d: not sorted", i, r.Seed)
				}
				if r.Image != id.Image || r.GuestSHA256 != id.GuestSHA256 || r.Host != id.Host || r.Go != id.Go || canon(r.Options) != `{"bug":false}` {
					t.Fatalf("seed %d missing identity or options: %+v", r.Seed, r)
				}
				if r.Seed == 13 && r.Error != "boom" {
					t.Errorf("seed 13: %+v", r)
				}
			}
			if fmt.Sprint(meta.Bad) != "[7 14 21 28]" || fmt.Sprint(meta.Errors) != "[13]" || meta.Runs != 30 || meta.RunID != spec.RunID() {
				t.Fatalf("meta %+v", meta)
			}
			if _, err := be.Get(ctx, p+"shard.json"); err != nil {
				t.Fatal(err)
			}
			keys, _ := be.List(ctx, p+"fail/")
			if len(keys) != 8 { // 4 failing seeds x (trace.txt, faults.json)
				t.Fatalf("fail artifacts: %v", keys)
			}
			if b, _ := be.Get(ctx, p+"fail/14/faults.json"); string(b) != `{"seed":14}` {
				t.Fatalf("faults.json: %q", b)
			}
		})
	}
}

// The reviewer's repro (B1): the same range under different options, then
// with a different guest or image, into one backend. Each run has its own key
// and nothing from the first run is visible in the second. A finished key is
// refused; an unfinished one is cleared, never merged into.
func TestDifferentConfigsNeverShareAKey(t *testing.T) {
	ctx := context.Background()
	for name, be := range backends(t) {
		t.Run(name, func(t *testing.T) {
			bugged := Spec{Target: fakeTarget{bug: true}, Identity: id, A: 2, B: 7, Jobs: 2}
			clean := Spec{Target: fakeTarget{}, Identity: id, A: 2, B: 7, Jobs: 2}
			m1, err := Run(ctx, bugged, be)
			if err != nil || fmt.Sprint(m1.Bad) != "[2 3 7]" {
				t.Fatalf("bugged run: %+v %v", m1, err)
			}
			m2, err := Run(ctx, clean, be)
			if err != nil {
				t.Fatal(err)
			}
			if bugged.Prefix() == clean.Prefix() {
				t.Fatal("options are not in the key")
			}
			if fmt.Sprint(m2.Bad) != "[7]" { // without the bug only seed 7 fails (7 % 7 == 0)
				t.Fatalf("clean run reports bad seeds %v", m2.Bad)
			}
			if stale, _ := be.List(ctx, clean.Prefix()+"fail/"); len(stale) != 2 {
				t.Fatalf("clean run's failure artifacts are not just seed 7's: %v", stale)
			}
			if kept, _ := be.List(ctx, bugged.Prefix()+"fail/"); len(kept) != 6 {
				t.Fatalf("the first run's artifacts were disturbed: %v", kept)
			}
			// A rebuilt guest or a new image under the same options: new keys too.
			g := id
			g.GuestSHA256 = "other"
			i2 := id
			i2.Image = "sha256:def"
			for _, other := range []Spec{{Target: fakeTarget{}, Identity: g, A: 2, B: 7}, {Target: fakeTarget{}, Identity: i2, A: 2, B: 7}} {
				if other.RunID() == clean.RunID() {
					t.Errorf("run id ignores identity %+v", other.Identity)
				}
			}
			// Same key again: refused, nothing rewritten.
			before, _ := be.Get(ctx, clean.Prefix()+"shard.json")
			if _, err := Run(ctx, clean, be); !errors.Is(err, ErrShardExists) {
				t.Fatalf("re-run of a finished shard: %v", err)
			}
			if after, _ := be.Get(ctx, clean.Prefix()+"shard.json"); !bytes.Equal(before, after) {
				t.Fatal("shard.json rewritten")
			}
			// An unfinished attempt (no shard.json) is cleared, not merged into.
			part := Spec{Target: fakeTarget{}, Identity: id, A: 100, B: 103}
			be.Put(ctx, part.Prefix()+"fail/999/trace.txt", []byte("stale"))
			be.Put(ctx, part.Prefix()+"summary.jsonl", []byte("stale\n"))
			if _, err := Run(ctx, part, be); err != nil {
				t.Fatal(err)
			}
			if _, err := be.Get(ctx, part.Prefix()+"fail/999/trace.txt"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("leftover of an unfinished attempt survived: %v", err)
			}
		})
	}
}

func collectAll(t *testing.T, bes ...Backend) (string, error) {
	t.Helper()
	recs, err := Collect(context.Background(), bes, nil)
	return Hashes(recs), err
}

// 10 shards equal one run, hash for hash.
func TestShardsEqualSingleRun(t *testing.T) {
	ctx := context.Background()
	single, _ := Open(t.TempDir(), nil)
	if _, err := Run(ctx, Spec{Target: fakeTarget{}, Identity: id, A: 1, B: 100, Jobs: 8}, single); err != nil {
		t.Fatal(err)
	}
	sharded, _ := Open(t.TempDir(), nil)
	for i := uint64(0); i < 10; i++ {
		if _, err := Run(ctx, Spec{Target: fakeTarget{}, Identity: id, A: 1 + i*10, B: 10 + i*10, Jobs: 3}, sharded); err != nil {
			t.Fatal(err)
		}
	}
	a, err := collectAll(t, single)
	if err != nil {
		t.Fatal(err)
	}
	b, err := collectAll(t, sharded)
	if err != nil {
		t.Fatal(err)
	}
	if a != b || strings.Count(a, "\n") != 100 {
		t.Fatalf("sharded hashes differ from single run:\n%s\nvs\n%s", a, b)
	}
	// Shards spread over several backends merge too.
	half1, _ := Open(t.TempDir(), nil)
	half2, _ := Open(t.TempDir(), nil)
	Run(ctx, Spec{Target: fakeTarget{}, Identity: id, A: 1, B: 50}, half1)
	Run(ctx, Spec{Target: fakeTarget{}, Identity: id, A: 51, B: 100}, half2)
	if c, err := collectAll(t, half2, half1); err != nil || c != a {
		t.Fatalf("two backends: %v", err)
	}
}

// B2: Collect refuses every kind of unusable result set, naming the problem.
func TestCollectRefusesBadSets(t *testing.T) {
	ctx := context.Background()
	mk := func(t *testing.T, specs ...Spec) Backend {
		be, _ := Open(t.TempDir(), nil)
		for _, s := range specs {
			if _, err := Run(ctx, s, be); err != nil {
				t.Fatal(err)
			}
		}
		return be
	}
	ok := func(a, b uint64) Spec { return Spec{Target: fakeTarget{}, Identity: id, A: a, B: b} }
	cases := []struct {
		name string
		be   func(t *testing.T) Backend
		want *Range
		msg  string
	}{
		{"complete", func(t *testing.T) Backend { return mk(t, ok(1, 50), ok(51, 100)) }, &Range{1, 100}, ""},
		{"missing middle shard", func(t *testing.T) Backend { return mk(t, ok(1, 50), ok(101, 150)) }, nil, "missing seeds 51:100"},
		{"missing last shard", func(t *testing.T) Backend { return mk(t, ok(1, 50), ok(51, 100)) }, &Range{1, 200}, "want 1:200"},
		{"missing first shard", func(t *testing.T) Backend { return mk(t, ok(51, 100)) }, &Range{1, 100}, "want 1:100"},
		{"overlapping shards", func(t *testing.T) Backend { return mk(t, ok(1, 60), ok(51, 100)) }, nil, "duplicate seeds"},
		{"errored seed", func(t *testing.T) Backend {
			return mk(t, Spec{Target: fakeTarget{errSeed: 5}, Identity: id, A: 1, B: 10})
		}, nil, "seed 5 errored"},
		{"mixed image", func(t *testing.T) Backend {
			i2 := id
			i2.Image = "sha256:other"
			return mk(t, ok(1, 50), Spec{Target: fakeTarget{}, Identity: i2, A: 51, B: 100})
		}, nil, "mixed image digests"},
		{"mixed guest", func(t *testing.T) Backend {
			g := id
			g.GuestSHA256 = "other"
			return mk(t, ok(1, 50), Spec{Target: fakeTarget{}, Identity: g, A: 51, B: 100})
		}, nil, "mixed guest shas"},
		{"mixed options", func(t *testing.T) Backend {
			return mk(t, ok(1, 50), Spec{Target: fakeTarget{bug: true}, Identity: id, A: 51, B: 100})
		}, nil, "mixed options"},
		{"absent shard.json", func(t *testing.T) Backend {
			be := mk(t, ok(1, 50), ok(51, 100))
			s := ok(51, 100)
			be.(DirBackend).DeletePrefix(ctx, s.Prefix()+"shard.json")
			return be
		}, nil, "summary.jsonl without shard.json"},
		{"absent summary", func(t *testing.T) Backend {
			be := mk(t, ok(1, 50))
			be.(DirBackend).DeletePrefix(ctx, ok(1, 50).Prefix()+"summary.jsonl")
			return be
		}, nil, "shard.json without summary.jsonl"},
		{"empty trace hash", func(t *testing.T) Backend {
			be := mk(t, ok(1, 3))
			k := ok(1, 3).Prefix() + "summary.jsonl"
			b, _ := be.Get(ctx, k)
			b = bytes.Replace(b, []byte(`"trace_sha256":"`+fakeHash(2)+`",`), nil, 1)
			be.Put(ctx, k, b)
			return be
		}, nil, "empty trace hash"},
		{"truncated summary", func(t *testing.T) Backend {
			be := mk(t, ok(1, 10))
			k := ok(1, 10).Prefix() + "summary.jsonl"
			b, _ := be.Get(ctx, k)
			be.Put(ctx, k, b[:len(b)/2+1])
			return be
		}, nil, "summary.jsonl"},
		{"nothing", func(t *testing.T) Backend { be, _ := Open(t.TempDir(), nil); return be }, nil, "no shards"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			recs, err := Collect(ctx, []Backend{c.be(t)}, c.want)
			if c.msg == "" {
				if err != nil || len(recs) != 100 {
					t.Fatalf("want ok: %d records, %v", len(recs), err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.msg) {
				t.Fatalf("want an error containing %q, got %v (%d records)", c.msg, err, len(recs))
			}
			if recs != nil {
				t.Fatal("records returned with an error")
			}
		})
	}
}

func fakeHash(seed uint64) string {
	h := sha256.Sum256([]byte(fmt.Sprint("trace", seed)))
	return hex.EncodeToString(h[:])
}

func TestRunRejectsBadSpec(t *testing.T) {
	be, _ := Open(t.TempDir(), nil)
	for _, s := range []Spec{
		{Target: fakeTarget{}, Identity: id, A: 5, B: 4},
		{Target: fakeTarget{}, Identity: Identity{GuestSHA256: "g"}, A: 1, B: 2},
		{Target: fakeTarget{}, Identity: Identity{Image: "i"}, A: 1, B: 2},
	} {
		if _, err := Run(context.Background(), s, be); err == nil {
			t.Errorf("accepted %+v", s)
		}
	}
}

func TestSummaryIsByteStable(t *testing.T) {
	ctx := context.Background()
	var outs [][]byte
	for _, jobs := range []int{1, 7} {
		be, _ := Open(t.TempDir(), nil)
		spec := Spec{Target: fakeTarget{}, Identity: id, A: 1, B: 50, Jobs: jobs}
		if _, err := Run(ctx, spec, be); err != nil {
			t.Fatal(err)
		}
		b, _ := be.Get(ctx, spec.Prefix()+"summary.jsonl")
		outs = append(outs, b)
	}
	if !bytes.Equal(outs[0], outs[1]) {
		t.Fatal("summary.jsonl depends on -j")
	}
}
