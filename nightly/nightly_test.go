package nightly

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const goodConfig = `
target: demo
harness_version: 2
upstream: {repo: https://github.com/hashicorp/raft, ref: main, module: github.com/hashicorp/raft}
build: {base_modfile: targets/raft/modfiles/raft-main.mod}
scenario: {args: ["-servers", "3"]}
seeds: {budget: 100}
regression:
  - {name: p695, plan: plans/695-seed1.json, expect: violates, class: log matching}
controls:
  - {name: calib, seed: 1, args: ["-bug", "nosync"], expect: violates}
  - {name: clean, seed: 1, expect: clean}
`

func TestConfigParseAndDefaults(t *testing.T) {
	c, err := Parse([]byte(goodConfig))
	if err != nil {
		t.Fatal(err)
	}
	if c.Seeds.From != 1 || c.Seeds.ShardSize != 200 || c.Window != 2*time.Hour || c.MaxNewClasses != 3 || c.Build.Package != "./raftguest" {
		t.Fatalf("defaults: %+v", c)
	}
	if len(c.Regression) != 1 || c.Regression[0].Class != "log matching" || len(c.Controls) != 2 {
		t.Fatalf("cases: %+v", c)
	}
}

func TestConfigRejects(t *testing.T) {
	for name, tc := range map[string]struct{ yaml, want string }{
		"unknown key":    {goodConfig + "bogus: 1\n", "field bogus"},
		"no budget":      {strings.Replace(goodConfig, "budget: 100", "budget: 0", 1), "seeds.budget"},
		"bad expect":     {strings.Replace(goodConfig, "expect: clean", "expect: fine", 1), "expect must be"},
		"plan and seed":  {strings.Replace(goodConfig, "plan: plans/695-seed1.json,", "plan: plans/695-seed1.json, seed: 1,", 1), "exactly one of plan or seed"},
		"duplicate name": {strings.Replace(goodConfig, "name: clean", "name: calib", 1), "duplicate case name"},
		"class on clean": {strings.Replace(goodConfig, "{name: clean, seed: 1, expect: clean}", "{name: clean, seed: 1, expect: clean, class: x}", 1), "class only applies"},
		"no controls":    {strings.Replace(strings.Replace(goodConfig, "  - {name: calib, seed: 1, args: [\"-bug\", \"nosync\"], expect: violates}\n", "", 1), "  - {name: clean, seed: 1, expect: clean}\n", "", 1), "at least one with expect: violates"},
		"no violates":    {strings.Replace(goodConfig, "  - {name: calib, seed: 1, args: [\"-bug\", \"nosync\"], expect: violates}\n", "", 1), "at least one with expect: violates"},
		"no clean":       {strings.Replace(goodConfig, "  - {name: clean, seed: 1, expect: clean}\n", "", 1), "at least one with expect: clean"},
		"bad target":     {strings.Replace(goodConfig, "target: demo", "target: Bad/Name", 1), "target"},
		"watchdog < 0":   {goodConfig + "watchdog: -1s\n", "watchdog must be 0"},
	} {
		if _, err := Parse([]byte(tc.yaml)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err %v, want it to mention %q", name, err, tc.want)
		}
	}
}

// The watchdog key (D4 PR3): absent it stays off (0, the default), an explicit
// duration arms the host watchdog for every run of the night, and a negative
// value is refused (fail closed).
func TestConfigWatchdogKey(t *testing.T) {
	c, err := Parse([]byte(goodConfig))
	if err != nil {
		t.Fatal(err)
	}
	if c.Watchdog != 0 {
		t.Fatalf("default watchdog %v, want 0 (off)", c.Watchdog)
	}
	c, err = Parse([]byte(goodConfig + "watchdog: 2m0s\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Watchdog != 2*time.Minute {
		t.Fatalf("watchdog %v, want 2m0s", c.Watchdog)
	}
}

// Every config shipped under continuous/ must parse, and its plan files exist.
func TestShippedConfigs(t *testing.T) {
	files, _ := filepath.Glob("../continuous/*.yaml")
	if len(files) == 0 {
		t.Fatal("no continuous/*.yaml")
	}
	for _, f := range files {
		c, err := Load(f)
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		for _, k := range append(append([]Case{}, c.Regression...), c.Controls...) {
			if k.Plan != "" {
				if _, err := os.Stat(filepath.Join("..", k.Plan)); err != nil {
					t.Errorf("%s: case %s: %v", f, k.Name, err)
				}
			}
		}
	}
}

const (
	v695a    = "log matching: entry (index 62, term 4) stored as type/hash 0/9c7806f0 by n2.0 and 0/0a63c898 by n0.0"
	v695b    = "log matching: entry (index 131, term 7) stored as type/hash 0/deadbeef by n0.1 and 0/00ff00aa by n1.0"
	v695node = "log matching: entry (index 62, term 4) stored as type/hash 0/9c7806f0 by n2.0 and 0/0a63c898 by n2.1"
	v721a    = "log matching: n0 and n1 agree at index 90 (t6) but differ at 57: (t6,811c9dc5) vs (t5,2390b246)"
	v721b    = "log matching: n2 and n0 agree at index 300 (t9) but differ at 248: (t9,0a0a0a0a) vs (t8,1b1b1b1b)"
	v721c    = "log matching: n0 and n1 agree at index 90 (t6) but differ at 57: (t5,811c9dc5) vs (t4,2390b246)"
	vSMS     = "state machine safety: index 274 applied as (t2,8c926fd4) by n0.0 and (t3,4f4a9203) by n0.1"
	vLin     = "linearizability: history of 412 ops is not linearizable"
)

var (
	kindsA = []string{"kill", "partition"}
	kindsB = []string{"clock-step", "pause"}
)

// The signature is the shape of the violation, not the constant text of its
// class: the numbers go, the relationship stays.
func TestSignatureIsStructuralNotConstant(t *testing.T) {
	a, b := SignatureOf(v695a, kindsA), SignatureOf(v695b, kindsA)
	if a.ID != b.ID {
		t.Fatalf("same invariant broken the same way must share a signature:\n %+v\n %+v", a, b)
	}
	if a.Class != "log matching (stored entries)" || strings.Contains(a.Location, "9c7806f0") {
		t.Fatalf("signature: %+v", a)
	}
	for name, other := range map[string]Signature{
		"stored by one node, not two": SignatureOf(v695node, kindsA),
		"final logs":                  SignatureOf(v721a, kindsA),
		"linearizability":             SignatureOf(vLin, kindsA),
		"state machine safety":        SignatureOf(vSMS, kindsA),
		"other fault kinds":           SignatureOf(v695a, kindsB),
	} {
		if other.ID == a.ID {
			t.Errorf("%s must not share the 695 signature: %+v", name, other)
		}
	}
	// The fault kinds are a set.
	if SignatureOf(v695a, []string{"partition", "kill", "kill"}).ID != a.ID {
		t.Error("fault kinds must be a sorted set")
	}
	// #721 shape: same relationship, other numbers: one class; other term
	// relationship to the agree point: another.
	if SignatureOf(v721a, nil).ID != SignatureOf(v721b, nil).ID {
		t.Error("final-logs violations of one shape must share a signature")
	}
	if SignatureOf(v721a, nil).ID == SignatureOf(v721c, nil).ID {
		t.Error("final-logs violations with other term relationships must not")
	}
	if SignatureOf(vLin, nil).ID != SignatureOf("linearizability: history of 9 ops is not linearizable", nil).ID {
		t.Error("op count must be normalized")
	}
}

func hit(run, commit string, seed uint64, kinds []string, v ...string) Hit {
	return Hit{Run: run, Commit: commit, Seed: seed, TraceSHA: "t" + run, Violations: v, FaultKinds: kinds}
}

// Re-filing a known class attaches the hit to its existing entry: there is
// still one entry, with both nights on it, and it does not use a new-class slot.
func TestRefileKnownClassUsesExistingEntry(t *testing.T) {
	db := &DB{Target: "demo", Harness: 1}
	slots := 3
	f1 := db.File(hit("n1", "aaa", 62, kindsA, v695a), &slots)
	if len(f1) != 1 || !f1[0].New || !f1[0].Queued || slots != 2 || f1[0].Status != StatusOpen {
		t.Fatalf("first filing: %+v slots=%d", f1, slots)
	}
	// Next night, other commit, other seed, other numbers, same class and
	// same kinds of fault; and a second violation the first night never saw.
	slots = 3
	f2 := db.File(hit("n2", "bbb", 4711, kindsA, v695b, v721a), &slots)
	if len(f2) != 2 {
		t.Fatalf("a hit is filed under every distinct violation signature: %+v", f2)
	}
	if f2[0].New || f2[0].Queued || f2[0].ID != f1[0].ID {
		t.Fatalf("the known class must attach to its entry: %+v", f2[0])
	}
	if !f2[1].New || !f2[1].Queued || slots != 2 || len(db.Entries) != 2 {
		t.Fatalf("the second violation is a new class: %+v slots=%d entries=%d", f2[1], slots, len(db.Entries))
	}
	e := db.Entries[0]
	if e.FirstRun != "n1" || e.FirstCommit != "aaa" || e.LastRun != "n2" || e.LastCommit != "bbb" || e.Nights != 2 || e.SeedCount != 2 || len(e.Hits) != 2 {
		t.Fatalf("entry: %+v", e)
	}
	// Same night again (a second seed of the class that replayed separately).
	db.File(hit("n2", "bbb", 5000, kindsA, v695a), &slots)
	if len(db.Entries) != 2 || db.Entries[0].Nights != 2 || db.Entries[0].SeedCount != 3 {
		t.Fatalf("same-night refile: %+v", db.Entries[0])
	}
}

// A hit is keyed by all its violations, not the first one: a seed that shows
// a linearizability violation before a log matching one files both.
func TestAllViolationsOfASeedAreFiled(t *testing.T) {
	db := &DB{}
	slots := 3
	f := db.File(hit("n1", "c", 7, kindsA, vLin, v695a, v695b, v721a), &slots)
	if len(f) != 3 || len(db.Entries) != 3 {
		t.Fatalf("want 3 distinct signatures (lin, 695, 721), got %d filings, %d entries", len(f), len(db.Entries))
	}
	// Another seed that only has the 695 class meets the same entry.
	g := db.File(hit("n2", "c", 8, kindsA, v695a), &slots)
	if g[0].New || len(db.Entries) != 3 {
		t.Fatalf("695 must be known: %+v", g)
	}
}

// The same invariant under a different set of fault kinds is a new entry.
func TestDifferentFaultSetIsANewEntry(t *testing.T) {
	db := &DB{}
	slots := 3
	db.File(hit("n1", "c", 1, kindsA, v695a), &slots)
	f := db.File(hit("n1", "c", 2, kindsB, v695b), &slots)
	if !f[0].New || len(db.Entries) != 2 {
		t.Fatalf("a log matching bug under other faults must not attach to the first: %+v entries=%d", f, len(db.Entries))
	}
	g := db.File(hit("n2", "c", 3, []string{"partition", "kill"}, v695a), &slots)
	if g[0].New || len(db.Entries) != 2 || db.Find(g[0].ID).Nights != 2 {
		t.Fatalf("same shape and same kinds attaches: %+v", g)
	}
}

// A class a human marked fixed that is hit again is a regression: it reopens
// (loudly: Reopened), goes to the head of the queue past the night's cap, and
// is not silently attached to the fixed entry.
func TestFixedClassReopens(t *testing.T) {
	db := &DB{}
	slots := 3
	f := db.File(hit("n1", "c1", 1, kindsA, v695a), &slots)
	db.File(hit("n1", "c1", 2, kindsB, vLin), &slots)
	db.Find(f[0].ID).Status = StatusFixed
	slots = 0 // the cap is used up tonight
	g := db.File(hit("n9", "c9", 3, kindsA, v695b), &slots)
	if !g[0].Reopened || !g[0].Queued || g[0].New || g[0].Status != StatusOpen || slots != 0 {
		t.Fatalf("a fixed class hit again must reopen: %+v slots=%d", g[0], slots)
	}
	e := db.Find(f[0].ID)
	if e.Status != StatusOpen || e.Reopened != 1 || e.LastCommit != "c9" || len(db.Entries) != 2 {
		t.Fatalf("entry: %+v entries=%d", e, len(db.Entries))
	}
	if db.Sorted()[0].ID != e.ID {
		t.Error("a reopened regression must lead the queue")
	}
}

func TestNewClassCapDefersAndPromotes(t *testing.T) {
	db := &DB{Target: "demo", Harness: 1}
	slots := 1
	a := db.File(hit("n1", "c", 1, nil, v695a), &slots)[0]
	b := db.File(hit("n1", "c", 2, nil, v721a), &slots)[0]
	c := db.File(hit("n1", "c", 3, nil, vLin), &slots)[0]
	if !a.Queued || !b.New || !b.Deferred || b.Queued || !c.Deferred {
		t.Fatalf("cap of 1: %+v %+v %+v", a, b, c)
	}
	if db.Queue() != 1 || len(db.Entries) != 3 {
		t.Fatalf("queue %d entries %d", db.Queue(), len(db.Entries))
	}
	// The deferred class is hit again on a night with a free slot: promoted
	// in place, not duplicated.
	slots = 1
	b2 := db.File(hit("n2", "d", 9, nil, v721b), &slots)[0]
	if b2.New || !b2.Queued || b2.Status != StatusOpen || len(db.Entries) != 3 || slots != 0 {
		t.Fatalf("promotion: %+v slots=%d entries=%d", b2, slots, len(db.Entries))
	}
	if db.Find(c.ID).Status != StatusDeferred || db.Queue() != 2 {
		t.Fatal("the other deferred class must keep waiting")
	}
}

func TestDBPersistsAndArchivesOnHarnessBump(t *testing.T) {
	dir := t.TempDir()
	db, err := LoadDB(dir, "demo", 1)
	if err != nil {
		t.Fatal(err)
	}
	slots := 3
	db.File(hit("n1", "c", 1, kindsA, v695a), &slots)
	if err := db.Save(dir); err != nil {
		t.Fatal(err)
	}
	db2, err := LoadDB(dir, "demo", 1)
	if err != nil || len(db2.Entries) != 1 || db2.Entries[0].Example != v695a || len(db2.Entries[0].Kinds) != 2 {
		t.Fatalf("reload: %v %+v", err, db2)
	}
	// A harness change starts a fresh database; the old one is kept aside.
	db3, err := LoadDB(dir, "demo", 2)
	if err != nil || len(db3.Entries) != 0 || db3.Harness != 2 {
		t.Fatalf("harness bump: %v %+v", err, db3)
	}
	if _, err := os.Stat(filepath.Join(dir, "classes.h1.json")); err != nil {
		t.Fatal("old database not archived:", err)
	}
}

func TestObserveAndJudge(t *testing.T) {
	logm := []string{"log matching (stored entries)"}
	for _, tc := range []struct {
		name             string
		errored, inconcl bool
		classes          []string
		want, expect     string
		obs, status      string
		ok               bool
	}{
		{"695 still present", false, false, logm, "log matching", ExpectViolates, ObsViolates, StatusStillPresent, true},
		{"695 gone", false, false, nil, "log matching", ExpectViolates, ObsClean, StatusGone, false},
		{"other class", false, false, []string{"linearizability"}, "log matching", ExpectViolates, ObsOtherClass, StatusChanged, false},
		{"any class", false, false, []string{"linearizability"}, "", ExpectViolates, ObsViolates, StatusStillPresent, true},
		{"control clean", false, false, nil, "", ExpectClean, ObsClean, StatusClean, true},
		{"control fires", false, false, logm, "", ExpectClean, ObsViolates, StatusRegressed, false},
		// Quarantine: never "still present", never "clean".
		{"inconclusive clean-looking", false, true, nil, "", ExpectClean, ObsInconclusive, StatusQuarantined, false},
		{"inconclusive expected violation", false, true, nil, "log matching", ExpectViolates, ObsInconclusive, StatusQuarantined, false},
		{"timeout", true, false, nil, "", ExpectClean, ObsError, StatusQuarantined, false},
		// A violation found despite an inconclusive check is a violation.
		{"violation and inconclusive", false, true, logm, "log matching", ExpectViolates, ObsViolates, StatusStillPresent, true},
	} {
		obs := Observe(tc.errored, tc.inconcl, tc.classes, tc.want)
		st, ok := Judge(tc.expect, obs)
		if obs != tc.obs || st != tc.status || ok != tc.ok {
			t.Errorf("%s: observed %s status %q ok %v; want %s %q %v", tc.name, obs, st, ok, tc.obs, tc.status, tc.ok)
		}
	}
	if ControlsFailed([]CaseResult{{OK: true}, {OK: true}}) || !ControlsFailed([]CaseResult{{OK: true}, {OK: false}}) {
		t.Fatal("ControlsFailed")
	}
}

// A control that does not give its expected outcome fails, whichever way:
// the calibration going silent, the clean control firing, either one
// inconclusive or timed out.
func TestControlJudging(t *testing.T) {
	for _, tc := range []struct {
		expect, observed, status string
		ok                       bool
	}{
		{ExpectViolates, ObsViolates, StatusFired, true},
		{ExpectViolates, ObsClean, StatusSilent, false},
		{ExpectClean, ObsClean, StatusClean, true},
		{ExpectClean, ObsViolates, StatusRegressed, false},
		{ExpectClean, ObsInconclusive, StatusQuarantined, false},
		{ExpectViolates, ObsError, StatusQuarantined, false},
	} {
		st, ok := JudgeControl(tc.expect, tc.observed)
		if st != tc.status || ok != tc.ok {
			t.Errorf("%s/%s: %q %v, want %q %v", tc.expect, tc.observed, st, ok, tc.status, tc.ok)
		}
	}
	good, bad := CaseResult{OK: true}, CaseResult{OK: false, Status: StatusSilent}
	if ControlsFailed([]CaseResult{good, good}) || !ControlsFailed([]CaseResult{good, bad}) {
		t.Fatal("a failed control must be reported")
	}
	// A control that ran to no verdict invalidates the night; one that ran
	// and answered wrongly only fails (and freezes).
	for _, obs := range []string{ObsError, ObsInconclusive} {
		if bad, why := ControlsInvalid([]CaseResult{{Observed: ObsClean}, {Name: "c", Observed: obs}}); !bad || !strings.Contains(why, "control c") {
			t.Errorf("%s control must invalidate the night: %v %q", obs, bad, why)
		}
	}
	if bad, _ := ControlsInvalid([]CaseResult{{Observed: ObsClean}, {Observed: ObsViolates}, {Observed: ObsOtherClass}}); bad {
		t.Error("a control with a verdict is not invalid")
	}
}

func TestStateAndHistoryRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if s, err := LoadState(dir); err != nil || s.NextSeed != 0 {
		t.Fatalf("empty state: %+v %v", s, err)
	}
	if err := (State{NextSeed: 501, Frozen: true, FrozenReason: "x"}).Save(dir); err != nil {
		t.Fatal(err)
	}
	if s, _ := LoadState(dir); s.NextSeed != 501 || !s.Frozen {
		t.Fatalf("state: %+v", s)
	}
	for i, id := range []string{"20261102T020000Z", "20261101T020000Z"} {
		r := &RunReport{Target: "demo", RunID: id, Started: time.Date(2026, 11, 2-i, 2, 0, 0, 0, time.UTC)}
		os.MkdirAll(filepath.Join(dir, id), 0o755)
		if err := r.Save(filepath.Join(dir, id)); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(filepath.Join(dir, "src"), 0o755) // not a run directory
	h, err := History(dir)
	if err != nil || len(h) != 2 || h[0].RunID != "20261101T020000Z" {
		t.Fatalf("history: %v %+v", err, h)
	}
}

func TestDashboardRenders(t *testing.T) {
	r := &RunReport{Target: "demo", RunID: "r1", Harness: 1, Window: "2h0m0s", Started: time.Now(),
		Regression: []CaseResult{{Name: "695-seed1", Role: "regression", Expect: ExpectViolates, Class: "log matching", Observed: ObsViolates, Status: StatusStillPresent, OK: true, Classes: []string{"log matching (stored entries)"}, TraceSHA: "abcdef0123456789", Trace: "shards/x/fail/2/trace.txt"}},
		Controls:   []CaseResult{{Name: "calib", Expect: ExpectViolates, Observed: ObsViolates, Status: StatusStillPresent, OK: true}},
		Quarantine: []Quarantined{{Seed: 7, Kind: QTimeout, Reason: "<script>alert(1)</script>"}},
		Hits: []HitRecord{{Hit: hit("r1", "c", 62, kindsA, v695a), Classes: []FilingRecord{{Signature: SignatureOf(v695a, kindsA), Disposition: "new class, queued"}}, Dir: "hits/seed-62"},
			{Hit: Hit{Run: "r1", Seed: 63, Violations: []string{v695a, vElection}, FaultKinds: []string{"partition"}, ClassKinds: map[string][]string{"log matching (stored entries)": {"partition"}, "election safety": {"kill", "pause"}}}, Dir: "hits/seed-63"}},
		Alarms: []string{"regression plan p changed"}}
	r.Build.Status = "ok"
	r.Upstream.Commit = "4c8f61ac9255"
	db := &DB{}
	slots := 3
	db.File(hit("r1", "c", 62, kindsA, v695a), &slots)
	page, err := Dashboard(r, db, []RunReport{*r}, "r1/")
	if err != nil {
		t.Fatal(err)
	}
	s := string(page)
	for _, want := range []string{"still present", "log matching (stored entries)", "regression plan p changed", `href="r1/hits/seed-62"`, `href="r1/shards/x/fail/2/trace.txt"`, "Quarantine", "in the verification queue",
		// A multi-class hit shows every class's fault kinds, not just the first's.
		"<div>election safety: kill pause </div>", "<div>log matching (stored entries): partition </div>"} {
		if !strings.Contains(s, want) {
			t.Errorf("dashboard lacks %q", want)
		}
	}
	if strings.Contains(s, "<script>") || strings.Contains(s, "http://") && strings.Contains(s, "src=") {
		t.Error("dashboard must escape text and load nothing")
	}
}

// The dashboard renders a watchdog quarantine record (D4 PR3) with its own
// kind word, next to a timeout one, and the seed stats carry the split the
// night reported: watchdog stops count as errored (quarantined), never as bad
// or clean, and no hit is filed from them.
func TestDashboardRendersWatchdogKind(t *testing.T) {
	r := &RunReport{Target: "demo", RunID: "r1", Harness: 1, Window: "2h0m0s", Started: time.Now(),
		Seeds: SeedStats{From: 1, To: 2, Planned: 2, Run: 2, Errors: 2},
		Quarantine: []Quarantined{
			{Seed: 8, Kind: QTimeout, Reason: "timeout: seed 8 did not finish within 3m0s of wall time"},
			{Seed: 9, Kind: QWatchdog, Reason: "watchdog: seed 9 stopped by the D4 watchdog (bound 2s)"},
		}}
	r.Build.Status = "ok"
	page, err := Dashboard(r, &DB{}, []RunReport{*r}, "r1/")
	if err != nil {
		t.Fatal(err)
	}
	s := string(page)
	for _, want := range []string{"Quarantine", "<td>9</td><td>" + QWatchdog + "</td>", "<td>8</td><td>" + QTimeout + "</td>",
		"<tr><th>bad (violations)</th><td>0</td></tr>",
		"<tr><th>quarantined</th><td>0 inconclusive, 2 errored or timed out (never counted as clean or as hits)</td></tr>",
		"<h2>Hits of this run</h2>\n<p class=\"muted\">none</p>"} {
		if !strings.Contains(s, want) {
			t.Errorf("dashboard lacks %q", want)
		}
	}
}

// The quarantine kind words are an on-disk contract (run.json, the
// dashboard): each kind is its own literal word, and the watchdog one
// marshals as written — not whatever the constant happens to equal today —
// so no two kinds can silently collapse into one word.
func TestQuarantineKindWords(t *testing.T) {
	for _, tc := range []struct{ kind, want string }{
		{QInconclusive, "inconclusive"},
		{QTimeout, "timeout"},
		{QWatchdog, "watchdog"},
		{QError, "error"},
	} {
		if tc.kind != tc.want {
			t.Errorf("kind constant %q, want the pinned word %q", tc.kind, tc.want)
		}
	}
	b, err := json.Marshal(Quarantined{Seed: 9, Kind: QWatchdog, Reason: "watchdog: seed 9 stopped"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"kind":"watchdog"`) {
		t.Errorf("marshalled record %s lacks the pinned kind word \"watchdog\"", b)
	}
}
