// Added to package syscall by mangosim's "syscall" overlay set
// (stdoverlay/syscall.go); not part of the Go distribution.

//go:build wasip1

package syscall

import (
	"sync"
	"unsafe" // also for go:linkname
)

// The Unix names that Go's wasip1 port leaves undefined and that third-party
// packages reach for on every Unix (flock, fcntl locks, SCM_RIGHTS, statfs,
// SO_LINGER, getrusage).
//
// A name is real only when a mangosim.* import with Linux semantics exists
// (Flock, FcntlFlock); the others are compile-only declarations or stubs that call a
// per-symbol host import, so the host sees the call and decides what an
// unsupported use means (ENOSYS and a trace line, or the end of the guest
// under StrictUnsupported). No stub returns success without the host knowing.

// flock(2) operations (Linux values, as mangosim.flock takes them).
const (
	LOCK_SH = 0x1
	LOCK_EX = 0x2
	LOCK_NB = 0x4
	LOCK_UN = 0x8
)

// EWOULDBLOCK is EAGAIN, as on Linux.
const EWOULDBLOCK = EAGAIN

// Linux values; compile-only (the open of fs_wasip1.go ignores unknown
// flags, and nothing on wasip1 consumes the MSG_ flags).
const (
	O_DIRECT     = 0x4000
	MSG_PEEK     = 0x2
	MSG_DONTWAIT = 0x40
)

// O_NONBLOCK is Linux's open(2) flag for non-blocking I/O; O_NDELAY its old
// name (both Linux amd64 and arm64 values, 0x800). The wasip1 open
// (fs_wasip1.go) passes the flags it knows to WASI and ignores the rest, so
// a regular file opened with O_NONBLOCK is the file opened without it, which
// is what Linux does for a regular file too: open(2) ignores O_NONBLOCK
// there, and a later read or write blocks as ever. (It is not the bit
// syscall.SetNonblock sets, which is WASI's own fd_nonblock flag.)
const (
	O_NONBLOCK = 0x800
	O_NDELAY   = O_NONBLOCK
)

// Access(2) modes, Linux's values.
const (
	F_OK = 0x0
	X_OK = 0x1
	W_OK = 0x2
	R_OK = 0x4
)

// Socket option and getrusage(2) names, Linux values; compile-only (the
// stubs SetsockoptLinger and Getrusage below take them and never apply them).
const (
	SOL_SOCKET  = 0x1
	SO_LINGER   = 0xd
	RUSAGE_SELF = 0x0
)

// Linger is struct linger, the Linux layout; compile-only.
type Linger struct {
	Onoff  int32
	Linger int32
}

// ForkLock is as on Unix; compile-only (StartProcess does not take it).
var ForkLock sync.RWMutex

// RawSockaddrUnix is the Linux layout; compile-only.
type RawSockaddrUnix struct {
	Family uint16
	Path   [108]int8
}

// Statfs_t is the Linux amd64 layout; Statfs never fills it in.
type Statfs_t struct {
	Type    int64
	Bsize   int64
	Blocks  uint64
	Bfree   uint64
	Bavail  uint64
	Files   uint64
	Ffree   uint64
	Fsid    [2]int32
	Namelen int64
	Frsize  int64
	Flags   int64
	Spare   [4]int64
}

// syscallSet is a host no-op that marks a wasm as built with this set: the
// other imports are used only by programs that call the name, and mangosim.flock
// is imported by mangosim/mmap and the compat overlays too. The init below calls
// it always. The host neither traces it nor spends time on it.
//
//go:wasmimport mangosim syscall_set
func mangosimSyscallSet() uint32

var _ = mangosimSyscallSet()

//go:wasmimport mangosim flock
func mangosimFlock(fd int32, how uint32) uint32

//go:wasmimport mangosim fcntl_lock
func mangosimFcntlLock(fd int32, cmd, typ, whence uint32, start, length int64, out unsafe.Pointer) uint32

//go:wasmimport mangosim statfs
func mangosimStatfs() uint32

//go:wasmimport mangosim unixrights
func mangosimUnixrights() uint32

//go:wasmimport mangosim setsockopt_linger
func mangosimSetsockoptLinger() uint32

//go:wasmimport mangosim getrusage
func mangosimGetrusage() uint32

// sleep is time.Sleep: package syscall cannot import time. The runtime
// pushes the symbol (runtime/time.go, //go:linkname timeSleep time.Sleep),
// and it parks only the calling goroutine, which Flock needs: the holder of
// the lock may be another goroutine of this guest.
//
//go:linkname sleep time.Sleep
func sleep(ns int64)

// Flock is flock(2) on fd, through the host's flock table, so two openers
// in one node conflict as on Linux. A conflicting request without LOCK_NB
// retries every virtual millisecond until the holder releases (the host
// cannot block: the holder may be another goroutine of this same guest).
func Flock(fd int, how int) error {
	for {
		e := Errno(mangosimFlock(int32(fd), uint32(how)))
		if e == 0 {
			return nil
		}
		if e != EAGAIN || how&LOCK_NB != 0 {
			return e
		}
		sleep(1e6)
	}
}

// Flock_t is struct flock, with the fields of Linux's amd64 and arm64 one.
type Flock_t struct {
	Type   int16
	Whence int16
	Start  int64
	Len    int64
	Pid    int32
}

// FcntlFlock is fcntl(2) with F_GETLK, F_SETLK or F_SETLKW on the byte range
// lk names (wasip1's values of these and of F_RDLCK, F_WRLCK and F_UNLCK),
// through the host's record locks. As on Linux, a process owns its locks:
// they never conflict with each other, only with those of another process of
// the same node (a parent or a child), and closing any fd of the file drops
// them. F_SETLKW retries every virtual millisecond until the conflicting lock
// is gone; unlike Linux it does not return EDEADLK. Any other command,
// F_OFD_SETLK among them, is EINVAL.
func FcntlFlock(fd uintptr, cmd int, lk *Flock_t) error {
	if lk == nil {
		return EFAULT
	}
	// The host takes Linux's lock types, 0 to 2; wasip1's are one more.
	typ := uint32(lk.Type) - F_RDLCK
	var op uint32
	switch cmd {
	case F_GETLK:
	case F_SETLK, F_SETLKW:
		op = 1
	default:
		return EINVAL
	}
	whence, start, length := uint32(lk.Whence), lk.Start, lk.Len
	var out [4]int64 // type, start, len, pid
	for {
		e := Errno(mangosimFcntlLock(int32(fd), op, typ, whence, start, length, unsafe.Pointer(&out)))
		if e == EAGAIN && cmd == F_SETLKW {
			// wait for the range as it is now, whatever the offset or size becomes
			whence, start, length = 0, out[1], out[2]
			sleep(1e6)
			continue
		}
		if e != 0 {
			return e
		}
		break
	}
	if cmd == F_GETLK {
		lk.Type = int16(out[0]) + F_RDLCK
		if lk.Type != F_UNLCK { // a free range changes nothing but Type
			lk.Whence, lk.Start, lk.Len, lk.Pid = 0, out[1], out[2], int32(out[3])
		}
	}
	return nil
}

// Statfs is a stub: the host traces the call and returns ENOSYS (or ends the
// guest under StrictUnsupported). The simulated disk has no filesystem type
// or block counts to report.
func Statfs(path string, buf *Statfs_t) error {
	if e := Errno(mangosimStatfs()); e != 0 {
		return e
	}
	return ENOSYS
}

// UnixRights is a stub: SCM_RIGHTS over a Unix socket has no host path. The
// host traces the call; the result is nil, as for a failed encoding.
func UnixRights(fds ...int) []byte {
	mangosimUnixrights()
	return nil
}

// SetsockoptLinger is a stub: the guest's net is the fake net, and a raw fd
// from RawConn.Control is not a simulated connection, so there is nothing to
// set SO_LINGER on. The host traces the call and returns ENOSYS (or ends the
// guest under StrictUnsupported).
func SetsockoptLinger(fd, level, opt int, l *Linger) error {
	if e := Errno(mangosimSetsockoptLinger()); e != 0 {
		return e
	}
	return ENOSYS
}

// Getrusage is a stub: a real answer would invent CPU time. The host traces
// the call and returns ENOSYS (or ends the guest under StrictUnsupported);
// rusage is not written.
func Getrusage(who int, rusage *Rusage) error {
	if e := Errno(mangosimGetrusage()); e != 0 {
		return e
	}
	return ENOSYS
}

// Access checks path's existence and permission bits as the simulated disk
// has them. F_OK is existence; R_OK, W_OK and X_OK test the owner bits of
// the mode (the disk has one user). WASI has no permission bits, so the
// wasip1 syscall package reports 0700 for a directory and 0600 for anything
// else: R_OK and W_OK pass for every path that exists, X_OK only for a
// directory, as unix.Access does through the same stat. A read-only mount
// (Linux's EROFS for W_OK) is not modelled. The stat is an ordinary
// path_filestat_get in the trace, with its disk states (EIO when shut
// down). A mode with any bit other than F_OK, R_OK, W_OK and X_OK is EINVAL,
// as Linux's answer for one.
func Access(path string, mode uint32) error {
	if mode&^(F_OK|R_OK|W_OK|X_OK) != 0 {
		return EINVAL
	}
	var st Stat_t
	if err := Stat(path, &st); err != nil {
		return err
	}
	if mode&R_OK != 0 && st.Mode&S_IRUSR == 0 || mode&W_OK != 0 && st.Mode&S_IWUSR == 0 || mode&X_OK != 0 && st.Mode&S_IXUSR == 0 {
		return EACCES
	}
	return nil
}

//go:wasmimport mangosim mkfifo
func mangosimMkfifo() uint32

// Mkfifo is a stub: the simulated disk holds no FIFOs (it has no device
// nodes, and WASI's path_open serves only files and directories), so mkfifo
// would silently pretend a name it did not create. The host traces the call
// and returns ENOSYS (or ends the guest under StrictUnsupported); nothing is
// created and mode is not read.
func Mkfifo(path string, mode uint32) error {
	if e := Errno(mangosimMkfifo()); e != 0 {
		return e
	}
	return ENOSYS
}

// Getpgrp is the process group of the calling process. The simulation has no
// process groups (StartProcess of the exec set refuses a spawn that sets
// Setsid, Setpgid or Pgid), so a process always leads its own group, Linux's
// state for a process that never changed it: Getpgrp is the caller's pid, as
// Getppid is its parent's.
func Getpgrp() (pid int) {
	return Getpid()
}
