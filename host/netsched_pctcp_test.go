package host

import (
	"bytes"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

// nsSim is a hand-built Sim for the latency hook alone (latencyOp): seed's
// net stream, NetConfig nc and Config.NetSched mode over a StopAt of stop.
func nsSim(t *testing.T, seed uint64, mode string, stop time.Duration, nc NetConfig) *Sim {
	t.Helper()
	c := Config{RunSpec: RunSpec{Seed: seed, Nodes: 3, StopAt: stop, Net: nc, NetSched: mode}}
	if err := c.check(); err != nil {
		t.Fatal(err)
	}
	s := &Sim{cfg: c, pcg: map[*rand.Rand]*rand.PCG{}}
	s.netRng = s.newRand(seed, netStream)
	setCoinRngs(s, seed)
	s.initNetSched()
	return s
}

// quietNet is a network with latency only: 1-10 ms, nothing slow or dropped.
func quietNet() NetConfig { return NetConfig{MinLat: time.Millisecond, MaxLat: 10 * time.Millisecond} }

// segLat sends segment what ("seg", "SYN", "FIN") from->to at now (virtual
// ns) through latencyOp and returns its latency in virtual ns.
func segLat(s *Sim, now int64, from, to int, what string) int64 {
	s.now = now
	at, _, _ := s.latencyOp(from, to, what, -1)
	return at - now
}

// changeLines are the "pctcp change" lines of trace tr.
func changeLines(tr []byte) []string {
	var out []string
	for _, l := range strings.Split(string(tr), "\n") {
		if strings.Contains(l, "pctcp change") {
			out = append(out, l)
		}
	}
	return out
}

// nsRunCfg is a kv-guest run under mode with random partitions and kills
// and a 30 s wall deadline that starts after the guest is compiled (warmCtx).
func nsRunCfg(t *testing.T, seed uint64, mode string) Config {
	t.Helper()
	c := cfg(seed, false, true)
	c.NetSched = mode
	c.Ctx = warmCtx(t, guestWasm, c, 30*time.Second)
	return c
}

// TestWarmCtxCompilesBeforeDeadline: warmCtx compiles the guest before the deadline starts: on a private
// Compiler that has compiled nothing, it compiles, and a Fast run under the
// deadline then compiles nothing more.
func TestWarmCtxCompilesBeforeDeadline(t *testing.T) {
	comp := privateCompiler(t)
	c := cfg(1, false, true)
	c.Compiler, c.Fast = comp, true
	c.Ctx = warmCtx(t, guestWasm, c, 30*time.Second)
	warm := comp.Compiles()
	if warm == 0 {
		t.Fatal("warmCtx compiled nothing: the deadline would start before the compile")
	}
	run(t, c)
	if n := comp.Compiles(); n != warm {
		t.Fatalf("the run under the deadline compiled %d more times", n-warm)
	}
}

func TestNetSchedParse(t *testing.T) {
	for _, c := range []struct {
		in   string
		mode netSchedMode
		d    uint32
		ok   bool
	}{
		{"", netSchedOff, 0, true},
		{"pctcp:1", netSchedPCTCP, 1, true},
		{"pctcp:2", netSchedPCTCP, 2, true},
		{"pctcp:8", netSchedPCTCP, 8, true},
		{"PCTCP:2", 0, 0, false},
		{"pctcp:0", 0, 0, false},
		{"pctcp:9", 0, 0, false},
		{"pctcp:02", 0, 0, false},
		{"pctcp:+2", 0, 0, false},
		{"pctcp:2:4096", 0, 0, false},
		{"pctcp:", 0, 0, false},
		{"pctcp", 0, 0, false},
		{"random", 0, 0, false},
		{" pctcp:2", 0, 0, false},
	} {
		mode, d, err := ParseNetSched(c.in)
		if (err == nil) != c.ok || mode != c.mode || d != c.d {
			t.Errorf("ParseNetSched(%q) = %v, %d, %v; want %v, %d, ok=%v", c.in, mode, d, err, c.mode, c.d, c.ok)
		}
	}
}

// TestNetSchedNeedsStopAt: Run refuses NetSched without a stop time, with a
// branch re-seed or misspelled, before any guest runs; ForkWith refuses an
// adjust that turns it on, so a fork never silently ignores it.
func TestNetSchedNeedsStopAt(t *testing.T) {
	bad := []struct {
		name string
		edit func(*Config)
		want string
	}{
		{"nostop", func(c *Config) { c.NetSched, c.StopAt = "pctcp:2", 0 }, "needs a stop time"},
		{"branch", func(c *Config) { c.NetSched, c.Branch = "pctcp:2", &Branch{At: time.Second, Seed: 3} }, "branch re-seed"},
		{"spelling", func(c *Config) { c.NetSched = "pctcp:9" }, "want pctcp:<d>"},
	}
	for _, b := range bad {
		c := cfg(1, false, false)
		b.edit(&c)
		if _, err := Run(guestWasm, c); err == nil || !strings.Contains(err.Error(), b.want) {
			t.Errorf("%s: Run error %v, want one containing %q", b.name, err, b.want)
		}
	}
	c := cfg(1, false, false)
	c.Fast, c.Branch = true, &Branch{At: time.Second, Seed: 3}
	sn, err := TakeSnapshot(guestWasm, c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sn.ForkWith(3, nil, func(c *Config) { c.NetSched = "pctcp:2" }); err == nil || !strings.Contains(err.Error(), "branch re-seed") {
		t.Errorf("ForkWith turning NetSched on: error %v, want the branch refusal", err)
	}
	if _, err := sn.ForkWith(3, nil, func(*Config) {}); err != nil {
		t.Errorf("ForkWith without NetSched: %v", err)
	}
}

// TestNetSchedOffNoState: off, initNetSched builds nothing and registers no
// stream, so s.pcg holds what nsSim registered before it: the net stream and
// the six coin streams (layout 3 creates them in every run, like planRng; a
// coin at probability 0 only never draws).
func TestNetSchedOffNoState(t *testing.T) {
	s := nsSim(t, 1, "", 10*time.Second, DefaultNet())
	if s.netSched != nil || len(s.pcg) != 1+6 {
		t.Fatalf("off: netSched %v, %d registered streams; want nil, 7 (net and the six coins)", s.netSched, len(s.pcg))
	}
	on := nsSim(t, 1, "pctcp:1", 10*time.Second, DefaultNet())
	if on.netSched == nil || len(on.pcg) != 1+6+1 {
		t.Fatalf("on: netSched %v, %d registered streams; want a scheduler and 8 (its own stream too)", on.netSched, len(on.pcg))
	}
}

// TestNetSchedChainLatencyFixed: every data segment on a chain gets the
// chain's latency whatever the send time, a second chain gets another one in
// at least 19 of 20 seeds, and the reverse direction is its own chain.
func TestNetSchedChainLatencyFixed(t *testing.T) {
	differ := 0
	for seed := uint64(1); seed <= 20; seed++ {
		s := nsSim(t, seed, "pctcp:1", 10*time.Second, quietNet())
		a := segLat(s, 0, 0, 1, "seg")
		for i, now := range []int64{3e6, 7e6, 1e9, 2e9 + 11} {
			if got := segLat(s, now, 0, 1, "seg"); got != a {
				t.Fatalf("seed %d: segment %d on n0->n1 at %d: latency %d, want the chain's %d", seed, i+1, now, got, a)
			}
		}
		if a < int64(time.Millisecond) || a >= int64(10*time.Millisecond) {
			t.Fatalf("seed %d: latency %d outside [MinLat, MaxLat)", seed, a)
		}
		if b := segLat(s, 4e9, 2, 1, "seg"); b != a {
			differ++
		}
		if got := segLat(s, 5e9, 0, 1, "seg"); got != a {
			t.Fatalf("seed %d: n0->n1 after another chain: %d, want %d", seed, got, a)
		}
		segLat(s, 6e9, 1, 0, "seg")
		if len(s.netSched.chain) != 3 {
			t.Fatalf("seed %d: %d chains after n0->n1, n2->n1, n1->n0; want 3", seed, len(s.netSched.chain))
		}
	}
	if differ < 19 {
		t.Errorf("second chain had a different latency in %d of 20 seeds, want >= 19", differ)
	}
}

// synOffsets maps each "nA->nB" pair to the latencies (syn@ minus the line
// time, virtual ns) of its dial lines in trace tr.
func synOffsets(t *testing.T, tr []byte) map[string][]int64 {
	t.Helper()
	m := map[string][]int64{}
	for _, l := range strings.Split(string(tr), "\n") {
		f := strings.Fields(l)
		if len(f) < 7 || f[2] != "dial" {
			continue
		}
		at, ok := strings.CutPrefix(f[len(f)-1], "syn@")
		if !ok {
			continue
		}
		d, err := time.ParseDuration(at)
		if err != nil {
			t.Fatalf("%q: %v", l, err)
		}
		var sec, ns int64
		if _, err := fmt.Sscanf(f[0], "%d.%d", &sec, &ns); err != nil {
			t.Fatalf("%q: %v", l, err)
		}
		to, _, _ := strings.Cut(strings.Trim(f[3], `"`), ":")
		src, _, _ := strings.Cut(f[1], ".")
		k := src + "->" + to
		m[k] = append(m[k], int64(d)-(sec*1e9+ns))
	}
	return m
}

// TestNetSchedReconnectKeepsChain: on the real dial path of the kv guest,
// with restarted nodes forcing reconnects on a quiet network, every SYN of a
// node pair has one latency under pctcp:1 (the chain outlives its
// connections and incarnations), and not under the default draw (so the
// check is not vacuous).
func TestNetSchedReconnectKeepsChain(t *testing.T) {
	multi, varied := 0, 0
	for seed := uint64(1); seed <= 5; seed++ {
		c := cfg(seed, false, false)
		c.Net = quietNet()
		c.Kills = []Kill{{Node: 1, At: 2 * time.Second, RestartAt: 3 * time.Second}, {Node: 2, At: 5 * time.Second, RestartAt: 6 * time.Second}}
		c.Ctx = warmCtx(t, guestWasm, c, 30*time.Second)
		def := run(t, c)
		c.NetSched = "pctcp:1"
		on := run(t, c)
		for k, offs := range synOffsets(t, on.Trace) {
			if len(offs) > 1 {
				multi++
			}
			for _, o := range offs {
				if o != offs[0] {
					t.Errorf("seed %d %s: SYN latencies %v under pctcp:1, want one value", seed, k, offs)
					break
				}
			}
		}
		for _, offs := range synOffsets(t, def.Trace) {
			for _, o := range offs {
				if o != offs[0] {
					varied++
					break
				}
			}
		}
	}
	if multi == 0 || varied == 0 {
		t.Fatalf("pairs dialled more than once under pctcp:1: %d; pairs with varying default SYN latency: %d; both must be > 0", multi, varied)
	}
	t.Logf("pairs dialled more than once: %d; default pairs with varying SYN latency: %d", multi, varied)
}

// TestNetSchedChangePointDemotes (d=2): the one change time fires on the
// first data segment sent at or after it, writes one trace line and demotes
// the sending chain to the slowest latency (MaxLat-1) for the rest of the
// run; another chain keeps its latency.
func TestNetSchedChangePointDemotes(t *testing.T) {
	nc := quietNet()
	slow := int64(nc.MaxLat) - 1
	for seed := uint64(1); seed <= 20; seed++ {
		s := nsSim(t, seed, "pctcp:2", time.Second, nc)
		ns := s.netSched
		if len(ns.changes) != 1 || ns.changes[0] < 0 || ns.changes[0] >= int64(time.Second) {
			t.Fatalf("seed %d: change times %v, want one in [0, 1s)", seed, ns.changes)
		}
		t1 := ns.changes[0]
		if t1 == 0 {
			continue // no send can precede it; TestNetSchedNewChainDemoted covers it
		}
		a := segLat(s, 0, 0, 1, "seg")
		b := segLat(s, t1-1, 2, 1, "seg")
		if n := len(changeLines(s.trace.Bytes())); n != 0 || ns.next != 0 {
			t.Fatalf("seed %d: change fired before t1=%d (%d lines, next %d)", seed, t1, n, ns.next)
		}
		if got := segLat(s, t1, 0, 1, "seg"); got != slow {
			t.Fatalf("seed %d: n0->n1 at t1: latency %d, want demoted %d (was %d)", seed, got, slow, a)
		}
		lines := changeLines(s.trace.Bytes())
		want := fmt.Sprintf("pctcp change j=1 seg=3 at=%v demote n0->n1", time.Duration(t1))
		if len(lines) != 1 || !strings.HasSuffix(lines[0], want) {
			t.Fatalf("seed %d: change lines %q, want one ending %q", seed, lines, want)
		}
		if got := segLat(s, t1+5e8, 0, 1, "seg"); got != slow {
			t.Fatalf("seed %d: n0->n1 after the change: %d, want %d", seed, got, slow)
		}
		if got := segLat(s, t1+6e8, 2, 1, "seg"); got != b {
			t.Fatalf("seed %d: n2->n1 after n0->n1's demotion: %d, want its own %d", seed, got, b)
		}
		if n := len(changeLines(s.trace.Bytes())); n != 1 || ns.next != 1 {
			t.Fatalf("seed %d: %d change lines, next %d after the change; want 1, 1", seed, n, ns.next)
		}
	}
}

// TestNetSchedNewChainDemoted: a change time that is due at a chain's first
// segment draws the chain's priority and demotes it in the same call.
func TestNetSchedNewChainDemoted(t *testing.T) {
	nc := quietNet()
	s := nsSim(t, 4, "pctcp:2", 1, nc) // StopAt 1 ns: the change time is 0
	if s.netSched.changes[0] != 0 {
		t.Fatalf("change times %v, want [0]", s.netSched.changes)
	}
	if got := segLat(s, 5e6, 2, 0, "seg"); got != int64(nc.MaxLat)-1 {
		t.Fatalf("first segment of a new chain at a due change: %d, want %d", got, int64(nc.MaxLat)-1)
	}
	if p, ok := s.netSched.chain[[2]int{2, 0}]; !ok || p != netSchedDemoted {
		t.Fatalf("chain n2->n0 = %v, %v; want drawn and demoted", p, ok)
	}
	if n := len(changeLines(s.trace.Bytes())); n != 1 {
		t.Fatalf("%d change lines, want 1", n)
	}
}

// TestNetSchedCollidingChanges (d=3, both change times at 0): both points
// fire on the first data segment, one trace line each (j=1, j=2); the chain
// is demoted once, the second demotion is a no-op, and nothing fires later.
func TestNetSchedCollidingChanges(t *testing.T) {
	nc := quietNet()
	s := nsSim(t, 7, "pctcp:3", 1, nc)
	if fmt.Sprint(s.netSched.changes) != "[0 0]" {
		t.Fatalf("change times %v, want [0 0]", s.netSched.changes)
	}
	if got := segLat(s, 2e6, 1, 2, "seg"); got != int64(nc.MaxLat)-1 {
		t.Fatalf("latency %d, want demoted %d", got, int64(nc.MaxLat)-1)
	}
	lines := changeLines(s.trace.Bytes())
	if len(lines) != 2 || !strings.HasSuffix(lines[0], "j=1 seg=1 at=0s demote n1->n2") || !strings.HasSuffix(lines[1], "j=2 seg=1 at=0s demote n1->n2") {
		t.Fatalf("change lines %q", lines)
	}
	if s.netSched.next != 2 {
		t.Fatalf("next = %d, want 2 (= d-1)", s.netSched.next)
	}
	other := segLat(s, 3e6, 0, 2, "seg")
	if n := len(changeLines(s.trace.Bytes())); n != 2 {
		t.Fatalf("%d change lines after all fired, want 2", n)
	}
	if other == int64(nc.MaxLat)-1 && s.netSched.chain[[2]int{0, 2}] == netSchedDemoted {
		t.Fatalf("n0->n2 demoted although every change point was spent")
	}
}

// TestNetSchedControlSegments: SYN and FIN take the chain's latency, a
// chain whose first segment is a SYN draws its priority then, and a due
// change time fires on the next data segment, not on a SYN or FIN; only
// data segments are counted.
func TestNetSchedControlSegments(t *testing.T) {
	nc := quietNet()
	s := nsSim(t, 11, "pctcp:2", 1, nc) // the change time is 0: due at once
	syn := segLat(s, 1e6, 0, 1, "SYN")
	if _, ok := s.netSched.chain[[2]int{0, 1}]; !ok {
		t.Fatal("a SYN on a new chain did not draw its priority")
	}
	fin := segLat(s, 2e6, 0, 1, "FIN")
	if fin != syn || s.netSched.seg != 0 || s.netSched.next != 0 || len(changeLines(s.trace.Bytes())) != 0 {
		t.Fatalf("SYN %d FIN %d seg %d next %d lines %d: want FIN = SYN, nothing counted or fired", syn, fin, s.netSched.seg, s.netSched.next, len(changeLines(s.trace.Bytes())))
	}
	if syn == int64(nc.MaxLat)-1 {
		t.Fatal("the SYN was demoted")
	}
	if got := segLat(s, 3e6, 0, 1, "seg"); got != int64(nc.MaxLat)-1 {
		t.Fatalf("first data segment: %d, want demoted %d", got, int64(nc.MaxLat)-1)
	}
	if lines := changeLines(s.trace.Bytes()); len(lines) != 1 || !strings.Contains(lines[0], "j=1 seg=1 ") {
		t.Fatalf("change lines %q, want one at seg=1", lines)
	}
	if got := segLat(s, 4e6, 0, 1, "FIN"); got != int64(nc.MaxLat)-1 {
		t.Fatalf("FIN after the demotion: %d, want the chain's %d", got, int64(nc.MaxLat)-1)
	}
}

// TestNetSchedDepthOne: pctcp:1 draws no change time and writes no change
// line, and its run differs from the default one.
func TestNetSchedDepthOne(t *testing.T) {
	if s := nsSim(t, 1, "pctcp:1", 10*time.Second, quietNet()); len(s.netSched.changes) != 0 {
		t.Fatalf("pctcp:1 change times %v, want none", s.netSched.changes)
	}
	differ := 0
	for seed := uint64(1); seed <= 3; seed++ {
		c := nsRunCfg(t, seed, "pctcp:1")
		on := run(t, c)
		c.NetSched = ""
		off := run(t, c)
		if n := len(changeLines(on.Trace)); n != 0 {
			t.Errorf("seed %d: %d change lines under pctcp:1", seed, n)
		}
		if on.TraceHash != off.TraceHash {
			differ++
		}
	}
	if differ != 3 {
		t.Errorf("pctcp:1 differed from the default in %d of 3 seeds, want 3", differ)
	}
}

// TestNetSchedReplayable: the same seed and mode give the same trace bytes
// (with partitions and kills on), and the change points are exercised.
func TestNetSchedReplayable(t *testing.T) {
	fired, hashes := 0, map[string]bool{}
	for seed := uint64(1); seed <= 4; seed++ {
		c := nsRunCfg(t, seed, "pctcp:3")
		a, b := run(t, c), run(t, c)
		if !bytes.Equal(a.Trace, b.Trace) {
			t.Fatalf("seed %d: pctcp:3 traces differ (%s vs %s)", seed, a.TraceHash, b.TraceHash)
		}
		if n := len(changeLines(a.Trace)); n > 2 {
			t.Fatalf("seed %d: %d change lines, want at most d-1 = 2", seed, n)
		} else if n > 0 {
			fired++
		}
		hashes[a.TraceHash] = true
	}
	if fired == 0 || len(hashes) != 4 {
		t.Fatalf("seeds with a change line: %d, distinct traces: %d of 4", fired, len(hashes))
	}
}

// TestNetSchedFaultDrawsUnchanged: latencyOp makes the same net-stream
// draws with NetSched on as off, so the slow, drop, loss and reset draws and
// everything later on that stream are the same in both arms; only the
// latency differs.
func TestNetSchedFaultDrawsUnchanged(t *testing.T) {
	nc := DefaultNet()
	nc.SlowProb, nc.DropProb = 0.3, 0.3
	for seed := uint64(1); seed <= 20; seed++ {
		off := nsSim(t, seed, "", 10*time.Second, nc)
		on := nsSim(t, seed, "pctcp:2", 10*time.Second, nc)
		lat := 0
		for i := range 200 {
			now, from, to := int64(i)*7e6, i%3, (i+1)%3
			what := []string{"seg", "SYN", "FIN", "seg"}[i%4]
			a, b := segLat(off, now, from, to, what), segLat(on, now, from, to, what)
			if (a >= int64(nc.RTO)) != (b >= int64(nc.RTO)) {
				t.Fatalf("seed %d send %d: drop outcome differs (off %d, on %d)", seed, i, a, b)
			}
			if a != b {
				lat++
			}
		}
		if x, y := off.netRng.Uint64(), on.netRng.Uint64(); x != y {
			t.Fatalf("seed %d: the net stream moved apart (%x vs %x)", seed, x, y)
		}
		if lat == 0 {
			t.Fatalf("seed %d: no latency differs between the arms", seed)
		}
		offT := off.trace.String()
		var onT []string
		for _, l := range strings.Split(on.trace.String(), "\n") {
			if !strings.Contains(l, "pctcp change") {
				onT = append(onT, l)
			}
		}
		if offT != strings.Join(onT, "\n") {
			t.Fatalf("seed %d: the drop lines differ between the arms", seed)
		}
	}
}

// wilson is the Wilson 95% interval of h hits in n.
func wilson(h, n int) (lo, hi float64) {
	const z = 1.96
	p, nf := float64(h)/float64(n), float64(n)
	c := (p + z*z/(2*nf)) / (1 + z*z/nf)
	w := z * math.Sqrt(p*(1-p)/nf+z*z/(4*nf*nf)) / (1 + z*z/nf)
	return c - w, c + w
}

// TestNetSchedPairOrder: two chains A (n0->n1) and B (n2->n1), a segment on
// A at t and on B at t+g, W = MaxLat-MinLat = 9 ms. Over 2,000 seeds,
// P[B arrives first] matches (1-g/W)^2/2 under both pctcp:1 and the default
// draw (the marginal is unchanged), and under pctcp:1 all 10 such pairs of
// one seed agree (consistency), while under the default they agree in about
// 2^-9 of seeds (SPEC-netsched.md, invariant 3).
func TestNetSchedPairOrder(t *testing.T) {
	const seeds, pairs = 2000, 10
	w := float64(9 * time.Millisecond)
	for _, gms := range []int64{0, 3, 6, 12} {
		g := gms * int64(time.Millisecond)
		want := 0.0
		if float64(g) < w {
			want = (1 - float64(g)/w) * (1 - float64(g)/w) / 2
		}
		for _, mode := range []string{"pctcp:1", ""} {
			first, agree := 0, 0
			for seed := uint64(1); seed <= seeds; seed++ {
				s := nsSim(t, seed, mode, 10*time.Second, quietNet())
				bFirst := 0
				for i := range pairs {
					tA := int64(i) * int64(50*time.Millisecond)
					arrA := tA + segLat(s, tA, 0, 1, "seg")
					arrB := tA + g + segLat(s, tA+g, 2, 1, "seg")
					if arrB < arrA {
						bFirst++
						if i == 0 {
							first++
						}
					}
				}
				if bFirst == 0 || bFirst == pairs {
					agree++
				}
			}
			lo, hi := wilson(first, seeds)
			if bad := want < lo || want > hi; want > 0 && bad || want == 0 && first != 0 {
				t.Errorf("g=%dms mode %q: P[B first] = %d/%d, Wilson [%.3f, %.3f], want %.3f", gms, mode, first, seeds, lo, hi, want)
			}
			switch {
			case mode != "" && agree != seeds:
				t.Errorf("g=%dms pctcp:1: the %d pairs agreed in %d of %d seeds, want all", gms, pairs, agree, seeds)
			case mode == "" && gms == 0 && agree > seeds/20:
				t.Errorf("g=0 default: the pairs agreed in %d of %d seeds, want about 2^-9", agree, seeds)
			}
			t.Logf("g=%dms mode %q: B first %d/%d (want %.3f), all %d pairs agree in %d seeds", gms, mode, first, seeds, want, pairs, agree)
		}
	}
}

// TestNetSchedFaultPaths: pctcp runs through the partition (held at send
// and in flight, PartitionDrops resends), power-loss and RST paths finish,
// replay byte for byte and write at most d-1 change lines.
func TestNetSchedFaultPaths(t *testing.T) {
	nr := netrealismWasm(t)
	for _, c := range []struct {
		name string
		wasm []byte
		cfg  Config
	}{
		{"kv-partdrops", guestWasm, func() Config {
			c := cfg(3, false, true)
			c.Net.PartitionDrops = true
			return c
		}()},
		{"power", nr, nrCfg(2, "kill", DefaultNet(), Kill{Node: 0, At: time.Second, PowerLoss: true, RestartAt: 1500 * time.Millisecond})},
		{"unread", nr, nrCfg(2, "unread", DefaultNet(), Kill{Node: 0, At: time.Second})},
		{"closeunread", nr, nrCfg(2, "closeunread", DefaultNet())},
	} {
		cf := c.cfg
		cf.NetSched = "pctcp:2"
		// warmCtx compiles the guest before a's deadline starts: the cold
		// -race compile is ~30 s (measured on pg) and would spend the
		// deadline (R25). b gets its own deadline, not what a left of one.
		cf.Ctx = warmCtx(t, c.wasm, cf, 30*time.Second)
		a, err := Run(c.wasm, cf)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		cf.Ctx = wallCtx(t, 30*time.Second)
		b, err := Run(c.wasm, cf)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !bytes.Equal(a.Trace, b.Trace) || len(changeLines(a.Trace)) > 1 {
			t.Fatalf("%s: replay equal %v, change lines %d", c.name, bytes.Equal(a.Trace, b.Trace), len(changeLines(a.Trace)))
		}
	}
}
