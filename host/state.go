package host

import (
	"bytes"
	"context"
	"math/rand/v2"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/fastpath"
)

// ---- engine state ----

type Sim struct {
	cfg      Config               // the run's Config
	now      int64                // the virtual clock, ns
	seq      uint64               // counts pushes; events at equal at pop in push order (event.go)
	evq      evHeap               // the event queue, a heap ordered by (at, seq)
	nodes    []*node              // current incarnation per id
	byName   map[string]*node     // module name ("n<id>.<inc>", a child "n<id>.<inc>/p<pid>", node.go, proc.go) to its node; a dead node's entry stays
	lis      map[string]*listener // "nX:port"
	udps     map[string]*udpSock  // "nX:port" (udp.go)
	udpLast  map[[2]int]int64     // last scheduled datagram arrival per (src node, dst node): the quiet-network FIFO
	connID   int                  // ids handed to new connections, shown in trace lines (tcp.go)
	trace    bytes.Buffer         // the run's trace lines (Result.Trace)
	schedRng *rand.Rand           // stream (Seed, schedStream): which runnable node runs next
	netRng   *rand.Rand           // stream (Seed, netStream): link latency and the slow coin; nil until initStreams
	planRng  *rand.Rand           // stream (Seed, faultPlanStream): the timed fault plan (planRandom, GeneratePlan); nil until initStreams
	// legacyPlanRng is stream (Seed, legacyPlanStream): the kv harness's
	// random partitions and kills (planFaults); nil until initStreams.
	legacyPlanRng *rand.Rand
	// The per-operation network coins, one stream each (StreamLayout 3);
	// nil until initStreams. A coin draws only while its probability is
	// above 0, and nothing else draws from its stream.
	netDropRng    *rand.Rand            // stream (Seed, netDropStream): the TCP drop coin
	netLossRng    *rand.Rand            // stream (Seed, netLossStream): the TCP loss coin
	netResetRng   *rand.Rand            // stream (Seed, netResetStream): the TCP reset coin
	udpLossRng    *rand.Rand            // stream (Seed, udpLossStream): a datagram's drop and loss coins
	udpReorderRng *rand.Rand            // stream (Seed, udpReorderStream): a datagram's reorder coin
	udpDupRng     *rand.Rand            // stream (Seed, udpDupStream): a datagram's dup coin and the dup's latency
	netSched      *netSched             // message-order search state (Config.NetSched); nil = off
	parts         []Partition           // the partitions in effect (Net.Partitions); sends and receives check them for a cut (tcp.go)
	rt            wazero.Runtime        // the wazero runtime this run's modules compile and instantiate under
	mod           wazero.CompiledModule // the run's compiled image: nodes instantiate it; a child without its own image reuses it (proc.go)
	info          *wasmInfo             // Fast / snapshot mode
	comp          *Compiler             // the run's Compiler (Config.compiler): the cache and lock child modules compile under
	ctx           context.Context       // the context compile, instantiate, call and close run under: Config.Ctx with preemption, else Background
	steps         int                   // scheduler steps so far (Result.Steps)
	wall0         time.Time             // wall instant the run started; with Config.WallClockLeak both clocks add time.Since it (wasi.go)
	events        int                   // events processed so far (Result.Events)
	disks         []*disk.FS            // one disk.FS per node id: that node's filesystem
	// diskFaults are the injected disk errors so far (Result.DiskFaults).
	diskFaults []InjectedFault
	leader     int                      // last node to print "LEADER <term>", -1 if none
	pcg        map[*rand.Rand]*rand.PCG // every random stream, for snapshot and re-seed
	done       <-chan struct{}          // Config.Ctx.Done(); nil when the run cannot be stopped
	unsup      *Unsupported             // Result.Unsupported
	emul       [emulCount]bool          // Result.Emulated: the fixed tables the guest read so far, by emulatedTables (xsys.go); all false = none
	arm        *armState                // Config.Arm (arm.go)
	crash      *simCrash                // the crash scope (crashscope.go); nil until the first crash_arm under CrashSeeded or CrashPlan
	// setupHolds is the open crashtest.Setup holds (mangosim.setup_hold, any
	// process of the run): while one is open the fault window stays closed
	// whatever the runs on stdout say (arm.go). A hold that began while a run
	// was open is dropped at that run's verdict (dropRunHolds); one that
	// began with no run open ends at its release or the run's end.
	// nil = none.
	setupHolds []setupHoldEntry
	// setupNext is the id the next setup_hold returns (a plain counter,
	// metadata: no trace, no draw).
	setupNext uint32
	// setupHeld is sticky: true once a hold a run left open was dropped at
	// that run's verdict, so the run reads SetupHeld at its end although its
	// holds are gone (Result.SetupHeld).
	setupHeld bool
	// setupCalls counts the crashtest.Setup entries the run made so far;
	// 0 = the guest never called Setup (Result.SetupCalls).
	setupCalls int
	// setupBreak is set when a Setup's function left by panic or
	// runtime.Goexit (t.Fatal, t.Skip), which the guest's release reports;
	// false = every Setup returned, or none was made (Result.SetupBreak).
	setupBreak bool
	// cleanupHolds is the open TempDir-cleanup holds (mangosim.cleanup_hold,
	// the testing package's removal of a t.TempDir; any process of the run):
	// while one is open the fault window stays closed, as under a
	// crashtest.Setup hold (arm.go). It counts no Setup call and touches no
	// report field: a hold dropped at its run's verdict sets no setupHeld.
	// nil = none.
	cleanupHolds []setupHoldEntry
	// cleanupNext is the id the next cleanup_hold returns (a plain counter,
	// metadata: no trace, no draw). It is setupNext's twin, not shared with
	// it: a release names its own list's ids.
	cleanupNext uint32
	// udpMissN counts the UDP datagrams the run's guests sent to an address
	// no socket held (mangosim.udp_nomatch, udpnomatch.go); 0 = none.
	udpMissN int
	// udpMissLast is the last such datagram's address ("127.0.0.1:9"), the
	// address of the latest miss; "" = none (udpMissN 0).
	udpMissLast string
	stopped     bool     // the loop saw done and abandoned the run
	wk          *wakeRun // Config.Wakes accumulator for this run
	// powerLoss is set while kill releases a powered-off node's fds (and
	// its children's): they reset under every NetConfig.Close (D10).
	powerLoss bool
	// schedChaosRng is the stream (seed, schedChaosStream) behind
	// mangosim.sched_seed (sched.go), registered in pcg like the others.
	schedChaosRng *rand.Rand
	// yieldRng is the stream (seed, yieldStream) behind mangosim.yield_seed
	// (yield.go), registered in pcg like the others.
	yieldRng *rand.Rand
	live     *livenessState // the liveness phase (liveness.go); nil = none

	// The nine groups hold the per-concern state; see their types below.
	clk   simClock     // clock offsets: ClockStep faults (faults.go fireClock, applied to the guest's clocks in wasi.go), ClockCharge, ClockPhase (clockcharge.go, clockphase.go)
	dfw   simFaultWins // slow-disk, slow-io and disk-fault window state (faults.go)
	prof  simProf      // wall profiling (prof.go)
	sup   simSup       // supervisor: resolved policy, exit counts, windows (supervisor.go)
	br    simBranch    // branch point: fired flag, capture hook, fork seed (snapshot.go)
	fp    simFast      // fastpath: the sha256 scratch, the call counters (fastpath.go)
	procs simProcs     // child processes and their compiled images (proc.go)
	mem   simMem       // memory-cap refusals and the peak (memcap.go)
	wch   simWatch     // wall limit and watchdog stops (watchdog.go)
}

// simClock is Sim's clock-offset state: the per-node ClockStep offsets and
// the ClockCharge/ClockPhase state.
type simClock struct {
	monoOff []int64 // per node, the ns ClockStep faults added to its monotonic clock
	realOff []int64 // per node, the ns ClockStep faults added to its realtime clock
	// compSkew is each node's accumulated Config.ClockCharge draws and
	// Config.ClockStep advances, a third term next to monoOff/realOff.
	// clockRng is stream (Seed, clockChargeStream); nil unless ClockCharge > 0.
	compSkew []int64
	clockRng *rand.Rand // stream (Seed, clockChargeStream): the compSkew draws; nil unless ClockCharge > 0
	// realEpoch is the realtime clock's base at s.now == 0 in ns since the
	// Unix epoch (Config.Epoch, initClockPhase): the constant epoch unless
	// the knob moves it. Read only by realBase.
	realEpoch int64
	// realPhase is the realtime clock's per-run phase in ns (Config.
	// ClockPhase, initClockPhase); 0 when off. Read only by realBase.
	realPhase int64
}

// simFaultWins is Sim's fault-window state: when each slow-disk, slow-io
// and disk-fault window has fired, and what the disk-fault windows hold.
type simFaultWins struct {
	// slowEnd[i] is when slow-disk window Config.SlowDisks[i] ends once it
	// has fired (0: not fired); slowFactor combines the open ones.
	slowEnd []int64
	// slowIOEnd[i] is when slow-io window Config.SlowIOs[i] ends once it has
	// fired (0: not fired); slowIOFactor combines the open ones.
	slowIOEnd []int64
	// disk fault states (faults.go fireDisk): dfOpen[i] is whether state
	// window DiskFaults[i] has started and not ended, so a state clears when
	// no window of its kind is open on the node; dfIno[i] is the inode
	// DiskFaults[i]'s bad range was put on (0: none).
	dfOpen []bool
	dfIno  []uint64 // per DiskFaults window, the inode its bad range went on; 0 = none
	dfPath []string // the path dfIno[i]'s file had when picked
}

// simProf is Sim's wall profiling state.
type simProf struct {
	// profiling (prof.go)
	pacc   [nCat]time.Duration
	pcat   Cat       // the category the guest is executing in (prof.go)
	plast  time.Time // wall instant of the last category switch, where the open sum continues from (prof.go)
	pcalls int64     // profiled host calls in the run, counted only when Config.Prof is set; merge adds it to Prof.Calls (prof.go)
}

// simSup is Sim's supervisor state: the resolved policy and the per-server
// windows.
type simSup struct {
	// sup is the resolved supervisor policy (supervisor.go); nil = off.
	sup *SupervisorSpec
	// supervised counts, per server id, the supervised exits against Max
	// over every incarnation (a node is fresh per incarnation): while
	// sup.Interval is 0 over the whole run, else inside the current window;
	// nil when off. The snapshot clone copies it.
	supervised []int
	// supBegin is the virtual time (ns) each server's current supervisor
	// window opened at, read only while sup.Interval > 0 (else nil). The
	// snapshot clone copies it.
	supBegin []int64
}

// simBranch is Sim's branch-point state.
type simBranch struct {
	brDone      bool            // the branch point has fired this run; a snapshot clone resumes past it
	capture     func(*Sim) bool // snapshot hook at the branch point; true stops the run
	pendingSeed uint64          // fork: branch seed to apply after restore
	// The first deferral of a due branch point by a host wait (deferBranch):
	// waitFrom is its virtual ns, waitNode the first waiting node there in
	// s.nodes order ("" while no deferral happened) and waitTag its wait's
	// sub tag. Later deferrals, a restart's boot included, keep them.
	waitFrom int64  // virtual ns of the first deferral; 0 while none
	waitNode string // first waiting node at waitFrom; "" while no deferral happened
	waitTag  uint8  // that node's wait sub tag; 0 while no deferral happened
}

// simFast is Sim's fast-path state.
type simFast struct {
	sha fastpath.SHA256 // mangosim.sha256_block scratch (fastpath.go)
	// fast-path call counters (fastpath.go)
	fastCalls, fastBytes int64
}

// simProcs is Sim's child-process state.
type simProcs struct {
	procs     []*node               // child processes in spawn order, reaped ones removed (proc.go)
	childMods map[[32]byte]childMod // child images compiled so far, by sha256 of the image; closed at the end of the run (proc.go)
}

// simMem is Sim's memory-cap state.
type simMem struct {
	memCapHit []string // incarnations whose memory.grow the cap refused, in exit order (Result.MemCapHit); nil = none yet
	memPeak   uint64   // largest linear memory any exited instance reached, bytes (Result.PeakMemPages); 0 = none yet
}

// simWatch is Sim's wall-limit and watchdog stop state.
type simWatch struct {
	wallEnd time.Time // wall instant Config.WallLimit stops the run; zero = no limit
	wallHit bool      // the loop stopped the run at wallEnd
	wd      *watchdog // Config.Watchdog sampler (watchdog.go); nil = off
	sw      spinWin   // the last steps, for a stopped run's spin report (spinwatch.go); records only when the run can be stopped
}

type nodeState int

const (
	stStart nodeState = iota
	stRunning
	stBlocked
	stDead
)

type node struct {
	sim    *Sim               // the run this node belongs to
	id     int                // the node's index in Config.Nodes, fixed across incarnations
	inc    int                // which incarnation of id this is; 0 for the first
	name   string             // the module name, the Sim.byName key ("n<id>.<inc>", a child "n<id>.<inc>/p<pid>")
	state  nodeState          // stStart, stRunning, stBlocked or stDead
	fds    map[int32]*fdEntry // open descriptors by fd number; preopenFD is the root
	flags  map[int32]uint16   // per fd, the WASI fdstat flags word (wasi.go)
	nextFD int32              // the next fd number to hand out
	subs   []sub              // the poll_oneoff subscriptions the guest is parked in
	resume chan bool          // what the guest goroutine reads after yielding: false hands control back, true ends it (a kill)
	yield  chan struct{}      // the guest goroutine signals each pause on it; the scheduler receives to take control (node.go)
	rng    *rand.Rand         // stream (nodeStream or childStream): mangosim.random_get draws; re-seeded on fork (snapshot.go)
	outBuf []byte             // guest stdout held until the next newline (node.go)
	fs     *disk.FS           // this node's filesystem, Sim.disks[id]
	paused int64              // not runnable before this virtual time
	booted bool               // has blocked in poll_oneoff at least once
	mod    api.Module         // this instance's wazero module, for its linear memory; nil once dead (node.go)
	// memCapHit: the cap refused one of this instance's memory.grow
	// (capMem.Reallocate, or wazero's own 65536-page limit, which the
	// watched runtime.growMemory reports: memgrow.go) or refused its
	// instantiation (instantiate: the module's minimum is past the cap);
	// memPeak is the largest linear memory it was granted, bytes. Both are
	// read in exited.
	memCapHit bool   // the cap refused a memory.grow or the instantiation of this incarnation; false otherwise
	memPeak   uint64 // largest linear memory size granted, bytes; 0 before instantiation
	replay    bool   // restored instance: the next poll_oneoff is the resumption of the snapshotted one
	// hostKill: terminate ended the guest (a kill, a signal, the end of the
	// run). Its exit 137 is the host's, whose caller released what it had
	// to; a guest's own exit(137) is a plain exit (exited).
	hostKill bool
	// killPending: a plain kill landed while the guest was parked in a disk
	// latency wait (hostWait, subDisk: an fsync's or another disk call's).
	// Linux keeps such a process in D until the call completes, so the
	// wait's caller applies the kill when the wait ends (dieKilled). false:
	// no kill pending. Never set by a power loss, which ends the wait at
	// once.
	killPending bool
	// fsyncWait: the node's current diskWait is an fsync's latency wait
	// (syncInode), not another disk call's (ReadLat/WriteLat/OpLat,
	// callWait). It picks the kill deferral's spelling: "KILL (deferred:
	// fsync in progress)" and "KILL (after fsync)" for an fsync, "KILL
	// (deferred: disk op)" and "KILL (after disk op)" for the others. False
	// outside a wait.
	fsyncWait bool
	// restartPending: a plan or liveness restart came due while killPending
	// was set (the process was not dead yet); dieKilled re-pushes it at the
	// death instant. false: none held.
	restartPending bool
	// X5 (proc.go): proc is set for a child process; kids are this
	// process's unreaped children; nextPid (on the incarnation's root) the
	// next child pid.
	proc    *proc
	kids    []*proc // this process's unreaped children (proc.go)
	nextPid int     // the next child pid, held on the incarnation's root (proc.go)
	// inGuest: executing guest code (GuestProf accounting, guestprof.go)
	inGuest bool
	// X2 (mmap.go): registered memory mappings, the memory they live in,
	// and flock state per inode. All die with the incarnation. locks is
	// the incarnation's one flock table: only the root's is used, and its
	// child processes share it (node.root).
	maps  []*mapping
	mmem  api.Memory             // the instance's linear memory (mmap.go); nil once dead
	locks map[uint64]*flockState // flock state per inode; only the root incarnation's table is used (mmap.go)
	// recLocks is the fcntl locks per inode, sorted by start; likewise only
	// the root incarnation's is used (fcntllock.go).
	recLocks map[uint64][]recLock
	// nextPort is the next ephemeral TCP port to try (loopback.go; 0: from 49152).
	nextPort int
	// rlim holds the resource limits Setrlimit changed (xsys.go), for
	// resources whose rlimSet is true. Arrays, so a snapshot's copy of the
	// node copies them.
	rlim    [rlimNlimits][2]uint64
	rlimSet [rlimNlimits]bool // per resource, whether Setrlimit changed it (xsys.go)
	// poweredOff: this incarnation lost power under PowerLossSilent and
	// sent nothing (nettime.go). A restart makes a new node.
	poweredOff bool
	// spin counts host calls since the node last really blocked
	// (Config.SpinYield; spinyield.go). 0 after any block.
	spin int
	// monoReads counts the guest's monotonic clock reads (clock_time_get
	// clock 1, clockTimeGet) since the node last really blocked (poll_oneoff
	// blocking, a host wait other than a spin wait, proc_wait); a spin wait
	// is part of the spin, so it keeps the count. The runtime's
	// scheduling-latency tracking reads the monotonic clock on every 8th
	// goroutine switch out of _Grunning, whether or not a timer is pending,
	// so a long streak is goroutines rescheduling: the stall evidence
	// Result.MaxMonoReads and StoppedError.MaxMonoReads report to exec's
	// spin-stall hint, and a long run of goroutine handoffs grows it too.
	// The
	// monotonic read of a time.Now (right after its realtime read, realRead)
	// is not counted: a loop over the wall clock is no evidence of a timer.
	// Metadata only, nothing traces it (H1, R15).
	monoReads int
	// capMonoReads is the largest count of monotonic clock reads seen at the
	// moment the guest memory cap refused this incarnation a grow
	// (capMem.Reallocate, or the watched grow's refusal at exit), before Go's
	// runtime parks and resets monoReads on its way to throwing out of memory.
	// Only the reads after the last successful grow that was not itself inside
	// a clock-read run count (monoBase, growMonoSeen): a finite clock-read
	// loop that ended before the allocation work that reached the cap is not
	// evidence, even when one read during the allocation work passes a
	// freshness check (review pr77-gemini-r3 claim 1). Result.CapMonoReads and
	// StoppedError.CapMonoReads report the run-ending incarnation's value;
	// exec's spin-stall hint reads it. 0 = no fresh reads at a refusal.
	// Metadata only, nothing traces it (H1, R15).
	capMonoReads int
	// growMonoReads is node.monoReads at the last successful guest memory grow
	// (capMem.Reallocate): equal to the next grow's monoReads when no clock
	// read happened between the two, which marks that grow as not inside a
	// clock-read run. Metadata only, nothing traces it (H1, R15).
	growMonoReads int
	// monoBase is node.monoReads at the last successful grow that was not
	// itself inside a clock-read run (no read since the previous grow), or 0
	// with no such grow since the last real block: the baseline a cap refusal
	// counts its reads from, so a finished clock-read loop's reads are
	// excluded once the allocation work continues without reads (review
	// pr77-gemini-r3 claim 1). Metadata only, nothing traces it (H1, R15).
	monoBase int
	// growMonoSeen is whether a successful guest memory grow happened since
	// the last real block, so monoBase is the baseline. false = no grow since
	// the block, and a refusal counts reads from the block (monoReads 0).
	// Metadata only, nothing traces it (H1, R15).
	growMonoSeen bool
	// udpMissSeen is the addresses ("127.0.0.1:9") this incarnation already
	// traced a no-socket send to (mangosim.udp_nomatch, udpnomatch.go), so
	// one line traces per distinct address and a retry storm traces once.
	// nil = it traced none. Cloned with the node (snapshot.go).
	udpMissSeen map[string]bool
	// peakMonoReads is the largest monoReads streak this incarnation reached at
	// any moment of its life, a block after the streak included (monoReads is
	// reset by a block, peakMonoReads is not): the listing run's TestMain setup
	// reads survive a teardown block, so Result.PeakMonoReads can subtract them
	// from a test run stopped inside m.Run (review pr77-gemini-r3 claim 2).
	// Metadata only, nothing traces it (H1, R15).
	peakMonoReads int
	// realRead: the node's last clock_time_get read the realtime clock
	// (clock 0), so a monotonic read next is time.Now's (monoReads).
	realRead bool
	// tid is the OS thread id the guest goroutine is locked to
	// (Config.Watchdog armed, bindThread; atomic: the sampler reads it); 0 =
	// not bound (unarmed, or not started yet).
	tid int32
}

// subDisk is the sub tag for a host-side disk wait (fsync latency).
const subDisk = 3

// subSpin is the sub tag for a host-side spin wait (Config.SpinYield).
const subSpin = 5

// timed reports whether sb is woken by its deadline: a guest clock sub or a
// host wait (fsync latency, spin yield). Clock steps shift only tag 0.
func (sb sub) timed() bool { return sb.tag == 0 || sb.tag == subDisk || sb.tag == subSpin }

type sub struct {
	userdata uint64 // the guest's userdata word, echoed into the event (wasi.go)
	tag      uint8  // 0 clock, 1 fd_read, 2 fd_write, 3 disk wait, 4 child wait (proc.go), 5 spin wait (spinyield.go)
	fd       int32  // the fd fd_read/fd_write wait on; a child wait's pid (proc.go)
	deadline int64  // absolute, for clock
}

type fdEntry struct {
	l  *listener // a listen socket's listener
	ep *endpoint // a connected TCP socket's end
	f  *fileFD   // an open file
	u  *udpSock  // a bound UDP socket (udp.go)
	p  *pipeEnd  // a pipe end or the null device (proc.go)
	d  bool      // the synthetic fd directory /dev/fd (fs.go devfdNames): the entry names no object, the listing is read from n.fds at each fd_readdir; false, an ordinary descriptor
}

type listener struct {
	key   string      // the "nX:port" key it is registered under in Sim.lis
	port  int         // the port of key (mangosim.sock_name)
	owner *node       // the node that called listen
	queue []*endpoint // ends queued by arrived SYNs, in arrival order (tcp.go)
	dead  bool        // closed: unregistered and refusing new SYNs (closeListener)
}

type endpoint struct {
	owner     *node     // the node this end belongs to
	conn      int       // the connection id both ends share, shown in trace lines
	peer      *endpoint // the other end of the connection; the pair point at each other (tcp.go)
	rbuf      []byte    // bytes arrived for the guest and not yet read
	eof       bool      // FIN received
	reset     bool      // RST received
	rstPipe   bool      // the RST came after the peer's FIN (CloseLinux): writes fail with EPIPE, reads drain then EOF
	closed    bool      // closed locally
	wrShut    bool      // FIN sent
	rstSent   bool      // RST sent (sendRST): a segment that arrives later needs no reply (CloseLinux)
	lost      bool      // a segment of this direction was dropped (hard drop): nothing later is delivered
	lastAt    int64     // FIFO: last scheduled delivery time towards peer
	accepted  bool      // sockAccept has taken this end off its listener's queue (wasi.go)
	listening *listener // the listener this end was queued on at SYN arrival; nil on a client end
	lport     int       // local port: the dialled one for the server side, an ephemeral one for the client (mangosim.sock_name)
	// timedOut: a D11 timer gave up (nettime.go); reads and writes return
	// ETIMEDOUT. false = no timer gave up.
	timedOut bool
	// pending is the retransmit give-up, virtual ns: tcpRetransTimeout after
	// the first data segment that reached a powered-off peer; 0 = none.
	pending int64
	// syn is when the client's next SYN send (or the SYN give-up) is due,
	// virtual ns, while its SYN is lost to a powered-off host (nettime.go
	// behindSYN); 0 = the SYN arrived or was never lost.
	syn int64
	// heldTo is the latest time heldAtArrival re-queued a segment of this
	// direction to, virtual ns: a later segment arriving before it waits
	// for it (FIFO). 0 = none re-queued.
	heldTo int64
	// partAbort: virtual ns at which a PartitionDrops retransmit found
	// the path still cut and this socket gave up (retxLost: the drop plus
	// RTO), or found the socket already reset or its host off (retxPurged);
	// from then on it is gone, a segment that reaches it is answered
	// by its kernel (rstAborted), and its own data and FIN still in flight
	// are dropped (TCP delivers nothing after the hole). 0 = not given up.
	partAbort int64
	// retxAt is when this direction's PartitionDrops resend chain is next
	// due, virtual ns (partDrop, partDropTick): every dropped segment waits
	// there, and the first one due is the resend. <= now = no chain.
	retxAt int64
	// retxFrom is when the chain's first segment was dropped, virtual ns;
	// the give-up budget counts from it. Valid while retxAt > now.
	retxFrom int64
	// retxN counts the chain's resends lost to the cut (Linux
	// icsk_retransmits); 0 = the first resend is not due yet.
	retxN int
	// synWait: a client whose SYN has not reached the server's host yet
	// (dial or openProber to synArrive). PartitionDrops does not drop the data it writes
	// meanwhile: Linux sends nothing before the handshake, so the data
	// waits behind the SYN (send's FIFO) as in hold mode. false = server
	// side, or the SYN arrived.
	synWait bool
	// cutTo is the latest arrival floor a partition imposed on this
	// direction: send-time hold, in-flight re-hold, or -partdrop resend
	// due; read only by liveClear (liveness.go), never for scheduling, and
	// copied by the struct copy in snapshot.go. 0 = none.
	cutTo int64
	// prober: host-side silent-prober client end (probe.go); no fd entry.
	// false = guest socket.
	prober bool
	// proberData: prober only; true once the first server write was traced
	// as discarded so later writes drop silently. false = none yet.
	proberData bool
	// proberOp: prober only; arm stream 5 accept index (0-based) for FNetProbe
	// recording at SYN delivery or untaken accounting; 0 = accept #0.
	proberOp int
	// proberSettled: prober only; true once SYN delivery recorded FNetProbe
	// (probeArrive) or cancellation/refusal/run-end settled it as untaken
	// (probeUntaken). false = SYN delivery still pending.
	proberSettled bool
	// halfOpen: FNetHalfOpen cut this connection (halfopen.go): the peer
	// vanished, nothing is delivered in either direction, and the TCP timers
	// run on to ETIMEDOUT (a close, reset or dead owner still ends them).
	// false = a normal connection.
	halfOpen bool
	// halfOpenAt is when FNetHalfOpen fired, virtual ns; 0 = not half-open.
	halfOpenAt int64
	// halfOpenData: true once the first post-cut write was traced as
	// discarded (FmtConnHalfOpenDiscard), so later ones are silent.
	// false = none yet.
	halfOpenData bool
}

// noteCut raises ep.cutTo to t, one place for every partition-imposed
// arrival floor (a stamp site must never lower it).
func (ep *endpoint) noteCut(t int64) {
	if t > ep.cutTo {
		ep.cutTo = t
	}
}
