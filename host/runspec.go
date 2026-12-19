package host

import (
	"time"

	"go.escoza.com/mangosim/disk"
)

// RunSpec is Config's identity half: a setting here can change the trace of a run that finishes.
type RunSpec struct {
	Seed      uint64                  // the master seed every random stream derives from
	Nodes     int                     // the node count; ids are 0..Nodes-1
	Args      func(node int) []string // guest argv (without argv[0])
	StopAt    time.Duration           // virtual stop time
	Net       NetConfig               // the simulated network between the nodes
	Kills     []Kill                  // the explicit kills and restarts
	RandKills int                     // seeded random kill+restart of a follower
	// RandKillWindow is the span after 100 ms in which a random kill starts
	// (default 1.2 s, the span every earlier trace was drawn with).
	RandKillWindow time.Duration
	Pauses         []Pause     // the scheduling pauses
	ClockSteps     []ClockStep // the clock jumps
	SlowDisks      []SlowDisk  // the slow-disk windows
	DiskFaults     []DiskFault // the persistent disk fault states
	// SlowIOs are the slow-io windows (FSlowIO): each scales one node's
	// read, write and metadata-call latency. Off by default (nil), changes
	// no trace: an empty list schedules nothing and draws nothing.
	SlowIOs []SlowIO
	Disk    disk.Mode // every node's disk model (disk.Mode)
	// DiskPicks replace the outcomes of single disk ops, named by node and
	// the op's number on its disk (pick.go, disk.FS.SetPicks); a plan's
	// disk-pick events add to them. Nil, the default, changes nothing:
	// every trace is as before.
	DiskPicks []DiskPick
	// Servers bounds the nodes the seeded random faults pick from: the
	// random partitions (Net.RandPartitions), the random kills (RandKills)
	// and the RandFaults mix draw only nodes 0..Servers-1, so higher ids
	// (e.g. a client node) are never faulted by them. 0 means all nodes
	// (Servers = Nodes), so nothing changes. It does not gate the
	// rate-based faults — the disk ones (Disk.EIOProb, ENOSPCProb,
	// LostFsyncProb, torn writes) and the net ones (Net.DropProb,
	// SlowProb, LossProb, ResetProb) — which still hit every node, a
	// client included, nor explicit Net.Partitions, Kills and plan
	// entries, which may name any node. Outside 0..Nodes it is refused
	// (checkFaults).
	Servers int
	// RandFaults adds that many seeded random faults of mixed kinds in
	// [FaultFrom, FaultTo) (see planRandom).
	RandFaults         int
	FaultFrom, FaultTo time.Duration // the span the seeded random faults are drawn in (empty: [500ms, StopAt/2))
	FaultMix           FaultMix      // the kind weights of the RandFaults draws (zero: DefaultMix)
	// Plan, if set, replaces the seeded random faults (RandFaults) with an
	// explicit fault plan (plan.go). Not supported with a Branch re-seed.
	Plan       *Plan
	TraceSched bool // trace a line at each scheduler step
	// Sched is the run-queue order a guest built with the stdoverlay sched
	// set gets from mangosim.sched_seed (sched.go): "" or "random" (uniform),
	// "fifo" (Go's order), "pct:<d>" (priorities with d change points,
	// 0 <= d <= 16) or "pct:<d>/<h>" (the same over the first h picks,
	// 1 <= d <= 16, 1 <= h < 1048576); see ParseSched. A guest without the
	// set never asks, so it does not change its trace.
	Sched string
	// NetSched is the message-order search (netsched.go, SPEC-netsched.md):
	// "" (the default) is off and changes no trace; "pctcp:<d>" gives each
	// directed node pair one latency drawn from its own stream and demotes
	// the sending pair at d-1 random times (1 <= d <= NetSchedMaxDepth); see
	// ParseNetSched. On, it needs StopAt > 0 and no Branch.
	NetSched string
	// Yield is the percent chance (0 to YieldMax) that a guest built with
	// the stdoverlay yield set calls Gosched at each yield point (yield.go;
	// Q5, experimental). 0, the default, is off. A guest without the set
	// never asks, so it does not change its trace.
	Yield uint32
	// ClockCharge makes guest time move during compute (the plan document).
	// 0 (the default) is off and changes nothing. Else
	// every clock_time_get adds a draw uniform in [1ns, 2*ClockCharge] (mean
	// about ClockCharge, never 0) to that node's compute skew, which both
	// clock ids include and poll_oneoff deadlines subtract, so guest time is
	// strictly monotonic per node and timers stay consistent with it. s.now,
	// the scheduler and trace timestamps are untouched. The draws come from
	// PCG stream (Seed, clockChargeStream) in the order the node reads the
	// clock, so they depend on the seed only. A trace recorded with it must be
	// replayed with it (mangosim exec records Header.Exec["clock_charge"]). Must
	// be >= 0.
	ClockCharge time.Duration
	// ClockStep makes guest time move during compute, at a fixed rate.
	// 0 (the default) is off and changes nothing. Else every clock_time_get
	// adds ClockStep to that node's compute skew — no draw, no stream; the
	// seed does not enter — which both clock ids include and the abstime
	// poll_oneoff deadlines subtract (a relative deadline is s.now + timeout,
	// no skew in it), so guest time is strictly monotonic per node and timers
	// stay consistent with it. File times (writeFilestat) include the compute
	// skew only while this knob is on: a ClockCharge-only run keeps the stat
	// times writeFilestat had before the knob. While it is on, a file written
	// after a reading never stats earlier than it — unless the run also has a
	// realtime clock-step fault (Config.ClockSteps, plan clock-step): the
	// fault's realOff moves the reading, and writeFilestat does not add it.
	// s.now, the scheduler and trace timestamps are untouched. The advance is
	// the same at every read, so a ratio between two spans the guest measures
	// stays a property of the code, not of the seed. Must be >= 0.
	ClockStep time.Duration
	// ClockPhase moves the realtime clock's start per seed. ClockPhaseNone
	// (the default) is off and changes nothing: realtime starts at epoch,
	// 2026-01-01T00:00:00Z, and every trace is byte-identical to before the
	// knob. ClockPhaseSeed adds a phase drawn once at init from PCG stream
	// (Seed, clockPhaseStream), uniform in [0, 180 days) with a nanosecond
	// part, to the realtime clock (clock_time_get id 0), file times and
	// realtime poll_oneoff deadlines. It does not move the monotonic clock,
	// timers, s.now, the scheduler or trace timestamps; the clock-skew fault
	// (realOff) and ClockCharge add on top. A trace recorded with it must be
	// replayed with it (mangosim exec records Header.Exec["clock_phase"]).
	ClockPhase ClockPhaseMode
	// Epoch moves the realtime clock's start (clockphase.go): time.Now's
	// wall time, file times and realtime poll_oneoff deadlines begin at
	// Epoch. It does not move the monotonic clock, timers, s.now, the
	// scheduler or trace timestamps; ClockPhase and the clock-skew fault
	// (realOff) add on top. The zero value (the default) keeps the
	// constant epoch, 2026-01-01T00:00:00Z, so every trace is byte-identical
	// to a run without the knob. Whole seconds in UTC in
	// [2000-01-01T00:00:00Z, 2100-01-01T00:00:00Z), or refused (checkEpoch).
	// A trace recorded with it must be replayed with it (mangosim exec
	// records Header.Exec["clock_epoch"], only when set).
	Epoch time.Time
	// SpinYield bounds how long a node that spins on non-blocking host calls
	// can freeze virtual time (spinyield.go; the plan document).
	// 0 (the default) is off and changes nothing. Else after every
	// spinYieldAfter host calls without a real block (poll_oneoff, an fsync
	// wait, proc_wait), the node blocks in a host wait of SpinYield virtual
	// time, so the other nodes, timers and faults run. It cannot make the
	// spinner's own goroutines switch. 0 to SpinYieldMax. A trace recorded
	// with it must be replayed with it (mangosim exec records
	// Header.Exec["spinyield"]).
	SpinYield time.Duration
	// Liveness, if set, runs the liveness phase (liveness.go): at At, heal a
	// quorum core and make every non-core fault permanent. Plan.Liveness,
	// when set, wins. nil (the default) is off and changes no trace.
	Liveness *LivenessSpec
	// Supervisor, if set, restarts a server whose main guest exits by itself
	// with a failure code, Delay later, at most Max times per server: over
	// the whole run while Interval is 0, else inside one fixed window of
	// Interval virtual time (supervisor.go). Plan.Supervisor, when set,
	// wins. nil (the default) is off and changes no trace.
	Supervisor *SupervisorSpec
	// Branch, if set, re-seeds every random stream at a scheduler point
	// (snapshot.go). Seeded random faults (RandFaults) are then planned at
	// that point from the new seed instead of at time 0.
	Branch *Branch
	// Env is extra guest environment ("K=V"). The guest's Go runtime reads
	// GOGC and GOMEMLIMIT from it, so it is part of the run's identity: a
	// different GOGC changes GC timing and so goroutine interleavings inside
	// the guest, which can change the trace. Unset (the default) leaves the
	// guest environment empty, as before.
	Env []string
	// MemPages, if non-zero, caps each guest's linear memory at that many
	// 64 KiB pages, grown on demand (no preallocation, so an incarnation
	// costs the host only what its guest used). Zero keeps wazero's default
	// (4 GiB cap). It never changes a trace unless the guest asks past the
	// cap (it then dies out of memory); Result.MemCapHit names the
	// incarnations that did, and those whose module's minimum is already
	// past the cap (refused at instantiation, exit 255; memcap.go).
	MemPages uint32
	// Files are put on every node's simulated disk before the run starts
	// (disk.FS.Preload: durable, no fault draws, no randomness), in order.
	// mangosim exec preloads the package directory under test and TMPDIR.
	// Nil (the default) leaves the disks empty, as before.
	Files []File
	// StrictUnsupported makes the first call to a function the host does
	// not implement (the WASI path_symlink, and the stubs of the
	// stdoverlay syscall set: Statfs, UnixRights) end that guest: the host
	// stops it with exit code UnsupportedExit and records the call in
	// Result.Unsupported. Without it the call returns ENOSYS and the guest
	// carries on (it may fall back). mangosim exec sets it, so that a run is
	// unsupported only when the host itself ended it.
	StrictUnsupported bool
	// Arm, if set, holds per-op disk and network faults back until a fault
	// window opens and makes each injected one a replayable plan event
	// (arm.go). Nil (the default) changes nothing.
	Arm *Arm
	// Crash is what the host does when a guest opens a crash scope
	// (mangosim.crash_arm, crashscope.go): CrashOff, CrashSeeded or
	// CrashPlan. It changes nothing for a guest that never opens one (R2).
	// The zero value, CrashUnset, refuses a guest that imports crash_arm, so
	// every caller sets it (internal/codecheck TestCrashModeEveryConfig).
	Crash CrashMode
	// Argv0 is every node's argv[0] (default "guest"). mangosim exec sets
	// SelfExe, so that exec.Command(os.Args[0], ...) spawns the test binary
	// itself as a child process (proc.go).
	Argv0 string
}
