// Command fsgaps is a test guest for host TestWasiFsGapsLinuxResults: it
// prints what the symlink, readlink, lookup-flags, set-times calls and the
// two fd directories return, to compare with Linux.
//
// Symlinks and raw calls, because Go's os package cannot reach every case:
// it never passes O_NOFOLLOW (syscall.Open maps it to the absence of
// LOOKUP_SYMLINK_FOLLOW only when the caller asks), and it fills a
// UTIME_OMIT time from a Stat instead of passing a _NOW flag. Each row is
// one line; the errno names are WASI's. The files: /f ("abc"), /d (a
// directory), the links /l -> f, /l2 -> l (a link to a link), /ld -> d (a
// link to a directory) and the self-loop /loop -> loop.
//
//	SYM ok=ok eexist=EEXIST empty=ENOENT
//	READLINK l=ok v=f l2=ok v=l file=EINVAL missing=ENOENT
//	TRUNC n=64 fit=true past=true
//	LSTAT l type=7 size=1
//	STAT l type=4 size=3
//	OPEN nofollow=ELOOP follow=ok content="abc" excl=EEXIST loop=ELOOP dircomp=ok dircontent="abc" dir=ok
//	TIMES explicit=ok readback=100,200 now=ok nowkept=true badpair=EINVAL badpairm=EINVAL badbit=EINVAL noflags=ok fd=ok fdreadback=300,400 zero=ok zreadback=0,0 writecleared=true
//	LINKTIMES set=ok lstat type=7 size=1 atim=700 mtim=800
//	DIR l=link
//
// Then, after 400 ms of virtual time (by then the plan's fault of the
// state has fired), the two fd directories of the fs-gaps PR 3 — process
// state, so the listing answers in every state, and the reopened file's
// read and its stat keep the disk's errors — one symlink and the two reads
// on the state, and the reopen's access mode, poll and fork rows:
//
//	DEVFD open=ok zero=true fdf=true own=true sorted=true proc=ok same=true closed=true type=link dstat=ok ddir=true
//	DEVFD2 reopen=ok first="wxyz" rest="yz" stat=ok size=4
//	DEVFD3 poll=ok n=2 dready=true dread=ok
//	DEVFD4 prd="ab" pwr=EBADF prw="cd" prr=EBADF nop=ok nwr=3 dwrite=EISDIR drdw=EISDIR dreopen=ok dfstat=dir dfilestat=dir dpstat=dir s0=ok s1=ok s2=ok sw=4
//	DEVFD5 rr1=4 rr2=4
//	STATE sym=ok readlink=ok lstat=ok
//
// DEVFD3 and DEVFD4 are process state like the rows above them: a poll of
// the held directory fd is ready at once (next to the held file fd), the
// listing read through the held fd answers, a reopen takes the NEW open's
// access mode (a read-only open of the pipe's write end reads it, a
// write-only open of an O_RDONLY null fd writes), a write-asked reopen of
// the directory fd is EISDIR, its stat reads directory in all three stat
// forms, and the main process's 0, 1 and 2 reopen (a write through each
// output spelling's reopen lands in the traced output: the four vio and vie
// lines next to the DEVFD4 row), as does a reopen of such a reopen, with
// every iovec of a two-iovec write (DEVFD5, the vrr and vre lines). The
// held directory fd stays open
// across the 400 ms sleep, which is where a branch point lands, so the
// forked run of TestDevFdForkCarriesDir reads it from the clone.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"syscall"
	"time"
	"unsafe"
)

// The raw imports, in the parameter order Go's wasip1 syscall layer passes
// them (fs_wasip1.go): a symlink call takes the target first, then the link
// and its dirfd.

//go:wasmimport wasi_snapshot_preview1 path_symlink
func pathSymlink(target *byte, targetLen uint32, fd int32, link *byte, linkLen uint32) uint32

//go:wasmimport wasi_snapshot_preview1 path_readlink
func pathReadlink(fd int32, path *byte, pathLen uint32, buf *byte, bufLen uint32, nwritten *uint32) uint32

//go:wasmimport wasi_snapshot_preview1 path_open
func pathOpen(fd int32, dirflags uint32, path *byte, pathLen uint32, oflags uint32, rightsBase uint64, rightsInheriting uint64, fdflags uint32, opened *int32) uint32

//go:wasmimport wasi_snapshot_preview1 path_filestat_get
func pathFilestatGet(fd int32, flags uint32, path *byte, pathLen uint32, buf *byte) uint32

//go:wasmimport wasi_snapshot_preview1 path_filestat_set_times
func pathSetTimes(fd int32, flags uint32, path *byte, pathLen uint32, atim, mtim int64, fstflags uint32) uint32

//go:wasmimport wasi_snapshot_preview1 fd_filestat_set_times
func fdSetTimes(fd int32, atim, mtim int64, fstflags uint32) uint32

//go:wasmimport wasi_snapshot_preview1 fd_fdstat_get
func fdFdstatGet(fd int32, buf *byte) uint32

//go:wasmimport wasi_snapshot_preview1 fd_filestat_get
func fdFilestatGet(fd int32, buf *byte) uint32

//go:wasmimport wasi_snapshot_preview1 poll_oneoff
func pollOneoff(in, out *byte, nsubs uint32, nevents *uint32) uint32

//go:wasmimport wasi_snapshot_preview1 fd_write
func fdWrite(fd int32, iovs *uint32, iovsLen uint32, nwritten *uint32) uint32

// The call's linear-memory buffers: linear memory does not move, so the
// addresses stay valid for the call. targetBuf and linkBuf are separate
// because one symlink call passes both. truncBuf is twice a readlink
// buffer: the truncation row passes 64 as the buffer's length and watches
// the half past it.
var (
	targetBuf [64]byte
	linkBuf   [64]byte
	pathBuf   [64]byte
	readBuf   [64]byte
	statBuf   [64]byte
	truncBuf  [128]byte
)

// WASI constants the raw calls need (fs_wasip1.go): the lookup flag, the
// oflags, the fstflags and a read open's rights.
const (
	followFlag  = 1 << 0
	oflagDir    = 1 << 1
	oflagExcl   = 1 << 2
	oflagCreate = 1 << 0
	setAtim     = 1 << 0
	setAtimNow  = 1 << 1
	setMtim     = 1 << 2
	setMtimNow  = 1 << 3
	rightRead   = 1 << 1
	rightWrite  = 1 << 6
	filetypeDIR = 3
)

// eno names a raw call's errno, as the errno names the test pins.
func eno(e uint32) string {
	if e == 0 {
		return "ok"
	}
	for _, n := range []struct {
		e uint32
		s string
	}{{8, "EBADF"}, {20, "EEXIST"}, {28, "EINVAL"}, {29, "EIO"}, {31, "EISDIR"}, {32, "ELOOP"}, {44, "ENOENT"}, {54, "ENOTDIR"}, {69, "EROFS"}} {
		if e == n.e {
			return n.s
		}
	}
	return fmt.Sprintf("errno%d", e)
}

// withBuf copies p into one of the call's buffers and returns its address
// and length.
func withBuf(p string, b []byte) (*byte, uint32) {
	copy(b, p)
	return &b[0], uint32(len(p))
}

// rawSymlink is path_symlink(target, link) on the preopen.
func rawSymlink(target, link string) uint32 {
	tp, tn := withBuf(target, targetBuf[:])
	lp, ln := withBuf(link, linkBuf[:])
	return pathSymlink(tp, tn, 3, lp, ln)
}

// rawReadlink is path_readlink of p with the guest's 64-byte buffer; it
// returns the errno and the target as stored.
func rawReadlink(p string) (uint32, string) {
	pp, pn := withBuf(p, pathBuf[:])
	var n uint32
	e := pathReadlink(3, pp, pn, &readBuf[0], uint32(len(readBuf)), &n)
	return e, string(readBuf[:n])
}

// rawReadlinkTrunc is path_readlink of p into b with the buffer length
// blen (b itself may be longer: the truncation row watches the bytes past
// it); it returns the errno and the count the call reports having written.
func rawReadlinkTrunc(p string, b []byte, blen uint32) (uint32, uint32) {
	pp, pn := withBuf(p, pathBuf[:])
	var n uint32
	e := pathReadlink(3, pp, pn, &b[0], blen, &n)
	return e, n
}

// rawOpen is path_open of p with dirflags and oflags and read|write rights;
// it returns the errno and the fd (-1 on an error).
func rawOpen(p string, dirflags, oflags uint32) (uint32, int32) {
	return rawOpenRights(p, dirflags, oflags, rightRead|rightWrite)
}

// rawOpenRights is path_open of p with the given rights, so a reopen row
// can ask one access mode of the new open.
func rawOpenRights(p string, dirflags, oflags, rights uint32) (uint32, int32) {
	pp, pn := withBuf(p, pathBuf[:])
	var fd int32 = -1
	e := pathOpen(3, dirflags, pp, pn, oflags, uint64(rights), uint64(rights), 0, &fd)
	return e, fd
}

// rawRW is fd_read or fd_write of fd through syscall, as readThrough does.
var rr1Buf, rr2Buf [8]byte

// rawWritev is one fd_write of fd with two iovecs, a then b: the shape
// that tells a write serving every iovec from one serving the first.
func rawWritev(fd int32, a, b string) (int, uint32) {
	copy(rr1Buf[:], a)
	copy(rr2Buf[:], b)
	iov := [4]uint32{
		uint32(uintptr(unsafe.Pointer(&rr1Buf[0]))), uint32(len(a)),
		uint32(uintptr(unsafe.Pointer(&rr2Buf[0]))), uint32(len(b)),
	}
	var n uint32
	if e := fdWrite(fd, &iov[0], 2, &n); e != 0 {
		return -1, e
	}
	return int(n), 0
}

// reopenTwice opens dev/fd/<std> for writing, reopens that fd through
// proc/self/fd/<fd>, writes a and b through the second in one two-iovec
// write and closes both: the write's count, or the first errno's name.
func reopenTwice(std int, a, b string) string {
	e1, w1 := rawOpenRights("dev/fd/"+strconv.Itoa(std), 0, 0, rightWrite)
	if e1 != 0 {
		return "open1=" + eno(e1)
	}
	defer syscall.Close(int(w1))
	e2, w2 := rawOpenRights("proc/self/fd/"+strconv.Itoa(int(w1)), 0, 0, rightWrite)
	if e2 != 0 {
		return "open2=" + eno(e2)
	}
	defer syscall.Close(int(w2))
	n, e := rawWritev(w2, a, b)
	if e != 0 {
		return "write=" + eno(e)
	}
	return strconv.Itoa(n)
}

// sysFd is f's fd, read through SyscallConn: File.Fd would first put a
// non-blocking file (os.Pipe's ends) into blocking mode.
func sysFd(f *os.File) int32 {
	rc, err := f.SyscallConn()
	must(err)
	fd := int32(-1)
	must(rc.Control(func(u uintptr) { fd = int32(u) }))
	return fd
}

func rawRW(write bool, fd int32, b []byte) (int, uint32) {
	if write {
		n, err := syscall.Write(int(fd), b)
		if err != nil {
			return -1, enoErrno(err)
		}
		return n, 0
	}
	n, err := syscall.Read(int(fd), b)
	if err != nil {
		return -1, enoErrno(err)
	}
	return n, 0
}

// enoErrno names an errno's test spelling; the raw fds report errno values
// (EBADF 8, EISDIR 70) the os layer wraps as syscall.Errno.
func enoErrno(err error) uint32 {
	if e, ok := err.(syscall.Errno); ok {
		return uint32(e)
	}
	return 0
}

// rawFdstat is fd_fdstat_get of fd: the errno and the filetype.
func rawFdstat(fd int32) (uint32, byte) {
	clear(statBuf[:])
	e := fdFdstatGet(fd, &statBuf[0])
	return e, statBuf[0]
}

// rawFdFilestat is fd_filestat_get of fd: the errno and the filetype.
func rawFdFilestat(fd int32) (uint32, byte) {
	clear(statBuf[:])
	e := fdFilestatGet(fd, &statBuf[0])
	return e, statBuf[16]
}

// rawPoll is poll_oneoff over three subscriptions — a 50 ms relative clock,
// a read of fdA, a read of fdB — with one userdata per subscription; it
// returns the errno, the number of events and which of the three fired
// (the clock, fdA, fdB).
func rawPoll(fdA, fdB int32) (uint32, int, [3]bool) {
	var subs [3 * 48]byte
	var evs [3 * 32]byte
	setSub := func(i int, userdata uint64, tag byte, fd int32) {
		base := i * 48
		for j := 0; j < 8; j++ {
			subs[base+j] = byte(userdata >> (8 * j))
		}
		subs[base+8] = tag
		if tag == 0 {
			t := uint64(50e6) // 50 ms relative: the call answers even when no fd is ready
			for j := 0; j < 8; j++ {
				subs[base+24+j] = byte(t >> (8 * j))
			}
		} else {
			subs[base+16] = byte(fd)
			subs[base+17] = byte(fd >> 8)
			subs[base+18] = byte(fd >> 16)
			subs[base+19] = byte(fd >> 24)
		}
	}
	setSub(0, 1, 0, 0)
	setSub(1, 2, 1, fdA)
	setSub(2, 3, 1, fdB)
	var n uint32
	e := pollOneoff(&subs[0], &evs[0], 3, &n)
	var fired [3]bool
	for i := uint32(0); i < n && i < 3; i++ {
		u := uint64(evs[i*32]) | uint64(evs[i*32+1])<<8 | uint64(evs[i*32+2])<<16 | uint64(evs[i*32+3])<<24 |
			uint64(evs[i*32+4])<<32 | uint64(evs[i*32+5])<<40 | uint64(evs[i*32+6])<<48 | uint64(evs[i*32+7])<<56
		if u >= 1 && u <= 3 {
			fired[u-1] = true
		}
	}
	return e, int(n), fired
}

// rawGet is path_filestat_get of p with the lookup flags flags; it returns
// the errno and the filestat's filetype, size, atim and mtim fields.
func rawGet(p string, flags uint32) (uint32, byte, uint64, uint64, uint64) {
	pp, pn := withBuf(p, pathBuf[:])
	e := pathFilestatGet(3, flags, pp, pn, &statBuf[0])
	ft := statBuf[16]
	size := le64(statBuf[32:40])
	atim := le64(statBuf[40:48])
	mtim := le64(statBuf[48:56])
	clear(statBuf[:])
	return e, ft, size, atim, mtim
}

func le64(b []byte) uint64 {
	var v uint64
	for i := 7; i >= 0; i-- {
		v = v<<8 | uint64(b[i])
	}
	return v
}

// rawSetTimes is path_filestat_set_times of p on the preopen with the
// lookup flags flags.
func rawSetTimes(flags uint32, p string, atim, mtim int64, fstflags uint32) uint32 {
	pp, pn := withBuf(p, pathBuf[:])
	return pathSetTimes(3, flags, pp, pn, atim, mtim, fstflags)
}

func must(err error) {
	if err != nil {
		fmt.Println("ERR", err)
		os.Exit(1)
	}
}

// enoErr names an os error's errno, as eno names a raw call's.
func enoErr(err error) string {
	for _, e := range []struct {
		e error
		s string
	}{{syscall.EIO, "EIO"}, {syscall.ENOENT, "ENOENT"}, {syscall.EINVAL, "EINVAL"},
		{syscall.ENOTDIR, "ENOTDIR"}, {syscall.EBADF, "EBADF"}, {syscall.EISDIR, "EISDIR"}} {
		if errors.Is(err, e.e) {
			return e.s
		}
	}
	return err.Error()
}

// has says whether the listing names s.
func has(ns []string, s string) bool {
	for _, n := range ns {
		if n == s {
			return true
		}
	}
	return false
}

// sortedByNumber says whether the listing is fd numbers in ascending
// order, every one of them a number.
func sortedByNumber(ns []string) bool {
	for i := 1; i < len(ns); i++ {
		x, xa := strconv.Atoi(ns[i-1])
		y, ya := strconv.Atoi(ns[i])
		if xa != nil || ya != nil || x >= y {
			return false
		}
	}
	return len(ns) > 0
}

// devfdList opens the fd directory via and reads its listing: the errno
// name, the names in the order read, and the reading descriptor's own
// number (-1 when the open or the read failed).
func devfdList(via string) (string, []string, int) {
	d, err := os.Open(via)
	if err != nil {
		return enoErr(err), nil, -1
	}
	ns, err := d.Readdirnames(-1)
	if err != nil {
		d.Close()
		return enoErr(err), nil, -1
	}
	own := int(d.Fd())
	if err := d.Close(); err != nil {
		return enoErr(err), ns, own
	}
	return "ok", ns, own
}

// readThrough reads the first 8 bytes of an opened fd, as a plain read
// through the raw open of a link does.
func readThrough(fd int32) string {
	b := make([]byte, 8)
	n, err := syscall.Read(int(fd), b)
	must(err)
	must(syscall.Close(int(fd)))
	return string(b[:n])
}

func main() {
	must(os.WriteFile("/f", []byte("abc"), 0o644))
	must(os.Mkdir("/d", 0o755))
	must(os.WriteFile("/d/f", []byte("abc"), 0o644))

	// the symlink calls: create, over an existing name, empty target (an
	// empty target creates nothing, so there is no /e to clean up)
	e1 := eno(rawSymlink("f", "/l"))
	e2 := eno(rawSymlink("f", "/l"))
	e3 := eno(rawSymlink("", "/e"))
	fmt.Printf("SYM ok=%s eexist=%s empty=%s\n", e1, e2, e3)

	// the setup links: a link to a link, to a directory, a self-loop, and
	// one with a target longer than the readlink buffer
	long := make([]byte, 80)
	for i := range long {
		long[i] = 't'
	}
	for _, l := range [][2]string{{"l", "/l2"}, {"d", "/ld"}, {"loop", "/loop"}, {string(long), "/lt"}} {
		if e := rawSymlink(l[0], l[1]); e != 0 {
			must(fmt.Errorf("symlink %s %s: %s", l[0], l[1], eno(e)))
		}
	}

	// readlink: the link, a link to a link, a regular file, a missing path
	el, vl := rawReadlink("/l")
	el2, vl2 := rawReadlink("/l2")
	ef, _ := rawReadlink("/f")
	em, _ := rawReadlink("/nope")
	fmt.Printf("READLINK l=%s v=%s l2=%s v=%s file=%s missing=%s\n", eno(el), vl, eno(el2), vl2, eno(ef), eno(em))

	// readlink into a buffer shorter than the target (64 of the 80-byte
	// /lt): the host truncates to the buffer, writes no byte past it and
	// returns the written length, as readlink(2) does, so os.Readlink's
	// grow loop converges
	for i := range truncBuf {
		truncBuf[i] = 0xAA
	}
	_, tn := rawReadlinkTrunc("/lt", truncBuf[:], 64)
	fit := true
	for _, c := range truncBuf[:64] {
		if c != 't' {
			fit = false
		}
	}
	past := true
	for _, c := range truncBuf[64:] {
		if c != 0xAA {
			past = false
		}
	}
	fmt.Printf("TRUNC n=%d fit=%v past=%v\n", tn, fit, past)

	// lstat and stat of the link: the lookup flags choose the link or its
	// target; a link's size is its target's length
	_, ft, size, _, _ := rawGet("/l", 0)
	_, ft2, size2, _, _ := rawGet("/l", followFlag)
	fmt.Printf("LSTAT l type=%d size=%d\nSTAT l type=%d size=%d\n", ft, size, ft2, size2)

	// the opens: O_NOFOLLOW on the link, the follow, O_CREAT|O_EXCL on it,
	// the loop, the link as a directory component (followed: it is not the
	// last), and the link to the directory as a directory
	enf, _ := rawOpen("/l", 0, 0)
	efo, fdo := rawOpen("/l", followFlag, 0)
	var content string
	if efo == 0 {
		content = readThrough(fdo)
	}
	eexcl, _ := rawOpen("/l", followFlag, oflagCreate|oflagExcl)
	eloop, _ := rawOpen("/loop", followFlag, 0)
	edc, fddc := rawOpen("/ld/f", 0, 0)
	var dircontent string
	if edc == 0 {
		dircontent = readThrough(fddc)
	}
	edir, _ := rawOpen("/ld", followFlag, oflagDir)
	fmt.Printf("OPEN nofollow=%s follow=%s content=%q excl=%s loop=%s dircomp=%s dircontent=%q dir=%s\n",
		eno(enf), eno(efo), content, eno(eexcl), eno(eloop), eno(edc), dircontent, eno(edir))

	// the set-times calls on /f: explicit values read back; a _NOW flag
	// keeps the time it stored while the clock moves on (the sleep); both
	// flags of a pair at once, either pair, and a bit outside the four, is
	// EINVAL; no flag at all stores nothing; the fd form stores through
	// the fd; an explicit epoch 0 reads back as 0, not the clock; a write
	// after a set clears the stored pair
	eex := rawSetTimes(followFlag, "/f", 100, 200, setAtim|setMtim)
	_, _, _, rat, rmt := rawGet("/f", followFlag)
	t1 := time.Now()
	enow := rawSetTimes(followFlag, "/f", 0, 0, setAtimNow|setMtimNow)
	time.Sleep(50 * time.Millisecond)
	t2 := time.Now()
	_, _, _, nat, nmt := rawGet("/f", followFlag)
	nowkept := enow == 0 &&
		nat >= uint64(t1.UnixNano()) && nat < uint64(t2.UnixNano()) &&
		nmt >= uint64(t1.UnixNano()) && nmt < uint64(t2.UnixNano())
	ebadpair := eno(rawSetTimes(followFlag, "/f", 0, 0, setAtim|setAtimNow))
	ebadpairm := eno(rawSetTimes(followFlag, "/f", 0, 0, setMtim|setMtimNow))
	ebadbit := eno(rawSetTimes(followFlag, "/f", 0, 0, 1<<4))
	enoflags := eno(rawSetTimes(followFlag, "/f", 0, 0, 0))
	fd, ferr := os.OpenFile("/f", os.O_RDWR, 0)
	must(ferr)
	efd := eno(fdSetTimes(int32(fd.Fd()), 300, 400, setAtim|setMtim))
	_, _, _, fat, fmt2 := rawGet("/f", followFlag)
	ezero := rawSetTimes(followFlag, "/f", 0, 0, setAtim|setMtim)
	_, _, _, zat, zmt := rawGet("/f", followFlag)
	fut := time.Now().UnixNano() + 60e9 // one virtual minute ahead
	efut := rawSetTimes(followFlag, "/f", fut, fut, setAtim|setMtim)
	_, werr := fd.Write([]byte("z"))
	must(werr)
	_, _, _, wmt, _ := rawGet("/f", followFlag)
	writecleared := efut == 0 && wmt < uint64(fut)
	fmt.Printf("TIMES explicit=%s readback=%d,%d now=%s nowkept=%v badpair=%s badpairm=%s badbit=%s noflags=%s fd=%s fdreadback=%d,%d zero=%s zreadback=%d,%d writecleared=%v\n",
		eno(eex), rat, rmt, eno(enow), nowkept, ebadpair, ebadpairm, ebadbit, enoflags, efd, fat, fmt2, eno(ezero), zat, zmt, writecleared)
	must(fd.Close())

	// a set-times without the follow flag acts on the link itself, and
	// lstat reads the link's own times back
	elnk := rawSetTimes(0, "/l", 700, 800, setAtim|setMtim)
	_, lft, lsize, lat, lmt := rawGet("/l", 0)
	fmt.Printf("LINKTIMES set=%s lstat type=%d size=%d atim=%d mtim=%d\n", eno(elnk), lft, lsize, lat, lmt)

	// fd_readdir reports the link's kind, so os.ReadDir and WalkDir read a
	// link as ModeSymlink
	ents, derr := os.ReadDir("/")
	if derr != nil {
		must(derr)
	}
	ltype := "absent"
	for _, de := range ents {
		if de.Name() == "l" {
			if de.Type()&os.ModeSymlink != 0 {
				ltype = "link"
			} else {
				ltype = "reg"
			}
		}
	}
	fmt.Printf("DIR l=%s\n", ltype)

	// the fd directories' setup (PR 3): /fdf ("wxyz"), opened and read two
	// bytes from, so the reopen row shows the reopen's own offset 0 against
	// the hold's offset 2. The write and the read land before the state
	// sleep, so they work in every filesystem state.
	must(os.WriteFile("/fdf", []byte("wxyz"), 0o644))
	hold, herr := os.Open("/fdf")
	if herr != nil {
		must(herr)
	}
	hb := make([]byte, 2)
	if hn, err := hold.Read(hb); err != nil || hn != 2 || string(hb) != "wx" {
		must(fmt.Errorf("read /fdf: %q, %v", hb, err))
	}
	// the held fd directory: opened before the 400 ms sleep, which is where
	// a branch point lands, so the forked run of TestDevFdForkCarriesDir
	// finds it in the clone and the poll and read rows answer through it
	dhold, dholdErr := os.Open("/dev/fd")
	if dholdErr != nil {
		must(dholdErr)
	}

	// past the 400 ms, where the plan's filesystem fault has fired: the two
	// fd directories are process state, so the listing answers in every
	// filesystem state, and the reopened file's read and its stat keep the
	// disk's errors; then a symlink (a write op) and the two reads on the
	// state
	time.Sleep(400 * time.Millisecond)

	// the listing through each spelling: one name per open descriptor, "0",
	// "1" and "2" first, then the table's numbers in fd order, the reading
	// descriptor's own fd included, the same count through /proc/self/fd,
	// and a descriptor closed after the listing's directory was opened gone
	// from it — the names are computed at the read, not captured at the
	// open. Natively Linux's /proc/self/fd holds exactly that (proc(5)),
	// /dev/fd is a symlink to it, and each dirent is a link.
	eL, names, own := devfdList("/dev/fd")
	eP, pnames, _ := devfdList("/proc/self/fd")
	zero := has(names, "0") && has(names, "1") && has(names, "2")
	fdf := has(names, strconv.Itoa(int(hold.Fd())))
	ownOK := own >= 0 && has(names, strconv.Itoa(own))
	sorted := sortedByNumber(names)
	same := eL == "ok" && eP == "ok" && len(names) == len(pnames)
	closed := false
	if gone, gerr := os.Open("/dev/fd"); gerr == nil {
		if gd, gerr2 := os.Open("/dev/fd"); gerr2 == nil {
			gnum := int(gone.Fd())
			if err := gone.Close(); err == nil {
				gns, gerr3 := gd.Readdirnames(-1)
				closed = gerr3 == nil && !has(gns, strconv.Itoa(gnum))
			} else {
				must(err)
			}
			must(gd.Close())
		} else {
			must(gerr2)
		}
	} else {
		must(gerr)
	}
	dtype := "absent"
	if ents, err := os.ReadDir("/dev/fd"); err == nil {
		for _, de := range ents {
			if de.Name() == strconv.Itoa(int(hold.Fd())) {
				if de.Type()&os.ModeSymlink != 0 {
					dtype = "link"
				} else {
					dtype = "other"
				}
			}
		}
	}
	dstat, ddir := "ok", false
	if fi, err := os.Stat("/dev/fd"); err != nil {
		dstat = enoErr(err)
	} else {
		ddir = fi.IsDir()
	}
	fmt.Printf("DEVFD open=%s zero=%v fdf=%v own=%v sorted=%v proc=%s same=%v closed=%v type=%s dstat=%s ddir=%v\n",
		eL, zero, fdf, ownOK, sorted, eP, same, closed, dtype, dstat, ddir)

	// the reopen: an open of /dev/fd/N answers fd N with a new description
	// on the same file at offset 0 — Linux reopens the magic link's target,
	// it does not dup, so the hold's own offset does not move and its next
	// read continues at 2. The reopen's read and the path's stat keep the
	// disk's errors: EIO on a shut-down filesystem, the file itself on a
	// read-only one.
	eR, first, rest, statv, sizev := "ok", "", "", "ok", int64(0)
	rp, rerr := os.Open(fmt.Sprintf("/dev/fd/%d", hold.Fd()))
	if rerr != nil {
		eR = enoErr(rerr)
	} else {
		b1, err1 := io.ReadAll(rp)
		if err1 != nil {
			first = enoErr(err1)
		} else {
			first = string(b1)
		}
		must(rp.Close())
	}
	rb := make([]byte, 8)
	if rn, err := hold.Read(rb); err != nil {
		rest = enoErr(err)
	} else {
		rest = string(rb[:rn])
	}
	if fi, err := os.Stat(fmt.Sprintf("/dev/fd/%d", hold.Fd())); err != nil {
		statv = enoErr(err)
	} else {
		sizev = fi.Size()
	}
	fmt.Printf("DEVFD2 reopen=%s first=%q rest=%q stat=%s size=%d\n", eR, first, rest, statv, sizev)

	// poll of every fd the table holds beside the preopen: the file fd and
	// the directory fd are both ready at once (Linux: poll of a directory
	// fd answers immediately), so the call answers at once with two events
	// and no clock event; the 50 ms clock subscription only bounds the call
	// when a subscription is not ready. The listing read through the held
	// directory fd answers after it.
	ep, pn2, fired := rawPoll(int32(hold.Fd()), int32(dhold.Fd()))
	dready := fired[2]
	dread := "ok"
	if _, rerr := dhold.Readdirnames(-1); rerr != nil {
		dread = enoErr(rerr)
	}
	fmt.Printf("DEVFD3 poll=%s n=%d dready=%v dread=%s\n", eno(ep), pn2, dready, dread)

	// the reopen's access mode is the NEW open's, as the kernel 6.18 probe
	// answers: an O_RDONLY open of the pipe's write end reads it (prd) and
	// its write is EBADF (pwr), an O_WRONLY open of the read end writes the
	// same pipe (prw, read back through the first reopen), a read of that
	// one is EBADF (prr); an O_WRONLY open of an O_RDONLY null fd writes
	// (nop, nwr); a write-asked reopen of the directory fd is EISDIR in the
	// write-only and read-write forms (dwrite, drdw) and a read-only one
	// reopens (dreopen); the held directory fd stats as a directory in the
	// fdstat, filestat and path forms (dfstat, dfilestat, dpstat); and the
	// main process's 0, 1 and 2 reopen, the write through the fd 1 reopen
	// landing in the traced output (s0, s1, s2, sw).
	prd, pwr, prw, prr := "open", "-", "-", "-"
	// the raw calls name the path as the os layer passes it to path_open:
	// relative to the preopen, no leading slash (WASI has no absolute paths;
	// Go's os layer maps a guest's "/dev/fd/N" onto the preopen by trimming
	// the slash, and the model serves the fd directories at that spelling)
	//
	// The pair is os.Pipe's, from the stdoverlay exec set this guest is
	// built with (host fsGapsGuest), not a raw mangosim.pipe import: that
	// import identifies the exec set (stdoverlay TestIdentifyUnique), so no
	// code outside the set may call it. sysFd takes each end's fd without
	// File.Fd's switch to blocking, so the ends stay non-blocking as os.Pipe
	// leaves them (a read of an empty end answers EAGAIN, never parks).
	rf, wf, perr := os.Pipe()
	must(perr)
	pr, pw := sysFd(rf), sysFd(wf)
	// rawRW answers (count, errno): the write must write both bytes and no
	// errno, as every other rawRW call site names them
	if wn, we := rawRW(true, pw, []byte("ab")); we != 0 || wn != 2 {
		must(fmt.Errorf("pipe write: %d %s", wn, eno(we)))
	}
	eor, rfd := rawOpenRights(fmt.Sprintf("dev/fd/%d", pw), 0, 0, rightRead)
	if eor == 0 {
		rwBuf := make([]byte, 8)
		rn, re := rawRW(false, rfd, rwBuf)
		prd = eno(re)
		if re == 0 {
			prd = fmt.Sprintf("%q", string(rwBuf[:rn]))
		}
		_, we2 := rawRW(true, rfd, []byte("x"))
		pwr = eno(we2)
		must(syscall.Close(int(rfd)))
	} else {
		prd = eno(eor)
	}
	eow, wfd := rawOpenRights(fmt.Sprintf("dev/fd/%d", pr), 0, 0, rightWrite)
	if eow == 0 {
		if _, we3 := rawRW(true, wfd, []byte("cd")); we3 != 0 {
			prw = eno(we3)
		} else {
			// the same pipe: the original read end reads what the
			// write-only reopen of it wrote
			cbuf := make([]byte, 8)
			cn, ce := rawRW(false, pr, cbuf)
			prw = eno(ce)
			if ce == 0 {
				prw = fmt.Sprintf("%q", string(cbuf[:cn]))
			}
		}
		_, re3 := rawRW(false, wfd, make([]byte, 8))
		prr = eno(re3)
		must(syscall.Close(int(wfd)))
	} else {
		prw, prr = eno(eow), eno(eow)
	}
	must(rf.Close())
	must(wf.Close())

	nop, nwr := "ok", 0
	nro, nerr := os.Open("/dev/null")
	if nerr != nil {
		must(nerr)
	}
	en, nfd := rawOpenRights(fmt.Sprintf("dev/fd/%d", nro.Fd()), 0, 0, rightWrite)
	if en == 0 {
		wn3, we4 := rawRW(true, nfd, []byte("xyz"))
		nwr = wn3
		if we4 != 0 {
			nwr = -1
			nop = eno(we4)
		}
		must(syscall.Close(int(nfd)))
	} else {
		nop = eno(en)
	}
	must(nro.Close())

	dhnum := int32(dhold.Fd())
	dhpath := fmt.Sprintf("dev/fd/%d", dhnum)
	edw, _ := rawOpenRights(dhpath, 0, 0, rightWrite)
	dwrite := eno(edw)
	edr, _ := rawOpenRights(dhpath, 0, 0, rightRead|rightWrite)
	drdw := eno(edr)
	edok, dfd := rawOpenRights(dhpath, 0, 0, rightRead)
	dreopen := eno(edok)
	if edok == 0 {
		must(syscall.Close(int(dfd)))
	}
	efs, ffs := rawFdstat(dhnum)
	dfstat := eno(efs)
	if efs == 0 {
		dfstat = "reg"
		if ffs == filetypeDIR {
			dfstat = "dir"
		}
	}
	efl, ffl := rawFdFilestat(dhnum)
	dfilestat := eno(efl)
	if efl == 0 {
		dfilestat = "reg"
		if ffl == filetypeDIR {
			dfilestat = "dir"
		}
	}
	epp, fpp, _, _, _ := rawGet(dhpath, followFlag)
	dpstat := eno(epp)
	if epp == 0 {
		dpstat = "reg"
		if fpp == filetypeDIR {
			dpstat = "dir"
		}
	}
	es0, s0fd := rawOpenRights("dev/fd/0", 0, 0, rightRead)
	s0 := eno(es0)
	if es0 == 0 {
		must(syscall.Close(int(s0fd)))
	}
	es1, s1fd := rawOpenRights("dev/fd/1", 0, 0, rightWrite)
	s1 := eno(es1)
	es2, s2fd := rawOpenRights("dev/fd/2", 0, 0, rightWrite)
	s2 := eno(es2)
	if es2 == 0 {
		must(syscall.Close(int(s2fd)))
	}
	sw := 0
	if es1 == 0 {
		wn4, we5 := rawRW(true, s1fd, []byte("vio\n"))
		sw = wn4
		if we5 != 0 {
			sw = -1
		}
		must(syscall.Close(int(s1fd)))
	}
	// a write through each output spelling's reopen lands where the write to
	// fd 1 or fd 2 lands: four lines in the traced output, "vio" through the
	// fd 1 spellings and "vie" through the fd 2 ones. The test pins those
	// guest-output rows: sw=4 alone pins nothing, a discarded write to the
	// null device answers 4 too.
	for _, sp := range []struct{ path, line string }{
		{"proc/self/fd/1", "vio\n"}, {"dev/fd/2", "vie\n"}, {"proc/self/fd/2", "vie\n"},
	} {
		es, sfd := rawOpenRights(sp.path, 0, 0, rightWrite)
		if es != 0 {
			must(fmt.Errorf("open %s: %s", sp.path, eno(es)))
		}
		if _, we := rawRW(true, sfd, []byte(sp.line)); we != 0 {
			must(fmt.Errorf("write %s: %s", sp.path, eno(we)))
		}
		must(syscall.Close(int(sfd)))
	}
	fmt.Printf("DEVFD4 prd=%s pwr=%s prw=%s prr=%s nop=%s nwr=%d dwrite=%s drdw=%s dreopen=%s dfstat=%s dfilestat=%s dpstat=%s s0=%s s1=%s s2=%s sw=%d\n",
		prd, pwr, prw, prr, nop, nwr, dwrite, drdw, dreopen, dfstat, dfilestat, dpstat, s0, s1, s2, sw)
	// DEVFD5: a reopen of a reopen of fd 1 (and of fd 2) writes the traced
	// output too, every iovec of one two-iovec write: "vrr" and "vre" land
	// as one guest-output row each (the test pins them), and each count is 4
	fmt.Printf("DEVFD5 rr1=%s rr2=%s\n", reopenTwice(1, "vrr", "\n"), reopenTwice(2, "vre", "\n"))

	es := rawSymlink("f", "/newl")
	er, _ := rawReadlink("/l")
	els, _, _, _, _ := rawGet("/l", 0)
	fmt.Printf("STATE sym=%s readlink=%s lstat=%s\n", eno(es), eno(er), eno(els))
}
