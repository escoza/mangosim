package host

import (
	"container/heap"

	"go.escoza.com/mangosim/trace"
)

// ---- event queue ----

// Events are plain data (not closures), so a snapshot can deep-copy the
// queue (snapshot.go).
type evKind uint8

const (
	evKill evKind = iota
	evRestart
	evSYN
	evReset   // RESET fault: RST both ends
	evDeliver // segment
	evFIN
	evRST
	evPause
	evClock
	evIsolate
	evSlow
	evUDP     // datagram: idx source node, cid destination node, addr destination "nX:port", buf framed
	evDisk    // Config.DiskFaults[idx] starts
	evDiskEnd // ... ends
	// the liveness phase starts (liveness.go)
	evLiveness
	// a TCP timer of nettime.go: idx is the timer kind, b the endpoint, cid the tick (1 = the first)
	evTimer
	evSlowIO // Config.SlowIOs[idx] starts
)

type event struct {
	at      int64     // virtual ns the event fires at (heap order with seq)
	seq     uint64    // monotonic tie-break within one at, drawn by push (repush keeps the original)
	cat     Cat       // CatEvFault or CatEvNet, set by push
	kind    evKind    // what fire does
	a, b    *endpoint // evSYN: client, server; evDeliver/evFIN/evRST: from, to (evRST a = nil: a local reset, no segment); evReset: both, local to each end
	l       *listener // evSYN: the listener seen at dial time (may be nil)
	buf     []byte    // segment payload (evDeliver) or framed datagram (evUDP); nil for the signals
	h       uint32    // fnv of the payload (evUDP: without the 6-byte header in buf), for the trace lines
	addr    string    // evSYN: the dial target, evUDP: the destination key; the listener/socket map key looked up on arrival
	cid     int       // per kind: evSYN the connection id, evUDP the destination node, evTimer the tick (1 = the first)
	idx     int       // node (kill, restart) or index into Config.Pauses / ClockSteps / Sim.parts; evSYN: the SYN send (D11, 0 = the first)
	power   bool      // evKill only: a power loss (kill), not just a process kill
	held    uint8     // times heldAtArrival re-queued it across a cut; dropped at maxHeld
	retx    bool      // evDeliver: PartitionDrops' resend of a dropped segment (partDrop); due at its sender's retxAt
	dropped bool      // evSYN/evDeliver/evFIN: latencyOp dropped it; at is its RTO retransmit's arrival, which its sender's power loss cancels (dropPendingRetransmits)
	// supInc: evRestart pushed by superviseExit, the incarnation that exited
	// + 1; it spawns only while that incarnation is still the node's and
	// dead. 0 = a plan or liveness restart (any dead incarnation). int32
	// fills the padding after dropped, so event does not grow.
	supInc int32
}
type evHeap []*event

func (h evHeap) Len() int { return len(h) }
func (h evHeap) Less(i, j int) bool {
	if h[i].at != h[j].at {
		return h[i].at < h[j].at
	}
	return h[i].seq < h[j].seq
}
func (h evHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *evHeap) Push(x any)   { *h = append(*h, x.(*event)) }
func (h *evHeap) Pop() any     { o := *h; x := o[len(o)-1]; *h = o[:len(o)-1]; return x }
func (s *Sim) push(t int64, e *event) {
	s.seq++
	e.at, e.seq = t, s.seq
	if e.kind <= evRestart || (e.kind >= evPause && e.kind != evUDP && e.kind != evTimer) {
		e.cat = CatEvFault
	} else {
		e.cat = CatEvNet
	}
	heap.Push(&s.evq, e)
}

// repush re-queues e, already popped, at t with its original seq (push
// draws a new one): at equal times it still orders before the segments its
// sender emitted after it, so per-direction FIFO holds (heldAtArrival).
func (s *Sim) repush(t int64, e *event) {
	e.at = t
	heap.Push(&s.evq, e)
}

// dropPendingRetransmits cancels the retransmits node id has pending in
// s.evq: each segment it sent that latencyOp dropped (dropped: its event is
// the retransmit's arrival, one RTO later) and each later segment of the same
// endpoint queued at or behind it, which waits for that hole to fill
// (lastAt FIFO; behindSYN). A power loss takes the kernel's retransmit queue
// with it, so none of them is ever sent. It runs before releaseFDs, whose
// RSTs are the power loss's own, and on a power loss only: a plain kill
// leaves the queue to the kernel, which finishes the connection. A
// PartitionDrops resend (retx) purges itself at its due time (retxPurged)
// unless it is behind such a drop. Every event is judged against the queue
// as it was (a follower of a cancelled drop is cancelled too), and the
// events left keep their at and seq, so their order is unchanged.
func (s *Sim) dropPendingRetransmits(id int) {
	cancelled := make([]bool, len(s.evq))
	any := false
	for i, e := range s.evq {
		if cancelled[i] = s.behindDropped(e, id); cancelled[i] {
			any = true
		}
	}
	if !any {
		return
	}
	n := 0
	for i, e := range s.evq {
		if !cancelled[i] {
			s.evq[n] = e
			n++
		}
	}
	clear(s.evq[n:])
	s.evq = s.evq[:n]
	heap.Init(&s.evq) // (at, seq) is a total order, so the pop order of the rest is unchanged
}

// behindDropped reports whether queued segment e (a SYN, data or FIN) of
// node id is at or behind a queued dropped segment d of the same endpoint,
// itself included: d was sent first and e waits for its retransmit. At
// equal times the lower seq was sent first, so it is on the wire and stays.
func (s *Sim) behindDropped(e *event, id int) bool {
	if e.a == nil || e.a.owner.id != id || (e.kind != evSYN && e.kind != evDeliver && e.kind != evFIN) {
		return false
	}
	for _, d := range s.evq {
		if d.dropped && d.a == e.a && (d.at < e.at || (d.at == e.at && d.seq <= e.seq)) {
			return true
		}
	}
	return false
}

func (s *Sim) fire(e *event) {
	switch e.kind {
	case evSYN, evDeliver, evFIN, evRST, evReset:
		// A half-open connection delivers nothing (halfopen.go): a segment
		// in flight when the peer vanished never arrives, and no FIN, RST
		// or pending fault reset (evReset from net-reset or net-loss) crosses
		// or resets the cut (a local evRST, a = nil, has no sender to check).
		if (e.a != nil && e.a.halfOpen) || (e.b != nil && e.b.halfOpen) {
			return
		}
		if e.kind == evReset {
			break
		}
		if s.heldAtArrival(e) {
			return
		}
	}
	switch e.kind {
	case evKill:
		s.kill(e.idx, e.power)
	case evRestart:
		if n := s.nodes[e.idx]; n.killPending && n.state != stDead && e.supInc == 0 {
			n.restartPending = true // the death is deferred past an fsync: restart after it (dieKilled)
			return
		}
		if s.nodes[e.idx].state == stDead && supervisedCurrent(s.nodes[e.idx], e) && !s.restartHeld(e.idx) {
			s.spawn(e.idx, s.nodes[e.idx].inc+1)
		}
	case evSYN:
		s.synArrive(e)
	case evReset:
		s.deliverRST(e.b)
		s.deliverRST(e.a)
	case evDeliver:
		ep, p := e.a, e.b
		if ep.syn != 0 && s.behindSYN(e) {
			return
		}
		if p.closed || p.reset || p.owner.state == stDead {
			if s.silentDeliver(ep, p) {
				return
			}
			if s.aborted(p) {
				s.rstAborted(ep, p, "data")
				return
			}
			if s.cfg.Net.Close == CloseLinux && !p.reset && !p.rstSent {
				s.rstDataAfterClose(ep, p)
			}
			return
		}
		if p.prober {
			s.probeDeliver(p, len(e.buf))
			return
		}
		p.rbuf = append(p.rbuf, e.buf...)
		s.tracef("net", trace.FmtConnDeliver, ep.conn, len(e.buf), e.h, p.owner.name)
	case evUDP:
		s.udpArrive(e)
	case evFIN:
		if e.a.syn != 0 && s.behindSYN(e) {
			return
		}
		if s.aborted(e.b) {
			s.rstAborted(e.a, e.b, "FIN")
			return
		}
		e.b.eof = true
		s.tracef("net", trace.FmtConnFIN, e.a.conn, e.b.owner.name)
		if e.b.prober {
			s.probeClose(e.b, "server FIN")
		}
	case evRST:
		s.deliverRST(e.b)
	case evPause:
		s.firePause(s.cfg.Pauses[e.idx])
	case evClock:
		s.fireClock(s.cfg.ClockSteps[e.idx])
	case evIsolate:
		s.fireIsolate(&s.parts[e.idx])
	case evSlow:
		s.fireSlow(e.idx)
	case evSlowIO:
		s.fireSlowIO(e.idx)
	case evDisk, evDiskEnd:
		s.fireDisk(e.idx, e.kind == evDisk)
	case evLiveness:
		s.fireLiveness()
	case evTimer:
		s.fireTimer(e)
	}
}
