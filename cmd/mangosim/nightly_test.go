package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/nightly"
)

// nightlyConfig writes a config for the raft harness with the planted nosync
// bug as the scenario (so a small budget finds hits). The upstream fields are
// unused: the tests pass a prebuilt guest (-wasm).
func nightlyConfig(t *testing.T, dir, extra string) string {
	t.Helper()
	return nightlyConfigFrom(t, dir, extra, 1)
}

// nightlyConfigFrom is nightlyConfig with its seed budget starting at from.
func nightlyConfigFrom(t *testing.T, dir, extra string, from int) string {
	t.Helper()
	cfg := `
target: demo
harness_version: 1
upstream: {repo: https://example.invalid/raft, ref: main, module: github.com/hashicorp/raft}
build: {base_modfile: go.mod}
scenario: {args: ["-bug", "nosync", "-mix", "power=1,powerall=2,kill=1", "-faults", "4", "-stop", "8s"]}
seeds: {from: ` + strconv.Itoa(from) + `, budget: 6, shard_size: 3}
max_new_classes: 50
shrink_budget: 0
` + extra
	p := filepath.Join(dir, "demo.yaml")
	if err := os.WriteFile(p, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

const goodCases = `
regression:
  - {name: 695-seed1, plan: plans/695-seed1.json, expect: violates, class: log matching}
controls:
  - {name: nosync-calibration, seed: 2, args: ["-faults", "3", "-bug", "nosync", "-mix", "powerall=1", "-args", "-precheck"], expect: violates}
  - {name: clean-control, seed: 2, args: ["-faults", "3", "-mix", "powerall=1", "-args", "-precheck"], expect: clean}
`

// nightlyCache is one -cache directory shared by the package's nightly and
// sweep tests, removed by TestMain after the last test. compilerFor memoizes
// a host.Compiler per dir, so every test naming this dir shares one Compiler
// and the guest is compiled once for the package, not once per test.
var (
	nightlyCacheOnce sync.Once
	nightlyCacheDir  string
)

func nightlyCache() string {
	nightlyCacheOnce.Do(func() {
		d, err := os.MkdirTemp("", "mangosim-nightly-cache-")
		if err != nil {
			panic(err)
		}
		nightlyCacheDir = d
	})
	return nightlyCacheDir
}

// TestMain also checks that the package's tests leave the repository's own
// go.mod and go.sum byte-unchanged (a go command run in this module with a
// test's GOFLAGS=-mod=mod could rewrite them).
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == execCopyName {
		// The test binary serves as a rebuild's go test -exec tool the way
		// main() does for the command (execCopyCmd): an execBuildWasm the
		// tests run in-process hands its tool this binary's path, and the
		// generated test main would otherwise ignore the dispatch and run
		// the tests again.
		os.Exit(execCopyCmd(os.Args[2:], os.Stdout, os.Stderr))
	}
	modFiles := []string{"go.mod", "go.sum"}
	before := make([][]byte, len(modFiles))
	for i, f := range modFiles {
		modFiles[i], _ = filepath.Abs(filepath.Join("..", "..", f))
		before[i], _ = os.ReadFile(modFiles[i])
	}
	// The process and every go test -exec it starts get a compile cache of
	// their own (as sim's TestMain does), removed at the end: an unset
	// MANGOSIM_CACHE is the user's cache dir, which a test run must not grow
	// (fix round 1, item 2(a)). A helper process that was handed one (set,
	// even empty) keeps it.
	var cache string
	if _, ok := os.LookupEnv("MANGOSIM_CACHE"); !ok {
		var err error
		if cache, err = os.MkdirTemp("", "mangosim-cmd-cache-"); err != nil {
			panic(err)
		}
		os.Setenv("MANGOSIM_CACHE", cache)
	}
	code := m.Run()
	if cache != "" {
		os.RemoveAll(cache)
	}
	if nightlyCacheDir != "" {
		os.RemoveAll(nightlyCacheDir)
	}
	if raftWasmDirPath != "" {
		os.RemoveAll(raftWasmDirPath)
	}
	if fixtureWasmDirPath != "" {
		os.RemoveAll(fixtureWasmDirPath)
	}
	removeGuideGuest()
	removeReportFixture()
	removeByClassFixture()
	removeRebuildBin()
	for i, f := range modFiles {
		if after, _ := os.ReadFile(f); !bytes.Equal(after, before[i]) {
			fmt.Fprintf(os.Stderr, "TestMain: the tests changed %s\n", f)
			code = 1
		}
	}
	os.Exit(code)
}

func runNightly(args ...string) (int, string, string) {
	var so, se bytes.Buffer
	rc := nightlyCmd(args, &so, &se)
	return rc, so.String(), se.String()
}

// The nightly -seeds parse refuses trailing text after the second number (an
// Sscanf leftover that used to be ignored, e.g. "5:7x") and an inverted
// range, and keeps a good a:b.
func TestNightlySeedsParse(t *testing.T) {
	dir := t.TempDir()
	cfg := nightlyConfig(t, dir, goodCases)
	blocker := filepath.Join(dir, "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	rc, _, se := runNightly("-config", cfg, "-root", "../..", "-out", filepath.Join(blocker, "out"), "-seeds", "5:7x")
	if rc != 2 || !strings.Contains(se, "bad -seeds (want a:b): 5:7x") {
		t.Errorf("bad -seeds: rc=%d\n%s", rc, se)
	}
	rc, _, se = runNightly("-config", cfg, "-root", "../..", "-out", filepath.Join(blocker, "out"), "-seeds", "7:5")
	if rc != 2 || !strings.Contains(se, "bad -seeds (want a:b): 7:5") {
		t.Errorf("inverted -seeds: rc=%d\n%s", rc, se)
	}
	// A good a:b passes the seeds check: the night fails later, on -out (a
	// file in the path), never on seeds.
	rc, _, se = runNightly("-config", cfg, "-root", "../..", "-out", filepath.Join(blocker, "out"), "-seeds", "3:7")
	if rc != 2 || strings.Contains(se, "bad -seeds") || !strings.Contains(se, "not a directory") {
		t.Errorf("good a:b: rc=%d\n%s", rc, se)
	}
}

func loadRun(t *testing.T, out, id string) *nightly.RunReport {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(out, "demo", id, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	var r nightly.RunReport
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return &r
}

func loadClasses(t *testing.T, out string) *nightly.DB {
	t.Helper()
	db, err := nightly.LoadDB(filepath.Join(out, "demo"), "demo", 1)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

// One night end to end on a prebuilt guest: the controls and the 695 plan run
// first, the seed budget goes through the shard runner, every hit is replayed
// twice, the class is filed, and a second night re-files the same class under
// its existing entry. The dashboard is written next to run.json.
func TestNightlyEndToEnd(t *testing.T) {
	// The seed window nightFrom..nightFrom+5 holds a violating seed of the
	// scenario: at stream layout 2, seeds 1-7 are clean and 8 violates.
	const nightFrom = 3
	wasmPath, _ := buildRaft(t)
	dir, out := t.TempDir(), t.TempDir()
	cfg := nightlyConfigFrom(t, dir, goodCases, nightFrom)
	// -j 4: the six seeds are independent runs and the nightly sorts the
	// failing seeds by seed (failingSeeds) before it files hits, so the
	// stats, the filed hits and their order below do not move with the
	// parallelism; it only shortens the wall (R25, R27: not t.Parallel —
	// the night's own knob).
	common := []string{"-config", cfg, "-root", "../..", "-out", out, "-wasm", wasmPath, "-j", "4", "-cache", nightlyCache()}

	rc, so, se := runNightly(append(common, "-run-id", "n1")...)
	if rc != 0 {
		t.Fatalf("night 1: rc=%d\n%s\n%s", rc, so, se)
	}
	r1 := loadRun(t, out, "n1")
	if len(r1.Controls) != 2 || len(r1.Regression) != 1 {
		t.Fatalf("cases: %+v %+v", r1.Controls, r1.Regression)
	}
	if r1.Controls[0].Status != nightly.StatusFired || r1.Controls[1].Status != nightly.StatusClean || r1.Regression[0].Status != nightly.StatusStillPresent {
		t.Fatalf("controls %+v regression %+v", r1.Controls, r1.Regression)
	}
	s := r1.Seeds
	if s.Run != 6 || s.Shards != 2 || s.From != nightFrom || s.To != nightFrom+5 || s.Bad == 0 || s.Clean+s.Bad != 6 {
		t.Fatalf("seed stats: %+v", s)
	}
	if len(r1.Hits) == 0 || r1.NewClasses == 0 {
		t.Fatalf("hits: %+v new=%d", r1.Hits, r1.NewClasses)
	}
	h := r1.Hits[0]
	if h.TraceSHA == "" || len(h.Violations) == 0 || len(h.Classes) == 0 || !strings.Contains(h.Classes[0].Disposition, "new class") || len(h.FaultKinds) == 0 {
		t.Fatalf("hit: %+v", h)
	}
	// D9: every hit carries the disk model of its replay and its strictness
	// tags (metadata: a tagged hit is still filed as a hit). The nightly's
	// scenario names no model, so it runs the default, ext4+linux (WP4).
	for _, h := range r1.Hits {
		if h.DiskModel != "fsync=linux torn=ordered fs=ext4" {
			t.Errorf("hit seed %d: disk model %q", h.Seed, h.DiskModel)
		}
		for _, tag := range h.StrictTags {
			if !slices.Contains(disk.Tags, tag) {
				t.Errorf("hit seed %d: unknown tag %q", h.Seed, tag)
			}
		}
	}
	// The stored hit replays by itself, from the run directory: the guest is
	// found three directories above the trace.
	var rso, rse bytes.Buffer
	if rc := replayCmd([]string{filepath.Join(out, "demo", "n1", h.Dir, "trace.txt")}, &rso, &rse); rc != 1 || !strings.Contains(rso.String(), "trace identical") {
		t.Fatalf("replay of the stored hit: rc=%d\n%s\n%s", rc, rso.String(), rse.String())
	}
	for _, f := range []string{"dashboard.html", "run.json", "raft.wasm"} {
		if _, err := os.Stat(filepath.Join(out, "demo", "n1", f)); err != nil {
			t.Error(err)
		}
	}
	page, _ := os.ReadFile(filepath.Join(out, "demo", "index.html"))
	for _, want := range []string{"still present", "fired", h.Classes[0].ID, "Quiet night"} {
		if !strings.Contains(string(page), want) {
			t.Errorf("index.html lacks %q", want)
		}
	}
	db1 := loadClasses(t, out)
	if len(db1.Entries) != r1.NewClasses {
		t.Fatalf("classes after night 1: %d, new classes %d", len(db1.Entries), r1.NewClasses)
	}
	st, _ := nightly.LoadState(filepath.Join(out, "demo"))
	if st.NextSeed != nightFrom+6 {
		t.Fatalf("state: next seed %d, want %d", st.NextSeed, nightFrom+6)
	}

	// Night 2 replays the same seeds (-seeds), so it must meet the same
	// classes again: no new entry, no new class, the existing entries gain a night.
	rc, so, se = runNightly(append(common, "-run-id", "n2", "-seeds", fmt.Sprintf("%d:%d", nightFrom, nightFrom+5))...)
	if rc != 0 {
		t.Fatalf("night 2: rc=%d\n%s\n%s", rc, so, se)
	}
	r2 := loadRun(t, out, "n2")
	if len(r2.Hits) != len(r1.Hits) || r2.NewClasses != 0 {
		t.Fatalf("night 2 hits %d new %d, want %d known", len(r2.Hits), r2.NewClasses, len(r1.Hits))
	}
	for _, h2 := range r2.Hits {
		for _, c := range h2.Classes {
			if !strings.Contains(c.Disposition, "known class") {
				t.Errorf("disposition %q", c.Disposition)
			}
		}
	}
	db2 := loadClasses(t, out)
	if len(db2.Entries) != len(db1.Entries) {
		t.Fatalf("a known class was filed twice: %d entries, was %d", len(db2.Entries), len(db1.Entries))
	}
	for _, e := range db2.Entries {
		if e.Nights != 2 || e.FirstRun != "n1" || e.LastRun != "n2" {
			t.Errorf("entry %+v", e)
		}
	}
	if hist, _ := nightly.History(filepath.Join(out, "demo")); len(hist) != 2 {
		t.Fatalf("history: %d runs", len(hist))
	}
}

// A failed control freezes the target: the seed budget is not spent, no hit
// is filed, exit 1, and the freeze outlives the night until -unfreeze.
func TestNightlyControlFailureFreezes(t *testing.T) {
	wasmPath, _ := buildRaft(t)
	dir, out := t.TempDir(), t.TempDir()
	// The "clean" control carries the planted bug: it fires, so it fails.
	broken := `
controls:
  - {name: nosync-calibration, seed: 2, args: ["-faults", "3", "-bug", "nosync", "-mix", "powerall=1", "-args", "-precheck"], expect: violates}
  - {name: clean-control, seed: 2, args: ["-faults", "3", "-bug", "nosync", "-mix", "powerall=1", "-args", "-precheck"], expect: clean}
`
	common := []string{"-root", "../..", "-out", out, "-wasm", wasmPath, "-j", "2", "-cache", nightlyCache()}
	rc, so, se := runNightly(append(common, "-config", nightlyConfig(t, dir, broken), "-run-id", "n1")...)
	if rc != 1 || !strings.Contains(so, "FROZEN") {
		t.Fatalf("rc=%d (want 1)\n%s\n%s", rc, so, se)
	}
	r := loadRun(t, out, "n1")
	if !r.Frozen || r.Seeds.Run != 0 || len(r.Hits) != 0 || r.Controls[1].Status != nightly.StatusRegressed {
		t.Fatalf("frozen run: %+v", r)
	}
	if n := len(loadClasses(t, out).Entries); n != 0 {
		t.Fatalf("%d classes filed while frozen", n)
	}

	// Next night with the control fixed: still frozen until a human clears it.
	fixed := nightlyConfig(t, dir, goodCases)
	rc, so, se = runNightly(append(common, "-config", fixed, "-run-id", "n2")...)
	if rc != 1 || !loadRun(t, out, "n2").Frozen || loadRun(t, out, "n2").Seeds.Run != 0 {
		t.Fatalf("n2 must stay frozen: rc=%d\n%s\n%s", rc, so, se)
	}
	rc, so, se = runNightly(append(common, "-config", fixed, "-run-id", "n3", "-unfreeze")...)
	r3 := loadRun(t, out, "n3")
	if rc != 0 || r3.Frozen || r3.Seeds.Run != 6 {
		t.Fatalf("n3 after -unfreeze: rc=%d run=%d\n%s\n%s", rc, r3.Seeds.Run, so, se)
	}
}

// A seed over the wall-clock limit is quarantined as a timeout: it is not
// clean, not a hit, and nothing is filed.
func TestNightlyTimeoutIsQuarantined(t *testing.T) {
	wasmPath, _ := buildRaft(t)
	dir, out := t.TempDir(), t.TempDir()
	testSeedTimeout = time.Millisecond
	t.Cleanup(func() { testSeedTimeout = 0 })
	cfg := nightlyConfig(t, dir, goodCases)
	rc, so, se := runNightly("-config", cfg, "-root", "../..", "-out", out, "-wasm", wasmPath, "-j", "2", "-cache", nightlyCache(), "-run-id", "n1", "-seeds", "1:3")
	r := loadRun(t, out, "n1")
	if r.Seeds.Errors != 3 || r.Seeds.Clean != 0 || len(r.Hits) != 0 || len(r.Quarantine) != 3 {
		t.Fatalf("rc=%d seeds %+v quarantine %+v\n%s\n%s", rc, r.Seeds, r.Quarantine, so, se)
	}
	for _, q := range r.Quarantine {
		if q.Kind != nightly.QTimeout {
			t.Errorf("quarantine %+v, want kind timeout", q)
		}
	}
	if n := len(loadClasses(t, out).Entries); n != 0 {
		t.Fatalf("%d classes filed from timeouts", n)
	}
	// A night in which every seed errored is a failed night, not a quiet one.
	page, _ := os.ReadFile(filepath.Join(out, "demo", "index.html"))
	if rc != 1 || !strings.Contains(so, "FAILED NIGHT") || strings.Contains(string(page), "Quiet night") {
		t.Fatalf("all seeds errored must raise an alarm: rc=%d\n%s", rc, so)
	}
}

// A control that does not run (a bad flag) or runs to no verdict (a timeout)
// invalidates the night: no seed is run, nothing is filed, and it is not
// carried over as a freeze.
func TestNightlyControlThatCannotRunInvalidatesTheNight(t *testing.T) {
	wasmPath, _ := buildRaft(t)
	common := func(dir, out string) []string {
		return []string{"-root", "../..", "-out", out, "-wasm", wasmPath, "-j", "2", "-cache", nightlyCache()}
	}
	for name, tc := range map[string]struct{ cases, timeout string }{
		"bad flag": {`
controls:
  - {name: nosync-calibration, seed: 2, args: ["-faults", "3", "-bug", "nosync", "-mix", "powerall=1", "-args", "-precheck"], expect: violates}
  - {name: broken, seed: 1, args: ["-no-such-flag"], expect: clean}
`, ""},
		"timeout": {`
controls:
  - {name: nosync-calibration, seed: 2, args: ["-faults", "3", "-bug", "nosync", "-mix", "powerall=1", "-args", "-precheck"], expect: violates}
  - {name: slow, seed: 1, args: ["-faults", "3"], expect: clean}
`, "seed_timeout: 1ms\n"},
	} {
		dir, out := t.TempDir(), t.TempDir()
		rc, so, se := runNightly(append(common(dir, out), "-config", nightlyConfig(t, dir, tc.timeout+tc.cases), "-run-id", "n1")...)
		r := loadRun(t, out, "n1")
		if rc != 1 || !r.Invalid || r.Frozen || r.Seeds.Run != 0 || len(r.Hits) != 0 || !strings.Contains(so, "INVALID NIGHT") {
			t.Fatalf("%s: rc=%d invalid=%v frozen=%v run=%d\n%s\n%s", name, rc, r.Invalid, r.Frozen, r.Seeds.Run, so, se)
		}
		if n := len(loadClasses(t, out).Entries); n != 0 {
			t.Fatalf("%s: %d classes filed on an invalid night", name, n)
		}
		if st, _ := nightly.LoadState(filepath.Join(out, "demo")); st.Frozen || st.NextSeed != 0 {
			t.Fatalf("%s: an invalid night must not freeze or advance the seeds: %+v", name, st)
		}
	}
}

// A fetch failure is raised and counted apart from build failures, so it
// cannot trigger the 7-build-failure pause.
func TestNightlyFetchFailureIsNotABuildFailure(t *testing.T) {
	dir, out := t.TempDir(), t.TempDir()
	cfg := nightlyConfig(t, dir, goodCases)
	cfg2 := strings.Replace(mustRead(t, cfg), "https://example.invalid/raft", filepath.Join(dir, "no-such-repo"), 1)
	os.WriteFile(cfg, []byte(cfg2), 0o644)
	rc, so, se := runNightly("-config", cfg, "-root", "../..", "-out", out, "-cache", nightlyCache(), "-run-id", "n1")
	r := loadRun(t, out, "n1")
	st, _ := nightly.LoadState(filepath.Join(out, "demo"))
	if rc != 1 || !r.Build.FetchFailed || r.Build.Status != "fetch-failed" || st.FetchFailures != 1 || st.BuildFailures != 0 || r.Build.Failures != 0 {
		t.Fatalf("rc=%d build=%+v state=%+v\n%s\n%s", rc, r.Build, st, so, se)
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A failing trace that does not replay to itself is not a hit.
func TestNightlyConfirmRefusesATraceThatDoesNotReplay(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	dir := t.TempDir()
	rc, so, se := sweep(t, wasmPath, dir, "8:10", planted)
	if rc != 0 {
		for _, sd := range shardDirs(t, dir) {
			b, _ := os.ReadFile(filepath.Join(sd, "summary.jsonl"))
			t.Logf("summary: %s", b)
		}
		t.Fatalf("sweep: %d %s %s", rc, so, se)
	}
	sd := shardDirs(t, dir)
	seeds := failSeeds(t, sd[0])
	if len(seeds) == 0 {
		t.Fatal("planted bug found nothing in seeds 8:10")
	}
	trace := filepath.Join(sd[0], "fail", seeds[0], "trace.txt")
	n := &nightlyRun{wasmPath: wasmPath, cache: nightlyCache()}
	if ok, viol, sha, detail := n.confirm(trace); !ok || len(viol) == 0 || sha == "" {
		t.Fatalf("a genuine failing trace must confirm: %v %v %q %q", ok, checker.Texts(viol), sha, detail)
	}
	raw, _ := os.ReadFile(trace)
	hdr, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	altered := filepath.Join(dir, "altered.txt")
	os.WriteFile(altered, hdr.Marshal(append([]byte("0.000000000 sim tampered\n"), body...)), 0o644)
	if ok, _, _, detail := n.confirm(altered); ok || !strings.Contains(detail, "DIFFERS") {
		t.Fatalf("a trace that replays differently must not confirm: %v %q", ok, detail)
	}
	_ = wasm
}
