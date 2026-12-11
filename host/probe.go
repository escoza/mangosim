package host

import (
	"container/heap"
	"time"

	"go.escoza.com/mangosim/trace"
)

// probeRunCap is the maximum number of silent probers drawn in one run
// (drawn outcomes only; an explicit plan injects what it lists).
const probeRunCap = 4

// probePort returns the prober's remote port for its 0-based index in the
// run, counting down from 65535 so it never touches node.nextPort or
// collides with guest dials (which count up from udpEphemera).
func probePort(n int) int {
	return 65535 - n%16384
}

// armAccept numbers a guest (non-prober) accepted connection inside the arm
// window (arm stream 5, FNetProbe), draws the prober coin on netProbeStream,
// and opens a silent prober to l on a hit (subject to the per-listener and
// per-run caps for drawn outcomes; a plan injects what it lists). The
// FNetProbe fault and its FmtConnProbeOpen trace line are recorded only once
// the prober's SYN reaches l (probeArrive); a planned prober that never
// delivers its SYN is recorded in armState.untaken (probeUntaken).
func (s *Sim) armAccept(l *listener) {
	st := s.arm
	if st == nil || !st.armed {
		return
	}
	op := st.accepts
	st.accepts++
	a := s.cfg.Arm
	drawn := a.ProbeProb > 0 && st.probeRng.Float64() < a.ProbeProb
	if st.plan != nil {
		if !st.plan[armKey{5, op, FNetProbe}] {
			return
		}
	} else {
		if !drawn || st.probes >= probeRunCap || st.hasLiveProber(l) {
			return
		}
	}
	s.openProber(l, op)
}

// hasLiveProber reports whether l already has a live silent prober.
func (st *armState) hasLiveProber(l *listener) bool {
	for _, c := range st.probers {
		if c.peer.listening == l && !c.closed && !c.reset && !c.wrShut && c.owner.state != stDead {
			return true
		}
	}
	return false
}

// openProber schedules one host-side silent-prober TCP connection to l at
// s.now + Net.MinLat, with no netRng draw and no arm stream 1, 3 or 4 count.
// op is the triggering guest accept's arm stream 5 index. Connection ID,
// remote port, armState.probes, Result.OpFaults and trace lines are deferred
// to probeArrive so an untaken prober leaves no simulator or trace state.
func (s *Sim) openProber(l *listener, op int) {
	n := l.owner
	c := &endpoint{owner: n, prober: true, synWait: true, proberOp: op}
	srv := &endpoint{owner: n, listening: l, lport: l.port}
	c.peer, srv.peer = srv, c
	s.arm.probers = append(s.arm.probers, c)
	at := s.now + int64(s.cfg.Net.MinLat)
	c.lastAt = at
	s.push(at, &event{kind: evSYN, a: c, b: srv, l: l, addr: l.key})
}

// deadProberSYN reports whether queued prober SYN e can no longer be delivered
// (cancelled on window Off, listener closed/dead, owner dead, drawn run cap
// reached, or due past stop).
func (s *Sim) deadProberSYN(e *event, stop int64) bool {
	c, l := e.a, e.l
	if c.closed || l == nil || l.dead || l.owner.state == stDead {
		return true
	}
	if s.arm != nil && s.arm.plan == nil && s.arm.probes >= probeRunCap {
		return true
	}
	return stop > 0 && e.at > stop
}

// dropProberSYN silently cancels pending prober c whose SYN cannot be
// delivered, settling it as untaken without allocating a connID/port or
// writing any trace line.
func (s *Sim) dropProberSYN(c *endpoint) {
	c.synWait = false
	c.closed, c.wrShut = true, true
	s.probeUntaken(c)
}

// pruneDeadProbers pops dead pending prober SYNs from the head of s.evq before
// Sim.loop reads s.evq[0].at or advances virtual time.
func (s *Sim) pruneDeadProbers(stop int64) {
	for len(s.evq) > 0 && s.evq[0].kind == evSYN && s.evq[0].a.prober && s.deadProberSYN(s.evq[0], stop) {
		e := heap.Pop(&s.evq).(*event)
		s.dropProberSYN(e.a)
	}
}

// probeArrive allocates the connection ID and remote port, records the
// injected FNetProbe fault, and traces FmtConnProbeOpen once prober c's SYN
// is delivered to listener l's accept queue.
func (s *Sim) probeArrive(c *endpoint, l *listener) {
	if c.proberSettled {
		return
	}
	c.proberSettled = true
	s.connID++
	c.conn, c.peer.conn = s.connID, s.connID
	c.lport = probePort(s.arm.probes)
	s.arm.probes++
	s.armRecord(FNetProbe, c.proberOp, c.owner.id)
	s.tracef("net", trace.FmtConnProbeOpen, c.conn, l.key, time.Duration(s.now))
}

// probeUntaken settles a prober whose SYN never reached its listener
// (cancelled on window Off, refused at arrival, or still in flight at run
// end). Under an explicit plan, it appends the plan's FNetProbe event to
// armState.untaken (Result.PlanUntaken). Idempotent once settled.
func (s *Sim) probeUntaken(c *endpoint) {
	if c.proberSettled {
		return
	}
	c.proberSettled = true
	if s.arm != nil && s.arm.plan != nil {
		s.arm.untaken = append(s.arm.untaken, s.planEvent(c.proberOp, FNetProbe, c.owner.id))
	}
}

// finishProbers settles any prober whose SYN was still in flight when the
// simulation ended (for example, StopAt or guest exit without Arm.Off).
func (s *Sim) finishProbers() {
	if s.arm == nil {
		return
	}
	for _, c := range s.arm.probers {
		if !c.proberSettled {
			s.probeUntaken(c)
		}
	}
}

// probeDeliver discards data the server wrote to prober p and traces the
// first discard only so memory and trace size stay bounded.
func (s *Sim) probeDeliver(p *endpoint, n int) {
	if !p.proberData {
		p.proberData = true
		s.tracef("net", trace.FmtConnProbeDiscard, p.conn, n)
	}
}

// probeClose ends prober c and traces why. When c's SYN has not arrived yet
// (c.synWait), it settles the prober as untaken silently (no trace line, no
// FIN); when its owner is already dead (stDead), no FIN is pushed; otherwise
// it pushes FIN at +MinLat (no latency/arm draw). Idempotent once closed or
// reset.
func (s *Sim) probeClose(c *endpoint, why string) {
	if c.closed || c.reset || c.wrShut {
		return
	}
	c.closed, c.wrShut = true, true
	if c.synWait {
		s.probeUntaken(c)
		return
	}
	s.tracef("net", trace.FmtConnProbeClose, c.conn, why)
	if c.owner.state == stDead {
		return
	}
	if s.cfg.Net.Close == CloseLinux && len(c.rbuf) > 0 {
		s.sendRST(c)
		return
	}
	at := s.now + int64(s.cfg.Net.MinLat)
	if at < c.lastAt {
		at = c.lastAt
	}
	c.lastAt = at
	s.push(at, &event{kind: evFIN, a: c, b: c.peer})
}

// probeReset records that a server RST ended prober c.
func (s *Sim) probeReset(c *endpoint) {
	c.closed = true
	s.tracef("net", trace.FmtConnProbeClose, c.conn, "server RST")
}

// closeProbers closes every live prober when the arm window closes (Off).
func (s *Sim) closeProbers() {
	if s.arm == nil {
		return
	}
	for _, c := range s.arm.probers {
		if c.owner.state != stDead {
			s.probeClose(c, "window off")
		}
	}
}
