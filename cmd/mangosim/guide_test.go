package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"go.escoza.com/mangosim/guide"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"
)

var guideGuest struct {
	once sync.Once
	path string
	wasm []byte
}

// removeGuideGuest deletes the temp dir guideRaft made; TestMain calls it.
func removeGuideGuest() {
	if guideGuest.path != "" {
		os.RemoveAll(filepath.Dir(guideGuest.path))
	}
}

// guideRaft builds the raft guest once per test binary (the guide tests run
// at -count=50).
func guideRaft(t *testing.T) (string, []byte) {
	t.Helper()
	guideGuest.once.Do(func() {
		_, w := buildRaft(t) // its dir goes with the first test; keep a copy
		dir, err := os.MkdirTemp("", "guide-raft")
		if err != nil {
			t.Fatal(err)
		}
		guideGuest.path = filepath.Join(dir, "raft.wasm")
		if err := os.WriteFile(guideGuest.path, w, 0o644); err != nil {
			t.Fatal(err)
		}
		guideGuest.wasm = w
	})
	if guideGuest.wasm == nil {
		t.Skip("raft guest not built")
	}
	return guideGuest.path, guideGuest.wasm
}

// Short runs: faults land in the 2s..4s part of the fault window.
var guideOpts = []string{"-stop", "4s", "-faults", "4"}

func runGuide(t *testing.T, args ...string) string {
	t.Helper()
	var out, errb bytes.Buffer
	if code := guideCmd(append(append([]string{"-cache", nightlyCache()}, args...), guideOpts...), &out, &errb); code != 0 {
		t.Fatalf("mangosim guide %v: exit %d\n%s%s", args, code, out.String(), errb.String())
	}
	return out.String()
}

func readLog(t *testing.T, dir string) []guide.Record {
	t.Helper()
	_, recs, err := readGuide(dir)
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

var cpuField = regexp.MustCompile(`"cpu_s":[0-9.e+-]+`)

// Q2 on the raft guest: a guided search replays exactly from its recorded
// choices (every run's trace hash), the same search with other -j writes the
// same log (CPU readings aside), and random mode is the sweep: each run is
// the seed's own run, trace for trace.
func TestGuideRaftReplay(t *testing.T) {
	wasmPath, wasm := guideRaft(t)
	dir := t.TempDir()
	g1, g2 := filepath.Join(dir, "g1"), filepath.Join(dir, "g2")
	runGuide(t, "-wasm", wasmPath, "-runs", "6", "-batch", "3", "-warmup", "2", "-j", "3", "-out", g1)
	runGuide(t, "-wasm", wasmPath, "-runs", "6", "-batch", "3", "-warmup", "2", "-j", "1", "-out", g2)
	l1, _ := os.ReadFile(filepath.Join(g1, "log.jsonl"))
	l2, _ := os.ReadFile(filepath.Join(g2, "log.jsonl"))
	if a, b := cpuField.ReplaceAll(l1, nil), cpuField.ReplaceAll(l2, nil); !bytes.Equal(a, b) {
		t.Fatalf("-j 3 and -j 1 logs differ:\n%s\n%s", a, b)
	}
	recs := readLog(t, g1)
	muts := 0
	for _, r := range recs {
		if r.Kind == guide.Mutate {
			muts++
		}
	}
	if len(recs) != 6 || muts == 0 {
		t.Fatalf("%d runs, %d mutants", len(recs), muts)
	}
	var out, errb bytes.Buffer
	if code := guideCmd([]string{"-cache", nightlyCache(), "-wasm", wasmPath, "-replay", g1, "-j", "3"}, &out, &errb); code != 0 ||
		!strings.Contains(out.String(), "6 runs, 0 differ") {
		t.Fatalf("replay: exit %d\n%s%s", code, out.String(), errb.String())
	}

	r1 := filepath.Join(dir, "r1")
	runGuide(t, "-wasm", wasmPath, "-mode", "random", "-first", "3", "-runs", "3", "-batch", "3", "-j", "3", "-out", r1)
	o := sim.Defaults()
	o.StopAt, o.Faults = 4e9, 4
	for _, r := range readLog(t, r1) {
		out, err := scenario.Run(wasm, r.Seed, o)
		if err != nil {
			t.Fatal(err)
		}
		if r.Kind != guide.Fresh || r.TraceSHA256 != out.Result.TraceHash {
			t.Fatalf("random run %d (seed %d): %s, the seed's own run %s", r.I, r.Seed, r.TraceSHA256, out.Result.TraceHash)
		}
	}
	var sum guideSummary
	b, _ := os.ReadFile(filepath.Join(r1, "summary.json"))
	if err := json.Unmarshal(b, &sum); err != nil || sum.Runs != 3 || sum.Coverage.Total == 0 || sum.Coverage.Total != len(sum.CoverKeys) {
		t.Fatalf("summary %+v %v", sum, err)
	}
}
