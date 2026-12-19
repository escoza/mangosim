package host

// Snapshot and fork of a whole simulation (requires Config.Fast).
//
// A snapshot is taken at a scheduler point: every live guest is blocked in
// poll_oneoff (or not started, which the branch point excludes). On wasm the
// Go runtime keeps all of its state in linear memory plus 8 globals (SP, CTXT,
// g, RET0-3, PAUSE): goroutine switches already unwind the wasm call stack and
// resume functions from return addresses on the Go stack. So a guest snapshot
// is its memory bytes and globals. To restore one, the host instantiates the
// rewritten module (no _start), copies memory and globals back, writes the
// PC of the runtime.poll_oneoff wasmimport wrapper at -8(SP), and calls the
// exported wasm_pc_f_loop. The loop re-enters the wrapper, which re-reads its
// arguments from the (restored) Go stack and calls poll_oneoff again; the host
// treats that call as the return of the snapshotted one. The wrapper has no
// frame, so its return address is at 0(SP) and the loop then resumes the
// caller exactly where the original instance would have.
//
// Host state (clock, event queue, simulated TCP, disks, every PCG stream,
// partitions, fault plan, trace so far) is deep-copied.

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/sys"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/fastpath"
	"go.escoza.com/mangosim/trace"
)

// Branch marks a branch point: the first scheduler point at or after At
// where no node is still booting and no live node is parked in a host wait
// (an fsync or spin wait, which a restored guest could not resume). Unless
// Keep is set, every random stream is re-seeded there from Seed and the
// seeded random faults are planned then. With Keep nothing changes (the
// point only serves as a snapshot point), so Run with Branch{Keep: true}
// equals Run without a Branch.
type Branch struct {
	At   time.Duration // the branch point is the first scheduler point at or after it with no node booting or in a host wait
	Seed uint64        // every random stream is re-seeded from it at the branch point (ignored with Keep)
	Keep bool          // true: no re-seed and no fault re-plan; the point only serves as a snapshot point
}

// branchDue reports whether the branch point fires at this scheduler point
// (Sim.loop's top, the one place a branch fires or a snapshot is taken).
func (s *Sim) branchDue() bool {
	b := s.cfg.Branch
	return b != nil && !s.br.brDone && s.now >= int64(b.At) && !s.starting() && !s.deferBranch()
}

func (s *Sim) starting() bool {
	for _, n := range s.nodes {
		if n.state == stStart {
			return true
		}
	}
	return false
}

func (s *Sim) applyBranch(seed uint64) {
	if s.cfg.Branch.Keep {
		return
	}
	s.cfg.Seed = seed
	s.tracef("sim", trace.FmtBranchSeed, seed)
	s.pcg[s.schedRng].Seed(seed, schedStream)
	s.pcg[s.netRng].Seed(seed, netStream)
	if s.planRng != nil { // nil only in tests that build a Sim by hand
		s.pcg[s.planRng].Seed(seed, faultPlanStream)
	}
	if s.legacyPlanRng != nil {
		s.pcg[s.legacyPlanRng].Seed(seed, legacyPlanStream)
	}
	if s.netDropRng != nil { // the six coin streams: nil only in tests that build a Sim by hand
		s.pcg[s.netDropRng].Seed(seed, netDropStream)
	}
	if s.netLossRng != nil {
		s.pcg[s.netLossRng].Seed(seed, netLossStream)
	}
	if s.netResetRng != nil {
		s.pcg[s.netResetRng].Seed(seed, netResetStream)
	}
	if s.udpLossRng != nil {
		s.pcg[s.udpLossRng].Seed(seed, udpLossStream)
	}
	if s.udpReorderRng != nil {
		s.pcg[s.udpReorderRng].Seed(seed, udpReorderStream)
	}
	if s.udpDupRng != nil {
		s.pcg[s.udpDupRng].Seed(seed, udpDupStream)
	}
	s.pcg[s.schedChaosRng].Seed(seed, schedChaosStream)
	if s.yieldRng != nil { // nil only in tests that build a Sim by hand
		s.pcg[s.yieldRng].Seed(seed, yieldStream)
	}
	if s.clk.clockRng != nil {
		s.pcg[s.clk.clockRng].Seed(seed, clockChargeStream)
	}
	for i, d := range s.disks {
		s.pcg[d.Rng()].Seed(seed, diskStream(i))
	}
	for _, n := range s.byName {
		if n.state == stDead {
			continue
		}
		if n.proc != nil { // a child process has its own stream (spawnProc)
			s.pcg[n.rng].Seed(seed, childStream(n.id, n.inc, n.proc.pid))
		} else {
			s.pcg[n.rng].Seed(seed, nodeStream(n.id, n.inc))
		}
	}
	nk, np, nc, nparts, ns, nd := len(s.cfg.Kills), len(s.cfg.Pauses), len(s.cfg.ClockSteps), len(s.parts), len(s.cfg.SlowDisks), len(s.cfg.DiskFaults)
	nio := len(s.cfg.SlowIOs)
	s.planRandom()
	s.scheduleFaultsFrom(np, nc, nparts, ns, nd, nio)
	s.scheduleKills(nk)
}

type guestImage struct {
	mem     []byte   // the guest's whole linear memory at the branch point
	globals []uint64 // the exported mangosim.g<i> globals in index order; 0 is SP
}

// Snapshot is a frozen simulation at a branch point. It is immutable; each
// Fork deep-copies it.
type Snapshot struct {
	wasm   []byte                 // the guest module a fork instantiates
	sim    *Sim                   // detached copy, never run
	guests map[string]*guestImage // per node, by trace name: its memory and globals
	At     time.Duration          // virtual time of the snapshot
	Take   time.Duration          // wall time to take it (run to the branch point + copy)
	Bytes  int                    // guest memory held
	// Waited is non-nil when the branch point waited for a host wait to
	// end: the first waiter and the first point it waited at (From, which
	// equals At when the wait ended in the same instant); End is At.
	Waited *HostWaitError
}

// ErrNoBranchPoint is returned by TakeSnapshot when the run ends (stop time,
// or nothing left to run) before reaching its branch point; a *HostWaitError
// Is it when a host wait deferred the point to the end.
var ErrNoBranchPoint = errors.New("the run ended before the branch point")

// TakeSnapshot runs cfg until its branch point and snapshots it there.
func TakeSnapshot(wasm []byte, cfg Config) (*Snapshot, error) {
	if !cfg.Fast || cfg.Branch == nil {
		return nil, errors.New("snapshot needs Config.Fast and Config.Branch")
	}
	t0 := time.Now()
	var snap *Snapshot
	var cerr error
	if cfg.Nodes == 0 {
		cfg.Nodes = 3
	}
	if err := cfg.check(); err != nil {
		return nil, err
	}
	fresh := Sim{cfg: cfg, byName: map[string]*node{}, lis: map[string]*listener{}, udps: map[string]*udpSock{}, udpLast: map[[2]int]int64{}, ctx: bgCtx, wall0: time.Now(), prof: simProf{plast: time.Now()}, pcg: map[*rand.Rand]*rand.PCG{}}
	fresh.initStreams()
	fresh.initClockCharge()
	fresh.initClockPhase()
	fresh.br.capture = func(s *Sim) bool { snap, cerr = s.snapshot(); return true }
	if _, err := fresh.run(loadModule(wasm), nil); err != nil {
		return nil, err
	}
	if cerr != nil {
		return nil, cerr
	}
	if snap == nil {
		return nil, ErrNoBranchPoint
	}
	snap.wasm = wasm
	snap.Take = time.Since(t0)
	return snap, nil
}

// Fork continues the snapshot with the branch seed (ignored with Keep). It
// equals Run of the snapshot's config with Branch.Seed = seed.
func (sn *Snapshot) Fork(seed uint64, prof *Prof) (*Result, error) {
	return sn.ForkWith(seed, prof, nil)
}

// ForkWith is Fork with adjust applied to the forked run's config before it
// runs: settings of the resumed part only (TraceSched, StopAt), as
// `mangosim replay -from -sched/-stop` uses. They change the trace by
// construction (scheduler lines, a shorter run); nothing in the snapshot
// does.
func (sn *Snapshot) ForkWith(seed uint64, prof *Prof, adjust func(*Config)) (*Result, error) {
	c, err := sn.forkSim(seed, prof, adjust)
	if err != nil {
		return nil, err
	}
	return c.run(loadModule(sn.wasm), sn)
}

// forkSim is the forked Sim ForkWith runs: a copy of the snapshot's, with
// adjust applied and validated. Its nodes are the ones the run uses
// (run copies the Sim, not its node map).
func (sn *Snapshot) forkSim(seed uint64, prof *Prof, adjust func(*Config)) (*Sim, error) {
	c := sn.sim.clone()
	c.cfg.Prof = prof
	if adjust != nil {
		adjust(&c.cfg)
		// The same validation check() runs on a fresh config (sim.go), so a
		// knob adjust can set that Run refuses is refused here too.
		if err := c.cfg.checkForkAdjust(); err != nil {
			return nil, err
		}
	}
	c.wall0, c.prof.plast = time.Now(), time.Now()
	c.br.brDone = true
	c.br.pendingSeed = seed
	return c, nil
}

// snapshot is called at the branch point (loop top) of a running Sim.
func (s *Sim) snapshot() (*Snapshot, error) {
	sn := &Snapshot{guests: map[string]*guestImage{}, At: time.Duration(s.now)}
	if err := s.hasWritableMaps(); err != nil {
		return nil, fmt.Errorf("snapshot: %v", err)
	}
	if err := s.procSnapshotErr(); err != nil {
		return nil, err
	}
	if err := s.crashSnapshotErr(); err != nil {
		return nil, err
	}
	for name, n := range s.byName {
		switch n.state {
		case stDead:
			continue
		case stBlocked:
		default:
			return nil, fmt.Errorf("snapshot: %s in state %d", name, n.state)
		}
		if tag, ok := n.inHostWait(); ok {
			// parked inside a host wait, not in poll_oneoff: a
			// restored guest would resume at the wrong point
			return nil, &HostWaitError{Node: name, Tag: tag}
		}
		mem := n.mod.Memory()
		b, _ := mem.Read(0, mem.Size())
		img := &guestImage{mem: append([]byte(nil), b...)}
		for i := 0; i < s.info.nGlobals; i++ {
			img.globals = append(img.globals, n.mod.ExportedGlobal(fmt.Sprintf("mangosim.g%d", i)).Get())
		}
		sn.guests[name] = img
		sn.Bytes += len(img.mem)
	}
	sn.Waited = s.waited(s.now, false)
	sn.sim = s.clone()
	return sn, nil
}

// restoreGuests prepares a forked Sim (already copied into its pooled
// struct): node back-pointers, one parked restore goroutine per blocked
// guest, and the branch re-seed.
func (s *Sim) restoreGuests(sn *Snapshot) {
	for _, n := range s.byName {
		n.sim = s
		n.tid = 0 // the source run's thread; an armed fork's mainRestore binds its own
		if n.state == stBlocked {
			go n.mainRestore(sn.guests[n.name])
		}
	}
	s.applyBranch(s.br.pendingSeed)
}

func (n *node) mainRestore(img *guestImage) {
	s := n.sim
	if s.wch.wd != nil {
		defer n.bindThread()() // as in main
	}
	if killed := <-n.resume; killed {
		// As in pollOneoff + main for a guest killed while blocked.
		n.flushOut()
		n.exited(nil, 137)
		return
	}
	prev := s.acct(CatRestore)
	code, err := n.restoreAndRun(img, prev)
	if err != nil {
		code = 255
		s.tracef(n.name, trace.FmtGuestError, guestStr(err.Error()))
	}
	n.exited(n.mod, code)
}

func (n *node) restoreAndRun(img *guestImage, prev Cat) (uint32, error) {
	s := n.sim
	mc := s.moduleConfig(n).WithStartFunctions()
	mod, err := s.instantiate(n, s.mod, mc)
	if err != nil {
		return 0, err
	}
	n.mod = mod
	mem := mod.Memory()
	if want := uint32(len(img.mem)); mem.Size() < want {
		if _, ok := mem.Grow((want - mem.Size()) / 65536); !ok {
			return 0, errors.New("restore: cannot grow memory")
		}
	}
	buf, _ := mem.Read(0, mem.Size())
	copy(buf, img.mem)
	for i, v := range img.globals {
		mod.ExportedGlobal(fmt.Sprintf("mangosim.g%d", i)).(api.MutableGlobal).Set(v)
	}
	sp := uint32(img.globals[0]) // global 0 is SP
	binary.LittleEndian.PutUint64(buf[sp-8:], s.info.pcFPollOneoff<<16)
	n.replay = true
	s.acct(prev)
	loop := mod.ExportedFunction("mangosim.pc_f_loop")
	params := make([]uint64, len(loop.Definition().ParamTypes()))
	_, err = loop.Call(s.ctx, params...)
	if err != nil {
		if ee, ok := err.(*sys.ExitError); ok {
			return ee.ExitCode(), nil
		}
		return 0, err
	}
	return 0, nil
}

// ---- deep copy ----

type cloner struct {
	dst    *Sim                                       // the copy being built
	nodes  map[*node]*node                            // memo: each source node copies once
	eps    map[*endpoint]*endpoint                    // memo: each source endpoint copies once
	lis    map[*listener]*listener                    // memo: each source listener copies once
	udps   map[*udpSock]*udpSock                      // memo: each source UDP socket copies once
	rngs   map[*rand.Rand]*rand.Rand                  // memo: each source PCG copies once
	disks  map[*disk.FS]*disk.FS                      // memo: each source disk copies once
	inodes map[*disk.FS]func(*disk.Inode) *disk.Inode // per disk: the inode remap its Clone returned
}

func (s *Sim) clone() *Sim {
	c := &Sim{}
	*c = *s
	k := &cloner{dst: c, nodes: map[*node]*node{}, eps: map[*endpoint]*endpoint{}, lis: map[*listener]*listener{}, udps: map[*udpSock]*udpSock{},
		rngs: map[*rand.Rand]*rand.Rand{}, disks: map[*disk.FS]*disk.FS{}, inodes: map[*disk.FS]func(*disk.Inode) *disk.Inode{}}
	c.pcg = map[*rand.Rand]*rand.PCG{}
	c.br.capture = nil
	c.wch.wd = nil // the source run's sampler; a fork arms its own (Config.Watchdog)
	// The spin report's ring (spinwatch.go) keeps the source's samples: a fork
	// reporting from them inherited a true prefix of its own schedule. Each
	// sample's node is re-pointed through the memo, so the window names the
	// fork's own nodes (the same names) and shares none of the source's.
	for i := range c.wch.sw.samp {
		c.wch.sw.samp[i].node = k.node(s, c.wch.sw.samp[i].node)
	}
	c.prof.pacc, c.prof.pcalls = [nCat]time.Duration{}, 0
	c.rt, c.mod = nil, nil
	// child modules belong to the source's runtime, which closes them at its
	// end: each run compiles its own (execModule)
	c.procs.childMods = nil
	// the struct copy above would share the lazily allocated digest; forks of
	// one snapshot hash concurrently (RunFork), so start from a fresh one
	c.fp.sha = fastpath.SHA256{}
	// config slices are appended to at branch points
	c.cfg.Kills = append([]Kill(nil), s.cfg.Kills...)
	c.cfg.Pauses = append([]Pause(nil), s.cfg.Pauses...)
	c.cfg.ClockSteps = append([]ClockStep(nil), s.cfg.ClockSteps...)
	c.cfg.SlowDisks = append([]SlowDisk(nil), s.cfg.SlowDisks...)
	c.dfw.slowEnd = append([]int64(nil), s.dfw.slowEnd...)
	c.cfg.SlowIOs = append([]SlowIO(nil), s.cfg.SlowIOs...)
	c.dfw.slowIOEnd = append([]int64(nil), s.dfw.slowIOEnd...)
	c.cfg.DiskFaults = append([]DiskFault(nil), s.cfg.DiskFaults...)
	c.diskFaults = append([]InjectedFault(nil), s.diskFaults...)
	c.setupHolds = append([]setupHoldEntry(nil), s.setupHolds...)     // a release edits the list in place
	c.cleanupHolds = append([]setupHoldEntry(nil), s.cleanupHolds...) // a release edits the list in place
	c.mem.memCapHit = append([]string(nil), s.mem.memCapHit...)
	c.dfw.dfOpen = append([]bool(nil), s.dfw.dfOpen...)
	c.dfw.dfIno = append([]uint64(nil), s.dfw.dfIno...)
	c.dfw.dfPath = append([]string(nil), s.dfw.dfPath...)
	c.cfg.Net.Partitions = append([]Partition(nil), s.cfg.Net.Partitions...)
	c.parts = make([]Partition, len(s.parts))
	for i, p := range s.parts {
		p.Side = append([]int(nil), p.Side...)
		c.parts[i] = p
	}
	for _, st := range simStreams { // Sim's own streams (sim.go), each copied once; nil stays nil
		*st.field(c) = k.rng(s, *st.field(s))
	}
	c.trace = *bytesBufferCopy(&s.trace)
	c.clk.monoOff = append([]int64(nil), s.clk.monoOff...)
	c.clk.realOff = append([]int64(nil), s.clk.realOff...)
	c.clk.compSkew = append([]int64(nil), s.clk.compSkew...)
	c.sup.supervised = append([]int(nil), s.sup.supervised...) // per fork: a fork's restarts count only in it; nil stays nil
	c.sup.supBegin = append([]int64(nil), s.sup.supBegin...)   // per fork: its window state only; nil stays nil
	c.disks = make([]*disk.FS, len(s.disks))
	for i, d := range s.disks {
		c.disks[i] = k.disk(s, d)
	}
	c.byName = map[string]*node{}
	for name, n := range s.byName {
		c.byName[name] = k.node(s, n)
	}
	c.nodes = make([]*node, len(s.nodes))
	for i, n := range s.nodes {
		c.nodes[i] = k.node(s, n)
	}
	c.lis = map[string]*listener{}
	for key, l := range s.lis {
		c.lis[key] = k.listener(s, l)
	}
	c.udpLast = map[[2]int]int64{}
	for k2, v := range s.udpLast {
		c.udpLast[k2] = v
	}
	c.udps = map[string]*udpSock{}
	for key, u := range s.udps {
		c.udps[key] = k.udp(s, u)
	}
	c.evq = make(evHeap, len(s.evq))
	for i, e := range s.evq {
		ne := *e
		ne.a, ne.b, ne.l = k.ep(s, e.a), k.ep(s, e.b), k.listener(s, e.l)
		c.evq[i] = &ne
	}
	return c
}

func (k *cloner) rng(s *Sim, r *rand.Rand) *rand.Rand {
	if r == nil {
		return nil
	}
	if c := k.rngs[r]; c != nil {
		return c
	}
	p := *s.pcg[r]
	c := rand.New(&p)
	k.rngs[r] = c
	k.dst.pcg[c] = &p
	return c
}

func (k *cloner) disk(s *Sim, d *disk.FS) *disk.FS {
	if c := k.disks[d]; c != nil {
		return c
	}
	c, mapIn := d.Clone(k.rng(s, d.Rng()))
	if d.Clock != nil {
		c.Clock = k.dst.virtNow // the copy's own clock (disk.FS.Clock)
	}
	k.disks[d], k.inodes[d] = c, mapIn
	return c
}

func (k *cloner) node(s *Sim, n *node) *node {
	if n == nil {
		return nil
	}
	if c := k.nodes[n]; c != nil {
		return c
	}
	c := &node{}
	*c = *n
	k.nodes[n] = c
	c.sim = k.dst
	c.mod = nil
	c.resume, c.yield = make(chan bool), make(chan struct{})
	c.rng = k.rng(s, n.rng)
	c.outBuf = append([]byte(nil), n.outBuf...)
	c.subs = append([]sub(nil), n.subs...)
	// The no-socket send report's addresses (udpnomatch.go): the branch's own
	// set, so it traces the misses it takes.
	for a := range n.udpMissSeen {
		if c.udpMissSeen == nil {
			c.udpMissSeen = make(map[string]bool, len(n.udpMissSeen))
		}
		c.udpMissSeen[a] = true
	}
	c.fs = k.disk(s, n.fs)
	c.flags = map[int32]uint16{}
	for fd, f := range n.flags {
		c.flags[fd] = f
	}
	c.fds = map[int32]*fdEntry{}
	files := map[*fileFD]*fileFD{}
	for fd, e := range n.fds {
		ne := &fdEntry{l: k.listener(s, e.l), ep: k.ep(s, e.ep), u: k.udp(s, e.u)}
		if cf := files[e.f]; e.f != nil && cf != nil {
			ne.f = cf // two fds of one open file description stay one
		} else if e.f != nil {
			f := *e.f
			f.in = k.inodes[n.fs](e.f.in)
			ne.f = &f
			files[e.f] = &f
		}
		ne.d = e.d // the synthetic fd directory names no object; the clone's listing reads from its own table (devfdNames)
		c.fds[fd] = ne
	}
	cloneMaps(n, c, k.inodes[n.fs], files)
	return c
}

func (k *cloner) ep(s *Sim, e *endpoint) *endpoint {
	if e == nil {
		return nil
	}
	if c := k.eps[e]; c != nil {
		return c
	}
	c := &endpoint{}
	*c = *e
	k.eps[e] = c
	c.owner = k.node(s, e.owner)
	c.peer = k.ep(s, e.peer)
	c.rbuf = append([]byte(nil), e.rbuf...)
	c.listening = k.listener(s, e.listening)
	return c
}

func (k *cloner) udp(s *Sim, u *udpSock) *udpSock {
	if u == nil {
		return nil
	}
	if c := k.udps[u]; c != nil {
		return c
	}
	c := &udpSock{}
	*c = *u
	k.udps[u] = c
	c.owner = k.node(s, u.owner)
	c.q = append([][]byte(nil), u.q...) // datagrams are never modified
	return c
}

func (k *cloner) listener(s *Sim, l *listener) *listener {
	if l == nil {
		return nil
	}
	if c := k.lis[l]; c != nil {
		return c
	}
	c := &listener{}
	*c = *l
	k.lis[l] = c
	c.owner = k.node(s, l.owner)
	c.queue = make([]*endpoint, len(l.queue))
	for i, e := range l.queue {
		c.queue[i] = k.ep(s, e)
	}
	return c
}

var bgCtx = context.Background()

func bytesBufferCopy(b *bytes.Buffer) *bytes.Buffer {
	var c bytes.Buffer
	c.Write(b.Bytes())
	return &c
}
