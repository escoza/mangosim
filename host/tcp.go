package host

import (
	"fmt"
	"time"

	"go.escoza.com/mangosim/trace"
)

// ---- network ----

// cut reports whether traffic from a to b is cut at t, and when it heals:
// the first time from t on at which no partition cuts the pair. A partition
// that starts while an earlier one still holds the traffic, and outlasts it,
// extends the hold (overlapping partitions; a held segment never crosses an
// open cut). A leader isolation whose node is resolved only after t is not
// seen.
func (s *Sim) cut(a, b int, t int64) (int64, bool) {
	if a == b {
		return 0, false
	}
	heal, ok := s.cutAt(a, b, t)
	if !ok {
		return heal, false
	}
	for {
		// every partition open at heal ends after it, so this terminates
		h, still := s.cutAt(a, b, heal)
		if !still {
			return heal, true
		}
		heal = h
	}
}

// cutAt is cut for the partitions open at t only: the latest end among them.
func (s *Sim) cutAt(a, b int, t int64) (int64, bool) {
	heal := int64(-1)
	for _, p := range s.parts {
		if t < int64(p.From) || t >= int64(p.To) || len(p.Side) == 0 {
			continue
		}
		in := func(x int) bool {
			for _, y := range p.Side {
				if y == x {
					return true
				}
			}
			return false
		}
		c := in(a) != in(b)
		if p.OneWay {
			c = in(a) && !in(b)
		}
		if c && int64(p.To) > heal {
			heal = int64(p.To)
		}
	}
	return heal, heal >= 0
}

// latency is latencyOp for a control segment, what "SYN" (a dial) or "FIN"
// (a sendFIN): numbered in an arm stream of its own (armCtl), so the drop
// the profile draws on it is a recorded op fault, as a data segment's is.
// Its second result says a partition held the send to the heal and its
// third that the segment was dropped (see latencyOp).
func (s *Sim) latency(from, to int, what string) (int64, bool, bool) {
	return s.latencyOp(from, to, what, s.armCtl(what))
}

// latencyOp is latency for segment op (armSeg, or armCtl for a SYN or FIN;
// -1 for none). Its second result says a partition cut the path at send: the
// arrival is then fixed to the heal plus the latency (a hold), which the
// caller stamps on the sending endpoint (noteCut; sendFIN ignores it: a FIN
// carries no progress). Its third says the segment was dropped (DropProb or
// an arm fault): the arrival is then the retransmit's, one RTO later, and
// the caller marks the event dropped for the sender's power loss
// (dropPendingRetransmits).
func (s *Sim) latencyOp(from, to int, what string, op int) (at int64, held, dropped bool) {
	c := s.cfg.Net
	lat := int64(c.MinLat)
	if c.MaxLat > c.MinLat {
		lat += s.netRng.Int64N(int64(c.MaxLat - c.MinLat))
	}
	if s.netSched != nil {
		// The uniform draw above is still made, so every later draw is as
		// without NetSched; only the latency is replaced. send names data "seg".
		lat = s.netSched.latency(s, from, to, what == "seg")
	}
	if c.SlowProb > 0 && s.netRng.Float64() < c.SlowProb {
		lat += int64(c.SlowLat)
	}
	stream, kind := segArm(what)
	dropped = s.armDecide(stream, op, kind, c.DropProb > 0 && s.netDropRng.Float64() < c.DropProb, from)
	if dropped {
		s.tracef("net", trace.FmtDropRetransmit, what, from, to, c.RTO)
		lat += int64(c.RTO)
	}
	at = s.now + lat
	if heal, ok := s.cut(from, to, s.now); ok {
		s.tracef("net", trace.FmtHeldByPartition, what, from, to, time.Duration(heal))
		at = heal + lat
		return at, true, dropped
	}
	return at, false, dropped
}

// maxHeld bounds how often heldAtArrival re-queues one segment: each
// re-queue moves it strictly later, but a chain of overlapping partitions
// must not keep it alive forever.
const maxHeld = 64

// segName names an event kind in heldAtArrival's trace lines, as latencyOp's.
func segName(k evKind) string {
	switch k {
	case evSYN:
		return "SYN"
	case evFIN:
		return "FIN"
	case evRST:
		return "RST"
	}
	return "seg"
}

// heldAtArrival checks the partition when TCP segment e (evSYN, evDeliver,
// evFIN, evRST) arrives, and reports whether it handled e. latencyOp holds a
// segment sent across a cut; this holds one already in flight when the cut
// starts, or when K5's livePartition extends it: e is re-queued to the heal
// plus MinLat with its seq (repush), so no netRng draw and no change for a
// run without a crossing. Under PartitionDrops a data segment is dropped
// instead, as send does. A segment behind a re-queued or dropped one of the
// same direction waits for it or is dropped with it (FIFO).
func (s *Sim) heldAtArrival(e *event) bool {
	if len(s.parts) == 0 || e.a == nil {
		return false // no partition, or a local reset that crosses no link
	}
	if e.kind == evSYN && e.idx > 0 {
		return false // a SYN retransmit across a cut is lost, not held (synLost)
	}
	ep, from, to := e.a, e.a.owner.id, e.b.owner.id
	if ep.partAbort != 0 && (e.kind == evDeliver || e.kind == evFIN) {
		s.tracef("net", trace.FmtConnDROPRetxGivenUp, ep.conn, segName(e.kind), from, to)
		return true
	}
	heal, cut := s.cut(from, to, s.now)
	switch {
	case e.retx && s.stillOff(ep.owner):
		s.retxLost(e)
	case e.retx && (ep.reset || ep.rstSent || ep.owner.poweredOff):
		s.retxPurged(e)
	case e.retx && s.now < ep.retxAt:
		s.repush(ep.retxAt, e) // the chain's resend due before was lost: wait for the next one
	case e.retx && ep.retxN > 0 && s.now-ep.retxFrom >= int64(s.partDropBudget()):
		s.retxLost(e) // the budget is spent, checked before the resend (tcp_write_timeout)
	case e.retx && cut:
		s.partDropTick(e)
	case e.retx:
		return false // the resend gets through; it never waits on heldTo (what raised it past e is behind e)
	case cut && s.cfg.Net.PartitionDrops && e.kind == evDeliver && !ep.synWait:
		s.repush(s.partDrop(e, "partition, in flight"), e)
	case cut && e.held >= maxHeld:
		s.tracef("net", trace.FmtConnDROPHeldByPartitions, ep.conn, segName(e.kind), from, to, e.held)
	case cut:
		e.held++
		t := heal + int64(s.cfg.Net.MinLat)
		if t > ep.heldTo {
			ep.heldTo = t
		}
		// A FIN carries no progress (sendFIN's rule): like a send-time FIN
		// hold, an in-flight FIN re-hold raises heldTo (a later segment of
		// the direction waits behind it) but stamps no clear floor.
		if e.kind != evFIN {
			ep.noteCut(ep.heldTo)
		}
		s.tracef("net", trace.FmtHeldInFlight, segName(e.kind), from, to, time.Duration(heal))
		s.repush(t, e)
	case s.now < ep.heldTo:
		s.tracef("net", trace.FmtHeldBehindInFlight, segName(e.kind), from, to, time.Duration(ep.heldTo))
		ep.noteCut(ep.heldTo)
		s.repush(ep.heldTo, e)
	default:
		return false
	}
	return true
}

func (s *Sim) dial(n *node, addr string) (int32, uint32) {
	l := s.lis[addr]
	var target, tport int
	if _, err := fmt.Sscanf(addr, "n%d:", &target); err != nil || target < 0 || target >= len(s.nodes) {
		return 0, errnoINVAL
	}
	fmt.Sscanf(addr, "n%d:%d", &target, &tport)
	_, cut := s.cut(n.id, target, s.now)
	if s.cfg.Net.SYNReturn {
		cut = s.cutEither(n.id, target)
	}
	if (l == nil || l.dead) && !cut && !s.nodes[target].poweredOff {
		// Simplification: an unpartitioned dial to a closed port fails
		// synchronously (real TCP would take one RTT). Across a partition
		// the SYN is held and the refusal happens on arrival; with
		// SYNReturn a cut return path counts too, and the refusal comes
		// once its RST can get back (synLost).
		s.tracef(n.name, trace.FmtDialRefused, guestStr(addr))
		return 0, errnoCONNREFUSED
	}
	s.connID++
	cid := s.connID
	c := &endpoint{owner: n, conn: cid, synWait: true}
	c.lport, _ = s.ephemeral(n) // 0 when every port is taken (only sock_name reads it)
	srv := &endpoint{owner: s.nodes[target], conn: cid, listening: l, lport: tport}
	c.peer, srv.peer = srv, c
	fd := n.alloc(&fdEntry{ep: c})
	at, held, dropped := s.latency(n.id, target, "SYN")
	c.lastAt = at
	if held {
		c.noteCut(at)
	}
	s.tracef(n.name, trace.FmtDialConn, guestStr(addr), cid, fd, time.Duration(at))
	s.push(at, &event{kind: evSYN, a: c, b: srv, l: l, addr: addr, cid: cid, dropped: dropped})
	return fd, 0
}

func (s *Sim) synArrive(e *event) {
	l, c, srv, cid := e.l, e.a, e.b, e.cid
	if !c.prober {
		if cur := s.lis[e.addr]; cur != nil {
			l = cur // a restarted node may have re-listened
			srv.owner, srv.listening = l.owner, l
		}
		if s.synLost(e) {
			return
		}
	}
	// No aborted client here: only a resend (partDrop, under !synWait)
	// aborts a socket, so c cannot be aborted before this line.
	c.synWait = false
	if c.prober {
		if s.deadProberSYN(e, 0) {
			s.dropProberSYN(c)
			return
		}
		l.queue = append(l.queue, srv)
		s.probeArrive(c, l)
		cid = c.conn
	} else {
		if l == nil || l.dead || l.owner.state == stDead {
			s.tracef("net", trace.FmtConnRefusedAtArrival, cid)
			s.deliverRST(c)
			return
		}
		l.queue = append(l.queue, srv)
	}
	s.tracef("net", trace.FmtConnSYNArrived, cid, l.key)
}

func (s *Sim) send(ep *endpoint, data []byte) {
	p := ep.peer
	if ep.halfOpen {
		s.halfOpenWrite(ep, len(data)) // the peer vanished: nothing is sent
		return
	}
	if ep.lost {
		// A segment of this direction was dropped: TCP delivers in order,
		// so nothing after the hole reaches the peer, only the reset does.
		return
	}
	if s.cfg.Net.PartitionDrops && !ep.synWait {
		if _, cut := s.cut(ep.owner.id, p.owner.id, s.now); cut {
			buf := append([]byte(nil), data...)
			e := &event{kind: evDeliver, a: ep, b: p, buf: buf, h: fnv(buf)}
			s.push(s.partDrop(e, "partition"), e)
			return
		}
	}
	op := s.armSeg()
	if op >= 0 && s.armHalfOpen(ep, op) {
		s.cutHalfOpen(ep, op, len(data))
		return
	}
	if s.armNet(op, FNetLoss, s.cfg.Net.LossProb > 0 && s.netLossRng.Float64() < s.cfg.Net.LossProb, ep.owner.id) {
		s.tracef("net", trace.FmtConnLOSTReset, ep.conn, len(data), ep.owner.id, p.owner.id, s.cfg.Net.RTO)
		ep.lost = true
		s.push(s.now+int64(s.cfg.Net.RTO), &event{kind: evReset, a: ep, b: p})
		return
	}
	at, held, dropped := s.latencyOp(ep.owner.id, p.owner.id, "seg", op)
	if at < ep.lastAt {
		at = ep.lastAt // TCP is FIFO per direction
	}
	ep.lastAt = at
	if held {
		// The cut fixed this arrival: the heal floor, or the FIFO tail
		// behind an earlier held segment of the same direction.
		ep.noteCut(at)
	}
	buf := append([]byte(nil), data...)
	h := fnv(buf)
	if s.armNet(op, FNetReset, s.cfg.Net.ResetProb > 0 && s.netResetRng.Float64() < s.cfg.Net.ResetProb, ep.owner.id) {
		s.tracef("net", trace.FmtConnRESETFault, ep.conn)
		s.push(at, &event{kind: evReset, a: ep, b: p})
		return
	}
	s.push(at, &event{kind: evDeliver, a: ep, b: p, buf: buf, h: h, dropped: dropped})
}

func (s *Sim) sendFIN(ep *endpoint) {
	if ep.wrShut {
		return
	}
	if ep.halfOpen {
		// The peer vanished: the FIN crosses no live path and draws nothing,
		// yet it stays unacknowledged, so the retransmit chain starts as it
		// would at the cut (FIN_WAIT_1 runs tcp_retries2, no keepalive). A
		// close sets closed first (closeFIN, closeLinux): no chain for it.
		ep.wrShut = true
		s.armRetrans(ep)
		return
	}
	if ep.lost {
		return
	}
	ep.wrShut = true
	p := ep.peer
	// A FIN carries no progress: a hold on it is not stamped (noteCut),
	// it would only lengthen the clear time.
	at, _, dropped := s.latency(ep.owner.id, p.owner.id, "FIN")
	if at < ep.lastAt {
		at = ep.lastAt
	}
	ep.lastAt = at
	s.push(at, &event{kind: evFIN, a: ep, b: p, dropped: dropped})
}

func (s *Sim) sendRST(ep *endpoint) {
	ep.closed, ep.rstSent = true, true
	if ep.halfOpen {
		return // the peer vanished: the RST crosses no live path
	}
	p := ep.peer
	at := s.now + int64(s.cfg.Net.MinLat)
	if at < ep.lastAt {
		at = ep.lastAt
	}
	s.push(at, &event{kind: evRST, a: ep, b: p})
}

// closeLinux closes ep as Linux's __tcp_close does (CloseLinux): RST when
// its receive buffer holds data the process never read (RFC 2525 2.17),
// else FIN; nothing when the connection is already reset.
func (s *Sim) closeLinux(ep *endpoint) {
	switch {
	case ep.reset || ep.closed:
	case len(ep.rbuf) > 0:
		s.tracef("net", trace.FmtConnCloseRST, ep.conn, ep.owner.name, len(ep.rbuf))
		s.sendRST(ep)
	default:
		s.tracef("net", trace.FmtConnCloseFIN, ep.conn, ep.owner.name)
		s.closeFIN(ep)
	}
	ep.closed = true
}

// closeFIN closes ep with a FIN (the default close). closed is set before
// sendFIN, so a half-open end's FIN arms no retransmit chain: the socket is
// gone, and a chain ends at a close.
func (s *Sim) closeFIN(ep *endpoint) {
	ep.closed = true
	s.sendFIN(ep)
}

// rstDataAfterClose answers a segment from to that reached the closed
// socket or dead node by (CloseLinux) with RST to its sender after MinLat:
// a kernel resets data for a socket that is gone or no longer reads. Like
// sendRST, the RST is ordered after what the closed side still has in
// flight on the same path (its data and FIN), so the peer reads that, then
// the reset.
func (s *Sim) rstDataAfterClose(to, closed *endpoint) {
	if to.reset || to.closed {
		return
	}
	s.tracef("net", trace.FmtConnDataAfterClose, to.conn, to.owner.name)
	at := s.now + int64(s.cfg.Net.MinLat)
	if at < closed.lastAt {
		at = closed.lastAt
	}
	s.push(at, &event{kind: evRST, a: closed, b: to})
}

// partDrop is PartitionDrops' loss of data segment e (sent by e.a) to a
// cut at s.now, at send (why "partition") or in flight ("partition, in
// flight"). It marks e as a resend and returns when it is due: the chain's
// next resend if the sender has one running (Linux resends only the head
// of its queue; the rest follows its ACK), else s.now + RTO, which starts a
// chain whose budget counts from this drop, not from e's first send. The
// caller queues e there (push for a new segment, repush to keep an
// in-flight one's seq). The sender's later segments wait behind it
// (lastAt for new ones, heldTo for those in flight), so FIFO holds whether
// the resend is delivered or given up (retxLost). A resend arrives when it
// is due, not one latency after it.
func (s *Sim) partDrop(e *event, why string) int64 {
	ep := e.a
	// The DROP line keeps its pre-resend text: coverage and shard count it.
	s.tracef("net", trace.FmtConnDROP, ep.conn, len(e.buf), ep.owner.id, e.b.owner.id, why)
	e.retx = true
	if ep.retxAt > s.now {
		s.tracef("net", trace.FmtConnResendBehindChain, ep.conn, len(e.buf), ep.owner.id, e.b.owner.id, time.Duration(ep.retxAt))
		return ep.retxAt
	}
	t := s.now + int64(s.partDropRTO())
	s.tracef("net", trace.FmtConnResendRTO, ep.conn, len(e.buf), ep.owner.id, e.b.owner.id, time.Duration(t))
	ep.retxFrom, ep.retxN = s.now, 0
	s.partDropDue(ep, t)
	return t
}

// partDropDue sets ep's chain to its next resend at t and keeps the
// sender's later segments behind it.
func (s *Sim) partDropDue(ep *endpoint, t int64) {
	ep.retxAt = t
	ep.heldTo = max(ep.heldTo, t)
	ep.lastAt = max(ep.lastAt, t)
	ep.noteCut(t)
}

// partDropBudget is the resend budget from a chain's first drop:
// PartDropGiveUp, else Linux's tcp_retries2 timeout.
func (s *Sim) partDropBudget() time.Duration {
	if g := s.cfg.Net.PartDropGiveUp; g > 0 {
		return g
	}
	return tcpRetransTimeout
}

// partDropRTO is the RTO a resend chain starts from: NetConfig.RTO, else
// (0) Linux's floor tcpRTOMin. A zero RTO would put every resend at its
// drop instant and the backoff (0 doubled) there too, so a chain on a cut
// path would re-fire at one virtual instant until the wall deadline.
func (s *Sim) partDropRTO() time.Duration {
	if r := s.cfg.Net.RTO; r > 0 {
		return r
	}
	return tcpRTOMin
}

// partDropTick handles resend e, the head of its sender's chain, lost to
// a cut at its due time with budget left, as Linux's tcp_retransmit_timer:
// the next resend is due one RTO later, the RTO doubling per lost resend
// up to tcpRTOMax and, with PartDropGiveUp, clamped to the budget's end
// (tcp_clamp_rto_to_user_timeout; one jiffy, 1 ms at HZ=1000, once it is
// past). The rest of the chain follows it there.
func (s *Sim) partDropTick(e *event) {
	ep := e.a
	ep.retxN++
	wait := partDropWait(s.partDropRTO(), ep.retxN)
	if g := s.cfg.Net.PartDropGiveUp; g > 0 {
		wait = min(wait, max(time.Duration(ep.retxFrom-s.now)+g, time.Millisecond))
	}
	t := s.now + int64(wait)
	s.tracef("net", trace.FmtConnResendBackoff, ep.conn, len(e.buf), ep.owner.id, e.b.owner.id, time.Duration(t), ep.retxN)
	s.partDropDue(ep, t)
	s.repush(t, e)
}

// partDropWait is the RTO after k lost resends: rto doubled k times,
// capped at tcpRTOMax (tcp_retransmit_timer's icsk_rto << 1).
func partDropWait(rto time.Duration, k int) time.Duration {
	for ; k > 0 && rto < tcpRTOMax; k-- {
		rto *= 2
	}
	return min(rto, tcpRTOMax)
}

// retxLost handles PartitionDrops resend e when its sender gives up: the
// budget is spent (partDropBudget), or its host is powered off (which
// resends nothing). Its socket is reset and gone from now on (partAbort),
// and its later segments are dropped (heldAtArrival).
func (s *Sim) retxLost(e *event) {
	ep := e.a
	s.tracef("net", trace.FmtConnDROPRetxPartition, ep.conn, len(e.buf), ep.owner.id, e.b.owner.id, ep.owner.name)
	ep.lost, ep.partAbort = true, s.now
	s.deliverRST(ep)
}

// retxPurged drops PartitionDrops retransmit e because its sender's
// socket is gone before it was due: reset (an RST reached it, or a local
// reset), aborted with an RST (sendRST: a close with unread data, a kill),
// or its host lost power since (poweredOff of its incarnation; a restart
// does not bring the socket back). Linux purges the write queue on a reset
// or abort (tcp_write_queue_purge) and a powered-off kernel sends nothing,
// so the data is never resent. As after a give-up, nothing the socket sent
// behind it is delivered (partAbort; the receiver would only hold it out
// of order behind the hole).
func (s *Sim) retxPurged(e *event) {
	ep := e.a
	s.tracef("net", trace.FmtConnDROPRetxGone, ep.conn, len(e.buf), ep.owner.id, e.b.owner.id, ep.owner.name)
	ep.lost, ep.partAbort = true, s.now
}

// aborted reports whether ep's socket is gone at s.now because a
// PartitionDrops retransmit gave up (retxLost). Its process may
// have died since: the kernel has no socket either way (a powered-off host
// is rstAborted's and silentDeliver's case).
func (s *Sim) aborted(ep *endpoint) bool {
	return ep.partAbort != 0 && s.now >= ep.partAbort
}

// rstAborted handles a segment (what: "data" or "FIN") from `to` that
// reached the aborted socket `gone`, in every close mode. Its host's kernel
// has no such socket and answers RST after MinLat [C5]. When that RST cannot
// come back, because gone's host is powered off or gone->to is cut now, the
// segment goes unacked and to's retransmit chain runs (armRetrans,
// fireTimer): each retransmit that reaches an up host over an open path is
// answered with an RST, and the chain gives up with ETIMEDOUT
// tcpRetransTimeout after this segment. Every segment that arrives is
// answered on its own, as by a kernel; the first RST resets to.
func (s *Sim) rstAborted(to, gone *endpoint, what string) {
	if s.stillOff(gone.owner) {
		s.tracef("net", trace.FmtConnAbortedPowerOff, to.conn, what, gone.owner.name)
		s.armRetrans(to)
		return
	}
	if _, cut := s.cut(gone.owner.id, to.owner.id, s.now); cut {
		s.tracef("net", trace.FmtConnAbortedRSTLost, to.conn, what, to.owner.name)
		s.armRetrans(to)
		return
	}
	at := s.now + int64(s.cfg.Net.MinLat)
	s.tracef("net", trace.FmtConnAbortedRSTAt, to.conn, what, to.owner.name, time.Duration(at))
	s.push(at, &event{kind: evRST, a: gone, b: to})
}

func (s *Sim) deliverRST(p *endpoint) {
	if p.reset || p.closed {
		return
	}
	p.reset = true
	// Linux tcp_reset: in CLOSE_WAIT (the peer's FIN already arrived) the
	// error is EPIPE, not ECONNRESET (claim C9), and reads still end in EOF.
	p.rstPipe = s.cfg.Net.Close == CloseLinux && p.eof
	s.tracef("net", trace.FmtConnRSTTo, p.conn, p.owner.name)
	if p.prober {
		s.probeReset(p)
	}
}

func (s *Sim) closeListener(l *listener) {
	l.dead = true
	if s.lis[l.key] == l {
		delete(s.lis, l.key)
	}
	for _, ep := range l.queue {
		s.sendRST(ep)
	}
	l.queue = nil
}
