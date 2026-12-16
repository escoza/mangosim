package stdoverlay

import (
	"bytes"
	"fmt"
	"strings"
)

// Syscall adds the dozen Unix names that Go's wasip1 `syscall` leaves
// undefined and that third-party packages reach for on every Unix.
// One added file, syscall/mangosim_wasip1.go, serves every Go version listed in the pins and
// every version of every dependency that uses these names, which a per-
// module compat entry cannot.
//
// Rule: a name is real only when a mangosim.* import with Linux semantics
// exists; otherwise it is a stub that calls a per-symbol host import, so the
// host decides what an unsupported use means (ENOSYS and a trace line, or
// the end of the guest under Config.StrictUnsupported with
// Unsupported{Call: "syscall: <name>"}). No stub returns success without
// the host knowing, and the guest passes no string, so nothing a guest does
// can forge or hide the classification.
//
//	LOCK_SH, LOCK_EX, LOCK_NB, LOCK_UN  constants, the Linux bits mangosim.flock takes
//	EWOULDBLOCK                         = EAGAIN, as on Linux
//	Flock(fd, how)                      real: mangosim.flock (the X2 flock table);
//	                                    without LOCK_NB a conflict retries
//	                                    every virtual millisecond
//	FcntlFlock(fd, cmd, lk), Flock_t    real: mangosim.fcntl_lock (the host's
//	                                    record locks, owned by a process);
//	                                    F_SETLKW retries every virtual
//	                                    millisecond
//	UnixRights(fds...)                  stub: mangosim.unixrights, returns nil
//	RawSockaddrUnix                     type, Linux layout, compile-only
//	Statfs(path, buf), Statfs_t         stub: mangosim.statfs, returns ENOSYS
//	ForkLock                            sync.RWMutex, compile-only
//	O_DIRECT, MSG_PEEK, MSG_DONTWAIT    Linux values, compile-only
//	SOL_SOCKET, SO_LINGER, RUSAGE_SELF  Linux values, compile-only
//	Linger                              type, Linux layout, compile-only
//	O_NONBLOCK, O_NDELAY                Linux's open(2) flag value; the
//	                                    wasip1 open ignores it, so a regular
//	                                    file opens as without it, as Linux's
//	                                    open(2) does for a regular file
//	F_OK, X_OK, W_OK, R_OK              Linux's access(2) modes
//	Access(path, mode)                  real: a stat, owner bits (the disk
//	                                    has one user; X_OK only for a
//	                                    directory, as the x/sys overlay's
//	                                    Access; EINVAL for another bit)
//	Mkfifo(path, mode)                  stub: mangosim.mkfifo, returns
//	                                    ENOSYS (the disk holds no FIFOs)
//	Getpgrp()                           the caller's pid: no process groups,
//	                                    a process leads its own group, as
//	                                    StartProcess's refusal of Setpgid
//	                                    and Pgid says
//	SetsockoptLinger(fd, lvl, opt, l)   stub: mangosim.setsockopt_linger,
//	                                    returns ENOSYS
//	Getrusage(who, rusage)              stub: mangosim.getrusage, returns
//	                                    ENOSYS
//	Stat_t.Rdev                         0 for every file on the simulated
//	                                    disk (it holds no device nodes: no
//	                                    Mknod), Linux's st_rdev for a file
//	                                    that is not a device; 0x103 (1:3,
//	                                    Linux's /dev/null) for the host's
//	                                    character devices, the null device
//	                                    and fds 0-2
//	Errno.Error() text                  Linux's (the errors table of
//	                                    syscall/zerrors_linux_amd64.go):
//	                                    "no space left on device", not
//	                                    wasip1's "No space left on device"
//
// The errno text comes from a replaced syscall/tables_wasip1.go: upstream's
// file with only the errorstr strings changed (the Errno values, errnoErr and
// Errno.Is are untouched, so errors.Is behaves as before). A guest that
// matches error text, such as nats-server's isOutOfSpaceErr, then takes the
// path it takes on Linux. ENOTCAPABLE, which Linux lacks, keeps its wasip1
// text. TestSyscallErrnoTable holds the replaced table to the running
// toolchain's Linux table, so a Go release that changes either fails it.
//
// The overlay's init calls mangosim.syscall_set (a host no-op: no trace line, no
// time, no randomness) so that a wasm built with the set can be told from
// one that merely imports mangosim.flock (Set.Detect).
//
// The Flock wait sleeps with time.Sleep reached by go:linkname (package
// syscall cannot import time), which parks only the calling goroutine.
//
// Deps: syscall/net_wasip1.go (the socket declarations); the Errno values
// the added file uses (EAGAIN, ENOSYS) are in the replaced
// syscall/tables_wasip1.go. The set must not pin
// syscall/syscall_wasip1.go: the Exec set replaces it, and WriteFor refuses a
// Dep that another set replaces. A Go release that adds any of the names
// upstream in a file other than the pinned ones fails the build with a
// redeclaration instead of a Check refusal (TestSyscallBuilds is the
// backstop); one that adds syscall/mangosim_wasip1.go itself is refused.
//
// The page size: syscall.Getpagesize, and so os.Getpagesize and the compat
// x/sys overlay's unix.Getpagesize (both call it), is 4096, Linux's on
// amd64 and arm64, not wasm's 64 KiB. bbolt and boltdb size their DB pages
// by it. syscall.Getpagesize has no body: runtime/runtime.go supplies it by
// go:linkname from physPageSize, which the runtime also grows linear memory
// by. So physPageSize stays 64 KiB, and Fix (fixSyscall) replaces only the
// one line of syscall_Getpagesize with the snippet
// _overlay/syscall/runtime/runtime.go. The snippet returns 4096 when GOOS
// is wasip1 and upstream's value otherwise (a host build in a shell with
// the overlay in GOFLAGS). runtime.go differs between go1.24.4 and go1.25.0
// (it is the same from go1.25.0 to go1.27.3), so a whole-file replacement
// would need one source per version; the replaced line is the same in all.
//
// Stat_t.Rdev: upstream's Stat_t is in syscall/fs_wasip1.go with Stat,
// Lstat, Fstat and the rest of the file system calls, so the set does not
// replace the file. Fix replaces only the type (syscallStatBlock) with the
// snippet _overlay/syscall/syscall/fs_wasip1.go, which adds Rdev after Gid,
// past the 64 bytes WASI's filestat writes, and adds lines to
// setDefaultMode (called after every Stat, Lstat and Fstat) that set Rdev
// from the filetype (syscallRdevLines). The file is the same from go1.24.4
// to go1.26.10 and again from go1.27.0 to go1.27.3 (random_get changed); the replaced text is the same
// in all.
var Syscall = Set{
	Name: "syscall",
	Desc: syscallDesc,
	Files: []File{
		{Rel: "syscall/mangosim_wasip1.go"}, // added: no upstream file
		{Rel: "syscall/tables_wasip1.go", Pins: []Pin{pin("0e629d50cec9bd60f08c846b691d1feafd9eaca00394d1cb90c01ecbe28ca8f8", "go1.24.4", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3")}},
		// Stat_t gains Rdev (fixSyscall).
		{Rel: "syscall/fs_wasip1.go", Pins: []Pin{
			pin("1f4c945a481dbeb0926b8f065cf7fcb465bb80be932c2bb4dbeca1504ebec672", "go1.24.4", "go1.25.0", "go1.26.10"),
			pin("5cf5a98b3361c2d839e084b183366849cd276c9585620f04cc3c75e35a371448", "go1.27.0", "go1.27.3"),
		}},
		{Rel: "runtime/runtime.go", Pins: []Pin{
			pin("68920934b3a5135ee8e09d306ccf1b82c71eb3e652246de9ca18246abdb0207e", "go1.24.4"),
			pin("fe478d164989b5cd5783c9820d99879623780ba353f836f499238e76efb24fd8", "go1.25.0", "go1.25.10", "go1.26.0", "go1.26.7", "go1.26.10", "go1.27.0", "go1.27.3"),
		}},
	},
	Deps: []File{
		{Rel: "syscall/net_wasip1.go", Pins: []Pin{pin("9c9d74c7e16d6ce014c780740ea44cc47c718135723982df6a83051b3ac2691c", "go1.24.4", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3")}},
	},
	Imports: []string{"mangosim.fcntl_lock", "mangosim.flock", "mangosim.getrusage", "mangosim.mkfifo", "mangosim.setsockopt_linger", "mangosim.statfs", "mangosim.syscall_set", "mangosim.unixrights"},
	// mangosim.flock is also imported by mangosim/mmap and the compat overlays for
	// bbolt, boltdb, goleveldb and etcd fileutil, and a program that calls
	// only Flock imports neither of the others, so the set is identified by
	// a marker the overlay's init always calls.
	Detect: []string{"mangosim.syscall_set"},
	Fix:    fixSyscall,
}

const syscallDesc = "syscall overlay"

// syscallPagesizeLine is upstream's whole definition of the function that
// syscall.Getpagesize links to (runtime/runtime.go): the line fixSyscall
// replaces.
const syscallPagesizeLine = "func syscall_Getpagesize() int { return int(physPageSize) }\n"

// syscallStatBlock is upstream's whole type Stat_t (syscall/fs_wasip1.go,
// the same in every pinned version): the lines fixSyscall replaces with the
// snippet that adds Rdev. A Go release that changes Stat_t changes the file's
// hash (Check refuses it) and this text (fixSyscall refuses it).
const syscallStatBlock = `type Stat_t struct {
	Dev      uint64
	Ino      uint64
	Filetype uint8
	Nlink    uint64
	Size     uint64
	Atime    uint64
	Mtime    uint64
	Ctime    uint64

	Mode int

	// Uid and Gid are always zero on wasip1 platforms
	Uid uint32
	Gid uint32
}
`

// syscallDefaultModeLine opens setDefaultMode (syscall/fs_wasip1.go), which
// Stat, Lstat and Fstat call after the host fills the struct;
// syscallRdevLines are the lines fixSyscall adds after it, so Rdev is set
// after every stat whatever the caller's struct held, as on Linux. The
// host's only character devices are the null device (an opened /dev/null,
// a child's stdio slot with no parent fd) and fds 0-2 (host/wasi.go
// fdFilestatGet, host/proc.go pipeFiletype); they get Linux's /dev/null
// number 1:3, encoded as Linux's st_rdev (0x103). The disk holds no device
// nodes, so every other file gets 0, Linux's st_rdev for a non-device.
const (
	syscallDefaultModeLine = "func setDefaultMode(st *Stat_t) {\n"
	syscallRdevLines       = "\tst.Rdev = 0 // mangosim syscall set: no device nodes on the simulated disk\n" +
		"\tif st.Filetype == FILETYPE_CHARACTER_DEVICE {\n" +
		"\t\tst.Rdev = 0x103 // the host's character devices are the null device and fds 0-2: Linux's /dev/null, 1:3\n" +
		"\t}\n"
)

// fixSyscall adapts the two upstream files the set changes in place:
// runtime/runtime.go with its one syscallPagesizeLine replaced by src (the
// page size snippet), and syscall/fs_wasip1.go with its syscallStatBlock
// replaced by src (Stat_t with Rdev) and syscallRdevLines added after its
// syscallDefaultModeLine. Other files pass through as src. It fails closed:
// a replaced text missing or present more than once, or a snippet that does
// not end in a newline, is an error naming the set, never a guess.
func fixSyscall(rel string, upstream, src []byte) ([]byte, error) {
	fail := func(format string, a ...any) error {
		return fmt.Errorf("stdoverlay: %s: %s; build without the %s", rel, fmt.Sprintf(format, a...), syscallDesc)
	}
	type edit struct {
		old string // upstream text, whole lines, that must occur exactly once
		new string // its replacement
	}
	var edits []edit
	switch rel {
	case "runtime/runtime.go":
		edits = []edit{{syscallPagesizeLine, string(src)}}
	case "syscall/fs_wasip1.go":
		edits = []edit{{syscallStatBlock, string(src)}, {syscallDefaultModeLine, syscallDefaultModeLine + syscallRdevLines}}
	default:
		return src, nil
	}
	if len(src) == 0 || src[len(src)-1] != '\n' {
		return nil, fail("snippet does not end in a newline")
	}
	out := upstream
	for _, e := range edits {
		at, n := wholeLines(out, e.old)
		if n != 1 {
			first, _, _ := strings.Cut(e.old, "\n")
			return nil, fail("%d copies of %q, want 1", n, first)
		}
		next := make([]byte, 0, len(out)+len(e.new))
		next = append(next, out[:at]...)
		next = append(next, e.new...)
		out = append(next, out[at+len(e.old):]...)
	}
	return out, nil
}

// wholeLines returns the offset of the last place text (whole lines, ending
// in a newline) starts at a line start of b, and how many places there are,
// so that text inside a longer line does not count.
func wholeLines(b []byte, text string) (at, n int) {
	at = -1
	for off := 0; off < len(b); {
		if bytes.HasPrefix(b[off:], []byte(text)) {
			at, n = off, n+1
		}
		i := bytes.IndexByte(b[off:], '\n')
		if i < 0 {
			break
		}
		off += i + 1
	}
	return at, n
}
