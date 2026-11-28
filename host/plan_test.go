package host

import (
	"bytes"
	"math/rand/v2"
	"reflect"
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
		q, err := ParsePlan(file)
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
	p, err := ParsePlan([]byte(ok))
	if err != nil || p.Faults[0].At.D() != 1500*time.Millisecond || p.Validate(3) != nil {
		t.Fatalf("good plan: %v %+v", err, p)
	}
	for _, bad := range []string{
		`{"format":"mangosim-fault-plan","version":2,"seed":3,"faults":[]}`,
		`{"format":"other","version":1,"seed":3,"faults":[]}`,
		`{"format":"mangosim-fault-plan","version":1,"seed":3,"faults":[{"at":"1s","kind":"kill","node":1}]}`,
		`{"format":"mangosim-fault-plan","version":1,"seed":3,"faults":[{"at":"soon","kind":"kill","nodes":[1]}]}`,
	} {
		if _, err := ParsePlan([]byte(bad)); err == nil {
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
