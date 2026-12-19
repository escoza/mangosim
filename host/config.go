package host

import (
	"errors"
	"fmt"
	"time"
)

// ---- configuration ----

type NetConfig struct {
	MinLat, MaxLat time.Duration // uniform per-segment latency
	SlowProb       float64       // chance a segment takes an extra SlowLat
	SlowLat        time.Duration // the extra latency a SlowProb hit adds
	DropProb       float64       // chance a segment is lost; TCP retransmits after RTO
	RTO            time.Duration // the retransmit delay after a dropped segment; 0 = none for DropProb, tcpRTOMin (200ms) for PartitionDrops resends; negative is refused
	ResetProb      float64       // chance a segment kills its connection (RST)
	// LossProb is the chance a segment is lost for good (no retransmit): it
	// is dropped and the connection is reset after RTO, as when TCP gives
	// up. Unlike DropProb (delay by RTO) it never delivers the data.
	LossProb float64
	// PartitionDrops makes a partition drop data segments instead of
	// holding them until it heals, at send or, for one already in flight
	// when the cut starts, at arrival (heldAtArrival). TCP resends a
	// dropped segment on Linux's backoff (partDrop, partDropTick): after
	// RTO, then doubling to tcpRTOMax, while the path stays cut. If the
	// path is open when a resend is due it is delivered and the connection
	// lives on; once the budget (PartDropGiveUp, default tcp_retries2's
	// tcpRetransTimeout) is spent the sender gives up and its socket is
	// gone (retxLost). A peer's segment that reaches a gone
	// socket (data or FIN) is answered with an RST if the path back is
	// open, else retransmitted on the RTO backoff until a retransmit is
	// answered or the peer gives up with ETIMEDOUT (rstAborted). A SYN of
	// a gone socket is not accepted. A peer that sends nothing stays
	// half-open (no keepalive outside PowerLossSilent). SYNs and FINs stay
	// held, and so does data written before the handshake (synWait): it is
	// sent once the SYN is through, as by Linux's blocking connect.
	PartitionDrops bool
	// PartDropGiveUp is the PartitionDrops resend budget, virtual, from the
	// first drop: as a TCP_USER_TIMEOUT on every socket, the RTO is clamped
	// to it and the sender gives up at the first resend due at or after it.
	// 0 = Linux's default, tcp_retries2 (tcpRetransTimeout, 924.6 s), and
	// keeps every trace; refused without PartitionDrops (checkNet).
	PartDropGiveUp time.Duration
	// UDP faults (udp.go): without them UDP between nodes is lossless, whole
	// and in order per node pair. DropProb, LossProb and partitions lose
	// datagrams (without RTO delay); these two are UDP's other liberties.
	UDPReorderProb float64       // chance a datagram skips the per-pair FIFO
	UDPDupProb     float64       // chance a datagram is delivered twice
	Partitions     []Partition   // explicit partitions
	RandPartitions int           // number of extra seeded random partitions
	RandWindow     time.Duration // window in which random partitions start
	// Close is how a socket closes (D10). ClosePosixSim, the default,
	// draws nothing new and keeps every earlier trace.
	Close CloseMode
	// PowerLoss is what a power loss does to the network (D11, nettime.go).
	// PowerLossReset, the default, draws nothing new and keeps every
	// earlier trace.
	PowerLoss PowerLossMode
	// KeepAlive is the TCP keepalive of the surviving peers under
	// PowerLossSilent: 0 is Go's default (idle 15 s, 9 probes 15 s apart:
	// ETIMEDOUT 150 s after the power loss), -1 is never, else the time to
	// ETIMEDOUT.
	KeepAlive time.Duration
	// SYNReturn makes a handshake need its return path: a SYN whose
	// SYN-ACK (or a closed port's RST) would cross a cut return path is
	// lost and retried on the SYN schedule, so a one-way cut delays the
	// connect to the first retransmit after the heal, as on Linux
	// (synLost). Off, the default, draws nothing new and keeps every
	// earlier trace: only the forward path is checked.
	SYNReturn bool
}

// CloseMode selects what a closing TCP socket sends (NetConfig.Close).
type CloseMode uint8

const (
	// ClosePosixSim: a dying process (kill, guest exit) resets every
	// connection; the guest's own close() sends FIN; a segment for a
	// closed socket or a dead node is dropped without a reply.
	ClosePosixSim CloseMode = iota
	// CloseLinux: a kill or guest exit closes every socket as close(2)
	// does: FIN where the socket's receive buffer is empty, RST where it
	// holds unread data (Linux __tcp_close, RFC 2525 2.17); the guest's
	// own close() follows the same rule; a segment that reaches a closed
	// socket or a dead node is answered with RST after MinLat. A power
	// loss still resets as under ClosePosixSim (D11 models its silence).
	CloseLinux
)

func (m CloseMode) String() string {
	switch m {
	case ClosePosixSim:
		return "posix"
	case CloseLinux:
		return "linux"
	}
	return fmt.Sprintf("CloseMode(%d)", uint8(m))
}

// ParseClose parses a CloseMode name ("posix", "linux").
func ParseClose(s string) (CloseMode, error) {
	for m := ClosePosixSim; m <= CloseLinux; m++ {
		if s == m.String() {
			return m, nil
		}
	}
	return 0, fmt.Errorf("unknown close mode %q (posix, linux)", s)
}

func (m CloseMode) MarshalText() ([]byte, error) { return []byte(m.String()), nil }

func (m *CloseMode) UnmarshalText(b []byte) error {
	v, err := ParseClose(string(b))
	if err == nil {
		*m = v
	}
	return err
}

type Partition struct {
	From, To time.Duration // the cut holds in [From, To); To heals it
	Side     []int         // nodes cut off from all others
	// OneWay cuts only traffic from Side to the rest (asymmetric). With
	// NetConfig.SYNReturn a dial from the rest to Side then does not
	// connect until the cut heals: the SYN arrives, but its SYN-ACK is lost
	// and the client retries (synLost).
	OneWay bool
	// Leader: Side is resolved at From to the node that most recently
	// printed "LEADER <term>" (leader isolation).
	Leader bool
}

type Kill struct {
	Node          int           // the node killed
	At, RestartAt time.Duration // RestartAt 0 = stay dead
	// PowerLoss also crashes the node's disk (un-fsynced data is lost or
	// torn per Config.Disk). Without it the page cache survives (kill -9).
	PowerLoss bool
}

// Pause stops scheduling a node (GC/VM pause); its timers fire late.
type Pause struct {
	Node    int           // the node paused
	At, Dur time.Duration // paused in [At, At+Dur)
}

// ClockStep jumps one node's clocks at At. Mono must be >= 0 (monotonic
// clocks never go back); Real may be negative.
type ClockStep struct {
	Node       int           // the node stepped
	At         time.Duration // the virtual time of the jump
	Mono, Real time.Duration // the jump sizes: monotonic (>= 0), realtime (may be negative)
}

// SlowDisk multiplies one node's fsync latency by Factor in [At, At+Dur).
type SlowDisk struct {
	Node    int           // the node slowed
	At, Dur time.Duration // the window [At, At+Dur) in virtual time
	Factor  int           // the fsync latency multiplier (the largest open window's wins)
}

// SlowIO multiplies one node's read, write and metadata-call latency
// (disk.Mode ReadLat, WriteLat, OpLat; a latency of 0 counts as 1 ms while
// scaled, as slow-disk's fsync does) by Factor in [At, At+Dur). Fsync is
// SlowDisk's.
type SlowIO struct {
	Node    int           // the node slowed, 0..Nodes-1
	At, Dur time.Duration // the window [At, At+Dur) in virtual time; Dur > 0
	Factor  int           // the latency multiplier, >= 1 (1 slows nothing)
}

// DiskFault is a persistent disk fault state (disk/states.go) on one node's
// disk from At: Kind is FDiskFull, FBadRange, FFSReadonly, FFSShutdown or
// FCrossFile (a cross-file pick for the node's next crash, Path and Path2).
// Dur > 0 ends it at At+Dur (the disk freed, the medium remapped, the
// filesystem remounted); Dur 0 lasts until the run ends, or for the
// read-only and shutdown states until a power loss (which remounts). A
// bad range names its file by Path, resolved on the disk when the fault
// fires (empty: the node's largest regular file, the first by path among
// equals), and covers bytes [From, To) of it (To <= 0: to the end of the
// file); a path that names no regular file is traced and ignored.
type DiskFault struct {
	Node     int           // the node whose disk is faulted
	Kind     string        // FDiskFull, FBadRange, FFSReadonly, FFSShutdown or FCrossFile
	At, Dur  time.Duration // the fault holds from At; Dur > 0 ends it at At+Dur
	Path     string        // a bad range's or cross-file pick's file (a), resolved at fire time; "" = the largest regular file (for FCrossFile, the largest with unsynced data)
	From, To int64         // a bad range covers bytes [From, To) of it; To <= 0 = to the end of the file
	Path2    string        // a cross-file pick's b (FCrossFile, FaultEvent.Path2); "" = resolved at fire time, and for every other kind
}

// Format prints f as fmt prints the struct, but without an empty Path2 (as
// omitempty drops it from JSON), so a DiskFault of every kind before
// cross-file prints its pre-Path2 bytes under %v, %+v and %s. %#v prints
// the local type's name (host.v1{...}, host.full{...}) in place of
// host.DiskFault{...}; no non-test print uses %#v on a DiskFault.
func (f DiskFault) Format(st fmt.State, verb rune) {
	type full DiskFault // no methods: fmt's own struct printing
	// v1 is DiskFault's fields before Path2, in order.
	type v1 struct {
		Node     int           // DiskFault.Node
		Kind     string        // DiskFault.Kind
		At, Dur  time.Duration // DiskFault.At, DiskFault.Dur
		Path     string        // DiskFault.Path
		From, To int64         // DiskFault.From, DiskFault.To
	}
	var v any = full(f)
	if f.Path2 == "" {
		v = v1{f.Node, f.Kind, f.At, f.Dur, f.Path, f.From, f.To}
	}
	fmt.Fprintf(st, fmt.FormatString(st, verb), v)
}

// Config is one run's settings in two embedded halves: RunSpec, the identity
// (what can change the trace of a run that finishes), and Harness, bounds,
// observation and engine speed (runspec.go, harness.go). Selectors are promoted
// (cfg.Seed is cfg.RunSpec.Seed); composite literals name the halves.
type Config struct {
	RunSpec
	Harness
}

// UnsupportedExit is the exit code the host gives a guest it ended on an
// unimplemented call (Config.StrictUnsupported). A guest can exit with the
// same code itself, so only Result.Unsupported says the host ended it.
const UnsupportedExit = 199

// Unsupported is the unimplemented call that ended a guest
// (Config.StrictUnsupported).
type Unsupported struct {
	Node string // the guest's trace name, "n0.0"
	Call string // "fs: path_symlink"
}

// File is one Config.Files entry: a directory, or a regular file with Data.
type File struct {
	Path string // the path on every node's disk, created with missing parents
	Data []byte // the file content (a directory ignores it)
	Dir  bool   // true: a durable directory
}

// ErrStopped is wrapped by the error of a run whose Config.Ctx was done
// before it finished.
var ErrStopped = errors.New("host: run stopped before it finished")

// ErrWallLimit is wrapped, with ErrStopped, by the error of a run that
// Config.WallLimit stopped.
var ErrWallLimit = errors.New("host: run passed its wall limit")

// preempt reports whether runs of cfg are compiled stoppable (Config.Ctx).
func (cfg Config) preempt() bool { return cfg.Ctx != nil && cfg.Ctx.Done() != nil }

// GOGCEnv is the guest environment that sets the Go GC target ("off", "400");
// "" gives none.
func GOGCEnv(gogc string) []string {
	if gogc == "" {
		return nil
	}
	return []string{"GOGC=" + gogc}
}

// MiBToPages converts a memory size in MiB to 64 KiB wasm pages.
func MiBToPages(mib int) uint32 { return uint32(mib) * 16 }

func DefaultNet() NetConfig {
	return NetConfig{
		MinLat: 1 * time.Millisecond, MaxLat: 10 * time.Millisecond,
		SlowProb: 0.05, SlowLat: 80 * time.Millisecond,
		DropProb: 0.01, RTO: 200 * time.Millisecond,
	}
}

// check validates cfg (Nodes already defaulted) before any side effect
// (the code rules R22). Run and TakeSnapshot share it, so their lists
// cannot drift apart: TakeSnapshot once skipped checkLiveness and so took a
// snapshot of a liveness run, whose phase state a fork would share.
func (cfg Config) check() error {
	if err := cfg.Disk.Check(); err != nil {
		return fmt.Errorf("host: Config.Disk: %w", err)
	}
	if err := cfg.checkPlan(); err != nil {
		return err
	}
	if err := cfg.checkArm(); err != nil {
		return err
	}
	if err := cfg.checkFaults(); err != nil {
		return err
	}
	if _, err := cfg.diskPicks(); err != nil {
		return err
	}
	if err := cfg.checkClockCharge(); err != nil {
		return err
	}
	if err := cfg.checkClockStep(); err != nil {
		return err
	}
	if err := cfg.checkClockPhase(); err != nil {
		return err
	}
	if err := cfg.checkEpoch(); err != nil {
		return err
	}
	if err := cfg.checkForkAdjust(); err != nil {
		return err
	}
	if err := cfg.checkLiveness(); err != nil {
		return err
	}
	return cfg.checkSupervisor()
}

// checkClockStep validates Config.ClockStep.
func (cfg Config) checkClockStep() error {
	if cfg.ClockStep < 0 {
		return fmt.Errorf("host: Config.ClockStep %v: want >= 0", cfg.ClockStep)
	}
	return nil
}

// checkForkAdjust validates the settings a ForkWith adjust callback may
// change (scheduler mode, the yields, the watchdog, net scheduling). check()
// runs it as part of a fresh config's validation and ForkWith runs it on the
// adjusted copy, so the two lists cannot drift apart: checkWatchdog was once
// missing from ForkWith's own hand-kept list, and a fork accepted a config
// Run refuses (review 1216 B3).
func (cfg Config) checkForkAdjust() error {
	if cfg.DiskTap != nil && cfg.Branch != nil {
		return errors.New("host: Config.DiskTap does not combine with a branch re-seed (-branch): a fork clones the Sim, and one tap shared by forks would interleave its captures")
	}
	if _, err := cfg.sched(); err != nil {
		return err
	}
	if err := cfg.checkYield(); err != nil {
		return err
	}
	if err := cfg.checkSpinYield(); err != nil {
		return err
	}
	if err := cfg.checkWallLimitCalls(); err != nil {
		return err
	}
	if err := cfg.checkWatchdog(); err != nil {
		return err
	}
	return cfg.checkNetSched()
}

// checkWallLimitCalls validates Config.WallLimitCalls (R22): it is a
// modifier of Config.WallLimit, the same bound read at host calls too, so
// it needs WallLimit > 0; and it does not go with a cancellable Config.Ctx,
// whose compiled checks already bound the run: two bounds on one run would
// race to stop it and blur which one did.
func (cfg Config) checkWallLimitCalls() error {
	if !cfg.WallLimitCalls {
		return nil
	}
	if cfg.WallLimit <= 0 {
		return errors.New("host: Config.WallLimitCalls needs Config.WallLimit > 0: it is that bound, read at host calls too")
	}
	if cfg.preempt() {
		return errors.New("host: Config.WallLimitCalls does not go with a cancellable Config.Ctx: the checks Ctx compiles already bound the run")
	}
	return nil
}

// checkPlan validates Config.Plan against the cluster.
func (cfg Config) checkPlan() error {
	if err := checkNet(cfg.Net); err != nil {
		return err
	}
	if cfg.Plan == nil {
		return nil
	}
	if cfg.Branch != nil && !cfg.Branch.Keep {
		return fmt.Errorf("fault plans do not support a branch re-seed (-branch)")
	}
	srv := cfg.Servers
	if srv == 0 {
		srv = cfg.Nodes
	}
	return cfg.Plan.Validate(srv)
}

// checkArm validates Config.Arm's plan fields, the ones a hand-built Arm can
// get wrong where a parsed plan (ParsePlan) cannot: with Ops set, OpsVersion
// is the plan's version, 1 to maxPlanVersion (0 would read a version 2 plan
// as this host's, and replay it without the SYN and FIN drops its seed drew,
// arm.go), and a plan holds no op kind before its opKinds row's since (a
// plan older than ctlPlanVersion no syn-drop or fin-drop event): no host
// that wrote such a plan could record one.
func (cfg Config) checkArm() error {
	a := cfg.Arm
	if a == nil {
		return nil
	}
	if !(a.ProbeProb >= 0 && a.ProbeProb <= 1) {
		return fmt.Errorf("host: Config.Arm: ProbeProb %v, want 0 to 1", a.ProbeProb)
	}
	if a.ProbeProb > 0 && a.On == "" {
		return fmt.Errorf("host: Config.Arm: ProbeProb %v needs Arm.On (a fault window)", a.ProbeProb)
	}
	if !(a.HalfOpenProb >= 0 && a.HalfOpenProb <= 1) {
		return fmt.Errorf("host: Config.Arm: HalfOpenProb %v, want 0 to 1", a.HalfOpenProb)
	}
	if a.HalfOpenProb > 0 && a.On == "" {
		return fmt.Errorf("host: Config.Arm: HalfOpenProb %v needs Arm.On (a fault window)", a.HalfOpenProb)
	}
	if a.Ops == nil {
		return nil
	}
	if a.OpsVersion < 1 || a.OpsVersion > maxPlanVersion {
		return fmt.Errorf("host: Config.Arm: OpsVersion %d with Ops set, want the plan's version, 1 to %d", a.OpsVersion, maxPlanVersion)
	}
	for _, e := range a.Ops {
		if r := opRow(e.Kind); r != nil && a.OpsVersion < r.since {
			return fmt.Errorf("host: Config.Arm: %s in a version %d plan: a plan holds %s events from version %d, so an older one holds no such event", e.Kind, a.OpsVersion, e.Kind, r.since)
		}
	}
	return nil
}
