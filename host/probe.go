package host

import (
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
// per-run caps for drawn outcomes; a plan injects what it lists).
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
	s.armRecord(FNetProbe, op, l.owner.id)
	s.openProber(l)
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

// openProber opens one host-side silent-prober TCP connection to l at
// s.now + Net.MinLat, with no netRng draw and no arm stream 1, 3 or 4 count.
func (s *Sim) openProber(l *listener) {
	s.connID++
	cid := s.connID
	n := l.owner
	c := &endpoint{owner: n, conn: cid, prober: true, synWait: true, lport: probePort(s.arm.probes)}
	srv := &endpoint{owner: n, conn: cid, listening: l, lport: l.port}
	c.peer, srv.peer = srv, c
	s.arm.probes++
	s.arm.probers = append(s.arm.probers, c)
	at := s.now + int64(s.cfg.Net.MinLat)
	c.lastAt = at
	s.tracef("net", trace.FmtConnProbeOpen, cid, l.key, time.Duration(at))
	s.push(at, &event{kind: evSYN, a: c, b: srv, l: l, addr: l.key, cid: cid})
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
// (c.synWait) or its owner is already dead (stDead), no FIN is pushed;
// otherwise it pushes FIN at +MinLat (no latency/arm draw). Idempotent once
// closed or reset.
func (s *Sim) probeClose(c *endpoint, why string) {
	if c.closed || c.reset || c.wrShut {
		return
	}
	c.closed, c.wrShut = true, true
	s.tracef("net", trace.FmtConnProbeClose, c.conn, why)
	if c.synWait || c.owner.state == stDead {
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
