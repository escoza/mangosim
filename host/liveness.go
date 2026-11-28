package host

import (
	"container/heap"
	"errors"
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"time"

	"go.escoza.com/mangosim/trace"
)

// The liveness phase (K5). At
// virtual time At a quorum "core" of the servers, plus every non-server
// node (the client), is healed: no partition separates two core members any
// more, dead core nodes restart, paused core nodes resume, slow-disk and
// persistent disk-fault windows on core disks end, the core disks' error
// rates drop to 0 and the network's loss rates drop to 0. Every fault that
// touches a non-core server becomes permanent: its partition, pause, slow
// disk or disk-fault window runs to StopAt and a pending restart is
// cancelled. Faults that would start after At on a core node are dropped;
// those on a non-core node still fire and are permanent too. A checker then
// requires the core to make progress in [At, At+Bound] (checker, K5 PR 2),
// where At is replaced by the clear time when a core link still carried a
// partition-imposed arrival floor at At (LIVENESS clear, liveClear below).
//
// Off (Config.Liveness nil and no Plan.Liveness) nothing here runs: no
// event, no stream, no trace line. On, the only draw is the core, from its
// own PCG (Seed, livenessStream), never a Sim stream, and Plan.Liveness.Core
// pins it in plans. Every state edit happens in one event handler at one
// virtual instant, in a fixed order (partitions by index, then kills and
// restarts, pauses, slow disks, disk faults, rates, then the pending fault
// events by time).

// LivenessSpec is a liveness phase: its time, its progress bound and its
// core. It is Config.Liveness, Plan.Liveness and Header.Liveness.
type LivenessSpec struct {
	At    Dur   `json:"at"`             // virtual time the phase starts; > 0
	Bound Dur   `json:"bound"`          // virtual time the core has to make progress after At; > 0
	Core  []int `json:"core,omitempty"` // core server ids, sorted; nil = drawn from (Seed, livenessStream)
}

// livenessState is a run's resolved liveness phase.
type livenessState struct {
	spec  LivenessSpec // resolved: Core set
	core  []bool       // per node id: true = in the core (core servers and every non-server node)
	fired bool         // true once the phase started (fireLiveness ran)
}

// inCore reports whether node id is in the core of a phase that has started;
// false before it (or with no phase).
func (l *livenessState) inCore(id int) bool {
	return l != nil && l.fired && id >= 0 && id < len(l.core) && l.core[id]
}

// held reports whether node id is a non-core node of a phase that has
// started: its faults are permanent.
func (l *livenessState) held(id int) bool {
	return l != nil && l.fired && id >= 0 && id < len(l.core) && !l.core[id]
}

// livenessQuorum is the core size for servers servers: a majority.
func livenessQuorum(servers int) int { return servers/2 + 1 }

// drawLivenessCore draws a quorum of servers servers from the PCG (seed,
// livenessStream): a dedicated stream no Sim consumer uses, so the draw
// moves nothing else. Sorted.
func drawLivenessCore(seed uint64, servers int) []int {
	r := rand.New(rand.NewPCG(seed, livenessStream))
	core := r.Perm(servers)[:livenessQuorum(servers)]
	sort.Ints(core)
	return core
}

// livenessServers is cfg's server count with the Run defaults applied.
func (cfg Config) livenessServers() int {
	if cfg.Servers > 0 {
		return cfg.Servers
	}
	if cfg.Nodes > 0 {
		return cfg.Nodes
	}
	return 3
}

// ResolveLiveness is the liveness phase a run of cfg executes, with its core:
// Plan.Liveness when the plan has one (the plan is the record), else
// Config.Liveness; a nil Core is drawn. nil when there is no phase.
func ResolveLiveness(cfg Config) *LivenessSpec {
	spec := cfg.Liveness
	if cfg.Plan != nil && cfg.Plan.Liveness != nil {
		spec = cfg.Plan.Liveness
	}
	if spec == nil {
		return nil
	}
	l := *spec
	l.Core = append([]int(nil), spec.Core...)
	if spec.Core == nil {
		l.Core = drawLivenessCore(cfg.Seed, cfg.livenessServers())
	}
	return &l
}

// checkLiveness validates the liveness phase against cfg before the run.
func (cfg Config) checkLiveness() error {
	spec := cfg.Liveness
	if cfg.Plan != nil && cfg.Plan.Liveness != nil {
		spec = cfg.Plan.Liveness
	}
	if spec == nil {
		return nil
	}
	if cfg.Branch != nil {
		return errors.New("host: the liveness phase does not combine with a branch re-seed (-branch)")
	}
	if cfg.Arm != nil {
		return errors.New("host: the liveness phase does not combine with Config.Arm (disarming would undo the heal)")
	}
	if spec.At <= 0 || spec.Bound <= 0 {
		return fmt.Errorf("host: liveness phase at %v bound %v: both must be > 0", spec.At, spec.Bound)
	}
	if end := spec.At + spec.Bound; cfg.StopAt > 0 && end.D() > cfg.StopAt {
		return fmt.Errorf("host: liveness phase ends at %v, after the stop time %v", end, cfg.StopAt)
	}
	if spec.Core == nil {
		return nil
	}
	srv := cfg.livenessServers()
	if len(spec.Core) < livenessQuorum(srv) || len(spec.Core) > srv {
		return fmt.Errorf("host: liveness core %v: want %d to %d of %d servers", spec.Core, livenessQuorum(srv), srv, srv)
	}
	seen := map[int]bool{}
	for _, id := range spec.Core {
		if id < 0 || id >= srv || seen[id] {
			return fmt.Errorf("host: liveness core %v: want distinct server ids in 0..%d", spec.Core, srv-1)
		}
		seen[id] = true
	}
	return nil
}

// scheduleLiveness pushes the phase's event, after every fault event already
// scheduled at the same instant (the heap is stable by push order).
func (s *Sim) scheduleLiveness() {
	spec := ResolveLiveness(s.cfg)
	if spec == nil {
		return
	}
	l := &livenessState{spec: *spec, core: make([]bool, s.cfg.Nodes)}
	for id := s.cfg.Servers; id < s.cfg.Nodes; id++ {
		l.core[id] = true // non-server nodes (the client) are never faulted
	}
	for _, id := range spec.Core {
		l.core[id] = true
	}
	s.live = l
	s.push(int64(spec.At), &event{kind: evLiveness})
}

// fireLiveness starts the phase (the evLiveness event).
func (s *Sim) fireLiveness() {
	l := s.live
	l.fired = true
	stop := int64(s.cfg.StopAt)
	var names, clients []string
	for id, in := range l.core {
		switch {
		case in && id < s.cfg.Servers:
			names = append(names, fmt.Sprintf("n%d", id))
		case in:
			clients = append(clients, fmt.Sprintf("n%d", id))
		}
	}
	client := ""
	if len(clients) > 0 {
		client = " client=" + strings.Join(clients, ",")
	}
	s.tracef("sim", trace.FmtLivenessCore, strings.Join(names, ","), client, l.spec.At, l.spec.Bound)
	for i := range s.parts {
		if p := &s.parts[i]; len(p.Side) > 0 && int64(p.To) > s.now {
			s.livePartition(i, p)
		}
	}
	for id := 0; id < s.cfg.Servers; id++ {
		// A core node whose kill is deferred past an fsync (killPending)
		// dies after the phase starts: its restart is held until then
		// (fire, dieKilled).
		if n := s.nodes[id]; l.core[id] && (n.state == stDead || n.killPending) {
			s.tracef("sim", trace.FmtLivenessRestart, id)
			s.push(s.now, &event{kind: evRestart, idx: id})
		}
	}
	for id := 0; id < s.cfg.Servers; id++ {
		n := s.nodes[id]
		switch {
		case n.paused <= s.now:
		case l.core[id]:
			n.paused = s.now
			s.tracef("sim", trace.FmtLivenessUnpause, id)
		default:
			n.paused = stop
			s.tracef("sim", trace.FmtLivenessHoldPause, id, time.Duration(stop))
		}
	}
	for i, end := range s.dfw.slowEnd {
		if end <= s.now {
			continue
		}
		if nd := s.cfg.SlowDisks[i].Node; l.core[nd] {
			s.dfw.slowEnd[i] = s.now
			s.tracef("sim", trace.FmtLivenessEndSlowDisk, i, nd)
		} else {
			s.dfw.slowEnd[i] = stop
			s.tracef("sim", trace.FmtLivenessHoldSlowDisk, i, nd, time.Duration(stop))
		}
	}
	for i, end := range s.dfw.slowIOEnd {
		if end <= s.now {
			continue
		}
		if nd := s.cfg.SlowIOs[i].Node; l.core[nd] {
			s.dfw.slowIOEnd[i] = s.now
			s.tracef("sim", trace.FmtLivenessEndSlowIO, i, nd)
		} else {
			s.dfw.slowIOEnd[i] = stop
			s.tracef("sim", trace.FmtLivenessHoldSlowIO, i, nd, time.Duration(stop))
		}
	}
	for i, f := range s.cfg.DiskFaults {
		open := i < len(s.dfw.dfOpen) && s.dfw.dfOpen[i]
		if f.Kind == FBadRange {
			open = i < len(s.dfw.dfIno) && s.dfw.dfIno[i] != 0
		}
		if open && l.core[f.Node] {
			s.tracef("sim", trace.FmtLivenessEnd, f.Kind, i, f.Node)
			s.fireDisk(i, false)
		}
	}
	for id, d := range s.disks {
		if id < len(l.core) && l.core[id] {
			m := d.Mode()
			m.EIOProb, m.ENOSPCProb, m.LostFsyncProb = 0, 0, 0
			d.SetMode(m) // a zero rate draws no coin (disk.SetMode)
		}
	}
	s.cfg.Net.DropProb, s.cfg.Net.ResetProb, s.cfg.Net.LossProb = 0, 0, 0
	s.liveClear()
	s.livePending()
}

// LivenessClearLine is the trace line liveClear emits: the bound the checker
// counts (checker/liveness.go) starts at its time, not at At, when present.
// Exported so the checker's marker cannot drift from the emitter.
const LivenessClearLine = "LIVENESS clear at %v (core links clear)"

// liveClear traces when the core can really talk after the heal: the latest
// arrival floor a partition still imposes on a core-to-core direction at At
// (endpoint.cutTo: a segment held to the old heal at send or in flight, or a
// -partdrop resend still due). The sim keeps scheduling exactly as before
// (fireLiveness moved no queued event), so the window [At, At+Bound] can hold
// core traffic that cannot land before clear: the checker learns it from this
// line. Read-only: no draw, no schedule edit (R11, R12). Endpoints that are
// gone (reset, RST sent, a -partdrop give-up) carry no progress either way,
// and neither does a direction whose peer endpoint is gone: a dead or
// powered-off core node is restarted by the phase as a fresh incarnation with
// new connections, and a peer that left its owner's fd table (it died, or
// closed the socket) receives nothing on the old one. Nothing is traced when
// clear == At, so a phase whose core links carry no pending floor is
// byte-identical to a run without the addition.
func (s *Sim) liveClear() {
	l := s.live
	clear := int64(l.spec.At)
	for id, in := range l.core { // slice order: node id ascending
		if !in || id >= len(s.nodes) {
			continue
		}
		fds := make([]int, 0, len(s.nodes[id].fds))
		for fd := range s.nodes[id].fds {
			fds = append(fds, int(fd))
		}
		sort.Ints(fds)
		for _, fd := range fds {
			ep := s.nodes[id].fds[int32(fd)].ep
			if ep == nil || ep.peer == nil || ep.peer.owner == nil {
				continue
			}
			if ep.reset || ep.rstSent || ep.partAbort != 0 {
				continue
			}
			p := ep.peer.owner
			if !l.inCore(p.id) {
				continue // a direction to a non-core node is cut for good
			}
			if p.state == stDead || p.poweredOff || !epPeerLive(p, ep.peer) {
				continue // the peer endpoint is gone: no progress rides on it
			}
			// Only a floor still in the future counts: one already landed by
			// At is noise, whatever raised it.
			if ep.cutTo > clear && ep.cutTo > s.now {
				clear = ep.cutTo
			}
		}
	}
	if clear > int64(l.spec.At) {
		// The literal, not the const: every tracef format is one (the
		// tracef tables of host and checker parse it). LivenessClearLine
		// pins the spelling, and TestLivenessClearLineReadByChecker fails
		// if it and this line drift apart.
		s.tracef("sim", trace.FmtLivenessClear, time.Duration(clear))
	}
}

// epPeerLive reports whether ep, the receiving end of a direction, can still
// receive: it is one of n's open sockets, or it sits in a live listener's
// queue still waiting to be accepted (a held SYN delays exactly that
// connection). releaseFDs empties the table of a dying node and a close(2)
// removes the socket's own entry, so an endpoint outside both receives
// nothing from now on: an accepted server end its owner closed keeps its
// listener (sockAccept never clears listening) but has left the queue and the
// fd table, so only a reset can still answer on it. Queued-ness is read as
// !ep.accepted, not by scanning l.queue: sockAccept is the only pop and sets
// the flag for good, and synArrive only ever appends fresh ends, so an
// accepted end never re-enters a queue and the flag says everything the scan
// would, in O(1).
func epPeerLive(n *node, ep *endpoint) bool {
	if ep.listening != nil && !ep.listening.dead && !ep.accepted {
		return true
	}
	for _, e := range n.fds {
		if e.ep == ep {
			return true
		}
	}
	return false
}

// livePartition rewrites partition i, open at At or starting later: the core
// members leave its Side, so it separates no two core members; the non-core
// servers left on it stay cut off until StopAt. A partition whose Side was
// all core ends now (or, starting later, never starts). Traffic already
// queued to arrive at the old To is re-held at arrival (heldAtArrival), so
// the hold is silent from now on.
func (s *Sim) livePartition(i int, p *Partition) {
	var side []int
	for _, id := range p.Side {
		if !s.live.inCore(id) {
			side = append(side, id)
		}
	}
	stop := s.cfg.StopAt
	switch {
	case len(side) == 0 && int64(p.From) > s.now:
		p.To = p.From
		s.tracef("sim", trace.FmtLivenessDropPartition, i, p.Side)
	case len(side) == 0:
		p.To = time.Duration(s.now)
		s.tracef("sim", trace.FmtLivenessHealPartition, i, p.Side)
	case len(side) < len(p.Side):
		s.tracef("sim", trace.FmtLivenessHealHold, i, p.Side, side, stop)
		p.Side, p.To = side, stop
	default:
		p.To = stop
		s.tracef("sim", trace.FmtLivenessHoldPartition, i, p.Side, stop)
	}
}

// liveIsolate applies the phase to a leader isolation resolved after it
// started (fireIsolate): it is a partition starting now.
func (s *Sim) liveIsolate(p *Partition) {
	if s.live == nil || !s.live.fired || len(p.Side) == 0 {
		return
	}
	for i := range s.parts {
		if &s.parts[i] == p {
			s.livePartition(i, p)
		}
	}
}

// livePending edits the pending fault events: a kill, pause, clock step,
// slow disk, slow io or disk fault of a core node is dropped; a restart of a
// non-core node is cancelled (it stays dead), and the end of a non-core
// disk-fault window is dropped (the state stays on). A later pause, slow disk
// or slow io of a non-core node lasts to StopAt. Dropped events are traced by
// time.
func (s *Sim) livePending() {
	l := s.live
	stop := s.cfg.StopAt
	s.cfg.Pauses = append([]Pause(nil), s.cfg.Pauses...) // edited below; Config's slices are the caller's
	s.cfg.SlowDisks = append([]SlowDisk(nil), s.cfg.SlowDisks...)
	s.cfg.SlowIOs = append([]SlowIO(nil), s.cfg.SlowIOs...)
	var kept evHeap
	var gone []*event
	for _, e := range s.evq {
		node, drop := -1, false
		switch e.kind {
		case evKill:
			drop = l.core[e.idx]
		case evRestart:
			drop = !l.core[e.idx]
		case evPause:
			node = s.cfg.Pauses[e.idx].Node
			if drop = l.core[node]; !drop {
				s.cfg.Pauses[e.idx].Dur = stop - time.Duration(e.at)
			}
		case evClock:
			node = s.cfg.ClockSteps[e.idx].Node
			drop = l.core[node]
		case evSlow:
			node = s.cfg.SlowDisks[e.idx].Node
			if drop = l.core[node]; !drop {
				s.cfg.SlowDisks[e.idx].Dur = stop - time.Duration(e.at)
			}
		case evSlowIO:
			node = s.cfg.SlowIOs[e.idx].Node
			if drop = l.core[node]; !drop {
				s.cfg.SlowIOs[e.idx].Dur = stop - time.Duration(e.at)
			}
		case evDisk:
			node = s.cfg.DiskFaults[e.idx].Node
			drop = l.core[node]
		case evDiskEnd:
			node = s.cfg.DiskFaults[e.idx].Node
			drop = !l.core[node]
		}
		if drop {
			gone = append(gone, e)
		} else {
			kept = append(kept, e)
		}
	}
	if len(gone) == 0 {
		return
	}
	s.evq = kept
	heap.Init(&s.evq) // (at, seq) is a total order, so the pop order of the rest is unchanged
	sort.Slice(gone, func(i, j int) bool { return evHeap(gone).Less(i, j) })
	for _, e := range gone {
		what := map[evKind]string{evKill: "drop kill", evRestart: "cancel restart", evPause: "drop pause", evClock: "drop clock-step", evSlow: "drop slow-disk", evSlowIO: "drop slow-io"}[e.kind]
		node := e.idx
		switch e.kind {
		case evPause:
			node = s.cfg.Pauses[e.idx].Node
		case evClock:
			node = s.cfg.ClockSteps[e.idx].Node
		case evSlow:
			node = s.cfg.SlowDisks[e.idx].Node
		case evSlowIO:
			node = s.cfg.SlowIOs[e.idx].Node
		case evDisk:
			node, what = s.cfg.DiskFaults[e.idx].Node, "drop "+s.cfg.DiskFaults[e.idx].Kind
		case evDiskEnd:
			node, what = s.cfg.DiskFaults[e.idx].Node, "hold "+s.cfg.DiskFaults[e.idx].Kind
		}
		s.tracef("sim", trace.FmtLivenessPending, what, node, time.Duration(e.at))
	}
}
