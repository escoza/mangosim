package host

import (
	"bytes"
	"fmt"
	"sort"

	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/sys"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/trace"
)

// ---- node lifecycle ----

func (s *Sim) spawn(id, inc int) {
	n := &node{
		sim: s, id: id, inc: inc, name: fmt.Sprintf("n%d.%d", id, inc),
		state: stStart, fds: map[int32]*fdEntry{}, flags: map[int32]uint16{}, nextFD: 3,
		resume: make(chan bool), yield: make(chan struct{}),
		rng: s.newRand(s.cfg.Seed, nodeStream(id, inc)),
		fs:  s.disks[id],
	}
	n.fds[preopenFD] = &fdEntry{f: &fileFD{in: n.fs.Root()}}
	n.nextFD = preopenFD + 1
	s.nodes[id] = n
	s.byName[n.name] = n
	s.tracef(n.name, trace.FmtSpawn)
	go n.main()
}

func (n *node) main() {
	s := n.sim
	if s.wch.wd != nil {
		defer n.bindThread()() // the watchdog reads this goroutine's thread clock
	}
	if killed := <-n.resume; killed {
		n.state = stDead
		n.yield <- struct{}{}
		return
	}
	n.state = stRunning
	mc := s.moduleConfig(n)
	cm, info := s.mod, s.info
	if n.proc != nil {
		cm, info = n.proc.cm, n.proc.info
	}
	var mod api.Module
	var err error
	if info != nil {
		mod, err = s.instantiate(n, cm, mc.WithStartFunctions())
		if err == nil {
			n.mod = mod
			buf, _ := mod.Memory().Read(0, mod.Memory().Size())
			copy(buf, info.initImage)
			s.guestIn(n)
			_, err = mod.ExportedFunction("_start").Call(s.ctx)
		}
	} else {
		s.guestIn(n)
		mod, err = s.instantiate(n, cm, mc)
	}
	code := uint32(0)
	if err != nil {
		if ee, ok := err.(*sys.ExitError); ok {
			code = ee.ExitCode()
		} else {
			code = 255
			s.tracef(n.name, trace.FmtGuestError, guestStr(err.Error()))
		}
	}
	n.exited(mod, code)
}

// exited is the end of guest n's host goroutine once its module returned
// with exit code (main, and mainRestore for a forked guest): mod (nil if it
// never instantiated) is closed, n's fds are released unless the host
// killed it, its children die and the scheduler gets control back.
func (n *node) exited(mod api.Module, code uint32) {
	s := n.sim
	s.acct(CatTeardown)
	if mod != nil {
		if growRefused(mod) { // a grow past the bound that the allocator never saw (memgrow.go)
			n.memCapHit = true
			// The streak is still the one at the refusal when the runtime did
			// not park after it; a later park has already reset it (false
			// negative, never a false positive). As in capMem.Reallocate, only
			// a fresh streak (a read since the last successful grow) counts.
			n.recordCapMonoReads()
		}
		n.pullAll()
		mod.Close(s.ctx)
	}
	n.flushOut()
	s.tracef(n.name, trace.FmtExit, code)
	if !n.hostKill {
		// A host kill closed its scope already (kill, procTerminate), or
		// is the end of the run, where nothing arms again.
		s.crashCloseOwner(n, "exit")
	}
	if n.memCapHit {
		s.mem.memCapHit = append(s.mem.memCapHit, n.name)
	}
	s.mem.memPeak = max(s.mem.memPeak, n.memPeak)
	if !n.hostKill { // a host kill already released everything
		// A guest that exits by itself (a raft panic on an injected EIO,
		// or its own exit(137)) frees its ports and resets its peers,
		// like a dead process.
		s.releaseFDs(n)
	}
	s.procExited(n, code)
	if s.wk != nil {
		s.wakeSegEnd(n)
	}
	s.superviseExit(n, code)
	// The dead node stays in s.byName for the rest of the run, so it must
	// not keep the closed module's linear memory reachable (B3,
	// TestExitedIncarnationReleased). No reader needs either field of a
	// dead node: finish and snapshot skip stDead, and memory() is nil-safe.
	n.mod, n.mmem = nil, nil
	n.state = stDead
	n.yield <- struct{}{}
}

// terminate stops a blocked/not-started node. Its host goroutine unwinds via
// a sys.ExitError panic from inside poll_oneoff.
func (s *Sim) terminate(n *node) {
	if n.state == stDead {
		return
	}
	prev := s.acct(CatTeardown)
	n.hostKill = true
	n.resume <- true
	<-n.yield
	s.acct(prev)
}

// kill applies a kill or power-loss fault to node id. A node mid-restart
// counts as dead only while state == stDead: from the kill (or its own
// exit) until its evRestart spawns the next incarnation, so a fault in that
// window takes the dead path below; a fault after the spawn meets the new
// incarnation, alive. A plain kill of a dead node is a no-op (there is no
// process), but a power loss is a machine fault: the machine's page cache
// is lost whether or not the process runs, so the disk crashes anyway, and
// the kernel's retransmit queue dies with it on either path: the node's
// pending dropped-segment retransmits are cancelled (dropPendingRetransmits).
func (s *Sim) kill(id int, powerLoss bool) {
	n := s.nodes[id]
	if powerLoss {
		s.crashClose(id, "power loss")
	} else {
		s.crashClose(id, "kill")
	}
	if n.state == stDead {
		if !powerLoss {
			return // no process to kill
		}
		// No killKids, releaseFDs or terminate: there is no process. The
		// same disk crash the live path runs, in the same trace order.
		s.tracef(n.name, trace.FmtKillPowerLossDown)
		s.dropPendingRetransmits(id)
		s.crashDisk(id)
		return
	}
	if powerLoss {
		defer func() { s.crashDisk(id) }()
		s.tracef(n.name, trace.FmtKillPowerLoss)
		s.dropPendingRetransmits(id)
	} else if tag, ok := n.inHostWait(); ok && tag == subDisk {
		// SIGKILL does not interrupt an fsync on Linux: the process stays
		// in D until the fsync completes, then dies (dieKilled, from
		// syncInode). Until then it is alive to its peers. The other disk
		// calls' waits (ReadLat/WriteLat/OpLat) defer too, spelled "disk
		// op": their immediate-kill case is ungrounded (docs/grounding.md
		// L1), so every disk-call wait defers.
		if n.fsyncWait {
			s.tracef(n.name, trace.FmtKillDeferredFsync)
		} else {
			s.tracef(n.name, trace.FmtKillDeferredDiskOp)
		}
		n.killPending = true
		return
	} else {
		s.tracef(n.name, trace.FmtKill)
	}
	s.powerLoss = powerLoss
	s.killKids(n) // its child processes first (proc.go)
	n.pullAll()   // a kill keeps mapped stores: they are in the page cache
	s.releaseFDs(n)
	s.powerLoss = false
	s.terminate(n)
	n.state = stDead
}

// crashDisk is the disk crash of a power loss on node id, the same on both
// of kill's paths (a live process, after its teardown; a process that is
// already down): the crash, its cross-file line and the "disk crash:" line in
// that order. It ends with the disk tap's power-loss capture, after that
// trace line, so the tap sees the disk as recovery will (every file's bytes
// are its durable bytes) and adds no row of its own. One helper, so a tap
// cannot be taken on one path only.
func (s *Sim) crashDisk(id int) {
	s.crashReport(id, s.disks[id], func() { s.closeRemountedWindows(id) })
}

// crashReport crashes d, node id's disk or a crash scope's image of it
// (crashEnd), runs after (nil = nothing) and traces the cross-file line and
// the "disk crash:" line, then takes the disk tap's power-loss capture of d.
// One function for both, so a line or the tap cannot be missing on one path.
func (s *Sim) crashReport(id int, d *disk.FS, after func()) {
	rep := d.Crash()
	if after != nil {
		after()
	}
	n := s.nodes[id]
	s.traceCrossFile(n.name, rep.CrossFile)
	s.tracef(n.name, trace.FmtDiskCrash, rep)
	if t := s.cfg.DiskTap; t != nil {
		t.PowerLoss(id, n.name, s.now, d)
	}
}

// dieKilled applies a kill deferred past a disk latency wait
// (node.killPending): the same teardown as kill's live branch, in the same
// order. It runs on n's guest goroutine, inside the wait's caller
// (syncInode, callWait), while the scheduler is parked on
// <-n.yield (step), so it owns the sim's state as kill does. It ends with
// the panic hostWait's killed branch raises, which unwinds to main and
// exited; hostKill makes exited skip releaseFDs and superviseExit, as after
// terminate.
//
// Two of these steps have no observable effect today, and are kept so the
// teardown stays kill's (TestKillFsyncChildAndMapping pins the outcomes):
// exited repeats pullAll before closing the module, with nothing between
// that writes guest memory; and without hostKill exited's releaseFDs would
// meet the table this one emptied, and superviseExit skips exit 137.
// killKids is not redundant: exited's procExited would kill the children
// only after the "exit 137" line.
func (s *Sim) dieKilled(n *node) {
	if n.fsyncWait {
		s.tracef(n.name, trace.FmtKillAfterFsync)
	} else {
		s.tracef(n.name, trace.FmtKillAfterDiskOp)
	}
	s.killKids(n)
	n.pullAll()
	s.releaseFDs(n)
	n.hostKill = true
	if n.restartPending {
		s.push(s.now, &event{kind: evRestart, idx: n.id})
	}
	n.flushOut()
	panic(sys.NewExitError(137))
}

// releaseFDs closes a dying node's listeners and resets its connections:
// peers see RST after one network latency and the ports can be listened on
// again by a restarted incarnation. Under CloseLinux (not for a power loss)
// each connection closes as close(2) does instead (closeLinux).
func (s *Sim) releaseFDs(n *node) {
	linux := s.cfg.Net.Close == CloseLinux && !s.powerLoss
	fds := make([]int32, 0, len(n.fds))
	for fd := range n.fds {
		fds = append(fds, fd)
	}
	sort.Slice(fds, func(i, j int) bool { return fds[i] < fds[j] })
	if s.powerLoss && s.cfg.Net.PowerLoss == PowerLossSilent {
		s.silentRelease(n, fds)
		n.fds = map[int32]*fdEntry{}
		return
	}
	for _, fd := range fds {
		e := n.fds[fd]
		if e.l != nil {
			s.closeListener(e.l)
		} else if e.u != nil {
			s.closeUDP(e.u)
		} else if e.p != nil {
			e.p.close()
		} else if e.f != nil {
			// a child process's flocks are in its incarnation's table,
			// which outlives it (mmap.go)
			n.closeFile(e.f)
		} else if e.ep != nil {
			if linux {
				s.closeLinux(e.ep)
			} else {
				s.sendRST(e.ep)
			}
		}
	}
	// Endpoints not yet accepted (in listener queues) belong to the dying node too.
	n.fds = map[int32]*fdEntry{}
}

func (n *node) alloc(e *fdEntry) int32 {
	fd := n.nextFD
	n.nextFD++
	n.fds[fd] = e
	n.flags[fd] = fdflagNONBLOCK
	return fd
}

// ---- guest stdout ----

// eventMark is the marker sequence that mangosim.Event (wasip1) prepends to
// its event line (ASCII RS followed by "EV ") so writeOut ends any pending
// partial line and strips only that RS byte wherever the sequence appears in
// the stream, including split across writes (mangosim/event_wasip1.go).
const eventMark = "\x1eEV "

// outLine emits one complete line through every per-line consumer in order:
// trace, fault-window armCheck, DiskTap.OutLine and LEADER detection. line
// aliases n.outBuf until the caller moves past it.
func (n *node) outLine(fd int32, tail int, line []byte) {
	n.sim.tracef(n.name, trace.FmtGuestOut, line)
	n.sim.armCheck(n, fd, tail, line)
	// The tap gets the line here, after its trace row and before outBuf
	// moves past it (line aliases outBuf). flushOut's unterminated tail
	// is not passed on.
	if t := n.sim.cfg.DiskTap; t != nil {
		t.OutLine(n.id, n.name, n.sim.now, line, n.sim.disks[n.id])
	}
	if bytes.HasPrefix(line, []byte("LEADER ")) {
		n.sim.leader = n.id
	}
}

func (n *node) writeOut(fd int32, b []byte) {
	if len(b) == 0 {
		return
	}
	tail := len(n.outBuf) // the pending line's bytes from earlier writes
	n.outBuf = append(n.outBuf, b...)
	for len(n.outBuf) > 0 {
		nl := bytes.IndexByte(n.outBuf, '\n')
		search := n.outBuf
		if nl >= 0 {
			search = n.outBuf[:nl]
		}
		if m := bytes.Index(search, []byte(eventMark)); m >= 0 {
			if m > 0 {
				n.outLine(fd, tail, n.outBuf[:m])
			}
			n.outBuf = n.outBuf[m+1:]
			tail = -1
			continue
		}
		if nl < 0 {
			return
		}
		n.outLine(fd, tail, n.outBuf[:nl])
		n.outBuf = n.outBuf[nl+1:]
		tail = -1 // the next line began after a newline inside this write
	}
}

func (n *node) flushOut() {
	if len(n.outBuf) > 0 {
		n.sim.tracef(n.name, trace.FmtGuestOut, n.outBuf)
		n.outBuf = nil
	}
}
