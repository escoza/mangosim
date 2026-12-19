package host

// X5: os/exec as child guests of the same node.
//
// A child process is a node with the same id as its parent (same disk, same
// address and port space, same clock offsets) but its own fd table, random
// stream, module instance and trace name ("n0.0/p4"). Children live in
// Sim.procs.procs, never in Sim.nodes, so nothing that indexes Sim.nodes changes
// meaning; the scheduler considers them after the nodes, in spawn order.
//
// The guest half is the stdoverlay "exec" set: syscall.StartProcess, Wait4
// and Kill call mangosim.proc_spawn, proc_wait and proc_kill, and os.Pipe calls
// mangosim.pipe. A guest that never calls them sees no change: no new trace
// line, no new random draw.
//
// Not modelled: process groups, SIGSTOP/SIGCONT, signal delivery other than
// termination, fds beyond 0-2 (ExtraFiles), reparenting (a process that
// exits takes its live children with it: there is no init).

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"path"
	"strings"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/trace"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/sys"
)

// SelfExe is the argv[0] mangosim exec gives a test binary (Config.Argv0). A
// proc_spawn of exactly this path runs the parent's own module (the Go
// helper-process pattern, exec.Command(os.Args[0], ...)), without reading
// or compiling anything.
const SelfExe = "/mangosim/self.wasm"

const (
	pipeCap  = 65536 // bytes buffered in a pipe; a write beyond it is EAGAIN
	maxKids  = 64    // live children per process; proc_spawn beyond it is EAGAIN
	maxProcs = 96    // live processes per node incarnation, below its root, at any depth; beyond it EAGAIN
	firstPid = 4     // after wasip1's fixed Getpid() 3 and Getppid() 2
	// pids are never reused within a node incarnation; maxPid bounds the
	// spawns of one incarnation (EAGAIN beyond), because the pid is the low
	// 20 bits of the child's random stream id (childStream)
	maxPid = 1<<20 - 1
	maxReq = 1 << 20

	// subProc is the sub tag for a host-side wait on a child (proc_wait);
	// sub.fd holds the pid.
	subProc = 4

	errno2BIG   = 1
	errnoACCES  = 2
	errnoCHILD  = 12
	errnoNOEXEC = 45
	errnoNOTSUP = 58
	errnoSRCH   = 71

	filetypeUNKNOWN = 0
)

// pipe is a byte buffer between fds. Every access is inside a host call of
// the running guest, so its contents and EOF points are deterministic.
type pipe struct {
	buf              []byte // buffered bytes, at most pipeCap; nil when drained or the last reader closed
	readers, writers int    // open ends of each kind; readers 0 makes a write EPIPE, writers 0 makes a read EOF
}

// pipeEnd is one fd on a pipe, the null device or the node's traced stdio.
// p == nil is the null device (/dev/null, a child's null stdio slot): reads
// see EOF, writes are discarded, in any access mode.
type pipeEnd struct {
	p      *pipe // the shared pipe; nil is the null device
	write  bool  // true on the write end (writeTo); false on the read end (read)
	closed bool  // this end has been closed (close is idempotent)
	traced bool  // writes join the node's traced output and reads are EBADF (a reopen of a main process's fd 1 or 2, of such a reopen, or a child's stdio slot that is one: devfdReopen, spawn); false, a pipe end or the null device
}

// proc is a child process as its parent sees it.
type proc struct {
	pid       int                   // pid within the root incarnation (root.nextPid); never reused within it
	n         *node                 // the child guest
	parent    *node                 // node of the process that spawned this child (root walks parent to the incarnation)
	cm        wazero.CompiledModule // the child's compiled module (resolveExe)
	info      *wasmInfo             // fast image (nil: plain instantiate)
	argv, env []string              // child's argv (argv0 first) and env, "K=V" strings (moduleConfig)
	exit      *pipe                 // no data; its one writer goes away when the child is done (proc_waitfd)
	done      bool                  // exited or killed; status is valid
	status    uint32                // exit code | signal<<8 (signal 0: exited by itself)
	killed    bool                  // ended by proc_kill or a cascade, which released its fds
}

type childMod struct {
	cm   wazero.CompiledModule // the compiled module, cached per content sha (resolveExe)
	info *wasmInfo             // fast image of the stripped module (nil: plain instantiate)
}

func (s *Sim) installProc(g wazero.HostModuleBuilder) {
	i32 := api.ValueTypeI32
	def := func(name string, params []api.ValueType, f fn) {
		g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf(name, f)), params, []api.ValueType{i32}).Export(name)
	}
	def("pipe", []api.ValueType{i32}, s.mangosimPipe)
	def("proc_spawn", []api.ValueType{i32, i32, i32}, s.procSpawn)
	def("proc_wait", []api.ValueType{i32, i32, i32}, s.procWait)
	def("proc_waitfd", []api.ValueType{i32, i32}, s.procWaitFD)
	def("proc_kill", []api.ValueType{i32, i32}, s.procKill)
	// SysProcAttr's Linux fields (Setsid, Setpgid, Pgid, Foreground, Setctty,
	// Ctty, Noctty, Pdeathsig, Credential) at StartProcess: a child guest has
	// no session, process group, controlling terminal, parent-death signal or
	// other user, so the spawn is refused where the host sees it. The guest
	// passes one bit per field set (sysProcFields of the exec set's overlay);
	// the refusal names them, so the trace says which ask was refused.
	def("sysprocattr", []api.ValueType{i32}, s.sysprocattr)
}

// sysProcFields names the mask bits the exec set's overlay sends
// sysprocattr, in its bit order. A bit beyond this table (a guest newer than
// this host) is reported as unknown rather than dropped.
var sysProcFields = []string{"setsid", "setpgid", "pgid", "foreground", "setctty", "ctty", "noctty", "pdeathsig", "credential"}

// sysprocattr is the refusal of a spawn whose SysProcAttr sets any Linux
// field: the name is "sysprocattr" and then the fields the mask lists, in
// the mask's bit order. The zero mask keeps the plain name (a caller that
// asks for nothing); an unknown bit appends "unknown".
func (s *Sim) sysprocattr(ctx context.Context, m api.Module, st []uint64) {
	mask := uint32(st[0])
	name := "sysprocattr"
	for i := 0; mask != 0; i, mask = i+1, mask>>1 {
		if mask&1 == 0 {
			continue
		}
		f := "unknown"
		if i < len(sysProcFields) {
			f = sysProcFields[i]
		}
		name += " " + f
	}
	s.nosys("exec: ", name)(ctx, m, st)
}

// DefaultArgv0 is the argv[0] a guest gets when Config.Argv0 is empty
// (Config.argv0). The stdoverlay exec set's os/executable_wasm.go spells it as
// a literal: a guest whose argv[0] is either this or SelfExe is one mangosim
// runs, and its os.Executable answers SelfExe.
const DefaultArgv0 = "guest"

// argv0 is the guest's argv[0] (Config.Argv0, default DefaultArgv0).
func (cfg Config) argv0() string {
	if cfg.Argv0 != "" {
		return cfg.Argv0
	}
	return DefaultArgv0
}

// root is the node incarnation n belongs to.
func (n *node) root() *node {
	for n.proc != nil {
		n = n.proc.parent
	}
	return n
}

func (n *node) kid(pid int) *proc {
	for _, p := range n.kids {
		if p.pid == pid {
			return p
		}
	}
	return nil
}

// ---- pipes ----

// mangosim.pipe(fds *[2]i32) errno: a new pipe, read end first.
func (s *Sim) mangosimPipe(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	p := &pipe{readers: 1, writers: 1}
	r := n.alloc(&fdEntry{p: &pipeEnd{p: p}})
	w := n.alloc(&fdEntry{p: &pipeEnd{p: p, write: true}})
	m.Memory().WriteUint32Le(uint32(st[0]), uint32(r))
	m.Memory().WriteUint32Le(uint32(st[0])+4, uint32(w))
	s.tracef(n.name, trace.FmtPipe, r, w)
	st[0] = 0
}

func (e *pipeEnd) readable() bool {
	return e.p == nil || e.write || len(e.p.buf) > 0 || e.p.writers == 0
}

func (e *pipeEnd) writable() bool {
	return e.p == nil || !e.write || e.p.readers == 0 || len(e.p.buf) < pipeCap
}

func (e *pipeEnd) read(bufs [][]byte) (uint32, uint32) {
	if e.write || e.traced {
		return 0, errnoBADF
	}
	if e.p == nil {
		return 0, 0
	}
	p := e.p
	if len(p.buf) == 0 {
		if p.writers == 0 {
			return 0, 0
		}
		return 0, errnoAGAIN
	}
	total := uint32(0)
	for _, b := range bufs {
		c := copy(b, p.buf)
		p.buf = p.buf[c:]
		total += uint32(c)
		if len(p.buf) == 0 {
			p.buf = nil
			break
		}
	}
	return total, 0
}

func (e *pipeEnd) writeTo(bufs [][]byte) (uint32, uint32) {
	total := 0
	if e.p == nil {
		for _, b := range bufs {
			total += len(b)
		}
		return uint32(total), 0
	}
	if !e.write {
		return 0, errnoBADF
	}
	p := e.p
	if p.readers == 0 {
		return 0, errnoPIPE
	}
	room := pipeCap - len(p.buf)
	want := 0
	for _, b := range bufs {
		want += len(b)
	}
	if want > 0 && room == 0 {
		return 0, errnoAGAIN
	}
	for _, b := range bufs {
		c := min(len(b), room-total)
		p.buf = append(p.buf, b[:c]...)
		total += c
		if total == room {
			break
		}
	}
	return uint32(total), 0
}

func (e *pipeEnd) close() {
	if e.closed || e.p == nil {
		e.closed = true
		return
	}
	e.closed = true
	if e.write {
		e.p.writers--
	} else if e.p.readers--; e.p.readers == 0 {
		e.p.buf = nil
	}
}

// pipeFiletype is the WASI filetype of fd when it is a pipe or the null
// device: pipes are "unknown" (WASI has no FIFO type; Go then reports no
// ModeCharDevice, so nothing takes a pipe for a terminal), the null device
// is a character device.
func (n *node) pipeFiletype(fd int32) (uint8, bool) {
	e := n.fds[fd]
	if e == nil || e.p == nil {
		return 0, false
	}
	if e.p.p == nil {
		return filetypeCHAR, true
	}
	return filetypeUNKNOWN, true
}

// devNull opens the null device for a path_open of /dev/null that the disk
// does not have (os/exec opens it for every nil Stdin, Stdout, Stderr).
func (n *node) devNull() int32 { return n.alloc(&fdEntry{p: &pipeEnd{}}) }

// ---- spawn ----

type spawnReq struct {
	argv0     string   // program path: SelfExe runs the parent's own module, else resolveExe reads the disk (relative to dir)
	argv, env []string // the child's full argv (argv[0] included, used as is; empty falls back to [argv0]), and the env as "K=V" strings
	dir       string   // working directory; a relative argv0 resolves against it (resolveExe)
	stdio     [3]int32 // parent fd, or -1 for the null device
}

// decodeSpawn parses the proc_spawn request the exec overlay's
// StartProcess builds: str argv0, u32 n + n str argv, u32 n + n str env,
// str dir, 3 i32 stdio; str is a u32 length and the bytes; little-endian.
func decodeSpawn(b []byte) (spawnReq, bool) {
	var r spawnReq
	p := 0
	u32 := func() (uint32, bool) {
		if len(b)-p < 4 {
			return 0, false
		}
		v := binary.LittleEndian.Uint32(b[p:])
		p += 4
		return v, true
	}
	str := func() (string, bool) {
		l, ok := u32()
		if !ok || uint32(len(b)-p) < l {
			return "", false
		}
		v := string(b[p : p+int(l)])
		p += int(l)
		return v, true
	}
	list := func() ([]string, bool) {
		c, ok := u32()
		if !ok || c > uint32(len(b)-p)/4 {
			return nil, false
		}
		out := make([]string, 0, c)
		for i := uint32(0); i < c; i++ {
			v, ok := str()
			if !ok {
				return nil, false
			}
			out = append(out, v)
		}
		return out, true
	}
	var ok bool
	if r.argv0, ok = str(); !ok {
		return r, false
	}
	if r.argv, ok = list(); !ok {
		return r, false
	}
	if r.env, ok = list(); !ok {
		return r, false
	}
	if r.dir, ok = str(); !ok {
		return r, false
	}
	for i := range r.stdio {
		v, ok := u32()
		if !ok {
			return r, false
		}
		r.stdio[i] = int32(v)
	}
	return r, p == len(b)
}

// mangosim.proc_spawn(req, len, pid *i32) errno.
func (s *Sim) procSpawn(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	if uint32(st[1]) > maxReq {
		st[0] = errno2BIG
		return
	}
	b, ok := m.Memory().Read(uint32(st[0]), uint32(st[1]))
	if !ok {
		st[0] = errnoFAULT
		return
	}
	req, ok := decodeSpawn(b)
	if !ok {
		st[0] = errnoINVAL
		return
	}
	pid, e := s.spawnProc(n, req)
	if e != 0 {
		st[0] = uint64(e)
		return
	}
	m.Memory().WriteUint32Le(uint32(st[2]), uint32(pid))
	st[0] = 0
}

func (s *Sim) spawnProc(n *node, req spawnReq) (int, uint32) {
	root := n.root()
	live, all := 0, 0
	for _, k := range n.kids {
		if !k.done {
			live++
		}
	}
	for _, c := range s.procs.procs {
		if !c.proc.done && c.root() == root {
			all++
		}
	}
	if root.nextPid == 0 {
		root.nextPid = firstPid
	}
	if live >= maxKids || all >= maxProcs || root.nextPid > maxPid {
		s.tracef(n.name, trace.FmtExecEAGAIN, guestStr(req.argv0))
		return 0, errnoAGAIN
	}
	// stdio slots first: nothing is resolved, compiled or counted for a
	// request that fails
	var slots [3]*fdEntry
	for i, fd := range req.stdio {
		switch {
		case fd < 0:
			slots[i] = &fdEntry{p: &pipeEnd{}}
		case fd <= 2 && n.fds[fd] == nil:
			// inherit the parent's own stdio: stdin at EOF, output traced
			// under the child's name
		default:
			e := n.fds[fd]
			switch {
			case e == nil:
				return 0, errnoBADF
			case e.p != nil:
				// traced travels with the end: a child's stdout that is the
				// parent's reopen of /dev/fd/1 keeps writing the traced
				// output, under the child's name (a slot without it is the
				// null device, and the child's output vanishes)
				slots[i] = &fdEntry{p: &pipeEnd{p: e.p.p, write: e.p.write, traced: e.p.traced}}
			case e.f != nil && !e.f.in.Dir:
				// the parent's open file description itself, as on Linux:
				// one offset, and a flock taken through either fd is the
				// same lock (counted below, closeFile)
				slots[i] = &fdEntry{f: e.f}
			default:
				return 0, errnoNOTSUP // sockets as child stdio
			}
		}
	}
	cm, info, e := s.resolveExe(n, req)
	if e != 0 {
		return 0, e
	}
	for _, sl := range slots {
		if sl != nil && sl.p != nil && sl.p.p != nil {
			if sl.p.write {
				sl.p.p.writers++
			} else {
				sl.p.p.readers++
			}
		}
		if sl != nil && sl.f != nil {
			sl.f.shared++
		}
	}
	pid := root.nextPid
	root.nextPid++
	argv := req.argv
	if len(argv) == 0 {
		argv = []string{req.argv0}
	}
	c := &node{
		sim: s, id: n.id, inc: n.inc, name: fmt.Sprintf("%s/p%d", root.name, pid),
		state: stStart, fds: map[int32]*fdEntry{}, flags: map[int32]uint16{},
		resume: make(chan bool), yield: make(chan struct{}),
		rng: s.newRand(s.cfg.Seed, childStream(n.id, n.inc, pid)),
		fs:  s.disks[n.id],
	}
	for i, sl := range slots {
		if sl != nil {
			c.fds[int32(i)] = sl
		}
	}
	c.fds[preopenFD] = &fdEntry{f: &fileFD{in: c.fs.Root()}}
	c.nextFD = preopenFD + 1
	p := &proc{pid: pid, n: c, parent: n, cm: cm, info: info, argv: argv, env: req.env, exit: &pipe{writers: 1}}
	c.proc = p
	n.kids = append(n.kids, p)
	s.procs.procs = append(s.procs.procs, c)
	s.byName[c.name] = c
	s.tracef(c.name, trace.FmtSpawnBy, n.name, guestStr(strings.Join(argv, " ")))
	go c.main()
	return pid, 0
}

// resolveExe finds the module a spawn runs: the parent's own for SelfExe,
// else a wasm file on the node's disk, compiled once per content per run.
func (s *Sim) resolveExe(n *node, req spawnReq) (wazero.CompiledModule, *wasmInfo, uint32) {
	if req.argv0 == SelfExe {
		return s.mod, s.info, 0
	}
	p := req.argv0
	if !path.IsAbs(p) {
		p = path.Join("/", req.dir, p)
	}
	rel := strings.TrimPrefix(path.Clean(p), "/")
	if rel == "" {
		return nil, nil, errnoACCES
	}
	in, de := n.fs.Lookup(n.fs.Root(), rel)
	if de != disk.OK {
		s.tracef(n.name, trace.FmtExecNotFound, guestStr(req.argv0))
		return nil, nil, uint32(de)
	}
	if in.Dir {
		return nil, nil, errnoACCES
	}
	data := n.fs.Peek(in)
	if len(data) < 8 || !bytes.Equal(data[:4], []byte("\x00asm")) {
		return nil, nil, s.execUnsupported(n, req.argv0, "not a wasm module")
	}
	key := moduleSum(data) // the image's key, and a whole-module hash (ModuleHashes)
	if c, ok := s.procs.childMods[key]; ok {
		return c.cm, c.info, 0
	}
	wasm := append([]byte(nil), data...)
	// The compile and its lock wait are host work inside the step in flight:
	// the watchdog pauses its window around them, so neither waiting on
	// another run's compile nor compiling counts as the guest's (watchdog.go
	// hostSection; review 1216 B1).
	reenter := func() {}
	if s.wch.wd != nil {
		reenter = s.wch.wd.hostSection()
	}
	c, err := s.compileChild(wasm)
	reenter()
	if err != nil {
		return nil, nil, s.execUnsupported(n, req.argv0, "does not compile: "+err.Error())
	}
	if s.procs.childMods == nil {
		s.procs.childMods = map[[32]byte]childMod{}
	}
	s.procs.childMods[key] = c
	return c.cm, c.info, 0
}

// compileChild compiles a child's wasm under the compiler lock; in Fast
// mode the child gets the stripped fast module when it can be rewritten.
func (s *Sim) compileChild(wasm []byte) (c childMod, err error) {
	s.comp.mu.Lock()
	defer s.comp.mu.Unlock()
	s.comp.compiles++
	fw := loadModule(wasm)
	if s.info != nil { // Fast: the child gets the fast image when it can
		if c.info, err = s.comp.rewrite(fw); err != nil {
			c.info = nil
		}
	}
	c.cm, err = compileGuest(s.ctx, s.rt, fw, c.info)
	return c, err
}

// execUnsupported refuses to exec a file the host cannot run (a shell
// script, a native binary): ENOEXEC, or under Config.StrictUnsupported the
// end of the calling guest with Result.Unsupported "exec: <argv0>", which
// mangosim exec classifies unsupported(exec: <argv0>).
func (s *Sim) execUnsupported(n *node, argv0, why string) uint32 {
	if !s.cfg.StrictUnsupported {
		s.tracef(n.name, trace.FmtExecENOEXEC, guestStr(argv0), guestStr(why))
		return errnoNOEXEC
	}
	s.tracef(n.name, trace.FmtUnsupportedExecEnds, guestStr(argv0), guestStr(why))
	if s.unsup == nil {
		s.unsup = &Unsupported{Node: n.name, Call: "exec: " + guestStr(argv0)}
	}
	panic(sys.NewExitError(UnsupportedExit))
}

// ---- wait, kill, exit ----

// mangosim.proc_wait(pid, options, status *u32) errno: parks the caller until
// the child exits (options&1, WNOHANG: EAGAIN instead), then reaps it. The
// exec overlay's os waits through proc_waitfd first, so this park (which
// stops the whole guest) happens only for a direct syscall.Wait4.
func (s *Sim) procWait(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	pid, opts, out := int(int32(st[0])), uint32(st[1]), uint32(st[2])
	p := n.kid(pid)
	if p == nil {
		st[0] = errnoCHILD
		return
	}
	if !p.done {
		if opts&1 != 0 {
			st[0] = errnoAGAIN
			return
		}
		// A host-side park like diskWait: a snapshot refuses it.
		n.subs = []sub{{tag: subProc, fd: int32(pid)}}
		n.state = stBlocked
		n.yield <- struct{}{}
		if killed := <-n.resume; killed {
			n.flushOut()
			panic(sys.NewExitError(137))
		}
		n.state = stRunning
		n.subs = nil
		n.spin, n.monoReads, n.growMonoSeen = 0, 0, false
	}
	m.Memory().WriteUint32Le(out, p.status)
	s.reap(n, p)
	st[0] = 0
}

// mangosim.proc_waitfd(pid, fd *i32) errno: a new fd that reads EOF once
// child pid is done (and EAGAIN before), so the parent can wait for it
// through the poller while its other goroutines run (the exec overlay's
// os.Process.blockUntilWaitable). It does not reap.
func (s *Sim) procWaitFD(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	p := n.kid(int(int32(st[0])))
	if p == nil {
		st[0] = errnoCHILD
		return
	}
	p.exit.readers++
	fd := n.alloc(&fdEntry{p: &pipeEnd{p: p.exit}})
	m.Memory().WriteUint32Le(uint32(st[1]), uint32(fd))
	st[0] = 0
}

// reap forgets a waited-for child.
func (s *Sim) reap(n *node, p *proc) {
	for i, k := range n.kids {
		if k == p {
			n.kids = append(n.kids[:i:i], n.kids[i+1:]...)
			break
		}
	}
	for i, c := range s.procs.procs {
		if c == p.n {
			s.procs.procs = append(s.procs.procs[:i:i], s.procs.procs[i+1:]...)
			break
		}
	}
}

// mangosim.proc_kill(pid, sig) errno: sig 0 checks the child exists; any other
// terminates it with that signal.
func (s *Sim) procKill(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	pid, sig := int(int32(st[0])), int(int32(st[1]))
	p := n.kid(pid)
	switch {
	case p == nil:
		st[0] = errnoSRCH
		return
	case sig < 0 || sig > 64:
		st[0] = errnoINVAL
		return
	}
	if sig != 0 && !p.done {
		s.procTerminate(p, sig)
	}
	st[0] = 0
}

// procTerminate ends child p (and first its own children) on signal sig:
// fds released, status posted.
func (s *Sim) procTerminate(p *proc, sig int) {
	if p.done {
		return
	}
	c := p.n
	s.killKids(c)
	s.tracef(c.name, trace.FmtKillSignal, sig)
	s.crashCloseOwner(c, "kill")
	p.killed = true
	if c.state != stDead {
		started := c.state != stStart
		c.pullAll()
		s.releaseFDs(c)
		s.terminate(c)
		c.state = stDead
		if !started {
			s.tracef(c.name, trace.FmtExit, 128+sig)
		}
	}
	p.setDone(uint32(128+sig) | uint32(sig)<<8)
}

func (p *proc) setDone(status uint32) {
	p.done, p.status = true, status
	p.exit.writers = 0
}

// killKids terminates every live child of n (a kill of n, or n's exit).
func (s *Sim) killKids(n *node) {
	for _, k := range append([]*proc(nil), n.kids...) {
		s.procTerminate(k, 9)
	}
}

// procExited is called by main when guest n has exited: its children die
// with it, and a child posts its status for the parent's wait.
func (s *Sim) procExited(n *node, code uint32) {
	if len(n.kids) > 0 {
		s.killKids(n)
	}
	p := n.proc
	if p == nil || p.killed {
		return
	}
	p.setDone(code & 0xff)
}

// procRunnable appends the runnable children to runnable (the loop's
// candidates after the nodes). A child is frozen while its node is paused.
func (s *Sim) procRunnable(runnable []*node) []*node {
	for _, c := range s.procs.procs {
		if s.nodes[c.id].paused > s.now {
			continue
		}
		if c.state == stStart || (c.state == stBlocked && s.ready(c)) {
			runnable = append(runnable, c)
		}
	}
	return runnable
}

// procNext lowers next to the earliest time a child can next run: its own
// deadlines, or, while its node is paused, the end of the pause and none of
// its deadlines (it is frozen, so a deadline inside the pause would be a
// time at which nothing can run: review 134). At the end of the pause its
// past-due deadlines are ready, exactly as the node's own are. A child that
// is not live (dead, or of a killed incarnation) contributes nothing.
func (s *Sim) procNext(next int64) int64 {
	for _, c := range s.procs.procs {
		if c.state != stStart && c.state != stBlocked {
			continue
		}
		if pz := s.nodes[c.id].paused; pz > s.now {
			if next < 0 || pz < next {
				next = pz
			}
			continue
		}
		if c.state != stBlocked {
			continue
		}
		for _, sb := range c.subs {
			if sb.timed() && (next < 0 || sb.deadline < next) {
				next = sb.deadline
			}
		}
	}
	return next
}

// procSnapshotErr refuses a snapshot once the run has children or pipes:
// the clone does not copy them, and a parent in proc_wait is parked in the
// host, not in poll_oneoff (the fsync-wait rule).
func (s *Sim) procSnapshotErr() error {
	if len(s.procs.procs) > 0 {
		return fmt.Errorf("snapshot: %s has child processes", s.procs.procs[0].proc.parent.root().name)
	}
	for _, n := range s.nodes {
		for _, e := range n.fds {
			if e.p != nil {
				return fmt.Errorf("snapshot: %s has a pipe open", n.name)
			}
		}
	}
	return nil
}

// closeChildMods closes the modules compiled for children from disk.
func (s *Sim) closeChildMods() {
	for _, c := range s.procs.childMods {
		c.cm.Close(s.ctx)
	}
	s.procs.childMods = nil
}
