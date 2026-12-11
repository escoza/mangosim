package host

import (
	"fmt"
	"time"

	"go.escoza.com/mangosim/trace"
)

// Linux and Go TCP timing, in virtual time (D11 of the plan document).
// The values are constants, not knobs: the only one a run can
// change is NetConfig.KeepAlive. The claim ids refer to the research notes.
const (
	// tcpSynTimeout is how long a connect to a silent host takes to fail:
	// tcp_syn_retries=6 with tcp_syn_linear_timeouts=4 gives SYN RTOs of
	// 1, 1, 1, 1, 1, 2, 4 s plus the last wait, 131 s in all [C34, C140].
	tcpSynTimeout = 131 * time.Second
	// tcpRetransTimeout is when TCP gives up on unacked data:
	// tcp_retries2=15 with the RTO doubling from 200 ms to its 120 s cap.
	// The kernel docs call it a lower bound [C15, C16].
	tcpRetransTimeout = 924600 * time.Millisecond
	// tcpRTOMin and tcpRTOMax bound the data retransmit timeout: 200 ms,
	// doubling up to 120 s [C16, C47].
	tcpRTOMin = 200 * time.Millisecond
	tcpRTOMax = 120 * time.Second
	// tcpSynRTO is a SYN's retransmit timeout before any RTT sample [C47, C48].
	tcpSynRTO = time.Second
	// Go's net.Dialer and ListenConfig default (Go 1.23+): keepalive idle
	// 15 s, then 9 probes 15 s apart, so a dead peer is noticed 150 s after
	// the last activity on an idle connection [C30, C151].
	goKeepAliveIdle     = 15 * time.Second
	goKeepAliveInterval = 15 * time.Second
	goKeepAliveCount    = 9
)

// goKeepAlive is the time to ETIMEDOUT of an idle connection to a silent
// peer under Go's defaults (NetConfig.KeepAlive 0).
const goKeepAlive = goKeepAliveIdle + goKeepAliveCount*goKeepAliveInterval

// The timers are chains of waits, one evTimer (or, for a SYN, one evSYN) per
// wait: each wait but the last ends in a send (a retransmit or a probe) that
// a restarted host answers at once; the last ends in the give-up.
const (
	// synTries is the number of SYN sends: the first and 10 retransmits;
	// their synWait sum is tcpSynTimeout.
	synTries = 11
	// retransTries is the number of sends of unacked data: the first and
	// tcp_retries2=15 retransmits; their retransWait sum is tcpRetransTimeout.
	retransTries = 16
	// keepAliveTicks is the number of keepalive waits: the idle time and
	// goKeepAliveCount intervals, a probe at the end of each but the last.
	keepAliveTicks = goKeepAliveCount + 1
)

// synWait is the wait after the k-th send of a SYN (k = 0 is the first):
// tcpSynRTO for the first send and the 4 linear retransmits, then doubling:
// 1, 1, 1, 1, 1, 2, 4, ... s [C34, C140].
func synWait(k int) time.Duration {
	if k < 5 {
		return tcpSynRTO
	}
	return tcpSynRTO << (k - 4)
}

// retransWait is the wait after the k-th send of a data segment (k = 0 is
// the first): tcpRTOMin doubling, capped at tcpRTOMax [C15, C16].
func retransWait(k int) time.Duration {
	if k >= 10 {
		return tcpRTOMax // tcpRTOMin<<10 is past the cap (and the shift stays small)
	}
	return min(tcpRTOMin<<k, tcpRTOMax)
}

// keepAliveStep is the wait between keepalive ticks: Go's idle time and
// interval are equal, so a KeepAlive of d (the time to ETIMEDOUT) probes
// every d/keepAliveTicks; the default is 15 s.
func (s *Sim) keepAliveStep() time.Duration {
	ka := s.cfg.Net.KeepAlive
	if ka == 0 {
		ka = goKeepAlive
	}
	return ka / keepAliveTicks
}

// PowerLossMode selects what a power loss does to the network (NetConfig.PowerLoss).
type PowerLossMode uint8

const (
	// PowerLossReset: a power loss is a kill on the network, every connection
	// is reset (ClosePosixSim) or closed (CloseLinux) as the node goes down.
	PowerLossReset PowerLossMode = iota
	// PowerLossSilent: a powered-off host sends nothing [C7, C141]. Peers see
	// no FIN or RST: reads block until the guest's deadline or the keepalive
	// (NetConfig.KeepAlive) returns ETIMEDOUT; a write succeeds locally and
	// the connection fails with ETIMEDOUT tcpRetransTimeout after the first
	// segment that went unanswered; a dial to the host fails with ETIMEDOUT
	// after tcpSynTimeout. After the host restarts, its kernel answers the
	// next retransmit, keepalive probe or SYN retransmit at once: RST, or a
	// connect if the new incarnation listens again [C5]. A plain kill is
	// unchanged.
	PowerLossSilent
)

func (m PowerLossMode) String() string {
	switch m {
	case PowerLossReset:
		return "reset"
	case PowerLossSilent:
		return "silent"
	}
	return fmt.Sprintf("PowerLossMode(%d)", uint8(m))
}

// ParsePowerLoss parses a PowerLossMode name ("reset", "silent").
func ParsePowerLoss(s string) (PowerLossMode, error) {
	for m := PowerLossReset; m <= PowerLossSilent; m++ {
		if s == m.String() {
			return m, nil
		}
	}
	return 0, fmt.Errorf("unknown power-loss mode %q (reset, silent)", s)
}

func (m PowerLossMode) MarshalText() ([]byte, error) { return []byte(m.String()), nil }

func (m *PowerLossMode) UnmarshalText(b []byte) error {
	v, err := ParsePowerLoss(string(b))
	if err == nil {
		*m = v
	}
	return err
}

// checkNet validates the D11 options: an unknown mode, a KeepAlive below -1,
// a KeepAlive without PowerLossSilent or a PartDropGiveUp without
// PartitionDrops (where nothing reads it), a negative PartDropGiveUp, or a
// negative RTO (a resend due before its drop) is an error, not a silent
// default.
func checkNet(c NetConfig) error {
	if c.PowerLoss > PowerLossSilent {
		return fmt.Errorf("unknown power-loss mode %d", uint8(c.PowerLoss))
	}
	if c.KeepAlive < -1 {
		return fmt.Errorf("net keepalive %v: want 0 (Go default), -1 (never) or a positive duration", c.KeepAlive)
	}
	if c.KeepAlive != 0 && c.PowerLoss != PowerLossSilent {
		return fmt.Errorf("net keepalive %v needs power-loss mode silent (the reset mode resets the peers at once)", c.KeepAlive)
	}
	if c.RTO < 0 {
		return fmt.Errorf("net rto %v: want 0 or a positive duration", c.RTO)
	}
	if c.PartDropGiveUp < 0 || c.PartDropGiveUp != 0 && !c.PartitionDrops {
		return fmt.Errorf("net partdrop give-up %v: want 0 (Linux tcp_retries2) or a positive duration with partition drops on", c.PartDropGiveUp)
	}
	return nil
}

// Timer kinds of an evTimer event (event.idx).
const (
	timerKeepAlive = iota // a keepalive tick of an idle socket whose peer is powered off or half-open
	timerRetrans          // a retransmit tick of data sent to a powered-off host
	timerSYN              // the give-up after the last SYN retransmit
)

// stillOff reports whether the host of o (a node or child process of any
// incarnation) is powered off now: its current incarnation lost power and
// has not restarted. A host that restarted and lost power again is off
// too: a segment for an older incarnation's socket gets no answer either
// (a restart makes a new node, whose poweredOff starts false).
func (s *Sim) stillOff(o *node) bool {
	return s.nodes[o.id].poweredOff
}

// silentRelease is releaseFDs for a power loss under PowerLossSilent: the
// node sends nothing. Its endpoints are closed, its listeners vanish without
// an RST for the queued connections, and each surviving peer gets a
// keepalive chain instead.
func (s *Sim) silentRelease(n *node, fds []int32) {
	n.poweredOff = true
	for _, fd := range fds {
		e := n.fds[fd]
		switch {
		case e.l != nil:
			s.closeListenerSilent(e.l)
		case e.u != nil:
			s.closeUDP(e.u)
		case e.p != nil:
			e.p.close()
		case e.f != nil:
			n.closeFile(e.f)
		case e.ep != nil:
			s.silentClose(e.ep)
		}
	}
}

// silentClose closes ep without a segment and starts its peer's keepalive
// chain. The idle time counts from the power loss (the chain is armed once;
// the peer's later reads and writes do not restart it).
func (s *Sim) silentClose(ep *endpoint) {
	ep.closed = true
	p := ep.peer
	if p == nil || p.closed || p.reset || p.owner.state == stDead {
		return // the peer is gone too (power-loss-all): nobody to time out
	}
	if p.prober {
		p.closed = true
		return
	}
	if s.cfg.Net.KeepAlive < 0 {
		return
	}
	s.push(s.now+int64(s.keepAliveStep()), &event{kind: evTimer, b: p, idx: timerKeepAlive, cid: 1})
}

// closeListenerSilent is closeListener for a host that lost power: the
// connections waiting in the accept queue get no RST; their clients (which
// saw a connect succeed) are left to the keepalive.
func (s *Sim) closeListenerSilent(l *listener) {
	l.dead = true
	if s.lis[l.key] == l {
		delete(s.lis, l.key)
	}
	for _, ep := range l.queue {
		s.silentClose(ep)
	}
	l.queue = nil
}

// silentDeliver handles a segment that reaches a socket of a node that lost
// power (the node field poweredOff, which only a Silent power loss sets), or
// of an older incarnation of a host that is off now: the socket's own node
// may have been crashed, not powered off, and the host lost power in a later
// incarnation. It reports whether it handled the segment. Off now: the
// segment is lost and the sender's retransmit chain starts. Restarted: the
// new incarnation has no such socket and answers RST [C5].
func (s *Sim) silentDeliver(from, to *endpoint) bool {
	if !to.owner.poweredOff && !s.stillOff(to.owner) {
		return false
	}
	if s.stillOff(to.owner) {
		s.armRetrans(from)
	} else {
		s.rstDataAfterClose(from, to)
	}
	return true
}

// armRetrans starts ep's retransmit chain unless one runs or ep is already
// inactive (timed out, closed, reset, or its owner is dead): the give-up
// deadline (ep.pending) is tcpRetransTimeout after the first segment that
// reached the dead host; later segments queue behind it and do not move it.
// The sim has no ACKs and a powered-off host never answers, so nothing
// clears pending: the chain ends in an RST (restart) or the give-up.
func (s *Sim) armRetrans(ep *endpoint) {
	s.armRetransUntil(ep, s.now+int64(tcpRetransTimeout))
}

// armRetransUntil is armRetrans with the give-up deadline giveUp, virtual
// ns: a chain whose budget counts from before now (cutHalfOpen) gives up at
// its first tick at or past giveUp.
func (s *Sim) armRetransUntil(ep *endpoint, giveUp int64) {
	if ep.pending != 0 || ep.timedOut || ep.closed || ep.reset || ep.owner.state == stDead {
		return
	}
	ep.pending = giveUp
	s.push(s.now+int64(retransWait(0)), &event{kind: evTimer, b: ep, idx: timerRetrans, cid: 1})
}

// fireTimer handles an evTimer event: tick e.cid of the chain of kind
// e.idx on endpoint e.b. A chain stops by the state of the endpoint (reset,
// closed, timed out), never by removing an event from the queue.
func (s *Sim) fireTimer(e *event) {
	ep, k := e.b, e.cid
	if ep.timedOut || ep.reset || ep.closed || ep.owner.state == stDead {
		return
	}
	var next time.Duration // the wait to the next tick; 0 = this tick gives up
	switch e.idx {
	case timerKeepAlive:
		if ep.pending != 0 {
			return // unacked data: Linux runs the keepalive timer on an idle connection only
		}
		if k < keepAliveTicks {
			next = s.keepAliveStep()
		}
	case timerRetrans:
		if s.now < ep.pending {
			next = retransWait(k)
		}
	}
	what := [...]string{timerKeepAlive: "keepalive", timerRetrans: "retransmit", timerSYN: "SYN"}[e.idx]
	if next == 0 {
		// The give-up: nothing was sent in the last wait, so even a host
		// that is back by now has not answered.
		ep.timedOut = true
		s.tracef("net", trace.FmtConnTimeout, ep.conn, what, ep.owner.name)
		return
	}
	// A half-open endpoint's peer node is up but its connection state is
	// gone for good (halfopen.go): no kernel answers the probe, so the chain
	// runs on, across a partition too.
	if !ep.halfOpen && !s.stillOff(ep.peer.owner) {
		if s.cutEither(ep.owner.id, ep.peer.owner.id) {
			// Like a SYN retransmit (synLost), a probe or
			// retransmit across a partition is lost: the restarted
			// kernel never sees it, or its RST never comes back.
			s.tracef("net", trace.FmtConnLostToPartition, ep.conn, what, k)
		} else {
			// The probe or retransmit reaches a kernel with no such
			// socket, which answers RST [C5]: the host restarted, or
			// (PartitionDrops) the socket was aborted (rstAborted).
			from := "restarted "
			if ep.peer.owner == s.nodes[ep.peer.owner.id] {
				from = "aborted socket at "
			}
			s.tracef("net", trace.FmtConnAnsweredByRST, ep.conn, what, from, ep.peer.owner.name)
			s.push(s.now+int64(s.cfg.Net.MinLat), &event{kind: evRST, b: ep})
			return
		}
	}
	s.push(s.now+int64(next), &event{kind: evTimer, b: ep, idx: e.idx, cid: k + 1})
}

// cutEither reports whether a partition cuts traffic between nodes a and b
// now in either direction: a probe needs both its way out and its answer.
func (s *Sim) cutEither(a, b int) bool {
	_, ab := s.cut(a, b, s.now)
	_, ba := s.cut(b, a, s.now)
	return ab || ba
}

// synLost handles send e.idx of a SYN that is lost, and reports whether it
// handled the SYN. The client retransmits a lost SYN after synWait (a new
// evSYN, which synArrive handles like the first) or, after the last one,
// gives up with ETIMEDOUT tcpSynTimeout after the first [C34, C140]. A
// retransmit is not sent once the client endpoint is closed, reset or its
// node is dead (Linux sends nothing after a close in SYN_SENT; the first SYN
// is already on the wire when dial returns). The three causes, in order:
//   - a retransmit across a cut forward path is lost (simnet holds only the
//     first SYN, in latency);
//   - a SYN that reaches a powered-off host is lost (a restarted host answers
//     the next one); tested before the return path, so a power-loss run's
//     trace does not depend on it;
//   - with NetConfig.SYNReturn only, a SYN whose answer (the SYN-ACK, or a
//     closed port's RST) would cross a cut return path is lost, the first
//     send included: Linux completes neither connect nor accept until a
//     retransmit finds both directions open (the server queues a child for
//     accept only on the final ACK).
func (s *Sim) synLost(e *event) bool {
	c, srv := e.a, e.b
	if e.idx > 0 {
		if c.closed || c.reset || c.owner.state == stDead {
			why := "closed"
			if c.reset {
				why = "reset"
			} else if c.owner.state == stDead {
				why = "dead"
			}
			s.tracef("net", trace.FmtConnSYNRetxStopped, c.conn, c.owner.name, why)
			return true
		}
		if _, cut := s.cut(c.owner.id, srv.owner.id, s.now); cut {
			s.tracef("net", trace.FmtConnSYNLostPartition, c.conn, e.idx+1)
			s.retrySYN(e)
			return true
		}
	}
	if s.stillOff(srv.owner) {
		s.tracef("net", trace.FmtConnSYNPoweredOffLost, c.conn, srv.owner.name, e.idx+1)
		s.retrySYN(e)
		return true
	}
	if _, cut := s.cut(srv.owner.id, c.owner.id, s.now); cut && s.cfg.Net.SYNReturn {
		s.tracef("net", trace.FmtConnSYNACKLostPartition, c.conn, e.idx+1)
		s.retrySYN(e)
		return true
	}
	c.syn = 0 // connect or refusal: the held segments go to the server
	return false
}

// retrySYN schedules the send after the lost SYN e: the next retransmit or,
// after the last one, the give-up. Segments the client sends meanwhile
// wait for it (c.syn, behindSYN).
func (s *Sim) retrySYN(e *event) {
	c := e.a
	at := s.now + int64(synWait(e.idx))
	c.syn = at
	if e.idx+1 < synTries {
		r := *e
		r.idx++
		// This chain stops by its own rule at the send (closed, reset or
		// dead client, synLost): the retry is not the dropped send's
		// retransmit, which a power loss cancels (dropPendingRetransmits).
		r.dropped = false
		s.push(at, &r)
		return
	}
	s.push(at, &event{kind: evTimer, b: c, idx: timerSYN})
}

// behindSYN handles a segment (evDeliver, evFIN) of client e.a while its SYN
// is lost (e.a.syn != 0): Linux queues data written in SYN_SENT and sends it
// after the SYN-ACK, so the segment is re-pushed at the next SYN send, after
// that SYN's event (pushed first), and reaches the server only once the SYN
// connects. It is dropped once the connect failed or the client closed (Linux
// purges the queue). It reports whether it handled the segment.
func (s *Sim) behindSYN(e *event) bool {
	c := e.a
	if c.syn == 0 {
		return false
	}
	// c.owner.state != stDead is a guard, not a reachable case: a kill or
	// power loss resets or closes every connection the node owns first
	// (releaseFDs, node.go kill and dieKilled) and only then sets stDead,
	// so a client whose SYN is lost arrives here already c.reset. Kept so a
	// connection that ever slipped past that teardown drops its queued
	// segments, like the closed and reset cases, instead of re-pushing them
	// at a SYN a dead node can never send.
	if !c.closed && !c.reset && !c.timedOut && c.owner.state != stDead {
		r := *e
		s.push(c.syn, &r)
	}
	return true
}
