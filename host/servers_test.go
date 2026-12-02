package host

import (
	"fmt"
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"
	"time"
)

// drawnFaults runs planFaults exactly the way Run and GeneratePlan do (same
// streams, initStreams; same call) and returns the partitions and kills it
// drew plus one draw from its stream (legacyPlanStream) after it (the
// tail), without running anything.
func drawnFaults(c Config) (parts []Partition, kills []Kill, tail uint64) {
	s := &Sim{cfg: c, pcg: map[*rand.Rand]*rand.PCG{}}
	s.initStreams()
	s.planFaults()
	return s.parts, s.cfg.Kills, s.legacyPlanRng.Uint64()
}

// With Servers=2 on 3 nodes the legacy random partitions and kills target
// only nodes 0 and 1: node 2 (a client) is never faulted. Both servers are
// still picked (positive control, so the test cannot pass vacuously).
func TestPlanFaultsTargetServersOnly(t *testing.T) {
	sides := map[int]int{}
	kills1 := 0
	for seed := uint64(1); seed <= 300; seed++ {
		c := Config{
			RunSpec: RunSpec{
				Seed:      seed,
				Nodes:     3,
				Servers:   2,
				StopAt:    5 * time.Second,
				RandKills: 2,
				Net:       DefaultNet(),
			},
		}
		c.Net.RandPartitions = 2
		parts, kills, _ := drawnFaults(c)
		if len(parts) != 2 || len(kills) != 2 {
			t.Fatalf("seed %d: drew %d partitions, %d kills; want 2 and 2", seed, len(parts), len(kills))
		}
		for _, p := range parts {
			if len(p.Side) != 1 || p.Side[0] < 0 || p.Side[0] > 1 {
				t.Fatalf("seed %d: partition side %v outside servers 0..1", seed, p.Side)
			}
			sides[p.Side[0]]++
		}
		for _, k := range kills {
			if k.Node != 1 {
				t.Fatalf("seed %d: kill n%d; want n1, the only server besides node 0", seed, k.Node)
			}
			kills1++
		}
	}
	if sides[0] == 0 || sides[1] == 0 {
		t.Fatalf("partitions of node 0: %d, of node 1: %d; want both picked (positive control)", sides[0], sides[1])
	}
	if kills1 == 0 {
		t.Fatal("no seed killed node 1 (positive control)")
	}
	t.Logf("300 seeds: partitions n0=%d n1=%d, kills of n1=%d", sides[0], sides[1], kills1)
}

// H1, at the unit the fix touches: the legacy plan stream's draw sequence (count,
// order and values) is part of the trace contract. The full drawn plan for
// seeds 7 and 8 — each partition's From/To and side node, each kill's node,
// At and RestartAt — plus one draw from the stream after planFaults is
// pinned to what legacyPlanStream draws (StreamLayout 2) with Servers=3 (== Nodes, the default):
// an extra draw at the end of planFaults leaves the plan values alone but
// moves the tail draw, and a missing, reordered or re-ranged draw (a from
// swapped for a duration, a different IntN bound) moves the plan values
// themselves.
func TestPlanFaultsDrawSequencePinned(t *testing.T) {
	for _, seed := range []uint64{7, 8} {
		c := Config{
			RunSpec: RunSpec{
				Seed:      seed,
				Nodes:     3,
				Servers:   3,
				StopAt:    5 * time.Second,
				RandKills: 4,
				Net:       DefaultNet(),
			},
		}
		c.Net.RandPartitions = 6
		parts, kills, tail := drawnFaults(c)
		var got []string
		for _, p := range parts {
			got = append(got, fmt.Sprintf("part %v..%v n%d", p.From, p.To, p.Side[0]))
		}
		for _, k := range kills {
			got = append(got, fmt.Sprintf("kill n%d at %v restart %v", k.Node, k.At, k.RestartAt))
		}
		got = append(got, fmt.Sprintf("tail %d", tail))
		if g, w := strings.Join(got, "\n"), pinnedPlan[seed]; g != w {
			t.Errorf("seed %d draw sequence moved:\ngot:\n%s\nwant:\n%s", seed, g, w)
		}
	}
}

// pinnedPlan holds the pinned draw sequences (seed → lines) legacyPlanStream
// draws; to re-record, empty it and paste the test's got block.
var pinnedPlan = map[uint64]string{
	7: `part 1.152193489s..2.150286549s n1
part 1.311233245s..1.799400763s n0
part 1.026439634s..1.23281273s n2
part 1.397426345s..1.588297096s n1
part 102.244449ms..925.955207ms n1
part 467.908314ms..1.357203427s n2
kill n1 at 101.26465ms restart 284.521763ms
kill n2 at 101.362925ms restart 512.090341ms
kill n2 at 306.794391ms restart 452.798262ms
kill n2 at 681.761089ms restart 953.202409ms
tail 6660786825720301044`,
	8: `part 94.01953ms..1.156337771s n2
part 458.492139ms..1.061362541s n2
part 401.89525ms..1.432576797s n2
part 190.593941ms..914.791558ms n1
part 374.674769ms..1.155937944s n0
part 1.123480081s..1.537615439s n2
kill n2 at 1.107782581s restart 1.250623708s
kill n2 at 1.209730568s restart 1.493048533s
kill n2 at 658.007311ms restart 1.049265233s
kill n2 at 754.920094ms restart 883.078669ms
tail 242867477223298354`,
}

// Servers == Nodes keeps every trace byte-identical to the default (H1):
// the same seeds give the same trace hash with Servers unset and with
// Servers = Nodes.
func TestServersEqualsNodesKeepsTrace(t *testing.T) {
	for seed := uint64(1); seed <= 8; seed++ {
		def := cfg(seed, false, true) // faults: 1 random partition, 1 random kill
		exp := cfg(seed, false, true)
		exp.Servers = 3 // == Nodes
		a, b := run(t, def), run(t, exp)
		if a.TraceHash != b.TraceHash {
			t.Fatalf("seed %d: Servers=3 trace %s, default %s", seed, b.TraceHash, a.TraceHash)
		}
	}
}

// Through a real run: with Servers=2 on 3 nodes the trace's plan lines name
// only nodes 0 and 1, and node 1 is still faulted (positive control).
func TestServersLimitsRandomFaultsInTrace(t *testing.T) {
	part := regexp.MustCompile(`plan partition \[(\d+)\]`)
	kill := regexp.MustCompile(`plan kill n(\d+)`)
	n1 := 0
	for seed := uint64(1); seed <= 8; seed++ {
		c := cfg(seed, false, false)
		c.Servers = 2
		c.Net.RandPartitions = 2
		c.RandKills = 2
		r := run(t, c)
		for _, m := range part.FindAllStringSubmatch(string(r.Trace), -1) {
			if m[1] == "2" {
				t.Fatalf("seed %d: trace partitions node 2:\n%s", seed, m[0])
			}
			if m[1] == "1" {
				n1++
			}
		}
		for _, m := range kill.FindAllStringSubmatch(string(r.Trace), -1) {
			if m[1] == "2" {
				t.Fatalf("seed %d: trace kills node 2:\n%s", seed, m[0])
			}
			if m[1] == "1" {
				n1++
			}
		}
	}
	if n1 == 0 {
		t.Fatal("no seed faulted node 1 (positive control)")
	}
	t.Logf("8 seeds: %d plan lines faulted node 1", n1)
}

// RandKills needs a server besides node 0 to kill, whatever limits the
// fault targets: Nodes < 2 (the old refusal, kept) and Servers < 2 (new)
// both refuse before any side effect; two servers still draw.
func TestCheckFaultsRandKillsServers(t *testing.T) {
	err := Config{RunSpec: RunSpec{Nodes: 2, Servers: 1, RandKills: 1}}.checkFaults()
	if err == nil || !strings.Contains(err.Error(), "RandKills=1 but Servers=1") ||
		!strings.Contains(err.Error(), "set RandKills to 0 or Servers to 2 or more") {
		t.Fatalf("Servers=1: err %v, want the Servers refusal with cause and fix", err)
	}
	if err := (Config{RunSpec: RunSpec{Nodes: 2, Servers: 2, RandKills: 1}}.checkFaults()); err != nil {
		t.Fatalf("Servers=2: %v", err)
	}
	if err := (Config{RunSpec: RunSpec{Nodes: 2, RandKills: 1}}.checkFaults()); err != nil {
		t.Fatalf("Servers unset, Nodes=2: %v", err)
	}
	err = Config{RunSpec: RunSpec{Nodes: 1, RandKills: 1}}.checkFaults()
	if err == nil || !strings.Contains(err.Error(), "no follower to kill on 1 node") {
		t.Fatalf("Nodes=1: err %v, want the old Nodes refusal kept", err)
	}
	// A negative count must not read as "no kills": sim refuses a negative
	// Scenario.Kills, and this catches a negative RandKills that reaches
	// host anyway (e.g. one a Tune writes).
	err = Config{RunSpec: RunSpec{Nodes: 3, RandKills: -1}}.checkFaults()
	if err == nil || !strings.Contains(err.Error(), "RandKills=-1: negative kill count") {
		t.Fatalf("RandKills=-1: err %v, want the negative-count refusal", err)
	}
	if _, err := GeneratePlan(Config{RunSpec: RunSpec{Seed: 1, Nodes: 3, RandKills: -1, StopAt: 5 * time.Second, Net: DefaultNet()}}); err == nil ||
		!strings.Contains(err.Error(), "RandKills=-1: negative kill count") {
		t.Fatalf("GeneratePlan RandKills=-1: %v, want the negative-count refusal", err)
	}
	// Through the exported paths: the draw would be 1 + IntN(0), so both
	// refuse before any side effect.
	c := Config{RunSpec: RunSpec{Seed: 1, Nodes: 3, Servers: 1, RandKills: 1, StopAt: 5 * time.Second, Net: DefaultNet()}}
	if _, err := GeneratePlan(c); err == nil || !strings.Contains(err.Error(), "Servers=1") {
		t.Fatalf("GeneratePlan: %v, want the Servers refusal", err)
	}
	if _, err := Run(guestWasm, c); err == nil || !strings.Contains(err.Error(), "Servers=1") {
		t.Fatalf("Run: %v, want the Servers refusal", err)
	}
}

// Servers is a node count: outside 0 (all nodes) .. Nodes the random-fault
// draws would index nodes that do not exist (a partition of a phantom node,
// which the coverage line still counts) or panic (IntN of a negative), so
// checkFaults refuses it before any side effect — with partitions, with
// kills, and through the exported Run and GeneratePlan.
func TestCheckFaultsServersRange(t *testing.T) {
	for _, tc := range []struct {
		name             string
		servers          int
		randParts, kills int
		ok               bool
	}{
		{"partitions, Servers=-1", -1, 2, 0, false},
		{"kills, Servers=-1", -1, 0, 2, false},
		{"partitions, Servers=Nodes+1", 4, 2, 0, false},
		{"partitions, Servers=Nodes+2", 5, 2, 0, false},
		{"kills, Servers=Nodes+2", 5, 0, 2, false},
		{"partitions, Servers=Nodes", 3, 2, 0, true},
		{"kills, Servers=Nodes-1", 2, 0, 2, true},
		{"unset (0 = all nodes)", 0, 2, 2, true},
	} {
		c := Config{
			RunSpec: RunSpec{
				Seed:      1,
				Nodes:     3,
				Servers:   tc.servers,
				StopAt:    5 * time.Second,
				RandKills: tc.kills,
				Net:       DefaultNet(),
			},
		}
		c.Net.RandPartitions = tc.randParts
		err := c.checkFaults()
		if tc.ok && err != nil {
			t.Errorf("%s: %v, want accepted", tc.name, err)
		}
		if !tc.ok && (err == nil || !strings.Contains(err.Error(), fmt.Sprintf("Servers=%d but Nodes=3", tc.servers)) ||
			!strings.Contains(err.Error(), "0 (all nodes) <= Servers <= Nodes")) {
			t.Errorf("%s: err %v, want the Servers range refusal", tc.name, err)
		}
	}
	// Both out-of-range shapes, partitions-only (used to plan a partition of
	// a node that does not exist) and kills-only (used to panic on IntN),
	// through the exported paths.
	for _, srv := range []int{-1, 5} {
		for _, tc := range []struct {
			name             string
			randParts, kills int
		}{
			{"partitions-only", 2, 0},
			{"kills-only", 0, 2},
		} {
			c := Config{
				RunSpec: RunSpec{
					Seed:      1,
					Nodes:     3,
					Servers:   srv,
					StopAt:    5 * time.Second,
					RandKills: tc.kills,
					Net:       DefaultNet(),
				},
			}
			c.Net.RandPartitions = tc.randParts
			if _, err := GeneratePlan(c); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("Servers=%d but Nodes=3", srv)) {
				t.Errorf("Servers=%d %s GeneratePlan: %v, want the Servers range refusal", srv, tc.name, err)
			}
			if _, err := Run(guestWasm, c); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("Servers=%d but Nodes=3", srv)) {
				t.Errorf("Servers=%d %s Run: %v, want the Servers range refusal", srv, tc.name, err)
			}
		}
	}
}
