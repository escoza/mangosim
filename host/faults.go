package host

import (
	"fmt"
	"sort"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/trace"
)

// FaultMix weights the kinds of random faults planRandom draws. The zero
// value uses DefaultMix. One named field per faultKinds row (faultkinds.go:
// the table's weight accessors point at these fields, in draw order), so
// the JSON shape is stable.
type FaultMix struct {
	// Draw weights for planRandom's seeded draws (faultKinds row order); 0
	// weight never draws the kind.
	Partition, OneWay, IsolateLeader int // net partition of a random node subset; one-way cut of one node; the current leader cut off
	Kill, PowerLoss, PowerLossAll    int // kill+restart one node; kill that also crashes its disk; power loss of every node at once
	Pause, ClockStep                 int // stop scheduling a node, its timers fire late; jump a node's mono and real clocks
	// SlowDisk is not in DefaultMix (weight 0) so earlier seeds keep
	// their plans.
	SlowDisk int
	// The persistent disk fault kinds (FDiskFull, FBadRange, FFSReadonly,
	// FFSShutdown) are not in DefaultMix either, and genFaults selects them
	// after SlowDisk, so a mix that leaves them 0 draws as before.
	DiskFull, BadRange, FSReadonly, FSShutdown int
	// SlowIO weights FSlowIO (the row after FSShutdown). Not in DefaultMix,
	// and omitted from JSON at 0, so every earlier mix's JSON, run id and
	// plans are unchanged.
	SlowIO int `json:",omitempty"`
	// CrossFile weights FCrossFile (the row after SlowIO). Not in
	// DefaultMix, and omitted from JSON at 0, as SlowIO.
	CrossFile int `json:",omitempty"`
}

var DefaultMix = FaultMix{
	Partition: 3, OneWay: 2, IsolateLeader: 3,
	Kill: 2, PowerLoss: 3, PowerLossAll: 1,
	Pause: 2, ClockStep: 2,
}

// total is the sum of every kind's weight, faultKinds in table order.
func (m FaultMix) total() int {
	t := 0
	for _, fk := range faultKinds {
		t += *fk.weight(&m)
	}
	return t
}

// planRandom draws Config.RandFaults faults from the seed (planRng, stream
// faultPlanStream) and appends them to the explicit fault lists. Every
// planned fault is traced. With Config.Plan the plan's events are applied
// instead and nothing is drawn: no other consumer is on faultPlanStream, so
// skipping the draw moves no stream (a version 1 plan's host made the draw
// on netStream and discarded it; StreamLayout 2 has nothing to keep in step).
func (s *Sim) planRandom() {
	if p := s.cfg.Plan; p != nil {
		s.applyFaults(byID(p.Faults))
		return
	}
	g, ok := s.planGen()
	if !ok {
		return
	}
	s.applyFaults(genFaults(s.planRng, g))
}

// scheduleFaults turns pauses, clock steps and leader isolations into events.
func (s *Sim) scheduleFaults() { s.scheduleFaultsFrom(0, 0, 0, 0, 0, 0) }

func (s *Sim) scheduleFaultsFrom(np, nc, nparts, ns, nd, nio int) {
	for i := ns; i < len(s.cfg.SlowDisks); i++ {
		s.push(int64(s.cfg.SlowDisks[i].At), &event{kind: evSlow, idx: i})
	}
	for i := nio; i < len(s.cfg.SlowIOs); i++ {
		s.push(int64(s.cfg.SlowIOs[i].At), &event{kind: evSlowIO, idx: i})
	}
	for i := nd; i < len(s.cfg.DiskFaults); i++ {
		f := s.cfg.DiskFaults[i]
		if f.Node < 0 || f.Node >= len(s.disks) {
			panic(fmt.Sprintf("disk fault %d: no node %d", i, f.Node))
		}
		s.push(int64(f.At), &event{kind: evDisk, idx: i})
		if f.Dur > 0 {
			s.push(int64(f.At+f.Dur), &event{kind: evDiskEnd, idx: i})
		}
	}
	for i := np; i < len(s.cfg.Pauses); i++ {
		s.push(int64(s.cfg.Pauses[i].At), &event{kind: evPause, idx: i})
	}
	for i := nc; i < len(s.cfg.ClockSteps); i++ {
		if s.cfg.ClockSteps[i].Mono < 0 {
			panic("monotonic clock step must be >= 0")
		}
		s.push(int64(s.cfg.ClockSteps[i].At), &event{kind: evClock, idx: i})
	}
	for i := nparts; i < len(s.parts); i++ {
		if s.parts[i].Leader {
			s.push(int64(s.parts[i].From), &event{kind: evIsolate, idx: i})
		}
	}
}

// scheduleKills turns Config.Kills[from:] into kill and restart events.
func (s *Sim) scheduleKills(from int) {
	for _, k := range s.cfg.Kills[from:] {
		s.push(int64(k.At), &event{kind: evKill, idx: k.Node, power: k.PowerLoss})
		if k.RestartAt > 0 {
			s.push(int64(k.RestartAt), &event{kind: evRestart, idx: k.Node})
		}
	}
}

func (s *Sim) firePause(p Pause) {
	n := s.nodes[p.Node]
	if n.state == stDead {
		return
	}
	// A pause that starts inside a longer one does not end it early: the
	// node stays paused until the later of the two ends.
	n.paused = max(n.paused, s.now+int64(p.Dur))
	s.tracef(n.name, trace.FmtPause, time.Duration(n.paused))
}

func (s *Sim) fireClock(c ClockStep) {
	s.clk.monoOff[c.Node] += int64(c.Mono)
	s.clk.realOff[c.Node] += int64(c.Real)
	n := s.nodes[c.Node]
	// A blocked guest's clock deadlines are in its own clock:
	// they come due Mono earlier in global time.
	for i := range n.subs {
		if n.subs[i].tag == 0 {
			n.subs[i].deadline -= int64(c.Mono)
		}
	}
	for _, k := range s.procs.procs { // its child processes share its clocks (proc.go)
		if k.id != c.Node || k.state != stBlocked {
			continue
		}
		for i := range k.subs {
			if k.subs[i].tag == 0 {
				k.subs[i].deadline -= int64(c.Mono)
			}
		}
	}
	s.tracef(n.name, trace.FmtClockStep, c.Mono, c.Real)
}

// fireSlow opens slow-disk window Config.SlowDisks[i].
func (s *Sim) fireSlow(i int) {
	sd := s.cfg.SlowDisks[i]
	for len(s.dfw.slowEnd) <= i {
		s.dfw.slowEnd = append(s.dfw.slowEnd, 0)
	}
	s.dfw.slowEnd[i] = s.now + int64(sd.Dur)
	s.tracef(s.nodes[sd.Node].name, trace.FmtSlowDisk, sd.Factor, time.Duration(s.dfw.slowEnd[i]))
}

// slowFactor is node's fsync latency scale now: the largest factor among
// its open slow-disk windows (overlapping windows do not replace each
// other), 1 when none is open.
func (s *Sim) slowFactor(node int) int {
	f := 1
	for i, end := range s.dfw.slowEnd {
		if sd := s.cfg.SlowDisks[i]; sd.Node == node && s.now < end && sd.Factor > f {
			f = sd.Factor
		}
	}
	return f
}

// fireSlowIO opens slow-io window Config.SlowIOs[i], as fireSlow opens a
// slow-disk one. It draws nothing.
func (s *Sim) fireSlowIO(i int) {
	sd := s.cfg.SlowIOs[i]
	for len(s.dfw.slowIOEnd) <= i {
		s.dfw.slowIOEnd = append(s.dfw.slowIOEnd, 0)
	}
	s.dfw.slowIOEnd[i] = s.now + int64(sd.Dur)
	s.tracef(s.nodes[sd.Node].name, trace.FmtSlowIO, sd.Factor, time.Duration(s.dfw.slowIOEnd[i]))
}

// slowIOFactor is node's read, write and metadata-call latency scale now
// (disk.FS.CallDelay, WriteBegin): the largest factor among its open slow-io
// windows, 1 when none is open, as slowFactor is for fsync. It draws nothing.
func (s *Sim) slowIOFactor(node int) int {
	f := 1
	for i, end := range s.dfw.slowIOEnd {
		if sd := s.cfg.SlowIOs[i]; sd.Node == node && s.now < end && sd.Factor > f {
			f = sd.Factor
		}
	}
	return f
}

func (s *Sim) fireIsolate(p *Partition) {
	if s.leader < 0 {
		s.tracef("sim", trace.FmtIsolateLeaderNone)
		return
	}
	p.Side = []int{s.leader}
	s.tracef("sim", trace.FmtIsolateLeader, s.leader, p.OneWay, p.To)
	s.liveIsolate(p)
}

func (k Kill) String() string {
	return fmt.Sprintf("n%d@%v..%v power=%v", k.Node, k.At, k.RestartAt, k.PowerLoss)
}

// fireDisk starts (or ends) Config.DiskFaults[i] on its node's disk. A
// state (full, read-only, shutdown) stays on while any window of its kind is
// open on that node: a window's end clears it only if no other window of
// the same kind on the node is still open, and a window with Dur 0 (until
// the run ends) is never closed. A power loss closes the read-only and
// shutdown windows on the node (the remount clears the state). A bad
// range's end removes the range it added. Nothing here draws randomness.
func (s *Sim) fireDisk(i int, start bool) {
	f := s.cfg.DiskFaults[i]
	d, name := s.disks[f.Node], s.nodes[f.Node].name
	for len(s.dfw.dfIno) <= i {
		s.dfw.dfIno = append(s.dfw.dfIno, 0)
	}
	for len(s.dfw.dfPath) <= i {
		s.dfw.dfPath = append(s.dfw.dfPath, "")
	}
	for len(s.dfw.dfOpen) <= i {
		s.dfw.dfOpen = append(s.dfw.dfOpen, false)
	}
	until := "the end"
	if f.Dur > 0 {
		until = (f.At + f.Dur).String()
	}
	// state sets (start) or clears a state and reports whether it changed
	// it; the caller traces the change. Every tracef here writes a
	// trace.Kinds constant, and the checker still pins its host words from
	// this source (checker TestHostWordsMatchTracefFormats).
	state := func(set func(bool), on func() bool) bool {
		if start {
			s.dfw.dfOpen[i] = true
			set(true)
			return true
		}
		if !s.dfw.dfOpen[i] { // closed by a power loss
			return false
		}
		s.dfw.dfOpen[i] = false
		for j, o := range s.dfw.dfOpen {
			if o && s.cfg.DiskFaults[j].Node == f.Node && s.cfg.DiskFaults[j].Kind == f.Kind {
				return false // another window of this kind is still open
			}
		}
		if !on() {
			return false
		}
		set(false)
		return true
	}
	switch f.Kind {
	case FDiskFull:
		switch {
		case !state(d.SetFull, d.Full):
		case start:
			s.tracef(name, trace.FmtDiskFullUntil, until)
		default:
			s.tracef(name, trace.FmtDiskFullCleared)
		}
	case FFSReadonly:
		switch {
		case !state(d.SetReadonly, d.Readonly):
		case start:
			s.tracef(name, trace.FmtFSReadOnlyUntil, until)
		default:
			s.tracef(name, trace.FmtFSReadOnlyCleared)
		}
	case FFSShutdown:
		switch {
		case !state(d.SetShutdown, d.Shutdown):
		case start:
			s.tracef(name, trace.FmtFSShutdownUntil, until)
		default:
			s.tracef(name, trace.FmtFSShutdownCleared)
		}
	case FBadRange:
		// A range with no Path went to the file picked at fire time; its
		// path is traced too, so a shrunk plan can name it.
		rng := func(ino uint64) string {
			who := fmt.Sprintf("ino=%d", ino)
			if f.Path == "" {
				who += " path=" + guestStr(s.dfw.dfPath[i])
			}
			if f.To <= 0 {
				return fmt.Sprintf("%s [%d,end)", who, f.From)
			}
			return fmt.Sprintf("%s [%d,%d)", who, f.From, f.To)
		}
		if !start {
			if ino := s.dfw.dfIno[i]; ino != 0 && d.RemoveBadRange(ino, f.From, f.To) {
				s.tracef(name, trace.FmtBADRangeCleared, rng(ino))
			}
			return
		}
		in, path := badRangeFile(d, f.Path, nil)
		if in == nil {
			s.tracef(name, trace.FmtBADRangeNoFile, guestStr(f.Path))
			return
		}
		d.AddBadRange(in, f.From, f.To)
		s.dfw.dfIno[i], s.dfw.dfPath[i] = in.Ino, path
		s.tracef(name, trace.FmtBADRangeUntil, rng(in.Ino), until)
	case FCrossFile:
		if start {
			s.fireCrossFile(d, name, f)
		}
	}
}

// fireCrossFile sets cross-file pick f on disk d for its next crash. An
// empty Path resolves now to the largest regular file with unsynced data
// (badRangeFile), an empty Path2 to disk.FS.CrossFileB's file; a path that
// resolves to nothing, or a b whose latest op is an unlink, refuses the
// pick here, traced. It draws nothing.
func (s *Sim) fireCrossFile(d *disk.FS, name string, f DiskFault) {
	a, b := f.Path, f.Path2
	if a == "" {
		_, a = badRangeFile(d, "", d.Unsynced)
	}
	unlink := false
	if b == "" && a != "" {
		b, unlink = d.CrossFileB(a)
	}
	switch {
	case a == "":
		s.tracef(name, trace.FmtCrossFile, trace.CrossFileRefused(a, b, trace.CrossANothing))
	case unlink:
		s.tracef(name, trace.FmtCrossFile, trace.CrossFileRefused(a, b, trace.CrossBUnlink))
	case b == "":
		s.tracef(name, trace.FmtCrossFile, trace.CrossFileRefused(a, b, trace.CrossBNothing))
	default:
		d.SetCrashPick(a, b)
		s.tracef(name, trace.FmtCrossFile, trace.CrossFileArmed(a, b))
	}
}

// closeRemountedWindows ends the read-only and shutdown windows open on node
// id: its power loss remounted the filesystem, which cleared both states
// (disk.Crash), so a later window's end must not count them.
func (s *Sim) closeRemountedWindows(id int) {
	for i, o := range s.dfw.dfOpen {
		if k := s.cfg.DiskFaults[i].Kind; o && s.cfg.DiskFaults[i].Node == id && (k == FFSReadonly || k == FFSShutdown) {
			s.dfw.dfOpen[i] = false
		}
	}
}

// badRangeFile resolves a bad range's Path on d now: the named regular
// file, or for "" the largest one (the first in path order among equals)
// of those ok accepts (nil: all), with its path.
func badRangeFile(d *disk.FS, path string, ok func(*disk.Inode) bool) (*disk.Inode, string) {
	if path != "" {
		in, e := d.Lookup(d.Root(), path)
		if e != disk.OK || in.Dir {
			return nil, ""
		}
		return in, path
	}
	files := d.Dump()
	paths := make([]string, 0, len(files))
	for p := range files {
		if p[len(p)-1] != '/' {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	best := ""
	for _, p := range paths {
		if in, _ := d.Lookup(d.Root(), p); ok != nil && !ok(in) {
			continue
		}
		if best == "" || len(files[p]) > len(files[best]) {
			best = p
		}
	}
	if best == "" {
		return nil, ""
	}
	in, _ := d.Lookup(d.Root(), best)
	return in, best
}
