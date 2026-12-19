package host

import (
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/stdoverlay"
)

var (
	fsGapsOnce sync.Once
	fsGapsWasm []byte
	fsGapsErr  error
)

// fsGapsGuest is the built testdata/fsgaps guest, with the stdoverlay exec
// set: its DEVFD4 pipe rows take the pair from os.Pipe, which only that set
// serves (mangosim.pipe identifies the set, so the guest may not import it
// itself: stdoverlay TestIdentifyUnique).
func fsGapsGuest(t *testing.T) []byte {
	t.Helper()
	fsGapsOnce.Do(func() { fsGapsWasm, fsGapsErr = buildSets("./testdata/fsgaps", stdoverlay.Exec) })
	if fsGapsErr != nil || fsGapsWasm == nil {
		t.Fatalf("testdata/fsgaps did not build: %v", fsGapsErr)
	}
	return fsGapsWasm
}

// fsGapsLines is the guest's output in the trace: every stdout line of
// incarnation 0 that starts one of its result rows, as "0 <line>", in order.
func fsGapsLines(tr []byte) []string {
	var out []string
	for _, l := range guestLines(tr) {
		rest, ok := strings.CutPrefix(l, "0 ")
		if !ok {
			continue
		}
		for _, p := range []string{"SYM ", "READLINK ", "TRUNC ", "LSTAT ", "STAT ", "OPEN ", "TIMES ", "LINKTIMES ", "DIR ", "DEVFD ", "DEVFD2 ", "DEVFD3 ", "DEVFD4 ", "DEVFD5 ", "STATE "} {
			if strings.HasPrefix(rest, p) {
				out = append(out, l)
				break
			}
		}
	}
	return out
}

// fsGapsCommon is the guest's rows before its final STATE row, the same in
// every filesystem state of TestWasiFsGapsLinuxResults (the faults fire at
// 200 ms, the guest reaches the STATE row after its 400 ms sleep).
var fsGapsCommon = []string{
	`0 SYM ok=ok eexist=EEXIST empty=ENOENT`,
	`0 READLINK l=ok v=f l2=ok v=l file=EINVAL missing=ENOENT`,
	`0 TRUNC n=64 fit=true past=true`,
	`0 LSTAT l type=7 size=1`,
	`0 STAT l type=4 size=3`,
	`0 OPEN nofollow=ELOOP follow=ok content="abc" excl=EEXIST loop=ELOOP dircomp=ok dircontent="abc" dir=ok`,
	`0 TIMES explicit=ok readback=100,200 now=ok nowkept=true badpair=EINVAL badpairm=EINVAL badbit=EINVAL noflags=ok fd=ok fdreadback=300,400 zero=ok zreadback=0,0 writecleared=true`,
	`0 LINKTIMES set=ok lstat type=7 size=1 atim=700 mtim=800`,
	`0 DIR l=link`,
}

// fsGapsDevFdReads is the DEVFD pair of rows in a filesystem state where
// reads still work (plain, read-only): the two fd directories are process
// state, so the listing answers as ever, and the reopened file's read and
// its stat answer from the disk — the reopen reads /fdf ("wxyz") from its
// own offset 0 while the hold's next read continues at its offset 2, and
// the path's stat gives the file's size.
var fsGapsDevFdReads = []string{
	`0 DEVFD open=ok zero=true fdf=true own=true sorted=true proc=ok same=true closed=true type=link dstat=ok ddir=true`,
	`0 DEVFD2 reopen=ok first="wxyz" rest="yz" stat=ok size=4`,
}

// fsGapsDevFdProcess is the DEVFD3, DEVFD4 and DEVFD5 rows, the same in every
// filesystem state — the fd kinds they answer for are process state, not
// disk. DEVFD3: a poll_oneoff over the held file fd and the held fd
// directory answers at once with both fds' events (a directory fd is always
// ready; the 50 ms clock subscription never fires) and the listing read
// through the held directory fd answers. DEVFD4: a reopen takes the NEW
// open's access mode, as Linux's kernel 6.18 probe answers — an O_RDONLY
// open of the pipe's write end reads "ab" and its write is EBADF, an
// O_WRONLY open of the read end writes the same pipe ("cd", read back
// through the first reopen), a read of that one is EBADF; an O_WRONLY open
// of an O_RDONLY null fd writes 3 bytes; a write-asked reopen of the
// directory fd is EISDIR in the write-only and read-write forms and a
// read-only one reopens; the held directory fd stats as a directory in the
// fdstat, filestat and path forms; and the main process's 0, 1 and 2
// reopen, a write through each output spelling's reopen landing in the
// traced output (the two vio and two vie guest-output rows the test pins).
// DEVFD5: a reopen (proc/self/fd/N) of the fd 1 and the fd 2 reopens
// writes 4 bytes in one two-iovec write, both iovecs landing in the traced
// output (one vrr and one vre row, pinned beside the vio ones).
var fsGapsDevFdProcess = []string{
	`0 DEVFD3 poll=ok n=2 dready=true dread=ok`,
	`0 DEVFD4 prd="ab" pwr=EBADF prw="cd" prr=EBADF nop=ok nwr=3 dwrite=EISDIR drdw=EISDIR dreopen=ok dfstat=dir dfilestat=dir dpstat=dir s0=ok s1=ok s2=ok sw=4`,
	`0 DEVFD5 rr1=4 rr2=4`,
}

// fsGapsDevFdShutdown is the same pair on a shut-down filesystem: the
// listing and the reopen's open answer as ever (they never touch the
// disk), and the reopened file's read and its stat keep the disk's EIO.
var fsGapsDevFdShutdown = []string{
	`0 DEVFD open=ok zero=true fdf=true own=true sorted=true proc=ok same=true closed=true type=link dstat=ok ddir=true`,
	`0 DEVFD2 reopen=ok first="EIO" rest="EIO" stat=EIO size=0`,
}

// The file calls the os package cannot reach alone: symlinks (path_symlink,
// path_readlink, its truncation to a shorter buffer, TRUNC), the lookup
// flags of path_filestat_get and path_open (Stat follows a link, Lstat and
// O_NOFOLLOW do not: ELOOP), the fstflags of the set-times calls (an
// explicit value reads back, epoch 0 included, a _NOW flag keeps the time
// it stored while the clock moves on, both flags of either pair at once and
// a bit outside the four are EINVAL, the fd form stores, a write after a
// set clears the pair), the dirent type of fd_readdir (DIR) and the two fd
// directories (DEVFD: the listing, its own fd, a closed fd gone from it,
// the dirent's link type, a stat of the directory, the reopen at offset 0).
// Each row runs in three filesystem states: plain, read-only (a symlink
// takes the write paths' EROFS, the reads still work, and the fd
// directories answer as ever) and shut down (every op EIO, the reads'
// walks included, before their ENOENT and EINVAL — the fd directories
// answer as ever, the reopened file's read and stat are EIO).
func TestWasiFsGapsLinuxResults(t *testing.T) {
	wasm := fsGapsGuest(t)
	for _, tc := range []struct {
		name  string
		p     *Plan
		devfd []string
		state string
	}{
		{name: "plain", devfd: fsGapsDevFdReads, state: `0 STATE sym=ok readlink=ok lstat=ok`},
		{
			name:  "read-only",
			p:     onePlan(FaultEvent{At: ms(200), Kind: FFSReadonly, Nodes: []int{0}}),
			devfd: fsGapsDevFdReads,
			state: `0 STATE sym=EROFS readlink=ok lstat=ok`,
		},
		{
			name:  "shutdown",
			p:     onePlan(FaultEvent{At: ms(200), Kind: FFSShutdown, Nodes: []int{0}}),
			devfd: fsGapsDevFdShutdown,
			state: `0 STATE sym=EIO readlink=EIO lstat=EIO`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := Run(wasm, Config{RunSpec: RunSpec{Seed: 5, Nodes: 1, StopAt: 2 * time.Second, Net: DefaultNet(), Disk: disk.Mode{FS: disk.FSPosix}, Plan: tc.p}})
			if err != nil {
				t.Fatal(err)
			}
			want := append(append(append(append([]string(nil), fsGapsCommon...), tc.devfd...), fsGapsDevFdProcess...), tc.state)
			got := fsGapsLines(r.Trace)
			if len(got) != len(want) {
				t.Fatalf("guest output is %d lines, want %d (got %q):\n%s", len(got), len(want), got, r.Trace)
			}
			for i, w := range want {
				if got[i] != w {
					t.Errorf("line %d:\n got %s\nwant %s", i, got[i], w)
				}
			}
			// A write through each output spelling's reopen lands where the
			// write to fd 1 or fd 2 lands: the trace carries the guest-output
			// rows, "vio" twice (the fd 1 spellings) and "vie" twice (the fd
			// 2 ones). sw=4 pins none of them: a discarded write to the null
			// device answers 4 too, so a reopen that lost traced, or a write
			// that skipped writeOut, would still pass the row above.
			// DEVFD5's reopen of a reopen lands there too, both iovecs of its
			// one write: one "vrr" row (fd 1) and one "vre" row (fd 2). A
			// reopen of a traced end that fell to the null device drops the
			// row, a write that served only the first iovec leaves "vrr"
			// unterminated (and its count 3).
			lines := guestLines(r.Trace)
			for _, w := range []struct {
				row  string
				want int
			}{{"0 vio", 2}, {"0 vie", 2}, {"0 vrr", 1}, {"0 vre", 1}} {
				n := 0
				for _, l := range lines {
					if l == w.row {
						n++
					}
				}
				if n != w.want {
					t.Errorf("the traced output holds %d %q rows, want %d:\n%s", n, w.row, w.want, r.Trace)
				}
			}
		})
	}
}

// TestDevFdForkCarriesDir: a fork's clone carries the synthetic fd
// directory entry, so the forked run polls and reads the directory it held
// open at the branch point. The guest opens /dev/fd before its 400 ms
// sleep; the branch point lands inside the sleep (a poll_oneoff wait,
// which a snapshot restores), when no pipe is open and the held directory
// fd is; the forked run's DEVFD3 row then answers through the clone. A
// clone without the d kind holds a hollow entry: its poll never fires the
// directory event and its read is EBADF.
func TestDevFdForkCarriesDir(t *testing.T) {
	wasm := fsGapsGuest(t)
	c := cfg(5, false, false)
	c.Fast = true
	c.Nodes = 1
	c.Branch = &Branch{At: 200 * time.Millisecond, Keep: true}
	c.Ctx = warmCtx(t, wasm, c, time.Minute)
	sn, err := TakeSnapshot(wasm, c)
	if err != nil {
		t.Fatal(err)
	}
	r, err := sn.Fork(0, nil)
	if err != nil {
		t.Fatal(err)
	}
	const want = `0 DEVFD3 poll=ok n=2 dready=true dread=ok`
	got := ""
	for _, l := range fsGapsLines(r.Trace) {
		if strings.HasPrefix(l, "0 DEVFD3 ") {
			got = l
		}
	}
	if got != want {
		t.Fatalf("the forked run's DEVFD3 row is %q, want %q\ntrace:\n%s", got, want, r.Trace)
	}
}
