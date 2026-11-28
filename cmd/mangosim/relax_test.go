package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.escoza.com/mangosim/raftguest/scenario"
)

// relaxTags is seed -> relax tag ("" if the record has none) and seed -> trace
// hash, from the one shard directory under dir.
func relaxTags(t *testing.T, dir string) (tags map[uint64]string, traces map[uint64]string) {
	t.Helper()
	dirs := shardDirs(t, dir)
	if len(dirs) != 1 {
		t.Fatalf("shard dirs %v", dirs)
	}
	b, err := os.ReadFile(filepath.Join(dirs[0], "summary.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	tags, traces = map[uint64]string{}, map[uint64]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var r struct {
			Seed  uint64 `json:"seed"`
			OK    bool   `json:"ok"`
			Relax string `json:"relax"`
			Trace string `json:"trace_sha256"`
		}
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatal(err)
		}
		if r.OK && r.Relax != "" {
			t.Errorf("seed %d is clean but tagged %q", r.Seed, r.Relax)
		}
		tags[r.Seed], traces[r.Seed] = r.Relax, r.Trace
	}
	return tags, traces
}

// The relax check (swarm campaign 2026-11-02): a violating seed whose config
// uses a strict model is replayed once under the realistic ones and tagged in
// summary.jsonl and fail/<seed>/relax.json, and `mangosim replay` prints the same
// tag. With the torn crash under -fs posix (the posix torn rule, the only
// beyond-real model; under the default -fs ext4 a torn crash is already
// ordered, TestSweepRelaxDefaultNA) and -fsyncerr linux (real, kept as drawn
// in the relaxed run), the planted nosync
// sweep has seeds 2, 3 and 7 that still violate under -tornprofile ordered
// (survives) and seed 8 that is clean there (strict-only: a likely model
// artefact, not a causal A/B). Seed 7 violates since a power loss crashes the
// disk of a node whose process is down (#580): n1.0 is killed at 2.55 s with
// its unsynced raft log in the page cache (-bug nosync), the power-loss-all at
// 2.80 s now drops it, and n1.1 restarts with its log ending at index 1, not 34.
// The tag is metadata: -no-relax-check gives the same run id,
// traces and verdicts, minus the tags.
func TestSweepRelaxCheck(t *testing.T) {
	wasmPath, _ := buildRaft(t)
	opts := append(append([]string(nil), planted...), "-fs", "posix", "-fsyncerr", "linux")
	on, off := t.TempDir(), t.TempDir()
	if rc, so, se := sweep(t, wasmPath, on, "1:8", opts); rc != 0 {
		t.Fatalf("sweep rc=%d\n%s\n%s", rc, so, se)
	}
	if rc, so, se := sweep(t, wasmPath, off, "1:8", opts, "-no-relax-check"); rc != 0 {
		t.Fatalf("sweep -no-relax-check rc=%d\n%s\n%s", rc, so, se)
	}
	tags, traces := relaxTags(t, on)
	want := map[uint64]string{2: "survives", 3: "survives", 7: "survives", 8: "strict-only"}
	for s := uint64(1); s <= 8; s++ {
		if tags[s] != want[s] {
			t.Errorf("seed %d: relax tag %q, want %q", s, tags[s], want[s])
		}
	}

	// Metadata only: same run id (shard directory name), traces and failures.
	otags, otraces := relaxTags(t, off)
	for s, tag := range otags {
		if tag != "" {
			t.Errorf("-no-relax-check: seed %d tagged %q", s, tag)
		}
	}
	if !reflect.DeepEqual(traces, otraces) {
		t.Errorf("the tag changed a trace:\n%v\n%v", traces, otraces)
	}
	onDir, offDir := shardDirs(t, on)[0], shardDirs(t, off)[0]
	if a, b := filepath.Base(onDir), filepath.Base(offDir); a != b {
		t.Errorf("the tag changed the run id: %s vs %s", a, b)
	}
	if a, b := failSeeds(t, onDir), failSeeds(t, offDir); !reflect.DeepEqual(a, b) {
		t.Errorf("fail/ seeds differ: %v vs %v", a, b)
	}

	// fail/<seed>/relax.json carries the tag, the beyond-real models and the relaxed
	// run; only with the check on.
	for s, tag := range want {
		b, err := os.ReadFile(filepath.Join(onDir, "fail", fmt.Sprint(s), "relax.json"))
		if err != nil {
			t.Fatal(err)
		}
		var r scenario.RelaxResult
		if err := json.Unmarshal(b, &r); err != nil || r.Tag != tag || len(r.Beyond) == 0 || r.Summary == "" || r.Trace == "" {
			t.Errorf("seed %d relax.json = %s (%v)", s, b, err)
		}
		if r.Trace == traces[s] {
			t.Errorf("seed %d: the relaxed run has the strict run's trace: the models were not relaxed", s)
		}
		if _, err := os.Stat(filepath.Join(offDir, "fail", fmt.Sprint(s), "relax.json")); err == nil {
			t.Errorf("seed %d: -no-relax-check wrote relax.json", s)
		}
	}

	// mangosim replay prints the tag, with the same exit code either way.
	for s, tag := range want {
		trace := filepath.Join(onDir, "fail", fmt.Sprint(s), "trace.txt")
		var so, se bytes.Buffer
		rc := replayCmd([]string{"-wasm", wasmPath, trace}, &so, &se)
		if rc != 1 || !strings.Contains(so.String(), "relax-check: "+tag) {
			t.Errorf("replay seed %d: rc=%d, want 1 and relax-check: %s\n%s%s", s, rc, tag, so.String(), se.String())
		}
		so.Reset()
		if rc2 := replayCmd([]string{"-wasm", wasmPath, "-no-relax-check", trace}, &so, &se); rc2 != rc || strings.Contains(so.String(), "relax-check") {
			t.Errorf("replay -no-relax-check seed %d: rc=%d\n%s", s, rc2, so.String())
		}
	}
}

// A violating seed with no beyond-real model in its config is n/a: nothing to
// relax, no extra run, no relaxed trace. -fsyncerr linux and -netclose linux
// are real Linux behaviour, so drawing only them is still n/a.
func TestSweepRelaxNA(t *testing.T) {
	wasmPath, _ := buildRaft(t)
	dir := t.TempDir()
	opts := append(append([]string(nil), planted...), "-torn=false", "-fsyncerr", "linux", "-netclose", "linux")
	if rc, so, se := sweep(t, wasmPath, dir, "1:16", opts); rc != 0 {
		t.Fatalf("sweep rc=%d\n%s\n%s", rc, so, se)
	}
	tags, _ := relaxTags(t, dir)
	bad := 0
	for s, tag := range tags {
		if tag != "" {
			bad++
			if tag != "n/a" {
				t.Errorf("seed %d: tag %q, want n/a", s, tag)
			}
		}
	}
	if bad == 0 {
		t.Fatal("no seed in 1:16 violates with only fsyncerr/netclose linux")
	}
	b, err := os.ReadFile(filepath.Join(shardDirs(t, dir)[0], "fail", fmt.Sprint(firstTagged(tags)), "relax.json"))
	if err != nil || strings.Contains(string(b), "trace_sha256") {
		t.Errorf("n/a relax.json = %s (%v)", b, err)
	}
}

// A default sweep (ext4+linux, torn crash on, no model flag) has nothing
// beyond real: -fs ext4 already turns -tornprofile posix into the ordered
// rule (disk.Mode.EffectiveTornProfile), so every violating seed is n/a with
// no relaxed run, and mangosim replay of its trace prints n/a. Before the fix the
// planted sweep tagged seed 8 "survives" from a "relaxed" run identical to
// the strict one.
func TestSweepRelaxDefaultNA(t *testing.T) {
	wasmPath, _ := buildRaft(t)
	dir := t.TempDir()
	if rc, so, se := sweep(t, wasmPath, dir, "1:8", planted); rc != 0 {
		t.Fatalf("sweep rc=%d\n%s\n%s", rc, so, se)
	}
	tags, _ := relaxTags(t, dir)
	bad := 0
	for s, tag := range tags {
		if tag != "" {
			bad++
			if tag != scenario.RelaxNA {
				t.Errorf("seed %d: tag %q, want n/a", s, tag)
			}
		}
	}
	if bad == 0 {
		t.Fatal("no seed in 1:8 violates under the default model: nothing checked")
	}
	s := firstTagged(tags)
	onDir := shardDirs(t, dir)[0]
	b, err := os.ReadFile(filepath.Join(onDir, "fail", fmt.Sprint(s), "relax.json"))
	if err != nil || strings.Contains(string(b), "trace_sha256") || strings.Contains(string(b), "beyond_real") {
		t.Errorf("seed %d: n/a relax.json = %s (%v)", s, b, err)
	}
	var so, se bytes.Buffer
	if rc := replayCmd([]string{"-wasm", wasmPath, filepath.Join(onDir, "fail", fmt.Sprint(s), "trace.txt")}, &so, &se); rc != 1 ||
		!strings.Contains(so.String(), "relax-check: n/a\n") {
		t.Errorf("replay seed %d: rc=%d, want 1 and relax-check: n/a\n%s%s", s, rc, so.String(), se.String())
	}
}

func firstTagged(tags map[uint64]string) uint64 {
	var best uint64
	for s, tag := range tags {
		if tag != "" && (best == 0 || s < best) {
			best = s
		}
	}
	return best
}
