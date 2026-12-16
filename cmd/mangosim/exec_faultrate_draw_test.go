package main

// The per-seed fault rate draw (execFaultRates, drawnFaultRate, seedTune):
// what an unset MANGOSIM_FAULT_RATE runs each seed at under a fault profile,
// and what every reader of the rate then sees.

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

const errcountsDir = "testdata/exec/errcounts"

var errcountsWasm string

// errcountsFixture builds the errcounts fixture's test binary once (the
// faultsFixture pattern; the package header says what the fixture is for).
func errcountsFixture(t *testing.T) string {
	t.Helper()
	if errcountsWasm == "" {
		dir, err := os.MkdirTemp("", "mangosim-errcounts")
		if err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(dir, "errcounts.test.wasm")
		cmd := exec.Command("go", "test", "-c", "-o", out, ".")
		cmd.Dir = filepath.Join(testWd, errcountsDir)
		cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go test -c: %v\n%s", err, b)
		}
		errcountsWasm = out
	}
	return errcountsWasm
}

// TestExecFaultRateDrawTable pins the draw of seeds 1:12 and the recorded
// spelling of each rate. A change of the draw (its values, its set or its
// order) is a change for users — the same seed runs another test — and must
// be seen here, never silently.
func TestExecFaultRateDrawTable(t *testing.T) {
	for _, c := range []struct {
		seed uint64
		rate float64
	}{
		{1, 1}, {2, 0.3}, {3, 0.3}, {4, 0.3}, {5, 1}, {6, 1},
		{7, 0.1}, {8, 1}, {9, 0.1}, {10, 0.1}, {11, 1}, {12, 0.3},
	} {
		if got := drawnFaultRate(c.seed); got != c.rate {
			t.Errorf("seed %d draws %v, want %v", c.seed, got, c.rate)
		}
	}
	// rateText is the one spelling a plan, a header and a record take: 1
	// records nothing (an absent rate reads as 1, for ever), the others are
	// parseRate's 'g' form.
	for _, c := range []struct {
		rate float64
		text string
	}{
		{1, ""},
		{0.3, "0.3"},
		{0.1, "0.1"},
		{30, "30"},
	} {
		if got := rateText(c.rate); got != c.text {
			t.Errorf("rateText(%v) = %q, want %q", c.rate, got, c.text)
		}
	}
}

// TestExecFaultRateDrawShares: over seeds 1:3000 each of the three rates
// takes between 30% and 37%, and nothing else comes out.
func TestExecFaultRateDrawShares(t *testing.T) {
	n := map[float64]int{}
	for s := uint64(1); s <= 3000; s++ {
		n[drawnFaultRate(s)]++
	}
	if len(n) != len(execFaultRates) {
		t.Fatalf("the draw gave %d distinct rates over 1:3000, want %d", len(n), len(execFaultRates))
	}
	for _, r := range execFaultRates {
		if n[r] == 0 {
			t.Fatalf("rate %v: no seed of 1:3000 drew it", r)
		}
		if share := float64(n[r]) / 3000; share < 0.30 || share > 0.37 {
			t.Errorf("rate %v: %d of 3000 seeds (%.1f%%), want 30-37%%", r, n[r], 100*share)
		}
	}
}

// TestExecFaultRateDrawTune: seedTune and seedArm carry the drawn rate where
// an explicit one is recorded, and only when the run draws — a profile other
// than none, no plan, MANGOSIM_FAULT_RATE unset (an explicit 1 included). A
// seed that drew 1 gets the unset run's own arm, a seed that drew another
// rate gets exactly the explicit rate's arm.
func TestExecFaultRateDrawTune(t *testing.T) {
	opts := func(env map[string]string) *execOpts {
		t.Helper()
		o, err := execOptions(func(k string) string { return env[k] })
		if err != nil {
			t.Fatalf("%v: %v", env, err)
		}
		return o
	}
	d := opts(map[string]string{"MANGOSIM_FAULTS": "disk"})
	if !d.drawsRate() {
		t.Fatalf("a profile without rate or plan: drawsRate false")
	}
	if got := d.seedTune(1); got.Rate != "" || got.Min {
		t.Errorf("seed 1 (draws 1): tune rate %q min %v, want the unset tune unchanged", got.Rate, got.Min)
	}
	if got := d.seedTune(2); got.Rate != "0.3" {
		t.Errorf("seed 2 (draws 0.3): tune rate %q, want 0.3", got.Rate)
	}
	if got := d.seedTune(7); got.Rate != "0.1" {
		t.Errorf("seed 7 (draws 0.1): tune rate %q, want 0.1", got.Rate)
	}
	// A seed that drew 1 gets the run's own arm; a seed that drew another
	// rate gets an arm whose probabilities are that explicit rate's.
	if got := d.seedArm(1); got != d.arm {
		t.Errorf("seed 1: a new arm, want the unset run's own %+v", d.arm)
	}
	for _, c := range []struct {
		seed    uint64
		rate    string
		eioProb float64
		enospc  float64
	}{
		{2, "0.3", 0.003, 0.0015},
		{7, "0.1", 0.001, 0.0005},
	} {
		a := d.seedArm(c.seed)
		if a == nil || a.Disk.EIOProb != c.eioProb || a.Disk.ENOSPCProb != c.enospc {
			t.Errorf("seed %d: arm disk %+v, want EIO %v ENOSPC %v", c.seed, a.Disk, c.eioProb, c.enospc)
		}
		e := opts(map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULT_RATE": c.rate})
		if e.drawsRate() {
			t.Errorf("explicit rate %s: drawsRate true", c.rate)
		}
		if b := e.seedArm(2); b.Disk.EIOProb != c.eioProb || b.Disk.ENOSPCProb != c.enospc {
			t.Errorf("explicit %s: arm disk %+v, want EIO %v ENOSPC %v", c.rate, b.Disk, c.eioProb, c.enospc)
		}
		if got := e.seedTune(2); got.Rate != c.rate {
			t.Errorf("explicit %s: seed 2 tune rate %q", c.rate, got.Rate)
		}
	}
	// An explicit 1 is kept verbatim and draws nothing.
	e1 := opts(map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULT_RATE": "1"})
	if e1.drawsRate() || e1.seedTune(2).Rate != "1" || e1.seedArm(2) != e1.arm {
		t.Errorf("explicit 1: draws %v, seed 2 tune %+v, want rate 1 and the run's own arm", e1.drawsRate(), e1.seedTune(2))
	}
	// MANGOSIM_FAULTS_MIN=1 with the rate unset keeps the drawn rate.
	m := opts(map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_FAULTS_MIN": "1"})
	if !m.drawsRate() || m.seedTune(2).Rate != "0.3" || !m.seedTune(2).Min {
		t.Errorf("min 1, rate unset: draws %v, seed 2 tune %+v, want the drawn 0.3 with min", m.drawsRate(), m.seedTune(2))
	}
	// A plan replay runs the rate the plan was recorded under, at every seed.
	p := &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: 2, Args: []string{"MANGOSIM_FAULTS=disk"},
		Faults: []host.FaultEvent{{ID: 0, Kind: host.FDiskEIO, Nodes: []int{0}, Op: 1}}}
	pf := filepath.Join(t.TempDir(), "p.json")
	if err := os.WriteFile(pf, p.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	pl := opts(map[string]string{"MANGOSIM_PLAN": pf})
	if pl.drawsRate() || pl.seedTune(2).Rate != "" {
		t.Errorf("plan: draws %v, seed 2 tune %+v, want the plan's unset rate", pl.drawsRate(), pl.seedTune(2))
	}
	// No profile draws nothing.
	if n := opts(map[string]string{}); n.drawsRate() {
		t.Errorf("no profile: drawsRate true")
	}
}

// seedHashes is one exec run's records as test -> seed -> trace hash.
func seedHashes(t *testing.T, env map[string]string, wasm, run string) map[string]map[string]string {
	t.Helper()
	_, out, rep := runExec(t, faultsDir, wasm, env, run)
	if len(rep.Tests) == 0 {
		t.Fatalf("%v: no records\n%s", env, out)
	}
	m := map[string]map[string]string{}
	for _, tt := range rep.Tests {
		m[tt.Name] = map[string]string{}
		for _, s := range tt.Seeds {
			if s.TraceSHA256 == "" {
				t.Fatalf("%v: %s seed %d: no trace hash (class %s)\n%s", env, tt.Name, s.Seed, s.Class, out)
			}
			m[tt.Name][strconv.FormatUint(s.Seed, 10)] = s.TraceSHA256
		}
	}
	return m
}

// TestExecFaultRateDrawMatchesExplicit: with MANGOSIM_FAULT_RATE unset, every
// seed's trace hash is the hash of an explicit MANGOSIM_FAULT_RATE run at its
// drawn rate — a seed that drew 1 has the rate-1 hash, which is origin/main's
// (TestExecFaultsRate1Unchanged pins the fixtures' rate-1 hashes). For disk,
// net and all. MANGOSIM_J=1 and MANGOSIM_J=4 give the same rates and hashes.
func TestExecFaultRateDrawMatchesExplicit(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the fault fixtures at four rates per profile")
	}
	wasm := faultsFixture(t)
	// Seeds 1, 2 and 7 draw 1, 0.3 and 0.1 (TestExecFaultRateDrawTable pins
	// the draw); the comparison below is vacuous if they did not run.
	for _, c := range []struct {
		profile string
		run     string
	}{
		{"disk", "-test.run=^Test(WriteFsyncRead|IgnoresWriteErrors)$"},
		{"net", "-test.run=^TestTCPEcho$"},
		{"all", "-test.run=^Test(WriteFsyncRead|TCPEcho)$"},
	} {
		hash := map[string]map[string]map[string]string{} // "unset" or the explicit rate -> test -> seed -> hash
		for _, rate := range []string{"unset", "1", "0.3", "0.1"} {
			env := map[string]string{"MANGOSIM_FAULTS": c.profile, "MANGOSIM_SEEDS": "1:12", "MANGOSIM_J": "4"}
			if rate != "unset" {
				env["MANGOSIM_FAULT_RATE"] = rate
			}
			hash[rate] = seedHashes(t, env, wasm, c.run)
		}
		// Every seed of the unset run has the trace hash of the explicit run
		// at its drawn rate: rate 1 for a seed that drew 1, 0.3 or 0.1
		// otherwise. A seed number is the part of its record key left of
		// nothing: the keys are decimal seeds (seedHashes).
		for name, seeds := range hash["unset"] {
			for seed, got := range seeds {
				r := drawnFaultRate(uint64(mustAtoi(seed)))
				want, ok := hash[fmt.Sprint(r)][name][seed]
				if !ok {
					t.Fatalf("%s: the explicit %v run has no %s seed %s", c.profile, r, name, seed)
				}
				if got != want {
					t.Errorf("%s %s seed %s (draws %v): unset run hash %s, want the explicit run's %s", c.profile, name, seed, r, got, want)
				}
			}
		}
		one := hash["unset"][anyTest(hash["unset"])]
		if one == nil {
			t.Fatalf("%s: the unset run has no records", c.profile)
		}
		for seed, r := range map[string]float64{"1": 1, "2": 0.3, "7": 0.1} {
			if drawnFaultRate(uint64(mustAtoi(seed))) != r {
				t.Fatalf("the pinned draw moved: seed %s draws %v, want %v", seed, drawnFaultRate(uint64(mustAtoi(seed))), r)
			}
			if _, ok := one[seed]; !ok {
				t.Errorf("%s: seed %s did not run, so its drawn %v was never compared", c.profile, seed, r)
			}
		}
	}
	// MANGOSIM_J=1 and 4: the same hashes (and so the same rates).
	j1 := seedHashes(t, map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_SEEDS": "1:8", "MANGOSIM_J": "1"}, wasm, "-test.run=^TestWriteFsyncRead$")
	j4 := seedHashes(t, map[string]string{"MANGOSIM_FAULTS": "disk", "MANGOSIM_SEEDS": "1:8", "MANGOSIM_J": "4"}, wasm, "-test.run=^TestWriteFsyncRead$")
	for name, seeds := range j4 {
		if len(j1[name]) != len(seeds) {
			t.Fatalf("MANGOSIM_J: %s has %d and %d records", name, len(j1[name]), len(seeds))
		}
		for seed, h := range seeds {
			if j1[name][seed] != h {
				t.Errorf("MANGOSIM_J %s seed %s: J=1 hash %s, J=4 hash %s", name, seed, j1[name][seed], h)
			}
		}
	}
}

// mustAtoi is strconv.Atoi for a constant the test names.
func mustAtoi(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		panic(err)
	}
	return n
}

// anyTest is one key of a test -> seeds map, so a check can name a test it
// only knows exists.
func anyTest(m map[string]map[string]string) string {
	for k := range m {
		return k
	}
	return ""
}

// TestExecFaultRateDrawReplay: a failing seed at each non-1 rate is
// reproduced by mangosim replay, by its plan (the plan replay line) and by
// mangosim shrink -exec; the record, the summary's seed line and the end
// summary name the rate, and a seed that drew 1 names none. The errcounts
// fixture fails on the count at its end, so every seed fails at every rate.
func TestExecFaultRateDrawReplay(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the errcounts fixture over six seeds, replays and shrinks")
	}
	wasm := errcountsFixture(t)
	withProfile(t, "test-draw-eio", execProfile{Disk: disk.Mode{EIOProb: 0.5}})
	env := map[string]string{"MANGOSIM_FAULTS": "test-draw-eio", "MANGOSIM_SEEDS": "2:7", "MANGOSIM_J": "3"}
	rc, out, rep := runExec(t, errcountsDir, wasm, env, "-test.run=^TestErrCounts$")
	if rc != 1 {
		t.Fatalf("exit %d, want 1\n%s", rc, out)
	}
	tt := testByName(rep, "TestErrCounts")
	if tt == nil {
		t.Fatalf("no records\n%s", out)
	}
	recRate := func(r *execRecord) float64 {
		t.Helper()
		if r.FaultRate == "" {
			return 1
		}
		v, err := parseRate(r.FaultRate)
		if err != nil {
			t.Fatalf("seed %d: fault_rate %q: %v", r.Seed, r.FaultRate, err)
		}
		return v
	}
	failAt := map[string]*execRecord{}
	drew1 := 0
	for i := range tt.Seeds {
		r := &tt.Seeds[i]
		if got := recRate(r); got != drawnFaultRate(r.Seed) {
			t.Errorf("seed %d: record rate %v (%q), want its draw %v", r.Seed, got, r.FaultRate, drawnFaultRate(r.Seed))
		}
		if r.FaultRate == "" {
			drew1++
			if r.Class == clsFaultFail && failAt[""] == nil {
				failAt[""] = r
			}
		}
		if r.Class == clsFaultFail && r.FaultRate != "" && failAt[r.FaultRate] == nil {
			failAt[r.FaultRate] = r
		}
	}
	if drew1 == 0 {
		t.Errorf("every seed record names a rate, want the seeds that drew 1 (5 and 6) to name none")
	}
	// A seed that drew 1 records no rate in its plan either, so its files
	// read as they did before the draw existed.
	if r1 := failAt[""]; r1 == nil {
		t.Errorf("no fault-fail seed drew 1 (seeds 5 and 6 do)\n%s", out)
	} else if p0, _, err := host.ParsePlan(mustReadFile(t, r1.FaultPlan)); err != nil {
		t.Fatal(err)
	} else if got := planTune(p0); got.Rate != "" {
		t.Errorf("seed %d (drew 1): its plan args %v carry rate %q, want none", r1.Seed, p0.Args, got.Rate)
	}
	// The summary's row names the first failing seed's rate: seed 2 draws
	// 0.3 (TestExecFaultRateDrawTable pins the draw).
	if !strings.Contains(out, "seed 2 rate 0.3 fault plan") {
		t.Errorf("summary has no seed 2 rate 0.3 fault plan line:\n%s", out)
	}
	if !strings.Contains(out, "plan replay: ") {
		t.Errorf("summary has no plan replay line:\n%s", out)
	}
	for _, want := range []string{"0.3", "0.1"} {
		rec := failAt[want]
		if rec == nil {
			t.Fatalf("no fault-fail seed at drawn rate %s\n%s", want, out)
		}
		// mangosim replay of its trace: identical, the failure reproduced.
		var so, se bytes.Buffer
		if rrc, _ := replayFile(rec.Trace, "", "", &so, &se); rrc != 1 || !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
			t.Errorf("rate %s seed %d: mangosim replay rc %d\n%s%s", want, rec.Seed, rrc, so.String(), se.String())
		}
		// Its plan (which records the drawn rate in its args) replays
		// identically.
		if _, pr := replayPlan(t, errcountsDir, wasm, rec.FaultPlan, "TestErrCounts"); pr.TraceSHA256 != rec.TraceSHA256 || pr.Class != clsFaultFail || pr.FaultRate != want {
			t.Errorf("rate %s seed %d: plan replay %+v, want trace %s fault-fail at %s", want, rec.Seed, pr, rec.TraceSHA256, want)
		}
		// mangosim shrink -exec minimises the plan; the shrunk plan carries
		// the drawn rate and reproduces the failure.
		shrunk := filepath.Join(t.TempDir(), "shrunk-"+want+".json")
		var so2, se2 bytes.Buffer
		if src := shrinkCmd([]string{"-exec", rec.Trace, "-o", shrunk, "-budget", "60", "-q"}, &so2, &se2); src != 0 {
			t.Fatalf("rate %s: shrink -exec rc %d\n%s%s", want, src, so2.String(), se2.String())
		}
		p, _, err := host.ParsePlan(mustReadFile(t, shrunk))
		if err != nil {
			t.Fatal(err)
		}
		if got := planTune(p); !sameRate(got.Rate, want) {
			t.Errorf("rate %s: the shrunk plan's args %v carry rate %q", want, p.Args, got.Rate)
		}
		if _, pr := replayPlan(t, errcountsDir, wasm, shrunk, "TestErrCounts"); pr.Class != clsFaultFail {
			t.Errorf("rate %s: the shrunk plan replays %+v, want fault-fail", want, pr)
		}
	}
	// The end summary says how many seeds ran at each rate.
	var at1, at3, at01 int
	for _, s := range tt.Seeds {
		switch s.FaultRate {
		case "":
			at1++
		case "0.3":
			at3++
		case "0.1":
			at01++
		default:
			t.Errorf("seed %d: fault_rate %q", s.Seed, s.FaultRate)
		}
	}
	want := fmt.Sprintf("each seed drew its own fault rate, runs per rate: %d at 1, %d at 0.3, %d at 0.1 (MANGOSIM_FAULT_RATE sets one rate for all)", at1, at3, at01)
	if !strings.Contains(out, want) {
		t.Errorf("summary does not count the rates (%d at 1, %d at 0.3, %d at 0.1):\n%s", at1, at3, at01, out)
	}
	// A replay reads the recorded rate where it matters: a trace replay's
	// per-op disk outcomes come from its plan, and a rate moves nothing
	// there, but the segment draws no plan lists (slow, drop, reset) scale
	// with it. A net recording at 0.5 over the net counting fixture
	// therefore replays identically only at its own rate, and a replay that
	// forced 1 (or the draw) would draw other segments and differ.
	withProfile(t, "test-draw-net", execProfile{Net: host.NetConfig{MinLat: time.Millisecond, MaxLat: 10 * time.Millisecond,
		SlowProb: 1, SlowLat: 80 * time.Millisecond, DropProb: 1, RTO: 200 * time.Millisecond, ResetProb: 0.5}})
	nw := errcountsFixture(t)
	_, nout, nrep := runExec(t, errcountsDir, nw, map[string]string{
		"MANGOSIM_FAULTS": "test-draw-net", "MANGOSIM_SEEDS": "2:2", "MANGOSIM_FAULT_RATE": "0.5"}, "-test.run=^TestNetCounts$")
	nt := testByName(nrep, "TestNetCounts")
	if nt == nil || len(nt.Seeds) != 1 || nt.Seeds[0].Class != clsFaultFail || nt.Seeds[0].FaultRate != "0.5" {
		t.Fatalf("the net recording: %+v\n%s", nt, nout)
	}
	var so3, se3 bytes.Buffer
	if nrc, _ := replayFile(nt.Seeds[0].Trace, "", "", &so3, &se3); nrc != 1 || !strings.Contains(so3.String(), "identical trace "+nt.Seeds[0].TraceSHA256) {
		t.Errorf("the net 0.5 recording replayed: rc %d\n%s%s", nrc, so3.String(), se3.String())
	}
}

// oldPlanFixture is a plan of a release before MANGOSIM_FAULT_RATE: version
// 3, no MANGOSIM_FAULT_RATE and no MANGOSIM_FS in its args, so it replays at
// rate 1 on posix whatever its seed would draw. It stays out of
// testdata/exec/faults: exec mounts a package directory, so a file there
// changes the mount the pre-flip recordings replay on (TestPreflipReplayExec).
const oldPlanFixture = "testdata/exec/oldplan/old-net-plan.json"

// TestExecFaultRateDrawOldPlan: an old plan (checked in) and an old header
// without a fault_rate replay at rate 1, whatever their seed would draw.
func TestExecFaultRateDrawOldPlan(t *testing.T) {
	if testing.Short() {
		t.Skip("runs and replays the net fixture")
	}
	wasm := faultsFixture(t)
	if drawnFaultRate(2) != 0.3 {
		t.Fatalf("the pinned draw moved: seed 2 draws %v, want 0.3", drawnFaultRate(2))
	}
	// The old plan's run of seed 2, which draws 0.3, is rate 1: its arm is
	// the explicit rate-1 arm, and what it records carries no rate again.
	old := filepath.Join(testWd, oldPlanFixture)
	o, err := execOptions(func(k string) string { return map[string]string{"MANGOSIM_PLAN": old}[k] })
	if err != nil {
		t.Fatal(err)
	}
	e1, err := execOptions(func(k string) string {
		return map[string]string{"MANGOSIM_FAULTS": "net", "MANGOSIM_FAULT_RATE": "1"}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	if o.drawsRate() || o.tune.Rate != "" {
		t.Errorf("the old plan: draws %v tune %+v, want the plan's unset rate", o.drawsRate(), o.tune)
	}
	// The plan run's arm carries the plan's ops and version; the run is rate
	// 1 exactly when every scaled probability is the profile's own (disk.Mode
	// is comparable; the rate fields of NetConfig are, its slices and
	// latencies are not, and the rate touches none of those).
	if a, b := o.arm, e1.arm; a.Disk != b.Disk || a.ProbeProb != b.ProbeProb || a.MinDisk != b.MinDisk || a.MinNet != b.MinNet ||
		a.Net.DropProb != b.Net.DropProb || a.Net.ResetProb != b.Net.ResetProb || a.Net.LossProb != b.Net.LossProb || a.Net.SlowProb != b.Net.SlowProb {
		t.Errorf("the old plan's arm\n  %+v\nis not the explicit rate-1 arm\n  %+v", a, b)
	}
	// The plan really runs, fails its test (the plan's reset), and records a
	// rateless plan for its replay line.
	rc, out, rep := runExec(t, faultsDir, wasm, map[string]string{"MANGOSIM_PLAN": old}, "-test.run=^TestTCPEcho$")
	tt := testByName(rep, "TestTCPEcho")
	if rc != 1 || tt == nil || len(tt.Seeds) != 1 {
		t.Fatalf("the old plan: exit %d, %+v\n%s", rc, tt, out)
	}
	sr := &tt.Seeds[0]
	p, _, err := host.ParsePlan(mustReadFile(t, sr.FaultPlan))
	if err != nil {
		t.Fatal(err)
	}
	if got := planTune(p); got.Rate != "" {
		t.Errorf("a replay of a rateless plan recorded rate %q in its plan args %v; want none", got.Rate, p.Args)
	}
	if _, pr := replayPlan(t, faultsDir, wasm, sr.FaultPlan, "TestTCPEcho"); pr.TraceSHA256 != sr.TraceSHA256 || pr.Class != clsFaultFail {
		t.Errorf("the recorded plan replays %+v, want the trace %s it was recorded with", pr, sr.TraceSHA256)
	}
	// A rate in the environment is refused, as for any plan.
	if _, err := execOptions(func(k string) string {
		return map[string]string{"MANGOSIM_PLAN": old, "MANGOSIM_FAULT_RATE": "0.1"}[k]
	}); err == nil || !strings.Contains(err.Error(), "differ from the plan") {
		t.Errorf("the old plan with MANGOSIM_FAULT_RATE=0.1: error %v, want refused as differing", err)
	}
	// A plan written without a rate (what every release before the draw
	// wrote, and what a seed that drew 1 writes) replays its rate-1
	// recording identically even at a seed that draws 0.3: strip the rate
	// from a recording's plan and replay it. The errcounts fixture leaves
	// most ops unrecorded, so a replay that drew 0.3 instead would fail
	// differently: the identical trace is the proof, for the plan and the
	// header alike. The unstripped 0.3 recording replayed as it was proves
	// the reader consumes the field: ignored, it would run at 1 and differ.
	withProfile(t, "test-draw-eio", execProfile{Disk: disk.Mode{EIOProb: 0.5}})
	ew := errcountsFixture(t)
	record := func(rate string) *execRecord {
		t.Helper()
		_, o2, rep2 := runExec(t, errcountsDir, ew, map[string]string{
			"MANGOSIM_FAULTS": "test-draw-eio", "MANGOSIM_SEEDS": "2:2", "MANGOSIM_FAULT_RATE": rate}, "-test.run=^TestErrCounts$")
		wf := testByName(rep2, "TestErrCounts")
		if wf == nil || len(wf.Seeds) != 1 || wf.Seeds[0].Class != clsFaultFail {
			t.Fatalf("the rate %s recording: %+v\n%s", rate, wf, o2)
		}
		return &wf.Seeds[0]
	}
	r1 := record("1")
	p1, _, err := host.ParsePlan(mustReadFile(t, r1.FaultPlan))
	if err != nil {
		t.Fatal(err)
	}
	if got := planTune(p1); got.Rate != "1" {
		t.Fatalf("the rate-1 recording's plan args %v carry rate %q, want 1", p1.Args, got.Rate)
	}
	var rateless []string
	for _, a := range p1.Args {
		if !strings.HasPrefix(a, "MANGOSIM_FAULT_RATE=") {
			rateless = append(rateless, a)
		}
	}
	p1.Args = rateless
	f0 := filepath.Join(t.TempDir(), "rateless.json")
	if err := os.WriteFile(f0, p1.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, pr := replayPlan(t, errcountsDir, ew, f0, "TestErrCounts"); pr.TraceSHA256 != r1.TraceSHA256 {
		t.Errorf("the rateless plan of seed 2 (draws 0.3) replays trace %s, want the recording's %s", pr.TraceSHA256, r1.TraceSHA256)
	}
	h, body, err := host.ReadTraceFile(mustReadFile(t, r1.Trace), host.TraceForRerun)
	if err != nil {
		t.Fatal(err)
	}
	if h.Exec["fault_rate"] == "" {
		t.Fatalf("the rate-1 recording records no fault_rate")
	}
	delete(h.Exec, "fault_rate")
	stripped := r1.Trace + "-norate.txt"
	if err := os.WriteFile(stripped, h.Marshal(body), 0o644); err != nil {
		t.Fatal(err)
	}
	var so, se bytes.Buffer
	if rrc, _ := replayFile(stripped, "", "", &so, &se); rrc != 1 || !strings.Contains(so.String(), "identical trace "+r1.TraceSHA256) {
		t.Errorf("the rate-1 recording without fault_rate: replay rc %d\n%s%s", rrc, so.String(), se.String())
	}
	// The 0.3 recording, replayed as it was with its fault_rate in place:
	// identical. A reader that ignored the field would run this at rate 1,
	// inject EIO at 0.5 instead of 0.15, and differ.
	r3 := record("0.3")
	var so3, se3 bytes.Buffer
	if rrc, _ := replayFile(r3.Trace, "", "", &so3, &se3); rrc != 1 || !strings.Contains(so3.String(), "identical trace "+r3.TraceSHA256) {
		t.Errorf("the 0.3 recording replayed: rc %d\n%s%s", rrc, so3.String(), se3.String())
	}
}

// mustRead is os.ReadFile for a file the test just wrote.
func mustReadFile(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
