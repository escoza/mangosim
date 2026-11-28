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
//	UnixRights(fds...)                  stub: mangosim.unixrights, returns nil
//	RawSockaddrUnix                     type, Linux layout, compile-only
//	Statfs(path, buf), Statfs_t         stub: mangosim.statfs, returns ENOSYS
//	ForkLock                            sync.RWMutex, compile-only
//	O_DIRECT, MSG_PEEK, MSG_DONTWAIT    Linux values, compile-only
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
var Syscall = Set{
	Name: "syscall",
	Desc: syscallDesc,
	Files: []File{
		{Rel: "syscall/mangosim_wasip1.go"}, // added: no upstream file
		{Rel: "syscall/tables_wasip1.go", Pins: []Pin{pin("0e629d50cec9bd60f08c846b691d1feafd9eaca00394d1cb90c01ecbe28ca8f8", "go1.24.4", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3")}},
		{Rel: "runtime/runtime.go", Pins: []Pin{
			pin("68920934b3a5135ee8e09d306ccf1b82c71eb3e652246de9ca18246abdb0207e", "go1.24.4"),
			pin("fe478d164989b5cd5783c9820d99879623780ba353f836f499238e76efb24fd8", "go1.25.0", "go1.25.10", "go1.26.0", "go1.26.7", "go1.26.10", "go1.27.0", "go1.27.3"),
		}},
	},
	Deps: []File{
		{Rel: "syscall/net_wasip1.go", Pins: []Pin{pin("9c9d74c7e16d6ce014c780740ea44cc47c718135723982df6a83051b3ac2691c", "go1.24.4", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3")}},
	},
	Imports: []string{"mangosim.flock", "mangosim.statfs", "mangosim.syscall_set", "mangosim.unixrights"},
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

// fixSyscall returns upstream runtime/runtime.go with its one
// syscallPagesizeLine replaced by src (the snippet); other files pass
// through as src. It fails closed: the line missing or present more than
// once, or a snippet that does not end in a newline, is an error naming the
// set, never a guess.
func fixSyscall(rel string, upstream, src []byte) ([]byte, error) {
	if rel != "runtime/runtime.go" {
		return src, nil
	}
	fail := func(format string, a ...any) error {
		return fmt.Errorf("stdoverlay: %s: %s; build without the %s", rel, fmt.Sprintf(format, a...), syscallDesc)
	}
	// Whole lines, so that the text inside a longer line does not count.
	at, n := -1, 0
	for off := 0; off < len(upstream); {
		line := upstream[off:]
		if i := bytes.IndexByte(line, '\n'); i >= 0 {
			line = line[:i+1]
		}
		if string(line) == syscallPagesizeLine {
			at, n = off, n+1
		}
		off += len(line)
	}
	if n != 1 {
		return nil, fail("%d lines %q, want 1", n, strings.TrimSuffix(syscallPagesizeLine, "\n"))
	}
	if len(src) == 0 || src[len(src)-1] != '\n' {
		return nil, fail("page size snippet does not end in a newline")
	}
	out := make([]byte, 0, len(upstream)+len(src))
	out = append(out, upstream[:at]...)
	out = append(out, src...)
	return append(out, upstream[at+len(syscallPagesizeLine):]...), nil
}
