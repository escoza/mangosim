package host

import (
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
)

var (
	linuxFsOnce sync.Once
	linuxFsWasm []byte
)

// linuxFsGuest is the built testdata/linuxfs guest.
func linuxFsGuest(t *testing.T) []byte {
	t.Helper()
	linuxFsOnce.Do(func() { linuxFsWasm = buildWasm(t, "./testdata/linuxfs") })
	if linuxFsWasm == nil {
		t.Fatal("testdata/linuxfs did not build")
	}
	return linuxFsWasm
}

// linuxFsLines is the guest's output in the trace: every stdout line of
// incarnation 0 that starts one of its result rows (PWRITE-, WRITE-, FAULT),
// as "0 <line>", in order.
func linuxFsLines(tr []byte) []string {
	var out []string
	for _, l := range guestLines(tr) {
		if rest, ok := strings.CutPrefix(l, "0 "); ok && (strings.HasPrefix(rest, "PWRITE-") || strings.HasPrefix(rest, "WRITE-") || strings.HasPrefix(rest, "FAULT ")) {
			out = append(out, l)
		}
	}
	return out
}

// linuxFsPwrite is what the guest prints before any fault. Each file is
// "abc" with its fd's position at 3; pwrite writes "Z" at offset 0, 2, 3
// and 5 (the file is 3, 4, 5 and 6 bytes long at those calls on the append
// file, so all four are below its end there), then write writes "w" at the
// fd's position. A fresh append file then takes a pwrite at size-1, size,
// size+1 and size+10, the size read before each call. Linux appends through an O_APPEND fd whatever the
// offset (pwrite(2) BUGS), a pwrite leaves the fd's position alone, and a
// pwrite past the end of a plain file leaves a zero-filled hole.
var linuxFsPwrite = []string{
	`0 PWRITE-APPEND off=0 n=1 err=ok pos=3 content="abcZ"`,
	`0 PWRITE-APPEND off=2 n=1 err=ok pos=3 content="abcZZ"`,
	`0 PWRITE-APPEND off=3 n=1 err=ok pos=3 content="abcZZZ"`,
	`0 PWRITE-APPEND off=5 n=1 err=ok pos=3 content="abcZZZZ"`,
	`0 WRITE-APPEND err=ok pos=8 content="abcZZZZw"`,
	`0 PWRITE-APPEND-REL d=-1 off=2 size=3 n=1 err=ok pos=3 content="abcZ"`,
	`0 PWRITE-APPEND-REL d=0 off=4 size=4 n=1 err=ok pos=3 content="abcZZ"`,
	`0 PWRITE-APPEND-REL d=1 off=6 size=5 n=1 err=ok pos=3 content="abcZZZ"`,
	`0 PWRITE-APPEND-REL d=10 off=16 size=6 n=1 err=ok pos=3 content="abcZZZZ"`,
	`0 PWRITE-PLAIN off=0 n=1 err=ok pos=3 content="Zbc"`,
	`0 PWRITE-PLAIN off=2 n=1 err=ok pos=3 content="ZbZ"`,
	`0 PWRITE-PLAIN off=3 n=1 err=ok pos=3 content="ZbZZ"`,
	`0 PWRITE-PLAIN off=5 n=1 err=ok pos=3 content="ZbZZ\x00Z"`,
	`0 WRITE-PLAIN err=ok pos=4 content="ZbZw\x00Z"`,
}

// Bug hunt 11-25 D3 and D2 (the hunt plan's PR-D): two WASI
// file calls did not give Linux's result. fd_pwrite on an O_APPEND fd wrote
// at the offset, where Linux appends, and both set-times calls returned
// success for a path that does not resolve, a bad dirfd and a bad fd, and
// on a read-only or shut-down filesystem, where Linux's utimensat and
// futimens (do_utimes) give the write paths' EROFS and EIO.
//
// The guest (testdata/linuxfs) goes through the wasip1 os package
// (os.Chtimes), syscall.Pwrite, and raw path_filestat_set_times and
// fd_filestat_set_times imports. Each row runs in four filesystem states:
// plain, read-only, shut down, and both at once.
//
// Rows, by the conjunct each side of:
//
//	pwrite on an append fd:  appends at off 0, 2, 3, 5 while the file is 3, 4, 5, 6 bytes long
//	                         (all below the size); pos stays 3
//	pwrite on a fresh append fd: appends at off size-1, size, size+1, size+10 (read before
//	                         each call), no hole; pos stays 3
//	pwrite on a plain fd:    writes at off 0, 2, 3, 5 (a hole one past the end); pos stays 3
//	write on an append fd:   appends, pos moves to the new end (8)
//	write on a plain fd:     writes at pos 3, pos moves to 4
//	set-times, the target:   a file 0, a missing path ENOENT, through a file ENOTDIR,
//	                         a file for a dirfd ENOTDIR, an unknown dirfd EBADF,
//	                         a file fd 0, the preopen 0, an unknown fd EBADF
//	set-times, the state:   plain 0, read-only EROFS, shut down EIO, both EIO
//	                         (the dirfd and an fd's EBADF win over the state; on a
//	                         shut-down filesystem the path walk is not reached, so a
//	                         missing path and a path through a file are EIO, as
//	                         stat's and open's are; on a read-only one the walk comes
//	                         first, so ENOENT and ENOTDIR win over EROFS; a shut-down
//	                         filesystem is EIO before it is EROFS, as disk roErr is)
func TestWasiFsLinuxResults(t *testing.T) {
	wasm := linuxFsGuest(t)
	const (
		linuxFsPlain = `0 FAULT write=ok chtimes=ok chtimes-missing=ENOENT chtimes-nodir=ENOTDIR raw-dir=ok raw-filedir=ENOTDIR raw-baddir=EBADF fd=ok fd-dir=ok fd-bad=EBADF`
		linuxFsRofs  = `0 FAULT write=EROFS chtimes=EROFS chtimes-missing=ENOENT chtimes-nodir=ENOTDIR raw-dir=EROFS raw-filedir=ENOTDIR raw-baddir=EBADF fd=EROFS fd-dir=EROFS fd-bad=EBADF`
		linuxFsEio   = `0 FAULT write=EIO chtimes=EIO chtimes-missing=EIO chtimes-nodir=EIO raw-dir=EIO raw-filedir=ENOTDIR raw-baddir=EBADF fd=EIO fd-dir=EIO fd-bad=EBADF`
	)
	for _, tc := range []struct {
		name  string
		mode  disk.Mode
		p     *Plan
		fault string // the guest's FAULT line in this state
		trace string // the line os.Chtimes's error traces (it passes "f", not "/f"), "" for none
	}{
		{name: "plain", mode: disk.Mode{FS: disk.FSPosix}, fault: linuxFsPlain},
		{
			name:  "read-only",
			mode:  disk.Mode{FS: disk.FSExt4},
			p:     onePlan(FaultEvent{At: ms(200), Kind: FFSReadonly, Nodes: []int{0}}),
			fault: linuxFsRofs,
			trace: "disk: EROFS utimes f\n",
		},
		{
			name:  "shutdown",
			mode:  disk.Mode{FS: disk.FSXFS},
			p:     onePlan(FaultEvent{At: ms(200), Kind: FFSShutdown, Nodes: []int{0}}),
			fault: linuxFsEio,
			trace: "disk: EIO utimes f\n",
		},
		{
			name: "read-only-and-shutdown",
			mode: disk.Mode{FS: disk.FSPosix},
			p: onePlan(FaultEvent{At: ms(200), Kind: FFSReadonly, Nodes: []int{0}},
				FaultEvent{At: ms(250), Kind: FFSShutdown, Nodes: []int{0}}),
			fault: linuxFsEio,
			trace: "disk: EIO utimes f\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := Run(wasm, Config{RunSpec: RunSpec{Seed: 5, Nodes: 1, StopAt: time.Second, Net: DefaultNet(), Disk: tc.mode, Plan: tc.p}})
			if err != nil {
				t.Fatal(err)
			}
			want := append(append([]string(nil), linuxFsPwrite...), tc.fault)
			got := linuxFsLines(r.Trace)
			if len(got) != len(want) {
				t.Fatalf("guest output is %d lines, want %d (got %q):\n%s", len(got), len(want), got, r.Trace)
			}
			for i, w := range want {
				if got[i] != w {
					t.Errorf("line %d:\n got %s\nwant %s", i, got[i], w)
				}
			}
			if tc.trace != "" && !strings.Contains(string(r.Trace), tc.trace) {
				t.Errorf("trace lacks %q", tc.trace)
			}
		})
	}
}
