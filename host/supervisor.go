package host

import (
	"fmt"
	"time"

	"go.escoza.com/mangosim/trace"
)

// The supervisor restart: a server
// whose main guest exits by itself with a failure code (not 0, not 137) is
// restarted Delay later as incarnation inc+1, as systemd Restart=on-failure
// restarts a crashed service, at most Max times per server: over the whole
// run while Interval is 0, else inside one fixed window of Interval virtual
// time: the first counted exit opens the window at its own time, an exit
// strictly after begin+Interval opens a new one, and an exit exactly at
// begin+Interval is still inside the old window (supAllow cites systemd's
// ratelimit_below for that boundary, and names the two deviations from
// systemd's StartLimitIntervalSec/StartLimitBurst), so a server that keeps
// failing to start through a long fault window is not given up on for the
// rest of the run. A host kill or
// power loss is not a self-exit (its own RestartAt or the liveness phase
// covers it), a clean exit is a shutdown, a forked child process is not the
// service, and the client is never restarted.
//
// Off (Config.Supervisor nil and no Plan.Supervisor) nothing here runs: no
// event, no stream, no trace line, and Sim.sup.supervised stays nil. On, there is
// no draw at all: the delay is fixed, and the restart is the plan's own
// evRestart event carrying the exited incarnation (event.supInc). It spawns
// inc+1 only if that incarnation is still the node's latest and still dead
// when it fires: a plan restart inside the delay makes it a no-op, so it
// never doubles a kill's restart, never undoes a later incarnation's
// permanent kill or power loss, and never restarts a later incarnation's
// exit that superviseExit did not take (its budget spent).

// SupervisorSpec is the supervisor restart policy. It is Config.Supervisor,
// Plan.Supervisor and Header.Supervisor.
type SupervisorSpec struct {
	Delay Dur `json:"delay"` // virtual time from the exit to the restart; >= 0
	Max   int `json:"max"`   // supervised exits (SUPERVISOR lines, restarts scheduled) per server, all incarnations counted; > 0
	// Interval is the fixed window Max is counted in (named for systemd's
	// StartLimitIntervalSec; see supAllow for the boundary rule and the
	// deviations): the first counted exit opens the window at its own
	// time, an exit strictly after begin+Interval opens a new one. 0 = one
	// window over the whole run (Max per run, the rule before the window).
	Interval Dur `json:"interval,omitempty"` // virtual time; 0 = Max per run, not per window
}

// checkSupervisorSpec rejects a policy a run cannot execute. A function, not
// a method, so SupervisorSpec stays a plain data struct (B1, B4).
func checkSupervisorSpec(sp *SupervisorSpec) error {
	if sp.Max <= 0 || sp.Delay < 0 || sp.Interval < 0 {
		return fmt.Errorf("host: supervisor delay %v max %d interval %v: want delay >= 0, max > 0 and interval >= 0", sp.Delay, sp.Max, sp.Interval)
	}
	return nil
}

// ResolveSupervisor is the supervisor policy a run of cfg executes:
// Plan.Supervisor when the plan has one (the plan is the record), else
// Config.Supervisor; a copy, nil when off.
func ResolveSupervisor(cfg Config) *SupervisorSpec {
	spec := cfg.Supervisor
	if cfg.Plan != nil && cfg.Plan.Supervisor != nil {
		spec = cfg.Plan.Supervisor
	}
	if spec == nil {
		return nil
	}
	sp := *spec
	return &sp
}

// checkSupervisor validates the policy the run executes before the run.
func (cfg Config) checkSupervisor() error {
	if sp := ResolveSupervisor(cfg); sp != nil {
		return checkSupervisorSpec(sp)
	}
	return nil
}

// initSupervisor resolves the policy and allocates the per-server restart
// counts (and window starts, when the policy has an Interval); all stay nil
// when off.
func (s *Sim) initSupervisor() {
	if sp := ResolveSupervisor(s.cfg); sp != nil {
		s.sup.sup = sp
		s.sup.supervised = make([]int, s.cfg.Servers)
		if sp.Interval > 0 {
			s.sup.supBegin = make([]int64, s.cfg.Servers)
		}
	}
}

// superviseExit is called by exited for every guest that ends: it schedules
// a restart of n's server if the policy covers this exit.
func (s *Sim) superviseExit(n *node, code uint32) {
	sp := s.sup.sup
	switch {
	case sp == nil, // off
		n.id >= s.cfg.Servers, // the client and other non-server nodes
		n.proc != nil,         // a forked child, not the node's main guest
		n.hostKill,            // a kill, power loss or the run's end: not a self-exit
		code == 0 || code == 137,
		s.live.held(n.id): // non-core once the liveness phase started: livePending ran already
		return
	}
	if !s.supAllow(n.id) { // the budget spent: over the run, or in the window
		return
	}
	// The sim-scope line of a supervised exit (a restart scheduled, not
	// spawned: a plan restart may revive the node first, and the line still
	// spends Max): node, the incarnation that exited, the delay and the
	// exit code. R15: checkers parse it. The format is a Kinds (or disk)
	// constant below, as every host tracef site's is (trace/SPEC.md).
	s.tracef("sim", trace.FmtSupervisorRestart, n.id, n.inc, time.Duration(sp.Delay), code)
	s.push(s.now+int64(sp.Delay), &event{kind: evRestart, idx: n.id, supInc: int32(n.inc) + 1})
}

// supAllow counts node id's supervised exit against Max and reports whether
// it is restarted. With Interval 0 that is the run-wide rule: at most Max
// exits per server over the whole run. With Interval > 0 it is a fixed
// start-rate window: the first counted exit opens the window at its own
// exit time, at most Max fall inside it, and the first exit strictly after
// begin+Interval opens a new window (begin = its time, count 1). Only the
// boundary rule is systemd's, ratelimit_below's (src/basic/ratelimit.c):
// a new window opens when now-begin > interval, never at the exact
// instant, so an exit at exactly begin+Interval is still inside the old
// window. The window itself deviates from systemd's
// StartLimitIntervalSec/StartLimitBurst in two ways, both deliberate sim
// choices: the first window opens at the first counted exit, not at the
// unit's first start, and Max counts restarts, while StartLimitBurst
// counts starts including the first. A refused exit counts nowhere, as in
// systemd: it leaves begin and count alone.
func (s *Sim) supAllow(id int) bool {
	if s.sup.sup.Interval <= 0 {
		if s.sup.supervised[id] >= s.sup.sup.Max {
			return false
		}
		s.sup.supervised[id]++
		return true
	}
	switch {
	case s.sup.supervised[id] == 0, // the first counted exit opens the window
		// strictly after begin+Interval: a new window (the subtraction,
		// not begin+Interval, so the compare cannot overflow the clock)
		s.now-s.sup.supBegin[id] > int64(s.sup.sup.Interval):
		s.sup.supBegin[id], s.sup.supervised[id] = s.now, 1
	case s.sup.supervised[id] >= s.sup.sup.Max: // the window is full
		return false
	default:
		s.sup.supervised[id]++
	}
	return true
}

// supervisedCurrent reports whether restart event e of node n may spawn: a
// plan or liveness restart always may (supInc 0, the fire-time stDead check
// is all it had before), a supervisor restart only while the incarnation
// that exited is still the node's. A later incarnation, spawned by a plan
// restart inside the delay, is not that exit: its own permanent kill, power
// loss or unsupervised exit must leave it dead. The caller checks stDead;
// with the same incarnation dead, the death is that self-exit, because kill
// never changes a dead node's process state (a power loss on a dead node
// crashes its disk, nothing else) and every spawn takes inc+1.
func supervisedCurrent(n *node, e *event) bool {
	return e.supInc == 0 || int(e.supInc)-1 == n.inc
}

// restartHeld reports, when a restart of node id fires, that the node is a
// non-core server of a started liveness phase and must stay dead. It holds
// for every evRestart, not only the supervisor's: a plan restart (Kill
// RestartAt) of a non-core node pending at the phase start was already
// cancelled by livePending, and the phase restarts core nodes only, so today
// only a supervisor restart pushed after the phase started could reach it,
// and superviseExit pushes none. The check is the second line of that guard.
func (s *Sim) restartHeld(id int) bool {
	if !s.live.held(id) {
		return false
	}
	s.tracef("sim", trace.FmtLivenessCancelRestart, id, time.Duration(s.now))
	return true
}
