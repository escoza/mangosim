package host

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
)

// The branch point waits for a host wait to end (branchDue, deferBranch):
// these tests pin that rule, rows H1 to H8 of its test plan.

// bwFsync is the fsync row's fixture: the killfsync server under ext4's
// default sync cost (smConfig), Fast, and k, an instant inside the 1 ms wait
// of record kfRecord's sync, which ends at ack. Its callers give each Run
// and TakeSnapshot a wall deadline of its own (bwWall, bwTake).
func bwFsync(t *testing.T) (c Config, k, ack time.Duration) {
	t.Helper()
	free := smRun(t, disk.FSExt4, "fsync", nil)
	ack = smAck(t, free, kfRecord)
	c = smConfig(disk.FSExt4, "fsync")
	c.Harness.Fast = true
	return c, ack - 500*time.Microsecond, ack
}

// bwSpin is the spin row's fixture: n0 spins 15 spin waits of 10 ms (a
// SpinYield wait every 1024 host calls) and exits; n1 writes and sleeps in
// poll throughout. At 50 ms n0 is in a spin wait.
func bwSpin(t *testing.T) Config {
	c := swCfg(t, 10*time.Millisecond, 400*time.Millisecond)
	c.Nodes = 2
	c.Args = func(id int) []string {
		if id == 0 {
			return []string{"-mode", "spin", "-n", fmt.Sprint(15 * spinYieldAfter)}
		}
		return []string{"-mode", "sleep", "-every", "100"}
	}
	return c
}

type bwRow struct {
	name string
	wasm func(testing.TB) []byte
	c    Config
	at   time.Duration
	tag  uint8
	min  time.Duration // the point is at or after it
	from time.Duration // the first point it waited at; -1: not pinned
}

func bwRows(t *testing.T) []bwRow {
	c, k, ack := bwFsync(t)
	kw := func(tb testing.TB) []byte { return killfsyncWasm(tb.(*testing.T)) }
	return []bwRow{
		{"fsync", kw, c, k, subDisk, ack, -1},
		{"spin", spinwriteWasm, bwSpin(t), 50 * time.Millisecond, subSpin, 140 * time.Millisecond, 50 * time.Millisecond},
	}
}

// TestBranchPointSkipsHostWait (H1): a branch point asked for inside an
// fsync wait or a spin wait is taken at the first later scheduler point with
// no node in a host wait; Waited names the node, its tag and the first point
// it waited at.
func TestBranchPointSkipsHostWait(t *testing.T) {
	for _, r := range bwRows(t) {
		c := r.c
		c.Branch = &Branch{At: r.at, Seed: 2}
		sn, err := TakeSnapshot(r.wasm(t), bwWall(t, c))
		if err != nil {
			t.Fatalf("%s: branch inside a host wait at %v: %v", r.name, r.at, err)
		}
		w := sn.Waited
		if w == nil || w.Node != "n0.0" || w.Tag != r.tag || w.From < r.at || w.From > sn.At || w.End != sn.At || errors.Is(w, ErrNoBranchPoint) {
			t.Fatalf("%s: Waited = %+v, snapshot at %v, asked %v", r.name, w, sn.At, r.at)
		}
		if sn.At <= r.at || sn.At < r.min {
			t.Fatalf("%s: snapshot at %v, want after %v and at or after the wait's end %v", r.name, sn.At, r.at, r.min)
		}
		if g := sn.sim.byName["n0.0"]; g.state != stDead {
			if _, ok := g.inHostWait(); ok {
				t.Fatalf("%s: n0.0 is still in a host wait at the point", r.name)
			}
		}
		// spin waits are 10 ms apart from 0, so a scheduler point falls at
		// 50 ms: the first deferral, which later ones must not overwrite
		if r.from >= 0 && w.From != r.from {
			t.Fatalf("%s: From %v, want the first deferral %v", r.name, w.From, r.from)
		}
	}
}

// TestForkEqualsFreshAcrossHostWait (H2): at an At inside a host wait a
// fork of the snapshot equals a fresh Run with Branch{At, Seed} for seeds
// 1..4, and a Keep fork equals the run without a branch.
func TestForkEqualsFreshAcrossHostWait(t *testing.T) {
	for _, r := range bwRows(t) {
		c := r.c
		c.Branch = &Branch{At: r.at}
		sn, err := TakeSnapshot(r.wasm(t), bwWall(t, c))
		if err != nil || sn.Waited == nil {
			t.Fatalf("%s: %v %+v", r.name, err, sn)
		}
		for seed := uint64(1); seed <= 4; seed++ {
			cc := c
			cc.Branch = &Branch{At: r.at, Seed: seed}
			want, err := Run(r.wasm(t), bwWall(t, cc))
			if err != nil {
				t.Fatal(err)
			}
			got := bwFork(t, sn, seed)
			traceDiff(t, r.name+": fork(seed) vs fresh(seed)", want.Trace, got.Trace)
			if !strings.Contains(string(want.Trace), fmt.Sprintf("branch seed=%d", seed)) {
				t.Fatalf("%s: the fresh run with seed %d was never re-seeded", r.name, seed)
			}
		}
		plain := r.c
		want, err := Run(r.wasm(t), bwWall(t, plain))
		if err != nil {
			t.Fatal(err)
		}
		kc := r.c
		kc.Branch = &Branch{At: r.at, Keep: true}
		ks, err := TakeSnapshot(r.wasm(t), bwWall(t, kc))
		if err != nil || ks.At != sn.At {
			t.Fatalf("%s: Keep snapshot %v at %v, want %v", r.name, err, ks, sn.At)
		}
		got := bwFork(t, ks, 0)
		traceDiff(t, r.name+": fork(keep) vs plain", want.Trace, got.Trace)
		fresh, err := Run(r.wasm(t), bwWall(t, kc))
		if err != nil {
			t.Fatal(err)
		}
		traceDiff(t, r.name+": fresh Keep vs plain", want.Trace, fresh.Trace)
	}
}

// TestBranchPointIdempotent (H3): asking for the point a deferred branch
// point was taken at gives that point again, and the same forks.
func TestBranchPointIdempotent(t *testing.T) {
	for _, r := range bwRows(t) {
		c := r.c
		c.Branch = &Branch{At: r.at}
		sn, err := TakeSnapshot(r.wasm(t), bwWall(t, c))
		if err != nil || sn.Waited == nil {
			t.Fatalf("%s: %v", r.name, err)
		}
		c.Branch = &Branch{At: sn.At}
		sn2, err := TakeSnapshot(r.wasm(t), bwWall(t, c))
		if err != nil {
			t.Fatalf("%s: -at %v: %v", r.name, sn.At, err)
		}
		// The record is this run's: none, or a deferral inside that same
		// instant (From == At: on fsync the wait ends inside the point's
		// instant); never one from before the point, which is what a leaked
		// record looks like on the spin row. On fsync the first run's From is
		// that same instant, so there TestBranchWaitRecordNotPooled plants one.
		if sn2.At != sn.At || (sn2.Waited != nil && sn2.Waited.From != sn2.At) {
			t.Fatalf("%s: -at %v gave a point at %v, Waited %+v; want the same point, and no record or one from that instant", r.name, sn.At, sn2.At, sn2.Waited)
		}
		a := bwFork(t, sn, 3)
		b := bwFork(t, sn2, 3)
		if a.TraceHash != b.TraceHash {
			t.Fatalf("%s: forks differ: %s vs %s", r.name, a.TraceHash, b.TraceHash)
		}
	}
}

// TestBranchPointWaitToEnd (H4): a guest in host waits from the asked point
// to the end of the run (an fsync then spin waits; spin waits alone) has no
// branch point: TakeSnapshot returns a *HostWaitError that Is
// ErrNoBranchPoint with the first waiter, From and End; a fresh run with
// the branch runs to the end and is never re-seeded; a bare HostWaitError
// (snapshot's guard) is not ErrNoBranchPoint.
func TestBranchPointWaitToEnd(t *testing.T) {
	fc := swCfg(t, 10*time.Millisecond, time.Second, "-mode", "fsync", "-every", "1000000000")
	fc.Disk = disk.Mode{FsyncLat: 400 * time.Millisecond}
	for _, r := range []struct {
		name string
		c    Config
		tag  uint8
		text string
	}{
		{"fsync", fc, subDisk, "n0.0 is waiting on an fsync"},
		{"spin", swCfg(t, 10*time.Millisecond, 200*time.Millisecond), subSpin, "n0.0 is waiting in a host wait (spinyield)"},
	} {
		at := 50 * time.Millisecond
		c := r.c
		c.Branch = &Branch{At: at, Seed: 2}
		sn, err := TakeSnapshot(spinwriteWasm(t), bwWall(t, c))
		var hw *HostWaitError
		if sn != nil || !errors.Is(err, ErrNoBranchPoint) || !errors.As(err, &hw) {
			t.Fatalf("%s: want ErrNoBranchPoint and a *HostWaitError, got %v %v", r.name, sn != nil, err)
		}
		if hw.Node != "n0.0" || hw.Tag != r.tag || hw.From < at || hw.From >= hw.End || hw.End != c.StopAt || hw.Wait() != r.text {
			t.Fatalf("%s: %+v", r.name, hw)
		}
		if want := fmt.Sprintf("%v: %s from %v to the end of the run (%v)", ErrNoBranchPoint, r.text, hw.From, c.StopAt); err.Error() != want {
			t.Fatalf("%s: %q, want %q", r.name, err, want)
		}
		res, err := Run(spinwriteWasm(t), bwWall(t, c))
		if err != nil || res.VirtEnd != c.StopAt || strings.Contains(string(res.Trace), "branch seed=") {
			t.Fatalf("%s: fresh run with the branch: %v; it must run to %v unseeded", r.name, err, c.StopAt)
		}
	}
	g := &HostWaitError{Node: "n1.0", Tag: subDisk}
	if errors.Is(g, ErrNoBranchPoint) || g.Error() != "snapshot: n1.0 is waiting on an fsync" {
		t.Fatalf("the guard's error: %v", g)
	}
	if g := (&HostWaitError{Node: "n1.0", Tag: subSpin}); g.Error() != "snapshot: n1.0 is waiting in a host wait (spinyield)" {
		t.Fatalf("the guard's spin error: %v", g)
	}
}

// bwSim is a hand-built Sim (as TestApplyBranchChildStream) with a due
// branch and nodes in s.nodes order, each also in byName.
func bwSim(ns ...*node) *Sim {
	s := &Sim{cfg: Config{RunSpec: RunSpec{Branch: &Branch{At: 0}}}, byName: map[string]*node{}}
	s.nodes = ns
	for _, n := range ns {
		s.byName[n.name] = n
	}
	return s
}

func bwNode(name string, st nodeState, tags ...uint8) *node {
	n := &node{name: name, state: st}
	for _, tg := range tags {
		n.subs = append(n.subs, sub{tag: tg, deadline: 1})
	}
	return n
}

// bwH5Row is one row of TestHostWaitingTable's table: the nodes in s.nodes
// order, the first live waiter among them (who, tag; "" and 0 when none) and
// whether the branch point is due.
type bwH5Row struct {
	name  string
	nodes []*node
	who   string
	tag   uint8
	due   bool
}

// bwH5Rows are the H5 node sets, shared with TestHostWaitingPermutations. A
// dead node with a wait sub is skipped wherever it sits: first, after a
// live node that does not wait, or last.
func bwH5Rows() []bwH5Row {
	return []bwH5Row{
		{"no nodes", nil, "", 0, true},
		{"parked in poll", []*node{bwNode("n0.0", stBlocked, 0, 1)}, "", 0, true},
		{"subDisk", []*node{bwNode("n0.0", stBlocked, subDisk)}, "n0.0", subDisk, false},
		{"subSpin", []*node{bwNode("n0.0", stBlocked, subSpin)}, "n0.0", subSpin, false},
		{"dead with a subDisk sub", []*node{bwNode("n0.0", stDead, subDisk)}, "", 0, true},
		{"subProc", []*node{bwNode("n0.0", stBlocked, subProc)}, "", 0, true},
		{"booting beside a waiter", []*node{bwNode("n0.1", stStart), bwNode("n1.0", stBlocked, subDisk)}, "n1.0", subDisk, false},
		{"two waiters", []*node{bwNode("n2.0", stBlocked, subSpin), bwNode("n0.0", stBlocked, subDisk)}, "n2.0", subSpin, false},
		{"a dead waiter before a live one", []*node{bwNode("n0.0", stDead, subSpin), bwNode("n1.0", stBlocked, subDisk)}, "n1.0", subDisk, false},
		{"a dead waiter after a live non-waiter", []*node{bwNode("n0.0", stBlocked, 0), bwNode("n1.0", stDead, subSpin), bwNode("n2.0", stBlocked, subDisk)}, "n2.0", subDisk, false},
		{"a dead waiter last", []*node{bwNode("n0.0", stBlocked, 0), bwNode("n1.0", stDead, subDisk)}, "", 0, true},
	}
}

// TestHostWaitingTable (H5): the predicate over node states and sub tags,
// and the first waiter in s.nodes order, not in byName's map order.
func TestHostWaitingTable(t *testing.T) {
	for _, r := range bwH5Rows() {
		for i := 0; i < 50; i++ {
			s := bwSim(r.nodes...)
			n, tag := s.hostWaiting()
			who := ""
			if n != nil {
				who = n.name
			}
			if who != r.who || tag != r.tag {
				t.Fatalf("%s (try %d): hostWaiting = %q %d, want %q %d", r.name, i, who, tag, r.who, r.tag)
			}
			if due := s.branchDue(); due != r.due {
				t.Fatalf("%s: branchDue = %v, want %v", r.name, due, r.due)
			}
			// a booting node defers by starting(), before any wait record
			wantRec := r.who
			if r.name == "booting beside a waiter" {
				wantRec = ""
			}
			if s.br.waitNode != wantRec {
				t.Fatalf("%s: record %q, want %q", r.name, s.br.waitNode, wantRec)
			}
		}
	}
	// Not yet due, already fired, or no Branch: nothing is recorded.
	for _, set := range []func(*Sim){
		func(s *Sim) { s.cfg.Branch = &Branch{At: 5} },
		func(s *Sim) { s.br.brDone = true },
		func(s *Sim) { s.cfg.Branch = nil },
	} {
		s := bwSim(bwNode("n0.0", stBlocked, subDisk))
		set(s)
		if s.branchDue() || s.br.waitNode != "" {
			t.Fatalf("a branch that is not due recorded %q", s.br.waitNode)
		}
	}
}

// TestHostWaitingPermutations (H5, every order): for each H5 node set,
// every order of s.nodes gives that order's first live waiter, never a dead
// node, and the record names it (nothing while a node boots). The expected
// value is a plain second walk over the same nodes (inHostWait itself is
// the table's business above), so a skip that holds at one index only (a
// dead check at index 0, say) fails on every order that moves the dead
// node away from that index.
func TestHostWaitingPermutations(t *testing.T) {
	orders := 0
	for _, r := range bwH5Rows() {
		for _, p := range idPermutations(len(r.nodes)) {
			ns := make([]*node, len(p))
			for i, j := range p {
				ns[i] = r.nodes[j]
			}
			who, tag := "", uint8(0)
			for _, n := range ns {
				if n.state == stDead {
					continue
				}
				if tg, ok := n.inHostWait(); ok {
					who, tag = n.name, tg
					break
				}
			}
			starting := false
			for _, n := range ns {
				if n.state == stStart {
					starting = true
					break
				}
			}
			due, rec := who == "" && !starting, ""
			if who != "" && !starting {
				rec = who
			}
			s := bwSim(ns...)
			got, gtag := s.hostWaiting()
			name := ""
			if got != nil {
				name = got.name
				if got.state == stDead {
					t.Fatalf("%s, order %v: hostWaiting returned the dead node %s", r.name, p, name)
				}
			}
			if name != who || gtag != tag {
				t.Fatalf("%s, order %v: hostWaiting = %q %d, want %q %d", r.name, p, name, gtag, who, tag)
			}
			if d := s.branchDue(); d != due || s.br.waitNode != rec {
				t.Fatalf("%s, order %v: branchDue %v, record %q; want %v, %q", r.name, p, d, s.br.waitNode, due, rec)
			}
			orders++
		}
	}
	// 11 sets: six of one node, four of two and one of three.
	if want := 6*1 + 4*2 + 6; orders != want {
		t.Fatalf("%d orders walked, want %d", orders, want)
	}
}

// TestBranchPointReportsFirstWaiter (H6): the record is the first deferral
// and its first waiter, kept through later deferrals by other nodes and
// through a node booting again inside the window.
func TestBranchPointReportsFirstWaiter(t *testing.T) {
	n0, n1, n2 := bwNode("n0.0", stBlocked, subDisk), bwNode("n1.0", stBlocked, 0), bwNode("n2.0", stBlocked, 0)
	s := bwSim(n0, n1, n2)
	step := func(now int64, want bool) {
		t.Helper()
		s.now = now
		if got := s.branchDue(); got != want {
			t.Fatalf("at %d: branchDue = %v, want %v", now, got, want)
		}
		if s.br.waitFrom != 10 || s.br.waitNode != "n0.0" || s.br.waitTag != subDisk {
			t.Fatalf("at %d: record (%d, %q, %d), want (10, n0.0, %d)", now, s.br.waitFrom, s.br.waitNode, s.br.waitTag, subDisk)
		}
	}
	step(10, false)
	n0.subs, n1.subs = nil, []sub{{tag: subSpin}} // only n1 waits now
	step(20, false)
	n2.state = stStart // n2 boots again (a restart) while n1 waits
	step(30, false)
	n2.state, n2.subs = stBlocked, []sub{{tag: subDisk}} // n2 booted into a wait
	n1.subs = nil
	step(40, false)
	n2.subs = nil
	step(50, true)
	if w := s.waited(50, false); w == nil || w.From != 10 || w.End != 50 || w.Node != "n0.0" {
		t.Fatalf("waited: %+v", w)
	}
}

// TestBranchPointRestartThenWait (H7): a node that restarts and boots inside
// the window keeps the branch point deferred and does not reset the record;
// the point is after the boot and after the fsync wait; the forks equal the
// fresh runs. Fixture: bwFsync with the client (n1) killed inside n0's wait
// and restarted inside it too.
func TestBranchPointRestartThenWait(t *testing.T) {
	c, k, ack := bwFsync(t)
	c.Kills = []Kill{{Node: 1, At: k + 100*time.Microsecond, RestartAt: k + 300*time.Microsecond}}
	c.Branch = &Branch{At: k}
	sn, err := TakeSnapshot(killfsyncWasm(t), bwWall(t, c))
	if err != nil {
		t.Fatal(err)
	}
	cc := c
	cc.Branch = &Branch{At: k, Seed: 5}
	fresh, err := Run(killfsyncWasm(t), bwWall(t, cc))
	if err != nil {
		t.Fatal(err)
	}
	spawn := kfOne(t, kfLines(fresh.Trace), fresh.Trace, "n1.1", "spawn").at
	w := sn.Waited
	if w == nil || w.Node != "n0.0" || w.Tag != subDisk || w.From < k || w.From >= spawn || spawn > sn.At || sn.At < ack {
		t.Fatalf("Waited %+v, point %v; want n0.0 from before the restart %v, a point at or after the boot and the wait's end %v", w, sn.At, spawn, ack)
	}
	got := bwFork(t, sn, 5)
	traceDiff(t, "fork(5) vs fresh(5) across a restart", fresh.Trace, got.Trace)
}

// bwStaleRecord writes a record that is no run's onto every pooled Sim of
// comp, where a put that did not zero the Sim would leave the last run's,
// and returns how many entries it found. Compiler.put does zero it, so no
// order of runs leaves one there by itself; Sim.run's reset (*s = fresh) is
// the second guard, and this is what keeps it.
func bwStaleRecord(comp *Compiler) int {
	comp.mu.Lock()
	defer comp.mu.Unlock()
	n := 0
	for _, l := range comp.pool {
		for _, e := range l {
			e.sim.br.waitFrom, e.sim.br.waitNode, e.sim.br.waitTag = 7, "stale.0", subDisk
			n++
		}
	}
	return n
}

// bwTake is TakeSnapshot of wasm under c, the branch asked for at at. The
// take gets a wall deadline of its own: a row's fixture (bwFsync, swCfg) is
// shared by every take here, and under -race one take's compile alone can
// outlast what the earlier rows' takes left of a shared one (the run then
// dies in compile with 0 steps).
func bwTake(t *testing.T, wasm []byte, c Config, at time.Duration) *Snapshot {
	t.Helper()
	c.Branch = &Branch{At: at}
	c.Harness.Ctx = wallCtx(t, 30*time.Second)
	sn, err := TakeSnapshot(wasm, c)
	if err != nil {
		t.Fatalf("snapshot asked at %v: %v", at, err)
	}
	return sn
}

// bwWall is c with a wall deadline of its own for one Run or TakeSnapshot:
// the fixture's config is reused across operations, so a deadline made with
// it would be shared by all of them (bwFsync, swCfg).
func bwWall(t *testing.T, c Config) Config {
	t.Helper()
	c.Harness.Ctx = wallCtx(t, 30*time.Second)
	return c
}

// bwFork is sn.Fork(seed) with a wall deadline of its own: a fork otherwise
// runs under the snapshot's ctx, which the take before it has already spent.
func bwFork(t *testing.T, sn *Snapshot, seed uint64) *Result {
	t.Helper()
	r, err := sn.ForkWith(seed, nil, func(c *Config) { c.Ctx = wallCtx(t, 30*time.Second) })
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// bwSameWait reports whether a and b are the same record: both nil, or
// equal in every field.
func bwSameWait(a, b *HostWaitError) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

// TestBranchWaitRecordNotPooled (H8): the wait record is one run's, never
// the one a pooled Sim held. On one Compiler, whose single runtime every
// run takes (Compiles stays at 1: pool reuse), a deferring TakeSnapshot;
// then one asked at its point, over a planted record, which carries what a
// run on a Compiler that never ran gives for the same ask: nothing (the
// spin row), or a deferral inside that instant (the fsync row: From == At),
// never the planted one. On the spin guest's entry two more runs (SpinYield,
// Args and Nodes are not in poolKey): one that cannot defer, with no record
// at all, and one with the roles swapped, whose waiter is the other node
// and whose record is its own over a planted one.
func TestBranchWaitRecordNotPooled(t *testing.T) {
	for _, r := range bwRows(t) {
		pooled, fresh := privateCompiler(t), privateCompiler(t)
		cp, cf := r.c, r.c
		cp.Compiler, cf.Compiler = pooled, fresh
		wasm := r.wasm(t)
		a := bwTake(t, wasm, cp, r.at)
		// From may equal At (the fsync row: the wait ends inside the point's
		// instant), as H1 allows; it is never outside [asked, point].
		if w := a.Waited; w == nil || w.Node != "n0.0" || w.Tag != r.tag || w.From < r.at || w.From > a.At {
			t.Fatalf("%s: Waited %+v at %v, want n0.0's wait (tag %d) from %v to the point", r.name, w, a.At, r.tag, r.at)
		}
		if got := pooled.Compiles(); got != 1 {
			t.Fatalf("%s: Compiles = %d after the first run, want 1 (it made the pooled runtime)", r.name, got)
		}
		if n := bwStaleRecord(pooled); n != 1 {
			t.Fatalf("%s: %d pooled entries after the first run, want 1", r.name, n)
		}
		b, want := bwTake(t, wasm, cp, a.At), bwTake(t, wasm, cf, a.At)
		if b.At != a.At || !bwSameWait(b.Waited, want.Waited) {
			t.Fatalf("%s: asked at the point %v over a planted record: point %v, Waited %+v; a Compiler that never ran gives %v, %+v", r.name, a.At, b.At, b.Waited, want.At, want.Waited)
		}
		if got := pooled.Compiles(); got != 1 {
			t.Fatalf("%s: Compiles = %d after two runs, want 1 (the second took the pooled runtime)", r.name, got)
		}
	}
	comp := privateCompiler(t)
	wasm, at := spinwriteWasm(t), 50*time.Millisecond
	cp := bwSpin(t)
	cp.Compiler = comp
	if w := bwTake(t, wasm, cp, at).Waited; w == nil || w.Node != "n0.0" || w.Tag != subSpin {
		t.Fatalf("n0 spins: Waited %+v, want n0.0's spin wait", w)
	}
	// SpinYield off and both nodes asleep: no host wait at any point.
	quiet := bwSpin(t)
	quiet.Compiler, quiet.SpinYield = comp, 0
	quiet.Args = func(int) []string { return []string{"-mode", "sleep", "-every", "100"} }
	if n := bwStaleRecord(comp); n != 1 {
		t.Fatalf("%d pooled entries after n0's run, want 1", n)
	}
	if q := bwTake(t, wasm, quiet, at); q.At < at || q.Waited != nil {
		t.Fatalf("a run with no host wait, over a planted record: point %v, Waited %+v; want a point at or after %v and no record", q.At, q.Waited, at)
	}
	// The roles swapped: n1 spins and n0 sleeps, so n1.0 is the waiter.
	swapped := bwSpin(t)
	swapped.Compiler = comp
	swapped.Args = func(id int) []string {
		if id == 0 {
			return []string{"-mode", "sleep", "-every", "100"}
		}
		return []string{"-mode", "spin", "-n", fmt.Sprint(15 * spinYieldAfter)}
	}
	if n := bwStaleRecord(comp); n != 1 {
		t.Fatalf("%d pooled entries after the quiet run, want 1", n)
	}
	s := bwTake(t, wasm, swapped, at)
	if w := s.Waited; w == nil || w.Node != "n1.0" || w.Tag != subSpin || w.From < at || w.From > s.At || w.End != s.At {
		t.Fatalf("n1 spins, over a planted record: Waited %+v, point %v; want n1.0's own record from %v on", w, s.At, at)
	}
	if got := comp.Compiles(); got != 1 {
		t.Fatalf("Compiles = %d after three runs, want 1 (each took the pooled runtime)", got)
	}
}
