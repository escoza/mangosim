// Package host runs N GOOS=wasip1 Go programs as wazero instances in one
// process, deterministically: virtual time, seeded randomness, a simulated
// TCP network with seeded faults, and a seeded scheduler that decides which
// instance runs next. Exactly one instance executes at any moment; an
// instance only yields when it blocks in poll_oneoff (i.e. when every
// goroutine in that guest is parked), so a guest run is a pure function of
// the values the host returns from its imports.
//
// What must stay true of this package: SPEC.md in this directory (and
// SPEC-*.md for its parts).
package host

import (
	"container/heap"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/experimental"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/trace"
)

type Result struct {
	Trace     []byte        // the run's full trace text, every traced line in order
	TraceHash string        // hex sha256 of Trace
	Nodes     int           // the node count the run used: Config.Nodes after its 0 -> 3 default
	Steps     int           // scheduler steps (instance resumptions)
	Events    int           // scheduler events popped from the queue and fired
	Wall      time.Duration // total, including Compile
	Compile   time.Duration // wazero compile (near zero when cached in-process)
	VirtEnd   time.Duration // virtual ns on the sim clock at the end of the run
	Disks     []*disk.FS    // final per-node disks
	// GuestMem is the largest linear memory (bytes) among the guests still
	// running at the end of the run. Linear memory never shrinks, so this is
	// their peak.
	GuestMem uint64
	// FastCalls and FastBytes count the run's mangosim.sha256_block and
	// mangosim.crc32_update calls and the bytes they hashed (only a guest
	// built with the fastpath overlay makes any).
	FastCalls, FastBytes int64
	// Unsupported is set when the host ended a guest on an unimplemented
	// call (Config.StrictUnsupported): the first such call of the run. It is
	// out of band: nothing a guest prints or traces can set it.
	Unsupported *Unsupported
	// ArmedAt is when Config.Arm's fault window opened (-1: never, or no
	// Arm); OpFaults are the op faults injected after it, in order.
	ArmedAt  time.Duration
	OpFaults []FaultEvent // op faults injected after arming, in injection order (SYN arrival for FNetProbe; ArmedAt); nil = none
	// SetupCalls counts the run's crashtest.Setup entries (mangosim.setup_hold,
	// any process of the run); 0 = the guest never called Setup. Metadata,
	// never traced (H1, R15).
	SetupCalls int
	// SetupHeld is true when the run's faults, if a window ever opened, were
	// held off at its end: a crashtest.Setup hold was open (a run stopped
	// inside the setup, or a hold a leaked goroutine or a child left open),
	// or the run's verdict dropped a hold it left open. Metadata, never
	// traced (H1, R15).
	SetupHeld bool
	// SetupBreak is true when a Setup's function left by panic or
	// runtime.Goexit (t.Fatal, t.Skip: the guest's release says so), so the
	// run ran past a setup that did not return. Metadata, never traced
	// (H1, R15).
	SetupBreak bool
	// PlanUntaken are Arm.Ops's op-fault events whose op could not take that
	// fault (disk-enospc when the -fs profile or op rules it out; net-halfopen
	// on a pre-SYN or a prober's segment; net-probe whose SYN never reached
	// its listener), each with its plan ID, in the order they settle (op
	// order for disk and segment ops; probers at run end); they were dropped
	// to no fault. nil = none. A caller that replays an unedited plan refuses
	// such a run (mangosim exec exits 2).
	PlanUntaken []FaultEvent
	// DiskModel names the disks' fault models (disk.Models, e.g.
	// "fsync=posix torn=posix") and StrictTags is the union of the
	// strictness tags their crashes raised (disk.StrictTags; nil = none).
	// Both are metadata (D9): never traced, never part of a verdict.
	DiskModel  string
	StrictTags []string // sorted strictness tags of the disks' crashes; nil = none
	// DiskFaults are the run's injected disk errors in op order (metadata,
	// never traced): the node and op number a DiskPick needs.
	DiskFaults []InjectedFault
	// DiskCrashes is the number of disk crashes the run traced: one per
	// host "disk crash:" line in Trace (each a power loss, Kill.PowerLoss,
	// which plan kinds FPowerLoss and FPowerLossAll apply as, on a node
	// whose process is live or down), so it equals the count of those
	// lines. A crash with nothing to lose counts. Metadata, never traced.
	// 0 = no disk crashed.
	DiskCrashes int
	// MemCapHit names the incarnations ("n0.3") whose memory.grow the
	// Config.MemPages cap refused (at MemPages 0, the 4 GiB wasm32 limit;
	// memgrow.go), or whose module's declared minimum was already past it
	// (refused at instantiation; memcap.go), in exit order; nil = none.
	// Metadata, never traced (H1, R15): the guest itself saw a failed grow.
	MemCapHit []string
	// PeakMemPages is the largest linear memory, in 64 KiB pages, that any
	// guest instance of the run reached, exited incarnations included
	// (their maximum, not the last one's); 0 = no instance was granted
	// memory. Metadata, never traced.
	PeakMemPages uint32
	// Emulated names the fixed tables the guest read (host/xsys.go):
	// "rlimit" for a getrlimit or setrlimit, "uname" for a uname; each once,
	// in emulatedTables order. nil = the guest read none. Metadata, never
	// traced (H1, R15): the guest itself saw the values.
	Emulated []string
	// MaxPendWait is the largest remaining virtual wait, at the end of the
	// run, of a clock subscription (poll_oneoff tag 0) a guest was blocked
	// in (maxPendWait): a wait whose deadline the clock never reached
	// because a runnable goroutine kept it frozen. 0 = the run ended with no
	// pending clock wait. Metadata, never traced (H1, R15).
	MaxPendWait time.Duration
	// MaxMonoReads is the largest count of monotonic clock reads one guest
	// incarnation made without really blocking once, at the end of the run
	// (maxMonoReads, node.monoReads): goroutines rescheduling (the runtime's
	// scheduling-latency tracking reads the clock on every 8th switch out of
	// _Grunning), the spin-stall evidence for a run whose runtime never
	// entered poll_oneoff. 0 = no such read since the last block. Metadata,
	// never traced (H1, R15).
	MaxMonoReads int64
	// CapMonoReads is the fresh count of monotonic clock reads the run-ending
	// incarnation made without really blocking, at the moment the guest memory
	// cap refused it a grow (maxCapMonoReads, node.capMonoReads): only reads
	// after the last successful grow that was not inside a clock-read run
	// count, so a loop that ended before the allocation work is not evidence,
	// and a child
	// process's streak is never the run-ending node's. Go's runtime parks in
	// poll_oneoff after the refusal and resets MaxMonoReads before it throws
	// out of memory, so exec's spin-stall hint reads this instead. 0 = no
	// fresh reads at a cap refusal that ended the run. Metadata, never traced
	// (H1, R15).
	CapMonoReads int64
	// PeakMonoReads is the largest count of monotonic clock reads one guest
	// incarnation made without really blocking at any moment of the run
	// (maxPeakMonoReads, node.peakMonoReads), a block after the streak
	// included. A listing run's TestMain setup reads survive its teardown
	// block, so exec subtracts them from a test run stopped inside m.Run
	// (review pr77-gemini-r3 claim 2). 0 = no such read. Metadata, never
	// traced (H1, R15).
	PeakMonoReads int64
	// UdpNomatch is the count of UDP datagrams the run's guests sent to an
	// address no socket held (mangosim.udp_nomatch, udpnomatch.go), across
	// every node and child process. The fake refuses or drops such a
	// datagram where Linux's ICMP port unreachable would fail a later call,
	// so a nonzero count is the cause a stalled UDP client names: exec
	// appends it to a timeout reason (exec_classify.go). Each miss traces
	// its address once (the trace line); the count itself is metadata, never
	// traced (H1, R15). 0 = no send missed a socket.
	UdpNomatch int
	// UdpNomatchLast is the last datagram's address ("127.0.0.1:9"), the
	// address of the latest miss the run made (its stop or end, whichever
	// read the record); "" = none. Metadata, never traced (H1, R15).
	UdpNomatchLast string
}

// ---- tracing ----

// guestStr makes a guest-controlled string (a dial address, a path, a host
// error that carries guest names) safe to put in a trace line: unchanged
// when every rune is printable (strconv.IsPrint, so plain ASCII addresses
// and paths stay byte-identical), else strconv.Quote'd, so a newline or any
// other control character can never end the line and forge the next one.
func guestStr(s string) string {
	for _, r := range s {
		if r == utf8.RuneError || !strconv.IsPrint(r) {
			return strconv.Quote(s)
		}
	}
	return s
}

// traceCrossFile traces the cross-file pick a crash applied or refused
// (line: its disk.CrashReport.CrossFile), before its "disk crash:" line;
// nothing when no pick was set (line ""), so a run without one traces as
// before.
func (s *Sim) traceCrossFile(who, line string) {
	if line != "" {
		s.tracef(who, trace.FmtCrossFile, line)
	}
}

func (s *Sim) tracef(who string, f string, a ...any) {
	fmt.Fprintf(&s.trace, "%d.%09d %-5s ", s.now/1e9, s.now%1e9, who)
	fmt.Fprintf(&s.trace, f, a...)
	s.trace.WriteByte('\n')
}

// runtimeConfig is the wazero runtime configuration for cfg.
func runtimeConfig(cfg Config) wazero.RuntimeConfig {
	rc := wazero.NewRuntimeConfig()
	if cfg.Interpreter {
		rc = wazero.NewRuntimeConfigInterpreter()
	}
	// No WithMemoryLimitPages for Config.MemPages: the per-instance
	// allocator enforces it (memcap.go), because wazero's own limit fails
	// memory.grow without telling anyone.
	if cfg.preempt() {
		// The termination checks are a call into Go at every wasm loop
		// header. Besides noticing the closed module, that call is the only
		// point where Go can preempt a spinning guest: Go's GC stop-the-world
		// cannot interrupt a goroutine executing wazero machine code, so
		// without the checks (Ctx nil: raftsim, mangosim sweep, bench) one
		// busy-looping guest hangs the whole process at the next GC, not
		// just its run.
		rc = rc.WithCloseOnContextDone(true)
	}
	return rc
}

// moduleConfig is the per-guest module configuration: name, argv, env. A
// child's argv is its request's, nothing from Config.
func (s *Sim) moduleConfig(n *node) wazero.ModuleConfig {
	var args []string
	if n.proc != nil {
		args = n.proc.argv
	} else {
		args = []string{s.cfg.argv0()}
		if s.cfg.Args != nil {
			args = append(args, s.cfg.Args(n.id)...)
		}
	}
	mc := wazero.NewModuleConfig().WithName(n.name).WithArgs(args...)
	for _, kv := range s.nodeEnv(n) {
		mc = mc.WithEnv(kv[0], kv[1])
	}
	return mc
}

// nodeEnv is the environment n's guest gets, as name/value pairs in order
// (a later name replaces an earlier one, as wazero's WithEnv does): a
// child's request env, whose entry without '=' is dropped, else Config.Env,
// whose entry without '=' sets the name to "". It is the one parse of
// both: moduleConfig sets these pairs and nodeTmpdir reads TMPDIR from
// them, so the scope's TMPDIR is the one the guest sees.
func (s *Sim) nodeEnv(n *node) [][2]string {
	env, bare := s.cfg.Env, true
	if n.proc != nil {
		env, bare = n.proc.env, false
	}
	out := make([][2]string, 0, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok || bare {
			out = append(out, [2]string{k, v})
		}
	}
	return out
}

// closeLeftovers closes guest modules a run left open, so the pooled
// runtime can reuse their names.
func (s *Sim) closeLeftovers() {
	for name := range s.byName {
		if m := s.rt.Module(name); m != nil {
			m.Close(s.ctx)
		}
	}
	s.closeChildMods()
}

// Run executes one simulation of wasm with cfg. The module is hashed once
// per call (ModuleHashes); a process that runs it many times loads it once
// (Load) and calls RunModule.
func Run(wasm []byte, cfg Config) (*Result, error) {
	return RunModule(loadModule(wasm), cfg)
}

// RunModule is Run of a Module made by Load: the same simulation, and no
// hash of the module (ModuleHashes).
//
// Experimental: as Module.
func RunModule(m *Module, cfg Config) (*Result, error) {
	if err := checkModule(m); err != nil {
		return nil, err
	}
	if cfg.Nodes == 0 {
		cfg.Nodes = 3
	}
	if err := cfg.check(); err != nil {
		return nil, err
	}
	fresh := Sim{
		cfg:     cfg,
		byName:  map[string]*node{},
		lis:     map[string]*listener{},
		udps:    map[string]*udpSock{},
		udpLast: map[[2]int]int64{},
		ctx:     context.Background(),
		wall0:   time.Now(),
		prof:    simProf{plast: time.Now()},
		pcg:     map[*rand.Rand]*rand.PCG{},
	}
	fresh.initStreams()
	fresh.initClockCharge()
	fresh.initClockPhase()
	fresh.initNetSched()
	return fresh.run(m, nil)
}

// newRand creates a registered PCG stream.
func (s *Sim) newRand(a, b uint64) *rand.Rand {
	p := rand.NewPCG(a, b)
	r := rand.New(p)
	s.pcg[r] = p
	return r
}

// simStream is one row of simStreams.
type simStream struct {
	field  func(s *Sim) **rand.Rand // the Sim field the stream lives in
	create func(s *Sim) *rand.Rand  // creates the stream from s.cfg.Seed and its registry stream; nil when a knob-gated init creates it instead (initClockCharge)
}

// simStreams lists every random stream Sim holds as a field, its own or in
// a struct group (clk): the twelve every run has, then the clock-charge
// stream. initStreams creates the rows with a constructor and clone copies
// every row (snapshot.go); TestSnapshotCopiesEveryStream holds the list to
// the struct, so a new *rand.Rand field of Sim fails that test until it has
// a row here. The branch re-seed (applyBranch) stays one Seed call per
// stream, which TestBranchReseedsEveryStream reads. Each constructor names
// its registry stream (streams.go, R10).
var simStreams = [...]simStream{
	{func(s *Sim) **rand.Rand { return &s.schedRng }, func(s *Sim) *rand.Rand { return s.newRand(s.cfg.Seed, schedStream) }},
	{func(s *Sim) **rand.Rand { return &s.netRng }, func(s *Sim) *rand.Rand { return s.newRand(s.cfg.Seed, netStream) }},
	{func(s *Sim) **rand.Rand { return &s.schedChaosRng }, func(s *Sim) *rand.Rand { return s.newRand(s.cfg.Seed, schedChaosStream) }},
	{func(s *Sim) **rand.Rand { return &s.yieldRng }, func(s *Sim) *rand.Rand { return s.newRand(s.cfg.Seed, yieldStream) }},
	{func(s *Sim) **rand.Rand { return &s.planRng }, func(s *Sim) *rand.Rand { return s.newRand(s.cfg.Seed, faultPlanStream) }},
	{func(s *Sim) **rand.Rand { return &s.legacyPlanRng }, func(s *Sim) *rand.Rand { return s.newRand(s.cfg.Seed, legacyPlanStream) }},
	{func(s *Sim) **rand.Rand { return &s.netDropRng }, func(s *Sim) *rand.Rand { return s.newRand(s.cfg.Seed, netDropStream) }},
	{func(s *Sim) **rand.Rand { return &s.netLossRng }, func(s *Sim) *rand.Rand { return s.newRand(s.cfg.Seed, netLossStream) }},
	{func(s *Sim) **rand.Rand { return &s.netResetRng }, func(s *Sim) *rand.Rand { return s.newRand(s.cfg.Seed, netResetStream) }},
	{func(s *Sim) **rand.Rand { return &s.udpLossRng }, func(s *Sim) *rand.Rand { return s.newRand(s.cfg.Seed, udpLossStream) }},
	{func(s *Sim) **rand.Rand { return &s.udpReorderRng }, func(s *Sim) *rand.Rand { return s.newRand(s.cfg.Seed, udpReorderStream) }},
	{func(s *Sim) **rand.Rand { return &s.udpDupRng }, func(s *Sim) *rand.Rand { return s.newRand(s.cfg.Seed, udpDupStream) }},
	// initClockCharge creates it only when Config.ClockCharge > 0 (clockcharge.go); else it stays nil, here and in a fork
	{func(s *Sim) **rand.Rand { return &s.clk.clockRng }, nil},
}

// initStreams creates the streams every Sim has, whatever its config: the
// simStreams rows with a constructor, from Config.Seed. Run, TakeSnapshot
// and GeneratePlan each build their Sim through it; a stream that depends
// on a knob has its own init (initClockCharge, initNetSched).
func (s *Sim) initStreams() {
	for _, st := range simStreams {
		if st.create != nil {
			*st.field(s) = st.create(s)
		}
	}
}

// run sets up a runtime for the Sim and either starts it from time 0
// (from == nil) or continues a snapshot copy (snapshot.go). The module is
// made (Load, or loadModule in the []byte entry points) before run, so
// nothing here hashes it.
func (fresh Sim) run(mod *Module, from *Snapshot) (*Result, error) {
	if err := checkImports(mod.fixedBytes); err != nil {
		return nil, err
	}
	if err := checkCrashImport(mod.fixedBytes, fresh.cfg.Crash); err != nil {
		return nil, err
	}
	if err := checkSchedSpan(mod.fixedBytes, fresh.cfg); err != nil {
		return nil, err
	}
	wall := time.Now()
	cfg := fresh.cfg
	var s *Sim
	comp := cfg.compiler()
	var compile time.Duration
	var m wazero.CompiledModule
	finished := false // set just before the run returns normally (not by a panic)
	if cfg.Fast {
		// A pooled runtime: host modules and the compiled guest are reused
		// across runs. The pooled Sim struct is reset in place, so the host
		// functions (method values bound to it) see the new run.
		tc := time.Now()
		e, err := comp.getModule(mod, cfg)
		if err != nil {
			return nil, err
		}
		defer func() {
			if e.sim.stopped || !finished {
				// wazero closed a stopped run's running instance from
				// another goroutine, or the run panicked half way (its
				// guests and Sim are in an unknown state): never reuse
				// that runtime.
				e.rt.Close(bgCtx)
				return
			}
			comp.put(e)
		}()
		compile = time.Since(tc)
		s = e.sim
		*s = fresh
		s.rt, s.info, s.comp, m = e.rt, e.info, comp, e.mod
		defer s.closeLeftovers()
	} else {
		s = &fresh
		s.comp = comp
		cctx := s.ctx
		if cfg.GuestProf != nil {
			cctx = experimental.WithFunctionListenerFactory(cctx, cfg.GuestProf)
		}
		rt, err := comp.newRuntime(s.ctx, cfg)
		if err != nil {
			return nil, err
		}
		s.rt = rt
		defer s.rt.Close(s.ctx)
		if err := s.installHost(); err != nil {
			return nil, err
		}
		comp.mu.Lock()
		comp.compiles++
		tc := time.Now()
		m, err = compileGuest(cctx, s.rt, mod, nil)
		compile = time.Since(tc)
		comp.mu.Unlock()
		if err != nil {
			return nil, err
		}
	}
	s.mod = m
	if cfg.WallLimit > 0 {
		s.wch.wallEnd = wall.Add(cfg.WallLimit)
	}
	s.wch.sw.on = cfg.preempt() || cfg.WallLimit > 0 // a stoppable run records its steps for the spin report (spinwatch.go)
	if cfg.Wakes != nil {
		s.wk = newWakeRun()
	}
	if cfg.preempt() {
		// Guest calls get the run's context: wazero closes the running
		// instance when it is done (runtimeConfig).
		s.ctx, s.done = cfg.Ctx, cfg.Ctx.Done()
		if cfg.Watchdog > 0 {
			defer s.armWatchdog()() // s.ctx and s.done become a child of Config.Ctx (watchdog.go)
		}
	}
	if cfg.Prof != nil {
		cfg.Prof.mu.Lock()
		cfg.Prof.Compile += compile
		cfg.Prof.mu.Unlock()
		s.prof.plast = time.Now()
	}

	if from != nil {
		s.restoreGuests(from)
		s.loop()
		r, err := s.result(wall, compile)
		finished = true
		return r, err
	}
	if s.cfg.Servers == 0 {
		s.cfg.Servers = cfg.Nodes
	}
	s.leader = -1
	s.initSupervisor()
	s.clk.monoOff = make([]int64, cfg.Nodes)
	s.clk.realOff = make([]int64, cfg.Nodes)
	s.clk.compSkew = make([]int64, cfg.Nodes)
	picks, _ := cfg.diskPicks() // checked by cfg.check
	for i := 0; i < cfg.Nodes; i++ {
		d := disk.New(cfg.Disk, s.newRand(cfg.Seed, diskStream(i)))
		d.Clock = s.virtNow // Mode.FS periodic commits; read only when a profile has them
		if picks != nil {
			d.SetPicks(picks[i])
		}
		for _, f := range cfg.Files {
			if e := d.Preload(f.Path, f.Data, f.Dir); e != disk.OK {
				return nil, fmt.Errorf("host: preload %s: %w", f.Path, e)
			}
		}
		s.disks = append(s.disks, d)
	}
	if err := s.armInit(); err != nil {
		return nil, err
	}
	s.planFaults()
	if cfg.Branch == nil || cfg.Branch.Keep {
		s.planRandom()
	}
	s.scheduleFaults()
	s.nodes = make([]*node, cfg.Nodes)
	for i := 0; i < cfg.Nodes; i++ {
		s.spawn(i, 0)
	}
	s.scheduleKills(0)
	s.scheduleLiveness()
	s.loop()
	r, err := s.result(wall, compile)
	finished = true
	if we := s.waited(s.now, true); err == nil && s.br.capture != nil && !s.br.brDone && we != nil {
		return nil, we // TakeSnapshot: a host wait deferred the branch point to the end
	}
	return r, err
}

// result finishes the run. A stopped run has no result (its trace is cut at
// an arbitrary point), only the error, which StoppedError wraps with the
// clock metadata a report hint reads.
func (s *Sim) result(wall time.Time, compile time.Duration) (*Result, error) {
	starved := s.stopWatchdog()
	pend := s.maxPendWait()
	spins := s.maxMonoReads()
	capSpins := s.maxCapMonoReads()
	missN, missLast := s.udpMiss()
	spinSteps, spinWall, spinVirt, spinNode := 0, time.Duration(0), time.Duration(0), ""
	virtFlat := false
	if s.wch.sw.on {
		virtFlat, spinSteps, spinWall, spinVirt, spinNode = s.wch.sw.report()
	}
	r := s.finish(wall, compile)
	if s.stopped {
		cause := context.Cause(s.ctx)
		if s.wch.wallHit {
			cause = fmt.Errorf("%w (%v)", ErrWallLimit, s.cfg.WallLimit)
		}
		return nil, &StoppedError{err: fmt.Errorf("%w after %v of wall time (virtual %v, %d steps): %w%s", ErrStopped, time.Since(wall).Round(time.Millisecond), time.Duration(s.now), s.steps, cause, starved), MaxPendWait: pend, VirtNow: time.Duration(s.now), MaxMonoReads: spins, CapMonoReads: capSpins,
			VirtFlat: virtFlat, SpinSteps: spinSteps, SpinWall: spinWall, SpinVirt: spinVirt, SpinNode: spinNode,
			SetupCalls: s.setupCalls, SetupHeld: s.setupHeld || len(s.setupHolds) > 0, SetupBreak: s.setupBreak,
			UdpNomatch: missN, UdpNomatchLast: missLast}
	}
	// Here, not in finish: a stopped run also runs finish, and its disks are
	// cut at an arbitrary point, so it gets no end capture.
	if t := s.cfg.DiskTap; t != nil {
		t.End(s.nodeNames(), s.now, s.disks)
	}
	r.MaxPendWait = pend
	r.MaxMonoReads = spins
	r.CapMonoReads = capSpins
	r.UdpNomatch, r.UdpNomatchLast = missN, missLast
	return r, nil
}

// maxPendWait is the largest remaining virtual wait, at the moment of the
// call, of a clock subscription (wasi.go poll_oneoff sub tag 0) a guest is
// blocked in: its deadline lies past s.now and has not fired. A guest whose
// goroutines stay runnable keeps such a wait pending forever (the clock
// freezes while a runnable goroutine exists), which is the measured evidence
// behind exec's spin-stall hint; a run the guest ended on its own keeps it
// only when it really stalled. Node and child-process incarnations both
// count. Metadata only: nothing traces it (H1, R15).
func (s *Sim) maxPendWait() time.Duration {
	var best int64
	for _, ns := range [][]*node{s.nodes, s.procs.procs} {
		for _, n := range ns {
			if n == nil || n.state != stBlocked {
				continue
			}
			for _, sb := range n.subs {
				if sb.tag != 0 {
					continue
				}
				best = max(best, sb.deadline-s.now)
			}
		}
	}
	return time.Duration(best)
}

// maxMonoReads is the largest count of monotonic clock reads, at the moment
// of the call, that one node or child-process incarnation made without
// really blocking once (node.monoReads: the count never restarts at a spin
// wait). During a runnable-goroutine stall the guest runtime never enters
// poll_oneoff (a runnable goroutine keeps the scheduler busy), so no clock
// subscription is ever pending and maxPendWait reads 0; the runtime's
// scheduling-latency tracking reads the monotonic clock on every 8th
// goroutine switch out of _Grunning, so this streak is the stall evidence
// there, and a long run of goroutine handoffs grows it too.
// Metadata only: nothing traces it (H1, R15).
func (s *Sim) maxMonoReads() int64 {
	var best int64
	for _, ns := range [][]*node{s.nodes, s.procs.procs} {
		for _, n := range ns {
			if n == nil {
				continue
			}
			best = max(best, int64(n.monoReads))
		}
	}
	return best
}

// maxCapMonoReads is the fresh clock-read streak of the incarnation whose cap
// refusal ended the run: the last entry of s.mem.memCapHit (exit order), and
// only when it is a root node. A child process that hit its own cap and died
// before the run's ending incarnation did is not the test's stall, even when
// it is un-waited and still in procs.procs (review pr77-gemini-r3 claim 3).
// Unlike maxMonoReads, a later blocking call (such as Go's runtime parking in
// poll_oneoff before it throws out of memory) does not erase it. Metadata
// only: nothing traces it (H1, R15).
func (s *Sim) maxCapMonoReads() int64 {
	if len(s.mem.memCapHit) == 0 {
		return 0
	}
	n := s.byName[s.mem.memCapHit[len(s.mem.memCapHit)-1]]
	if n == nil || n.proc != nil { // no such node, or a child process: not the run-ending node
		return 0
	}
	return int64(n.capMonoReads)
}

// maxPeakMonoReads is the largest monoReads streak one node or child-process
// incarnation reached at any moment of the run (node.peakMonoReads): a block
// after the streak does not erase it, so a listing run's TestMain setup reads
// survive its teardown block (review pr77-gemini-r3 claim 2). Metadata only:
// nothing traces it (H1, R15).
func (s *Sim) maxPeakMonoReads() int64 {
	var best int64
	for _, ns := range [][]*node{s.nodes, s.procs.procs} {
		for _, n := range ns {
			if n == nil {
				continue
			}
			best = max(best, int64(n.peakMonoReads))
		}
	}
	return best
}

// StoppedError wraps a stopped run's ErrStopped error with the clock
// metadata exec's spin-stall hint reads (maxPendWait, maxMonoReads and
// maxCapMonoReads, at the stop). Error and Unwrap are the wrapped error's
// own, so every reader of the text, and errors.Is(err, ErrStopped), sees
// exactly what it saw before; the fields are out of band and never traced
// (H1, R15).
type StoppedError struct {
	err error // the stopped-run error (ErrStopped-wrapped), unwrapped by Unwrap
	// MaxPendWait is Result.MaxPendWait's stopped-run value: the largest
	// remaining virtual wait of a pending clock subscription at the stop
	// (maxPendWait); 0 = none was pending.
	MaxPendWait time.Duration
	// VirtNow is the sim clock, virtual ns, at the stop. It varies with the
	// host's speed whenever the guest mixes computing with waiting, so it is
	// metadata for a hint's gate, never printed and never in report.json.
	VirtNow time.Duration
	// MaxMonoReads is Result.MaxMonoReads's stopped-run value: the largest
	// count of monotonic clock reads one incarnation made without really
	// blocking, at the stop (maxMonoReads); 0 = none since the last block.
	MaxMonoReads int64
	// CapMonoReads is Result.CapMonoReads's stopped-run value: the largest
	// fresh count of monotonic clock reads one incarnation made without
	// really blocking, at the moment the guest memory cap refused a grow
	// (maxCapMonoReads); 0 = the cap refused no fresh grow.
	CapMonoReads int64
	// VirtFlat is the measured shape of the steps the run recorded before
	// the stop (spinwatch.go): the window full (spinWinSteps steps), a wall
	// span measured, and at most spinMaxVirtPerStep of virtual advance a
	// step - the shape of a spin-wait that yields, and equally of work that
	// never waits on a timer (a CPU-bound guest's goroutine handoffs take
	// steps at a frozen clock too). The host sees nodes' steps, not guest
	// goroutines or channels, so no signal here separates the two: this
	// field states the measurement, not a verdict, and the report's consumer
	// (cmd/mangosim wallTimeoutReason) names both hypotheses. false = no
	// window measured (a short run, a progressing one, or a run that cannot
	// be stopped). Metadata, never traced (H1, R15).
	VirtFlat bool
	// SpinSteps is the number of steps in the window the spin report read
	// (spinWinSteps when the window is full, whatever VirtFlat is); 0 = the
	// run recorded fewer than two steps, or could not be stopped. Metadata,
	// never traced.
	SpinSteps int
	// SpinWall is the window's wall span, from its oldest recorded step's
	// entry to its newest's; 0 = no window. Metadata, never traced.
	SpinWall time.Duration
	// SpinVirt is the window's virtual advance over the same steps;
	// 0 = the virtual clock did not move in the window. Metadata, never
	// traced.
	SpinVirt time.Duration
	// SpinNode is the trace name of the node whose guest goroutine ran the
	// most steps of the window, the oldest entry's node on a tie; "" = no
	// window. Metadata, never traced.
	SpinNode string
	// SetupCalls, SetupHeld and SetupBreak are Result's same-named fields at
	// the stop: a run the host stopped inside a crashtest.Setup (the hold
	// never released) reads SetupHeld here, where no Result is built.
	// Metadata, never traced (H1, R15).
	SetupCalls int  // the crashtest.Setup entries the run made before the stop; 0 = it never called Setup
	SetupHeld  bool // true when a Setup hold was open at the stop, or the verdict had dropped one
	SetupBreak bool // true when a Setup's function had left by panic or Goexit before the stop
	// UdpNomatch and UdpNomatchLast are Result's same-named fields at the
	// stop (udpnomatch.go): a wall timeout is a timeout verdict too, so its
	// reason carries the same no-socket note. Metadata, never traced
	// (H1, R15).
	UdpNomatch     int    // the datagrams the run sent to an address with no socket; 0 = none
	UdpNomatchLast string // the last such address; "" = none
}

func (e *StoppedError) Error() string { return e.err.Error() }

// Unwrap reaches the wrapped ErrStopped error (errors.Is, errors.As).
func (e *StoppedError) Unwrap() error { return e.err }

// nodeNames is the trace name of each node's current incarnation, by node
// id, as the disk tap's End call names s.disks.
func (s *Sim) nodeNames() []string {
	names := make([]string, len(s.nodes))
	for i, n := range s.nodes {
		if n != nil {
			names[i] = n.name
		}
	}
	return names
}

func (s *Sim) finish(wall time.Time, compile time.Duration) *Result {
	cfg := s.cfg
	s.acct(CatEnd)
	var gmem uint64
	for _, c := range s.procs.procs { // children first, as plain terminations (no cascade, nothing released)
		if c.state != stDead {
			if c.mod != nil {
				gmem = max(gmem, uint64(c.mod.Memory().Size()))
			}
			c.proc.killed = true
			s.terminate(c)
		}
	}
	for _, n := range s.nodes {
		if n.state != stDead {
			if n.mod != nil {
				gmem = max(gmem, uint64(n.mod.Memory().Size()))
			}
			s.terminate(n)
		}
	}
	res := &Result{Trace: s.trace.Bytes(), Nodes: cfg.Nodes, Steps: s.steps, Events: s.events, VirtEnd: time.Duration(s.now), Disks: s.disks, FastCalls: s.fp.fastCalls, FastBytes: s.fp.fastBytes, Unsupported: s.unsup, ArmedAt: s.arm.armedAt(),
		DiskModel: disk.Models(s.disks), StrictTags: disk.StrictTags(s.disks), DiskFaults: s.diskFaults,
		SetupCalls: s.setupCalls, SetupHeld: s.setupHeld || len(s.setupHolds) > 0, SetupBreak: s.setupBreak}
	// Each "disk crash:" line was one disk.FS.Crash, which the disk counts
	// (Stats.Crashes). A fork's disks carry the count of the run it forked
	// from (FS.Clone copies Stats), as its trace carries the lines.
	for _, d := range s.disks {
		res.DiskCrashes += d.Stats.Crashes
	}
	if s.arm != nil {
		s.finishProbers()
		res.OpFaults, res.PlanUntaken = s.arm.injected, s.arm.untaken
	}
	if s.crash != nil && s.crash.injected != nil { // a crash-point of a run without Arm
		res.OpFaults = s.crash.injected
	}
	sum := sha256.Sum256(res.Trace)
	res.GuestMem = gmem
	res.MemCapHit, res.PeakMemPages = s.mem.memCapHit, uint32(s.mem.memPeak>>16)
	res.PeakMonoReads = s.maxPeakMonoReads()
	res.Emulated = s.emulated()
	res.TraceHash = hex.EncodeToString(sum[:])
	res.Wall = time.Since(wall)
	res.Compile = compile
	if cfg.Prof != nil {
		s.acct(CatSched)
		cfg.Prof.merge(s)
	}
	if cfg.Wakes != nil {
		cfg.Wakes.merge(s.wk, res)
	}
	return res
}

// planFaults draws the kv harness's random partitions (Net.RandPartitions)
// and kills (RandKills) from legacyPlanStream, and traces each one. Under a
// lifted plan (Config.Plan.Lifted, LiftPlan) it returns after the copy of
// the explicit partitions: the plan lists those draws as events, which
// planRandom applies in the draw's place, so nothing is drawn and the counts
// on the Config change nothing.
func (s *Sim) planFaults() {
	srv := s.cfg.Servers // Servers = Nodes unless set: the draws below are then as before
	s.parts = append(s.parts, s.cfg.Net.Partitions...)
	if p := s.cfg.Plan; p != nil && p.Lifted {
		return
	}
	for i := 0; i < s.cfg.Net.RandPartitions; i++ {
		w := s.cfg.Net.RandWindow
		if w == 0 {
			w = 1500 * time.Millisecond
		}
		from := time.Duration(s.legacyPlanRng.Int64N(int64(w)))
		dur := 100*time.Millisecond + time.Duration(s.legacyPlanRng.Int64N(int64(time.Second)))
		side := []int{s.legacyPlanRng.IntN(srv)}
		s.parts = append(s.parts, Partition{From: from, To: from + dur, Side: side})
		s.tracef("sim", trace.FmtPlanPartition, side, from, from+dur)
	}
	killWin := s.cfg.RandKillWindow
	if killWin == 0 {
		killWin = 1200 * time.Millisecond
	}
	for i := 0; i < s.cfg.RandKills; i++ {
		nd := 1 + s.legacyPlanRng.IntN(srv-1)
		at := 100*time.Millisecond + time.Duration(s.legacyPlanRng.Int64N(int64(killWin)))
		down := 50*time.Millisecond + time.Duration(s.legacyPlanRng.Int64N(int64(500*time.Millisecond)))
		s.cfg.Kills = append(s.cfg.Kills, Kill{Node: nd, At: at, RestartAt: at + down})
		s.tracef("sim", trace.FmtPlanKill, nd, at, at+down)
	}
}

// ---- scheduler ----

func (s *Sim) loop() {
	stop := int64(s.cfg.StopAt)
	for {
		if s.done != nil {
			select {
			case <-s.done:
				// Config.Ctx is done. A guest that was running has been
				// stopped by wazero and its step has returned; finish
				// terminates the blocked ones.
				s.stopped = true
				return
			default:
			}
		}
		if !s.wch.wallEnd.IsZero() && time.Now().After(s.wch.wallEnd) {
			// Config.WallLimit passed (wall clock, R12: a harness bound
			// outside the trace). At a step boundary no guest is running;
			// finish terminates the blocked ones.
			s.stopped, s.wch.wallHit = true, true
			return
		}
		if s.branchDue() {
			s.br.brDone = true
			if s.br.capture != nil && s.br.capture(s) {
				return
			}
			s.applyBranch(s.cfg.Branch.Seed)
		}
		var runnable []*node
		for _, n := range s.nodes {
			if n.paused > s.now {
				continue
			}
			if n.state == stStart || (n.state == stBlocked && s.ready(n)) {
				runnable = append(runnable, n)
			}
		}
		runnable = s.procRunnable(runnable)
		if len(runnable) > 0 {
			n := runnable[s.schedRng.IntN(len(runnable))]
			s.step(n)
			continue
		}
		if len(s.evq) > 0 && s.evq[0].kind == evSYN && s.evq[0].a.prober {
			s.pruneDeadProbers(stop)
		}
		next := int64(-1)
		if len(s.evq) > 0 {
			next = s.evq[0].at
		}
		for _, n := range s.nodes {
			if n.paused > s.now && (n.state == stStart || n.state == stBlocked) {
				if next < 0 || n.paused < next {
					next = n.paused
				}
				continue
			}
			if n.state != stBlocked {
				continue
			}
			for _, sb := range n.subs {
				if sb.timed() && (next < 0 || sb.deadline < next) {
					next = sb.deadline
				}
			}
		}
		next = s.procNext(next)
		if next < 0 {
			s.tracef("sim", trace.FmtQuiescent)
			return
		}
		if next > stop {
			s.now = stop
			s.tracef("sim", trace.FmtStop)
			return
		}
		advanced := false
		if next > s.now {
			s.now = next
			advanced = true
		}
		fired := false
		if len(s.evq) > 0 && s.evq[0].at <= s.now {
			e := heap.Pop(&s.evq).(*event)
			s.events++
			s.acct(e.cat)
			s.fire(e)
			s.acct(CatSched)
			fired = true
		}
		if s.wk != nil && advanced {
			s.wakeAdvance(fired)
		}
	}
}

func (s *Sim) step(n *node) {
	s.steps++
	if s.wch.sw.on { // the spin report's ring (spinwatch.go): wall only for the report (R12)
		s.wch.sw.record(int64(s.steps), s.now, n, int64(time.Since(s.wall0)))
	}
	if s.cfg.TraceSched {
		s.tracef(n.name, trace.FmtRun)
	}
	if n.state == stStart {
		s.acct(CatInst)
		if s.wk != nil {
			s.wakeSegStart(n)
		}
	} else {
		s.acct(guestCat(n))
	}
	if s.wch.wd != nil {
		s.wch.wd.enter(s.steps, n)
	}
	n.resume <- false
	<-n.yield
	if s.wch.wd != nil {
		s.wch.wd.leave()
	}
	s.guestOut(n)
	s.acct(CatSched)
}

func (s *Sim) ready(n *node) bool {
	for _, sb := range n.subs {
		if s.subReady(n, sb) {
			return true
		}
	}
	return false
}

func (s *Sim) subReady(n *node, sb sub) bool {
	switch sb.tag {
	case 0:
		return sb.deadline <= s.now
	case 1:
		e := n.fds[sb.fd]
		if e == nil {
			return true
		}
		if e.f != nil || e.d {
			return true // a file, and the synthetic fd directory, are always ready (Linux poll of a directory fd answers at once)
		}
		if e.p != nil {
			return e.p.readable()
		}
		if e.l != nil {
			return len(e.l.queue) > 0 || e.l.dead
		}
		if e.u != nil {
			return len(e.u.q) > 0
		}
		return len(e.ep.rbuf) > 0 || e.ep.eof || e.ep.reset || e.ep.timedOut
	case 2:
		if e := n.fds[sb.fd]; e != nil && e.p != nil {
			return e.p.writable()
		}
		return true
	case subDisk, subSpin:
		return sb.deadline <= s.now
	case subProc:
		p := n.kid(int(sb.fd))
		return p == nil || p.done
	}
	return false
}

func fnv(b []byte) uint32 {
	h := uint32(2166136261)
	for _, c := range b {
		h ^= uint32(c)
		h *= 16777619
	}
	return h
}

// virtNow is the sim clock in virtual ns (disk.FS.Clock).
func (s *Sim) virtNow() int64 { return s.now }
