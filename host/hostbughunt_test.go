package host

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/internal/finals"
)

// Host bug hunt (engineering-excellence host lane, step 1). Each test here
// failed on origin/main e2ff87c before its fix.

// A held segment must not be delivered while another partition still cuts
// the same path: "traffic across a cut is held until the partition heals"
// (docs/internal/record.md, docs/concepts.md). cut returned the heal time of the partitions
// open at the send time only, so a segment held by P1 was delivered at P1's
// end even though P2, which had started meanwhile, still cut the pair.
func TestCutHealChainsOverlappingPartitions(t *testing.T) {
	ms := time.Millisecond
	s := &Sim{parts: []Partition{
		{From: 300 * ms, To: 1300 * ms, Side: []int{1}},
		{From: 1000 * ms, To: 2500 * ms, Side: []int{1}},
		{From: 2500 * ms, To: 3000 * ms, Side: []int{1, 2}}, // adjacent: still cut at 2.5s
		{From: 2000 * ms, To: 9000 * ms, Side: []int{0, 1}}, // n0 and n1 on one side: does not cut 0-1
	}}
	for _, tc := range []struct {
		a, b int
		at   time.Duration
		heal time.Duration
	}{
		{0, 1, 500 * ms, 3000 * ms},  // P1, then P2 from 1s, then P3 from 2.5s
		{1, 0, 1100 * ms, 3000 * ms}, // both directions
		{0, 1, 2600 * ms, 3000 * ms},
		{0, 2, 2600 * ms, 9000 * ms}, // P3, then P4 (n0 in, n2 out)
		{0, 2, 1100 * ms, 0},         // n2 is on n0's side of P1 and P2
	} {
		heal, cut := s.cut(tc.a, tc.b, int64(tc.at))
		if tc.heal == 0 {
			if cut {
				t.Errorf("n%d->n%d at %v: cut until %v, want not cut", tc.a, tc.b, tc.at, time.Duration(heal))
			}
			continue
		}
		if !cut || heal != int64(tc.heal) {
			t.Errorf("n%d->n%d at %v: heal %v (cut %v), want %v", tc.a, tc.b, tc.at, time.Duration(heal), cut, tc.heal)
		}
		if _, still := s.cut(tc.a, tc.b, heal); still {
			t.Errorf("n%d->n%d at %v: still cut at the heal time %v", tc.a, tc.b, tc.at, time.Duration(heal))
		}
	}
}

// End to end: with node 1 cut off by two overlapping partitions, nothing is
// delivered to it before the second one heals.
func TestOverlappingPartitionsHoldUntilLastHeal(t *testing.T) {
	c := cfg(11, true, false)
	c.Net.Partitions = []Partition{
		{From: 300 * time.Millisecond, To: 1300 * time.Millisecond, Side: []int{1}},
		{From: 1000 * time.Millisecond, To: 2500 * time.Millisecond, Side: []int{1}},
	}
	r := run(t, c)
	for _, l := range strings.Split(string(r.Trace), "\n") {
		f := strings.Fields(l)
		if len(f) < 4 || f[1] != "net" || !strings.Contains(l, " deliver ") || !strings.HasSuffix(l, " to n1.0") {
			continue
		}
		at, err := time.ParseDuration(f[0] + "s")
		if err != nil {
			t.Fatal(err)
		}
		if at >= time.Second && at < 2500*time.Millisecond {
			t.Errorf("delivered to n1 inside the second partition: %s", l)
		}
	}
	if f, div := finalsFor(t, r, 3); div {
		t.Fatalf("did not converge after heal: %v", f)
	}
}

// A pause that starts during a longer one must not end it early: firePause
// set paused = now + Dur, so a short second pause cut the first one short and
// the node ran inside a pause window its plan holds.
func TestOverlappingPausesKeepTheLongest(t *testing.T) {
	n := &node{name: "n0.0", state: stBlocked}
	s := &Sim{nodes: []*node{n}}
	s.now = int64(time.Second)
	s.firePause(Pause{Node: 0, At: time.Second, Dur: 2 * time.Second})
	s.now = int64(2 * time.Second)
	s.firePause(Pause{Node: 0, At: 2 * time.Second, Dur: 500 * time.Millisecond})
	if got := time.Duration(n.paused); got != 3*time.Second {
		t.Fatalf("paused until %v, want 3s (the first pause's end)", got)
	}
	s.now = int64(2900 * time.Millisecond)
	s.firePause(Pause{Node: 0, At: 2900 * time.Millisecond, Dur: time.Second})
	if got := time.Duration(n.paused); got != 3900*time.Millisecond {
		t.Fatalf("paused until %v, want 3.9s (the later pause outlasts the first)", got)
	}
}

// End to end (TestDiskSlowFault's guest and count): a short x1 window at
// 400ms inside a x50 window [300ms, 1100ms) must leave the disk slow after
// 450ms. Before the fix the x1 window ended the slowdown, and fsyncs ran at
// full speed for the rest of the x50 window.
func TestNestedSlowDiskWindowKeepsTheOuterSlowdown(t *testing.T) {
	wasm := buildWasm(t, "../disk/probeguest")
	c := Config{
		RunSpec: RunSpec{
			Seed:   2,
			Nodes:  1,
			StopAt: 1200 * time.Millisecond,
			Net:    DefaultNet(),
			Disk:   disk.Mode{FsyncLat: 2 * time.Millisecond},
			SlowDisks: []SlowDisk{
				{Node: 0, At: 300 * time.Millisecond, Dur: 800 * time.Millisecond, Factor: 50},
				{Node: 0, At: 400 * time.Millisecond, Dur: 50 * time.Millisecond, Factor: 1},
			},
		},
	}
	r, err := Run(wasm, c)
	if err != nil {
		t.Fatal(err)
	}
	late, before := 0, 0
	for _, m := range reAck.FindAllSubmatch(r.Trace, -1) {
		sec, _ := strconv.Atoi(string(m[1]))
		ns, _ := strconv.Atoi(string(m[2]))
		at := time.Duration(sec)*time.Second + time.Duration(ns)
		switch {
		case at < 300*time.Millisecond:
			before++
		case at >= 500*time.Millisecond && at < 1100*time.Millisecond:
			late++
		}
	}
	t.Logf("acks before the x50 window %d (300ms), in its last 600ms %d", before, late)
	if late*2 >= before {
		t.Fatalf("the x50 window stopped slowing fsync after the nested x1 window ended: %d acks in [500ms,1100ms) vs %d in [0,300ms)", late, before)
	}
}

// A slow-disk window that starts during another on the same node must not
// replace it: fireSlow overwrote the node's one (until, factor) pair, so a
// short x20 window inside a long x50 one ended the x50 slowdown at its own
// end. Overlapping windows now scale by the largest factor open.
func TestOverlappingSlowDisksKeepEveryWindow(t *testing.T) {
	ms := time.Millisecond
	s := &Sim{nodes: []*node{{name: "n0.0"}, {name: "n1.0"}}, cfg: Config{
		RunSpec: RunSpec{
			SlowDisks: []SlowDisk{
				{Node: 0, At: 1000 * ms, Dur: 4000 * ms, Factor: 50},
				{Node: 0, At: 2000 * ms, Dur: 500 * ms, Factor: 20},
				{Node: 0, At: 3000 * ms, Dur: 3000 * ms, Factor: 80},
				{Node: 1, At: 1000 * ms, Dur: 9000 * ms, Factor: 7},
			},
		},
	}}
	fire := func(at time.Duration, i int) { s.now = int64(at); s.fireSlow(i) }
	want := func(at time.Duration, node, f int) {
		t.Helper()
		s.now = int64(at)
		if got := s.slowFactor(node); got != f {
			t.Errorf("n%d at %v: fsync scale %d, want %d", node, at, got, f)
		}
	}
	want(500*ms, 0, 1)
	fire(1000*ms, 0)
	fire(1000*ms, 3)
	want(1500*ms, 0, 50)
	fire(2000*ms, 1)
	want(2200*ms, 0, 50) // the larger factor of the two open windows
	want(2600*ms, 0, 50) // the x20 window ended; the x50 one is still open
	fire(3000*ms, 2)
	want(3500*ms, 0, 80)
	want(5500*ms, 0, 80)
	want(6000*ms, 0, 1)
	want(6000*ms, 1, 7)
}

// Seeded random faults with the default window [500ms, StopAt/2) and a
// StopAt of 1s or less drew from an empty range: rand.Int64N(0) panicked in
// genFaults (GeneratePlan, and Run, which calls the same draw). A plan file
// whose generator has an empty window or an all-zero mix crashed Run the
// same way, past Validate. Both are now errors.
func TestEmptyFaultWindowIsAnErrorNotAPanic(t *testing.T) {
	noPanic := func(name string, f func() error) error {
		t.Helper()
		var err error
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s panicked: %v", name, r)
				}
			}()
			err = f()
		}()
		return err
	}
	c := Config{RunSpec: RunSpec{Seed: 1, Nodes: 3, StopAt: time.Second, RandFaults: 2}}
	if err := noPanic("GeneratePlan", func() error { _, err := GeneratePlan(c); return err }); err == nil {
		t.Error("GeneratePlan: no error for an empty fault window")
	}
	if err := noPanic("Run", func() error { _, err := Run(guestWasm, c); return err }); err == nil || !strings.Contains(err.Error(), "fault window") {
		t.Errorf("Run: err %v, want a fault window error", err)
	}
	for _, g := range []PlanGen{
		{Faults: 1, Servers: 3, From: Dur(time.Second), To: Dur(time.Second), Mix: DefaultMix},
		{Faults: 1, Servers: 3, From: Dur(time.Second), To: Dur(2 * time.Second)},
		{Faults: 1, Servers: 0, From: Dur(time.Second), To: Dur(2 * time.Second), Mix: DefaultMix},
	} {
		p := &Plan{Format: PlanFormat, Version: PlanVersion, Gen: &g}
		if err := p.Validate(3); err == nil {
			t.Errorf("Validate accepted generator %+v", g)
		}
	}
	ok := &Plan{Format: PlanFormat, Version: PlanVersion, Gen: &PlanGen{Faults: 2, Servers: 3, From: Dur(time.Second), To: Dur(2 * time.Second), Mix: DefaultMix}}
	if err := ok.Validate(3); err != nil {
		t.Errorf("Validate rejected a good generator: %v", err)
	}
}

// power-loss-all with a negative restart delay passed Validate, unlike kill
// and power-loss: the restart was scheduled before the power loss (a no-op
// on a live node), so the node stayed dead although the plan restarts it.
func TestPowerLossAllNegativeRestartRejected(t *testing.T) {
	p := &Plan{Format: PlanFormat, Version: PlanVersion, Faults: []FaultEvent{
		{ID: 0, At: Dur(time.Second), Kind: FPowerLossAll, Nodes: []int{0, 1}, Durs: []Dur{Dur(time.Second), Dur(-2 * time.Second)}},
	}}
	if err := p.Validate(3); err == nil || !strings.Contains(err.Error(), "negative restart delay") {
		t.Fatalf("Validate: %v, want a negative restart delay error", err)
	}
}

// A child process's stdout is traced under its own name, "n0.0/p4", which a
// parser using "n%d.%d" once read as node 0: a child's FINAL line replaced its
// node's, and Result.Diverged reported a divergence the nodes never had.
func TestFinalsIgnoreChildProcesses(t *testing.T) {
	tr := []byte("0.100000000 n0.0  | FINAL a\n" +
		"0.200000000 n0.0/p4 | FINAL from-a-child\n" +
		"0.300000000 n1.0  | FINAL a\n")
	final, div := finals.Of(tr, 2)
	if div || final[0] != "a" {
		t.Fatalf("finals = %v, diverged %v; want node 0's own FINAL and no divergence", final, div)
	}
}

// RandKills on a one-node cluster has no follower to pick: the draw is
// 1 + IntN(Nodes-1) and IntN(0) panicked in planFaults (GeneratePlan, and
// Run, which draws the legacy random kills even under a Plan). Both are now
// errors before any side effect; two nodes still draw.
func TestRandKillsOneNodeIsAnErrorNotAPanic(t *testing.T) {
	noPanic := func(name string, f func() error) error {
		t.Helper()
		var err error
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s panicked: %v", name, r)
				}
			}()
			err = f()
		}()
		return err
	}
	c := Config{RunSpec: RunSpec{Seed: 1, Nodes: 1, StopAt: 5 * time.Second, RandKills: 1}}
	if err := noPanic("GeneratePlan", func() error { _, err := GeneratePlan(c); return err }); err == nil || !strings.Contains(err.Error(), "no follower to kill") {
		t.Errorf("GeneratePlan: err %v, want a no-follower error", err)
	}
	if err := noPanic("Run", func() error { _, err := Run(guestWasm, c); return err }); err == nil || !strings.Contains(err.Error(), "no follower to kill") {
		t.Errorf("Run: err %v, want a no-follower error", err)
	}
	// Under a plan too: Run draws the legacy random kills anyway
	// (GeneratePlan with a Plan set just clones the plan and draws nothing).
	c2 := c
	c2.Plan = &Plan{Format: PlanFormat, Version: PlanVersion, Seed: 1}
	if err := noPanic("Run", func() error { _, err := Run(guestWasm, c2); return err }); err == nil || !strings.Contains(err.Error(), "no follower to kill") {
		t.Errorf("Run with a plan: err %v, want a no-follower error", err)
	}
	// The border that must keep drawing: two nodes pick node 1.
	c3 := Config{RunSpec: RunSpec{Seed: 1, Nodes: 2, StopAt: 5 * time.Second, RandKills: 1}}
	if err := noPanic("GeneratePlan", func() error { _, err := GeneratePlan(c3); return err }); err != nil {
		t.Errorf("GeneratePlan with two nodes: %v", err)
	}
}
