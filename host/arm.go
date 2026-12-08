package host

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/trace"
)

// Arm holds a run's per-op faults back until a fault window opens, and
// makes every injected op fault a numbered, replayable plan event (mangosim
// exec's MANGOSIM_FAULTS profiles). Before the window the disks and the network
// run with the Config's own (normally fault-free) knobs; when a guest prints
// a stdout line that starts with On (after an optional test2json ^V frame),
// the host switches to Disk's error and latency rates and Net's fault rates,
// traces "sim faults armed", and from then on counts each fault-eligible
// disk op and each sent segment. The window never opens during process init
// (mangosim exec arms on "=== RUN ", which the testing package prints just
// before it calls the test function).
//
// A disk op that a persistent fault state fails (plan kinds FDiskFull,
// FBadRange, FFSReadonly, FFSShutdown; disk/states.go) never reaches the
// device: it makes no draw and no Hook call, so it is not a fault-eligible
// op, is not counted, and cannot shift the numbering of the op faults
// below. A state and an Arm window can be combined in one run.
//
// Every fault injected after arming is recorded in Result.OpFaults as a
// FaultEvent of an op kind (FDiskEIO, FDiskENOSPC, FNetDrop, FNetReset,
// FNetLoss) with Op, its index among the eligible ops of its stream. A SYN
// or FIN the profile drops is one too (FSYNDrop, FFINDrop), numbered apart
// from the data segments. With
// Ops set, the seeded draws are still made, exactly as without (so an
// unedited plan reproduces its seed's trace byte for byte), but their
// outcomes are discarded and the faults listed in Ops are injected instead:
// removing one removes that fault and nothing else (until the run diverges).
// A plan older than ctlPlanVersion (OpsVersion) decides no SYN or FIN: those
// drop as its seed drew them, as in the run that recorded it.
// A disk pick (Config.DiskPicks, a plan's FDiskPick event) of an armed op
// wins over Ops and over the forced fault (MinDisk): an =ok pick stays OK.
type Arm struct {
	On   string    // stdout prefix that opens the fault window
	Off  string    // if non-empty, a stdout line starting with it closes the window (it reopens on the next On line)
	Disk disk.Mode // EIOProb, ENOSPCProb, LostFsyncProb, FsyncLat, FsyncErr (the window's failed-fsync model)
	Net  NetConfig // MinLat, MaxLat, SlowProb, SlowLat, DropProb, RTO, ResetProb, LossProb
	// Ops, if non-nil, replaces the drawn outcomes with these op faults
	// (only the op kinds are read).
	Ops []FaultEvent
	// OpsVersion is the plan version Ops was read from (Plan.Version), 1 to
	// maxPlanVersion; read only when Ops is set, and refused at any other
	// value there (Config.check). Below ctlPlanVersion the plan decides no
	// SYN or FIN: they drop as the seed draws them, unrecorded.
	OpsVersion int
	// MinDisk and MinNet (MANGOSIM_FAULTS_MIN=1) guarantee a fault in an armed
	// run that does any eligible op of that stream: the first eligible disk
	// op (MinDisk) or the first segment (MinNet) after arming, whichever
	// comes first in the run, is faulted unless a fault was already injected
	// by then. The kind is chosen from Config.Seed alone (no draw from the
	// run's random streams, so the rest of the run is the unforced run's
	// draws). Ignored when Ops is set: a plan already holds the forced fault
	// as an ordinary op fault, and removing it from a plan stays removed.
	MinDisk, MinNet bool
	// ProbeProb is the chance that a guest (non-prober) accept inside the
	// window opens one silent-prober TCP connection to that listener (0 to 1;
	// 0 = off, changes nothing by default). Refused without Arm.On (Config.check).
	ProbeProb float64
}

// Op fault kinds (plan events with an Op index instead of a time window;
// At records when the op happened, for humans only).
const (
	FDiskEIO    = "disk-eio"    // the Op'th fault-eligible disk op after arming fails with EIO (on a file fsync, with the effect disk.Mode.FsyncErr gives it)
	FDiskENOSPC = "disk-enospc" // ... with ENOSPC (a write lands a seeded prefix)
	FNetDrop    = "net-drop"    // the Op'th segment after arming is dropped and retransmitted after RTO (held, then redelivered)
	FNetReset   = "net-reset"   // ... resets its connection
	FNetLoss    = "net-loss"    // ... is lost for good; the connection resets after RTO

	// UDP datagrams are numbered in their own stream (the Op'th datagram sent
	// after arming that passes the partition check), so UDP traffic never
	// shifts TCP segment numbers. A datagram can draw loss, reorder and dup
	// at once; each is its own kind.
	FUDPLoss    = "udp-loss"    // the Op'th datagram is lost (Net.DropProb and Net.LossProb both draw this)
	FUDPReorder = "udp-reorder" // ... skips the per-pair FIFO clamp
	FUDPDup     = "udp-dup"     // ... is delivered twice

	// A control segment is numbered in a stream of its own (segArm), so a
	// SYN or FIN never shifts a data segment's number, and draws only a
	// drop (latencyOp): no loss or reset is drawn for it.
	FSYNDrop = "syn-drop" // the Op'th SYN after arming (dial) is dropped and retransmitted after RTO
	FFINDrop = "fin-drop" // the Op'th FIN after arming (sendFIN) is dropped and retransmitted after RTO

	// A silent prober is numbered in a stream of its own (armAccept, stream 5),
	// counting guest (non-prober) accepts inside the window so it never shifts
	// other op streams and removing a net-probe never shifts later net-probe ops.
	FNetProbe = "net-probe" // after the Op'th guest accept inside the window, open a silent TCP connection to that listener

	// A crash-point is numbered among the crash scope's candidates (the
	// disk calls that change the model, crashscope.go), counted over the
	// run, not after arming: the power loss crash_end applies to the image
	// taken after candidate Op. Recorded where it took effect; honoured
	// under Config.Crash == CrashPlan, matched by Op and node.
	FCrashPoint = "crash-point"
)

// IsOpFault reports whether kind is an op fault kind (an opKinds row).
func IsOpFault(kind string) bool { return opRow(kind) != nil }

// armState is the per-run state of Config.Arm.
type armState struct {
	armed    bool            // the window is open now
	at       int64           // virtual ns the window first opened
	diskOps  int             // fault-eligible disk ops since arming (all nodes, in op order)
	segs     int             // segments sent since arming
	dgrams   int             // UDP datagrams sent since arming
	syns     int             // SYNs sent since arming (dial)
	fins     int             // FINs sent since arming (sendFIN)
	accepts  int             // guest (non-prober) connections accepted inside the window (armAccept, stream 5)
	probes   int             // silent probers opened in this run (probeRunCap)
	probers  []*endpoint     // silent-prober client ends opened in this run, in open order; nil = none
	probeRng *rand.Rand      // stream (Seed, netProbeStream): the prober coin; nil unless Arm.ProbeProb > 0
	plan     map[armKey]bool // the op faults to inject (Arm.Ops)
	opened   bool            // the window opened at least once; at is the first time
	baseNet  NetConfig       // the Config's own net knobs, restored when the window closes
	baseDisk []disk.Mode     // each disk's own knobs, likewise
	// injected is the faults taken so far, in op order (Result.OpFaults).
	injected []FaultEvent
	// untaken: the plan's FDiskENOSPC events whose op could not take
	// ENOSPC (canSpace false: the -fs profile or the op rules it out), in
	// op order; Result.PlanUntaken. nil = none.
	untaken []FaultEvent
	minDone bool // a fault has been injected (drawn or forced): Min needs nothing more
	// minKind is the seed-derived bits that pick a forced fault's kind:
	// bit 0 chooses EIO vs ENOSPC, mod 3 the net kind (netMinKinds).
	minKind uint64
	// oldPlan: Ops is a plan older than ctlPlanVersion (Arm.OpsVersion). It
	// decides no SYN or FIN: armCtl numbers none, so those drop as drawn,
	// unrecorded, as in the run that recorded the plan. false without Ops.
	oldPlan bool
}

// armKey names one op fault: a segment can draw a drop and a reset at once,
// so the kind is part of the key (a plan keyed by op alone loses one of them).
type armKey struct {
	stream int // 0 disk, 1 net (TCP data segments), 2 UDP, 3 SYN, 4 FIN, 5 accept (segArm; opKind.stream)
	// op is the op index among the stream's eligible ops.
	op int
	// kind is the op fault kind (FDiskEIO, FNetDrop, ...).
	kind string
}

func (s *Sim) armInit() error {
	a := s.cfg.Arm
	if a == nil {
		return nil
	}
	if s.cfg.Branch != nil {
		return fmt.Errorf("host: Config.Arm does not support a branch re-seed")
	}
	s.arm = &armState{minKind: splitmix(s.cfg.Seed ^ 0x6d696e666c74)} // "minflt"
	if a.ProbeProb > 0 {
		s.arm.probeRng = s.newRand(s.cfg.Seed, netProbeStream)
	}
	if a.Ops != nil {
		s.arm.oldPlan = a.OpsVersion < ctlPlanVersion
		s.arm.plan = map[armKey]bool{}
		for _, e := range a.Ops {
			if r := opRow(e.Kind); r != nil && r.stream >= 0 {
				s.arm.plan[armKey{r.stream, e.Op, e.Kind}] = true
			}
		}
	}
	return nil
}

// armCheck opens the window on a guest stdout line that starts with On and
// closes it on one that starts with Off (both after an optional ^V frame).
// While closed, the knobs are the Config's own again and nothing is counted;
// op numbers continue when the window reopens.
func (s *Sim) armCheck(n *node, line []byte) {
	st := s.arm
	if st == nil {
		return
	}
	line = bytes.TrimPrefix(line, []byte("\x16"))
	a := s.cfg.Arm
	switch {
	case !st.armed && bytes.HasPrefix(line, []byte(a.On)):
		if !st.opened {
			st.opened, st.at, st.baseNet = true, s.now, s.cfg.Net
			for _, d := range s.disks {
				st.baseDisk = append(st.baseDisk, d.Mode())
			}
		}
		st.armed = true
		s.tracef("sim", trace.FmtFaultsArmed)
		for i, d := range s.disks {
			d.SetMode(a.Disk)
			d.Hook = s.diskHook(i)
		}
		c := &s.cfg.Net
		c.MinLat, c.MaxLat, c.SlowProb, c.SlowLat = a.Net.MinLat, a.Net.MaxLat, a.Net.SlowProb, a.Net.SlowLat
		c.DropProb, c.ResetProb, c.LossProb = a.Net.DropProb, a.Net.ResetProb, a.Net.LossProb
		c.UDPReorderProb, c.UDPDupProb = a.Net.UDPReorderProb, a.Net.UDPDupProb
		if a.Net.RTO > 0 {
			c.RTO = a.Net.RTO
		}
	case st.armed && a.Off != "" && bytes.HasPrefix(line, []byte(a.Off)):
		st.armed = false
		s.tracef("sim", trace.FmtFaultsDisarmed)
		for i, d := range s.disks {
			d.SetMode(st.baseDisk[i])
			d.Hook = nil
		}
		s.cfg.Net = st.baseNet
		s.closeProbers()
	}
}

// splitmix is the splitmix64 finalizer: a seed-only hash for the forced fault's kind.
func splitmix(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

// minOn reports whether the forced-fault rule is live for stream (0 disk,
// 1 net): configured, no plan, window open, nothing injected yet.
func (s *Sim) minOn(stream int) bool {
	st, a := s.arm, s.cfg.Arm
	if st == nil || st.plan != nil || st.minDone || !st.armed {
		return false
	}
	if stream == 0 {
		return a.MinDisk
	}
	return a.MinNet
}

func (s *Sim) armRecord(kind string, op, node int) {
	s.arm.minDone = true
	s.arm.injected = append(s.arm.injected, FaultEvent{ID: len(s.arm.injected), At: Dur(s.now), Kind: kind, Nodes: []int{node}, Op: op})
}

// diskHook counts node i's fault-eligible ops, applies the plan, and
// records each fault that takes effect.
func (s *Sim) diskHook(node int) func(drawn disk.Errno, canEIO, canSpace bool) disk.Errno {
	return func(drawn disk.Errno, canEIO, canSpace bool) disk.Errno {
		st := s.arm
		op := st.diskOps
		st.diskOps++
		e := drawn
		if st.plan != nil {
			switch {
			case st.plan[armKey{0, op, FDiskEIO}]:
				e = disk.EIO
			case st.plan[armKey{0, op, FDiskENOSPC}]:
				e = disk.ENOSPC
			default:
				e = disk.OK
			}
		}
		// A disk pick (Config.DiskPicks, a plan's disk-pick event) is the
		// user's explicit outcome for this op: it wins over the plan's op
		// faults and is never replaced by the forced (Min) fault.
		pick, picked := s.disks[node].Picked()
		if picked {
			e = pick
		}
		if e == disk.ENOSPC && !canSpace && !picked && st.plan != nil {
			// A plan's op faults are recorded only where they took effect
			// (armRecord), so on an unedited plan this proves an older
			// model or a hand edit: recorded, and refused by the caller
			// (the plan document, code step 9). A
			// pick the op cannot take keeps the SetPicks contract: OK.
			st.untaken = append(st.untaken, s.planEvent(op, FDiskENOSPC, node))
		}
		if (e == disk.EIO && !canEIO) || (e == disk.ENOSPC && !canSpace) {
			e = disk.OK
		}
		if e == disk.OK && !picked && s.minOn(0) && (canEIO || canSpace) {
			// Forced: the seed picks EIO or ENOSPC when the op takes both.
			if canEIO && (!canSpace || st.minKind&1 == 0) {
				e = disk.EIO
			} else {
				e = disk.ENOSPC
			}
		}
		switch e {
		case disk.EIO:
			s.armRecord(FDiskEIO, op, node)
		case disk.ENOSPC:
			s.armRecord(FDiskENOSPC, op, node)
		}
		return e
	}
}

// planEvent is Arm.Ops's event of kind at disk op op (its ID kept), or a
// fresh one on node if none matches (it cannot: diskHook only asks for a
// planned op).
func (s *Sim) planEvent(op int, kind string, node int) FaultEvent {
	for _, e := range s.cfg.Arm.Ops {
		if e.Kind == kind && e.Op == op && len(e.Nodes) > 0 && e.Nodes[0] == node {
			return e
		}
	}
	return FaultEvent{ID: -1, At: Dur(s.now), Kind: kind, Nodes: []int{node}, Op: op}
}

// armSeg numbers a sent segment after arming; -1 before (or without Arm).
func (s *Sim) armSeg() int {
	st := s.arm
	if st == nil || !st.armed {
		return -1
	}
	st.segs++
	return st.segs - 1
}

// armDgram numbers a sent UDP datagram after arming; -1 before (or without Arm).
func (s *Sim) armDgram() int {
	st := s.arm
	if st == nil || !st.armed {
		return -1
	}
	st.dgrams++
	return st.dgrams - 1
}

// segArm is the arm stream and the fault kind of the drop latencyOp decides
// for a segment it sends, by its what: a data segment ("seg") is a net-drop
// of stream 1; a SYN or a FIN is numbered in a stream of its own (3, 4), so
// a control segment never shifts a data segment's op, under a kind of its
// own. Only a drop is drawn for a control segment.
func segArm(what string) (stream int, kind string) {
	switch what {
	case "SYN":
		return 3, FSYNDrop
	case "FIN":
		return 4, FFINDrop
	}
	return 1, FNetDrop
}

// armCtl numbers a control segment sent after arming, by latencyOp's what:
// a SYN ("SYN", a dial) in stream 3 and a FIN ("FIN", a sendFIN) in stream
// 4, each apart from the data segments (armSeg). -1 before (or without Arm),
// and under a plan older than ctlPlanVersion (oldPlan): the draw then
// decides the drop, unrecorded (armDecide's op -1 path), as when unarmed.
func (s *Sim) armCtl(what string) int {
	st := s.arm
	if st == nil || !st.armed || st.oldPlan {
		return -1
	}
	switch what {
	case "SYN":
		st.syns++
		return st.syns - 1
	case "FIN":
		st.fins++
		return st.fins - 1
	}
	return -1
}

// netMinKinds are the kinds a forced segment fault is drawn from by seed.
var netMinKinds = [3]string{FNetDrop, FNetReset, FNetLoss}

// armNet decides one drawn net fault of segment op (armSeg): the plan's
// outcome when there is a plan, else the draw's; a fault is recorded.
func (s *Sim) armNet(op int, kind string, drawn bool, node int) bool {
	return s.armDecide(1, op, kind, drawn, node)
}

// armUDP is armNet for datagram op (armDgram).
func (s *Sim) armUDP(op int, kind string, drawn bool, node int) bool {
	return s.armDecide(2, op, kind, drawn, node)
}

func (s *Sim) armDecide(stream, op int, kind string, drawn bool, node int) bool {
	if op < 0 {
		return drawn
	}
	if s.arm.plan != nil {
		drawn = s.arm.plan[armKey{stream, op, kind}]
	} else if !drawn && stream == 1 && s.minOn(1) && kind == netMinKinds[s.arm.minKind%3] {
		drawn = true
	}
	if drawn {
		s.armRecord(kind, op, node)
	}
	return drawn
}

// ArmedAt is when the fault window opened (Result.ArmedAt), or -1.
func (st *armState) armedAt() time.Duration {
	if st == nil || !st.opened {
		return -1
	}
	return time.Duration(st.at)
}
