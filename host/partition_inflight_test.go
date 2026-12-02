package host

import (
	"bytes"
	"container/heap"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

// Tests for heldAtArrival: a
// partition is checked when a TCP segment arrives, not only when it is sent.
// The unit tests drive a two-node Sim without guests (pfSim, pfLoop), so the
// times they assert are exact; the guest tests pin the default path.

const pfMs = int64(time.Millisecond) // one virtual millisecond, ns

// pfSim is a two-node Sim without guests for the arrival check: n0 and n1,
// one connection a (on n0) <-> b (on n1), a fixed 1 ms latency (no netRng
// draw), the RTO of DefaultNet and partitions ps.
func pfSim(ps ...Partition) (s *Sim, a, b *endpoint) {
	s = &Sim{cfg: Config{
		RunSpec: RunSpec{
			Nodes:  2,
			StopAt: 10 * time.Second,
			Net:    NetConfig{MinLat: time.Millisecond, MaxLat: time.Millisecond, RTO: 200 * time.Millisecond},
		},
	}}
	for i := 0; i < 2; i++ {
		s.nodes = append(s.nodes, &node{id: i, name: fmt.Sprintf("n%d.0", i), state: stBlocked})
	}
	s.parts = ps
	a = &endpoint{owner: s.nodes[0], conn: 1}
	b = &endpoint{owner: s.nodes[1], conn: 1}
	a.peer, b.peer = b, a
	return s, a, b
}

// pfLoop fires s's events due up to until in order, as Sim.loop does.
func pfLoop(s *Sim, until int64) {
	for len(s.evq) > 0 && s.evq[0].at <= until {
		e := heap.Pop(&s.evq).(*event)
		s.now = e.at
		s.fire(e)
	}
	s.now = until
}

// pfAt is the virtual time of the first trace line of s containing sub, or -1.
func pfAt(s *Sim, sub string) float64 {
	for _, l := range strings.Split(s.trace.String(), "\n") {
		if strings.Contains(l, sub) {
			var at float64
			fmt.Sscanf(l, "%f", &at)
			return at
		}
	}
	return -1
}

// inflightPart is the spike's partition: n1 cut off from 0.3 s to 1.3 s.
var inflightPart = Partition{From: 300 * time.Millisecond, To: 1300 * time.Millisecond, Side: []int{1}}

// inflightCfg is the spike scenario of the plan: the default guest, fixed
// mode, no random faults, one 1 s partition of n1.
func inflightCfg(seed uint64) Config {
	c := cfg(seed, true, false)
	c.Net.Partitions = []Partition{inflightPart}
	return c
}

// deliveriesInside counts the trace lines delivering a segment to n1 at
// 0.3 s <= t < 1.3 s, inside inflightPart.
func deliveriesInside(tr []byte) int {
	n := 0
	for _, l := range bytes.Split(tr, []byte("\n")) {
		if !bytes.Contains(l, []byte(" deliver ")) || !bytes.Contains(l, []byte(" to n1.")) {
			continue
		}
		var at float64
		fmt.Sscanf(string(l), "%f", &at)
		if at >= 0.3 && at < 1.3 {
			n++
		}
	}
	return n
}

// inflightSeed is a seed whose run has a segment to n1 in flight at the
// partition's start: before heldAtArrival it was delivered inside the
// partition (on origin/main 73951b6 seeds 1, 3, 5, 26 and 28 of 1-30 deliver to n1 inside it; seed 1 three times).
const inflightSeed = 1

// TestInFlightHeldAtPartitionStart: a segment in flight to n1 when the
// partition starts is held at arrival (a "held ... (in flight)" line) and
// delivered at To + MinLat; nothing reaches n1 inside the partition.
func TestInFlightHeldAtPartitionStart(t *testing.T) {
	r := run(t, inflightCfg(inflightSeed))
	if n := deliveriesInside(r.Trace); n != 0 {
		t.Errorf("seed %d: %d deliveries to n1 inside the partition, want 0", inflightSeed, n)
	}
	wantTrace(t, "in-flight hold", r, "->n1 by partition (in flight) until 1.3s", true)
	wantTrace(t, "release at To+MinLat", r, "1.301000000 net   conn=", true)
}

// TestInFlightKeepsFIFO (mutant M2: repush draws a new seq): segment A is in
// flight when the cut starts and is re-held to To + MinLat at its arrival;
// segment B is sent after the cut starts but before A arrives, so B is queued
// first, held at send to To + lat: the same instant at a 1 ms latency. A
// keeps its older seq, so n1 reads AB; with a new seq A would order after B.
func TestInFlightKeepsFIFO(t *testing.T) {
	s, a, b := pfSim(Partition{From: 10 * time.Millisecond, To: 100 * time.Millisecond, Side: []int{1}})
	s.now = 9*pfMs + pfMs/2
	s.send(a, []byte("A")) // at 10.5 ms: in flight at From
	s.now = 10 * pfMs      // the cut starts; A is still in flight
	s.send(a, []byte("B")) // held at send to 101 ms, queued before A's re-hold
	pfLoop(s, 200*pfMs)
	if got := string(b.rbuf); got != "AB" {
		t.Errorf("n1 read %q, want \"AB\" (per-direction FIFO)\n%s", got, s.trace.String())
	}
	if at := pfAt(s, "held seg n0->n1 by partition (in flight) until 100ms"); at != 0.0105 {
		t.Errorf("in-flight hold traced at %v, want 0.0105\n%s", at, s.trace.String())
	}
}

// TestInFlightBehindHold: a segment of the same direction that arrives after
// the heal but before the re-held one (To <= at < To + MinLat; a slow or
// retransmitted segment) waits for it (ep.heldTo), so FIFO holds there too.
func TestInFlightBehindHold(t *testing.T) {
	s, a, b := pfSim(Partition{From: 10 * time.Millisecond, To: 100 * time.Millisecond, Side: []int{1}})
	s.now = 9*pfMs + pfMs/2
	s.send(a, []byte("A"))
	s.push(100*pfMs+pfMs/2, &event{kind: evDeliver, a: a, b: b, buf: []byte("B")})
	pfLoop(s, 100*pfMs+pfMs/2)
	if len(b.rbuf) != 0 {
		t.Fatalf("n1 read %q at 100.5 ms, want nothing before A's release at 101 ms", b.rbuf)
	}
	pfLoop(s, 200*pfMs)
	if got := string(b.rbuf); got != "AB" {
		t.Errorf("n1 read %q, want \"AB\"\n%s", got, s.trace.String())
	}
}

// inflightHashSeed and inflightHashMain pin a run of inflightCfg with the
// coins off (DropProb 0) and the partition but no segment in flight at its
// start or end, so it has no crossing: its trace hash is the one origin/main
// 73951b6 (before heldAtArrival) gives. With every coin off a run draws
// nothing from the coin streams, so the stream layout does not move it.
// Seed 3 is the lowest such seed: of the coins-off runs of seeds 1-300, the
// 178 with no crossing all give 73951b6's hash and the 122 with one all
// differ (jobs streams4-f1-infl-head and streams4-f1-infl-old; seed 3 holds
// 19 lines on both). Seed 2, with the default network's DropProb, was the
// pin until stream layout 3 moved that drop coin to its own stream.
const (
	inflightHashSeed = 3
	inflightHashMain = "b4dd88266caacc562ed3697cb6f2b8f275abde06bebaefa498dfb41a7061e00c"
)

// TestInFlightNoRNGDraw (mutant M3: the re-held segment draws heal + lat):
// (1) a coins-off run with a partition but no crossing keeps origin/main's
// hash, so the arrival check changes nothing off the crossing path; (2) a
// hold draws nothing from netRng and releases at exactly heal + MinLat.
func TestInFlightNoRNGDraw(t *testing.T) {
	c := inflightCfg(inflightHashSeed)
	c.Net.DropProb = 0
	r := run(t, c)
	if bytes.Contains(r.Trace, []byte("(in flight)")) {
		t.Fatalf("seed %d has an in-flight crossing; pick a seed without one", inflightHashSeed)
	}
	if !bytes.Contains(r.Trace, []byte("held ")) {
		t.Fatalf("seed %d holds nothing, so the partition is not exercised", inflightHashSeed)
	}
	if r.TraceHash != inflightHashMain {
		t.Errorf("seed %d: hash %s, want origin/main 73951b6's %s", inflightHashSeed, r.TraceHash, inflightHashMain)
	}

	s, a, b := pfSim(Partition{From: 10 * time.Millisecond, To: 100 * time.Millisecond, Side: []int{1}})
	s.cfg.Net.MaxLat = 5 * time.Millisecond // the send draws its latency
	pcg := rand.NewPCG(1, 2)
	s.netRng = rand.New(pcg)
	s.now = 9 * pfMs
	s.send(a, []byte("A"))
	before, _ := pcg.MarshalBinary()
	if s.evq[0].at < 10*pfMs {
		t.Fatalf("A arrives at %d ns, before the partition: pick another PCG seed", s.evq[0].at)
	}
	pfLoop(s, 100*pfMs+pfMs-1)
	if len(b.rbuf) != 0 {
		t.Fatalf("A delivered before heal + MinLat")
	}
	pfLoop(s, 100*pfMs+pfMs)
	if string(b.rbuf) != "A" {
		t.Errorf("A not delivered at heal + MinLat (101 ms)\n%s", s.trace.String())
	}
	if after, _ := pcg.MarshalBinary(); !bytes.Equal(before, after) {
		t.Errorf("the hold drew from netRng")
	}
}

// TestRSTInFlightAtPartitionStart (mutant M1: evRST not checked at arrival):
// n0 is killed MinLat/2 before n0 is cut off, so its RST (sendRST, now +
// MinLat) is in flight when the partition starts. It is held and reaches n1
// at the heal, not inside the partition.
func TestRSTInFlightAtPartitionStart(t *testing.T) {
	nc := npNet(PowerLossReset, 0)
	from, to := time.Second, 5*time.Second
	nc.Partitions = []Partition{{From: from, To: to, Side: []int{0}}}
	r := npRun(t, npCfg(1, "kill", nc, 10*time.Second, nil, Kill{Node: 0, At: from - nc.MinLat/2}))
	wantTrace(t, "RST held in flight", r, "held RST n0->n1 by partition (in flight) until 5s", true)
	at := -1.0
	for _, l := range bytes.Split(r.Trace, []byte("\n")) {
		if bytes.Contains(l, []byte("RST to n1.0")) {
			fmt.Sscanf(string(l), "%f", &at)
			break
		}
	}
	if at < 5 {
		t.Errorf("RST to n1.0 at %v s, want >= 5 s (the heal)\n%s", at, tail(r.Trace, 20))
	}
}

// TestUDPInFlightDropped (mutant M4: a datagram re-held like a segment): a
// datagram that meets a cut at arrival is dropped (no retransmit), not
// delivered after the heal.
func TestUDPInFlightDropped(t *testing.T) {
	s, _, _ := pfSim(Partition{From: 10 * time.Millisecond, To: 100 * time.Millisecond, Side: []int{1}})
	u := &udpSock{key: "n1:7", owner: s.nodes[1], port: 7}
	s.udps = map[string]*udpSock{u.key: u}
	s.push(10*pfMs+pfMs/2, &event{kind: evUDP, idx: 0, cid: 1, addr: u.key, buf: make([]byte, udpHdr+3)})
	pfLoop(s, 200*pfMs)
	if len(u.q) != 0 {
		t.Errorf("datagram delivered after the heal, want dropped\n%s", s.trace.String())
	}
	if at := pfAt(s, "udp DROP 3B to n1:7 (partition)"); at != 0.0105 {
		t.Errorf("udp DROP at %v, want 0.0105\n%s", at, s.trace.String())
	}
}

// TestInFlightPartitionDrops (mutant M5: the PartitionDrops branch delivers):
// under PartitionDrops a data segment in flight at the cut is dropped at
// arrival, the sender is reset once its budget is spent (as send does), and
// a segment behind it on the same direction is dropped too, even after the
// heal.
func TestInFlightPartitionDrops(t *testing.T) {
	// The cut outlasts the 200 ms budget: A (sent at 9.5 ms, dropped on
	// arrival at 10.5 ms) is resent at 210.5 ms into the cut, the RTO is
	// clamped to the budget's end plus a jiffy, and n0 gives up at
	// 211.5 ms: the time follows from the drop, not from A's send.
	s, a, b := pfSim(Partition{From: 10 * time.Millisecond, To: 300 * time.Millisecond, Side: []int{1}})
	s.cfg.Net.PartitionDrops = true
	s.cfg.Net.PartDropGiveUp = 200 * time.Millisecond
	s.now = 9*pfMs + pfMs/2
	s.send(a, []byte("A"))
	s.push(100*pfMs+pfMs/2, &event{kind: evDeliver, a: a, b: b, buf: []byte("B")}) // behind A
	pfLoop(s, 400*pfMs)
	tr := s.trace.String()
	if len(b.rbuf) != 0 {
		t.Errorf("n1 read %q, want nothing (dropped in flight, resend lost)\n%s", b.rbuf, tr)
	}
	if at := pfAt(s, "conn=1 DROP 1B n0->n1 (partition, in flight)"); at != 0.0105 {
		t.Errorf("in-flight DROP at %v, want 0.0105\n%s", at, tr)
	}
	if at := pfAt(s, "conn=1 resend 1B n0->n1 due 210.5ms (RTO)"); at != 0.0105 {
		t.Errorf("resend due 210.5 ms traced at %v, want 0.0105 (RTO after the drop, not after the send)\n%s", at, tr)
	}
	if at := pfAt(s, "conn=1 DROP 1B n0->n1 (RTO resend across partition: n0.0 gives up)"); at != 0.2115 {
		t.Errorf("give-up at %v, want 0.2115 (budget after the drop, then a jiffy)\n%s", at, tr)
	}
	if a.partAbort != 211*pfMs+pfMs/2 || !a.reset || b.reset {
		t.Errorf("sender partAbort %d reset %v, peer reset %v; want 211.5 ms, true, false", a.partAbort, a.reset, b.reset)
	}
	if !strings.Contains(tr, "DROP seg n0->n1 (behind a retransmit given up)") {
		t.Errorf("segment behind the given-up resend not dropped\n%s", tr)
	}
}

// TestInFlightPartitionDropsFINBehindGiveUp: as TestInFlightPartitionDrops,
// with a FIN behind A instead of B (review 547 B2). The FIN arrives inside
// the cut at 100.5 ms and is held to the heal (301 ms); by then n0 gave up
// on A's resend (210.5 ms), so the FIN is dropped: Linux keeps a FIN that
// arrives past a hole out of order and never delivers it, and the sender's
// socket is reset. n1 reads no EOF.
func TestInFlightPartitionDropsFINBehindGiveUp(t *testing.T) {
	s, a, b := pfSim(Partition{From: 10 * time.Millisecond, To: 300 * time.Millisecond, Side: []int{1}})
	s.cfg.Net.PartitionDrops = true
	s.cfg.Net.PartDropGiveUp = 200 * time.Millisecond // give up at 211.5 ms, as in TestInFlightPartitionDrops
	s.now = 9*pfMs + pfMs/2
	s.send(a, []byte("A"))
	s.push(100*pfMs+pfMs/2, &event{kind: evFIN, a: a, b: b}) // behind A
	pfLoop(s, 400*pfMs)
	tr := s.trace.String()
	if b.eof || len(b.rbuf) != 0 {
		t.Errorf("n1 eof %v, read %q; want no EOF and nothing read past the hole\n%s", b.eof, b.rbuf, tr)
	}
	if at := pfAt(s, "held FIN n0->n1 by partition (in flight) until 300ms"); at != 0.1005 {
		t.Errorf("FIN held at %v, want 0.1005\n%s", at, tr)
	}
	if at := pfAt(s, "conn=1 DROP FIN n0->n1 (behind a retransmit given up)"); at != 0.301 {
		t.Errorf("FIN dropped at %v, want 0.301 (its release, after the 211.5 ms give-up)\n%s", at, tr)
	}
	if a.partAbort != 211*pfMs+pfMs/2 {
		t.Errorf("sender partAbort %d, want 211.5 ms", a.partAbort)
	}
}

// TestInFlightPartitionDropsResendHostOff: A's resend is due (210.5 ms)
// after the heal (100 ms), but n0's host is powered off then, in a later
// incarnation than the socket's: the socket was FIN-closed by a kill (an
// orphan, not reset, its own incarnation never lost power), n0 restarted
// and the restarted host lost power. The kernel that held the orphan is
// gone, so nothing is resent (stillOff; review 547 N1). Neither A nor B
// behind it reaches n1.
func TestInFlightPartitionDropsResendHostOff(t *testing.T) {
	s, a, b := pfSim(Partition{From: 10 * time.Millisecond, To: 100 * time.Millisecond, Side: []int{1}})
	s.cfg.Net.PartitionDrops = true
	s.now = 9*pfMs + pfMs/2
	s.send(a, []byte("A"))
	s.push(100*pfMs+pfMs/2, &event{kind: evDeliver, a: a, b: b, buf: []byte("B")}) // behind A, after the heal
	pfLoop(s, 150*pfMs)
	a.owner = &node{id: 0, name: "n0.0", state: stDead} // killed, FIN-closed
	a.closed = true
	s.nodes[0] = &node{id: 0, inc: 1, name: "n0.1", state: stDead, poweredOff: true}
	pfLoop(s, 400*pfMs)
	tr := s.trace.String()
	if len(b.rbuf) != 0 {
		t.Errorf("n1 read %q from a powered-off host, want nothing\n%s", b.rbuf, tr)
	}
	if at := pfAt(s, "conn=1 DROP 1B n0->n1 (RTO resend across partition: n0.0 gives up)"); at != 0.2105 {
		t.Errorf("resend not lost at its due time (got %v, want 0.2105)\n%s", at, tr)
	}
	if !strings.Contains(tr, "conn=1 DROP seg n0->n1 (behind a retransmit given up)") {
		t.Errorf("B behind the lost resend not dropped\n%s", tr)
	}
}

// TestInFlightPartitionDropsResend: as TestInFlightPartitionDrops, but the
// cut heals (100 ms) before A's resend at 210.5 ms: the resend is
// delivered, B after it (it waited for it, FIFO), and nobody is reset, as
// on Linux (review 532 on #315: the abort used to come at drop + RTO even
// after a heal).
func TestInFlightPartitionDropsResend(t *testing.T) {
	s, a, b := pfSim(Partition{From: 10 * time.Millisecond, To: 100 * time.Millisecond, Side: []int{1}})
	s.cfg.Net.PartitionDrops = true
	s.now = 9*pfMs + pfMs/2
	s.send(a, []byte("A"))
	s.push(100*pfMs+pfMs/2, &event{kind: evDeliver, a: a, b: b, buf: []byte("B")}) // behind A, after the heal
	pfLoop(s, 210*pfMs)
	if len(b.rbuf) != 0 {
		t.Errorf("n1 read %q at 210 ms, want nothing before A's resend at 210.5 ms\n%s", b.rbuf, s.trace.String())
	}
	pfLoop(s, 400*pfMs)
	tr := s.trace.String()
	if string(b.rbuf) != "AB" {
		t.Errorf("n1 read %q, want \"AB\" (resend delivered, then B)\n%s", b.rbuf, tr)
	}
	if at := pfAt(s, "conn=1 deliver 1B"); at != 0.2105 {
		t.Errorf("first delivery at %v, want 0.2105 (the resend)\n%s", at, tr)
	}
	if a.reset || b.reset || a.partAbort != 0 || strings.Contains(tr, "gives up") {
		t.Errorf("reset: sender %v (partAbort %d), peer %v; want no reset after a heal\n%s", a.reset, a.partAbort, b.reset, tr)
	}
}

// TestInFlightPartitionDropsResendGone: a resend whose sender socket is
// gone by its due time is never delivered, though the path is open again:
// Linux purges the write queue of a reset or aborted socket, and a
// powered-off kernel resends nothing, also after its host restarts. B,
// queued behind the resend, is not delivered either (it is behind the
// hole). Each case: A dropped in flight at 10.5 ms (resend due 210.5 ms),
// the heal at 100 ms, the socket gone at 150 ms.
func TestInFlightPartitionDropsResendGone(t *testing.T) {
	for _, c := range []struct {
		name    string
		gone    func(s *Sim, a *endpoint)
		peerRST bool // the peer is reset by the sender's RST
	}{
		{"reset", func(s *Sim, a *endpoint) { s.deliverRST(a) }, false},
		{"rst-close", func(s *Sim, a *endpoint) { s.sendRST(a) }, true},
		{"power-loss-restarted", func(s *Sim, a *endpoint) {
			// a.owner is the incarnation that lost power (silentClose);
			// s.nodes[0] is the restarted one, so stillOff is false.
			a.owner = &node{id: 0, name: "n0.0", state: stDead, poweredOff: true}
			s.nodes[0] = &node{id: 0, inc: 1, name: "n0.1", state: stBlocked}
			a.closed = true
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, a, b := pfSim(Partition{From: 10 * time.Millisecond, To: 100 * time.Millisecond, Side: []int{1}})
			s.cfg.Net.PartitionDrops = true
			s.now = 9*pfMs + pfMs/2
			s.send(a, []byte("A"))
			s.push(100*pfMs+pfMs/2, &event{kind: evDeliver, a: a, b: b, buf: []byte("B")}) // behind A, after the heal
			pfLoop(s, 150*pfMs)
			c.gone(s, a)
			pfLoop(s, 400*pfMs)
			tr := s.trace.String()
			if len(b.rbuf) != 0 {
				t.Errorf("n1 read %q from a gone socket, want nothing\n%s", b.rbuf, tr)
			}
			if !strings.Contains(tr, "conn=1 DROP 1B n0->n1 (RTO resend of a gone socket: n0.0)") {
				t.Errorf("no purge line for the resend\n%s", tr)
			}
			if !strings.Contains(tr, "conn=1 DROP seg n0->n1 (behind a retransmit given up)") {
				t.Errorf("B behind the purged resend not dropped\n%s", tr)
			}
			if b.reset != c.peerRST {
				t.Errorf("peer reset %v, want %v\n%s", b.reset, c.peerRST, tr)
			}
		})
	}
}

// TestInFlightPowerLossSilent: a re-held segment to a powered-off node
// (PowerLossSilent) arms the retransmit chain at its release, once: the
// give-up deadline counts from To + MinLat, not from its first arrival.
func TestInFlightPowerLossSilent(t *testing.T) {
	s, a, b := pfSim(Partition{From: 10 * time.Millisecond, To: 100 * time.Millisecond, Side: []int{1}})
	s.cfg.Net.PowerLoss = PowerLossSilent
	s.nodes[1].poweredOff, s.nodes[1].state = true, stDead
	b.closed = true
	s.now = 9*pfMs + pfMs/2
	s.send(a, []byte("A"))
	s.send(a, []byte("C"))
	pfLoop(s, 101*pfMs)
	if want := 101*pfMs + int64(tcpRetransTimeout); a.pending != want {
		t.Errorf("retransmit give-up at %d, want %d (armed at the release)\n%s", a.pending, want, s.trace.String())
	}
	timers := 0
	for _, e := range s.evq {
		if e.kind == evTimer && e.b == a && e.idx == timerRetrans {
			timers++
		}
	}
	if timers != 1 {
		t.Errorf("%d retransmit chains armed, want 1", timers)
	}
}

// TestLivenessHoldReholdsQueued (gap b): K5's livePartition extends a
// non-core node's partition to StopAt; a segment queued to arrive just after
// the old To (held at send to oldTo + lat) is re-held at arrival, so nothing
// reaches the held node before StopAt.
func TestLivenessHoldReholdsQueued(t *testing.T) {
	s := liveSim(3, 3, []int{0, 1}, 5*time.Second)
	s.parts = []Partition{{From: time.Second, To: 6 * time.Second, Side: []int{2}}}
	a := &endpoint{owner: s.nodes[0], conn: 1}
	b := &endpoint{owner: s.nodes[2], conn: 1}
	a.peer, b.peer = b, a
	s.push(int64(6*time.Second+5*time.Millisecond), &event{kind: evDeliver, a: a, b: b, buf: []byte("x")})
	liveFire(t, s)
	if got := s.parts[0].To; got != s.cfg.StopAt {
		t.Fatalf("partition To %v after the hold, want StopAt %v", got, s.cfg.StopAt)
	}
	pfLoop(s, int64(s.cfg.StopAt)-1)
	if len(b.rbuf) != 0 {
		t.Errorf("n2 read %q inside the K5 hold\n%s", b.rbuf, s.trace.String())
	}
	if !strings.Contains(s.trace.String(), "held seg n0->n2 by partition (in flight) until 10s") {
		t.Errorf("queued segment not re-held\n%s", s.trace.String())
	}
}

// TestSnapshotReheld: a snapshot taken while a re-held segment is queued
// forks to the straight run's trace (the queue copy keeps the event's seq,
// held count and evRST sender).
func TestSnapshotReheld(t *testing.T) {
	c := inflightCfg(inflightSeed)
	c.Fast = true
	want := run(t, c)
	at := 800 * time.Millisecond
	if h := bytes.Index(want.Trace, []byte("(in flight)")); h < 0 || deliveriesInside(want.Trace) != 0 {
		t.Fatalf("seed %d: no in-flight hold to snapshot", inflightSeed)
	}
	c.Branch = &Branch{At: at, Keep: true}
	sn, err := TakeSnapshot(guestWasm, c)
	if err != nil {
		t.Fatal(err)
	}
	got, err := sn.Fork(0, nil)
	if err != nil {
		t.Fatal(err)
	}
	traceDiff(t, "fork(keep) with a re-held segment vs straight", want.Trace, got.Trace)
}
