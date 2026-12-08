// Added to package syscall by mangosim's "syscall" overlay set
// (stdoverlay/syscall.go); not part of the Go distribution.

//go:build wasip1

package syscall

import (
	"sync"
	_ "unsafe" // for go:linkname
)

// The Unix names that Go's wasip1 port leaves undefined and that third-party
// packages reach for on every Unix (flock, SCM_RIGHTS, statfs, SO_LINGER, getrusage).
//
// A name is real only when a mangosim.* import with Linux semantics exists
// (Flock); the others are compile-only declarations or stubs that call a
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
