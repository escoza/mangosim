package host

// The host side of the golang.org/x/sys/unix overlay's calls that are not
// X2 (part D of the plan document; MMAP.md, "x/sys/unix
// overlay"). One import per symbol, so the host, not the guest, decides and
// names what the guest reached. Emulated calls answer from fixed tables and
// the guest's descriptors, trace one line, and draw nothing; the others are
// nosys stubs ("xsys: <name>"), classified unsupported under
// StrictUnsupported.

import (
	"context"
	"encoding/binary"
	"fmt"

	"github.com/tetratelabs/wazero/api"

	"go.escoza.com/mangosim/trace"
)

const (
	errnoNOTTY = 59 // WASI ENOTTY
	errnoPERM  = 63 // WASI EPERM
)

// rlimNlimits is Linux's RLIM_NLIMITS: resources 0-15 exist.
const rlimNlimits = 16

const rlimInfinity = ^uint64(0)

// xsysRlimits are the limits every guest process starts with, as a Go
// program on a stock Linux machine sees them: RLIMIT_NOFILE soft and hard
// 1<<20 (the Go runtime raises the soft limit to the hard one at startup
// since Go 1.19, and 1<<20 is a common hard limit, docker's and many
// distributions'), an 8 MiB soft stack (ulimit -s), 8 MiB of locked memory
// (systemd's default since v253), no core dumps, Linux's defaults for
// MSGQUEUE, NICE and RTPRIO, and everything else unlimited. The host enforces none of them: an open past
// RLIMIT_NOFILE succeeds (MMAP.md).
var xsysRlimits = [rlimNlimits][2]uint64{
	0:  {rlimInfinity, rlimInfinity}, // CPU
	1:  {rlimInfinity, rlimInfinity}, // FSIZE
	2:  {rlimInfinity, rlimInfinity}, // DATA
	3:  {8 << 20, rlimInfinity},      // STACK
	4:  {0, rlimInfinity},            // CORE
	5:  {rlimInfinity, rlimInfinity}, // RSS
	6:  {rlimInfinity, rlimInfinity}, // NPROC
	7:  {1 << 20, 1 << 20},           // NOFILE
	8:  {8 << 20, 8 << 20},           // MEMLOCK
	9:  {rlimInfinity, rlimInfinity}, // AS
	10: {rlimInfinity, rlimInfinity}, // LOCKS
	11: {rlimInfinity, rlimInfinity}, // SIGPENDING
	12: {819200, 819200},             // MSGQUEUE
	13: {0, 0},                       // NICE
	14: {0, 0},                       // RTPRIO
	15: {rlimInfinity, rlimInfinity}, // RTTIME
}

// xsysUname is the utsname every node reports: Linux on x86_64 (what
// callers that pick a code path or an architecture by Machine expect; the
// guest's real GOARCH is wasm), a fixed release and version, node name
// "mangosim" and Linux's "(none)" for an unset domain name.
var xsysUname = [6]string{"Linux", "mangosim", "6.8.0-mangosim", "#1 SMP PREEMPT_DYNAMIC mangosim", "x86_64", "(none)"}

// emulatedTables names, in the order Result.Emulated lists them, the fixed
// tables a guest reads through the calls above: a getrlimit or setrlimit
// whose answer the node's limits give (emulRlimit), a uname (emulUname). A
// host function sets its Sim.emul slot where it consults the table. An
// answer that consults none (a resource outside the table, an unreadable
// pointer, a Cur above Max) sets nothing and clears nothing. The run
// reports the names, and nothing else uses them.
var emulatedTables = [emulCount]string{"rlimit", "uname"}

const (
	emulRlimit = iota // getrlimit or setrlimit answered from the node's limits (xsysRlimits unless set)
	emulUname         // uname answered from xsysUname
	emulCount         // number of emulated tables
)

// xsysTTYRequests are the ioctl requests that act on a terminal (or, for
// BLKGETSIZE64, a block device). No descriptor in the simulation is either,
// so each is ENOTTY on an open descriptor, as Linux answers for a file, a
// pipe or a socket: isatty and term.IsTerminal report false, as under CI.
// Any other request (FIONREAD, FIONBIO, ...) has semantics on such a
// descriptor and is a stub.
var xsysTTYRequests = map[uint32]string{
	0x5401: "TCGETS", 0x5402: "TCSETS", 0x5403: "TCSETSW", 0x5404: "TCSETSF",
	0x5405: "TCGETA", 0x5406: "TCSETA", 0x5407: "TCSETAW", 0x5408: "TCSETAF",
	0x540e: "TIOCSCTTY", 0x540f: "TIOCGPGRP", 0x5410: "TIOCSPGRP",
	0x5413: "TIOCGWINSZ", 0x5414: "TIOCSWINSZ", 0x5422: "TIOCNOTTY",
	0x80045430: "TIOCGPTN", 0x40045431: "TIOCSPTLCK",
	0x80081272: "BLKGETSIZE64",
}

func (s *Sim) installXsys(def func(string, []api.ValueType, fn)) {
	i32 := api.ValueTypeI32
	def("xsys_getrlimit", []api.ValueType{i32, i32}, s.xsysGetrlimit)
	def("xsys_setrlimit", []api.ValueType{i32, i32}, s.xsysSetrlimit)
	def("xsys_uname", []api.ValueType{i32}, s.xsysUname)
	def("xsys_ioctl", []api.ValueType{i32, i32}, s.xsysIoctl)
	def("xsys_lutimes", nil, s.nosys("xsys: ", "lutimes"))
	def("xsys_statfs", nil, s.nosys("xsys: ", "statfs"))
	def("xsys_kill", nil, s.nosys("xsys: ", "kill"))
	def("xsys_setsid", nil, s.nosys("xsys: ", "setsid"))
	def("xsys_mkfifo", nil, s.nosys("xsys: ", "mkfifo"))
	// xsys_linkat is the refusal of unix.Linkat with one AT_FDCWD and one
	// real dirfd (the x/sys overlay's mixed-dirfd shape): WASI path_link has
	// no working directory to name for the AT_FDCWD side, and handing it
	// AT_FDCWD's -100 would answer EBADF, Linux's answer for a descriptor
	// that is not open, which AT_FDCWD is not.
	def("xsys_linkat", nil, s.nosys("xsys: ", "linkat"))
}

// rlimit returns the node's current limits of resource r (r < rlimNlimits).
func (n *node) rlimit(r int) [2]uint64 {
	if n.rlimSet[r] {
		return n.rlim[r]
	}
	return xsysRlimits[r]
}

// xsysGetrlimit(resource, ptr) stores {Cur, Max uint64} at ptr. Only the
// stored answer reads the table (emulRlimit); EINVAL and EFAULT read none.
func (s *Sim) xsysGetrlimit(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	r := int(int32(st[0]))
	if n == nil || r < 0 || r >= rlimNlimits {
		if n != nil {
			s.tracef(n.name, trace.FmtXsysGetrlimitEINVAL, r)
		}
		st[0] = errnoINVAL
		return
	}
	l := n.rlimit(r)
	var b [16]byte
	binary.LittleEndian.PutUint64(b[0:], l[0])
	binary.LittleEndian.PutUint64(b[8:], l[1])
	if !m.Memory().Write(uint32(st[1]), b[:]) {
		st[0] = errnoFAULT
		return
	}
	s.emul[emulRlimit] = true
	s.tracef(n.name, trace.FmtXsysGetrlimit, r, rlimText(l[0]), rlimText(l[1]))
	st[0] = 0
}

// xsysSetrlimit(resource, ptr) sets the limits {Cur, Max uint64} at ptr,
// with Linux's checks for an unprivileged process: Cur above Max is EINVAL,
// raising Max is EPERM. The limits last for the incarnation (a restarted
// node, or a child process, starts from xsysRlimits) and are not enforced.
// An accepted call and the EPERM read the node's limits (emulRlimit): that
// is where their answer comes from. Cur above Max is checked on the guest's
// two words alone, so it, the other EINVAL and EFAULT read none.
func (s *Sim) xsysSetrlimit(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	r := int(int32(st[0]))
	if n == nil || r < 0 || r >= rlimNlimits {
		if n != nil {
			s.tracef(n.name, trace.FmtXsysSetrlimitEINVAL, r)
		}
		st[0] = errnoINVAL
		return
	}
	b, ok := m.Memory().Read(uint32(st[1]), 16)
	if !ok {
		st[0] = errnoFAULT
		return
	}
	l := [2]uint64{binary.LittleEndian.Uint64(b[0:]), binary.LittleEndian.Uint64(b[8:])}
	if l[0] > l[1] {
		s.tracef(n.name, trace.FmtXsysSetrlimit, r, rlimText(l[0]), rlimText(l[1]), "EINVAL")
		st[0] = errnoINVAL
		return
	}
	s.emul[emulRlimit] = true
	e, res := uint64(0), "ok"
	if l[1] > n.rlimit(r)[1] {
		e, res = errnoPERM, "EPERM"
	} else {
		n.rlim[r], n.rlimSet[r] = l, true
	}
	s.tracef(n.name, trace.FmtXsysSetrlimit, r, rlimText(l[0]), rlimText(l[1]), res)
	st[0] = e
}

func rlimText(v uint64) string {
	if v == rlimInfinity {
		return "inf"
	}
	return fmt.Sprint(v)
}

// xsysUname(ptr) stores a Linux struct utsname (six 65-byte fields). Only
// the stored answer reads the table (emulUname); EFAULT reads none.
func (s *Sim) xsysUname(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	var b [6 * 65]byte
	for i, f := range xsysUname {
		copy(b[i*65:i*65+64], f)
	}
	if n == nil || !m.Memory().Write(uint32(st[0]), b[:]) {
		st[0] = errnoFAULT
		return
	}
	s.emul[emulUname] = true
	s.tracef(n.name, trace.FmtXsysUname)
	st[0] = 0
}

// emulated lists the fixed tables the guest read so far, by emulatedTables
// (Result.Emulated); nil = none.
func (s *Sim) emulated() []string {
	var names []string
	for i, read := range s.emul {
		if read {
			names = append(names, emulatedTables[i])
		}
	}
	return names
}

// xsysIoctl(fd, req) answers a terminal request on an open descriptor with
// ENOTTY and on a closed one with EBADF, and is a stub for any other
// request ("xsys: ioctl 0x541b"). It never succeeds, so the guest reads no
// argument back.
func (s *Sim) xsysIoctl(ctx context.Context, m api.Module, st []uint64) {
	n := s.node(m)
	fd, req := int32(st[0]), uint32(st[1])
	name, tty := xsysTTYRequests[req]
	if !tty {
		s.nosys("xsys: ", fmt.Sprintf("ioctl %#x", req))(ctx, m, st)
		return
	}
	if n == nil {
		st[0] = errnoBADF
		return
	}
	// The stdio descriptors exist before the guest touches them (fdWrite).
	open := n.fds[fd] != nil || (fd >= 0 && fd <= 2)
	e, res := uint64(errnoNOTTY), "ENOTTY"
	if !open {
		e, res = errnoBADF, "EBADF"
	}
	s.tracef(n.name, trace.FmtXsysIoctl, fd, name, res)
	st[0] = e
}
