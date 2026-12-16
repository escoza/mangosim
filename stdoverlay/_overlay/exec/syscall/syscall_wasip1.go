// Copyright 2023 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build wasip1

package syscall

import (
	"errors"
	"internal/oserror"
	"unsafe"
)

type Dircookie = uint64

type Filetype = uint8

const (
	FILETYPE_UNKNOWN Filetype = iota
	FILETYPE_BLOCK_DEVICE
	FILETYPE_CHARACTER_DEVICE
	FILETYPE_DIRECTORY
	FILETYPE_REGULAR_FILE
	FILETYPE_SOCKET_DGRAM
	FILETYPE_SOCKET_STREAM
	FILETYPE_SYMBOLIC_LINK
)

type Dirent struct {
	// The offset of the next directory entry stored in this directory.
	Next Dircookie
	// The serial number of the file referred to by this directory entry.
	Ino uint64
	// The length of the name of the directory entry.
	Namlen uint32
	// The type of the file referred to by this directory entry.
	Type Filetype
	// Name of the directory entry.
	Name *byte
}

func direntIno(buf []byte) (uint64, bool) {
	return readInt(buf, unsafe.Offsetof(Dirent{}.Ino), unsafe.Sizeof(Dirent{}.Ino))
}

func direntReclen(buf []byte) (uint64, bool) {
	namelen, ok := direntNamlen(buf)
	return 24 + namelen, ok
}

func direntNamlen(buf []byte) (uint64, bool) {
	return readInt(buf, unsafe.Offsetof(Dirent{}.Namlen), unsafe.Sizeof(Dirent{}.Namlen))
}

// An Errno is an unsigned number describing an error condition.
// It implements the error interface. The zero Errno is by convention
// a non-error, so code to convert from Errno to error should use:
//
//	var err = nil
//	if errno != 0 {
//		err = errno
//	}
type Errno uint32

func (e Errno) Error() string {
	if 0 <= int(e) && int(e) < len(errorstr) {
		s := errorstr[e]
		if s != "" {
			return s
		}
	}
	return "errno " + itoa(int(e))
}

func (e Errno) Is(target error) bool {
	switch target {
	case oserror.ErrPermission:
		return e == EACCES || e == EPERM
	case oserror.ErrExist:
		return e == EEXIST || e == ENOTEMPTY
	case oserror.ErrNotExist:
		return e == ENOENT
	case errors.ErrUnsupported:
		return e == ENOSYS
	}
	return false
}

func (e Errno) Temporary() bool {
	return e == EINTR || e == EMFILE || e.Timeout()
}

func (e Errno) Timeout() bool {
	return e == EAGAIN || e == ETIMEDOUT
}

// A Signal is a number describing a process signal.
// It implements the [os.Signal] interface.
type Signal uint8

const (
	SIGNONE Signal = iota
	SIGHUP
	SIGINT
	SIGQUIT
	SIGILL
	SIGTRAP
	SIGABRT
	SIGBUS
	SIGFPE
	SIGKILL
	SIGUSR1
	SIGSEGV
	SIGUSR2
	SIGPIPE
	SIGALRM
	SIGTERM
	SIGCHLD
	SIGCONT
	SIGSTOP
	SIGTSTP
	SIGTTIN
	SIGTTOU
	SIGURG
	SIGXCPU
	SIGXFSZ
	SIGVTARLM
	SIGPROF
	SIGWINCH
	SIGPOLL
	SIGPWR
	SIGSYS
)

func (s Signal) Signal() {}

func (s Signal) String() string {
	switch s {
	case SIGNONE:
		return "no signal"
	case SIGHUP:
		return "hangup"
	case SIGINT:
		return "interrupt"
	case SIGQUIT:
		return "quit"
	case SIGILL:
		return "illegal instruction"
	case SIGTRAP:
		return "trace/breakpoint trap"
	case SIGABRT:
		return "abort"
	case SIGBUS:
		return "bus error"
	case SIGFPE:
		return "floating point exception"
	case SIGKILL:
		return "killed"
	case SIGUSR1:
		return "user defined signal 1"
	case SIGSEGV:
		return "segmentation fault"
	case SIGUSR2:
		return "user defined signal 2"
	case SIGPIPE:
		return "broken pipe"
	case SIGALRM:
		return "alarm clock"
	case SIGTERM:
		return "terminated"
	case SIGCHLD:
		return "child exited"
	case SIGCONT:
		return "continued"
	case SIGSTOP:
		return "stopped (signal)"
	case SIGTSTP:
		return "stopped"
	case SIGTTIN:
		return "stopped (tty input)"
	case SIGTTOU:
		return "stopped (tty output)"
	case SIGURG:
		return "urgent I/O condition"
	case SIGXCPU:
		return "CPU time limit exceeded"
	case SIGXFSZ:
		return "file size limit exceeded"
	case SIGVTARLM:
		return "virtual timer expired"
	case SIGPROF:
		return "profiling timer expired"
	case SIGWINCH:
		return "window changed"
	case SIGPOLL:
		return "I/O possible"
	case SIGPWR:
		return "power failure"
	case SIGSYS:
		return "bad system call"
	default:
		return "signal " + itoa(int(s))
	}
}

const (
	Stdin  = 0
	Stdout = 1
	Stderr = 2
)

const (
	O_RDONLY = 0
	O_WRONLY = 1
	O_RDWR   = 2

	O_CREAT     = 0100
	O_CREATE    = O_CREAT
	O_TRUNC     = 01000
	O_APPEND    = 02000
	O_EXCL      = 0200
	O_SYNC      = 010000
	O_DIRECTORY = 020000
	O_NOFOLLOW  = 0400

	O_CLOEXEC = 0
)

const (
	F_DUPFD   = 0
	F_GETFD   = 1
	F_SETFD   = 2
	F_GETFL   = 3
	F_SETFL   = 4
	F_GETOWN  = 5
	F_SETOWN  = 6
	F_GETLK   = 7
	F_SETLK   = 8
	F_SETLKW  = 9
	F_RGETLK  = 10
	F_RSETLK  = 11
	F_CNVT    = 12
	F_RSETLKW = 13

	F_RDLCK   = 1
	F_WRLCK   = 2
	F_UNLCK   = 3
	F_UNLKSYS = 4
)

const (
	S_IFMT        = 0000370000
	S_IFSHM_SYSV  = 0000300000
	S_IFSEMA      = 0000270000
	S_IFCOND      = 0000260000
	S_IFMUTEX     = 0000250000
	S_IFSHM       = 0000240000
	S_IFBOUNDSOCK = 0000230000
	S_IFSOCKADDR  = 0000220000
	S_IFDSOCK     = 0000210000

	S_IFSOCK = 0000140000
	S_IFLNK  = 0000120000
	S_IFREG  = 0000100000
	S_IFBLK  = 0000060000
	S_IFDIR  = 0000040000
	S_IFCHR  = 0000020000
	S_IFIFO  = 0000010000

	S_UNSUP = 0000370000

	S_ISUID = 0004000
	S_ISGID = 0002000
	S_ISVTX = 0001000

	S_IREAD  = 0400
	S_IWRITE = 0200
	S_IEXEC  = 0100

	S_IRWXU = 0700
	S_IRUSR = 0400
	S_IWUSR = 0200
	S_IXUSR = 0100

	S_IRWXG = 070
	S_IRGRP = 040
	S_IWGRP = 020
	S_IXGRP = 010

	S_IRWXO = 07
	S_IROTH = 04
	S_IWOTH = 02
	S_IXOTH = 01
)

// mangosim: a WaitStatus is the status mangosim's host reports for a child
// process: the exit code (128+signal for a killed one) in the low byte and
// the terminating signal, 0 for a process that exited by itself, in the next.
type WaitStatus uint32

func (w WaitStatus) Exited() bool { return (w>>8)&0xff == 0 }
func (w WaitStatus) ExitStatus() int {
	if !w.Exited() {
		return -1
	}
	return int(w & 0xff)
}
func (w WaitStatus) Signaled() bool { return !w.Exited() }
func (w WaitStatus) Signal() Signal {
	if !w.Signaled() {
		return 0
	}
	return Signal((w >> 8) & 0xff)
}
func (w WaitStatus) CoreDump() bool     { return false }
func (w WaitStatus) Stopped() bool      { return false }
func (w WaitStatus) Continued() bool    { return false }
func (w WaitStatus) StopSignal() Signal { return 0 }
func (w WaitStatus) TrapCause() int     { return -1 }

// Rusage is a placeholder to allow compilation of the [os/exec] package
// because we need Go programs to be portable across platforms. WASI does
// not have a mechanism to spawn processes so there is no reason for an
// application to take a dependency on this type.
type Rusage struct {
	Utime Timeval
	Stime Timeval
}

// ProcAttr is a placeholder to allow compilation of the [os/exec] package
// because we need Go programs to be portable across platforms. WASI does
// not have a mechanism to spawn processes so there is no reason for an
// application to take a dependency on this type.
type ProcAttr struct {
	Dir   string
	Env   []string
	Files []uintptr
	Sys   *SysProcAttr
}

// mangosim: the Linux fields are declared so that code which sets them
// builds; StartProcess refuses a spawn that sets any of them
// (mangosim.sysprocattr), because a child guest has no session, process
// group, controlling terminal, parent-death signal or other user: the
// simulation has none of the things the fields ask for. The fields and the
// Credential type keep Linux's names, types and comments.
type SysProcAttr struct {
	Setsid bool // Create session.
	// Setpgid sets the process group ID of the child to Pgid,
	// or, if Pgid == 0, to the new child's process ID.
	Setpgid bool
	// Setctty sets the controlling terminal of the child to
	// file descriptor Ctty. Ctty must be a descriptor number
	// in the child process: an index into ProcAttr.Files.
	// This is only meaningful if Setsid is true.
	Setctty bool
	Noctty  bool // Detach fd 0 from controlling terminal.
	Ctty    int  // Controlling TTY fd.
	// Foreground places the child process group in the foreground.
	// This implies Setpgid. The Ctty field must be set to
	// the descriptor of the controlling TTY.
	// Unlike Setctty, in this case Ctty must be a descriptor
	// number in the parent process.
	Foreground bool
	Pgid       int // Child's process group ID if Setpgid.
	// Pdeathsig, if non-zero, is a signal that the kernel will send to
	// the child process when the creating thread dies. Note that the signal
	// is sent on thread termination, which may happen before process termination.
	// There are more details at https://go.dev/issue/27505.
	Pdeathsig  Signal
	Credential *Credential // Credential.
}

// mangosim: Credential is Linux's per-spawn user: the uid and gid the child
// runs as, its supplementary groups, and whether the kernel may call
// setgroups. A simulated node has one user (Getuid 1, Getgid 1) and no
// kernel to switch it, so StartProcess refuses a spawn that sets one.
type Credential struct {
	Uid         uint32   // User ID.
	Gid         uint32   // Group ID.
	Groups      []uint32 // Supplementary group IDs.
	NoSetGroups bool     // If true, don't set supplementary groups.
}

// sysProcFields names the bits of the mask StartProcess sends
// mangosim.sysprocattr, in this order: each bit is one Linux field set to a
// non-zero value. The host names the fields the mask lists; a bit the host
// does not know is reported as "unknown" rather than dropped.
const (
	sysProcSetsid = 1 << iota
	sysProcSetpgid
	sysProcPgid
	sysProcForeground
	sysProcSetctty
	sysProcCtty
	sysProcNoctty
	sysProcPdeathsig
	sysProcCredential
)

// sysProcMask is the mask of the SysProcAttr's fields set to a non-zero
// value: one bit of sysProcFields per field, so the host names every field
// the spawn asked for and none it did not.
func sysProcMask(sys *SysProcAttr) uint32 {
	m := uint32(0)
	if sys.Setsid {
		m |= sysProcSetsid
	}
	if sys.Setpgid {
		m |= sysProcSetpgid
	}
	if sys.Pgid != 0 {
		m |= sysProcPgid
	}
	if sys.Foreground {
		m |= sysProcForeground
	}
	if sys.Setctty {
		m |= sysProcSetctty
	}
	if sys.Ctty != 0 {
		m |= sysProcCtty
	}
	if sys.Noctty {
		m |= sysProcNoctty
	}
	if sys.Pdeathsig != 0 {
		m |= sysProcPdeathsig
	}
	if sys.Credential != nil {
		m |= sysProcCredential
	}
	return m
}

func Syscall(trap, a1, a2, a3 uintptr) (r1, r2 uintptr, err Errno) {
	return 0, 0, ENOSYS
}

func Syscall6(trap, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2 uintptr, err Errno) {
	return 0, 0, ENOSYS
}

func RawSyscall(trap, a1, a2, a3 uintptr) (r1, r2 uintptr, err Errno) {
	return 0, 0, ENOSYS
}

func RawSyscall6(trap, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2 uintptr, err Errno) {
	return 0, 0, ENOSYS
}

func Sysctl(key string) (string, error) {
	if key == "kern.hostname" {
		return "wasip1", nil
	}
	return "", ENOSYS
}

func Getuid() int {
	return 1
}

func Getgid() int {
	return 1
}

func Geteuid() int {
	return 1
}

func Getegid() int {
	return 1
}

func Getgroups() ([]int, error) {
	return []int{1}, nil
}

func Getpid() int {
	return 3
}

func Getppid() int {
	return 2
}

func Gettimeofday(tv *Timeval) error {
	var time timestamp
	if errno := clock_time_get(clockRealtime, 1e3, &time); errno != 0 {
		return errno
	}
	tv.setTimestamp(time)
	return nil
}

func Kill(pid int, signum Signal) error {
	// WASI does not have the notion of processes nor signal handlers.
	//
	// Any signal that the application raises to the process itself will
	// be interpreted as being cause for termination.
	//
	// mangosim: any other positive pid is a child process (StartProcess, whose
	// pids start at 4), signalled through the host.
	if pid > 0 && pid != Getpid() {
		if errno := mangosim_proc_kill(int32(pid), int32(signum)); errno != 0 {
			return errno
		}
		return nil
	}
	ProcExit(128 + int32(signum))
	return nil
}

func Sendfile(outfd int, infd int, offset *int64, count int) (written int, err error) {
	return 0, ENOSYS
}

// mangosim: StartProcess runs argv0 as a child process of the same simulated
// node through mangosim's host (mangosim.proc_spawn): another wasm instance with
// its own fds, sharing the node's disk and address. argv0 is the parent's
// own module when it is the marker /mangosim/self.wasm (os.Args[0] under mangosim
// exec), else a wasm file on the simulated disk; a file that is not wasm is
// ENOEXEC. attr.Files[0..2] are the child's stdio (a missing or nil entry is
// the null device); further files are ENOTSUP. An attr.Sys that sets any of
// the Linux fields (Setsid, Setpgid, Pgid, Foreground, Setctty, Ctty,
// Noctty, Pdeathsig, Credential) is refused before anything is spawned: the
// host's mangosim.sysprocattr names the fields the mask lists and returns
// ENOSYS, or ends the guest under strict unsupported mode.
func StartProcess(argv0 string, argv []string, attr *ProcAttr) (pid int, handle uintptr, err error) {
	if attr == nil {
		attr = &ProcAttr{}
	}
	if sys := attr.Sys; sys != nil {
		if m := sysProcMask(sys); m != 0 {
			if errno := mangosim_sysprocattr(m); errno != 0 {
				return 0, 0, errno
			}
			return 0, 0, ENOSYS
		}
	}
	for i := 3; i < len(attr.Files); i++ {
		if attr.Files[i] != ^uintptr(0) {
			return 0, 0, ENOTSUP
		}
	}
	wd, _ := Getwd()
	dir := wd
	if attr.Dir != "" {
		dir = joinPath(wd, attr.Dir)
	}
	b := mangosimAppendStr(nil, argv0)
	b = mangosimAppendList(b, argv)
	b = mangosimAppendList(b, attr.Env)
	b = mangosimAppendStr(b, dir)
	for i := 0; i < 3; i++ {
		fd := uint32(0xffffffff)
		if i < len(attr.Files) && attr.Files[i] != ^uintptr(0) {
			fd = uint32(attr.Files[i])
		}
		b = mangosimAppendU32(b, fd)
	}
	var out int32
	if errno := mangosim_proc_spawn(unsafe.Pointer(&b[0]), size(len(b)), unsafe.Pointer(&out)); errno != 0 {
		return 0, 0, errno
	}
	return int(out), 0, nil
}

// mangosim: Wait4 waits for child pid (options 1, WNOHANG: returns 0 at once if
// it has not exited). Rusage is zero.
func Wait4(pid int, wstatus *WaitStatus, options int, rusage *Rusage) (wpid int, err error) {
	var st uint32
	errno := mangosim_proc_wait(int32(pid), int32(options), unsafe.Pointer(&st))
	if errno == EAGAIN && options&1 != 0 {
		return 0, nil
	}
	if errno != 0 {
		return 0, errno
	}
	if wstatus != nil {
		*wstatus = WaitStatus(st)
	}
	if rusage != nil {
		*rusage = Rusage{}
	}
	return pid, nil
}

func mangosimAppendU32(b []byte, v uint32) []byte {
	return append(b, byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
}

func mangosimAppendStr(b []byte, s string) []byte {
	return append(mangosimAppendU32(b, uint32(len(s))), s...)
}

func mangosimAppendList(b []byte, l []string) []byte {
	b = mangosimAppendU32(b, uint32(len(l)))
	for _, s := range l {
		b = mangosimAppendStr(b, s)
	}
	return b
}

//go:wasmimport mangosim proc_spawn
//go:noescape
func mangosim_proc_spawn(req unsafe.Pointer, n size, pid unsafe.Pointer) Errno

//go:wasmimport mangosim proc_wait
//go:noescape
func mangosim_proc_wait(pid, options int32, status unsafe.Pointer) Errno

//go:wasmimport mangosim proc_kill
func mangosim_proc_kill(pid, sig int32) Errno

//go:wasmimport mangosim sysprocattr
func mangosim_sysprocattr(fields uint32) Errno

// mangosim: itoa replaces go1.27's internal/strconv.Itoa (go1.24's
// internal/itoa.Itoa), so that one copy of this file builds on both.
func itoa(v int) string {
	if v < 0 {
		return "-" + uitoa(uint(-v))
	}
	return uitoa(uint(v))
}

func uitoa(v uint) string {
	var b [20]byte
	i := len(b) - 1
	for v >= 10 {
		b[i] = byte('0' + v%10)
		i--
		v /= 10
	}
	b[i] = byte('0' + v)
	return string(b[i:])
}

func Umask(mask int) int {
	return 0
}

type Timespec struct {
	Sec  int64
	Nsec int64
}

func (ts *Timespec) timestamp() timestamp {
	return timestamp(ts.Sec*1e9) + timestamp(ts.Nsec)
}

func (ts *Timespec) setTimestamp(t timestamp) {
	ts.Sec = int64(t / 1e9)
	ts.Nsec = int64(t % 1e9)
}

type Timeval struct {
	Sec  int64
	Usec int64
}

func (tv *Timeval) timestamp() timestamp {
	return timestamp(tv.Sec*1e9) + timestamp(tv.Usec*1e3)
}

func (tv *Timeval) setTimestamp(t timestamp) {
	tv.Sec = int64(t / 1e9)
	tv.Usec = int64((t % 1e9) / 1e3)
}

func setTimespec(sec, nsec int64) Timespec {
	return Timespec{Sec: sec, Nsec: nsec}
}

func setTimeval(sec, usec int64) Timeval {
	return Timeval{Sec: sec, Usec: usec}
}

type clockid = uint32

const (
	clockRealtime clockid = iota
	clockMonotonic
	clockProcessCPUTimeID
	clockThreadCPUTimeID
)

//go:wasmimport wasi_snapshot_preview1 clock_time_get
//go:noescape
func clock_time_get(id clockid, precision timestamp, time *timestamp) Errno

func SetNonblock(fd int, nonblocking bool) error {
	flags, err := fd_fdstat_get_flags(fd)
	if err != nil {
		return err
	}
	if nonblocking {
		flags |= FDFLAG_NONBLOCK
	} else {
		flags &^= FDFLAG_NONBLOCK
	}
	errno := fd_fdstat_set_flags(int32(fd), flags)
	return errnoErr(errno)
}

type Rlimit struct {
	Cur uint64
	Max uint64
}

const (
	RLIMIT_NOFILE = iota
)

func Getrlimit(which int, lim *Rlimit) error {
	return ENOSYS
}
