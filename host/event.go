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
	at    int64     // virtual ns the event fires at (heap order with seq)
	seq   uint64    // monotonic tie-break within one at, drawn by push (repush keeps the original)
	cat   Cat       // CatEvFault or CatEvNet, set by push
	kind  evKind    // what fire does
	a, b  *endpoint // evSYN: client, server; evDeliver/evFIN/evRST: from, to (evRST a = nil: a local reset, no segment); evReset: both, local to each end
	l     *listener // evSYN: the listener seen at dial time (may be nil)
	buf   []byte    // segment payload (evDeliver) or framed datagram (evUDP); nil for the signals
	h     uint32    // fnv of the payload (evUDP: without the 6-byte header in buf), for the trace lines
	addr  string    // evSYN: the dial target, evUDP: the destination key; the listener/socket map key looked up on arrival
	cid   int       // per kind: evSYN the connection id, evUDP the destination node, evTimer the tick (1 = the first)
	idx   int       // node (kill, restart) or index into Config.Pauses / ClockSteps / Sim.parts; evSYN: the SYN send (D11, 0 = the first)
	power bool      // evKill only: a power loss (kill), not just a process kill
	held  uint8     // times heldAtArrival re-queued it across a cut; dropped at maxHeld
	retx  bool      // evDeliver: PartitionDrops' resend of a dropped segment (partDrop); due at its sender's retxAt
	// supInc: evRestart pushed by superviseExit, the incarnation that exited
	// + 1; it spawns only while that incarnation is still the node's and
	// dead. 0 = a plan or liveness restart (any dead incarnation). int32
	// fills the padding after retx, so event does not grow.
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

func (s *Sim) fire(e *event) {
	switch e.kind {
	case evSYN, evDeliver, evFIN, evRST:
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
