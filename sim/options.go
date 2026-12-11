// Run options: the raft run's option struct, its defaults and the table
// (table.go) the writers (writers.go) are generated from.

package sim

import (
	"context"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

// RaftOptions are the options of one raft-style run: every field a run
// option flag sets, plus the harness-side knobs (Ctx, Prof, ...) that are not
// run identity. Table holds one row per field; Register, Args, RunID and
// HostConfig are generated from it. It is not named Options because that is
// Sweep's seed range.
//
// Experimental: part of the raft sweep's option set (rows 5 and 6 of
// sim/SPEC.md Covers); it may change or be removed in any 0.x release
// (docs/compatibility.md).
type RaftOptions struct {
	Servers   int     // raft servers (3 or 5); 0 = 3
	Faults    int     // random faults per run
	Bugs      string  // guest -bug flags
	Torn      bool    // torn writes on power loss
	LostFsync float64 // probability an fsync is silently lost; 0 = off
	Ext4      bool    // file fsync commits the namespace journal
	// FS is the filesystem profile (disk.Mode.FS, flag -fs; grounding rows
	// D1, D2, P2): ext4 or xfs as measured on Linux 6.1; posix (0, the
	// strict model) is stricter than both. Defaults() sets
	// disk.DefaultModel()'s FS.
	FS         disk.FSProfile
	Mix        host.FaultMix // weights of the random fault kinds; zero = host.DefaultMix
	MixSpec    string        // the -mix flag that produced Mix (for replay lines)
	ReadMode   string        // read path: "log", "barrier" or "mix"; "" = mix
	StopAt     time.Duration // virtual run length; 0 = 20s
	ExtraArgs  []string      // extra flags appended to every guest's command line; nil = none
	TraceSched bool          // true = trace scheduler steps (flag -sched)
	NoNetFault bool          // no random delay spikes / drops
	// Picks replace single disk ops' outcomes (host.Config.DiskPicks,
	// flag -faultpick); nil = none, every trace as before.
	Picks []host.DiskPick

	// X1 faults, all off by default (and then draw no randomness, so older
	// seeds keep their traces).
	EIO      float64       // per-op probability of an injected EIO
	ENOSPC   float64       // per-op probability of an injected ENOSPC
	FsyncLat time.Duration // mean fsync latency (virtual)
	// FsyncErr is the failed-fsync model (disk.Mode.FsyncErr; D6). Posix
	// (0, the strict model) draws nothing new; Defaults() sets
	// disk.DefaultModel()'s FsyncErr.
	FsyncErr disk.FsyncErrMode
	// TornProfile is the torn-crash rule (disk.Mode.TornProfile; D7); a
	// non-zero profile needs Torn (checkTorn, disk.Mode.Check). Posix, the
	// default, keeps every seed's trace.
	TornProfile disk.TornProfileMode
	Drop        float64 // per-segment probability of a hard drop (conn reset after RTO)
	PartDrops   bool    // partitions drop segments instead of holding them
	// SYNReturn is host.NetConfig.SYNReturn (-synreturn): a handshake needs
	// its return path. Off, the default, keeps every seed's trace.
	SYNReturn bool
	// NetClose is how sockets close (host.NetConfig.Close; D10). Posix,
	// the default, keeps every seed's trace.
	NetClose host.CloseMode
	// PowerLoss is what a power loss does to the network (host.NetConfig.
	// PowerLoss; D11): reset, the default, keeps every seed's trace; silent
	// sends nothing, so peers wait for a deadline or the keepalive.
	PowerLoss host.PowerLossMode
	// KeepAlive is the silent mode's keepalive (host.NetConfig.KeepAlive):
	// 0 is Go's default (150 s), -1 never.
	KeepAlive time.Duration
	// ClockCharge is host.Config.ClockCharge (-clockcharge). 0, the
	// default, is off and keeps every seed's trace.
	ClockCharge time.Duration
	// ClockPhase is host.Config.ClockPhase (-clockphase). None, the
	// default, is off and keeps every seed's trace.
	ClockPhase host.ClockPhaseMode
	// SpinYield is host.Config.SpinYield (-spinyield). 0, the default, is
	// off and keeps every seed's trace.
	SpinYield time.Duration
	// ReadLat is host.Config.Disk.ReadLat (-readlat): the mean virtual time
	// of one disk read. 0, the default, is off and keeps every seed's trace.
	ReadLat time.Duration
	// WriteLat is host.Config.Disk.WriteLat (-writelat): the mean virtual
	// time of one disk write. 0, the default, is off and keeps every seed's
	// trace.
	WriteLat time.Duration
	// OpLat is host.Config.Disk.OpLat (-oplat): the mean virtual time of one
	// metadata disk call (open, stat, readdir, truncate, rename, unlink,
	// mkdir). 0, the default, is off and keeps every seed's trace.
	OpLat time.Duration
	// Watchdog is host.Config.Watchdog (the D4 watchdog; nightly's `watchdog`
	// config arms it per run). 0, the default, is off and keeps every seed's
	// trace. Like Ctx it is a harness-side bound, not run identity: no
	// replay command carries it (a stopped run is quarantined, never
	// replayed).
	Watchdog time.Duration
	// Sched is the run-queue order of a guest built with the stdoverlay
	// sched set (host.Config.Sched; ParseSched): "" or "random" (the
	// default, every seed's trace), "fifo", "pct:<d>" or "pct:<d>/<h>"
	// (h, the span the change points spread over). Flag -schedmode; the
	// trace-steps bool -sched is TraceSched.
	Sched string
	// Yield is host.Config.Yield (-yield): the percent chance that a guest
	// built with the stdoverlay yield set yields at each yield point (Q5,
	// experimental). 0, the default, is off and keeps every seed's trace.
	Yield  uint32
	GetPut bool       // client sends puts as GET, the pre-X1 behaviour (see raftguest -getput)
	Prof   *host.Prof // wall-time profile collector (host.Config.Prof); nil = off
	Fast   bool       // true = instantiate guests from a cached initial memory image (host.Config.Fast)
	// Compiler is the compile cache and runtime pool the run uses
	// (host.Config.Compiler); nil = host.DefaultCompiler(). Not a CLI flag.
	Compiler *host.Compiler
	// DiskTap is host.Config.DiskTap: the reader a replay shows the node
	// disks to (mangosim replay -keep-disk). Observation only: a tap changes
	// no trace, and no flag or header arg carries it. nil = none.
	DiskTap host.DiskTap
	// GOGC ("off", "400", ...) is the guest's GC target; "" leaves the guest
	// environment empty. Any non-empty guest environ (even GOGC=100) can
	// change raft traces versus an empty one. MemMiB caps each guest's
	// linear memory, grown on demand (0 = wazero default 4 GiB). GuestProf samples guest
	// stacks. All are host.Config pass-throughs.
	GOGC      string
	MemMiB    int             // guest linear memory cap, MiB, grown on demand; 0 = wazero default 4 GiB
	GuestProf *host.GuestProf // guest stack sampler (host.Config.GuestProf); nil = off
	// Ctx, if cancellable, stops a run that exceeds it, even a guest spinning
	// without yielding (host.Config.Ctx). It never changes a finished trace.
	Ctx context.Context
	// WallLimit is host.Config.WallLimit: the run is stopped at the first
	// scheduler step past this much wall time, without the termination
	// checks Ctx compiles in, so a guest that does not yield is not bounded
	// by it. 0, the default, is off. Like Ctx and Watchdog it is a
	// harness-side bound, not run identity: it never changes a finished
	// trace and no replay command carries it.
	WallLimit time.Duration
	// Wakes collects poll_oneoff and wakeup statistics (observation only).
	Wakes *host.WakeStats
	// Branch: run seed BaseSeed until Branch.At, then re-seed with the run's
	// seed (host.Branch). With Fork, the prefix runs once and every seed is
	// forked from a snapshot; without it each seed re-runs the prefix.
	Branch   *host.Branch
	BaseSeed uint64 // seed the prefix runs under when Branch is set
	// Plan, if set, replaces the seeded random faults (D2). Run it with
	// seed Plan.Seed; Faults and Mix are then ignored (the plan's generator
	// stands in for them).
	Plan *host.Plan

	// Swarm draws this run's configuration from the seed (Q6): rates, mix,
	// fault count, servers and clients, and the modes named in SwarmModes
	// (host.SwarmMode*). The draw is host.SwarmDraw(seed, o.SwarmSpace()),
	// applied over o before Config is built (ApplySwarm); everything it
	// sets is written back as explicit flags (SwarmHeaderArgs, PlanFor,
	// ReplayCommand), so a swarm run replays and shrinks as an ordinary
	// run. Off, nothing is drawn and every trace is as before. It does not
	// combine with Plan or Branch.
	Swarm      bool
	SwarmModes []string // swarm modes (host.SwarmMode*) the draw may set; nil = none

	// Liveness runs the liveness phase (K5, host.LivenessSpec): at
	// LivenessAt a quorum core heals and must make progress within
	// LivenessBound. On, the run stops no earlier than At+Bound+5s and the
	// client issues ops until At+Bound (LivenessConfig). Off, nothing is
	// drawn and every trace is as before.
	Liveness      bool
	LivenessAt    time.Duration // virtual time of the phase; 0 = 14s (the fault window's end + 1s)
	LivenessBound time.Duration // virtual time the core has to make progress; 0 = 6s

	// RestartOnExit is the supervisor restart (host.SupervisorSpec): a
	// server whose guest exits by itself with a failure code restarts
	// RestartDelay later, at most RestartMax times per server — over the
	// whole run, or inside RestartInterval's fixed window when it is set
	// (host.SupervisorSpec names the deviations from systemd's
	// StartLimitIntervalSec). Off, nothing is scheduled and every
	// trace is as before.
	RestartOnExit   bool
	RestartDelay    time.Duration // virtual time from the exit to the restart; 0 = defaultRestartDelay
	RestartMax      int           // restarts per server over the run or per window; 0 = defaultRestartMax
	RestartInterval time.Duration // virtual time of the fixed window RestartMax is counted in; 0 = the whole run
}

// SwarmSpace is the space of o's swarm draw.
func (o RaftOptions) SwarmSpace() host.SwarmSpace {
	sp := host.DefaultSwarmSpace()
	sp.Modes = o.SwarmModes
	return sp
}

// Model is o's disk model (FS and FsyncErr), what a trace header records
// (host.NewHeader).
func (o RaftOptions) Model() disk.Model { return disk.Model{FS: o.FS, FsyncErr: o.FsyncErr} }

// Defaults are raftsim's default options. The disk model (FS, FsyncErr) is
// disk.DefaultModel(), the one default (R1); -fs posix -fsyncerr posix
// selects the strict model.
//
// Experimental: part of the raft sweep's option set (rows 5 and 6 of
// sim/SPEC.md Covers); it may change or be removed in any 0.x release
// (docs/compatibility.md).
func Defaults() RaftOptions {
	m := disk.DefaultModel()
	return RaftOptions{Servers: 3, Faults: 6, Torn: true, ReadMode: "mix", StopAt: 20 * time.Second, Fast: true,
		FS: m.FS, FsyncErr: m.FsyncErr}
}

// What the writers fill in for a zero field, and the fixed fault window.
const (
	defaultServers       = 3                      // Servers 0 runs 3 servers
	defaultStop          = 20 * time.Second       // StopAt 0 runs 20s of virtual time
	faultFrom            = 2 * time.Second        // random faults start (virtual)
	faultTo              = 13 * time.Second       // random faults end (virtual)
	defaultLivenessAt    = 14 * time.Second       // FaultTo (13s) + 1s
	defaultLivenessBound = 6 * time.Second        // raft re-election plus a commit, with margin
	livenessTail         = 5 * time.Second        // after At+Bound: the clients' last op, the dump requests, a dead node's timeouts
	defaultRestartDelay  = 500 * time.Millisecond // well before the client's 19s dump for exits up to 18.5s
	defaultRestartMax    = 1                      // one restart per server: a second crash stays down
)
