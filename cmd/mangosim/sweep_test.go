package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
)

const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

var planted = []string{"-bug", "nosync", "-mix", "power=1,powerall=2,kill=1", "-faults", "4", "-stop", "8s"}

func buildRaft(t *testing.T) (string, []byte) {
	t.Helper()
	if testing.Short() {
		t.Skip("builds the raft guest")
	}
	out := filepath.Join(t.TempDir(), "raft.wasm")
	gocmd, err := goenv.Tool()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(gocmd, "build", "-trimpath", "-buildvcs=false", "-o", out, "./raftguest")
	cmd.Dir = "../.."
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building raft guest: %v\n%s", err, b)
	}
	wasm, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return out, wasm
}

// sweep runs `mangosim sweep` in-process with -cache nightlyCache(), so every
// sweep in the package shares one memoized Compiler (compilerFor) and the
// guest compiles once. A caller-supplied -cache would silently override that
// (the last flag wins), so it is refused.
func sweep(t *testing.T, wasmPath, dir, seeds string, opts []string, extra ...string) (int, string, string) {
	t.Helper()
	for _, a := range append(append([]string(nil), extra...), opts...) {
		if a == "-cache" || a == "--cache" || strings.HasPrefix(a, "-cache=") || strings.HasPrefix(a, "--cache=") {
			t.Fatalf("sweep: the test helper owns -cache (nightlyCache, one shared Compiler); drop %q", a)
		}
	}
	var so, se bytes.Buffer
	rc := sweepCmd(sweepArgs(wasmPath, dir, seeds, opts, extra...), &so, &se)
	return rc, so.String(), se.String()
}

// sweepArgs is the command line sweep runs: the shard digest, the seeds, the
// out dir, the wasm, -j 2 and the package's one compile cache, then extra
// (the caller's harness flags, e.g. -j 1: the last one wins) and the target's
// opts. sweepProc's child (TestSweepSyncCostHelper) is given the same line.
func sweepArgs(wasmPath, dir, seeds string, opts []string, extra ...string) []string {
	return append([]string{"--shard", digest, "--seeds", seeds, "--out", dir, "-wasm", wasmPath, "-j", "2", "-cache", nightlyCache()}, append(append([]string(nil), extra...), opts...)...)
}

func hashes(args ...string) (int, string, string) {
	var so, se bytes.Buffer
	rc := hashesCmd(args, &so, &se)
	return rc, so.String(), se.String()
}

// The sweep --seeds parse refuses trailing text after the second number (an
// Sscanf leftover that used to be ignored, e.g. "5:7x") and keeps a good a:b.
func TestSweepSeedsParse(t *testing.T) {
	rc, _, se := sweep(t, "missing.wasm", t.TempDir(), "5:7x", nil)
	if rc != 2 || !strings.Contains(se, "bad --seeds (want a:b): 5:7x") {
		t.Errorf("bad --seeds: rc=%d\n%s", rc, se)
	}
	// A good a:b passes the seeds check: the sweep fails later, on the wasm.
	rc, _, se = sweep(t, "missing.wasm", t.TempDir(), "3:7", nil)
	if rc != 2 || strings.Contains(se, "bad --seeds") || !strings.Contains(se, "no such file") {
		t.Errorf("good a:b: rc=%d\n%s", rc, se)
	}
}

// The hashes -seeds parse under the same rule, and refuses an inverted range
// (the r.B < r.A check after the parse stays live).
func TestHashesSeedsParse(t *testing.T) {
	rc, _, se := hashes("-seeds", "5:7x", t.TempDir())
	if rc != 2 || !strings.Contains(se, "bad -seeds (want a:b): 5:7x") {
		t.Errorf("bad -seeds: rc=%d\n%s", rc, se)
	}
	rc, _, se = hashes("-seeds", "9:3", t.TempDir())
	if rc != 2 || !strings.Contains(se, "bad -seeds (want a:b): 9:3") {
		t.Errorf("inverted -seeds: rc=%d\n%s", rc, se)
	}
	// A good a:b passes the seeds check: the run fails later, on the dir.
	rc, _, se = hashes("-seeds", "1:3", filepath.Join(t.TempDir(), "missing"))
	if rc != 2 || strings.Contains(se, "bad -seeds") || !strings.Contains(se, "not a directory") {
		t.Errorf("good a:b: rc=%d\n%s", rc, se)
	}
}

// failSeeds lists the seeds that have artifacts under a shard directory.
func failSeeds(t *testing.T, shardDir string) []string {
	ents, err := os.ReadDir(filepath.Join(shardDir, "fail"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var s []string
	for _, e := range ents {
		s = append(s, e.Name())
	}
	sort.Strings(s)
	return s
}

func shardDirs(t *testing.T, dir string) []string {
	m, err := filepath.Glob(filepath.Join(dir, "raft", "*", "*"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(m)
	return m
}

// Two shards of a planted-bug sweep write one record per seed, with the guest
// sha, image digest and options in each; their merged hashes equal
// single-process scenario.Run; failing seeds have a header-carrying trace and
// faults.json. `mangosim hashes` accepts the set and refuses broken copies of it.
func TestSweepShardsMatchSingleRuns(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	dir := t.TempDir()
	for _, r := range []string{"1:4", "5:8"} {
		if rc, so, se := sweep(t, wasmPath, dir, r, planted); rc != 0 {
			t.Fatalf("sweep %s rc=%d\n%s\n%s", r, rc, so, se)
		}
	}
	rc, got, he := hashes("-seeds", "1:8", dir)
	if rc != 0 {
		t.Fatalf("hashes rc=%d %s", rc, he)
	}
	o := sim.Defaults()
	o.Bugs, o.MixSpec, o.Faults, o.StopAt = "nosync", "power=1,powerall=2,kill=1", 4, 8e9
	if err := host.ParseMix(o.MixSpec, &o.Mix); err != nil {
		t.Fatal(err)
	}
	var want strings.Builder
	bad := map[uint64]bool{}
	for s := uint64(1); s <= 8; s++ {
		out, err := scenario.Run(wasm, s, o)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&want, "%d %s\n", s, out.Result.TraceHash)
		bad[s] = out.Bad()
	}
	if got != want.String() {
		t.Fatalf("sharded hashes differ from single runs:\n%s\nwant\n%s", got, want.String())
	}

	sha := host.NewHeader(wasm, 0, nil, disk.Strict).GuestSHA256
	nbad := 0
	dirs := shardDirs(t, dir)
	if len(dirs) != 2 {
		t.Fatalf("shard dirs %v", dirs)
	}
	for _, pre := range dirs {
		b, err := os.ReadFile(filepath.Join(pre, "summary.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		recs, err := shard.ReadSummary(b)
		if err != nil || len(recs) != 4 {
			t.Fatalf("%s: %d records, %v", pre, len(recs), err)
		}
		for _, r := range recs {
			var oj map[string]any
			if r.Image != digest || r.GuestSHA256 != sha || r.Host == "" || r.Go == "" || r.OK == bad[r.Seed] ||
				json.Unmarshal(r.Options, &oj) != nil || oj["bugs"] != "nosync" || oj["faults"] != float64(4) {
				t.Errorf("record %+v (bad=%v)", r, bad[r.Seed])
			}
			_, terr := os.Stat(filepath.Join(pre, "fail", fmt.Sprint(r.Seed), "trace.txt"))
			if (terr == nil) != bad[r.Seed] {
				t.Errorf("seed %d bad=%v but trace.txt err=%v", r.Seed, bad[r.Seed], terr)
			}
			if !bad[r.Seed] {
				continue
			}
			nbad++
			tr, _ := os.ReadFile(filepath.Join(pre, "fail", fmt.Sprint(r.Seed), "trace.txt"))
			h, body, err := host.ReadTraceFile(tr, host.TraceForView)
			if err != nil || h.GuestSHA256 != sha || h.Seed != r.Seed || len(body) == 0 {
				t.Errorf("seed %d trace header %+v err=%v", r.Seed, h, err)
			}
			if got := strings.Join(h.Args, " "); !strings.Contains(got, fmt.Sprintf("-seed %d", r.Seed)) || !strings.Contains(got, "-bug nosync") {
				t.Errorf("replay args %q", got)
			}
			fj, _ := os.ReadFile(filepath.Join(pre, "fail", fmt.Sprint(r.Seed), "faults.json"))
			// D2: faults.json is a real plan; run through its own args (as
			// `raftsim -plan` does) it reproduces the seed's trace exactly.
			p, _, err := host.ParsePlan(fj)
			if err != nil || p.Seed != r.Seed || len(p.Faults) != 4 || p.Target != "raft" || !strings.Contains(strings.Join(p.Args, " "), "-bug nosync") {
				t.Errorf("seed %d faults.json %s err=%v", r.Seed, fj, err)
				continue
			}
			po := sim.Defaults()
			pfs := flag.NewFlagSet("plan", flag.ContinueOnError)
			resolve := sim.Register(pfs, &po)
			if err := pfs.Parse(p.Args); err != nil || resolve() != nil {
				t.Fatalf("plan args %v: %v", p.Args, err)
			}
			po.Plan = p
			pr, err := scenario.Run(wasm, p.Seed, po)
			if err != nil {
				t.Fatal(err)
			}
			if pr.Result.TraceHash != r.TraceSHA256 {
				t.Errorf("seed %d: plan run hash %s, sweep record %s", r.Seed, pr.Result.TraceHash, r.TraceSHA256)
			}
		}
	}
	if nbad == 0 {
		t.Error("the planted bug produced no failing seed; the artifact paths were not exercised")
	}

	// B2: hashes refuses unusable sets, with the problem on stderr.
	if rc, _, se := hashes("-seeds", "1:12", dir); rc != 2 || !strings.Contains(se, "want 1:12") {
		t.Errorf("missing tail shard: rc=%d %q", rc, se)
	}
	if rc, _, se := hashes("-seeds", "1:8", dir, dir); rc != 2 || !strings.Contains(se, "duplicate seeds") {
		t.Errorf("same shards twice: rc=%d %q", rc, se)
	}
	if rc, _, se := hashes(); rc != 2 || !strings.Contains(se, "usage") {
		t.Errorf("no args: rc=%d %q", rc, se)
	}
	if rc, _, se := hashes(filepath.Join(dir, "nope")); rc != 2 || !strings.Contains(se, "not a directory") {
		t.Errorf("bad dir: rc=%d %q", rc, se)
	}
	second := dirs[1]
	if err := os.Rename(filepath.Join(second, "shard.json"), filepath.Join(second, "shard.json.away")); err != nil {
		t.Fatal(err)
	}
	if rc, _, se := hashes(dir); rc != 2 || !strings.Contains(se, "without shard.json") {
		t.Errorf("absent shard.json: rc=%d %q", rc, se)
	}
	os.Rename(filepath.Join(second, "shard.json.away"), filepath.Join(second, "shard.json"))
	if err := os.Rename(second, filepath.Join(t.TempDir(), "away")); err != nil {
		t.Fatal(err)
	}
	if rc, _, se := hashes("-seeds", "1:8", dir); rc != 2 || !strings.Contains(se, "want 1:8") {
		t.Errorf("missing shard: rc=%d %q", rc, se)
	}
}

// B1, the reviewer's repro: seeds 8:13 (2:7 before stream layout 2, which has
// no failing seed of 2:7 since) with -bug nosync, then without it, into
// the same --out. The second run must not see the first run's failures, and
// the first run's results must be untouched. A repeat of a finished shard is
// refused. `mangosim hashes` refuses the mixed-options directory.
func TestSweepRerunWithOtherOptionsKeepsResultsApart(t *testing.T) {
	wasmPath, _ := buildRaft(t)
	dir := t.TempDir()
	rest := planted[2:] // the options without -bug nosync
	if rc, so, se := sweep(t, wasmPath, dir, "8:13", planted); rc != 0 {
		t.Fatalf("with bug: rc=%d\n%s\n%s", rc, so, se)
	}
	withBug := shardDirs(t, dir)
	if len(withBug) != 1 || len(failSeeds(t, withBug[0])) == 0 {
		t.Fatalf("first run: dirs %v fail %v", withBug, failSeeds(t, withBug[0]))
	}
	firstFail := failSeeds(t, withBug[0])
	if rc, so, se := sweep(t, wasmPath, dir, "8:13", rest); rc != 0 {
		t.Fatalf("without bug: rc=%d\n%s\n%s", rc, so, se)
	}
	all := shardDirs(t, dir)
	if len(all) != 2 {
		t.Fatalf("both runs share one directory: %v", all)
	}
	for _, d := range all {
		var m shard.Meta
		b, err := os.ReadFile(filepath.Join(d, "shard.json"))
		if err != nil || json.Unmarshal(b, &m) != nil {
			t.Fatal(err)
		}
		var bad []string
		for _, s := range m.Bad {
			bad = append(bad, fmt.Sprint(s))
		}
		sort.Strings(bad)
		if got := failSeeds(t, d); fmt.Sprint(got) != fmt.Sprint(bad) {
			t.Errorf("%s: fail/ holds %v but shard.json says bad_seeds %v (stale artifacts)", d, got, bad)
		}
		if d == withBug[0] && fmt.Sprint(failSeeds(t, d)) != fmt.Sprint(firstFail) {
			t.Errorf("the first run's artifacts changed: %v -> %v", firstFail, failSeeds(t, d))
		}
	}
	// Same key again: refused.
	if rc, _, se := sweep(t, wasmPath, dir, "8:13", planted); rc != 2 || !strings.Contains(se, "refusing to overwrite") {
		t.Errorf("repeat of a finished shard: rc=%d %q", rc, se)
	}
	// Two configurations in one directory are not a result set.
	if rc, _, se := hashes(dir); rc != 2 || !(strings.Contains(se, "mixed options") && strings.Contains(se, "duplicate seeds")) {
		t.Errorf("mixed options: rc=%d %q", rc, se)
	}
	// An errored seed (empty hash) is refused: simulate by blanking one hash.
	only := t.TempDir()
	if rc, so, se := sweep(t, wasmPath, only, "2:4", rest); rc != 0 {
		t.Fatalf("rc=%d\n%s\n%s", rc, so, se)
	}
	sum := filepath.Join(shardDirs(t, only)[0], "summary.jsonl")
	b, _ := os.ReadFile(sum)
	recs, _ := shard.ReadSummary(b)
	b = bytes.Replace(b, []byte(recs[1].TraceSHA256), nil, 1)
	os.WriteFile(sum, b, 0o644)
	if rc, _, se := hashes(only); rc != 2 || !strings.Contains(se, "empty trace hash") {
		t.Errorf("empty hash: rc=%d %q", rc, se)
	}
}

// The shard line's kinds= tally is exactly the records' own faults fields in
// summary.jsonl, each seed counted once per kind (a seed with two kill lines
// counts kill once), a sweep whose seeds saw no fault prints kinds=map[],
// and every registry target reports the kinds (targets' FillFaults),
// so a disk-full mix shows the disk-full kind on the raft target's line. The
// per-seed counting itself is pinned in shard (TestRunCountsFaultSeeds over
// a fake target, TestFaultKindsCountDeferredKillOnce and friends over real
// traces), the printed line byte for byte in TestShardLineFaultKinds, and
// this test ties the printed map to whatever the records say.
func TestSweepPrintsFaultKindCounts(t *testing.T) {
	wasmPath, _ := buildRaft(t)
	for _, tc := range []struct {
		name      string
		opts      []string
		seeds     string
		n         int      // records expected in summary.jsonl
		faultsOn  bool     // every record must name the kinds its plan fired
		seenKinds []string // kinds the mix must show, bare or outside:-prefixed
	}{
		{"faults on", planted, "1:4", 4, true, nil},
		{"faults off", []string{"-faults", "0", "-stop", "4s"}, "1:2", 2, false, nil},
		{"disk-full mix", []string{"-faults", "2", "-mix", "diskfull=1", "-stop", "8s"}, "1:2", 2, true, []string{shard.FaultDiskFull}},
	} {
		dir := t.TempDir()
		rc, so, se := sweep(t, wasmPath, dir, tc.seeds, tc.opts)
		if rc != 0 {
			t.Fatalf("%s: sweep rc=%d\n%s\n%s", tc.name, rc, so, se)
		}
		dirs := shardDirs(t, dir)
		if len(dirs) != 1 {
			t.Fatalf("%s: shard dirs %v", tc.name, dirs)
		}
		b, err := os.ReadFile(filepath.Join(dirs[0], "summary.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		recs, err := shard.ReadSummary(b)
		if err != nil || len(recs) != tc.n {
			t.Fatalf("%s: %d records, %v", dirs[0], len(recs), err)
		}
		// Each seed counts once per kind: dedupe within a record, then
		// tally. fmt prints the map keys sorted, as sweepCmd prints
		// Meta.FaultSeeds.
		want := map[string]int{}
		for _, r := range recs {
			seen := map[string]bool{}
			for _, k := range r.Faults {
				seen[k] = true
			}
			for k := range seen {
				want[k]++
			}
		}
		if wantLine := fmt.Sprintf("kinds=%v", want); !strings.Contains(so, wantLine) {
			t.Errorf("%s: shard line kinds= does not match the records' faults fields:\nwant %s\ngot  %s", tc.name, wantLine, so)
		}
		if tc.faultsOn {
			for _, r := range recs {
				if len(r.Faults) == 0 {
					t.Errorf("%s: seed %d faults %v, want the kinds its plan fired", tc.name, r.Seed, r.Faults)
				}
			}
			for _, k := range tc.seenKinds {
				if want[k] == 0 && want[shard.FaultOutsidePrefix+k] == 0 {
					t.Errorf("%s: kinds tally %v lacks %s (bare or outside:)", tc.name, want, k)
				}
			}
		}
		if tc.name == "faults off" {
			// No fault was exercised at all: the literal empty map.
			if !strings.Contains(so, "kinds=map[]") {
				t.Errorf("faults-off sweep does not print kinds=map[]:\n%s", so)
			}
			for _, r := range recs {
				if len(r.Faults) > 0 {
					t.Errorf("seed %d exercised faults with -faults 0: %v", r.Seed, r.Faults)
				}
			}
		}
	}
}

// shardLine pins the printed shard line byte for byte with a non-empty kinds=
// tally, the new disk-full kind included. The end-to-end test above ties the
// printed map to the records; the map's formatting lives here. fmt prints the
// map keys sorted.
func TestShardLineFaultKinds(t *testing.T) {
	meta := &shard.Meta{
		Shard:      "00000001-00000004-r1",
		Runs:       4,
		Bad:        []uint64{3},
		FaultSeeds: map[string]int{"kill": 2, "partition": 1, "disk-full": 1},
	}
	line := shardLine(meta, digest, "cafebabedeadbeefcafebabedeadbeefcafebabedeadbeefcafebabedeadbeef",
		2*time.Millisecond, 2, shard.DirBackend{Root: "/tmp/sbx"}, "raft/sha256-0123456789abcdef/00000001-00000004-r1/")
	want := "shard 00000001-00000004-r1 image=" + digest + " guest=cafebabedead runs=4 bad=1 [3] errors=0 inconclusive=0" +
		" kinds=map[disk-full:1 kill:2 partition:1] wall=2ms seeds/s=2000.00 (j=2)" +
		" -> /tmp/sbx/raft/sha256-0123456789abcdef/00000001-00000004-r1/\n"
	if line != want {
		t.Errorf("shard line mismatch:\nwant %q\ngot  %q", want, line)
	}
}

// The compile cache: a fresh cache dir is a miss (warned about on stderr); a
// second shard against the same dir hits and stays quiet. This runs the real
// binary: inside a test process the host keeps compiled guests in memory, so
// the on-disk cache is never consulted twice.
func TestSweepWarnsOnCompileCacheMiss(t *testing.T) {
	wasmPath, _ := buildRaft(t)
	bin := filepath.Join(t.TempDir(), "mangosim")
	gocmd, err := goenv.Tool()
	if err != nil {
		t.Fatal(err)
	}
	build := exec.Command(gocmd, "build", "-o", bin, ".")
	if b, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building mangosim: %v\n%s", err, b)
	}
	cache := t.TempDir()
	run := func(seed string) string {
		cmd := exec.Command(bin, "sweep", "--shard", digest, "--seeds", seed, "--out", t.TempDir(), "-wasm", wasmPath,
			"-cache", cache, "-stop", "3s", "-faults", "1", "-j", "1")
		var se bytes.Buffer
		cmd.Stderr = &se
		if err := cmd.Run(); err != nil {
			t.Fatalf("%v\n%s", err, se.String())
		}
		return se.String()
	}
	if se := run("1:1"); !strings.Contains(se, "compile cache miss") {
		t.Fatalf("cold cache: no warning, stderr %q", se)
	}
	if se := run("2:2"); strings.Contains(se, "compile cache miss") {
		t.Fatalf("warm cache: warned: %q", se)
	}
}

func TestSweepUsageAndValidation(t *testing.T) {
	var so, se bytes.Buffer
	if rc := sweepCmd([]string{"--seeds", "1:2"}, &so, &se); rc != 2 || !strings.Contains(se.String(), "usage") {
		t.Fatalf("rc=%d %q", rc, se.String())
	}
	wasm := filepath.Join(t.TempDir(), "x.wasm")
	os.WriteFile(wasm, []byte("\x00asm\x01\x00\x00\x00"), 0o644)
	for _, bad := range []string{"warmup", "sha256:abc", "sha256:" + strings.Repeat("G", 64), "md5:" + strings.Repeat("a", 64), digest + "0"} {
		se.Reset()
		if rc := sweepCmd([]string{"--shard", bad, "--seeds", "1:2", "--out", t.TempDir(), "-wasm", wasm}, &so, &se); rc != 2 || !strings.Contains(se.String(), "bad --shard") {
			t.Errorf("--shard %q accepted: rc=%d %q", bad, rc, se.String())
		}
	}
	se.Reset()
	if rc := sweepCmd([]string{"--shard", digest, "--seeds", "1:2", "--out", "gs://bucket/p", "-wasm", wasm}, &so, &se); rc != 2 || !strings.Contains(se.String(), "cloud backends are not built yet") {
		t.Fatalf("gs:// rc=%d %q", rc, se.String())
	}
	se.Reset()
	if rc := sweepCmd([]string{"--shard", digest, "--seeds", "1:2", "--out", t.TempDir(), "-wasm", wasm, "-mix", "bogus=1"}, &so, &se); rc != 2 || !strings.Contains(se.String(), "unknown fault kind") {
		t.Fatalf("bad mix rc=%d %q", rc, se.String())
	}
	se.Reset()
	if rc := sweepCmd([]string{"--shard", digest, "--seeds", "1:2", "--out", t.TempDir(), "-wasm", wasm, "-target", "nosuch"}, &so, &se); rc != 2 || !strings.Contains(se.String(), "unknown target") {
		t.Fatalf("-target nosuch rc=%d %q", rc, se.String())
	}
}
