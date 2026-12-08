package host

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"go.escoza.com/mangosim/trace"
)

// durDraw draws a virtual duration in [lo, hi): genFaults' window helper,
// handed to each row's gen so the draws stay inside genFaults' stream.
type durDraw func(lo, hi time.Duration) Dur

// faultKind is one row of faultKinds: one kind of fault the seeded random
// draw (genFaults) can pick, with everything the per-kind switches knew.
type faultKind struct {
	kind string // the FaultEvent.Kind string (the F* constant, plan.go)
	mix  string // the kind's -mix flag name (ParseMix sets its weight)
	// weight points at the FaultMix field holding the kind's draw weight:
	// ParseMix writes it, total() sums it, genFaults draws by it. Never nil.
	weight func(*FaultMix) *int
	// disk marks the persistent disk fault kinds (IsDiskState): a fault
	// state on each node's disk that outlives the event window. false = the
	// kind is not disk state.
	disk bool
	// window marks a kind whose event is one window on its Nodes (none for
	// isolate-leader): shrink merges two windows of the kind on the same
	// nodes into one (IsWindow). false = a point fault (kill, power loss,
	// clock step: shrink never merges it) or a disk state (disk).
	window bool
	// quiet marks a kind FaultMix.Spec lists only when its weight is > 0
	// (as it lists the disk kinds), so a mix that leaves it 0 prints the
	// same -mix value as before the row existed. false = always listed.
	quiet bool
	// gen fills the event from the draw: exactly the draws the kind's old
	// genFaults case made, in the same order (H1: a moved draw changes every
	// seed's trace). node is the node the draw picked, srv the server count.
	// Never nil.
	gen func(r *rand.Rand, e *FaultEvent, node, srv int, dur durDraw)
	// apply appends the event to the Config and traces it (applyFaults).
	// Never nil.
	apply func(s *Sim, e FaultEvent)
	// validate reports the event's plan errors through bad (Plan.Validate's
	// bad: "fault <i> (<kind> at <at>): <msg>"). Never nil.
	validate func(e FaultEvent, bad func(string, ...any))
	// describe renders the event's tail after the time and kind columns
	// (FaultEvent.String). Never nil.
	describe func(e FaultEvent, b *strings.Builder)
}

// faultKinds is the fault-kind table, one row per kind the seeded random
// draw can pick, in genFaults' draw order. That order is part of the trace
// contract (H1, A3): genFaults maps a drawn integer onto these rows the way
// a stream number is mapped, so the table is APPEND-ONLY — never insert,
// reorder or remove a row. The last row is the fall-through: like the old
// switch's default arm, it is chosen when the draw's k reaches the end of
// the walk, so its weight is never read by the walk itself.
//
// The op fault kinds (their own table, opKinds in opkinds.go) and the disk
// pick (pick.go) are not rows: no mix weight draws them, and they reach
// plans through the arm flags, not genFaults. A new fault kind is one row here plus its engine
// effect; its FaultMix weight starts at 0, which draws exactly as before.
var faultKinds = []faultKind{
	{
		kind: FPartition, mix: "partition", window: true, weight: func(m *FaultMix) *int { return &m.Partition },
		gen: func(r *rand.Rand, e *FaultEvent, node, srv int, dur durDraw) {
			// a random minority
			sz := 1
			if srv > 3 {
				sz += r.IntN((srv - 1) / 2)
			}
			e.Kind, e.Nodes = FPartition, r.Perm(srv)[:sz]
			e.Dur = dur(200*time.Millisecond, 3*time.Second)
		},
		apply: func(s *Sim, e FaultEvent) {
			at, d := e.At.D(), e.Dur.D()
			s.cfg.Net.Partitions = append(s.cfg.Net.Partitions, Partition{From: at, To: at + d, Side: e.Nodes})
			s.tracef("sim", trace.FmtPlanPartition, e.Nodes, at, at+d)
		},
		validate: func(e FaultEvent, bad func(string, ...any)) {
			if len(e.Nodes) == 0 {
				bad("want at least one node")
			}
			if e.Dur <= 0 {
				bad("want dur > 0")
			}
		},
		describe: func(e FaultEvent, b *strings.Builder) {
			fmt.Fprintf(b, " %s cut off for %v", e.nodeStr(), e.Dur)
		},
	},
	{
		kind: FOneWay, mix: "oneway", window: true, weight: func(m *FaultMix) *int { return &m.OneWay },
		gen: func(r *rand.Rand, e *FaultEvent, node, srv int, dur durDraw) {
			e.Kind, e.Nodes = FOneWay, []int{node}
			e.Dur = dur(200*time.Millisecond, 3*time.Second)
		},
		apply: func(s *Sim, e FaultEvent) {
			at, d := e.At.D(), e.Dur.D()
			s.cfg.Net.Partitions = append(s.cfg.Net.Partitions, Partition{From: at, To: at + d, Side: []int{e.Nodes[0]}, OneWay: true})
			s.tracef("sim", trace.FmtPlanOneWayPartition, e.Nodes[0], at, at+d)
		},
		validate: validateOneWindow,
		describe: func(e FaultEvent, b *strings.Builder) {
			fmt.Fprintf(b, " %s->* dropped for %v", e.nodeStr(), e.Dur)
		},
	},
	{
		kind: FIsolate, mix: "leader", window: true, weight: func(m *FaultMix) *int { return &m.IsolateLeader },
		gen: func(r *rand.Rand, e *FaultEvent, node, srv int, dur durDraw) {
			e.Kind = FIsolate
			e.Dur = dur(500*time.Millisecond, 4*time.Second)
			e.OneWay = r.IntN(3) == 0
		},
		apply: func(s *Sim, e FaultEvent) {
			at, d := e.At.D(), e.Dur.D()
			s.cfg.Net.Partitions = append(s.cfg.Net.Partitions, Partition{From: at, To: at + d, Leader: true, OneWay: e.OneWay})
			s.tracef("sim", trace.FmtPlanIsolateLeader, e.OneWay, at, at+d)
		},
		validate: func(e FaultEvent, bad func(string, ...any)) {
			if len(e.Nodes) != 0 {
				bad("isolate-leader resolves its node at run time; nodes must be empty")
			}
			if e.Dur <= 0 {
				bad("want dur > 0")
			}
		},
		describe: func(e FaultEvent, b *strings.Builder) {
			fmt.Fprintf(b, " current leader cut off for %v oneway=%v", e.Dur, e.OneWay)
		},
	},
	{
		kind: FKill, mix: "kill", weight: func(m *FaultMix) *int { return &m.Kill },
		gen: func(r *rand.Rand, e *FaultEvent, node, srv int, dur durDraw) {
			e.Kind, e.Nodes = FKill, []int{node}
			e.Dur = dur(100*time.Millisecond, 2*time.Second)
		},
		apply: func(s *Sim, e FaultEvent) {
			at, d := e.At.D(), e.Dur.D()
			s.cfg.Kills = append(s.cfg.Kills, Kill{Node: e.Nodes[0], At: at, RestartAt: restartAt(at, d)})
			s.tracef("sim", trace.FmtPlanKill, e.Nodes[0], at, restartAt(at, d))
		},
		validate: validateKill,
		describe: describeKill,
	},
	{
		kind: FPowerLoss, mix: "power", weight: func(m *FaultMix) *int { return &m.PowerLoss },
		gen: func(r *rand.Rand, e *FaultEvent, node, srv int, dur durDraw) {
			e.Kind, e.Nodes = FPowerLoss, []int{node}
			e.Dur = dur(100*time.Millisecond, 2*time.Second)
		},
		apply: func(s *Sim, e FaultEvent) {
			at, d := e.At.D(), e.Dur.D()
			s.cfg.Kills = append(s.cfg.Kills, Kill{Node: e.Nodes[0], At: at, RestartAt: restartAt(at, d), PowerLoss: true})
			s.tracef("sim", trace.FmtPlanPowerLoss, e.Nodes[0], at, restartAt(at, d))
		},
		validate: validateKill,
		describe: describeKill,
	},
	{
		kind: FPowerLossAll, mix: "powerall", weight: func(m *FaultMix) *int { return &m.PowerLossAll },
		gen: func(r *rand.Rand, e *FaultEvent, node, srv int, dur durDraw) {
			e.Kind = FPowerLossAll
			for nd := 0; nd < srv; nd++ {
				e.Nodes = append(e.Nodes, nd)
				e.Durs = append(e.Durs, dur(100*time.Millisecond, 1500*time.Millisecond))
			}
		},
		apply: func(s *Sim, e FaultEvent) {
			at := e.At.D()
			for i, nd := range e.Nodes {
				s.cfg.Kills = append(s.cfg.Kills, Kill{Node: nd, At: at, RestartAt: restartAt(at, e.Durs[i].D()), PowerLoss: true})
			}
			s.tracef("sim", trace.FmtPlanPowerLossAll, at)
		},
		validate: func(e FaultEvent, bad func(string, ...any)) {
			if len(e.Nodes) == 0 || len(e.Durs) != len(e.Nodes) {
				bad("want one restart delay (durs) per node")
			}
			for _, d := range e.Durs {
				if d < 0 {
					bad("negative restart delay %v", d)
				}
			}
		},
		describe: func(e FaultEvent, b *strings.Builder) {
			fmt.Fprintf(b, " %s, restarts after %v", e.nodeStr(), e.Durs)
		},
	},
	{
		kind: FPause, mix: "pause", window: true, weight: func(m *FaultMix) *int { return &m.Pause },
		gen: func(r *rand.Rand, e *FaultEvent, node, srv int, dur durDraw) {
			e.Kind, e.Nodes = FPause, []int{node}
			e.Dur = dur(100*time.Millisecond, 3*time.Second)
		},
		apply: func(s *Sim, e FaultEvent) {
			at, d := e.At.D(), e.Dur.D()
			s.cfg.Pauses = append(s.cfg.Pauses, Pause{Node: e.Nodes[0], At: at, Dur: d})
			s.tracef("sim", trace.FmtPlanPause, e.Nodes[0], at, d)
		},
		validate: validateOneWindow,
		describe: func(e FaultEvent, b *strings.Builder) {
			fmt.Fprintf(b, " %s for %v", e.nodeStr(), e.Dur)
		},
	},
	{
		kind: FClockStep, mix: "clock", weight: func(m *FaultMix) *int { return &m.ClockStep },
		gen: func(r *rand.Rand, e *FaultEvent, node, srv int, dur durDraw) {
			e.Kind, e.Nodes = FClockStep, []int{node}
			e.Mono = dur(100*time.Millisecond, 5*time.Second)
			e.Real = Dur(time.Duration(r.Int64N(int64(2*time.Hour))) - time.Hour)
		},
		apply: func(s *Sim, e FaultEvent) {
			at := e.At.D()
			s.cfg.ClockSteps = append(s.cfg.ClockSteps, ClockStep{Node: e.Nodes[0], At: at, Mono: e.Mono.D(), Real: e.Real.D()})
			s.tracef("sim", trace.FmtPlanClockStep, e.Nodes[0], at, e.Mono.D(), e.Real.D())
		},
		validate: func(e FaultEvent, bad func(string, ...any)) {
			if len(e.Nodes) != 1 {
				bad("want exactly one node, have %v", e.Nodes)
			}
			if e.Mono < 0 {
				bad("monotonic clock step must be >= 0")
			}
		},
		describe: func(e FaultEvent, b *strings.Builder) {
			fmt.Fprintf(b, " %s mono+%v real%+v", e.nodeStr(), e.Mono, e.Real.D())
		},
	},
	{
		kind: FSlowDisk, mix: "slowdisk", window: true, weight: func(m *FaultMix) *int { return &m.SlowDisk },
		gen: func(r *rand.Rand, e *FaultEvent, node, srv int, dur durDraw) {
			e.Kind, e.Nodes = FSlowDisk, []int{node}
			e.Dur = dur(500*time.Millisecond, 4*time.Second)
			e.Factor = 20 + r.IntN(80)
		},
		apply: func(s *Sim, e FaultEvent) {
			at, d := e.At.D(), e.Dur.D()
			s.cfg.SlowDisks = append(s.cfg.SlowDisks, SlowDisk{Node: e.Nodes[0], At: at, Dur: d, Factor: e.Factor})
			s.tracef("sim", trace.FmtPlanSlowDisk, e.Nodes[0], e.Factor, at, d)
		},
		validate: validateFactorWindow,
		describe: func(e FaultEvent, b *strings.Builder) {
			fmt.Fprintf(b, " %s fsync x%d for %v", e.nodeStr(), e.Factor, e.Dur)
		},
	},
	// The persistent disk kinds come after every pre-D8 kind, so a mix with
	// their weights 0 picks, and draws, exactly as before.
	{
		kind: FDiskFull, mix: "diskfull", disk: true, weight: func(m *FaultMix) *int { return &m.DiskFull },
		gen:      genDiskKind(FDiskFull),
		apply:    applyDiskState,
		validate: validateDiskState,
		describe: describeDiskState,
	},
	{
		kind: FBadRange, mix: "badrange", disk: true, weight: func(m *FaultMix) *int { return &m.BadRange },
		gen: func(r *rand.Rand, e *FaultEvent, node, srv int, dur durDraw) {
			// The node's largest file, from a sector-aligned offset in its
			// first 64 KiB to its end: where a log or database lives.
			e.Kind, e.Nodes = FBadRange, []int{node}
			e.Dur = dur(500*time.Millisecond, 4*time.Second)
			e.From = 512 * r.Int64N(128)
		},
		apply:    applyDiskState,
		validate: validateDiskState,
		describe: describeDiskState,
	},
	{
		kind: FFSReadonly, mix: "fsro", disk: true, weight: func(m *FaultMix) *int { return &m.FSReadonly },
		gen:      genDiskKind(FFSReadonly),
		apply:    applyDiskState,
		validate: validateDiskState,
		describe: describeDiskState,
	},
	{
		kind: FFSShutdown, mix: "fsshutdown", disk: true, weight: func(m *FaultMix) *int { return &m.FSShutdown },
		gen:      genDiskKind(FFSShutdown),
		apply:    applyDiskState,
		validate: validateDiskState,
		describe: describeDiskState,
	},
	{
		// Appended after fsshutdown (plan fault-kinds-1120, PR-A2): at
		// weight 0 its band is empty, so every earlier mix draws exactly as
		// before (H1). It was the fall-through row until cross-file.
		kind: FSlowIO, mix: "slowio", window: true, quiet: true, weight: func(m *FaultMix) *int { return &m.SlowIO },
		gen: func(r *rand.Rand, e *FaultEvent, node, srv int, dur durDraw) {
			e.Kind, e.Nodes = FSlowIO, []int{node}
			e.Dur = dur(500*time.Millisecond, 4*time.Second)
			e.Factor = 20 + r.IntN(80)
		},
		apply: func(s *Sim, e FaultEvent) {
			at, d := e.At.D(), e.Dur.D()
			s.cfg.SlowIOs = append(s.cfg.SlowIOs, SlowIO{Node: e.Nodes[0], At: at, Dur: d, Factor: e.Factor})
			s.tracef("sim", trace.FmtPlanSlowIO, e.Nodes[0], e.Factor, at, d)
		},
		validate: validateFactorWindow,
		describe: func(e FaultEvent, b *strings.Builder) {
			fmt.Fprintf(b, " %s read/write/op x%d for %v", e.nodeStr(), e.Factor, e.Dur)
		},
	},
	{
		// The fall-through row since PR-C (plan fault-kinds-1120), appended
		// after slow-io: at weight 0 its band is empty, so every earlier mix
		// draws exactly as before (H1). A point event (not a window, not a
		// disk state): it sets the node's next crash's pick
		// (disk.FS.SetCrashPick) and draws nothing past the node.
		kind: FCrossFile, mix: "crossfile", quiet: true, weight: func(m *FaultMix) *int { return &m.CrossFile },
		gen: func(r *rand.Rand, e *FaultEvent, node, srv int, dur durDraw) {
			e.Kind, e.Nodes = FCrossFile, []int{node}
		},
		apply: func(s *Sim, e FaultEvent) {
			at := e.At.D()
			s.cfg.DiskFaults = append(s.cfg.DiskFaults, DiskFault{Node: e.Nodes[0], Kind: FCrossFile, At: at, Path: e.Path, Path2: e.Path2})
			s.tracef("sim", trace.FmtPlanCrossFile, e.Nodes[0], guestStr(e.Path), guestStr(e.Path2), at)
		},
		validate: func(e FaultEvent, bad func(string, ...any)) {
			if len(e.Nodes) != 1 {
				bad("want exactly one node, have %v", e.Nodes)
			}
			if e.Dur != 0 {
				bad("a point event: want no dur")
			}
			if e.Path != "" && e.Path == e.Path2 {
				bad("path and path2 name one file")
			}
		},
		describe: func(e FaultEvent, b *strings.Builder) {
			p, p2 := e.Path, e.Path2
			if p == "" {
				p = "(largest unsynced file)"
			}
			if p2 == "" {
				p2 = "(latest pending file)"
			}
			fmt.Fprintf(b, " %s next crash loses %s, keeps %s", e.nodeStr(), p, p2)
		},
	},
}

// genDiskKind is the gen of the plain persistent disk kinds: one node, one
// window, no other draw.
func genDiskKind(kind string) func(r *rand.Rand, e *FaultEvent, node, srv int, dur durDraw) {
	return func(r *rand.Rand, e *FaultEvent, node, srv int, dur durDraw) {
		e.Kind, e.Nodes = kind, []int{node}
		e.Dur = dur(500*time.Millisecond, 4*time.Second)
	}
}

// applyDiskState is the apply of the persistent disk kinds: the fault on
// every named node's disk, traced as applyFaults always traced it.
func applyDiskState(s *Sim, e FaultEvent) {
	at, d := e.At.D(), e.Dur.D()
	for _, nd := range e.Nodes {
		s.cfg.DiskFaults = append(s.cfg.DiskFaults, DiskFault{Node: nd, Kind: e.Kind, At: at, Dur: d, Path: e.Path, From: e.From, To: e.To})
	}
	where := ""
	if e.Kind == FBadRange {
		where = fmt.Sprintf(" path=%s [%d,%d)", guestStr(e.Path), e.From, e.To)
	}
	s.tracef("sim", trace.FmtPlanGeneric, e.Kind, e.Nodes, where, at, d)
}

// validateDiskState is the validate of the persistent disk kinds.
func validateDiskState(e FaultEvent, bad func(string, ...any)) {
	if len(e.Nodes) == 0 {
		bad("want at least one node")
	}
	if e.Dur < 0 {
		bad("negative dur")
	}
}

// describeDiskState is the describe of the persistent disk kinds.
func describeDiskState(e FaultEvent, b *strings.Builder) {
	b.WriteString(" " + e.nodeStr())
	if e.Kind == FBadRange {
		p, to := e.Path, fmt.Sprint(e.To)
		if p == "" {
			p = "(largest file)"
		}
		if e.To <= 0 {
			to = "end"
		}
		fmt.Fprintf(b, " %s [%d,%s)", p, e.From, to)
	}
	if e.Dur == 0 {
		b.WriteString(" until the end")
	} else {
		fmt.Fprintf(b, " for %v", e.Dur)
	}
}

// validateOneWindow is the validate of the one-node, one-window kinds
// (oneway, pause).
func validateOneWindow(e FaultEvent, bad func(string, ...any)) {
	if len(e.Nodes) != 1 {
		bad("want exactly one node, have %v", e.Nodes)
	}
	if e.Dur <= 0 {
		bad("want dur > 0")
	}
}

// validateFactorWindow is the validate of the one-node, one-window, scaled
// kinds (slow-disk, slow-io).
func validateFactorWindow(e FaultEvent, bad func(string, ...any)) {
	validateOneWindow(e, bad)
	if e.Factor < 1 {
		bad("want factor >= 1")
	}
}

// validateKill is the validate of the kill kinds (kill, power-loss).
func validateKill(e FaultEvent, bad func(string, ...any)) {
	if len(e.Nodes) != 1 {
		bad("want exactly one node, have %v", e.Nodes)
	}
	if e.Dur < 0 {
		bad("negative restart delay")
	}
}

// describeKill is the describe of the kill kinds (kill, power-loss).
func describeKill(e FaultEvent, b *strings.Builder) {
	fmt.Fprintf(b, " %s, %s", e.nodeStr(), restartStr(e.Dur))
}

// kindRow returns the table row of kind, or nil when kind is not a kind the
// seeded draw picks (an op fault, a disk pick, or unknown).
func kindRow(kind string) *faultKind {
	for i := range faultKinds {
		if faultKinds[i].kind == kind {
			return &faultKinds[i]
		}
	}
	return nil
}

// mixRow returns the table row whose -mix name is name, or nil.
func mixRow(name string) *faultKind {
	for i := range faultKinds {
		if faultKinds[i].mix == name {
			return &faultKinds[i]
		}
	}
	return nil
}
