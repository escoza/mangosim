package host

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

// The fault plan draws from streams of its own (StreamLayout 2 on): the timed
// plan from faultPlanStream (planRng), the kv harness's random partitions
// and kills from legacyPlanStream (legacyPlanRng). These tests hold the
// property that buys: planning moves no other stream, so the message delays
// of a run do not depend on how many faults its plan has.

// planStreamsSim is a Sim built the way Run and GeneratePlan build their
// streams (initStreams), with no guest, for c.
func planStreamsSim(c Config) *Sim {
	if c.Nodes == 0 {
		c.Nodes = 3
	}
	if c.Servers == 0 {
		c.Servers = c.Nodes
	}
	s := &Sim{cfg: c, pcg: map[*rand.Rand]*rand.PCG{}}
	s.initStreams()
	return s
}

// rngState is the PCG state of one of s's streams: what it draws next.
func rngState(s *Sim, r *rand.Rand) string {
	b, err := s.pcg[r].MarshalBinary()
	if err != nil {
		panic(err) // rand.PCG.MarshalBinary never fails
	}
	return string(b)
}

// planMix is a kind mix the kv test guest runs (no disk kinds): partitions,
// kills and pauses.
var planMix = FaultMix{Partition: 1, Kill: 1, Pause: 1}

// TestPlanDrawLeavesNetStream: planFaults and planRandom, as Run calls them
// at t=0, leave every stream but their own as initStreams made it, for 0, 1
// and 8 timed faults and for the kv harness's random partitions and kills.
// Positive control: a row that plans something moves its own stream, so the
// comparison is not of two untouched streams.
func TestPlanDrawLeavesNetStream(t *testing.T) {
	for _, tc := range []struct {
		name          string
		faults, parts int // Config.RandFaults, Net.RandPartitions
		kills         int // Config.RandKills
	}{
		{"none", 0, 0, 0}, {"faults 1", 1, 0, 0}, {"faults 8", 8, 0, 0},
		{"legacy 2+2", 0, 2, 2}, {"faults 8, legacy 2+2", 8, 2, 2},
	} {
		c := Config{RunSpec: RunSpec{Seed: 5, StopAt: 10 * time.Second, Net: DefaultNet(), FaultMix: planMix}}
		c.RandFaults, c.Net.RandPartitions, c.RandKills = tc.faults, tc.parts, tc.kills
		s := planStreamsSim(c)
		before := map[string]string{}
		for _, st := range simStreams {
			if r := *st.field(s); r != nil {
				before[fmt.Sprintf("%p", st.field(s))] = rngState(s, r)
			}
		}
		plan0, legacy0 := rngState(s, s.planRng), rngState(s, s.legacyPlanRng)
		s.planFaults()
		s.planRandom()
		for _, st := range simStreams {
			r := *st.field(s)
			if r == nil || r == s.planRng || r == s.legacyPlanRng {
				continue
			}
			if rngState(s, r) != before[fmt.Sprintf("%p", st.field(s))] {
				name := "a stream"
				if r == s.netRng {
					name = "netRng"
				}
				t.Errorf("%s: planning moved %s", tc.name, name)
			}
		}
		if moved := rngState(s, s.planRng) != plan0; moved != (tc.faults > 0) {
			t.Errorf("%s: planRng moved=%v, want %v (positive control)", tc.name, moved, tc.faults > 0)
		}
		if moved := rngState(s, s.legacyPlanRng) != legacy0; moved != (tc.parts+tc.kills > 0) {
			t.Errorf("%s: legacyPlanRng moved=%v, want %v (positive control)", tc.name, moved, tc.parts+tc.kills > 0)
		}
	}
}

// TestPlanRunDrawsNothing: a run of a plan (Config.Plan, its generator set)
// makes no draw at t=0, from faultPlanStream or any other stream: the plan's
// faults apply as written (planRandom). Positive control: the same Config
// without the plan moves planRng, so the comparison is not vacuous.
func TestPlanRunDrawsNothing(t *testing.T) {
	c := streamPlanCfg(5, 8)
	c.Nodes, c.Servers = 3, 3
	p, err := GeneratePlan(c)
	if err != nil || p.Gen == nil || len(p.Faults) == 0 {
		t.Fatalf("GeneratePlan: plan %+v, err %v: want a generator and faults", p, err)
	}
	state := func(s *Sim) string {
		var b strings.Builder
		for _, st := range simStreams {
			if r := *st.field(s); r != nil {
				b.WriteString(rngState(s, r))
			}
		}
		return b.String()
	}
	free := planStreamsSim(c)
	free0 := rngState(free, free.planRng)
	free.planRandom()
	if rngState(free, free.planRng) == free0 {
		t.Fatal("positive control: RandFaults 8 with no plan left planRng unmoved")
	}
	c.Plan = p
	s := planStreamsSim(c)
	before := state(s)
	s.planRandom()
	if state(s) != before {
		t.Error("a plan run drew from a stream at t=0; the plan's faults apply as written and nothing is drawn")
	}
}

// TestFaultCountPrefix: RandFaults N+1 draws the same first N faults as
// RandFaults N (genFaults draws each fault in turn from planRng), and the
// message-delay stream is in the same state after either plan.
func TestFaultCountPrefix(t *testing.T) {
	for seed := uint64(1); seed <= 20; seed++ {
		for _, n := range []int{0, 1, 5} {
			c := Config{RunSpec: RunSpec{Seed: seed, StopAt: 10 * time.Second, Net: DefaultNet(), FaultMix: planMix}}
			c.RandFaults = n
			a := planStreamsSim(c)
			c.RandFaults = n + 1
			b := planStreamsSim(c)
			pa, err := GeneratePlan(a.cfg)
			if err != nil {
				t.Fatal(err)
			}
			pb, err := GeneratePlan(b.cfg)
			if err != nil {
				t.Fatal(err)
			}
			if len(pb.Faults) != n+1 {
				t.Fatalf("seed %d: RandFaults %d gave %d faults", seed, n+1, len(pb.Faults))
			}
			byIDa, byIDb := byID(pa.Faults), byID(pb.Faults)
			for i := range byIDa {
				if fmt.Sprint(byIDa[i]) != fmt.Sprint(byIDb[i]) {
					t.Errorf("seed %d: fault %d of RandFaults %d is %v, of RandFaults %d %v", seed, i, n, byIDa[i], n+1, byIDb[i])
				}
			}
			a.planRandom()
			b.planRandom()
			if rngState(a, a.netRng) != rngState(b, b.netRng) {
				t.Errorf("seed %d: netRng differs after planning %d and %d faults", seed, n, n+1)
			}
		}
	}
}

// traceTime is the virtual time in ns of one trace line ("S.NNNNNNNNN who
// text"), and false for a line with no time prefix.
func traceTime(l string) (int64, bool) {
	ts, _, ok := strings.Cut(l, " ")
	sec, frac, ok2 := strings.Cut(ts, ".")
	if !ok || !ok2 || len(frac) != 9 {
		return 0, false
	}
	var s, ns int64
	if _, err := fmt.Sscanf(sec+" "+frac, "%d %d", &s, &ns); err != nil {
		return 0, false
	}
	return s*1e9 + ns, true
}

// tracePrefix is the lines of tr before virtual time before (ns), without
// the t=0 plan lines (the sim's "plan ..." lines, one per planned fault),
// which list the plan and so differ between plans by design.
func tracePrefix(tr []byte, before int64) []string {
	var out []string
	for _, l := range strings.Split(string(tr), "\n") {
		at, ok := traceTime(l)
		if !ok || at >= before {
			if ok {
				break
			}
			continue
		}
		if at == 0 && strings.Contains(l, " plan ") {
			continue
		}
		out = append(out, l)
	}
	return out
}

// samePrefix fails t unless a and b hold the same lines before before (ns),
// t=0 plan lines aside, and the prefix holds a TCP delivery (positive
// control: a prefix of setup lines alone would compare no message delay).
func samePrefix(t *testing.T, what string, a, b []byte, before int64) {
	t.Helper()
	pa, pb := tracePrefix(a, before), tracePrefix(b, before)
	n := len(pa)
	if len(pb) < n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		if pa[i] != pb[i] {
			t.Errorf("%s: line %d before %v differs:\n  %s\n  %s", what, i, time.Duration(before), pa[i], pb[i])
			return
		}
	}
	if len(pa) != len(pb) {
		t.Errorf("%s: %d and %d lines before %v", what, len(pa), len(pb), time.Duration(before))
		return
	}
	if !strings.Contains(strings.Join(pa, "\n"), " deliver ") {
		t.Errorf("%s: no delivery before %v (positive control)", what, time.Duration(before))
	}
}

// firstFault is the earliest At of p's faults, ns.
func firstFault(p *Plan) int64 {
	first := int64(-1)
	for _, e := range p.Faults {
		if at := int64(e.At.D()); first < 0 || at < first {
			first = at
		}
	}
	return first
}

// streamPlanCfg is the kv guest's config with RandFaults timed faults of planMix
// in a window that opens at 400 ms, so the run has deliveries before the
// first fault.
func streamPlanCfg(seed uint64, faults int) Config {
	c := cfg(seed, false, false)
	c.StopAt = 3 * time.Second
	c.RandFaults, c.FaultMix = faults, planMix
	c.FaultFrom, c.FaultTo = 400*time.Millisecond, 2*time.Second
	return c
}

// TestFaultsOffKeepsDelays: for 20 seeds the trace of a 6-fault run equals
// the trace of the same seed with no faults up to the first fault's time
// (t=0 plan lines aside): the plan draw moves no message delay.
func TestFaultsOffKeepsDelays(t *testing.T) {
	for seed := uint64(1); seed <= 20; seed++ {
		on := streamPlanCfg(seed, 6)
		p, err := GeneratePlan(on)
		if err != nil {
			t.Fatal(err)
		}
		samePrefix(t, fmt.Sprintf("seed %d faults 6 vs 0", seed), run(t, on).Trace, run(t, streamPlanCfg(seed, 0)).Trace, firstFault(p))
	}
}

// TestRemoveOneFaultKeepsDelays: a plan P from GeneratePlan, and P without
// its last fault (in time), run the same up to that fault's time; P without
// its first fault runs the same as P up to the first fault's time.
func TestRemoveOneFaultKeepsDelays(t *testing.T) {
	for seed := uint64(1); seed <= 8; seed++ {
		c := streamPlanCfg(seed, 6)
		p, err := GeneratePlan(c)
		if err != nil {
			t.Fatal(err)
		}
		p.Sort()
		c.Plan = p
		full := run(t, c).Trace
		for _, drop := range []struct {
			name string
			i    int
		}{{"last", len(p.Faults) - 1}, {"first", 0}} {
			q := p.Clone()
			at := int64(q.Faults[drop.i].At.D())
			q.Faults = append(q.Faults[:drop.i:drop.i], q.Faults[drop.i+1:]...)
			c.Plan = q
			samePrefix(t, fmt.Sprintf("seed %d without its %s fault", seed, drop.name), full, run(t, c).Trace, at)
		}
		c.Plan = nil
		if seeded := run(t, c).Trace; !bytes.Equal(seeded, full) {
			t.Errorf("seed %d: the unedited plan's run differs from its seed's run", seed)
		}
	}
}
