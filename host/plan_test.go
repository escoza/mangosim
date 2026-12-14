package host

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// planCfg is the kv scenario with seeded random faults of every kind
// (slow disk too), as the raft scenario draws them.
func planCfg(seed uint64) Config {
	c := cfg(seed, true, false)
	c.RandFaults, c.FaultFrom, c.FaultTo = 8, 1*time.Second, 6*time.Second
	c.FaultMix = DefaultMix
	c.FaultMix.SlowDisk = 2
	return c
}

// D2: a materialised plan run instead of the seed reproduces the seed's trace
// byte for byte (the seeded draw is replayed and discarded), and so does the
// plan after a round trip through its JSON file.
func TestPlanEqualsSeed(t *testing.T) {
	kinds := map[string]bool{}
	for _, seed := range []uint64{1, 2, 3, 4} {
		c := planCfg(seed)
		want := 8
		if seed == 4 { // the kv harness's legacy random faults draw first
			c.Net.RandPartitions, c.RandKills = 1, 1
			want = 10
		}
		p, err := GeneratePlan(c)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Faults) != 8 || p.Gen == nil || p.Seed != seed {
			t.Fatalf("seed %d: plan %+v", seed, p)
		}
		for i := 1; i < len(p.Faults); i++ {
			if p.Faults[i].At < p.Faults[i-1].At {
				t.Fatalf("seed %d: plan not in time order: %v", seed, p.Faults)
			}
		}
		for _, e := range p.Faults {
			kinds[e.Kind] = true
		}
		file := p.Marshal()
		q, _, err := ParsePlan(file)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(q.Marshal(), file) {
			t.Fatalf("seed %d: plan file does not round-trip:\n%s\n%s", seed, file, q.Marshal())
		}
		a := run(t, c)
		c.Plan, c.RandFaults = q, 0 // the plan, not the options, drives the draw
		b := run(t, c)
		if !bytes.Equal(a.Trace, b.Trace) {
			t.Fatalf("seed %d: plan run differs from the seed run (%s vs %s)\n%s", seed, a.TraceHash, b.TraceHash, file)
		}
		if n := strings.Count(string(a.Trace), "sim   plan "); n != want {
			t.Fatalf("seed %d: %d plan lines, want %d", seed, n, want)
		}
		t.Logf("seed %d sha256=%s: seed run == plan run", seed, a.TraceHash)
	}
	if len(kinds) < 7 {
		t.Fatalf("seeds 1-4 drew only kinds %v", kinds)
	}
}

// liftShape is one count shape of a lift: the legacy counts the kv harness
// draws (Net.RandPartitions, RandKills) and the number of a Tune's explicit
// partitions and kills, which belong to the Config and never to a plan.
type liftShape struct {
	name                 string
	randParts, randKills int // Net.RandPartitions, RandKills
	expParts, expKills   int // len(Net.Partitions), len(Kills)
}

// legacy is the number of legacy events the shape lifts.
func (sh liftShape) legacy() int { return sh.randParts + sh.randKills }

// liftBase is the shape the lift's first tests were written against: the kv
// harness's 2 random partitions and 2 random kills, and a Tune's explicit
// partition and kill.
var liftBase = liftShape{name: "2 partitions and 2 kills, Tune 1 and 1", randParts: 2, randKills: 2, expParts: 1, expKills: 1}

// liftShapes is the table every lift test runs over. One fixed count shape
// left four mutants of one class alive (the review of #1820), so both legacy
// counts take 0, 1 and 3 (all 9 pairs, the rows with one kind of random
// fault alone among them: the skip must not need the other count) and up to
// 6 legacy events (from 5 on, a constant ID shift of 4 collides), and both
// explicit counts take 0, 1 and 2 (all 9 pairs: the no-Tune row, and
// asymmetric pairs such as the examples/wal shape, one explicit kill and no
// explicit partition), each explicit pair beside a legacy pair whose skip
// or count a wrong lift would misread.
var liftShapes = []liftShape{
	{"no legacy faults, no Tune", 0, 0, 0, 0},
	{"1 random partition only", 1, 0, 0, 0},
	{"1 random kill only", 0, 1, 0, 0},
	{"1 and 1, no Tune", 1, 1, 0, 0},
	{"3 random partitions only", 3, 0, 0, 0},
	{"3 random kills only, Tune 2 kills", 0, 3, 0, 2},
	liftBase,
	{"3 and 3, Tune 1 and 1 (6 legacy)", 3, 3, 1, 1},
	{"3 partitions and 1 kill, Tune 1 and 2", 3, 1, 1, 2},
	{"1 partition and 3 kills, Tune 2 and 1", 1, 3, 2, 1},
	{"2 and 2, Tune 2 and 2", 2, 2, 2, 2},
	{"2 and 2, Tune 2 partitions and no kill", 2, 2, 2, 0},
	{"2 and 2, Tune no partition and 1 kill (examples/wal)", 2, 2, 0, 1},
	{"2 and 2, Tune 1 partition and no kill", 2, 2, 1, 0},
}

// liftCfg is the kv guest's config as a sim.Run scenario with shape sh:
// faults timed faults of planMix, the shape's random partitions and kills
// for the kv harness's draw (planFaults), and the shape's explicit
// partitions and kills (a Tune's), which belong to the Config and never to a
// plan.
func liftCfg(seed uint64, faults int, sh liftShape) Config {
	c := streamPlanCfg(seed, faults)
	c.Net.RandPartitions, c.RandKills = sh.randParts, sh.randKills
	c.Net.Partitions, c.Kills = liftTune(sh.expParts, sh.expKills)
	return c
}

// liftTune is a Tune's explicit partitions and kills: the first ep of two
// partitions and the first ek of two kills. The partitions isolate a node
// each, at different times, and each kill is on the node the partition of
// its time does not isolate. Full-slice expressions: the draws planFaults
// appends never write into the rows left out.
func liftTune(ep, ek int) (parts []Partition, kills []Kill) {
	parts = []Partition{
		{From: 300 * time.Millisecond, To: 1300 * time.Millisecond, Side: []int{1}},
		{From: 1500 * time.Millisecond, To: 2500 * time.Millisecond, Side: []int{2}},
	}
	kills = []Kill{
		{Node: 2, At: 200 * time.Millisecond, RestartAt: 400 * time.Millisecond},
		{Node: 1, At: 1600 * time.Millisecond, RestartAt: 1800 * time.Millisecond},
	}
	return parts[:ep:ep], kills[:ek:ek]
}

// TestLiftPlanIsTheSeedRun: a lifted plan's run is the seed's run byte for
// byte, through the plan's JSON file, with the legacy counts left on the
// Config (the host skips the draw under a lifted plan) and with them zeroed,
// over every count shape of liftShapes (seeds 1 to 3 x RandFaults 0 and 3:
// 84 rows, where the first round ran 40 rows of one shape). The plan says it
// is lifted (Lifted, the file's key), validates, and is GeneratePlan's plan
// with the legacy events before it: IDs 0 to n-1 in draw order, the
// partitions then the kills, and the timed draw's n more. Positive control
// per row: the plan without its first event runs another trace (the one
// empty plan gets an event instead). With LiftPlan stubbed to GeneratePlan
// every row fails on Lifted, and a row with legacy events loses them.
func TestLiftPlanIsTheSeedRun(t *testing.T) {
	for _, sh := range liftShapes {
		for seed := uint64(1); seed <= 3; seed++ {
			for _, faults := range []int{0, 3} {
				liftRow(t, sh, seed, faults)
			}
		}
	}
}

// liftRow is one row of TestLiftPlanIsTheSeedRun: the claims on the lifted
// plan's shape, then its runs against the seed run, then the control.
func liftRow(t *testing.T, sh liftShape, seed uint64, faults int) {
	t.Helper()
	c := liftCfg(seed, faults, sh)
	row := fmt.Sprintf("%s, seed %d faults %d", sh.name, seed, faults)
	n := sh.legacy()
	p, err := LiftPlan(c)
	if err != nil {
		t.Fatalf("%s: LiftPlan: %v", row, err)
	}
	if verr := p.Validate(3); !p.Lifted || len(p.Faults) != n+faults || verr != nil {
		t.Errorf("%s: LiftPlan gave Lifted=%v, %d faults (want %d), Validate %v", row, p.Lifted, len(p.Faults), n+faults, verr)
		return
	}
	for i := 1; i < len(p.Faults); i++ {
		if p.Faults[i].At < p.Faults[i-1].At {
			t.Errorf("%s: LiftPlan's faults are not in time order: %v", row, p.Faults)
			break
		}
	}
	file := p.Marshal()
	if !bytes.Contains(file, []byte(`"lifted": true`)) {
		t.Errorf("%s: the plan file does not say it is lifted:\n%s", row, file)
	}
	q, _, err := ParsePlan(file)
	if err != nil {
		t.Fatalf("%s: ParsePlan: %v", row, err)
	}
	if !q.Lifted || !bytes.Equal(q.Marshal(), file) {
		t.Errorf("%s: the lifted plan does not round-trip (Lifted %v):\n%s\n%s", row, q.Lifted, file, q.Marshal())
	}
	liftEventsMatch(t, row, c, sh, q, file)
	want := run(t, c).Trace
	c.Plan = q
	if got := run(t, c); !bytes.Equal(got.Trace, want) {
		t.Errorf("%s: the lifted plan's run differs from the seed run (%s vs %s)\n%s", row, got.TraceHash, traceHash(want), file)
	}
	c.Net.RandPartitions, c.RandKills = 0, 0
	if got := run(t, c); !bytes.Equal(got.Trace, want) {
		t.Errorf("%s: the lifted plan's run with the counts zeroed differs from the seed run (%s vs %s)", row, got.TraceHash, traceHash(want))
	}
	// Control: drop the event with the lowest ID (the file is in time order,
	// so find it by id); the one empty plan gets a partition instead. Another
	// run.
	one := q.Clone()
	for i, e := range one.Faults {
		if e.ID == 0 {
			one.Faults = append(one.Faults[:i:i], one.Faults[i+1:]...)
			break
		}
	}
	if len(q.Faults) == 0 {
		one.Faults = []FaultEvent{{ID: 0, At: Dur(time.Second), Kind: FPartition, Nodes: []int{1}, Dur: Dur(500 * time.Millisecond)}}
	}
	c.Plan = one
	if got := run(t, c); bytes.Equal(got.Trace, want) {
		t.Errorf("%s: the plan without its first event gave the seed run: the control compares nothing", row)
	}
	t.Logf("%s: seed run == lifted plan run (counts on and zeroed), sha256 %s; control differs", row, traceHash(want))
}

// liftEventsMatch checks that the lifted plan q is GeneratePlan's plan of c
// behind the shape's legacy events: in ID order, the shape's random
// partitions, then its random kills, with IDs 0 to n-1, then the timed
// faults with IDs n more.
func liftEventsMatch(t *testing.T, row string, c Config, sh liftShape, q *Plan, file []byte) {
	t.Helper()
	g, err := GeneratePlan(c)
	if err != nil {
		t.Fatal(err)
	}
	n := sh.legacy()
	ids, timed := byID(q.Faults), byID(g.Faults)
	for i := 0; i < n && i < len(ids); i++ {
		kind := FPartition
		if i >= sh.randParts {
			kind = FKill
		}
		if ids[i].Kind != kind || ids[i].ID != i {
			t.Errorf("%s: fault %d in ID order is id %d %s, want id %d %s", row, i, ids[i].ID, ids[i].Kind, i, kind)
		}
	}
	for i, e := range timed {
		e.ID += n
		if n+i >= len(ids) || !reflect.DeepEqual(e, ids[n+i]) {
			t.Errorf("%s: fault %d is not GeneratePlan's %v with id %d more\n%s", row, n+i, e, n, file)
		}
	}
}

// traceHash is the sha256 Result carries as TraceHash, for a message.
func traceHash(tr []byte) string {
	sum := sha256.Sum256(tr)
	return hex.EncodeToString(sum[:])
}

// TestLiftPlanWithServers: the claim holds with Servers set (2 of 3 nodes, a
// client node beside the cluster): the legacy events target servers only,
// the plan validates against Servers, and its run is the seed's run.
func TestLiftPlanWithServers(t *testing.T) {
	for seed := uint64(1); seed <= 5; seed++ {
		c := liftCfg(seed, 3, liftBase)
		c.Servers = 2
		p, err := LiftPlan(c)
		if err != nil || len(p.Faults) != 7 {
			t.Fatalf("seed %d: LiftPlan gave %d faults, err %v", seed, len(p.Faults), err)
		}
		for _, e := range byID(p.Faults)[:4] {
			for _, n := range e.Nodes {
				if n >= 2 {
					t.Errorf("seed %d: legacy event %v targets node %d, not a server", seed, e, n)
				}
			}
		}
		if err := p.Validate(2); err != nil {
			t.Errorf("seed %d: Validate(2): %v", seed, err)
		}
		want := run(t, c).Trace
		q, _, err := ParsePlan(p.Marshal())
		if err != nil {
			t.Fatal(err)
		}
		c.Plan = q
		if got := run(t, c); !bytes.Equal(got.Trace, want) {
			t.Errorf("seed %d: Servers 2: the lifted plan's run differs from the seed run (%s vs %s)", seed, got.TraceHash, traceHash(want))
		}
	}
}

// TestUnliftedPlanStillDrawsLegacy pins main's behaviour for a GeneratePlan
// plan on a config that counts legacy faults: the plan leaves them out
// (Lifted unset, no key in its file) and its run draws them itself, so it is
// the seed's run byte for byte; the same plan with the counts zeroed runs
// without them, so the counts are what that run read.
func TestUnliftedPlanStillDrawsLegacy(t *testing.T) {
	for seed := uint64(1); seed <= 5; seed++ {
		c := liftCfg(seed, 3, liftBase)
		p, err := GeneratePlan(c)
		if err != nil {
			t.Fatal(err)
		}
		if p.Lifted || len(p.Faults) != 3 || bytes.Contains(p.Marshal(), []byte("lifted")) {
			t.Errorf("seed %d: GeneratePlan gave Lifted=%v, %d faults, file %s", seed, p.Lifted, len(p.Faults), p.Marshal())
		}
		want := run(t, c).Trace
		c.Plan = p
		got := run(t, c)
		if !bytes.Equal(got.Trace, want) {
			t.Errorf("seed %d: the unlifted plan's run differs from the seed run (%s vs %s): it no longer draws the legacy faults", seed, got.TraceHash, traceHash(want))
		}
		if n := strings.Count(string(got.Trace), "sim   plan "); n != 7 {
			t.Errorf("seed %d: %d plan lines under the unlifted plan, want 7 (3 drawn, 4 legacy)", seed, n)
		}
		c.Net.RandPartitions, c.RandKills = 0, 0
		if got := run(t, c); bytes.Equal(got.Trace, want) {
			t.Errorf("seed %d: the unlifted plan with the counts zeroed gave the seed run: the legacy faults are not the draw's", seed)
		}
	}
}

// TestLiftedPlanSkipsLegacyDraw: planFaults under a lifted plan copies the
// explicit partitions and returns, whatever the counts say and whatever
// their shape (liftShapes): no draw from legacyPlanStream, no kill, no trace
// line, also when only one of the two counts is set, and when neither is.
// Under no plan and under an unlifted plan the same config draws its random
// partitions and kills (the positive control: those rows move the stream
// and trace a plan line per legacy event). The shape with nothing to draw
// moves nothing in any row, so the test also holds that some row drew: the
// stream comparison is not of untouched streams.
func TestLiftedPlanSkipsLegacyDraw(t *testing.T) {
	drew := 0 // rows that drew: the stream comparison is not vacuous
	for _, sh := range liftShapes {
		base := liftCfg(3, 0, sh)
		lifted, err := LiftPlan(base)
		if err != nil {
			t.Fatalf("%s: LiftPlan: %v", sh.name, err)
		}
		unlifted, err := GeneratePlan(base)
		if err != nil {
			t.Fatalf("%s: GeneratePlan: %v", sh.name, err)
		}
		for _, tc := range []struct {
			name string
			plan *Plan
			draw bool // the row draws the legacy faults
		}{
			{"no plan", nil, true},
			{"unlifted plan", unlifted, true},
			{"lifted plan", lifted, false},
		} {
			row := sh.name + ", " + tc.name
			c := base
			c.Plan = tc.plan
			s := planStreamsSim(c)
			before := rngState(s, s.legacyPlanRng)
			s.planFaults()
			moved := rngState(s, s.legacyPlanRng) != before
			if want := tc.draw && sh.legacy() > 0; moved != want {
				t.Errorf("%s: legacyPlanRng moved=%v, want %v", row, moved, want)
			}
			if moved {
				drew++
			}
			wantParts, wantKills, wantLines := sh.expParts, sh.expKills, 0
			if tc.draw {
				wantParts, wantKills, wantLines = sh.expParts+sh.randParts, sh.expKills+sh.randKills, sh.legacy()
			}
			if len(s.parts) != wantParts || len(s.cfg.Kills) != wantKills {
				t.Errorf("%s: %d partitions and %d kills after planFaults, want %d and %d", row, len(s.parts), len(s.cfg.Kills), wantParts, wantKills)
			}
			copied := slices.EqualFunc(s.parts, c.Net.Partitions, func(a, b Partition) bool { return reflect.DeepEqual(a, b) })
			if !tc.draw && !copied {
				t.Errorf("%s: the explicit partitions were not copied: %v, want %v", row, s.parts, c.Net.Partitions)
			}
			if n := strings.Count(s.trace.String(), " plan "); n != wantLines {
				t.Errorf("%s: %d plan lines traced, want %d:\n%s", row, n, wantLines, s.trace.String())
			}
		}
	}
	if drew == 0 {
		t.Fatal("no row drew from legacyPlanRng: the comparison was of untouched streams")
	}
}

// TestLiftPlanRefuses: LiftPlan refuses before any draw what a seed run
// cannot be (the draw would panic on RandKills with one server), and a
// Config with a Plan, lifted or not: a lift reads a seed run's draws.
func TestLiftPlanRefuses(t *testing.T) {
	noPanic := func(f func() error) (err error) {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("panic: %v", r)
			}
		}()
		return f()
	}
	lifted, err := LiftPlan(liftCfg(1, 3, liftBase))
	if err != nil {
		t.Fatal(err)
	}
	one := liftCfg(1, 3, liftBase)
	one.Nodes, one.Servers = 1, 1
	branch := liftCfg(1, 3, liftBase)
	branch.Branch = &Branch{At: time.Second, Seed: 11}
	for _, tc := range []struct {
		name string
		cfg  Config
		want string
	}{
		{"RandKills on one node", one, "no follower to kill"},
		{"negative RandKills", func() Config { c := liftCfg(1, 3, liftBase); c.RandKills = -1; return c }(), "negative kill count"},
		{"branch re-seed", branch, "branch re-seed"},
		{"a lifted plan", func() Config { c := liftCfg(1, 3, liftBase); c.Plan = lifted; return c }(), "Config.Plan is set"},
		{"an unlifted plan", func() Config { c := liftCfg(1, 3, liftBase); c.Plan, _ = GeneratePlan(c); return c }(), "Config.Plan is set"},
	} {
		err := noPanic(func() error { _, err := LiftPlan(tc.cfg); return err })
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: LiftPlan err %v, want one saying %q", tc.name, err, tc.want)
		}
	}
}

// A hand-written plan with every fault kind replays byte-identically, and
// each fault is applied at its virtual time to its node.
func TestPlanAppliesFaults(t *testing.T) {
	s := func(v string) Dur { d, _ := time.ParseDuration(v); return Dur(d) }
	p := &Plan{Format: PlanFormat, Version: PlanVersion, Seed: 9, Faults: []FaultEvent{
		{ID: 0, At: s("1s"), Kind: FPartition, Nodes: []int{2}, Dur: s("500ms")},
		{ID: 1, At: s("1.2s"), Kind: FOneWay, Nodes: []int{0}, Dur: s("300ms")},
		{ID: 2, At: s("1.5s"), Kind: FIsolate, Dur: s("400ms"), OneWay: true},
		{ID: 3, At: s("2s"), Kind: FKill, Nodes: []int{1}, Dur: s("300ms")},
		{ID: 4, At: s("3s"), Kind: FPowerLoss, Nodes: []int{2}, Dur: s("250ms")},
		{ID: 5, At: s("4s"), Kind: FPause, Nodes: []int{0}, Dur: s("700ms")},
		{ID: 6, At: s("5s"), Kind: FClockStep, Nodes: []int{1}, Mono: s("2s"), Real: s("-30m")},
		{ID: 7, At: s("5.5s"), Kind: FSlowDisk, Nodes: []int{2}, Dur: s("1s"), Factor: 40},
		{ID: 8, At: s("6s"), Kind: FPowerLossAll, Nodes: []int{0, 1, 2}, Durs: []Dur{s("100ms"), s("200ms"), s("300ms")}},
		{ID: 9, At: s("8s"), Kind: FKill, Nodes: []int{2}}, // stays dead
		{ID: 10, At: s("7s"), Kind: FSlowIO, Nodes: []int{1}, Dur: s("1s"), Factor: 30},
	}}
	c := cfg(9, true, false)
	c.Plan = p
	a, b := run(t, c), run(t, c)
	if !bytes.Equal(a.Trace, b.Trace) {
		t.Fatalf("plan replay differs: %s vs %s", a.TraceHash, b.TraceHash)
	}
	got := strings.Join(FaultLines(a.Trace), "\n")
	for _, want := range []string{
		"0.000000000 sim plan partition [2] 1s..1.5s",
		"0.000000000 sim plan kill n2 at 8s restart 0s",
		"2.000000000 n1.0 KILL",
		"2.300000000 n1.1 spawn",
		"3.000000000 n2.0 KILL (power loss)",
		"3.250000000 n2.1 spawn",
		"4.000000000 n0.0 PAUSE until 4.7s",
		"5.000000000 n1.1 CLOCK STEP mono+2s real-30m0s",
		"5.500000000 n2.1 SLOW DISK x40 until 6.5s",
		"6.000000000 n0.0 KILL (power loss)",
		"6.000000000 n1.1 KILL (power loss)",
		"6.100000000 n0.1 spawn",
		"6.300000000 n2.2 spawn",
		"8.000000000 n2.2 KILL",
		"0.000000000 sim plan slow-io n1 x30 at 7s for 1s",
		"7.000000000 n1.2 SLOW IO x30 until 8s",
		"1.500000000 sim isolate-leader",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("fault lines lack %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "n2.3 spawn") {
		t.Fatalf("a kill with no restart delay restarted:\n%s", got)
	}
	t.Logf("hand-written plan, 11 faults, sha256=%s twice", a.TraceHash)
}

// Removing a fault from a plan with a generator leaves every random stream as
// it was: the faults that stay are applied exactly as before.
func TestPlanRemoveKeepsOthers(t *testing.T) {
	c := planCfg(2)
	p, _ := GeneratePlan(c)
	q := p.Clone()
	q.Faults = q.Faults[1:]
	c.Plan = q
	r := run(t, c)
	lines := FaultLines(r.Trace)
	n := 0
	for _, l := range lines {
		if strings.Contains(l, " plan ") {
			n++
		}
	}
	if n != 7 {
		t.Fatalf("%d plan lines, want 7:\n%s", n, strings.Join(lines, "\n"))
	}
}

func TestPlanParseErrors(t *testing.T) {
	ok := `{"format":"mangosim-fault-plan","version":1,"seed":3,"faults":[{"id":0,"at":"1.5s","kind":"kill","nodes":[1],"dur":"200ms"}]}`
	p, _, err := ParsePlan([]byte(ok))
	if err != nil || p.Faults[0].At.D() != 1500*time.Millisecond || p.Validate(3) != nil {
		t.Fatalf("good plan: %v %+v", err, p)
	}
	for _, bad := range []string{
		`{"format":"mangosim-fault-plan","version":4,"seed":3,"faults":[]}`, // versions 2 and 3 are read (TestPlanParseVersions); 4 is newer
		`{"format":"other","version":1,"seed":3,"faults":[]}`,
		`{"format":"mangosim-fault-plan","version":1,"seed":3,"faults":[{"at":"1s","kind":"kill","node":1}]}`,
		`{"format":"mangosim-fault-plan","version":1,"seed":3,"faults":[{"at":"soon","kind":"kill","nodes":[1]}]}`,
	} {
		if _, _, err := ParsePlan([]byte(bad)); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	for _, e := range []FaultEvent{
		{Kind: "flood", Nodes: []int{0}},
		{Kind: FKill, Nodes: []int{3}},
		{Kind: FKill, Nodes: []int{0, 1}},
		{Kind: FPartition, Nodes: []int{0}},
		{Kind: FIsolate, Nodes: []int{0}, Dur: 1},
		{Kind: FClockStep, Nodes: []int{0}, Mono: -1},
		{Kind: FSlowDisk, Nodes: []int{0}, Dur: 1},
		{Kind: FPowerLossAll, Nodes: []int{0, 1}, Durs: []Dur{1}},
		{Kind: FKill, Nodes: []int{0}, At: -1},
	} {
		p := &Plan{Faults: []FaultEvent{e}}
		if p.Validate(3) == nil {
			t.Fatalf("Validate accepted %+v", e)
		}
	}
	dup := &Plan{Faults: []FaultEvent{{ID: 1, Kind: FKill, Nodes: []int{0}}, {ID: 1, Kind: FKill, Nodes: []int{1}}}}
	if err := dup.Validate(3); err == nil || !strings.Contains(err.Error(), "duplicate id") {
		t.Fatalf("Validate accepted duplicate ids: %v", err)
	}
	c := cfg(1, true, false)
	c.Plan = &Plan{Faults: []FaultEvent{{Kind: FKill, Nodes: []int{5}}}}
	if _, err := Run(guestWasm, c); err == nil {
		t.Fatal("Run accepted a plan with an unknown node")
	}
	c.Plan, c.Branch = &Plan{}, &Branch{At: time.Second}
	if _, err := Run(guestWasm, c); err == nil {
		t.Fatal("Run accepted a plan with a branch re-seed")
	}
}

// Durations survive the JSON file exactly, to the nanosecond.
func TestDurRoundTrip(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for i := 0; i < 10000; i++ {
		d := Dur(r.Int64N(int64(3 * time.Hour)))
		if i%2 == 0 {
			d = -d
		}
		j, _ := d.MarshalJSON()
		var e Dur
		if err := e.UnmarshalJSON(j); err != nil || e != d {
			t.Fatalf("%d -> %s -> %d (%v)", d, j, e, err)
		}
	}
	var e Dur
	if err := e.UnmarshalJSON([]byte("1500")); err != nil || e != 1500 {
		t.Fatalf("integer ns: %v %d", err, e)
	}
}

// populatedPlan is a Plan with every field, and every field of its nested
// specs and generator mix, non-zero, carrying the given faults. TestDropFaults
// builds the input and the expected value with it, so the two differ in
// Faults alone and the expectation never goes through DropFaults.
func populatedPlan(faults []FaultEvent) *Plan {
	var mix FaultMix
	mv := reflect.ValueOf(&mix).Elem()
	for i := 0; i < mv.NumField(); i++ {
		mv.Field(i).SetInt(int64(i + 1))
	}
	return &Plan{
		Format:  PlanFormat,
		Version: PlanVersion,
		Target:  "raft",
		Seed:    44,
		Args:    []string{"-faults", "4", "-eio", "0.0002", "-faultpick", "3:eio"},
		Gen:     &PlanGen{Faults: 4, Servers: 3, From: Dur(time.Second), To: Dur(6 * time.Second), Mix: mix},
		Lifted:  true,
		Derived: true,
		Note:    "shrunk",
		Faults:  faults,
		Liveness: &LivenessSpec{
			At: Dur(7 * time.Second), Bound: Dur(3 * time.Second), Core: []int{0, 2},
		},
		Supervisor: &SupervisorSpec{Delay: Dur(time.Second), Max: 5, Interval: Dur(10 * time.Second)},
	}
}

// nonZero reports the path of the first zero leaf in v ("" = none).
func nonZero(v reflect.Value, path string) string {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return path
		}
		return nonZero(v.Elem(), path)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if p := nonZero(v.Field(i), path+"."+v.Type().Field(i).Name); p != "" {
				return p
			}
		}
		return ""
	}
	if v.IsZero() {
		return path
	}
	return ""
}

// DropFaults changes the plan's timed Faults and nothing else: the per-op
// fault args, the generator (its draws are the control's identity), the
// liveness core and the supervisor policy all stay. The input is a plan with
// every field non-zero (guarded below, so a new Plan field the helper does
// not fill fails here), and the expected value is built by hand with an empty
// fault list, not through DropFaults. R3: a DropFaults that also cleared
// Liveness or Supervisor, or the generator or Args, fails the comparison.
func TestDropFaultsOnlyFaults(t *testing.T) {
	faults := []FaultEvent{
		{ID: 0, At: Dur(2 * time.Second), Kind: FKill, Nodes: []int{1}, Dur: Dur(time.Second)},
		{ID: 1, At: Dur(3 * time.Second), Kind: FPartition, Nodes: []int{0}, Dur: Dur(time.Second)},
	}
	got, want := populatedPlan(faults), populatedPlan([]FaultEvent{})
	if p := nonZero(reflect.ValueOf(got), "Plan"); p != "" {
		t.Fatalf("test input is not fully populated: %s is zero", p)
	}
	got.DropFaults()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("DropFaults changed more than Faults:\n got:  %s\n want: %s", got.Marshal(), want.Marshal())
	}
	if got.Faults == nil || len(got.Faults) != 0 {
		t.Fatalf("Faults = %#v, want empty and non-nil (the file says \"faults\": [])", got.Faults)
	}
	if !bytes.Equal(got.Marshal(), want.Marshal()) {
		t.Fatalf("JSON differs:\n got:  %s\n want: %s", got.Marshal(), want.Marshal())
	}
}

// TestPlanParseVersions: this host writes plan version 3 (PlanVersion) and
// reads versions 1 to maxPlanVersion. A plan it wrote round-trips as version
// 3 with no note; a version 2 plan, the same file under the version before
// (which decides no SYN or FIN drop, ctlPlanVersion), and a version 1 plan
// are read as written, the version 1 one with PlanNoteV1 and the other with
// no note; a newer version is refused as newer, before the strict decode,
// with or without an unknown key; a plan without a version or without the
// format is refused. The layout of the streams is the trace's, not the
// plan's: the plan a trace at another layout embeds is refused for a rerun
// by the trace reader and shown for a view, and the plan alone parses.
func TestPlanParseVersions(t *testing.T) {
	if PlanVersion != 3 || FSPlanVersion != 4 || maxPlanVersion != 4 || ctlPlanVersion != 3 {
		t.Fatalf("PlanVersion %d, FSPlanVersion %d, ctlPlanVersion %d, maxPlanVersion %d: these rows are for a host that writes 3 (4 for FS) and reads 4", PlanVersion, FSPlanVersion, ctlPlanVersion, maxPlanVersion)
	}
	p, err := GeneratePlan(planCfg(3))
	if err != nil {
		t.Fatal(err)
	}
	file := p.Marshal()
	if p.Version != PlanVersion {
		t.Fatalf("GeneratePlan wrote version %d, want PlanVersion", p.Version)
	}
	q, note, err := ParsePlan(file)
	if err != nil || note != "" || q == nil || q.Version != 3 || !bytes.Equal(q.Marshal(), file) {
		t.Fatalf("version 3, as written: err %v, note %q, plan %+v", err, note, q)
	}
	const one = `{"format":"mangosim-fault-plan","version":VERSION,"seed":3,"faults":[{"id":0,"at":"1.5s","kind":"kill","nodes":[1],"dur":"200ms"}]}`
	const oneFS = `{"format":"mangosim-fault-plan","version":VERSION,"seed":3,"args":["MANGOSIM_FS=ext4"],"faults":[{"id":0,"at":"1.5s","kind":"kill","nodes":[1],"dur":"200ms"}]}`
	const onePosix = `{"format":"mangosim-fault-plan","version":VERSION,"seed":3,"args":["MANGOSIM_FS=posix"],"faults":[{"id":0,"at":"1.5s","kind":"kill","nodes":[1],"dur":"200ms"}]}`
	for _, tc := range []struct {
		name, json, want, note string // want, note: "" for none, else a substring of the error, or the whole note
		version                int
	}{
		{"version 1", strings.ReplaceAll(one, "VERSION", "1"), "", string(PlanNoteV1), 1},
		{"version 2", strings.ReplaceAll(one, "VERSION", "2"), "", "", 2},
		{"version 3", strings.ReplaceAll(one, "VERSION", "3"), "", "", 3},
		{"version 4 with FS", strings.ReplaceAll(oneFS, "VERSION", "4"), "", "", 4},
		{"version 4 without FS", strings.ReplaceAll(one, "VERSION", "4"), "version 4 requires MANGOSIM_FS in args", "", 0},
		{"version 3 with FS", strings.ReplaceAll(oneFS, "VERSION", "3"), "version 3 carries MANGOSIM_FS; filesystem plans require version 4", "", 0},
		{"version 4 with posix", strings.ReplaceAll(onePosix, "VERSION", "4"), "", "", 4},
		{"version 3 with posix", strings.ReplaceAll(onePosix, "VERSION", "3"), "version 3 carries MANGOSIM_FS; filesystem plans require version 4", "", 0},
		{"version 5 is newer", strings.ReplaceAll(one, "VERSION", "5"), "written by a newer mangosim (plan version 5, this one reads up to 4); run it with the release that wrote it", "", 0},
		{"version 5 with a new key is newer", strings.ReplaceAll(strings.ReplaceAll(one, "VERSION", "5"), `"dur":"200ms"`, `"dur":"200ms","later":1`), "written by a newer mangosim (plan version 5,", "", 0},
		{"version 1000 is newer", strings.ReplaceAll(one, "VERSION", "1000"), "plan version 1000,", "", 0},
		{"no version key", strings.ReplaceAll(strings.ReplaceAll(one, "VERSION", "1"), `"version":1,`, ``), "version 0, this host reads versions 1 to 4", "", 0},
		{"no format key", strings.ReplaceAll(strings.ReplaceAll(one, "VERSION", "1"), `"format":"mangosim-fault-plan",`, ``), `format ""`, "", 0},
		{"another format", strings.ReplaceAll(strings.ReplaceAll(one, "VERSION", "1"), `"format":"mangosim-fault-plan"`, `"format":"other"`), `format "other"`, "", 0},
		{"version a string", strings.ReplaceAll(one, "VERSION", `"2"`), "fault plan: json: cannot unmarshal string", "", 0},
		{"version a float", strings.ReplaceAll(one, "VERSION", "2.5"), "fault plan: json: cannot unmarshal number 2.5", "", 0},
		{"version negative", strings.ReplaceAll(one, "VERSION", "-1"), "version -1, this host reads versions 1 to 4", "", 0},
		{"an unknown key", strings.ReplaceAll(strings.ReplaceAll(one, "VERSION", "1"), `"dur":"200ms"`, `"dur":"200ms","typo":1`), "unknown field", "", 0},
	} {
		q, note, err := ParsePlan([]byte(tc.json))
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v, want accepted", tc.name, err)
			continue
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
			continue
		}
		if note != PlanNote(tc.note) || (err == nil) != (q != nil) || err == nil && q.Version != tc.version {
			t.Errorf("%s: plan %+v, note %q, err %v: want version %d, note %q, and a plan only with no error", tc.name, q, note, err, tc.version, tc.note)
		}
	}
	// The stream layout is the trace's: the same version 1 plan, embedded
	// in a header recorded at layout 1 (a 0.1.x trace), is refused for a
	// rerun and shown for a view; the plan's own file knows no layout and
	// parses, with the version 1 note.
	plan := strings.ReplaceAll(one, "VERSION", "1")
	trace := headerLine(`{"guest_sha256":"g","host":"h1","go":"go1","seed":1,"args":null,"plan":` + plan + `}`)
	if _, _, err := ReadTraceFile(trace, TraceForRerun); err == nil || !strings.Contains(err.Error(), "random-stream layout 1 (mangosim 0.1.x)") {
		t.Errorf("a rerun of a layout 1 trace: %v, want the layout refusal", err)
	}
	h, _, err := ReadTraceFile(trace, TraceForView)
	if err != nil || h.Plan == nil || h.Plan.Version != 1 || len(h.Plan.Faults) != 1 {
		t.Errorf("a view of a layout 1 trace: %v, plan %+v", err, h.Plan)
	}
	if q, note, err := ParsePlan([]byte(plan)); err != nil || note != PlanNoteV1 || q == nil || q.Version != 1 {
		t.Errorf("the embedded plan alone: %v, note %q, plan %+v", err, note, q)
	}
}

// TestPlanNote: planNote(version, written) is PlanNoteV1 exactly for a
// version 1 plan read by a host that writes a later version; every other
// pair, on each side of both comparisons, has no note. ParsePlan calls it
// with written = PlanVersion, so this host, which writes 3, notes every
// version 1 plan and no version 2 or 3 plan: a version 2 plan replays its
// SYN and FIN drops as its seed drew them (Arm.OpsVersion), the recorded run.
// The note is one sentence a user can act on (PlanNoteV1's comment), pinned
// word for word: it names the plan's version (a note that omits it is the
// mutant), says what the run does, and says to replay the run from a record
// of it, not from the version 1 file.
func TestPlanNote(t *testing.T) {
	const sentence = "fault plan version 1 (mangosim 0.1.x): its faults apply as written with this release's message delays, so the run is not the 0.1.x one; to replay this run, replay a record of it (faults.json, the trace header), not this file"
	if PlanNoteV1 != sentence {
		t.Errorf("PlanNoteV1 = %q, want the plan's sentence %q", PlanNoteV1, sentence)
	}
	for _, written := range []int{0, 1, 2, 3, 4} {
		for _, version := range []int{-1, 0, 1, 2, 3, 4} {
			want := PlanNote("")
			if version == 1 && written >= 2 {
				want = PlanNoteV1
			}
			if got := planNote(version, written); got != want {
				t.Errorf("planNote(%d, %d) = %q, want %q", version, written, got, want)
			}
		}
	}
	if PlanVersion != 3 {
		t.Fatalf("PlanVersion %d: the next rows are for the host that writes 3", PlanVersion)
	}
	if got := planNote(1, PlanVersion); got != PlanNoteV1 {
		t.Errorf("planNote(1, PlanVersion) = %q, want %q: this host writes version 3", got, PlanNoteV1)
	}
	for _, v := range []int{2, 3, 4} {
		if got := planNote(v, PlanVersion); got != "" {
			t.Errorf("planNote(%d, PlanVersion) = %q: a version %d plan is a recorded run, note nothing", v, got, v)
		}
	}
	if got := planNote(1, maxPlanVersion); got != PlanNoteV1 {
		t.Errorf("planNote(1, maxPlanVersion) = %q, want %q", got, PlanNoteV1)
	}
}

// TestRecordVersion: a record of a run that replayed a version 1 plan is a
// version 2 plan (RecordVersion): the lowest version that replays the record
// to the run's trace and is not a 0.1.x plan, so its replay prints no note.
// A version 2, 3 or 4 plan is recorded at its own version, and so is every
// version a parser hands over, 1 to maxPlanVersion (ParsePlan refuses the
// rest). recordVersion walks ctl (ctlPlanVersion, the first version whose op
// faults decide the SYN and FIN drops): while version 2 is below it, both
// versions replay a version 1 plan's run and the record takes 2; where
// version 2 is at or above it, only version 1 replays that run, and the
// record keeps 1 (planNote then notes it: the record cannot avoid that).
// The replay itself is TestExecPlanV2KeepsSYNDrop's (cmd/mangosim) and
// TestRaftsimPlanV1Record's (internal/raftcmd).
func TestRecordVersion(t *testing.T) {
	if PlanVersion != 3 || FSPlanVersion != 4 || maxPlanVersion != 4 || ctlPlanVersion != 3 {
		t.Fatalf("PlanVersion %d, FSPlanVersion %d, maxPlanVersion %d, ctlPlanVersion %d: these rows are for a host that writes 3 (4 for FS), reads 4 and decides the drops from 3", PlanVersion, FSPlanVersion, maxPlanVersion, ctlPlanVersion)
	}
	for v := 1; v <= maxPlanVersion; v++ {
		want := v
		if v == 1 {
			want = 2
		}
		if got := RecordVersion(v); got != want {
			t.Errorf("RecordVersion(%d) = %d, want %d", v, got, want)
		}
		if note := planNote(RecordVersion(v), PlanVersion); note != "" {
			t.Errorf("a record of a version %d plan at version %d replays with the note %q; want none", v, RecordVersion(v), note)
		}
	}
	for _, ctl := range []int{1, 2, 3, 4} {
		for v := 1; v <= 4; v++ {
			want := v
			if v < 2 && 2 < ctl {
				want = 2
			}
			if got := recordVersion(v, ctl); got != want {
				t.Errorf("recordVersion(%d, %d) = %d, want %d", v, ctl, got, want)
			}
		}
	}
}
