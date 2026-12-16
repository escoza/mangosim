//go:build wasip1

// This file is mangosim's overlay of golang.org/x/sys/unix for GOOS=wasip1
// (the module root's compat/). Upstream has no wasip1
// file in unix/ (since v0.31.0 only a stub for a Linux-only call), so
// without it every importer fails with "build constraints exclude all Go
// files". It is the same file for every x/sys version, and declares only the
// subset the census needs; anything else stays undefined, so a missing
// symbol is a build error naming it, not a wrong answer at run time.
//
// Names follow x/sys's linux/amd64 files (values, field names); behaviour is
// that of the wasip1 syscall package. It imports only syscall, sync, unsafe
// and time, and declares the mangosim host imports it uses itself (no mangosim
// package), so it also builds under a plain Go toolchain's wasip1. It is
// compiled at the language version of the x/sys go.mod it lands in (go 1.17
// in 2022 versions), so it uses nothing newer: no unsafe.SliceData, min,
// max, clear or generics.

package unix

import (
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// Errno and Signal are the syscall types, as in x/sys, so that an error
// returned by os, net or syscall matches errors.Is against the unix
// constants.
type (
	Errno  = syscall.Errno
	Signal = syscall.Signal
)

// Every errno of the wasip1 syscall package, aliased to its value there: net
// and os return those, and errors.Is(err, unix.EADDRINUSE) must match them.
const (
	E2BIG           = syscall.E2BIG
	EACCES          = syscall.EACCES
	EADDRINUSE      = syscall.EADDRINUSE
	EADDRNOTAVAIL   = syscall.EADDRNOTAVAIL
	EAFNOSUPPORT    = syscall.EAFNOSUPPORT
	EAGAIN          = syscall.EAGAIN
	EALREADY        = syscall.EALREADY
	EBADF           = syscall.EBADF
	EBADFD          = syscall.EBADFD
	EBADMSG         = syscall.EBADMSG
	EBUSY           = syscall.EBUSY
	ECANCELED       = syscall.ECANCELED
	ECHILD          = syscall.ECHILD
	ECONNABORTED    = syscall.ECONNABORTED
	ECONNREFUSED    = syscall.ECONNREFUSED
	ECONNRESET      = syscall.ECONNRESET
	EDEADLK         = syscall.EDEADLK
	EDESTADDRREQ    = syscall.EDESTADDRREQ
	EDOM            = syscall.EDOM
	EDQUOT          = syscall.EDQUOT
	EEXIST          = syscall.EEXIST
	EFAULT          = syscall.EFAULT
	EFBIG           = syscall.EFBIG
	EHOSTUNREACH    = syscall.EHOSTUNREACH
	EIDRM           = syscall.EIDRM
	EILSEQ          = syscall.EILSEQ
	EINPROGRESS     = syscall.EINPROGRESS
	EINTR           = syscall.EINTR
	EINVAL          = syscall.EINVAL
	EIO             = syscall.EIO
	EISCONN         = syscall.EISCONN
	EISDIR          = syscall.EISDIR
	ELOOP           = syscall.ELOOP
	EMFILE          = syscall.EMFILE
	EMLINK          = syscall.EMLINK
	EMSGSIZE        = syscall.EMSGSIZE
	EMULTIHOP       = syscall.EMULTIHOP
	ENAMETOOLONG    = syscall.ENAMETOOLONG
	ENETDOWN        = syscall.ENETDOWN
	ENETRESET       = syscall.ENETRESET
	ENETUNREACH     = syscall.ENETUNREACH
	ENFILE          = syscall.ENFILE
	ENOBUFS         = syscall.ENOBUFS
	ENODEV          = syscall.ENODEV
	ENOENT          = syscall.ENOENT
	ENOEXEC         = syscall.ENOEXEC
	ENOLCK          = syscall.ENOLCK
	ENOLINK         = syscall.ENOLINK
	ENOMEM          = syscall.ENOMEM
	ENOMSG          = syscall.ENOMSG
	ENOPROTOOPT     = syscall.ENOPROTOOPT
	ENOSPC          = syscall.ENOSPC
	ENOSYS          = syscall.ENOSYS
	ENOTCONN        = syscall.ENOTCONN
	ENOTDIR         = syscall.ENOTDIR
	ENOTEMPTY       = syscall.ENOTEMPTY
	ENOTRECOVERABLE = syscall.ENOTRECOVERABLE
	ENOTSOCK        = syscall.ENOTSOCK
	ENOTSUP         = syscall.ENOTSUP
	ENOTTY          = syscall.ENOTTY
	ENXIO           = syscall.ENXIO
	EOPNOTSUPP      = syscall.EOPNOTSUPP
	EOVERFLOW       = syscall.EOVERFLOW
	EOWNERDEAD      = syscall.EOWNERDEAD
	EPERM           = syscall.EPERM
	EPIPE           = syscall.EPIPE
	EPROTO          = syscall.EPROTO
	EPROTONOSUPPORT = syscall.EPROTONOSUPPORT
	EPROTOTYPE      = syscall.EPROTOTYPE
	ERANGE          = syscall.ERANGE
	EROFS           = syscall.EROFS
	ESPIPE          = syscall.ESPIPE
	ESRCH           = syscall.ESRCH
	ESTALE          = syscall.ESTALE
	ETIMEDOUT       = syscall.ETIMEDOUT
	ETXTBSY         = syscall.ETXTBSY
	EXDEV           = syscall.EXDEV
)

// EWOULDBLOCK is EAGAIN, as on Linux.
const EWOULDBLOCK = syscall.EAGAIN

// Errnos of Linux that wasip1 has no number for. A guest compares against them
// (an extended-attribute or remote-I/O error from a library), and nothing in
// mangosim returns them, so they get values above the WASI range: they never
// match a real error. ENOATTR is ENODATA, as in glibc.
const (
	ENODATA   = Errno(0x1000 + 61)
	EREMOTEIO = Errno(0x1000 + 121)
	ENOATTR   = ENODATA
)

// The signals of the wasip1 syscall package, which os/signal and os.Process
// use.
const (
	SIGHUP   = syscall.SIGHUP
	SIGINT   = syscall.SIGINT
	SIGQUIT  = syscall.SIGQUIT
	SIGILL   = syscall.SIGILL
	SIGTRAP  = syscall.SIGTRAP
	SIGABRT  = syscall.SIGABRT
	SIGBUS   = syscall.SIGBUS
	SIGFPE   = syscall.SIGFPE
	SIGKILL  = syscall.SIGKILL
	SIGUSR1  = syscall.SIGUSR1
	SIGSEGV  = syscall.SIGSEGV
	SIGUSR2  = syscall.SIGUSR2
	SIGPIPE  = syscall.SIGPIPE
	SIGALRM  = syscall.SIGALRM
	SIGTERM  = syscall.SIGTERM
	SIGCHLD  = syscall.SIGCHLD
	SIGCONT  = syscall.SIGCONT
	SIGSTOP  = syscall.SIGSTOP
	SIGTSTP  = syscall.SIGTSTP
	SIGTTIN  = syscall.SIGTTIN
	SIGTTOU  = syscall.SIGTTOU
	SIGURG   = syscall.SIGURG
	SIGXCPU  = syscall.SIGXCPU
	SIGXFSZ  = syscall.SIGXFSZ
	SIGPROF  = syscall.SIGPROF
	SIGWINCH = syscall.SIGWINCH
	SIGPWR   = syscall.SIGPWR
	SIGSYS   = syscall.SIGSYS
)

// Time types are the syscall ones (Sec and Nsec or Usec, both int64, as on
// linux/amd64), with their Unix and Nano methods.
type (
	Timespec = syscall.Timespec
	Timeval  = syscall.Timeval
	Rlimit   = syscall.Rlimit
)

// SysProcAttr is the syscall type, as in x/sys: the field set is that of the
// GOOS's syscall package.
type SysProcAttr = syscall.SysProcAttr

// TimespecToNsec returns the time stored in ts as nanoseconds.
func TimespecToNsec(ts Timespec) int64 { return ts.Nano() }

// NsecToTimespec converts a number of nanoseconds into a Timespec.
func NsecToTimespec(nsec int64) Timespec {
	sec := nsec / 1e9
	nsec = nsec % 1e9
	if nsec < 0 {
		nsec += 1e9
		sec--
	}
	return Timespec{Sec: sec, Nsec: nsec}
}

// TimeToTimespec converts t into a Timespec.
func TimeToTimespec(t time.Time) (Timespec, error) {
	return Timespec{Sec: t.Unix(), Nsec: int64(t.Nanosecond())}, nil
}

// TimevalToNsec returns the time stored in tv as nanoseconds.
func TimevalToNsec(tv Timeval) int64 { return tv.Nano() }

// NsecToTimeval converts a number of nanoseconds into a Timeval, rounding up
// to a microsecond.
func NsecToTimeval(nsec int64) Timeval {
	nsec += 999
	usec := nsec % 1e9 / 1e3
	sec := nsec / 1e9
	if usec < 0 {
		usec += 1e6
		sec--
	}
	return Timeval{Sec: sec, Usec: usec}
}

// Stat_t has the field names and types of linux/amd64. Mode is the file type
// (S_IFMT bits, from the WASI file type) and the permission bits, as on Linux.
// Rdev, Blksize and Blocks are zero (wasip1 does not report them); Uid and Gid
// are those of the syscall package.
type Stat_t struct {
	Dev     uint64
	Ino     uint64
	Nlink   uint64
	Mode    uint32
	Uid     uint32
	Gid     uint32
	Rdev    uint64
	Size    int64
	Blksize int64
	Blocks  int64
	Atim    Timespec
	Mtim    Timespec
	Ctim    Timespec
}

// fileTypeBits maps a WASI file type to the S_IFMT bits of Linux. The wasip1
// syscall.Stat_t keeps the file type in Filetype and only the permission
// bits in Mode, so Mode alone would make every S_IFMT test false. Both socket
// types are S_IFSOCK; an unknown type gets no bits.
func fileTypeBits(ft uint8) uint32 {
	switch ft {
	case syscall.FILETYPE_REGULAR_FILE:
		return S_IFREG
	case syscall.FILETYPE_DIRECTORY:
		return S_IFDIR
	case syscall.FILETYPE_SYMBOLIC_LINK:
		return S_IFLNK
	case syscall.FILETYPE_CHARACTER_DEVICE:
		return S_IFCHR
	case syscall.FILETYPE_BLOCK_DEVICE:
		return S_IFBLK
	case syscall.FILETYPE_SOCKET_DGRAM, syscall.FILETYPE_SOCKET_STREAM:
		return S_IFSOCK
	}
	return 0
}

func (s *Stat_t) fill(st *syscall.Stat_t) {
	*s = Stat_t{
		Dev:   st.Dev,
		Ino:   st.Ino,
		Nlink: st.Nlink,
		Mode:  fileTypeBits(st.Filetype) | uint32(st.Mode)&^S_IFMT,
		Uid:   st.Uid,
		Gid:   st.Gid,
		Size:  int64(st.Size),
		Atim:  NsecToTimespec(int64(st.Atime)),
		Mtim:  NsecToTimespec(int64(st.Mtime)),
		Ctim:  NsecToTimespec(int64(st.Ctime)),
	}
}

// Stat, Lstat and Fstat fill st from the syscall package's.
func Stat(path string, st *Stat_t) error {
	var s syscall.Stat_t
	if err := syscall.Stat(path, &s); err != nil {
		return err
	}
	st.fill(&s)
	return nil
}

func Lstat(path string, st *Stat_t) error {
	var s syscall.Stat_t
	if err := syscall.Lstat(path, &s); err != nil {
		return err
	}
	st.fill(&s)
	return nil
}

func Fstat(fd int, st *Stat_t) error {
	var s syscall.Stat_t
	if err := syscall.Fstat(fd, &s); err != nil {
		return err
	}
	st.fill(&s)
	return nil
}

// Major, Minor and Mkdev are the Linux 64-bit device number layout, the bit
// arithmetic of x/sys's dev_linux.go (glibc's MMMM Mmmm mmmM MMmm encoding:
// the major's low 12 bits at 8-19 and its high 20 at 44-63, the minor's low
// 8 at 0-7 and its high 24 at 20-43: four fields that tile the number, so
// Mkdev(Major(dev), Minor(dev)) is dev again). They touch no file and make no
// host call: Stat_t.Rdev is zero on every file of the simulated disk, which
// holds no device nodes, and the callers (moby/go-archive's tarheader_unix.go
// and archive_unix.go) only convert the numbers a tar header carries.
func Major(dev uint64) uint32 {
	major := uint32((dev & 0x00000000000fff00) >> 8)
	major |= uint32((dev & 0xfffff00000000000) >> 32)
	return major
}

// Minor is the minor number of dev: its low 8 bits and its high 24, Linux's
// layout as x/sys's dev_linux.go extracts it.
func Minor(dev uint64) uint32 {
	minor := uint32((dev & 0x00000000000000ff) >> 0)
	minor |= uint32((dev & 0x00000ffffff00000) >> 12)
	return minor
}

// Mkdev is the device number of a major and minor pair, the inverse of
// Major and Minor: the four fields it lays down tile the 64-bit number, so
// Mkdev(Major(dev), Minor(dev)) is dev again.
func Mkdev(major, minor uint32) uint64 {
	dev := (uint64(major) & 0x00000fff) << 8
	dev |= (uint64(major) & 0xfffff000) << 32
	dev |= (uint64(minor) & 0x000000ff) << 0
	dev |= (uint64(minor) & 0xffffff00) << 12
	return dev
}

// umask is the process file mode creation mask this overlay tracks. The
// wasip1 syscall package has no umask and the simulated host keeps no
// per-process one, so the value lives in guest memory; it starts at 022, a
// stock Linux process's.
var umask = 022 // no 0o prefix: the overlay builds under x/sys go.mod files older than go1.13

// Umask sets the process file mode creation mask to newmask and returns the
// old one, as umask(2) does. The kernel keeps only the permission bits
// (S_IRWXUGO) of the mask — its SYSCALL_DEFINE1(umask) stores
// mask & S_IRWXUGO — so the stored mask is newmask & 0777: Umask(0o7777)
// followed by Umask(0o022) returns 0o777, as on Linux. Nothing applies it to
// a mode: a file's mode on
// the simulated disk is the perm its creator passed, whichever package opened
// it (the syscall package of a wasip1 guest, which os goes through, has no
// umask either), and the census callers that need this (kubectl's
// pkg/util.Umask, through argo-cd) set it once at startup and read nothing
// back but the old value.
func Umask(newmask int) (old int) {
	old = umask
	umask = newmask & 0777
	return old
}

// Fsid and Statfs_t are the linux/amd64 types.
type Fsid struct {
	Val [2]int32
}

type Statfs_t struct {
	Type    int64
	Bsize   int64
	Blocks  uint64
	Bfree   uint64
	Bavail  uint64
	Files   uint64
	Ffree   uint64
	Fsid    Fsid
	Namelen int64
	Frsize  int64
	Flags   int64
	Spare   [4]int64
}

// Utsname, Winsize and Termios are the linux/amd64 types.
type Utsname struct {
	Sysname    [65]byte
	Nodename   [65]byte
	Release    [65]byte
	Version    [65]byte
	Machine    [65]byte
	Domainname [65]byte
}

type Winsize struct {
	Row    uint16
	Col    uint16
	Xpixel uint16
	Ypixel uint16
}

type Termios struct {
	Iflag  uint32
	Oflag  uint32
	Cflag  uint32
	Lflag  uint32
	Line   uint8
	Cc     [19]uint8
	Ispeed uint32
	Ospeed uint32
}

// Memory mapping constants, with Linux's values.
const (
	PROT_NONE  = 0x0
	PROT_READ  = 0x1
	PROT_WRITE = 0x2
	PROT_EXEC  = 0x4

	MAP_SHARED    = 0x1
	MAP_PRIVATE   = 0x2
	MAP_FIXED     = 0x10
	MAP_ANON      = 0x20
	MAP_ANONYMOUS = 0x20
	MAP_NORESERVE = 0x4000
	MAP_POPULATE  = 0x8000

	MS_ASYNC      = 0x1
	MS_INVALIDATE = 0x2
	MS_SYNC       = 0x4

	MADV_NORMAL     = 0x0
	MADV_RANDOM     = 0x1
	MADV_SEQUENTIAL = 0x2
	MADV_WILLNEED   = 0x3
	MADV_DONTNEED   = 0x4
	MADV_FREE       = 0x8
	MADV_REMOVE     = 0x9
	MADV_DONTFORK   = 0xa
	MADV_DOFORK     = 0xb
	MADV_HUGEPAGE   = 0xe
	MADV_NOHUGEPAGE = 0xf

	MCL_CURRENT = 0x1
	MCL_FUTURE  = 0x2
)

// File locking and access constants, with Linux's values.
const (
	LOCK_SH = 0x1
	LOCK_EX = 0x2
	LOCK_NB = 0x4
	LOCK_UN = 0x8

	F_OK = 0x0
	X_OK = 0x1
	W_OK = 0x2
	R_OK = 0x4
)

// Resource limits and terminal requests, with Linux's values.
const (
	RLIMIT_CPU     = 0x0
	RLIMIT_FSIZE   = 0x1
	RLIMIT_DATA    = 0x2
	RLIMIT_STACK   = 0x3
	RLIMIT_CORE    = 0x4
	RLIMIT_RSS     = 0x5
	RLIMIT_NPROC   = 0x6
	RLIMIT_NOFILE  = 0x7
	RLIMIT_MEMLOCK = 0x8
	RLIMIT_AS      = 0x9

	RLIM_INFINITY = 0xffffffffffffffff

	TCGETS     = 0x5401
	TCSETS     = 0x5402
	TIOCGPGRP  = 0x540f
	TIOCSPGRP  = 0x5410
	TIOCGWINSZ = 0x5413
	TIOCSWINSZ = 0x5414
)

// The Termios flags and control characters moby/term clears (ECHO in
// term_unix.go's disableEcho, the rest in termios_unix.go's makeRaw), with the
// values of linux/amd64. argoproj/argo-cd, crossplane/crossplane and
// gravitational/teleport import it (x/term needs none: on wasip1 it builds its
// term_unsupported.go). The ioctls that would carry them answer ENOTTY, so a
// value is only ever cleared in guest memory, never read back.
const (
	IGNBRK = 0x1
	BRKINT = 0x2
	PARMRK = 0x8
	ISTRIP = 0x20
	INLCR  = 0x40
	IGNCR  = 0x80
	ICRNL  = 0x100
	IXON   = 0x400

	OPOST = 0x1

	ECHO   = 0x8
	ECHONL = 0x40
	ICANON = 0x2
	ISIG   = 0x1
	IEXTEN = 0x8000

	CSIZE  = 0x30
	PARENB = 0x100
	CS8    = 0x30

	VMIN  = 0x6
	VTIME = 0x5
)

// Open flags are the wasip1 syscall package's, which Open understands.
const (
	O_RDONLY    = syscall.O_RDONLY
	O_WRONLY    = syscall.O_WRONLY
	O_RDWR      = syscall.O_RDWR
	O_CREAT     = syscall.O_CREAT
	O_EXCL      = syscall.O_EXCL
	O_TRUNC     = syscall.O_TRUNC
	O_APPEND    = syscall.O_APPEND
	O_SYNC      = syscall.O_SYNC
	O_DIRECTORY = syscall.O_DIRECTORY
	O_NOFOLLOW  = syscall.O_NOFOLLOW
	O_CLOEXEC   = syscall.O_CLOEXEC

	// O_DSYNC is O_SYNC: wasip1's Open has one flag for both (WASI
	// FDFLAG_SYNC), and the host fsyncs after every write of such a file,
	// which in the simulation is also an fdatasync.
	O_DSYNC = syscall.O_SYNC
)

// File modes, with Linux's values (the syscall package's S_IFMT is not
// Linux's, the others are).
const (
	S_IFMT   = 0xf000
	S_IFSOCK = 0xc000
	S_IFLNK  = 0xa000
	S_IFREG  = 0x8000
	S_IFBLK  = 0x6000
	S_IFDIR  = 0x4000
	S_IFCHR  = 0x2000
	S_IFIFO  = 0x1000

	S_ISUID = 0x800
	S_ISGID = 0x400
	S_ISVTX = 0x200
	S_IRUSR = 0x100
	S_IWUSR = 0x80
	S_IXUSR = 0x40
	S_IRWXU = 0x1c0
)

// Plain delegations to the syscall package.

func Open(path string, mode int, perm uint32) (fd int, err error) {
	return syscall.Open(path, mode, perm)
}

func Close(fd int) error { return syscall.Close(fd) }

func Read(fd int, p []byte) (n int, err error) { return syscall.Read(fd, p) }

func Write(fd int, p []byte) (n int, err error) { return syscall.Write(fd, p) }

func Pread(fd int, p []byte, offset int64) (n int, err error) {
	return syscall.Pread(fd, p, offset)
}

func Pwrite(fd int, p []byte, offset int64) (n int, err error) {
	return syscall.Pwrite(fd, p, offset)
}

func Seek(fd int, offset int64, whence int) (off int64, err error) {
	return syscall.Seek(fd, offset, whence)
}

func Fsync(fd int) error { return syscall.Fsync(fd) }

// Fdatasync is Fsync: wasip1 has one call for both.
func Fdatasync(fd int) error { return syscall.Fsync(fd) }

func Ftruncate(fd int, length int64) error { return syscall.Ftruncate(fd, length) }

func Unlink(path string) error { return syscall.Unlink(path) }

func Rename(from, to string) error { return syscall.Rename(from, to) }

func Mkdir(path string, mode uint32) error { return syscall.Mkdir(path, mode) }

func Rmdir(path string) error { return syscall.Rmdir(path) }

func Getpagesize() int { return syscall.Getpagesize() }

func Getenv(key string) (value string, found bool) { return syscall.Getenv(key) }

func Getpid() int  { return syscall.Getpid() }
func Getppid() int { return syscall.Getppid() }
func Getuid() int  { return syscall.Getuid() }
func Geteuid() int { return syscall.Geteuid() }
func Getgid() int  { return syscall.Getgid() }
func Getegid() int { return syscall.Getegid() }

// Memory mappings, file locks and allocation, over the mangosim host's mapping
// registry and flock table (host/MMAP.md) and WASI fd_allocate. The
// host returns WASI errnos, which are the syscall package's.

//go:wasmimport mangosim mmap
func mangosimMmap(fd int32, off int64, length, ptr, prot uint32) uint32

//go:wasmimport mangosim munmap
func mangosimMunmap(ptr, length uint32) uint32

//go:wasmimport mangosim msync
func mangosimMsync(ptr, length uint32) uint32

//go:wasmimport mangosim flock
func mangosimFlock(fd int32, how uint32) uint32

//go:wasmimport wasi_snapshot_preview1 fd_allocate
func wasiFdAllocate(fd int32, off, length int64) uint32

func mangosimErr(e uint32) error {
	if e == 0 {
		return nil
	}
	return Errno(e)
}

// mappings holds every live mapping by the address of its first byte: the
// host writes file bytes into that memory until Munmap, so the slice must
// stay reachable even if the caller drops it (as on Linux, a mapping the
// program forgets leaks; it never loses writes).
var (
	mapMu    sync.Mutex
	mappings = map[uintptr][]byte{}
)

// Mmap maps length bytes of the file open at fd, from offset, into a new
// slice. Only MAP_SHARED of a file is offered: the host keeps the slice
// coherent with the file both ways, and msync or fsync makes stores durable
// (MMAP.md). MAP_PRIVATE and MAP_ANON are EINVAL (a private copy-on-write
// mapping would silently become a shared one), and so is MAP_FIXED (wasm has
// no address space to place it in). MAP_NORESERVE, MAP_POPULATE and
// PROT_EXEC are accepted and change nothing. offset must be a multiple of
// 4096, Linux's page size on amd64 and arm64 (Linux's EINVAL). Getpagesize
// is 4096 too when the guest is built with the stdoverlay syscall set (every
// mangosim build and exec default), and wasm's 64 KiB, a multiple of 4096,
// without it.
func Mmap(fd int, offset int64, length int, prot int, flags int) (data []byte, err error) {
	if length <= 0 || uint64(length) > 1<<32-1 || offset < 0 || offset&4095 != 0 {
		return nil, EINVAL
	}
	if flags&(MAP_SHARED|MAP_PRIVATE) != MAP_SHARED || flags&(MAP_ANON|MAP_FIXED) != 0 {
		return nil, EINVAL
	}
	b := make([]byte, length)
	p := uintptr(unsafe.Pointer(&b[0]))
	if err := mangosimErr(mangosimMmap(int32(fd), offset, uint32(length), uint32(p), uint32(prot))); err != nil {
		return nil, err
	}
	mapMu.Lock()
	mappings[p] = b
	mapMu.Unlock()
	return b, nil
}

// Munmap unmaps a slice Mmap returned (the whole of it, as x/sys requires),
// storing its changes into the file's page cache first.
func Munmap(b []byte) error {
	if len(b) == 0 {
		return EINVAL
	}
	p := uintptr(unsafe.Pointer(&b[0]))
	mapMu.Lock()
	defer mapMu.Unlock()
	m, ok := mappings[p]
	if !ok || len(m) != len(b) {
		return EINVAL
	}
	if err := mangosimErr(mangosimMunmap(uint32(p), uint32(len(m)))); err != nil {
		return err
	}
	delete(mappings, p)
	return nil
}

// Msync flushes the mapping that b lies in (b may be part of it, starting
// a multiple of 4096 bytes into it; another start is Linux's EINVAL). MS_SYNC
// stores its changes into the page cache and fsyncs the file, with fsync's
// latency, injected errors and fault states. MS_ASYNC, or no flag, does
// nothing, as on Linux since 2.6.19: the changes are already in the page
// cache as far as any reader can tell (the host pulls them before every
// read). A range outside every mapping is ENOMEM, unless it starts off a
// page boundary, which is EINVAL first (Linux checks alignment first). An
// empty b is EINVAL, as on Linux: x/sys passes &_zero for it, an address
// off a page boundary, which the kernel rejects before its empty-range
// early return.
func Msync(b []byte, flags int) error {
	if flags&^(MS_ASYNC|MS_SYNC|MS_INVALIDATE) != 0 || flags&(MS_ASYNC|MS_SYNC) == MS_ASYNC|MS_SYNC {
		return EINVAL
	}
	if len(b) == 0 {
		return EINVAL
	}
	p := uintptr(unsafe.Pointer(&b[0]))
	mapMu.Lock()
	defer mapMu.Unlock()
	var base uintptr
	var m []byte
	for q, mb := range mappings {
		if q <= p && p+uintptr(len(b)) <= q+uintptr(len(mb)) {
			base, m = q, mb
			break
		}
	}
	if m == nil {
		if p&4095 != 0 {
			return EINVAL // Linux checks alignment before it looks for a mapping
		}
		return ENOMEM
	}
	if (p-base)&4095 != 0 {
		return EINVAL // Linux: addr is not a multiple of the page size
	}
	if flags&MS_SYNC == 0 {
		return nil
	}
	return mangosimErr(mangosimMsync(uint32(base), uint32(len(m))))
}

// Flock is flock(2) on fd, through the host's flock table, so two open file
// descriptions in one node conflict as on Linux. A conflicting request
// without LOCK_NB retries every virtual millisecond until the holder
// releases (the host cannot block: the holder may be another goroutine of
// this guest), as the mangosim syscall set's syscall.Flock does.
func Flock(fd int, how int) error {
	for {
		e := mangosimFlock(int32(fd), uint32(how))
		if e == 0 {
			return nil
		}
		if Errno(e) != EAGAIN || how&LOCK_NB != 0 {
			return Errno(e)
		}
		time.Sleep(time.Millisecond)
	}
}

// Fallocate modes, with Linux's values.
const (
	FALLOC_FL_KEEP_SIZE      = 0x1
	FALLOC_FL_PUNCH_HOLE     = 0x2
	FALLOC_FL_NO_HIDE_STALE  = 0x4
	FALLOC_FL_COLLAPSE_RANGE = 0x8
	FALLOC_FL_ZERO_RANGE     = 0x10
	FALLOC_FL_INSERT_RANGE   = 0x20
	FALLOC_FL_UNSHARE_RANGE  = 0x40
)

// Fallocate with mode 0 is WASI fd_allocate, which the host serves as
// posix_fallocate: the range is allocated (a later write into it needs no
// space) and the file grows to off+len if shorter, with a growing
// truncate's fault draw and disk states. Every other mode is EOPNOTSUPP,
// which Linux returns for a mode the filesystem does not support, and which
// callers already handle.
func Fallocate(fd int, mode uint32, off int64, len int64) error {
	if mode != 0 {
		return EOPNOTSUPP
	}
	return mangosimErr(wasiFdAllocate(int32(fd), off, len))
}

// fcntl commands and the status flags they read and write, with Linux's
// values. Only F_GETFL and F_SETFL are declared: another command is a build
// error naming it.
const (
	F_GETFL = 0x3
	F_SETFL = 0x4

	O_ACCMODE  = 0x3
	O_NONBLOCK = 0x800
)

// Linux status flags F_SETFL could change that the host does not model, and
// the WASI fdflags and rights F_GETFL and F_SETFL translate.
const (
	oAsync   = 0x2000
	oDirect  = 0x4000
	oNoatime = 0x40000

	fdflagAppend   = 0x1
	fdflagDsync    = 0x2
	fdflagNonblock = 0x4
	fdflagSync     = 0x10

	rightFdRead  = 1 << 1
	rightFdWrite = 1 << 6
)

//go:wasmimport wasi_snapshot_preview1 fd_fdstat_get
func wasiFdFdstatGet(fd int32, buf unsafe.Pointer) uint32

//go:wasmimport wasi_snapshot_preview1 fd_fdstat_set_flags
func wasiFdFdstatSetFlags(fd int32, flags uint32) uint32

// fdstat is WASI's fdstat layout: file type, fdflags, base and inheriting
// rights.
type fdstat struct {
	filetype uint8
	_        uint8
	flags    uint16
	_        uint32
	rights   uint64
	inherit  uint64
}

// FcntlInt is fcntl(2) with an int argument, for the status flags only, over
// WASI fd_fdstat_get and fd_fdstat_set_flags (what the wasip1 syscall
// package's SetNonblock uses; neither has a trace line or a draw).
//
// F_GETFL translates the descriptor's WASI fdflags to Linux's bits (APPEND
// O_APPEND, NONBLOCK O_NONBLOCK, SYNC O_SYNC, DSYNC O_DSYNC) and its WASI
// rights to the access mode (read and write O_RDWR, write O_WRONLY, else
// O_RDONLY; the host reports the rights the file was opened
// with). O_DIRECT is never set: the host has no direct I/O, and the syscall
// set's O_DIRECT is ignored by open.
//
// F_SETFL changes O_NONBLOCK, as Linux does, and ignores the access mode and
// creation bits, as Linux does. A change of O_APPEND, or O_ASYNC, O_DIRECT
// or O_NOATIME set, is EINVAL (Linux's answer for a flag the filesystem does
// not support): the host fixes append at open and has no signal-driven or
// direct I/O, so success would claim a change no later call shows. minio's
// DisableDirectIO (F_GETFL, clear O_DIRECT, F_SETFL) succeeds and changes
// nothing, which is what it does on Linux for a file opened without
// O_DIRECT. Any other command is EINVAL, Linux's answer for a command it
// does not know.
func FcntlInt(fd uintptr, cmd, arg int) (int, error) {
	var st fdstat
	switch cmd {
	case F_GETFL, F_SETFL:
	default:
		return -1, EINVAL
	}
	if e := wasiFdFdstatGet(int32(fd), unsafe.Pointer(&st)); e != 0 {
		return -1, Errno(e)
	}
	if cmd == F_GETFL {
		fl := 0
		switch {
		case st.rights&(rightFdRead|rightFdWrite) == rightFdRead|rightFdWrite:
			fl = O_RDWR
		case st.rights&rightFdWrite != 0:
			fl = O_WRONLY
		}
		if st.flags&fdflagAppend != 0 {
			fl |= O_APPEND
		}
		if st.flags&fdflagNonblock != 0 {
			fl |= O_NONBLOCK
		}
		if st.flags&fdflagSync != 0 {
			fl |= O_SYNC
		}
		if st.flags&fdflagDsync != 0 {
			fl |= O_DSYNC
		}
		return fl, nil
	}
	if arg&(oAsync|oDirect|oNoatime) != 0 || (arg&O_APPEND != 0) != (st.flags&fdflagAppend != 0) {
		return -1, EINVAL
	}
	flags := uint32(st.flags) &^ fdflagNonblock
	if arg&O_NONBLOCK != 0 {
		flags |= fdflagNonblock
	}
	if e := wasiFdFdstatSetFlags(int32(fd), flags); e != 0 {
		return -1, Errno(e)
	}
	return 0, nil
}

// Access emulates access(2) with a stat: F_OK succeeds if path exists;
// R_OK, W_OK and X_OK test the owner bits of the mode (mangosim's filesystem
// has one user). WASI has no permission bits, so the wasip1 syscall package
// reports 0700 for a directory and 0600 for anything else: R_OK and W_OK pass
// for every path that exists, X_OK only for a directory. A read-only mount
// (EROFS for W_OK on Linux) is not modelled. The stat is an ordinary
// path_filestat_get in the trace, with its disk states (EIO when shut down).
func Access(path string, mode uint32) error {
	if mode&^(R_OK|W_OK|X_OK) != 0 {
		return EINVAL
	}
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return err
	}
	if mode&R_OK != 0 && st.Mode&S_IRUSR == 0 || mode&W_OK != 0 && st.Mode&S_IWUSR == 0 || mode&X_OK != 0 && st.Mode&S_IXUSR == 0 {
		return EACCES
	}
	return nil
}

// Advice and locking of memory: accepted and ignored, as the bbolt overlay
// does for mlock (a simulated node has no paging to advise).

func Madvise(b []byte, advice int) error { return nil }
func Mlock(b []byte) error               { return nil }
func Munlock(b []byte) error             { return nil }
func Mlockall(flags int) error           { return nil }
func Munlockall() error                  { return nil }

// Limits, terminals, the kernel's name, signals and sessions: one mangosim
// host import per call (host/xsys.go, MMAP.md "x/sys/unix overlay"),
// so the host decides each answer and names the call the guest reached.
// Getrlimit, Setrlimit, Uname and the terminal ioctls are emulated by the
// host from fixed tables; Lutimes, Statfs, Kill, Setsid and every other
// ioctl request are host stubs, which mangosim exec classifies unsupported.

//go:wasmimport mangosim xsys_getrlimit
func mangosimGetrlimit(resource int32, rlim unsafe.Pointer) uint32

//go:wasmimport mangosim xsys_setrlimit
func mangosimSetrlimit(resource int32, rlim unsafe.Pointer) uint32

//go:wasmimport mangosim xsys_uname
func mangosimUname(buf unsafe.Pointer) uint32

//go:wasmimport mangosim xsys_ioctl
func mangosimIoctl(fd int32, req uint32) uint32

//go:wasmimport mangosim xsys_lutimes
func mangosimLutimes() uint32

//go:wasmimport mangosim xsys_statfs
func mangosimStatfs() uint32

//go:wasmimport mangosim xsys_kill
func mangosimKill() uint32

//go:wasmimport mangosim xsys_setsid
func mangosimSetsid() uint32

// RLIMIT_ resources beyond the ones above, with Linux's values.
const (
	RLIMIT_LOCKS      = 0xa
	RLIMIT_SIGPENDING = 0xb
	RLIMIT_MSGQUEUE   = 0xc
	RLIMIT_NICE       = 0xd
	RLIMIT_RTPRIO     = 0xe
	RLIMIT_RTTIME     = 0xf
)

// Getrlimit reports the host's fixed limits (RLIMIT_NOFILE 1<<20 soft and
// hard, RLIMIT_STACK 8 MiB soft, most others RLIM_INFINITY), or what
// Setrlimit set. A resource outside 0-15 is EINVAL.
func Getrlimit(resource int, rlim *Rlimit) error {
	return mangosimErr(mangosimGetrlimit(int32(resource), unsafe.Pointer(rlim)))
}

// Setrlimit records new limits for the rest of the node's incarnation, with
// Linux's checks for an unprivileged process (Cur above Max is EINVAL,
// raising Max is EPERM). The host enforces no limit.
func Setrlimit(resource int, rlim *Rlimit) error {
	return mangosimErr(mangosimSetrlimit(int32(resource), unsafe.Pointer(rlim)))
}

// Uname reports Linux 6.8.0-mangosim on x86_64, node name "mangosim".
func Uname(buf *Utsname) error {
	return mangosimErr(mangosimUname(unsafe.Pointer(buf)))
}

// ioctl is every Ioctl* call: no descriptor in the simulation is a terminal
// or a block device, so the host answers their requests ENOTTY (EBADF for a
// closed descriptor) and is a stub for any other request. The host never
// answers success, so no argument is read or written.
func ioctl(fd int, req uint) error {
	if e := mangosimIoctl(int32(fd), uint32(req)); e != 0 {
		return Errno(e)
	}
	return ENOTTY
}

func IoctlGetInt(fd int, req uint) (int, error) { return 0, ioctl(fd, req) }

func IoctlSetInt(fd int, req uint, value int) error { return ioctl(fd, req) }

// IoctlSetPointerInt performs an ioctl that sets an int value, as x/sys's
// does. No descriptor in the simulation is a terminal or a block device, so
// the answer is ioctl's, and no argument is read or written through it.
func IoctlSetPointerInt(fd int, req uint, value int) error { return ioctl(fd, req) }

func IoctlGetTermios(fd int, req uint) (*Termios, error) { return nil, ioctl(fd, req) }

func IoctlSetTermios(fd int, req uint, value *Termios) error { return ioctl(fd, req) }

func IoctlGetWinsize(fd int, req uint) (*Winsize, error) { return nil, ioctl(fd, req) }

func IoctlSetWinsize(fd int, req uint, value *Winsize) error { return ioctl(fd, req) }

// Lutimes is a host stub: the host keeps no file times (os.Chtimes is
// accepted and changes nothing). A tv of other than two values is EINVAL.
func Lutimes(path string, tv []Timeval) error {
	if len(tv) != 2 {
		return EINVAL
	}
	return mangosimErr(mangosimLutimes())
}

// Utimes is Lutimes's host stub: the host keeps no file times either way, and
// the trace line of both names lutimes (one host import per symbol is the
// host's rule; an import of utimes's own is a follow-up). dolthub/dolt's
// file.Touch sets "now" with a nil tv, which Linux accepts, so nil reaches the
// stub too; any other length than two is EINVAL, as on Linux.
func Utimes(path string, tv []Timeval) error {
	if tv != nil && len(tv) != 2 {
		return EINVAL
	}
	return mangosimErr(mangosimLutimes())
}

// Statfs is a host stub (the syscall set's syscall.Statfs is another).
func Statfs(path string, buf *Statfs_t) error {
	return mangosimErr(mangosimStatfs())
}

// Kill is a host stub: the simulation does not deliver signals.
func Kill(pid int, sig Signal) error {
	return mangosimErr(mangosimKill())
}

// Setsid is a host stub: the simulation has no sessions.
func Setsid() (int, error) {
	if err := mangosimErr(mangosimSetsid()); err != nil {
		return -1, err
	}
	return Getpid(), nil
}

// Getpgrp is the process group of the calling process. The simulation has no
// process groups (a process's own StartProcess refuses SysProcAttr.Setpgid
// and Pgid, and Setsid above is a stub), so a process always leads its own
// group, Linux's state for a process that never changed it: Getpgrp is the
// caller's pid, as Getppid is its parent's. It reads, writes nothing, and
// makes no host call.
func Getpgrp() (pid int) { return syscall.Getpid() }

// signalNames is the signal table of the wasip1 syscall package, number and
// name, in number order: x/sys's signalList for this platform. The values
// are the syscall package's constants, so a change there fails the build
// rather than renaming a signal.
var signalNames = []struct {
	num  Signal
	name string
}{
	{syscall.SIGHUP, "SIGHUP"},
	{syscall.SIGINT, "SIGINT"},
	{syscall.SIGQUIT, "SIGQUIT"},
	{syscall.SIGILL, "SIGILL"},
	{syscall.SIGTRAP, "SIGTRAP"},
	{syscall.SIGABRT, "SIGABRT"},
	{syscall.SIGBUS, "SIGBUS"},
	{syscall.SIGFPE, "SIGFPE"},
	{syscall.SIGKILL, "SIGKILL"},
	{syscall.SIGUSR1, "SIGUSR1"},
	{syscall.SIGSEGV, "SIGSEGV"},
	{syscall.SIGUSR2, "SIGUSR2"},
	{syscall.SIGPIPE, "SIGPIPE"},
	{syscall.SIGALRM, "SIGALRM"},
	{syscall.SIGTERM, "SIGTERM"},
	{syscall.SIGCHLD, "SIGCHLD"},
	{syscall.SIGCONT, "SIGCONT"},
	{syscall.SIGSTOP, "SIGSTOP"},
	{syscall.SIGTSTP, "SIGTSTP"},
	{syscall.SIGTTIN, "SIGTTIN"},
	{syscall.SIGTTOU, "SIGTTOU"},
	{syscall.SIGURG, "SIGURG"},
	{syscall.SIGXCPU, "SIGXCPU"},
	{syscall.SIGXFSZ, "SIGXFSZ"},
	{syscall.SIGPROF, "SIGPROF"},
	{syscall.SIGWINCH, "SIGWINCH"},
	{syscall.SIGPWR, "SIGPWR"},
	{syscall.SIGSYS, "SIGSYS"},
}

// SignalName returns the name of s ("SIGTERM"), as x/sys's does. A signal
// outside the table returns "", as x/sys's does.
func SignalName(s Signal) string {
	for _, n := range signalNames {
		if n.num == s {
			return n.name
		}
	}
	return ""
}

// SignalNum returns the signal named s ("SIGTERM"), as x/sys's does: the
// name carries the SIG prefix, and a name the table lacks returns 0, x/sys's
// answer for none.
func SignalNum(s string) Signal {
	for _, n := range signalNames {
		if n.name == s {
			return n.num
		}
	}
	return 0
}

// Chmod and Fchmod are the syscall package's: a stat of the path (an
// ordinary path_filestat_get in the trace, with its disk states), which
// succeeds iff the stat does. WASI has no permission bits, so the mode is
// not stored, upstream's own wasip1 body; os.Chmod behaves the same.
func Chmod(path string, mode uint32) error { return syscall.Chmod(path, mode) }

func Fchmod(fd int, mode uint32) error { return syscall.Fchmod(fd, mode) }

// AT_FDCWD and AT_SYMLINK_FOLLOW, Linux's values: Linkat's dirfd for "the
// working directory", and the one flag of its a caller names. There is no
// AT_SYMLINK_FOLLOW effect to model: the disk holds no symlinks.
const (
	AT_FDCWD          = -100
	AT_SYMLINK_FOLLOW = 0x400
)

//go:wasmimport wasi_snapshot_preview1 path_link
func wasiPathLink(oldFD int32, oldFlags uint32, oldPath, oldLen uint32, newFD int32, newPath, newLen uint32) uint32

//go:wasmimport mangosim xsys_linkat
func mangosimXsysLinkat() uint32

// Linkat creates a hard link newpath to oldpath, as linkat(2) does with the
// dirfds and flags a caller gives. The simulated disk holds no hard links:
// the host's path_link answers as link(2) does across mounts, EXDEV, after
// Linux's own checks in its order (a missing source, a new path whose parent
// is missing or not a directory, an existing target), so Linkat returns
// exactly what os.Link returns, and nothing is created. A flag other than 0
// or AT_SYMLINK_FOLLOW is EINVAL, and AT_SYMLINK_FOLLOW changes nothing
// (no symlink to follow). With both dirfds AT_FDCWD the paths go through
// syscall.Link, which resolves them against the working directory as
// upstream does. With one AT_FDCWD and one the descriptor of an opened
// directory — the shape the *at(2) calls take — WASI's path_link has no
// working directory to name for its side, and handing it AT_FDCWD's -100
// would be EBADF, Linux's answer for a descriptor that is not open, which
// AT_FDCWD is not: the host refuses the call instead (unsupported xsys:
// linkat, and the end of the guest under StrictUnsupported). Two
// real dirfds go to path_link, where a descriptor that is not open is EBADF
// and one that is not a directory is ENOTDIR, as Linux answers a bad dirfd.
func Linkat(olddirfd int, oldpath string, newdirfd int, newpath string, flags int) error {
	if flags&^AT_SYMLINK_FOLLOW != 0 {
		return EINVAL
	}
	if oldpath == "" || newpath == "" {
		return EINVAL
	}
	cwdOld, cwdNew := olddirfd == AT_FDCWD, newdirfd == AT_FDCWD
	if cwdOld && cwdNew {
		return syscall.Link(oldpath, newpath)
	}
	if cwdOld || cwdNew {
		return mangosimErr(mangosimXsysLinkat())
	}
	ob, nb := []byte(oldpath), []byte(newpath)
	return mangosimErr(wasiPathLink(int32(olddirfd), 0, strPtr(ob), uint32(len(ob)),
		int32(newdirfd), strPtr(nb), uint32(len(nb))))
}

// strPtr is the address of b's first byte for a WASI string parameter.
func strPtr(b []byte) uint32 {
	return uint32(uintptr(unsafe.Pointer(&b[0])))
}

// Link creates a hard link newpath to oldpath: Linkat with both dirfds the
// working directory, as x/sys's does.
func Link(oldpath string, newpath string) (err error) {
	return Linkat(AT_FDCWD, oldpath, AT_FDCWD, newpath, 0)
}

//go:wasmimport mangosim xsys_mkfifo
func mangosimXsysMkfifo() uint32

// Mkfifo is a host stub: the simulated disk holds no FIFOs (it has no device
// nodes, and WASI's path_open serves only files and directories), so mkfifo
// would silently pretend a name it did not create. The host traces the call
// and refuses it, as the syscall std set's syscall.Mkfifo does (mode is not
// read); under mangosim exec such a call ends the guest, classified
// unsupported.
func Mkfifo(path string, mode uint32) error {
	return mangosimErr(mangosimXsysMkfifo())
}
