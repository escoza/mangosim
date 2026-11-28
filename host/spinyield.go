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
// missed (TestSpinYieldFastpathImports).
var noSpinCount = func() map[string]bool {
	m := map[string]bool{"poll_oneoff": true, "proc_exit": true}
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

// HostWaitError is a snapshot refused because Node is parked in a host wait
// (Tag subDisk: an fsync; subSpin: a SpinYield wait), not in poll_oneoff: a
// restored guest would resume at the wrong point.
type HostWaitError struct {
	Node string // trace name of the parked node
	Tag  uint8  // sub tag of the wait: subDisk or subSpin
}

func (e *HostWaitError) Error() string {
	if e.Tag == subDisk {
		return fmt.Sprintf("snapshot: %s is waiting on an fsync", e.Node)
	}
	return fmt.Sprintf("snapshot: %s is waiting in a host wait (spinyield)", e.Node)
}
