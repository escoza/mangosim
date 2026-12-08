package host

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
)

// X3: UDP between simulated nodes (udp.go; guest side simnet/udp_wasip1.go).

var udpWasm []byte

func udpGuest(t *testing.T) []byte {
	t.Helper()
	if udpWasm == nil {
		udpWasm = buildWasm(t, "../simnet/udpprobe")
	}
	return udpWasm
}

func udpCfg(seed uint64, cs string) Config {
	return Config{
		RunSpec: RunSpec{
			Seed:   seed,
			Nodes:  3,
			StopAt: 5 * time.Second,
			Net:    NetConfig{MinLat: time.Millisecond, MaxLat: 4 * time.Millisecond},
			Args:   func(id int) []string { return []string{"-id", fmt.Sprint(id), "-case", cs} },
		},
	}
}

func runUDP(t *testing.T, c Config) *Result {
	t.Helper()
	r, err := Run(udpGuest(t), c)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(r.Trace, []byte("| FAIL")) || bytes.Contains(r.Trace, []byte("| ERR")) {
		t.Fatalf("guest failure:\n%s", r.Trace)
	}
	return r
}

var reDone = regexp.MustCompile(`\| DONE (\d) got=(\d+)`)

func gotCounts(t *testing.T, r *Result) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, m := range reDone.FindAllSubmatch(r.Trace, -1) {
		out[string(m[1])] = string(m[2])
	}
	if len(out) != 2 {
		t.Fatalf("clients did not finish:\n%s", r.Trace)
	}
	return out
}

// Two clients get all of their datagrams echoed through the server; the
// source address is the sender's node address and port; the same seed gives
// a byte-identical trace and another seed a different one.
func TestUDPEchoDeterministic(t *testing.T) {
	a, b := runUDP(t, udpCfg(1, "echo")), runUDP(t, udpCfg(1, "echo"))
	if got := gotCounts(t, a); got["1"] != "5" || got["2"] != "5" {
		t.Fatalf("echoes lost on a quiet network: %v", got)
	}
	if !bytes.Equal(a.Trace, b.Trace) {
		t.Fatal("same seed, different trace")
	}
	for _, want := range []string{`SERVER from 10.0.0.2:`, `SERVER from 10.0.0.3:`, `"hello-1-0"`, `from 10.0.0.1:9000`, "udp bind n0:9000"} {
		if !strings.Contains(string(a.Trace), want) {
			t.Errorf("trace lacks %q", want)
		}
	}
	if c := runUDP(t, udpCfg(2, "echo")); bytes.Equal(a.Trace, c.Trace) {
		t.Error("different seeds, same trace (latency is seeded)")
	}
}

// A partition drops datagrams in both directions, whether the partition
// holds or drops TCP segments: nothing retransmits UDP. After the heal the
// client's datagrams get through again.
func TestUDPPartitionDrops(t *testing.T) {
	for _, drops := range []bool{false, true} {
		c := udpCfg(1, "echo")
		c.Net.PartitionDrops = drops
		c.Net.Partitions = []Partition{{From: 0, To: 700 * time.Millisecond, Side: []int{2}}}
		r := runUDP(t, c)
		got := gotCounts(t, r)
		if got["1"] != "5" {
			t.Errorf("drops=%v: node 1 is not partitioned but got %s/5", drops, got["1"])
		}
		if got["2"] == "5" || got["2"] == "0" {
			t.Errorf("drops=%v: node 2 should lose some echoes and keep others, got %s/5", drops, got["2"])
		}
		if !strings.Contains(string(r.Trace), "udp DROP") || !strings.Contains(string(r.Trace), "(partition)") {
			t.Errorf("drops=%v: no partition drop in the trace", drops)
		}
	}
}

// DropProb loses datagrams without an RTO delay, and the loss is seeded.
func TestUDPRandomLoss(t *testing.T) {
	c := udpCfg(3, "echo")
	c.Net.DropProb = 0.5
	a, b := runUDP(t, c), runUDP(t, c)
	if !bytes.Equal(a.Trace, b.Trace) {
		t.Fatal("same seed, different trace")
	}
	if !strings.Contains(string(a.Trace), "udp LOST") {
		t.Fatal("no loss at DropProb 0.5")
	}
	if got := gotCounts(t, a); got["1"] == "5" && got["2"] == "5" {
		t.Fatalf("no echo was lost at DropProb 0.5: %v", got)
	}
}

var reOrder = regexp.MustCompile(`\| ORDER got=(\d+) uniq=(\d+) dups=(\d+) inv=(\d+) bad=(\d+)`)

func orderRun(t *testing.T, seed uint64, mod func(*NetConfig)) (got, uniq, dups, inv, bad int, r *Result) {
	t.Helper()
	c := udpCfg(seed, "order")
	c.StopAt = 8 * time.Second
	c.Net.MinLat, c.Net.MaxLat = time.Millisecond, 30*time.Millisecond // wide jitter
	if mod != nil {
		mod(&c.Net)
	}
	r = runUDP(t, c)
	m := reOrder.FindSubmatch(r.Trace)
	if m == nil {
		t.Fatalf("no ORDER line:\n%s", r.Trace)
	}
	fmt.Sscan(string(m[1])+" "+string(m[2])+" "+string(m[3])+" "+string(m[4])+" "+string(m[5]), &got, &uniq, &dups, &inv, &bad)
	return
}

// Datagram honesty: with no faults configured, 200 datagrams sent in a
// burst over a jittery network all arrive, once, in order, with their
// boundaries and contents intact. Loss, reordering and duplication appear
// only when their knob is set, and boundaries survive them.
func TestUDPHonestSemantics(t *testing.T) {
	for seed := uint64(1); seed <= 3; seed++ {
		got, uniq, dups, inv, bad, r := orderRun(t, seed, nil)
		if got != 200 || uniq != 200 || dups != 0 || inv != 0 || bad != 0 {
			t.Fatalf("quiet network, seed %d: got=%d uniq=%d dups=%d inv=%d bad=%d", seed, got, uniq, dups, inv, bad)
		}
		for _, f := range []string{"udp LOST", "udp DROP", "udp REORDER", "udp DUP"} {
			if strings.Contains(string(r.Trace), f) {
				t.Fatalf("quiet network, seed %d: trace has %q", seed, f)
			}
		}
	}
	got, uniq, _, _, bad, r := orderRun(t, 1, func(n *NetConfig) { n.DropProb = 0.3 })
	if got >= 200 || got < 80 || uniq != got || bad != 0 || !strings.Contains(string(r.Trace), "udp LOST") {
		t.Errorf("DropProb 0.3: got=%d uniq=%d bad=%d", got, uniq, bad)
	}
	got, uniq, dups, inv, bad, r := orderRun(t, 1, func(n *NetConfig) { n.UDPReorderProb = 0.4 })
	if got != 200 || uniq != 200 || dups != 0 || inv == 0 || bad != 0 || !strings.Contains(string(r.Trace), "udp REORDER") {
		t.Errorf("UDPReorderProb 0.4: got=%d uniq=%d dups=%d inv=%d bad=%d", got, uniq, dups, inv, bad)
	}
	got, uniq, dups, inv, bad, r = orderRun(t, 1, func(n *NetConfig) { n.UDPDupProb = 0.3 })
	if uniq != 200 || got != 200+dups || dups == 0 || bad != 0 || !strings.Contains(string(r.Trace), "udp DUP") {
		t.Errorf("UDPDupProb 0.3: got=%d uniq=%d dups=%d inv=%d bad=%d", got, uniq, dups, inv, bad)
	}
	// the fault draws are seeded
	a, _, _, _, _, ra := orderRun(t, 5, func(n *NetConfig) { n.UDPReorderProb, n.UDPDupProb, n.DropProb = 0.3, 0.3, 0.1 })
	b, _, _, _, _, rb := orderRun(t, 5, func(n *NetConfig) { n.UDPReorderProb, n.UDPDupProb, n.DropProb = 0.3, 0.3, 0.1 })
	if a != b || !bytes.Equal(ra.Trace, rb.Trace) {
		t.Error("same seed with all UDP faults, different trace")
	}
}

// The socket API: boundaries and truncation, deadlines, bind errors,
// ephemeral ports, loopback, an unreachable address, Close, and TCP to an
// ip address.
func TestUDPSemantics(t *testing.T) {
	r := runUDP(t, udpCfg(1, "semantics"))
	for _, want := range []string{"| OK semantics server", "| OK semantics client"} {
		if !strings.Contains(string(r.Trace), want) {
			t.Errorf("trace lacks %q:\n%s", want, r.Trace)
		}
	}
}

// A killed node frees its UDP ports and the restarted incarnation binds
// them again; datagrams sent while it was down are dropped, not queued.
func TestUDPKillRestart(t *testing.T) {
	c := udpCfg(1, "echo")
	c.StopAt = 6 * time.Second
	c.Kills = []Kill{{Node: 0, At: 130 * time.Millisecond, RestartAt: 2 * time.Second}}
	r := runUDP(t, c)
	if n := strings.Count(string(r.Trace), "udp bind n0:9000"); n != 2 {
		t.Fatalf("server bound %d times, want 2 (before the kill and after the restart)", n)
	}
	if !strings.Contains(string(r.Trace), "(no socket)") {
		t.Error("no drop for the dead socket in the trace")
	}
}

// A snapshot taken mid-run (UDP sockets bound, datagrams in flight) restores
// into the same trace.
func TestUDPForkKeepEqualsFresh(t *testing.T) {
	c := udpCfg(4, "echo")
	c.Fast = true
	c.Net.DropProb = 0.2
	want := runUDP(t, c)
	for _, at := range []time.Duration{150 * time.Millisecond, 400 * time.Millisecond} {
		c.Branch = &Branch{At: at, Keep: true}
		sn, err := TakeSnapshot(udpGuest(t), c)
		if err != nil {
			t.Fatal(err)
		}
		got, err := sn.Fork(0, nil)
		if err != nil {
			t.Fatal(err)
		}
		traceDiff(t, fmt.Sprintf("fork at %v vs plain", at), want.Trace, got.Trace)
	}
}

// X3 x #58: UDP faults go through the op-fault plan (Config.Arm).

func udpArmCfg(seed uint64, net NetConfig, ops []FaultEvent) Config {
	c := udpCfg(seed, "echo")
	c.Arm = &Arm{On: "SERVER", Net: net, Ops: ops, OpsVersion: PlanVersion}
	return c
}

func kindCounts(fs []FaultEvent) map[string]int {
	m := map[string]int{}
	for _, f := range fs {
		m[f.Kind]++
	}
	return m
}

func sameOpFaults(a, b []FaultEvent) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Kind != b[i].Kind || a[i].Op != b[i].Op || a[i].At != b[i].At {
			return false
		}
	}
	return true
}

// Arm with DropProb 0.5 (the reviewer's case): the losses are recorded as
// udp-loss op faults, one per "udp LOST" trace line, and replaying the
// recorded plan gives the same trace. An empty plan loses nothing, and a
// plan without the last loss loses exactly one datagram fewer.
func TestUDPArmRecordsAndReplaysLoss(t *testing.T) {
	net := NetConfig{MinLat: time.Millisecond, MaxLat: 4 * time.Millisecond, DropProb: 0.5}
	a := runUDP(t, udpArmCfg(3, net, nil))
	k := kindCounts(a.OpFaults)
	if k[FUDPLoss] == 0 || len(a.OpFaults) != k[FUDPLoss] {
		t.Fatalf("OpFaults = %v, want only udp-loss entries", k)
	}
	if lost := strings.Count(string(a.Trace), "udp LOST"); lost != k[FUDPLoss] {
		t.Fatalf("%d udp LOST lines, %d udp-loss entries", lost, k[FUDPLoss])
	}

	b := runUDP(t, udpArmCfg(3, net, append([]FaultEvent{}, a.OpFaults...)))
	if !bytes.Equal(a.Trace, b.Trace) || !sameOpFaults(a.OpFaults, b.OpFaults) {
		t.Fatalf("replay of the recorded plan differs:\n%v\n%v", a.OpFaults, b.OpFaults)
	}

	e := runUDP(t, udpArmCfg(3, net, []FaultEvent{}))
	if len(e.OpFaults) != 0 || strings.Contains(string(e.Trace), "udp LOST") {
		t.Fatalf("empty plan still lost datagrams: %v", e.OpFaults)
	}

	c := runUDP(t, udpArmCfg(3, net, append([]FaultEvent{}, a.OpFaults[:len(a.OpFaults)-1]...)))
	if len(c.OpFaults) != len(a.OpFaults)-1 || strings.Count(string(c.Trace), "udp LOST") != len(a.OpFaults)-1 {
		t.Fatalf("removing the last loss: %d faults, %d LOST lines, want %d", len(c.OpFaults), strings.Count(string(c.Trace), "udp LOST"), len(a.OpFaults)-1)
	}
}

// Loss, reorder and dup at high rates: a datagram can draw several kinds at
// once (same Op, different Kind, which the plan key must keep apart); the
// recorded plan replays identically, and removing a dup or a reorder
// removes exactly it.
func TestUDPArmRecordsAndReplaysAllKinds(t *testing.T) {
	multi := false
	net := NetConfig{MinLat: time.Millisecond, MaxLat: 30 * time.Millisecond, DropProb: 0.4, UDPReorderProb: 0.5, UDPDupProb: 0.5}
	for seed := uint64(1); seed <= 3; seed++ {
		a := runUDP(t, udpArmCfg(seed, net, nil))
		k := kindCounts(a.OpFaults)
		if k[FUDPLoss] == 0 || k[FUDPReorder] == 0 || k[FUDPDup] == 0 {
			t.Fatalf("seed %d: OpFaults = %v, want all three kinds", seed, k)
		}
		for kind, line := range map[string]string{FUDPLoss: "udp LOST", FUDPReorder: "udp REORDER", FUDPDup: "udp DUP"} {
			if n := strings.Count(string(a.Trace), line); n != k[kind] {
				t.Errorf("seed %d: %d %q lines, %d %s entries", seed, n, line, k[kind], kind)
			}
		}
		seen := map[int]bool{}
		for _, f := range a.OpFaults {
			multi = multi || seen[f.Op]
			seen[f.Op] = true
		}
		b := runUDP(t, udpArmCfg(seed, net, append([]FaultEvent{}, a.OpFaults...)))
		if !bytes.Equal(a.Trace, b.Trace) || !sameOpFaults(a.OpFaults, b.OpFaults) {
			t.Fatalf("seed %d: replay differs", seed)
		}
		// Drop the last entry of each non-loss kind in turn; the removed
		// fault must not come back.
		for _, kind := range []string{FUDPDup, FUDPReorder} {
			last := -1
			for i, f := range a.OpFaults {
				if f.Kind == kind {
					last = i
				}
			}
			ops := append(append([]FaultEvent{}, a.OpFaults[:last]...), a.OpFaults[last+1:]...)
			c := runUDP(t, udpArmCfg(seed, net, ops))
			for _, f := range c.OpFaults {
				if f.Kind == kind && f.Op == a.OpFaults[last].Op {
					t.Errorf("seed %d: removed %s #%d is still injected", seed, kind, f.Op)
				}
			}
			if n := strings.Count(string(c.Trace), map[string]string{FUDPDup: "udp DUP", FUDPReorder: "udp REORDER"}[kind]); n != k[kind]-1 {
				t.Errorf("seed %d: removing the last %s leaves %d trace lines, want %d", seed, kind, n, k[kind]-1)
			}
		}
	}
	if !multi {
		t.Error("no datagram drew two kinds in any seed")
	}
}

// A window that never opens injects nothing, whatever the knobs.
func TestUDPArmUnarmedInjectsNothing(t *testing.T) {
	c := udpArmCfg(3, NetConfig{DropProb: 0.5}, nil)
	c.Arm.On = "never printed"
	r := runUDP(t, c)
	if len(r.OpFaults) != 0 || strings.Contains(string(r.Trace), "udp LOST") {
		t.Fatalf("faults before arming: %v", r.OpFaults)
	}
}
