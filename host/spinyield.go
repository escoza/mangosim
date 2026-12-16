package host

import (
	"fmt"
	"strings"
	"time"

	"github.com/tetratelabs/wazero/api"

	"go.escoza.com/mangosim/fastpath"
	"go.escoza.com/mangosim/trace"
)

// Config.SpinYield: a node that loops
// on non-blocking host calls (a reader that logs every Decode error, forever)
// would otherwise run alone at a frozen virtual time, because the loop
// advances s.now only when every node is blocked. With the knob on, every
// spinYieldAfter host calls without a real block put the node in a host wait
// of SpinYield, so the rest of the cluster runs. Pure CPU spins (no host
// call) are still stopped only by Config.Ctx.

// spinYieldAfter is the number of host calls without a real block after
// which a node blocks in a spin wait. Fixed: a second number to thread
// through every caller would buy nothing a SpinYield value cannot.
const spinYieldAfter = 1024

// SpinYieldMax is the largest Config.SpinYield.
const SpinYieldMax = time.Second

// checkSpinYield validates Config.SpinYield.
func (cfg Config) checkSpinYield() error {
	if cfg.SpinYield < 0 || cfg.SpinYield > SpinYieldMax {
		return fmt.Errorf("host: Config.SpinYield %v: want 0 (off) to %v", cfg.SpinYield, SpinYieldMax)
	}
	return nil
}

// noSpinCount are the imports countSpin skips: poll_oneoff blocks or not by
// itself and resets the count when it does. proc_exit is wazero's and does
// not pass through wrapProf today; it is listed so it never counts. The
// fastpath imports (fastpath.Imports) are pure and never yield
// (fastpath.go), and only a guest built with the overlay calls them, so
// counting them would make the overlay change the trace (fastpath/SPEC.md
// invariant 2). The names come from fastpath.Imports, so a new one cannot be
// missed (TestSpinYieldFastpathImports). leak_settle and leak_report
// (stdoverlay/leak.go) are called by the os.Exit hook even when leak
// checking is off, and cleanup_hold and cleanup_release
// (stdoverlay/cleanup.go) by the testing package of every guest built with
// that set, faults on or off, so counting any of them would make its overlay
// change the trace and virtual clock under SpinYield > 0
// (TestLeakSetStubSpinYieldIdentity, TestCleanupHoldSpinYieldIdentity).
var noSpinCount = func() map[string]bool {
	m := map[string]bool{
		"poll_oneoff":     true,
		"proc_exit":       true,
		"leak_settle":     true,
		"leak_report":     true,
		"cleanup_hold":    true,
		"cleanup_release": true,
		"cleanup_set":     true,
	}
	for _, imp := range fastpath.Imports {
		m[strings.TrimPrefix(imp, ImportModule+".")] = true
	}
	return m
}()

// countSpin is called for every counted host call while SpinYield > 0,
// before the call runs. On the spinYieldAfter-th call since the node last
// blocked it traces "spinyield", restarts the count and blocks in a spin
// wait; the call then proceeds as usual. The count restarts here, not only
// in hostWait, so the spin path does not lean on the fsync path's reset.
func (s *Sim) countSpin(m api.Module) {
	n := s.node(m)
	if n == nil {
		return
	}
	n.spin++
	if n.spin >= spinYieldAfter {
		n.spin = 0
		s.tracef(n.name, trace.FmtSpinyield, s.cfg.SpinYield)
		n.hostWait(subSpin, s.cfg.SpinYield)
	}
}

// inHostWait reports whether n is parked in a host wait (an fsync or spin
// wait) rather than in poll_oneoff, and the wait's tag.
func (n *node) inHostWait() (uint8, bool) {
	for _, sb := range n.subs {
		if sb.tag == subDisk || sb.tag == subSpin {
			return sb.tag, true
		}
	}
	return 0, false
}

// hostWaiting returns the first live node in s.nodes order parked in a host
// wait, and the wait's tag; nil when none is. As starting(), it reads sim
// state only: no draw, no trace line.
func (s *Sim) hostWaiting() (*node, uint8) {
	for _, n := range s.nodes {
		if n.state == stDead {
			continue
		}
		if tag, ok := n.inHostWait(); ok {
			return n, tag
		}
	}
	return nil, 0
}

// deferBranch reports whether a due branch point waits because a node is in
// a host wait (a restored guest can only resume in poll_oneoff). The first
// deferral of the run records its time and waiter; later ones keep them.
func (s *Sim) deferBranch() bool {
	n, tag := s.hostWaiting()
	if n == nil {
		return false
	}
	if s.br.waitNode == "" {
		s.br.waitFrom, s.br.waitNode, s.br.waitTag = s.now, n.name, tag
	}
	return true
}

// waited is the branch point's deferral record as a HostWaitError ending at
// end (virtual ns); nil when no deferral happened. ended marks a run that
// ended with the branch point still deferred.
func (s *Sim) waited(end int64, ended bool) *HostWaitError {
	if s.br.waitNode == "" {
		return nil
	}
	return &HostWaitError{Node: s.br.waitNode, Tag: s.br.waitTag, From: time.Duration(s.br.waitFrom), End: time.Duration(end), ended: ended}
}

// HostWaitError names a node parked in a host wait (Tag subDisk: an fsync
// or other disk latency; subSpin: a SpinYield wait), not in poll_oneoff,
// where a restored guest would resume at the wrong point. The branch point
// waits for such a wait to end: Snapshot.Waited is the record of a branch
// point moved that way, and TakeSnapshot returns it as an error, Is
// ErrNoBranchPoint, when the run ends first. snapshot() returns it bare
// (From and End zero) as its fail-closed guard.
type HostWaitError struct {
	Node  string        // trace name of the first waiting node, in node order
	Tag   uint8         // sub tag of the wait: subDisk or subSpin
	From  time.Duration // virtual time of the first scheduler point the branch point waited at
	End   time.Duration // virtual time the waiting ended: the branch point, or the end of the run
	ended bool          // the run ended before the branch point (Is ErrNoBranchPoint)
}

// Wait is the wait's text without a prefix: "n1.0 is waiting on an fsync".
func (e *HostWaitError) Wait() string {
	if e.Tag == subDisk {
		return e.Node + " is waiting on an fsync"
	}
	return e.Node + " is waiting in a host wait (spinyield)"
}

func (e *HostWaitError) Error() string {
	if e.ended {
		return fmt.Sprintf("%v: %s from %v to the end of the run (%v)", ErrNoBranchPoint, e.Wait(), e.From, e.End)
	}
	return "snapshot: " + e.Wait()
}

// Is makes a run that ended while the branch point waited ErrNoBranchPoint.
func (e *HostWaitError) Is(target error) bool { return e.ended && target == ErrNoBranchPoint }
