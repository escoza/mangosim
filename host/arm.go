package host

import (
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/tetratelabs/wazero/api"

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
// from the data segments. A segment that makes its connection half-open is
// one too (FNetHalfOpen, halfopen.go), numbered among the data segments. With
// Ops set, the seeded draws are still made, exactly as without (so an
// unedited plan reproduces its seed's trace byte for byte), but their
// outcomes are discarded and the faults listed in Ops are injected instead:
// removing one removes that fault and nothing else (until the run diverges).
// A plan older than ctlPlanVersion (OpsVersion) decides no SYN or FIN: those
// drop as its seed drew them, as in the run that recorded it.
// A disk pick (Config.DiskPicks, a plan's FDiskPick event) of an armed op
// wins over Ops and over the forced fault (MinDisk): an =ok pick stays OK.
type Arm struct {
	On       string                            // stdout line prefix that opens the fault window
	Off      string                            // if non-empty, a stdout line starting with it is an Off line (with OffMatch nil it closes the window, which reopens on the next On line)
	OffMatch func(armedLine, line []byte) bool // if non-nil, each On line opens a run and an Off line closes only the runs it returns true for (armedLine: the run's On line, after ^V); the window closes with the last open run. In a framed run (armCheck) every framed line is an Off line.
	Disk     disk.Mode                         // EIOProb, ENOSPCProb, LostFsyncProb, FsyncLat, FsyncErr (the window's failed-fsync model)
	Net      NetConfig                         // MinLat, MaxLat, SlowProb, SlowLat, DropProb, RTO, ResetProb, LossProb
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
	// HalfOpenProb is the chance that an established guest TCP data segment
	// sent inside the window makes its connection half-open: the segment is
	// dropped and the peer vanishes, so no FIN or RST ever comes back
	// (halfopen.go; 0 to 1; 0 = off, changes nothing by default). The draw
	// cuts at most halfOpenRunCap connections per run. Refused without Arm.On
	// (Config.check).
	HalfOpenProb float64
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

	// A half-open connection is cut on a data segment's own op number (stream
	// 1, armHalfOpen), so removing a net-halfopen never shifts another op
	// stream; the segment it cuts is not sent.
	FNetHalfOpen = "net-halfopen" // the Op'th established data segment after arming makes its connection half-open: the peer vanishes with no FIN or RST (halfopen.go)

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
	runs     []openRun       // the open runs of Arm.OffMatch, in the order their On lines came; nil = none (always without OffMatch)
	runText  []byte          // the open runs' On lines end to end (after ^V), the armedLine OffMatch reads; reset when the last run closes
	framed   bool            // a frame (^V) that began a stdout write was seen: -test.v=test2json, where only a line whose frame began its own write moves the window
	at       int64           // virtual ns the window first opened
	diskOps  int             // fault-eligible disk ops since arming (all nodes, in op order)
	segs     int             // segments sent since arming
	dgrams   int             // UDP datagrams sent since arming
	syns     int             // SYNs sent since arming (dial)
	fins     int             // FINs sent since arming (sendFIN)
	accepts  int             // guest (non-prober) connections accepted inside the window (armAccept, stream 5)
	probes   int             // silent probers delivered in this run (probeRunCap)
	probers  []*endpoint     // silent-prober client ends opened in this run, in open order; nil = none
	probeRng *rand.Rand      // stream (Seed, netProbeStream): the prober coin; nil unless Arm.ProbeProb > 0
	plan     map[armKey]bool // the op faults to inject (Arm.Ops)
	opened   bool            // the window opened at least once; at is the first time
	baseNet  NetConfig       // the Config's own net knobs, restored when the window closes
	baseDisk []disk.Mode     // each disk's own knobs, likewise
	// injected is the faults taken so far, in injection order (Result.OpFaults).
	injected []FaultEvent
	// untaken: plan op-fault events whose op could not take them (FDiskENOSPC when !canSpace; FNetHalfOpen
	// on a pre-SYN or a prober's segment; FNetProbe whose SYN never reached its listener), in the order they
	// settle (op order per kind; a prober when cancelled, refused or at run end); Result.PlanUntaken. nil = none.
	untaken []FaultEvent
	minDone bool // a fault has been injected (drawn or forced): Min needs nothing more
	// minKind is the seed-derived bits that pick a forced fault's kind:
	// bit 0 chooses EIO vs ENOSPC, mod 3 the net kind (netMinKinds).
	minKind uint64
	// oldPlan: Ops is a plan older than ctlPlanVersion (Arm.OpsVersion). It
	// decides no SYN or FIN: armCtl numbers none, so those drop as drawn,
	// unrecorded, as in the run that recorded the plan. false without Ops.
	oldPlan bool
	// halfOpens counts the connections the draw cut half-open in this run
	// (halfOpenRunCap); a plan injects what it lists and counts nothing.
	halfOpens int
	// halfOpenRng is stream (Seed, netHalfOpenStream): the half-open coin;
	// nil unless Arm.HalfOpenProb > 0.
	halfOpenRng *rand.Rand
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
	if a.HalfOpenProb > 0 {
		s.arm.halfOpenRng = s.newRand(s.cfg.Seed, netHalfOpenStream)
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

// armCheck reads one line of a node's own stdout and moves the fault window:
// a line starting with On opens it, and one starting with Off closes it (both
// after an optional ^V frame), as Arm.OffMatch decides when it is set. Stderr
// (fd 2) and a child process's inherited stdout (n.proc != nil) never move the
// window. While closed, the knobs are the Config's own again and nothing is
// counted; op numbers continue when the window reopens. A window a
// crashtest.Setup hold or a TempDir-cleanup hold closed (Sim.setupHolds,
// Sim.cleanupHolds) opens for no On line, not even a new run's, until the
// last hold's release reopens it (setupHold, setupRelease, cleanupHold,
// cleanupRelease).
//
// Under -test.v=test2json the testing package writes each of its lines as one
// write that begins with the frame ^V, and escapes the marker bytes of the
// test's own output. Once such a frame was seen (framed), only a line whose
// frame began its own write moves the window: its text after the last frame is
// matched, wherever output printed without a newline before it put the frame,
// and every such line goes to OffMatch. A line with no frame, or with a frame
// inside a write (a child's stream, echoed or teed by the guest), does not.
// Before any frame, a leading ^V is stripped and the line is matched as it is.
// tail is the number of the line's bytes that earlier writes wrote; -1 when the
// line began after a newline inside this write.
func (s *Sim) armCheck(n *node, fd int32, tail int, line []byte) {
	st := s.arm
	if st == nil || fd != 1 || (n != nil && n.proc != nil) {
		return
	}
	a := s.cfg.Arm
	text, framedLine := line, false
	if j := lastFrame(line); j >= 0 {
		switch {
		case j == tail:
			st.framed, framedLine = true, true
			text = line[j+1:]
		case st.framed:
			return
		default:
			text = bytes.TrimPrefix(line, []byte("\x16"))
		}
	} else if st.framed {
		return
	}
	switch {
	case bytes.HasPrefix(text, []byte(a.On)):
		if st.armed && a.OffMatch == nil {
			return
		}
		// A run that opened while a hold of either kind is open (a
		// crashtest.Setup's, or the testing package's TempDir cleanup;
		// Sim.setupHolds, Sim.cleanupHolds) opens no window: the hold keeps it
		// closed until the last release (setupRelease, cleanupRelease), which
		// reopens it for the still-open runs.
		if !st.armed && !s.holdsOpen() {
			s.armOn()
		}
		if a.OffMatch != nil {
			st.runs = append(st.runs, openRun{len(st.runText), len(st.runText) + len(text)})
			st.runText = append(st.runText, text...)
		}
	case a.OffMatch != nil && (framedLine || bytes.HasPrefix(text, []byte(a.Off))):
		s.armOffMatch(text)
	case st.armed && a.Off != "" && bytes.HasPrefix(text, []byte(a.Off)):
		s.armOff()
	}
}

// lastFrame is the index in line of the last test2json frame (^V) that
// testing wrote, or -1: a byte right after an unescaped ^[ is the test's own
// output (testing's escapeMarkers), not a frame.
func lastFrame(line []byte) int {
	at := -1
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case 0x1b:
			i++ // the next byte is escaped
		case 0x16:
			at = i
		}
	}
	return at
}

// armOn opens the window. The first time, it records when it opened and the
// Config's own knobs, which armOff restores.
func (s *Sim) armOn() {
	st, a := s.arm, s.cfg.Arm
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
}

// armOff closes the window: the Config's own knobs again, the silent probers
// closed and no run left open.
func (s *Sim) armOff() {
	st := s.arm
	st.armed = false
	st.runs, st.runText = nil, st.runText[:0]
	s.dropRunHolds() // the verdict ends the holds its test left open
	s.tracef("sim", trace.FmtFaultsDisarmed)
	s.armRestore()
}

// armHoldOff is a hold's close of the window (setupHold, cleanupHold): the
// same restore as armOff, but the open runs stay — their verdict lines are
// still to come, and the last hold's release (setupRelease, cleanupRelease)
// reopens the window for them.
func (s *Sim) armHoldOff() {
	s.arm.armed = false
	s.tracef("sim", trace.FmtFaultsDisarmed)
	s.armRestore()
}

// armRestore puts the window's knobs back to the Config's own: each disk its
// mode with no hook, the net its base knobs, the silent probers closed. The
// window moves call it, never a per-op path (H2).
func (s *Sim) armRestore() {
	st := s.arm
	for i, d := range s.disks {
		d.SetMode(st.baseDisk[i])
		d.Hook = nil
	}
	s.cfg.Net = st.baseNet
	s.closeProbers()
}

// setupHold is mangosim.setup_hold: a crashtest.Setup opened (crashtest
// Setup). It records the hold under a fresh id (the i32 result, metadata:
// no trace line, no draw), noting whether a run was open, and, while the
// window is open, closes it (armHoldOff, the "faults disarmed" line), so the
// setup runs with the Config's own knobs and nothing is drawn or counted
// while it runs: the disks' hooks are off, the op counters stand, and a
// segment already in flight keeps the fate it drew when it was sent. A child
// process shares the run's holds, so a child's Setup holds the node's faults
// too — the window and the disks are the run's, whatever process holds them.
// A power loss is not a window fault: a crash scope the setup opens
// (CrashRecover) is the helper's own request and runs as asked. Under no
// Config.Arm (MANGOSIM_FAULTS=none) it counts the hold and traces nothing.
func (s *Sim) setupHold(_ context.Context, _ api.Module, st []uint64) {
	s.setupCalls++
	s.setupNext++
	id := s.setupNext
	h := setupHoldEntry{id: id}
	if a := s.arm; a != nil && len(a.runs) > 0 {
		h.runOpen = true
	}
	s.setupHolds = append(s.setupHolds, h)
	if a := s.arm; a != nil && a.armed {
		s.armHoldOff()
	}
	if len(st) > 0 {
		st[0] = uint64(id) // the i32 result: the id setup_release names
	}
}

// setupRelease is mangosim.setup_release(id, abnormal): a crashtest.Setup's
// function left, abnormal when it left by panic or runtime.Goexit (t.Fatal,
// t.Skip). A release of an id the run no longer holds — dropped at its run's
// verdict (dropRunHolds), unknown, or already released — does nothing, so a
// leaked setup's late release cannot end another test's hold. Releasing the
// last open hold of either kind (this one or a TempDir cleanup's,
// cleanupRelease) reopens the window while a run is still open (an On line
// opened it and no verdict has closed it); op numbering continues where the
// hold stopped it (armOn does not reset the counters), so a forced minimum
// fault (MinDisk, MinNet) falls on the first eligible op after the hold,
// never inside it. Nothing is drawn on the way.
func (s *Sim) setupRelease(_ context.Context, _ api.Module, st []uint64) {
	if len(st) < 2 {
		return
	}
	// Both params are i32: masked to their 32 bits, as leakSettle reads its
	// code (the stack slot holds garbage above them).
	id, abnormal := uint32(st[0]), uint32(st[1]) != 0
	for i := range s.setupHolds {
		if s.setupHolds[i].id != id {
			continue
		}
		if abnormal {
			s.setupBreak = true
		}
		s.setupHolds = append(s.setupHolds[:i], s.setupHolds[i+1:]...)
		if !s.holdsOpen() {
			if a := s.arm; a != nil && !a.armed && len(a.runs) > 0 {
				s.armOn()
			}
		}
		return
	}
}

// cleanupHold is mangosim.cleanup_hold: the testing package's TempDir
// cleanup opened (the stdoverlay cleanup set, around its one
// removeAll(c.tempDir)). It holds the window like setupHold does — an open
// window closes (armHoldOff, the "faults disarmed" line), so the removal
// runs with the Config's own knobs, draws and counts nothing, and a segment
// in flight keeps the fate it drew — and it carries an id its release names,
// noting whether a run was open, so a leaked hold is dropped at the verdict
// (dropRunHolds) like a leaked setup's. It counts no Setup call: SetupCalls,
// SetupHeld and SetupBreak, the report's setup* fields and both summary
// lines are as for a test that never calls Setup. Under no Config.Arm
// (MANGOSIM_FAULTS=none) it traces nothing.
func (s *Sim) cleanupHold(_ context.Context, _ api.Module, st []uint64) {
	s.cleanupNext++
	id := s.cleanupNext
	h := setupHoldEntry{id: id}
	if a := s.arm; a != nil && len(a.runs) > 0 {
		h.runOpen = true
	}
	s.cleanupHolds = append(s.cleanupHolds, h)
	if a := s.arm; a != nil && a.armed {
		s.armHoldOff()
	}
	if len(st) > 0 {
		st[0] = uint64(id) // the i32 result: the id cleanup_release names
	}
}

// cleanupRelease is mangosim.cleanup_release(id): the TempDir cleanup's
// function left, on every path out of it (the guest defers the release, a
// panic included). A release of an id the run no longer holds — dropped at
// its run's verdict (dropRunHolds), unknown, or already released — does
// nothing, like setupRelease's. Releasing the last open hold of either kind
// reopens the window while a run is still open, with the op numbering where
// the hold stopped it (setupRelease has the whole story).
func (s *Sim) cleanupRelease(_ context.Context, _ api.Module, st []uint64) {
	if len(st) < 1 {
		return
	}
	// The param is i32: masked to its 32 bits, as setupRelease reads its id.
	id := uint32(st[0])
	for i := range s.cleanupHolds {
		if s.cleanupHolds[i].id != id {
			continue
		}
		s.cleanupHolds = append(s.cleanupHolds[:i], s.cleanupHolds[i+1:]...)
		if !s.holdsOpen() {
			if a := s.arm; a != nil && !a.armed && len(a.runs) > 0 {
				s.armOn()
			}
		}
		return
	}
}

// holdsOpen reports whether a hold of either kind is open: a crashtest
// Setup's (Sim.setupHolds) or a TempDir cleanup's (Sim.cleanupHolds). The
// window stays closed while one is, whatever a stdout line says (armCheck),
// and a release reopens it only after the last one (setupRelease,
// cleanupRelease).
func (s *Sim) holdsOpen() bool { return len(s.setupHolds)+len(s.cleanupHolds) > 0 }

// cleanupSet is mangosim.cleanup_set: a no-op that marks a wasm as built with
// the cleanup set (stdoverlay/cleanup.go), which the set's added testing file
// calls always. No trace, no draw, no time (spinyield.go keeps it out of the
// count for the same reason).
func (s *Sim) cleanupSet(_ context.Context, _ api.Module, st []uint64) {
	if len(st) > 0 {
		st[0] = 0
	}
}

// setupHoldEntry is one open hold of either kind: a crashtest.Setup's
// (Sim.setupHolds) or the testing package's TempDir cleanup's
// (Sim.cleanupHolds).
type setupHoldEntry struct {
	id uint32 // the id setup_hold/cleanup_hold returned and its release names
	// runOpen: a run was open when the hold began, so the hold is its test's:
	// the run's verdict drops it (dropRunHolds) and marks the run held
	// (Sim.setupHeld). false = it began with no run open (a TestMain around
	// m.Run): it survives every verdict and ends at its release or the exit.
	runOpen bool
}

// dropRunHolds drops the holds that began while a run was open, when the
// last open run closes: the test's verdict ends the holds its test left
// open, so a leaked setup does not hold the next test's faults off. Holds
// that began with no run open (a TestMain around m.Run) stay. Each dropped
// setup hold marks the run held (Sim.setupHeld), so the record counts the
// seed as one that ended inside Setup; a dropped TempDir cleanup hold marks
// nothing — it is no Setup call, and the report's setup* fields stay as for
// a test that never calls Setup.
func (s *Sim) dropRunHolds() {
	kept := s.setupHolds[:0]
	for _, h := range s.setupHolds {
		if h.runOpen {
			s.setupHeld = true
			continue
		}
		kept = append(kept, h)
	}
	s.setupHolds = kept
	ckept := s.cleanupHolds[:0]
	for _, h := range s.cleanupHolds {
		if h.runOpen {
			continue
		}
		ckept = append(ckept, h)
	}
	s.cleanupHolds = ckept
}

// armOffMatch closes every open run whose On line line is the verdict of
// (Arm.OffMatch), and the window with the last of them.
func (s *Sim) armOffMatch(line []byte) {
	st := s.arm
	if len(st.runs) == 0 {
		return
	}
	keep := st.runs[:0]
	for _, r := range st.runs {
		if !s.cfg.Arm.OffMatch(st.runText[r.from:r.to], line) {
			keep = append(keep, r)
		}
	}
	st.runs = keep
	if len(st.runs) == 0 {
		st.runText = st.runText[:0]
		s.dropRunHolds() // the test's verdict ends the holds its test left open
		if st.armed {    // a hold can have the window already closed (setupHold)
			s.armOff()
		}
	}
}

// openRun is one open run of Arm.OffMatch: an On line whose verdict has not
// come.
type openRun struct {
	from, to int // the run's On line is armState.runText[from:to]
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

// planEvent is Arm.Ops's event of kind at op (its ID kept), preferring one on
// node, or a fresh one on node if none matches (it cannot on a planned op).
func (s *Sim) planEvent(op int, kind string, node int) FaultEvent {
	var fallback *FaultEvent
	for i := range s.cfg.Arm.Ops {
		e := &s.cfg.Arm.Ops[i]
		if e.Kind != kind || e.Op != op {
			continue
		}
		if len(e.Nodes) > 0 && e.Nodes[0] == node {
			return *e
		}
		if fallback == nil {
			fallback = e
		}
	}
	if fallback != nil {
		return *fallback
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
