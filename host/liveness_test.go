package host

import (
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/disk"
)

// liveSim is a Sim with nodes nodes (the first servers are servers) and no
// guests, for driving fireLiveness directly: core is the pinned core, at the
// phase time, StopAt 10s. Every disk has non-zero error rates.
func liveSim(nodes, servers int, core []int, at time.Duration) *Sim {
	s := &Sim{cfg: Config{
		RunSpec: RunSpec{
			Seed:     1,
			Nodes:    nodes,
			Servers:  servers,
			StopAt:   10 * time.Second,
			Liveness: &LivenessSpec{At: Dur(at), Bound: Dur(2 * time.Second), Core: core},
		},
	}}
	s.cfg.Net.DropProb, s.cfg.Net.ResetProb, s.cfg.Net.LossProb = 0.1, 0.1, 0.1
	for i := 0; i < nodes; i++ {
		s.nodes = append(s.nodes, &node{id: i, name: fmt.Sprintf("n%d.0", i), state: stBlocked})
		s.disks = append(s.disks, disk.New(disk.Mode{EIOProb: 0.1, ENOSPCProb: 0.1, LostFsyncProb: 0.1}, rand.New(rand.NewPCG(1, 99))))
	}
	return s
}

// liveFire starts s's phase at its time, as the evLiveness event would.
func liveFire(t *testing.T, s *Sim) {
	t.Helper()
	s.scheduleLiveness()
	s.now = int64(s.cfg.Liveness.At)
	s.fireLiveness()
}

// pending lists the queued events of kind k as "node@time".
func pending(s *Sim, k evKind) []string {
	var out []string
	for _, e := range s.evq {
		if e.kind == k {
			out = append(out, fmt.Sprintf("%d@%v", e.idx, time.Duration(e.at)))
		}
	}
	slices.Sort(out)
	return out
}

// The invariant the phase claims for the network: from At to StopAt no
// partition separates two core members (the client included), while a
// non-core server left on a partition stays cut off to StopAt. Covers open,
// mixed, all-core, future and one-way partitions.
func TestLivenessHealsCorePartitions(t *testing.T) {
	s := liveSim(4, 3, []int{0, 1}, 5*time.Second)
	s.parts = []Partition{
		{From: 3 * time.Second, To: 9 * time.Second, Side: []int{0}},                  // 0: core alone: healed
		{From: 3 * time.Second, To: 6 * time.Second, Side: []int{2}},                  // 1: non-core: held
		{From: 4 * time.Second, To: 8 * time.Second, Side: []int{0, 2}},               // 2: mixed: healed, n2 held
		{From: 7 * time.Second, To: 8 * time.Second, Side: []int{1}},                  // 3: future core: dropped
		{From: 4 * time.Second, To: 9 * time.Second, Side: []int{1}, OneWay: true},    // 4: one-way from core: healed
		{From: 1 * time.Second, To: 2 * time.Second, Side: []int{0}},                  // 5: over before At: untouched
		{From: 6 * time.Second, To: 7 * time.Second, Side: []int{2}, OneWay: true},    // 6: future non-core: held
		{From: 4 * time.Second, To: 6 * time.Second, Side: []int{0, 1}, OneWay: true}, // 7: all core, one-way: healed
	}
	liveFire(t, s)
	core := []int{0, 1, 3}
	for at := s.now; at < int64(s.cfg.StopAt); at += int64(50 * time.Millisecond) {
		for _, a := range core {
			for _, b := range core {
				if heal, cut := s.cut(a, b, at); cut {
					t.Fatalf("at %v n%d->n%d is cut until %v: the core is not healed", time.Duration(at), a, b, time.Duration(heal))
				}
			}
		}
	}
	for _, at := range []time.Duration{5 * time.Second, 9900 * time.Millisecond} {
		if _, cut := s.cut(2, 0, int64(at)); !cut {
			t.Errorf("at %v n2->n0 is not cut: the non-core partition did not become permanent", at)
		}
	}
	if p := s.parts[5]; p.To != 2*time.Second || !slices.Equal(p.Side, []int{0}) {
		t.Errorf("a partition over before At was edited: %+v", p)
	}
	tr := string(s.trace.Bytes())
	for _, want := range []string{
		"LIVENESS core=n0,n1 client=n3 at 5s bound 2s",
		"LIVENESS heal partition id=0 [0]",
		"LIVENESS hold partition id=1 [2] until 10s",
		"LIVENESS heal partition id=2 [0 2], hold [2] until 10s",
		"LIVENESS drop partition id=3 [1]",
		"LIVENESS heal partition id=4 [1]",
		"LIVENESS hold partition id=6 [2] until 10s",
		"LIVENESS heal partition id=7 [0 1]",
	} {
		if !strings.Contains(tr, want) {
			t.Errorf("trace lacks %q:\n%s", want, tr)
		}
	}
}

// A leader isolation resolved after the phase started is a partition
// starting then: the core leader's is dropped, a non-core leader's held.
func TestLivenessLeaderIsolation(t *testing.T) {
	for _, tc := range []struct {
		leader int
		want   string
	}{{0, "LIVENESS heal partition id=0 [0]"}, {2, "LIVENESS hold partition id=0 [2] until 10s"}} {
		s := liveSim(4, 3, []int{0, 1}, 5*time.Second)
		s.parts = []Partition{{From: 6 * time.Second, To: 7 * time.Second, Leader: true}}
		liveFire(t, s)
		s.now, s.leader = int64(6*time.Second), tc.leader
		s.fireIsolate(&s.parts[0])
		if !strings.Contains(s.trace.String(), tc.want) {
			t.Errorf("leader n%d: trace lacks %q:\n%s", tc.leader, tc.want, s.trace.String())
		}
		_, cut := s.cut(tc.leader, 3, int64(6500*time.Millisecond))
		if cut != (tc.leader == 2) {
			t.Errorf("leader n%d: cut from the client at 6.5s = %v", tc.leader, cut)
		}
	}
}

// Non-core faults become permanent and later core faults are dropped: a
// non-core restart is cancelled (pending or after a later kill), a later
// core kill, pause, clock step, slow disk and disk fault never fire, the
// non-core pause, slow disk and disk-full window run to StopAt; the core's
// open pause, slow disk and disk-full window end now; the core disks' and the
// network's error rates go to 0. The caller's Config slices are not edited.
func TestLivenessPermanentNonCore(t *testing.T) {
	s := liveSim(4, 3, []int{0, 1}, 5*time.Second)
	pauses := []Pause{{Node: 2, At: 6 * time.Second, Dur: time.Second}, {Node: 0, At: 6 * time.Second, Dur: time.Second}}
	s.cfg.Pauses = pauses
	s.cfg.ClockSteps = []ClockStep{{Node: 1, At: 6 * time.Second, Mono: time.Second}, {Node: 2, At: 6 * time.Second, Mono: time.Second}}
	s.cfg.SlowDisks = []SlowDisk{{Node: 0, At: 4 * time.Second, Dur: 3 * time.Second, Factor: 10}, {Node: 2, At: 4 * time.Second, Dur: 3 * time.Second, Factor: 10},
		{Node: 1, At: 7 * time.Second, Dur: time.Second, Factor: 10}, {Node: 2, At: 7 * time.Second, Dur: time.Second, Factor: 10}}
	s.cfg.DiskFaults = []DiskFault{{Node: 0, Kind: FDiskFull, At: 4 * time.Second, Dur: 3 * time.Second}, {Node: 2, Kind: FDiskFull, At: 4 * time.Second, Dur: 3 * time.Second},
		{Node: 1, Kind: FDiskFull, At: 7 * time.Second, Dur: time.Second}}
	s.nodes[2].state = stDead
	push := func(at time.Duration, e *event) { s.push(int64(at), e) }
	push(6*time.Second, &event{kind: evRestart, idx: 2}) // pending restart of the dead non-core node
	push(7*time.Second, &event{kind: evKill, idx: 2})    // a later non-core kill ...
	push(8*time.Second, &event{kind: evRestart, idx: 2}) // ... and its restart
	push(7*time.Second, &event{kind: evKill, idx: 1})    // a later core kill ...
	push(8*time.Second, &event{kind: evRestart, idx: 1}) // ... and its restart (a no-op: n1 is alive)
	for i, p := range s.cfg.Pauses {
		push(p.At, &event{kind: evPause, idx: i})
	}
	for i, c := range s.cfg.ClockSteps {
		push(c.At, &event{kind: evClock, idx: i})
	}
	for i, sd := range s.cfg.SlowDisks {
		if sd.At >= 5*time.Second {
			push(sd.At, &event{kind: evSlow, idx: i})
		}
	}
	for i, f := range s.cfg.DiskFaults {
		if f.At >= 5*time.Second {
			push(f.At, &event{kind: evDisk, idx: i})
		}
		push(f.At+f.Dur, &event{kind: evDiskEnd, idx: i})
	}
	s.now = int64(4 * time.Second)
	s.fireSlow(0)
	s.fireSlow(1)
	s.fireDisk(0, true)
	s.fireDisk(1, true)
	s.nodes[0].paused = int64(5500 * time.Millisecond)
	s.nodes[2].paused = int64(5500 * time.Millisecond)

	liveFire(t, s)

	check := func(what string, got, want any) {
		t.Helper()
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s = %v, want %v", what, got, want)
		}
	}
	check("pending kills", pending(s, evKill), []string{"2@7s"})
	check("pending restarts", pending(s, evRestart), []string{"1@8s"})
	check("pending pauses", pending(s, evPause), []string{"0@6s"}) // Pauses[0] is n2's
	check("n2's later pause", s.cfg.Pauses[0].Dur, 4*time.Second)
	check("caller's pause", pauses[0].Dur, time.Second)
	check("pending clock steps", pending(s, evClock), []string{"1@6s"}) // ClockSteps[1] is n2's
	check("pending slow disks", pending(s, evSlow), []string{"3@7s"})
	check("n2's later slow disk", s.cfg.SlowDisks[3].Dur, 3*time.Second)
	check("pending disk faults", pending(s, evDisk), []string{})
	check("pending disk-fault ends", pending(s, evDiskEnd), []string{"0@7s", "2@8s"}) // n2's end is gone
	check("n0 paused until", time.Duration(s.nodes[0].paused), 5*time.Second)
	check("n2 paused until", time.Duration(s.nodes[2].paused), 10*time.Second)
	check("slow ends", s.dfw.slowEnd, []int64{int64(5 * time.Second), int64(10 * time.Second)})
	check("n0 disk full", s.disks[0].Full(), false)
	check("n2 disk full", s.disks[2].Full(), true)
	for id, d := range s.disks {
		m := d.Mode()
		zero := id != 2
		if (m.EIOProb == 0 && m.ENOSPCProb == 0 && m.LostFsyncProb == 0) != zero {
			t.Errorf("disk %d rates %v/%v/%v, want zero=%v", id, m.EIOProb, m.ENOSPCProb, m.LostFsyncProb, zero)
		}
	}
	if n := s.cfg.Net; n.DropProb != 0 || n.ResetProb != 0 || n.LossProb != 0 {
		t.Errorf("net loss rates %v/%v/%v, want 0", n.DropProb, n.ResetProb, n.LossProb)
	}
	tr := s.trace.String()
	for _, want := range []string{"LIVENESS cancel restart n2 at 6s", "LIVENESS cancel restart n2 at 8s", "LIVENESS drop kill n1 at 7s",
		"LIVENESS drop pause n0 at 6s", "LIVENESS drop clock-step n1 at 6s", "LIVENESS drop slow-disk n1 at 7s", "LIVENESS drop disk-full n1 at 7s",
		"LIVENESS hold disk-full n2 at 7s", "LIVENESS unpause n0", "LIVENESS hold pause n2 until 10s", "LIVENESS end disk-full 0 n0"} {
		if !strings.Contains(tr, want) {
			t.Errorf("trace lacks %q:\n%s", want, tr)
		}
	}
}

// A dead core node restarts at At; a dead non-core node does not.
func TestLivenessRestartsDeadCore(t *testing.T) {
	s := liveSim(4, 3, []int{0, 1}, 5*time.Second)
	s.nodes[0].state, s.nodes[2].state = stDead, stDead
	liveFire(t, s)
	if got := pending(s, evRestart); !slices.Equal(got, []string{"0@5s"}) {
		t.Fatalf("restarts %v, want [0@5s]", got)
	}
}

// The core is a sorted quorum of distinct servers drawn from the seed alone;
// every quorum occurs; a pinned core (Config or Plan) is used as is, and the
// plan's phase wins. The client and every other non-server node are core.
func TestLivenessCoreIncludesClient(t *testing.T) {
	for _, srv := range []int{3, 5} {
		seen := map[string]bool{}
		for seed := uint64(1); seed <= 400; seed++ {
			c := Config{RunSpec: RunSpec{Seed: seed, Nodes: srv + 1, Servers: srv, Liveness: &LivenessSpec{At: Dur(time.Second), Bound: Dur(time.Second)}}}
			l := ResolveLiveness(c)
			if len(l.Core) != srv/2+1 || !slices.IsSorted(l.Core) || l.Core[0] < 0 || l.Core[len(l.Core)-1] >= srv || len(slices.Compact(slices.Clone(l.Core))) != len(l.Core) {
				t.Fatalf("servers %d seed %d: core %v", srv, seed, l.Core)
			}
			if again := ResolveLiveness(c); !slices.Equal(again.Core, l.Core) {
				t.Fatalf("seed %d: core %v then %v", seed, l.Core, again.Core)
			}
			seen[fmt.Sprint(l.Core)] = true
		}
		if want := map[int]int{3: 3, 5: 10}[srv]; len(seen) != want {
			t.Errorf("servers %d: %d distinct cores over 400 seeds, want all %d", srv, len(seen), want)
		}
	}
	pin := &LivenessSpec{At: Dur(time.Second), Bound: Dur(time.Second), Core: []int{1, 2}}
	c := Config{RunSpec: RunSpec{Seed: 1, Nodes: 4, Servers: 3, Liveness: pin}}
	if l := ResolveLiveness(c); !slices.Equal(l.Core, []int{1, 2}) {
		t.Errorf("pinned core: got %v", l.Core)
	}
	c.Liveness = &LivenessSpec{At: Dur(time.Second), Bound: Dur(time.Second), Core: []int{0, 1}}
	c.Plan = &Plan{Liveness: pin}
	if l := ResolveLiveness(c); !slices.Equal(l.Core, []int{1, 2}) {
		t.Errorf("plan core: got %v, want the plan's [1 2]", l.Core)
	}
	s := liveSim(5, 3, []int{0, 2}, time.Second)
	s.scheduleLiveness()
	if got := s.live.core; !slices.Equal(got, []bool{true, false, true, true, true}) {
		t.Errorf("core per node %v: want servers 0, 2 and the non-servers 3, 4", got)
	}
}

// checkLiveness fails closed on every malformed phase.
func TestCheckLiveness(t *testing.T) {
	ok := func() Config {
		return Config{RunSpec: RunSpec{Nodes: 4, Servers: 3, StopAt: 20 * time.Second, Liveness: &LivenessSpec{At: Dur(14 * time.Second), Bound: Dur(6 * time.Second)}}}
	}
	for _, tc := range []struct {
		name string
		edit func(c *Config)
		want string // "" = valid
	}{
		{"default", func(c *Config) {}, ""},
		{"off", func(c *Config) { c.Liveness = nil }, ""},
		{"pinned", func(c *Config) { c.Liveness.Core = []int{0, 2} }, ""},
		{"all servers", func(c *Config) { c.Liveness.Core = []int{0, 1, 2} }, ""},
		{"branch", func(c *Config) { c.Branch = &Branch{} }, "branch"},
		{"arm", func(c *Config) { c.Arm = &Arm{} }, "Arm"},
		{"at 0", func(c *Config) { c.Liveness.At = 0 }, "> 0"},
		{"bound <0", func(c *Config) { c.Liveness.Bound = -1 }, "> 0"},
		{"past stop", func(c *Config) { c.Liveness.Bound = Dur(7 * time.Second) }, "after the stop time"},
		{"minority", func(c *Config) { c.Liveness.Core = []int{1} }, "want 2 to 3"},
		{"empty", func(c *Config) { c.Liveness.Core = []int{} }, "want 2 to 3"},
		{"too many", func(c *Config) { c.Liveness.Core = []int{0, 1, 2, 3} }, "want 2 to 3"},
		{"dup", func(c *Config) { c.Liveness.Core = []int{1, 1} }, "distinct"},
		{"client", func(c *Config) { c.Liveness.Core = []int{0, 3} }, "distinct"},
		{"negative", func(c *Config) { c.Liveness.Core = []int{-1, 0} }, "distinct"},
		{"plan bad", func(c *Config) { c.Plan = &Plan{Liveness: &LivenessSpec{At: Dur(time.Second)}} }, "> 0"},
	} {
		c := ok()
		tc.edit(&c)
		err := c.checkLiveness()
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: err %v, want one containing %q", tc.name, err, tc.want)
		}
	}
}

// liveCfg is the host test guest's config with a phase at 5s (bound 2s).
func liveCfg(seed uint64, faults bool, core []int) Config {
	c := cfg(seed, true, faults)
	c.Liveness = &LivenessSpec{At: Dur(5 * time.Second), Bound: Dur(2 * time.Second), Core: core}
	return c
}

// Until At a run with the phase is the run without it, byte for byte: the
// phase draws nothing from any Sim stream (its core comes from its own PCG)
// and writes nothing before At. Off, there is no LIVENESS line. The same seed
// gives the same trace twice.
func TestLivenessHashStable(t *testing.T) {
	off := run(t, cfg(42, true, true))
	on := run(t, liveCfg(42, true, nil))
	again := run(t, liveCfg(42, true, nil))
	if on.TraceHash != again.TraceHash {
		t.Fatalf("same seed, two traces: %s vs %s", on.TraceHash, again.TraceHash)
	}
	if bytes.Contains(off.Trace, []byte("LIVENESS")) {
		t.Fatal("a run without the phase has a LIVENESS line")
	}
	i := bytes.Index(on.Trace, []byte("5.000000000 sim   LIVENESS core="))
	if i < 0 {
		t.Fatalf("no LIVENESS line at 5s:\n%s", on.Trace[:min(len(on.Trace), 2000)])
	}
	if !bytes.Equal(on.Trace[:i], off.Trace[:i]) {
		t.Fatal("the trace before At differs from the run without the phase")
	}
	if on.TraceHash == off.TraceHash {
		t.Fatal("the phase changed nothing after At")
	}
}

// GeneratePlan pins the drawn core in Plan.Liveness, and running the plan
// reproduces the seed's trace; a plan with another core gives another trace
// (the run uses the plan's core, not a fresh draw).
func TestLivenessReplayFromPlan(t *testing.T) {
	c := liveCfg(7, false, nil)
	c.RandFaults, c.FaultFrom, c.FaultTo = 4, time.Second, 4*time.Second
	p, err := GeneratePlan(c)
	if err != nil {
		t.Fatal(err)
	}
	if p.Liveness == nil || len(p.Liveness.Core) != 2 {
		t.Fatalf("plan liveness %+v: want the drawn core pinned", p.Liveness)
	}
	q, _, err := ParsePlan(p.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	want := run(t, c)
	pc := c
	pc.Plan, pc.Liveness = q, nil // the plan alone carries the phase
	if got := run(t, pc); got.TraceHash != want.TraceHash {
		t.Fatalf("plan run %s, seed run %s", got.TraceHash, want.TraceHash)
	}
	other := q.Clone()
	for i := 0; i < 3; i++ {
		if c := []int{i, (i + 1) % 3}; !slices.Equal(slices.Sorted(slices.Values(c)), q.Liveness.Core) {
			other.Liveness.Core = slices.Sorted(slices.Values(c))
			break
		}
	}
	pc.Plan = other
	if got := run(t, pc); got.TraceHash == want.TraceHash {
		t.Fatalf("core %v and %v gave the same trace", other.Liveness.Core, q.Liveness.Core)
	}
}

var reHeldCore = regexp.MustCompile(`(?m)^([0-9]+\.[0-9]+) net +held \S+ n[01]->n[01] by partition`)

// heldCoreAfter counts the n0<->n1 segments held by a partition that were
// sent at or after virtual time at.
func heldCoreAfter(tr []byte, at time.Duration) int {
	n := 0
	for _, m := range reHeldCore.FindAllSubmatch(tr, -1) {
		var sec float64
		fmt.Sscan(string(m[1]), &sec)
		if time.Duration(sec*1e9) >= at {
			n++
		}
	}
	return n
}

// On the test guest: n0 is cut off 300ms..3s; with the phase at 800ms and
// core {n0, n1} the partition is healed, so no n0<->n1 segment sent after
// 800ms is held (without the phase some are).
func TestLivenessHealsCorePartition(t *testing.T) {
	c := cfg(11, true, false)
	c.Net.Partitions = []Partition{{From: 300 * time.Millisecond, To: 3 * time.Second, Side: []int{0}}}
	at := 800 * time.Millisecond
	off := run(t, c)
	if heldCoreAfter(off.Trace, at) == 0 {
		t.Fatal("control: no n0<->n1 segment held after 800ms without the phase; the test proves nothing")
	}
	c.Liveness = &LivenessSpec{At: Dur(at), Bound: Dur(2 * time.Second), Core: []int{0, 1}}
	on := run(t, c)
	if !bytes.Contains(on.Trace, []byte("LIVENESS heal partition id=0 [0]")) {
		t.Fatal("no heal line")
	}
	if n := heldCoreAfter(on.Trace, at); n > 0 {
		t.Fatalf("%d n0<->n1 segments held after the heal", n)
	}
}

// On the test guest: n2 killed at 600ms with a restart at 1.5s; with the
// phase at 1s and n2 outside the core it stays dead (without the phase it
// restarts).
func TestLivenessKilledNonCoreStaysDead(t *testing.T) {
	c := cfg(7, true, false)
	c.Kills = []Kill{{Node: 2, At: 600 * time.Millisecond, RestartAt: 1500 * time.Millisecond}}
	if off := run(t, c); !bytes.Contains(off.Trace, []byte("n2.1  spawn")) {
		t.Fatal("control: n2 did not restart without the phase")
	}
	c.Liveness = &LivenessSpec{At: Dur(time.Second), Bound: Dur(2 * time.Second), Core: []int{0, 1}}
	on := run(t, c)
	if bytes.Contains(on.Trace, []byte("n2.1  spawn")) {
		t.Fatal("non-core n2 restarted after the phase")
	}
	if !bytes.Contains(on.Trace, []byte("LIVENESS cancel restart n2 at 1.5s")) {
		t.Fatal("no cancel line")
	}
}

// ---- the clear line (liveClear) ----

// connPair builds a connected endpoint pair n<from> -> n<to> (both ends with
// an fd), for driving send, sendFIN and heldAtArrival on a hand-built Sim.
func connPair(s *Sim, from, to int) *endpoint {
	s.connID++
	c := &endpoint{owner: s.nodes[from], conn: s.connID}
	srv := &endpoint{owner: s.nodes[to], conn: s.connID}
	c.peer, srv.peer = srv, c
	for _, n := range []*node{s.nodes[from], s.nodes[to]} {
		if n.fds == nil {
			n.fds = map[int32]*fdEntry{}
			n.flags = map[int32]uint16{}
		}
	}
	s.nodes[from].alloc(&fdEntry{ep: c})
	s.nodes[to].alloc(&fdEntry{ep: srv})
	return c
}

// theDeliver returns s's first queued delivery event, the one send pushed.
func theDeliver(t *testing.T, s *Sim) *event {
	t.Helper()
	for _, e := range s.evq {
		if e.kind == evDeliver {
			return e
		}
	}
	t.Fatal("no delivery event queued")
	return nil
}

// A core segment sent into a cut is held to the old heal (To+lat) at send
// time; liveClear traces that arrival as the clear time, and the sim's
// schedule is unchanged: the delivery still lands exactly there.
func TestLivenessClearHold(t *testing.T) {
	s := liveSim(4, 3, []int{0, 1}, 5*time.Second)
	s.parts = []Partition{{From: 2 * time.Second, To: 8 * time.Second, Side: []int{0}}}
	s.cfg.Net = NetConfig{MinLat: 2 * time.Millisecond, MaxLat: 2 * time.Millisecond}
	c := connPair(s, 1, 0)
	s.now = int64(4 * time.Second)
	s.send(c, []byte("x"))
	want := int64(8*time.Second) + int64(2*time.Millisecond)
	if c.cutTo != want {
		t.Fatalf("cutTo = %v, want the send-time hold %v", time.Duration(c.cutTo), time.Duration(want))
	}
	e := theDeliver(t, s)
	if e.at != want {
		t.Fatalf("delivery at %v, want %v: the sim's schedule must not change", time.Duration(e.at), time.Duration(want))
	}
	liveFire(t, s)
	tr := s.trace.String()
	if !strings.Contains(tr, "LIVENESS heal partition id=0 [0]") {
		t.Fatalf("the core cut was not healed:\n%s", tr)
	}
	if want := fmt.Sprintf(LivenessClearLine, time.Duration(want)); !strings.Contains(tr, want) {
		t.Fatalf("trace lacks %q:\n%s", want, tr)
	}
}

// The boundary of TestLivenessClearHold: a core floor at exactly At. Both of
// liveClear's comparisons are strict (ep.cutTo > clear, then clear > At), so
// an equal floor neither raises clear nor traces the line — it falls on the
// no-line side, like a run with no pending floor at all. The floor is real
// (cutTo == At, asserted), so this pins the >= corner of the last comparison,
// not merely the floor-less shape TestLivenessClearAbsent covers.
func TestLivenessClearFloorEqualsAt(t *testing.T) {
	s := liveSim(4, 3, []int{0, 1}, 5*time.Second)
	s.parts = []Partition{{From: 2 * time.Second, To: 4998 * time.Millisecond, Side: []int{0}}}
	s.cfg.Net = NetConfig{MinLat: 2 * time.Millisecond, MaxLat: 2 * time.Millisecond}
	c := connPair(s, 1, 0)
	s.now = int64(4 * time.Second)
	s.send(c, []byte("x")) // held at send to To+lat = 5s, exactly At
	if c.cutTo != int64(5*time.Second) {
		t.Fatalf("cutTo = %v, want exactly At (5s)", time.Duration(c.cutTo))
	}
	liveFire(t, s)
	if strings.Contains(s.trace.String(), "LIVENESS clear") {
		t.Fatalf("a floor equal to At traced a clear line:\n%s", s.trace.String())
	}
}

// A segment caught in flight when the cut extends is re-queued by
// heldAtArrival to the new heal (heldTo rises); the clear time is that
// re-queue, not the phase's heal.
func TestLivenessClearInFlight(t *testing.T) {
	s := liveSim(4, 3, []int{0, 1}, 3100*time.Millisecond)
	s.parts = []Partition{{From: 1 * time.Second, To: 3 * time.Second, Side: []int{0}}}
	s.cfg.Net = NetConfig{MinLat: 2 * time.Millisecond, MaxLat: 2 * time.Millisecond}
	c := connPair(s, 1, 0)
	s.now = int64(2 * time.Second)
	s.send(c, []byte("x")) // held at send to 3.002s
	s.parts[0].To = 3400 * time.Millisecond
	e := theDeliver(t, s)
	s.now = e.at // 3.002s: the cut is still open until 3.4s
	if !s.heldAtArrival(e) {
		t.Fatal("the segment was not re-held by the extended cut")
	}
	want := int64(3402 * time.Millisecond)
	if c.cutTo != want {
		t.Fatalf("cutTo = %v, want the in-flight re-hold %v", time.Duration(c.cutTo), time.Duration(want))
	}
	liveFire(t, s)
	if want := fmt.Sprintf(LivenessClearLine, time.Duration(want)); !strings.Contains(s.trace.String(), want) {
		t.Fatalf("trace lacks %q:\n%s", want, s.trace.String())
	}
}

// -partdrop: the clear time is the resend chain's next due (the RTO doubled
// per lost resend), the last "due" the trace shows before the phase line.
func TestLivenessClearPartDrop(t *testing.T) {
	s := liveSim(4, 3, []int{0, 1}, 5*time.Second)
	s.parts = []Partition{{From: 2 * time.Second, To: 8 * time.Second, Side: []int{0}}}
	s.cfg.Net = NetConfig{MinLat: 2 * time.Millisecond, RTO: 300 * time.Millisecond, PartitionDrops: true}
	c := connPair(s, 1, 0)
	s.now = int64(4 * time.Second)
	s.send(c, []byte("x")) // dropped at send, due 4.3s (RTO)
	e := theDeliver(t, s)
	for _, at := range []int64{int64(4300 * time.Millisecond), int64(4900 * time.Millisecond)} {
		s.now = at
		if !s.heldAtArrival(e) {
			t.Fatalf("the resend at %v was not lost to the still-open cut", time.Duration(at))
		}
	}
	want := int64(6100 * time.Millisecond) // 4.9s + 2x300ms (two doublings)
	if c.cutTo != want {
		t.Fatalf("cutTo = %v, want the doubled resend due %v", time.Duration(c.cutTo), time.Duration(want))
	}
	liveFire(t, s)
	tr := s.trace.String()
	if want := fmt.Sprintf(LivenessClearLine, time.Duration(want)); !strings.Contains(tr, want) {
		t.Fatalf("trace lacks %q:\n%s", want, tr)
	}
	// the clear equals the last "due" traced before the phase line
	pre := tr[:strings.Index(tr, "LIVENESS core=")]
	var last string
	for _, m := range regexp.MustCompile(`due (\S+)`).FindAllStringSubmatch(pre, -1) {
		last = m[1]
	}
	if last != "6.1s" {
		t.Fatalf("last resend due before the phase is %q, want 6.1s", last)
	}
}

// No clear line when no core link has a pending floor: a cut to a non-core
// node (in either direction), a core cut already over before At, and an
// uncut segment still in flight at At all leave the phase without the line.
// A real run with the phase and no faults is byte-identical twice and has
// no line either (pattern TestLivenessHashStable).
func TestLivenessClearAbsent(t *testing.T) {
	s := liveSim(4, 3, []int{0, 1}, 5*time.Second)
	s.parts = []Partition{
		{From: 2 * time.Second, To: 9 * time.Second, Side: []int{2}}, // non-core: held to StopAt
		{From: 2 * time.Second, To: 4 * time.Second, Side: []int{0}}, // core, over before At
	}
	s.cfg.Net = NetConfig{MinLat: 2 * time.Millisecond, MaxLat: 2 * time.Millisecond}
	s.now = int64(4 * time.Second)
	s.send(connPair(s, 0, 2), []byte("a")) // core -> non-core, held to 9.002s
	s.send(connPair(s, 2, 0), []byte("b")) // non-core -> core, held to 9.002s
	s.now = int64(3900 * time.Millisecond)
	s.send(connPair(s, 1, 0), []byte("c")) // core cut over before At: floor 4.002s
	s.now = int64(4999 * time.Millisecond)
	s.send(connPair(s, 0, 1), []byte("d")) // uncut, lands 1ms after At
	liveFire(t, s)
	if strings.Contains(s.trace.String(), "LIVENESS clear") {
		t.Fatalf("a phase with no pending core floor traced a clear line:\n%s", s.trace.String())
	}

	c := cfg(42, true, false)
	c.Liveness = &LivenessSpec{At: Dur(5 * time.Second), Bound: Dur(2 * time.Second), Core: []int{0, 1}}
	a, b := run(t, c), run(t, c)
	if a.TraceHash != b.TraceHash {
		t.Fatal("same seed, two traces")
	}
	if !bytes.Contains(a.Trace, []byte("LIVENESS core=")) {
		t.Fatal("no phase line in the guest run")
	}
	if bytes.Contains(a.Trace, []byte("LIVENESS clear")) {
		t.Fatal("a fault-free run traced a clear line")
	}
}

// A FIN carries no progress: a direction whose only held segment is a FIN
// gets no clear line (stamping it would only lengthen the clear time).
func TestLivenessClearIgnoresFIN(t *testing.T) {
	s := liveSim(4, 3, []int{0, 1}, 5*time.Second)
	s.parts = []Partition{{From: 3 * time.Second, To: 8 * time.Second, Side: []int{0}}}
	s.cfg.Net = NetConfig{MinLat: 2 * time.Millisecond, MaxLat: 2 * time.Millisecond}
	c := connPair(s, 1, 0)
	s.now = int64(2500 * time.Millisecond)
	s.send(c, []byte("x")) // data before the cut: no floor
	s.now = int64(4 * time.Second)
	s.sendFIN(c) // held into the cut to 8.002s
	if c.cutTo != 0 {
		t.Fatalf("cutTo = %v stamped by a FIN", time.Duration(c.cutTo))
	}
	liveFire(t, s)
	if strings.Contains(s.trace.String(), "LIVENESS clear") {
		t.Fatalf("a FIN-only hold traced a clear line:\n%s", s.trace.String())
	}
}

// The checker reads the host's line: the emitted clear line shifts the
// liveness window (checker.LivenessResult.Clear), so a host emitter the
// checker ignores, or a marker drift between the two, fails here.
func TestLivenessClearLineReadByChecker(t *testing.T) {
	s := liveSim(4, 3, []int{0, 1}, 5*time.Second)
	s.parts = []Partition{{From: 2 * time.Second, To: 8 * time.Second, Side: []int{0}}}
	s.cfg.Net = NetConfig{MinLat: 2 * time.Millisecond, MaxLat: 2 * time.Millisecond}
	c := connPair(s, 1, 0)
	s.now = int64(4 * time.Second)
	s.send(c, []byte("x"))
	liveFire(t, s)
	// a guest line past the bound, so the trace reaches the window's end
	tr := append(s.trace.Bytes(), []byte("25.000000000 n2.0  | raft: [DEBUG] raft: tick\n")...)
	r := checker.Check(tr, 3)
	if r.Liveness == nil {
		t.Fatalf("no liveness phase parsed:\n%s", tr)
	}
	if want := 8002 * time.Millisecond; r.Liveness.Clear != want {
		t.Fatalf("Clear = %v, want %v: the checker ignored the clear line", r.Liveness.Clear, want)
	}
	// the window the checker judged is [clear, clear+bound]: the idle-client
	// reason names it (on a tree without the clear line it names [5s, 7s])
	if got := strings.Join(r.Liveness.Inconclusive, "|"); !strings.Contains(got, "client issued no put in [8.002s, 10.002s]") {
		t.Fatalf("reasons %q do not name the shifted window", got)
	}
}

// theEvent returns s's first queued event of kind k, the one send or sendFIN
// pushed.
func theEvent(t *testing.T, s *Sim, k evKind) *event {
	t.Helper()
	for _, e := range s.evq {
		if e.kind == k {
			return e
		}
	}
	t.Fatalf("no %v event queued", k)
	return nil
}

// A FIN caught in flight by a cut is re-held like any segment (heldTo rises,
// the schedule moves) but stamps no clear floor: a FIN carries no progress
// (sendFIN's rule, heldAtArrival's cut case).
func TestLivenessClearIgnoresFINInFlight(t *testing.T) {
	s := liveSim(4, 3, []int{0, 1}, 5*time.Second)
	s.parts = []Partition{{From: 2 * time.Second, To: 8 * time.Second, Side: []int{0}}}
	s.cfg.Net = NetConfig{MinLat: 2 * time.Millisecond, MaxLat: 2 * time.Millisecond}
	c := connPair(s, 1, 0)
	s.now = int64(1999 * time.Millisecond)
	s.sendFIN(c) // in flight at 2.001s, caught by the cut starting at 2s
	e := theEvent(t, s, evFIN)
	s.now = e.at
	if !s.heldAtArrival(e) {
		t.Fatal("the in-flight FIN was not re-held by the cut")
	}
	if c.heldTo != int64(8002*time.Millisecond) {
		t.Fatalf("heldTo = %v, want the re-hold 8.002s", time.Duration(c.heldTo))
	}
	if c.cutTo != 0 {
		t.Fatalf("cutTo = %v: an in-flight FIN re-hold stamped a clear floor", time.Duration(c.cutTo))
	}
	liveFire(t, s)
	if strings.Contains(s.trace.String(), "LIVENESS clear") {
		t.Fatalf("a FIN-only in-flight hold traced a clear line:\n%s", s.trace.String())
	}
}

// A segment that arrives behind an earlier in-flight hold is re-queued to
// heldTo and stamps that floor (heldAtArrival's behind-hold case). The floor
// was built by a FIN re-hold, which raises heldTo without stamping, so this
// is the shape where the behind-hold stamp is the only one.
func TestLivenessClearBehindHold(t *testing.T) {
	s := liveSim(4, 3, []int{0, 1}, 3200*time.Millisecond)
	s.parts = []Partition{{From: 1 * time.Second, To: 3500 * time.Millisecond, Side: []int{0}}}
	s.cfg.Net = NetConfig{MinLat: 2 * time.Millisecond, MaxLat: 2 * time.Millisecond}
	c := connPair(s, 1, 0)
	s.now = int64(999 * time.Millisecond)
	s.sendFIN(c) // lands 2.001s... caught in flight at 1.001s by the cut
	e := theEvent(t, s, evFIN)
	s.now = e.at
	if !s.heldAtArrival(e) {
		t.Fatal("the in-flight FIN was not re-held")
	}
	s.parts[0].To = 3 * time.Second // the cut ends; heldTo (3.502s) has not
	s.now = int64(3100 * time.Millisecond)
	s.send(c, []byte("x")) // unheld at send, lands 3.102s < heldTo
	e = theEvent(t, s, evDeliver)
	s.now = e.at
	if !s.heldAtArrival(e) {
		t.Fatal("the segment behind the FIN hold was not re-queued")
	}
	want := int64(3502 * time.Millisecond)
	if c.cutTo != want {
		t.Fatalf("cutTo = %v, want the behind-hold stamp %v", time.Duration(c.cutTo), time.Duration(want))
	}
	liveFire(t, s)
	if w := fmt.Sprintf(LivenessClearLine, time.Duration(want)); !strings.Contains(s.trace.String(), w) {
		t.Fatalf("trace lacks %q:\n%s", w, s.trace.String())
	}
}

// A SYN held at send (dial across a cut) stamps the client endpoint: the
// connection's data cannot land before the SYN does, so its floor is real.
// The server end sits in the listener's queue (not yet accepted) and counts
// as a live peer. The SYN still lands exactly at the stamped time (the
// schedule is unchanged).
func TestLivenessClearSYNHold(t *testing.T) {
	s := liveSim(4, 3, []int{0, 1}, 5*time.Second)
	s.parts = []Partition{{From: 2 * time.Second, To: 8 * time.Second, Side: []int{0}}}
	s.cfg.Net = NetConfig{MinLat: 2 * time.Millisecond, MaxLat: 2 * time.Millisecond}
	s.nodes[1].fds, s.nodes[1].flags = map[int32]*fdEntry{}, map[int32]uint16{}
	s.lis = map[string]*listener{"n0:8080": {key: "n0:8080", port: 8080, owner: s.nodes[0]}}
	s.now = int64(4 * time.Second)
	fd, errno := s.dial(s.nodes[1], "n0:8080")
	if errno != 0 {
		t.Fatalf("dial across the cut failed: errno %d", errno)
	}
	c := s.nodes[1].fds[fd].ep
	want := int64(8002 * time.Millisecond)
	if c.cutTo != want {
		t.Fatalf("cutTo = %v, want the held SYN's arrival %v", time.Duration(c.cutTo), time.Duration(want))
	}
	if e := theEvent(t, s, evSYN); e.at != want {
		t.Fatalf("SYN at %v, want %v: the sim's schedule must not change", time.Duration(e.at), time.Duration(want))
	}
	liveFire(t, s)
	if w := fmt.Sprintf(LivenessClearLine, time.Duration(want)); !strings.Contains(s.trace.String(), w) {
		t.Fatalf("trace lacks %q:\n%s", w, s.trace.String())
	}
}

// noteCut never lowers: a floor already stamped stays when a later stamp on
// the same endpoint computes a smaller one. A second held send cannot build
// that (latency floors it at lastAt, already at the first hold), but a fresh
// -partdrop chain can: its first due is now+RTO, behind whatever the long
// cut already stamped.
func TestLivenessClearNoteCutKeepsMax(t *testing.T) {
	s := liveSim(4, 3, []int{0, 1}, 5*time.Second)
	s.parts = []Partition{{From: 2 * time.Second, To: 8 * time.Second, Side: []int{0}}}
	s.cfg.Net = NetConfig{MinLat: 2 * time.Millisecond, MaxLat: 2 * time.Millisecond}
	c := connPair(s, 1, 0)
	s.now = int64(4 * time.Second)
	s.send(c, []byte("x")) // held at send: cutTo 8.002s
	// a shorter cut (still open at 4s) and -partdrop on: the drop starts a
	// chain due 4.3s, a floor below the one already counted
	s.parts[0].To = 4500 * time.Millisecond
	s.cfg.Net.RTO, s.cfg.Net.PartitionDrops = 300*time.Millisecond, true
	s.send(c, []byte("y"))
	if c.cutTo != int64(8002*time.Millisecond) {
		t.Fatalf("cutTo = %v, want the kept max 8.002s", time.Duration(c.cutTo))
	}
	liveFire(t, s)
	tr := s.trace.String()
	if w := fmt.Sprintf(LivenessClearLine, 8002*time.Millisecond); !strings.Contains(tr, w) {
		t.Fatalf("trace lacks %q:\n%s", w, tr)
	}
	if strings.Contains(tr, fmt.Sprintf(LivenessClearLine, 4300*time.Millisecond)) {
		t.Fatalf("a lower floor replaced the max:\n%s", tr)
	}
}

// The listener's queued (unaccepted) server end counts as a live peer only
// while the listener lives: a dead listener never accepts, so a held SYN
// towards it carries no progress. (Dial cannot refuse it: the refusal needs
// the reply, and the cut holds that too.)
func TestLivenessClearSYNDeadListener(t *testing.T) {
	s := liveSim(4, 3, []int{0, 1}, 5*time.Second)
	s.parts = []Partition{{From: 2 * time.Second, To: 8 * time.Second, Side: []int{0}}}
	s.cfg.Net = NetConfig{MinLat: 2 * time.Millisecond, MaxLat: 2 * time.Millisecond}
	s.nodes[1].fds, s.nodes[1].flags = map[int32]*fdEntry{}, map[int32]uint16{}
	s.lis = map[string]*listener{"n0:8080": {key: "n0:8080", port: 8080, owner: s.nodes[0], dead: true}}
	s.now = int64(4 * time.Second)
	fd, errno := s.dial(s.nodes[1], "n0:8080")
	if errno != 0 {
		t.Fatalf("dial across the cut failed: errno %d", errno)
	}
	if c := s.nodes[1].fds[fd].ep; c.cutTo != int64(8002*time.Millisecond) {
		t.Fatalf("cutTo = %v, want the held SYN's arrival 8.002s", time.Duration(c.cutTo))
	}
	liveFire(t, s)
	if strings.Contains(s.trace.String(), "LIVENESS clear") {
		t.Fatalf("a held SYN towards a dead listener traced a clear line:\n%s", s.trace.String())
	}
}

// The clear time is the maximum floor over every core direction, whatever
// order the walk meets them in: a non-core fd on the first node (skipped, not
// a stop), lower core floors before and after the maximum, on several nodes
// and fds, and the client's own directions. Both orders: the maximum on a
// later node (a) and on the first core fd (b).
func TestLivenessClearMaxFloor(t *testing.T) {
	oneWay := func(side, to int) Partition {
		return Partition{From: 2 * time.Second, To: time.Duration(to) * time.Millisecond, Side: []int{side}, OneWay: true}
	}
	both := func(side, to int) Partition {
		return Partition{From: 2 * time.Second, To: time.Duration(to) * time.Millisecond, Side: []int{side}}
	}
	max, low := int64(8002*time.Millisecond), int64(6502*time.Millisecond)
	for name, tc := range map[string]struct {
		parts    []Partition
		clientTo int // the client's direction, a core floor below the max
	}{
		// n0->n2 non-core 9.002s (walked first), n0->n1 core 6.502s (first
		// core floor, below the max), n1->n0 core 8.002s (the max, later
		// node), n3->n0 core 6.502s.
		"max on a later node": {[]Partition{both(0, 6500), oneWay(1, 8000), both(2, 9000)}, 0},
		// n0->n2 non-core 9.002s (walked first), n0->n1 core 8.002s (the max,
		// first core floor), n1->n0 core 6.502s (later, lower), n3->n1 6.502s.
		"max on the first core fd": {[]Partition{oneWay(0, 8000), both(1, 6500), both(2, 9000)}, 1},
	} {
		s := liveSim(4, 3, []int{0, 1}, 5*time.Second)
		s.parts = tc.parts
		s.cfg.Net = NetConfig{MinLat: 2 * time.Millisecond, MaxLat: 2 * time.Millisecond}
		s.now = int64(4 * time.Second)
		s.send(connPair(s, 0, 2), []byte("a"))           // to the non-core n2, walked first
		s.send(connPair(s, 0, 1), []byte("b"))           // core
		s.send(connPair(s, 1, 0), []byte("c"))           // core
		s.send(connPair(s, 3, tc.clientTo), []byte("d")) // client -> core
		liveFire(t, s)
		tr := s.trace.String()
		if w := fmt.Sprintf(LivenessClearLine, time.Duration(max)); !strings.Contains(tr, w) {
			t.Errorf("%s: trace lacks the max floor %q:\n%s", name, w, tr)
		}
		if n := strings.Count(tr, "LIVENESS clear"); n != 1 {
			t.Errorf("%s: %d clear lines, want 1:\n%s", name, n, tr)
		}
		if strings.Contains(tr, fmt.Sprintf(LivenessClearLine, time.Duration(low))) {
			t.Errorf("%s: a lower floor won over the max:\n%s", name, tr)
		}
	}
}

// A floor on a direction whose endpoint is gone does not count: reset, RST
// sent, or a -partdrop give-up (the endpoint is dead for good), each with a
// live lower core floor that must win instead.
func TestLivenessClearSkipsGoneEndpoints(t *testing.T) {
	for name, mark := range map[string]func(c *endpoint){
		"reset":     func(c *endpoint) { c.reset = true },
		"rst sent":  func(c *endpoint) { c.rstSent = true },
		"partAbort": func(c *endpoint) { c.partAbort = 1 },
	} {
		s := liveSim(4, 3, []int{0, 1}, 5*time.Second)
		s.parts = []Partition{
			{From: 2 * time.Second, To: 8 * time.Second, Side: []int{1}, OneWay: true}, // n1->n0 8.002s
			{From: 2 * time.Second, To: 6500 * time.Millisecond, Side: []int{1}},       // n3->n1 6.502s
		}
		s.cfg.Net = NetConfig{MinLat: 2 * time.Millisecond, MaxLat: 2 * time.Millisecond}
		s.now = int64(4 * time.Second)
		gone := connPair(s, 1, 0)
		s.send(gone, []byte("x"))              // the 8.002s floor...
		mark(gone)                             // ...on a dead direction
		s.send(connPair(s, 3, 1), []byte("y")) // the live 6.502s floor
		liveFire(t, s)
		tr := s.trace.String()
		if w := fmt.Sprintf(LivenessClearLine, 6502*time.Millisecond); !strings.Contains(tr, w) {
			t.Errorf("%s: trace lacks the live floor %q:\n%s", name, w, tr)
		}
		if n := strings.Count(tr, "LIVENESS clear"); n != 1 {
			t.Errorf("%s: %d clear lines, want 1:\n%s", name, n, tr)
		}
	}
}

// A floor on a direction whose peer endpoint is gone does not count either:
// the peer node was killed (its RST is still in flight, held by the cut),
// lost power silently, was killed and restarted as a fresh incarnation, or
// closed the socket while alive. The phase restarts a dead core node empty,
// so the old connection carries no progress; the live lower floor wins.
// "powered off" is the state silentRelease leaves mid-kill (a powered-off
// peer receives nothing, nettime.go); today's only setter also sets stDead
// right after, so the case pins the guard's own contract on the state.
func TestLivenessClearSkipsGonePeer(t *testing.T) {
	for name, gone := range map[string]func(s *Sim, c *endpoint){
		"killed": func(s *Sim, c *endpoint) {
			s.releaseFDs(s.nodes[0]) // the kill: RST queued to n1, held by the cut
			s.nodes[0].state = stDead
		},
		"silent power loss": func(s *Sim, c *endpoint) {
			s.cfg.Net.PowerLoss = PowerLossSilent
			s.powerLoss = true
			s.releaseFDs(s.nodes[0]) // silentRelease: no RST, poweredOff set
			s.powerLoss = false
			s.nodes[0].state = stDead
		},
		"powered off, state alive": func(s *Sim, c *endpoint) {
			s.nodes[0].poweredOff = true // fds intact: only the flag is gone
		},
		"killed and restarted": func(s *Sim, c *endpoint) {
			old := s.nodes[0]
			s.releaseFDs(old)
			old.state = stDead
			// the restart's fresh incarnation: new node, empty fd table
			s.nodes[0] = &node{id: 0, name: "n0.1", state: stBlocked}
		},
		"peer closed the socket": func(s *Sim, c *endpoint) {
			for fd, e := range s.nodes[0].fds {
				if e.ep == c.peer {
					delete(s.nodes[0].fds, fd)
				}
			}
		},
	} {
		s := liveSim(4, 3, []int{0, 1}, 5*time.Second)
		s.parts = []Partition{
			{From: 2 * time.Second, To: 8 * time.Second, Side: []int{1}, OneWay: true}, // n1->n0 8.002s
			{From: 2 * time.Second, To: 6500 * time.Millisecond, Side: []int{1}},       // n3->n1 6.502s
		}
		s.cfg.Net = NetConfig{MinLat: 2 * time.Millisecond, MaxLat: 2 * time.Millisecond}
		s.now = int64(4 * time.Second)
		c := connPair(s, 1, 0)
		s.send(c, []byte("x")) // the 8.002s floor towards the peer that dies
		gone(s, c)
		s.send(connPair(s, 3, 1), []byte("y")) // the live 6.502s floor
		liveFire(t, s)
		tr := s.trace.String()
		if w := fmt.Sprintf(LivenessClearLine, 6502*time.Millisecond); !strings.Contains(tr, w) {
			t.Errorf("%s: trace lacks the live floor %q:\n%s", name, w, tr)
		}
		if n := strings.Count(tr, "LIVENESS clear"); n != 1 {
			t.Errorf("%s: %d clear lines, want 1:\n%s", name, n, tr)
		}
	}
}

// An accepted server end that its live owner closed is not a live peer: the
// connection has left the owner's fd table and the listener's queue (the
// owner keeps listening), so a held segment towards it can draw no progress,
// only a FIN or an RST. Through the real path — dial, synArrive's queueing,
// sockAccept's pop-and-alloc, fdClose — under both close modes (the FIN
// flavour of CloseLinux: no unread data, so no RST flag could skip the
// direction either); the still-open accepted end is the control that keeps
// counting. The listener stays alive in every row, so only epPeerLive's
// queued-ness can drop the floor.
func TestLivenessClearAcceptedClosedServerEnd(t *testing.T) {
	for name, tc := range map[string]struct {
		linux bool
		close bool
	}{
		"accepted, still open (control)":    {false, false},
		"accepted, then closed (FIN close)": {false, true},
		"accepted, then closed (linux)":     {true, true},
	} {
		s := liveSim(4, 3, []int{0, 1}, 5*time.Second)
		s.parts = []Partition{
			{From: 2 * time.Second, To: 8 * time.Second, Side: []int{1}, OneWay: true}, // n1->n0 8.002s
			{From: 2 * time.Second, To: 6500 * time.Millisecond, Side: []int{1}},       // n3->n1 6.502s
		}
		s.cfg.Net = NetConfig{MinLat: 2 * time.Millisecond, MaxLat: 2 * time.Millisecond}
		if tc.linux {
			s.cfg.Net.Close = CloseLinux
		}
		s.nodes[0].fds, s.nodes[0].flags = map[int32]*fdEntry{}, map[int32]uint16{}
		s.nodes[1].fds, s.nodes[1].flags = map[int32]*fdEntry{}, map[int32]uint16{}
		l := &listener{key: "n0:8080", port: 8080, owner: s.nodes[0]}
		s.lis = map[string]*listener{"n0:8080": l}
		s.byName = map[string]*node{"n0.0": s.nodes[0]}
		lfd := s.nodes[0].alloc(&fdEntry{l: l})
		// 1s, before the cut opens: the dial's SYN is not held and arrives
		s.now = int64(time.Second)
		fd, errno := s.dial(s.nodes[1], "n0:8080")
		if errno != 0 {
			t.Fatalf("%s: dial failed: errno %d", name, errno)
		}
		c := s.nodes[1].fds[fd].ep
		s.synArrive(theEvent(t, s, evSYN)) // 1.002s: the server end joins the queue
		if len(l.queue) != 1 || l.queue[0] != c.peer {
			t.Fatalf("%s: the SYN did not queue the server end", name)
		}
		// the real accept: pop, accepted, alloc (sockAccept on a stub module)
		st := []uint64{uint64(lfd), 0, 0}
		s.sockAccept(context.Background(), stubMod{name: "n0.0", mem: stubMem{b: make([]byte, 4)}}, st)
		if st[0] != 0 {
			t.Fatalf("%s: sockAccept failed: errno %d", name, st[0])
		}
		srv := c.peer
		if !srv.accepted || len(l.queue) != 0 {
			t.Fatalf("%s: sockAccept did not pop and accept the server end", name)
		}
		afd := int32(-1)
		for f, e := range s.nodes[0].fds {
			if e.ep == srv {
				afd = f
			}
		}
		if afd < 0 {
			t.Fatalf("%s: the accepted server end has no fd", name)
		}
		// 1.5s: n0 closes the accepted socket through the real fdClose
		s.now = int64(1500 * time.Millisecond)
		if tc.close {
			s.fdClose(context.Background(), stubMod{name: "n0.0"}, []uint64{uint64(afd)})
			if _, ok := s.nodes[0].fds[afd]; ok || !srv.closed {
				t.Fatalf("%s: fdClose left the server end open", name)
			}
		}
		// 4s: n1 sends into the cut (the 8.002s floor onto the gone peer),
		// n3 the live 6.502s floor that must win instead
		s.now = int64(4 * time.Second)
		s.send(c, []byte("x"))
		s.send(connPair(s, 3, 1), []byte("y"))
		liveFire(t, s)
		tr := s.trace.String()
		if n := strings.Count(tr, "LIVENESS clear"); n != 1 {
			t.Errorf("%s: %d clear lines, want 1:\n%s", name, n, tr)
		}
		if w := fmt.Sprintf(LivenessClearLine, 8002*time.Millisecond); tc.close && strings.Contains(tr, w) {
			t.Errorf("%s: an accepted server end its owner closed counted as a live peer (%q):\n%s", name, w, tr)
		}
		if !tc.close {
			if w := fmt.Sprintf(LivenessClearLine, 8002*time.Millisecond); !strings.Contains(tr, w) {
				t.Errorf("%s: control: the open accepted end must keep counting; trace lacks %q:\n%s", name, w, tr)
			}
		} else if w := fmt.Sprintf(LivenessClearLine, 6502*time.Millisecond); !strings.Contains(tr, w) {
			t.Errorf("%s: trace lacks the live floor %q:\n%s", name, w, tr)
		}
	}
}
