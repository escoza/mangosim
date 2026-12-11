package host

import "go.escoza.com/mangosim/trace"

// The half-open connection fault (FNetHalfOpen, Arm.HalfOpenProb): an
// established connection whose peer vanished with no FIN or RST reaching
// this end (a crashed or wedged peer host, an expired NAT or conntrack
// entry, a silent blackhole; RFC 9293 3.5.2). Unlike net-probe's silent
// prober it is a guest connection cut mid-run, and unlike a silent power
// loss the peer node is alive: its kernel would answer a probe with RST, so
// fireTimer skips that answer for a half-open endpoint (nettime.go).

// halfOpenRunCap is the maximum number of connections the draw cuts
// half-open in one run (drawn outcomes only; an explicit plan injects what
// it lists): a client that times out on the cut connection and retries on a
// new one gets through, so a handler the first one leaked is what stays.
const halfOpenRunCap = 1

// armHalfOpen decides whether segment op, which the established guest
// endpoint ep sends next, makes its connection half-open: the plan's
// outcome when there is a plan, else the draw's (Arm.HalfOpenProb, one coin
// from netHalfOpenStream) under the per-run cap. It draws nothing before
// the window opens (op < 0), for a connection whose SYN has not arrived,
// for a prober's end, or for a connection already half-open; when a plan
// schedules FNetHalfOpen on such an ineligible op, the event is recorded in
// armState.untaken (Result.PlanUntaken, like FDiskENOSPC) rather than
// silently dropped. A drawn cut counts against the cap here; a segment the
// cap refuses is sent as normal.
func (s *Sim) armHalfOpen(ep *endpoint, op int) bool {
	st := s.arm
	if op < 0 {
		return false
	}
	if ep.synWait || ep.prober || ep.peer.prober || ep.halfOpen {
		if st.plan != nil && st.plan[armKey{1, op, FNetHalfOpen}] {
			st.untaken = append(st.untaken, s.planEvent(op, FNetHalfOpen, ep.owner.id))
		}
		return false
	}
	a := s.cfg.Arm
	drawn := a.HalfOpenProb > 0 && st.halfOpenRng.Float64() < a.HalfOpenProb
	if st.plan != nil {
		return st.plan[armKey{1, op, FNetHalfOpen}]
	}
	if !drawn || st.halfOpens >= halfOpenRunCap {
		return false
	}
	st.halfOpens++
	return true
}

// cutHalfOpen makes the connection of endpoint ep half-open at s.now,
// cutting segment op (n bytes) ep was sending: the segment is dropped with
// no latency draw, and nothing is delivered in either direction from now on
// (send, sendFIN, sendRST and the arrival checks of event.go). ep, which
// just transmitted unacknowledged data, starts the tcp_retries2 retransmit
// chain, and so does its peer when the cut leaves data or a FIN of its own
// unacknowledged (unackedGiveUp): Linux runs no keepalive while data is
// unacknowledged. An idle peer starts the keepalive chain instead (skipped
// with KeepAlive < 0 or on an inactive peer; the peer's later write or
// FIN starts the retransmit chain, halfOpenWrite and sendFIN, which ends
// it, fireTimer). A chain ends its socket with ETIMEDOUT (FmtConnTimeout),
// or earlier at a close, a reset or a dead owner. Nothing heals a half-open
// connection at the window's Off.
func (s *Sim) cutHalfOpen(ep *endpoint, op, n int) {
	p := ep.peer
	s.armRecord(FNetHalfOpen, op, ep.owner.id)
	ep.halfOpen, p.halfOpen = true, true
	ep.halfOpenAt, p.halfOpenAt = s.now, s.now
	s.tracef("net", trace.FmtConnHalfOpen, ep.conn, n, ep.owner.id, p.owner.id, op)
	if giveUp, ok := s.unackedGiveUp(ep); ok {
		s.armRetransUntil(ep, giveUp)
	} else {
		s.armRetrans(ep)
	}
	if giveUp, ok := s.unackedGiveUp(p); ok {
		s.armRetransUntil(p, giveUp)
	} else if p.pending == 0 && s.cfg.Net.KeepAlive >= 0 && !p.closed && !p.reset && p.owner.state != stDead {
		s.push(s.now+int64(s.keepAliveStep()), &event{kind: evTimer, b: p, idx: timerKeepAlive, cid: 1})
	}
}

// unackedGiveUp reports whether endpoint x has data or a FIN that the cut
// at s.now leaves unacknowledged, and when its retransmit chain gives up:
// a PartitionDrops resend chain keeps its budget from its first drop
// (retxFrom, partDropBudget, as retxLost would), whether its resend is due
// later (retxAt > now) or due now and still queued (a retx event in s.evq:
// Sim.loop pops one event per step, so a cut can run between two events of
// the same instant); any other segment, FIN or
// fault reset x sent that is still queued (a net-loss end's pending reset,
// a net-reset segment, data in flight or held; fire drops each once the
// connection is half-open) counts tcpRetransTimeout from the cut. ok false
// = x is idle. It only reads s.evq, so the queue's order is unchanged.
func (s *Sim) unackedGiveUp(x *endpoint) (giveUp int64, ok bool) {
	if x.retxAt > s.now {
		return x.retxFrom + int64(s.partDropBudget()), true
	}
	queued := false
	for _, e := range s.evq {
		switch {
		case e.a != x:
		case e.retx:
			// x's resend is due at s.now (retxAt == now) and has not popped
			// yet: the chain is live, so its budget still counts from retxFrom.
			return x.retxFrom + int64(s.partDropBudget()), true
		case e.kind == evDeliver || e.kind == evFIN || e.kind == evReset:
			queued = true
		}
	}
	if queued {
		return s.now + int64(tcpRetransTimeout), true
	}
	return 0, false
}

// halfOpenWrite is send for a half-open endpoint: the bytes reach no peer,
// yet the write counts as sent (fd_write returns len, and ETIMEDOUT once the
// retransmit chain gives up). The chain starts unless one runs; the first
// discard is traced, the later ones are silent.
func (s *Sim) halfOpenWrite(ep *endpoint, n int) {
	s.armRetrans(ep)
	if !ep.halfOpenData {
		ep.halfOpenData = true
		s.tracef("net", trace.FmtConnHalfOpenDiscard, ep.conn, n, ep.owner.name)
	}
}
