package host

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"

	"go.escoza.com/mangosim/trace"
)

// WASI errno values (preview 1 numbering, which Go's syscall uses on wasip1).
const (
	errnoSUCCESS     = 0
	errnoAGAIN       = 6
	errnoBADF        = 8
	errnoCONNREFUSED = 14
	errnoCONNRESET   = 15
	errnoINVAL       = 28
	errnoNOSYS       = 52
	errnoNOTCONN     = 53
	errnoNOTSOCK     = 57
	errnoPIPE        = 64
	errnoTIMEDOUT    = 73 // D11: a silent peer (nettime.go)
	errnoADDRINUSE   = 3

	fdflagNONBLOCK = 4

	filetypeCHAR   = 2
	filetypeSOCKET = 6
)

// epoch for the realtime clock: 2026-01-01T00:00:00Z, the default start of
// every run (Config.Epoch moves it). Only initClockPhase and DefaultEpoch
// (clockphase.go) read it; TestEpochOnlyInRealBase checks that.
const epoch = int64(1767225600) * 1e9

// monotonic clock offset
const monoBase = int64(1e9)

type fn = func(ctx context.Context, m api.Module, st []uint64)

// installHost builds a wasi_snapshot_preview1 module that starts from
// wazero's implementation (args, environ, proc_exit, path_* stubs that fail
// because no filesystem is mounted) and overrides every function that could
// leak host nondeterminism or that touches sockets/stdio. It also adds the
// ImportModule module that the guest shim and the overlay import.
func (s *Sim) installHost() error {
	b := s.rt.NewHostModuleBuilder(wasi_snapshot_preview1.ModuleName)
	wasi_snapshot_preview1.NewFunctionExporter().ExportFunctions(b)
	i32, i64 := api.ValueTypeI32, api.ValueTypeI64
	def := func(name string, params []api.ValueType, f fn) {
		b.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf(name, f)), params, []api.ValueType{i32}).Export(name)
	}
	def("clock_time_get", []api.ValueType{i32, i64, i32}, s.clockTimeGet)
	def("clock_res_get", []api.ValueType{i32, i32}, func(ctx context.Context, m api.Module, st []uint64) {
		m.Memory().WriteUint64Le(uint32(st[1]), 1000)
		st[0] = 0
	})
	def("random_get", []api.ValueType{i32, i32}, s.randomGet)
	def("poll_oneoff", []api.ValueType{i32, i32, i32, i32}, s.pollOneoff)
	def("sched_yield", nil, func(ctx context.Context, m api.Module, st []uint64) { st[0] = 0 })
	def("fd_write", []api.ValueType{i32, i32, i32, i32}, s.fdWrite)
	def("fd_read", []api.ValueType{i32, i32, i32, i32}, s.fdRead)
	def("fd_close", []api.ValueType{i32}, s.fdClose)
	def("fd_fdstat_get", []api.ValueType{i32, i32}, s.fdFdstatGet)
	def("fd_fdstat_set_flags", []api.ValueType{i32, i32}, s.fdFdstatSetFlags)
	def("fd_filestat_get", []api.ValueType{i32, i32}, s.fdFilestatGet)
	s.installFS(def)
	def("sock_accept", []api.ValueType{i32, i32, i32}, s.sockAccept)
	def("sock_shutdown", []api.ValueType{i32, i32}, s.sockShutdown)
	def("sock_recv", []api.ValueType{i32, i32, i32, i32, i32, i32}, s.sockRecv)
	def("sock_send", []api.ValueType{i32, i32, i32, i32, i32}, s.sockSend)
	if _, err := b.Instantiate(s.ctx); err != nil {
		return err
	}
	g := s.rt.NewHostModuleBuilder(ImportModule)
	g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf("sock_listen", s.sockListen)), []api.ValueType{i32, i32}, []api.ValueType{i32}).Export("sock_listen")
	g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf("sock_dial", s.sockDial)), []api.ValueType{i32, i32, i32}, []api.ValueType{i32}).Export("sock_dial")
	g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf("sock_name", s.sockName)), []api.ValueType{i32, i32}, []api.ValueType{i32}).Export("sock_name")
	g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf("udp_bind", s.udpBind)), []api.ValueType{i32, i32, i32}, []api.ValueType{i32}).Export("udp_bind")
	g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf("node_addrs", s.nodeAddrs)), []api.ValueType{i32, i32, i32}, []api.ValueType{i32}).Export("node_addrs")
	// The net set's fake UDP miss report (udpnomatch.go): one call per
	// datagram that found no socket. A guest with no miss never calls it
	// (H1); it draws nothing, and only its own trace line is new.
	g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf("udp_nomatch", s.udpNomatch)), []api.ValueType{i32, i32, i32}, nil).Export("udp_nomatch")
	// The crash scope (crashscope.go): the crash/recover test helper's three calls.
	g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf("crash_arm", s.crashArm)), []api.ValueType{i32, i32}, []api.ValueType{i32}).Export("crash_arm")
	g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf("crash_mark", s.crashMark)), nil, []api.ValueType{api.ValueTypeI64}).Export("crash_mark")
	g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf("crash_end", s.crashEnd)), nil, []api.ValueType{api.ValueTypeI64}).Export("crash_end")
	g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf("crash_faulted", s.crashFaulted)), nil, []api.ValueType{i32}).Export("crash_faulted")
	// The setup hold (arm.go): crashtest.Setup's two calls. A guest that
	// never calls them draws nothing and traces nothing (H1).
	g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf("setup_hold", s.setupHold)), nil, []api.ValueType{i32}).Export("setup_hold")
	g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf("setup_release", s.setupRelease)), []api.ValueType{i32, i32}, nil).Export("setup_release")
	// The TempDir cleanup hold (arm.go): the stdoverlay cleanup set's two
	// calls, the testing package's removal of a t.TempDir, and the set's
	// marker (a no-op: the hold imports are declared raw by the host's own
	// testdata guest too, so they cannot identify the set). Like the setup
	// hold's, they draw nothing and trace nothing where no window moves; a
	// guest built without the set never calls them (H1).
	g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf("cleanup_hold", s.cleanupHold)), nil, []api.ValueType{i32}).Export("cleanup_hold")
	g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf("cleanup_release", s.cleanupRelease)), []api.ValueType{i32}, nil).Export("cleanup_release")
	g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf("cleanup_set", s.cleanupSet)), nil, []api.ValueType{i32}).Export("cleanup_set")
	s.installMmap(g)
	s.installFastpath(g)
	s.installProc(g)
	s.installSched(g)
	s.installYield(g)
	// The leak set's two imports (stdoverlay/leak.go), stubs: the settle is 0
	// (the guest's os.Exit hook then returns at once) and the report is
	// dropped. Neither draws, traces, reads memory or advances time.
	g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf("leak_settle", s.leakSettle)), []api.ValueType{i32}, []api.ValueType{i64}).Export("leak_settle")
	g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf("leak_report", s.leakReport)), []api.ValueType{i32, i32, i32, i32}, nil).Export("leak_report")
	_, err := g.Instantiate(s.ctx)
	return err
}

// leakTestHook intercepts mangosim.leak_settle and mangosim.leak_report for
// in-package host tests (Harness.leakHook).
type leakTestHook struct {
	settle func(code int32) int64                                            // returns virtual ns to settle; 0 skips report
	report func(readers []leakReaderRecord, readersPtr uint32, stack []byte) // receives parsed records, guest ptr, and stack dump
}

// leakReaderRecord is one 16-byte mangosimLeakReader record from guest memory.
type leakReaderRecord struct {
	goid     uint64 // goid of the parked reader goroutine
	fd       int32  // guest file descriptor
	reserved int32  // reserved word; must be 0
}

// leak_settle(code) i64: the stub of the stdoverlay leak set's settle
// (stdoverlay/leak.go). It answers 0, so the guest's os.Exit hook returns
// without sleeping or reporting and the process exits as if it had no set.
// An in-package test may set Config.leakHook to drive and capture the hook.
func (s *Sim) leakSettle(_ context.Context, _ api.Module, st []uint64) {
	if s.cfg.leakHook != nil && s.cfg.leakHook.settle != nil {
		st[0] = uint64(s.cfg.leakHook.settle(int32(st[0])))
		return
	}
	st[0] = 0
}

// leak_report(readers, nreaders, stack, stackLen): the stub of the leak
// set's report. It reads nothing of the guest's memory unless Config.leakHook
// is set for an in-package test.
func (s *Sim) leakReport(_ context.Context, m api.Module, st []uint64) {
	if s.cfg.leakHook == nil || s.cfg.leakHook.report == nil {
		return
	}
	readersPtr, nreaders := uint32(st[0]), int32(st[1])
	stackPtr, stackLen := uint32(st[2]), int32(st[3])
	if nreaders < 0 || stackLen < 0 || uint64(nreaders)*16 > math.MaxUint32 {
		panic(fmt.Sprintf("%s.leak_report: invalid counts nreaders=%d stackLen=%d", ImportModule, nreaders, stackLen))
	}
	var readers []leakReaderRecord
	if nreaders > 0 {
		raw := guestBytes(m, readersPtr, uint32(nreaders)*16, "leak_report")
		readers = make([]leakReaderRecord, nreaders)
		for i := range readers {
			off := i * 16
			readers[i] = leakReaderRecord{
				goid:     binary.LittleEndian.Uint64(raw[off:]),
				fd:       int32(binary.LittleEndian.Uint32(raw[off+8:])),
				reserved: int32(binary.LittleEndian.Uint32(raw[off+12:])),
			}
		}
	}
	var stack []byte
	if stackLen > 0 {
		stack = slices.Clone(guestBytes(m, stackPtr, uint32(stackLen), "leak_report"))
	}
	s.cfg.leakHook.report(readers, readersPtr, stack)
}

func (s *Sim) node(m api.Module) *node { return s.byName[m.Name()] }

func (s *Sim) clockTimeGet(ctx context.Context, m api.Module, st []uint64) {
	id := uint32(st[0])
	t := s.now
	if n := s.node(m); n != nil {
		if s.clk.clockRng != nil {
			s.clk.compSkew[n.id] += 1 + s.clk.clockRng.Int64N(2*int64(s.cfg.ClockCharge))
		}
		if s.cfg.ClockStep > 0 { // a fixed advance per read, both clock ids (runspec.go ClockStep)
			s.clk.compSkew[n.id] += int64(s.cfg.ClockStep)
		}
		if id == 0 {
			t += s.clk.realOff[n.id]
		} else {
			t += s.clk.monoOff[n.id]
		}
		if id == 1 && !n.realRead {
			n.monoReads++ // the spin-stall streak (node.monoReads)
			n.peakMonoReads = max(n.peakMonoReads, n.monoReads)
		}
		n.realRead = id == 0
		t += s.clk.compSkew[n.id]
	}
	if s.cfg.WallClockLeak {
		t += int64(time.Since(s.wall0))
	}
	if id == 0 { // realtime
		t += s.realBase()
	} else {
		t += monoBase // Go's runtime refuses a zero nanotime
	}
	m.Memory().WriteUint64Le(uint32(st[2]), uint64(t))
	st[0] = 0
}

func (s *Sim) randomGet(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	buf, _ := m.Memory().Read(uint32(st[0]), uint32(st[1]))
	for i := 0; i < len(buf); i += 8 {
		var w [8]byte
		binary.LittleEndian.PutUint64(w[:], n.rng.Uint64())
		copy(buf[i:], w[:])
	}
	st[0] = 0
}

// poll_oneoff is the only point where a guest yields to the scheduler.
func (s *Sim) pollOneoff(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	in, out, nsubs, neventsPtr := uint32(st[0]), uint32(st[1]), uint32(st[2]), uint32(st[3])
	mem := m.Memory()
	if n.replay {
		// A restored instance re-executes the poll_oneoff wrapper it was
		// blocked in when the snapshot was taken. The scheduler has just
		// resumed it, so this is the original call returning: reuse the
		// subscriptions parsed then (deadlines are absolute).
		n.replay = false
		n.state = stRunning
		s.pollEvents(n, mem, n.subs, out, neventsPtr)
		st[0] = 0
		return
	}
	subs := make([]sub, nsubs)
	for i := uint32(0); i < nsubs; i++ {
		b, _ := mem.Read(in+i*48, 48)
		sb := sub{userdata: binary.LittleEndian.Uint64(b[0:]), tag: b[8]}
		switch sb.tag {
		case 0:
			timeout := int64(binary.LittleEndian.Uint64(b[24:]))
			flags := binary.LittleEndian.Uint16(b[40:])
			if flags&1 != 0 { // abstime
				sb.deadline = s.abstimeDeadline(n.id, binary.LittleEndian.Uint32(b[16:]), timeout)
			} else {
				sb.deadline = s.now + timeout
			}
		case 1, 2:
			sb.fd = int32(binary.LittleEndian.Uint32(b[16:]))
		}
		subs[i] = sb
	}
	n.subs = subs
	blocks := !s.ready(n)
	if s.wk != nil {
		s.wakePoll(n, subs, blocks)
	}
	if blocks {
		n.state = stBlocked
		n.booted = true
		n.spin, n.monoReads, n.growMonoSeen = 0, 0, false
		n.yield <- struct{}{}
		if killed := <-n.resume; killed {
			n.flushOut()
			s.acct(CatTeardown)
			panic(sys.NewExitError(137))
		}
		s.acct(CatNet)
		n.state = stRunning
		if s.wk != nil {
			s.wakeResume(n, subs)
		}
	}
	s.pollEvents(n, mem, subs, out, neventsPtr)
	st[0] = 0
}

func (s *Sim) pollEvents(n *node, mem api.Memory, subs []sub, out, neventsPtr uint32) {
	n.subs = nil
	cnt := uint32(0)
	for _, sb := range subs {
		if !s.subReady(n, sb) {
			continue
		}
		ev := make([]byte, 32)
		binary.LittleEndian.PutUint64(ev[0:], sb.userdata)
		ev[10] = sb.tag
		if sb.tag != 0 {
			e := n.fds[sb.fd]
			switch {
			case e == nil:
				binary.LittleEndian.PutUint16(ev[8:], errnoBADF)
			case e.u != nil:
				if len(e.u.q) > 0 {
					binary.LittleEndian.PutUint64(ev[16:], uint64(len(e.u.q[0])))
				}
			case e.ep != nil && (e.ep.reset && !e.ep.rstPipe || e.ep.timedOut):
				binary.LittleEndian.PutUint16(ev[24:], 1) // hangup
			case e.ep != nil:
				binary.LittleEndian.PutUint64(ev[16:], uint64(len(e.ep.rbuf)))
				if e.ep.eof {
					binary.LittleEndian.PutUint16(ev[24:], 1)
				}
			}
		}
		mem.Write(out+cnt*32, ev)
		cnt++
	}
	mem.WriteUint32Le(neventsPtr, cnt)
}

func iovecs(m api.Module, iovs, n uint32) [][]byte {
	var out [][]byte
	for i := uint32(0); i < n; i++ {
		p, _ := m.Memory().ReadUint32Le(iovs + i*8)
		l, _ := m.Memory().ReadUint32Le(iovs + i*8 + 4)
		b, _ := m.Memory().Read(p, l)
		out = append(out, b)
	}
	return out
}

func (s *Sim) write(n *node, fd int32, bufs [][]byte) (uint32, uint32) {
	total := uint32(0)
	if (fd == 1 || fd == 2) && n.fds[fd] == nil {
		for _, b := range bufs {
			n.writeOut(fd, b)
			total += uint32(len(b))
		}
		return total, 0
	}
	e := n.fds[fd]
	if e != nil && e.f != nil {
		return s.fileWrite(n, e.f, bufs, e.f.pos, true)
	}
	if e != nil && e.p != nil {
		if e.p.traced { // a reopen of the main process's fd 1 or 2 (devfdReopen)
			for _, b := range bufs {
				n.writeOut(fd, b)
				total += uint32(len(b))
			}
			return total, 0
		}
		return e.p.writeTo(bufs)
	}
	if e != nil && e.u != nil {
		return s.udpWrite(n, e.u, bufs)
	}
	if e == nil || e.ep == nil {
		return 0, errnoBADF
	}
	if e.ep.reset {
		if e.ep.rstPipe {
			return 0, errnoPIPE
		}
		return 0, errnoCONNRESET
	}
	if e.ep.timedOut {
		return 0, errnoTIMEDOUT
	}
	if e.ep.wrShut || e.ep.closed {
		return 0, errnoPIPE
	}
	var all []byte
	for _, b := range bufs {
		all = append(all, b...)
	}
	if len(all) > 0 {
		s.send(e.ep, all)
	}
	return uint32(len(all)), 0
}

func (s *Sim) read(n *node, fd int32, bufs [][]byte) (uint32, uint32) {
	if fd == 0 && n.fds[0] == nil {
		return 0, 0
	}
	e := n.fds[fd]
	if e != nil && e.f != nil {
		return s.fileRead(n, e.f, bufs, e.f.pos, true)
	}
	if e != nil && e.p != nil {
		return e.p.read(bufs)
	}
	if e != nil && e.u != nil {
		return s.udpRead(e.u, bufs)
	}
	if e == nil || e.ep == nil {
		return 0, errnoBADF
	}
	ep := e.ep
	if ep.reset && !ep.rstPipe {
		return 0, errnoCONNRESET
	}
	if len(ep.rbuf) == 0 {
		if ep.eof {
			return 0, 0
		}
		if ep.timedOut {
			return 0, errnoTIMEDOUT // buffered data is read first, as Linux does
		}
		return 0, errnoAGAIN
	}
	total := uint32(0)
	for _, b := range bufs {
		c := copy(b, ep.rbuf)
		ep.rbuf = ep.rbuf[c:]
		total += uint32(c)
		if len(ep.rbuf) == 0 {
			break
		}
	}
	return total, 0
}

func (s *Sim) fdWrite(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	nw, e := s.write(n, int32(st[0]), iovecs(m, uint32(st[1]), uint32(st[2])))
	m.Memory().WriteUint32Le(uint32(st[3]), nw)
	st[0] = uint64(e)
}

func (s *Sim) fdRead(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	nr, e := s.read(n, int32(st[0]), iovecs(m, uint32(st[1]), uint32(st[2])))
	m.Memory().WriteUint32Le(uint32(st[3]), nr)
	st[0] = uint64(e)
}

func (s *Sim) sockRecv(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	nr, e := s.read(n, int32(st[0]), iovecs(m, uint32(st[1]), uint32(st[2])))
	m.Memory().WriteUint32Le(uint32(st[4]), nr)
	m.Memory().WriteUint16Le(uint32(st[5]), 0)
	st[0] = uint64(e)
}

func (s *Sim) sockSend(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	nw, e := s.write(n, int32(st[0]), iovecs(m, uint32(st[1]), uint32(st[2])))
	m.Memory().WriteUint32Le(uint32(st[4]), nw)
	st[0] = uint64(e)
}

func (s *Sim) fdClose(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	fd := int32(st[0])
	e := n.fds[fd]
	if e == nil {
		st[0] = errnoBADF
		return
	}
	delete(n.fds, fd)
	delete(n.flags, fd)
	if e.f != nil {
		// files: nothing to flush; the page cache is the disk's
		n.closeFile(e.f)
	} else if e.l != nil {
		s.tracef(n.name, trace.FmtCloseListener, e.l.key)
		s.closeListener(e.l)
	} else if e.u != nil {
		s.tracef(n.name, trace.FmtCloseUDP, e.u.key)
		s.closeUDP(e.u)
	} else if e.p != nil {
		e.p.close()
	} else if e.d {
		// the synthetic fd directory names nothing: closing frees the number
	} else if s.cfg.Net.Close == CloseLinux {
		s.closeLinux(e.ep) // RST when unread data is buffered (D10)
	} else {
		s.closeFIN(e.ep)
	}
	st[0] = 0
}

func (s *Sim) fdFdstatGet(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	fd := int32(st[0])
	b := make([]byte, 24)
	ft, isPipe := n.pipeFiletype(fd)
	switch {
	case isPipe:
		b[0] = ft
	case fd >= 0 && fd <= 2:
		b[0] = filetypeCHAR
	case n.file(fd) != nil:
		b[0] = filetypeREG
		if n.file(fd).in.Dir {
			b[0] = filetypeDIR
		}
	case n.fds[fd] != nil && n.fds[fd].d:
		b[0] = filetypeDIR // the synthetic fd directory (fs.go)
	case n.fds[fd] != nil:
		b[0] = filetypeSOCKET
	default:
		st[0] = errnoBADF
		return
	}
	binary.LittleEndian.PutUint16(b[2:], n.flags[fd])
	rights := ^uint64(0)
	if f := n.file(fd); f != nil && !isPipe { // the access mode of the open (fileFD.noRead)
		if f.noRead {
			rights &^= rightFdRead
		}
		if f.noWrite {
			rights &^= rightFdWrite
		}
	}
	binary.LittleEndian.PutUint64(b[8:], rights)
	binary.LittleEndian.PutUint64(b[16:], ^uint64(0))
	m.Memory().Write(uint32(st[1]), b)
	st[0] = 0
}

func (s *Sim) fdFdstatSetFlags(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	fd := int32(st[0])
	if fd > 2 && n.fds[fd] == nil {
		st[0] = errnoBADF
		return
	}
	n.flags[fd] = uint16(st[1])
	st[0] = 0
}

func (s *Sim) fdFilestatGet(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	e, ok := s.statByFD(m, uint32(st[1]), n, int32(st[0]), "fstat")
	st[0] = e
	if !ok {
		st[0] = errnoBADF
	}
}

func (s *Sim) sockAccept(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	e := n.fds[int32(st[0])]
	if e == nil || e.l == nil {
		st[0] = errnoNOTSOCK
		return
	}
	if len(e.l.queue) == 0 {
		st[0] = errnoAGAIN
		return
	}
	ep := e.l.queue[0]
	e.l.queue = e.l.queue[1:]
	ep.accepted = true
	fd := n.alloc(&fdEntry{ep: ep})
	s.tracef(n.name, trace.FmtAcceptConn, ep.conn, fd)
	if !ep.peer.prober {
		s.armAccept(e.l)
	}
	m.Memory().WriteUint32Le(uint32(st[2]), uint32(fd))
	st[0] = 0
}

func (s *Sim) sockShutdown(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	e := n.fds[int32(st[0])]
	if e == nil || e.ep == nil {
		st[0] = errnoNOTSOCK
		return
	}
	if st[1]&2 != 0 {
		s.sendFIN(e.ep)
	}
	st[0] = 0
}

func (s *Sim) sockListen(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	port := int(int32(st[0]))
	if port == 0 { // an ephemeral port (loopback.go)
		p, ok := s.ephemeral(n)
		if !ok {
			st[0] = errnoADDRINUSE
			return
		}
		port = p
	}
	key := keyFor(n.id, port)
	if l := s.lis[key]; l != nil && !l.dead {
		st[0] = errnoADDRINUSE
		return
	}
	l := &listener{key: key, port: port, owner: n}
	s.lis[key] = l
	fd := n.alloc(&fdEntry{l: l})
	s.tracef(n.name, trace.FmtListen, key, fd)
	m.Memory().WriteUint32Le(uint32(st[1]), uint32(fd))
	st[0] = 0
}

func (s *Sim) sockDial(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	b, _ := m.Memory().Read(uint32(st[0]), uint32(st[1]))
	addr := s.hostPortAddr(n.id, string(b))
	if !s.dialTarget(addr) {
		st[0] = uint64(s.unreachable(n, addr)) // or ends the guest (StrictUnsupported)
		return
	}
	fd, e := s.dial(n, addr)
	if e != 0 {
		st[0] = uint64(e)
		return
	}
	m.Memory().WriteUint32Le(uint32(st[2]), uint32(fd))
	st[0] = 0
}

func keyFor(id, port int) string { return "n" + itoa(id) + ":" + itoa(port) }

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	var b [20]byte
	p := len(b)
	for i > 0 {
		p--
		b[p] = byte('0' + i%10)
		i /= 10
	}
	if neg {
		p--
		b[p] = '-'
	}
	return string(b[p:])
}
