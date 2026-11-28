// Command linuxfs is a test guest for host TestWasiFsLinuxResults: it
// prints what the WASI file calls return, to compare with Linux.
//
// First, on a plain filesystem: pwrite and write through an O_APPEND fd
// and through a plain O_RDWR one. Each file is "abc" with its fd's position
// at 3; pwrite writes "Z" at offset 0, at 2 (one below the end), at 3 (the
// end) and at 5, then write writes "w", and each line carries the fd's
// position (fd_tell) and the file's content:
//
//	PWRITE-APPEND off=0 n=1 err=ok pos=3 content="abcZ"
//	WRITE-PLAIN err=ok pos=4 content="ZbZw\x00Z"
//
// Then pwrite through a fresh O_APPEND fd at an offset taken from the file's
// size at the moment of each call, size-1, size, size+1 and size+10 (the file
// grows by one byte per call, so a fixed offset is a different distance from
// the end each time). Linux appends at the end with no hole in each:
//
//	PWRITE-APPEND-REL d=10 off=16 size=6 n=1 err=ok pos=3 content="abcZZZZ"
//
// Then, after 400 ms of virtual time (by then a fault of the test's plan,
// if any, has fired), the two set-times calls: os.Chtimes
// (path_filestat_set_times, with the dirfd Go's wasip1 syscall layer
// passes) and raw imports, so that a file for a dirfd, a bad dirfd and a
// bad fd reach the host too. write is what a write returns in that state.
// /f is synced first, so it is there whatever the fault does:
//
//	FAULT write=ok chtimes=ok chtimes-missing=ENOENT chtimes-nodir=ENOTDIR raw-dir=ok raw-filedir=ENOTDIR raw-baddir=EBADF fd=ok fd-dir=ok fd-bad=EBADF
package main

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

//go:wasmimport wasi_snapshot_preview1 fd_filestat_set_times
func fdSetTimes(fd int32, atim, mtim int64, fstflags uint32) uint32

//go:wasmimport wasi_snapshot_preview1 path_filestat_set_times
func pathSetTimes(fd int32, flags uint32, path *byte, pathLen uint32, atim, mtim int64, fstflags uint32) uint32

// pathBuf is the path of a raw set-times call: linear memory does not move,
// so its address stays valid for the call.
var pathBuf [16]byte

// setTimes is the fstflags os.Chtimes passes: set atime and mtime.
const setTimes = 5

func res(err error) string {
	if err == nil {
		return "ok"
	}
	for _, e := range []struct {
		name string
		e    syscall.Errno
	}{{"EBADF", syscall.EBADF}, {"ENOENT", syscall.ENOENT}, {"ENOTDIR", syscall.ENOTDIR}, {"EROFS", syscall.EROFS}, {"EIO", syscall.EIO}} {
		if errors.Is(err, e.e) {
			return e.name
		}
	}
	return "other"
}

// eno names a raw call's errno.
func eno(e uint32) string {
	if e == 0 {
		return "ok"
	}
	return res(syscall.Errno(e))
}

func must(err error) {
	if err != nil {
		fmt.Println("ERR", err)
		os.Exit(1)
	}
}

func content(p string) string {
	b, err := os.ReadFile(p)
	must(err)
	return string(b)
}

// writeRows makes file "abc" through fd, so that the fd's position is 3,
// then writes "Z" with pwrite at each off, then "w" with write, printing
// the call's result, the fd's position and the file's content after each.
func writeRows(kind, file string, fd *os.File) {
	_, err := fd.Write([]byte("abc"))
	must(err)
	for _, off := range []int64{0, 2, 3, 5} {
		n, err := syscall.Pwrite(int(fd.Fd()), []byte("Z"), off)
		pos, perr := fd.Seek(0, 1) // fd_tell: a pwrite must not move it
		must(perr)
		fmt.Printf("PWRITE-%s off=%d n=%d err=%s pos=%d content=%q\n", kind, off, n, res(err), pos, content(file))
	}
	_, werr := fd.Write([]byte("w"))
	pos, perr := fd.Seek(0, 1)
	must(perr)
	fmt.Printf("WRITE-%s err=%s pos=%d content=%q\n", kind, res(werr), pos, content(file))
}

// appendRel makes file "abc" through an O_APPEND fd (position 3), then
// pwrites "Z" at the file's size plus each d, the size read just before the
// call, printing the offset, that size, the call's result, the fd's position
// and the content (a hole would show as \x00).
func appendRel(file string) {
	fd, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	must(err)
	_, err = fd.Write([]byte("abc"))
	must(err)
	for _, d := range []int64{-1, 0, 1, 10} {
		st, serr := os.Stat(file)
		must(serr)
		size := st.Size()
		n, err := syscall.Pwrite(int(fd.Fd()), []byte("Z"), size+d)
		pos, perr := fd.Seek(0, 1)
		must(perr)
		fmt.Printf("PWRITE-APPEND-REL d=%d off=%d size=%d n=%d err=%s pos=%d content=%q\n", d, size+d, size, n, res(err), pos, content(file))
	}
	fd.Close()
}

// rawSetTimes is path_filestat_set_times of p on the dirfd fd, called
// directly: os.Chtimes passes the dirfd Go's syscall layer picks, so a file
// for a dirfd or an unknown one reaches the host only this way.
func rawSetTimes(fd int32, p string) string {
	copy(pathBuf[:], p)
	return eno(pathSetTimes(fd, 0, &pathBuf[0], uint32(len(p)), 1e9, 1e9, setTimes))
}

func main() {
	a, err := os.OpenFile("/append", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	must(err)
	writeRows("APPEND", "/append", a)
	a.Close()
	appendRel("/append-rel")
	b, err := os.OpenFile("/plain", os.O_CREATE|os.O_RDWR, 0o644)
	must(err)
	writeRows("PLAIN", "/plain", b)
	b.Close()

	g, err := os.OpenFile("/f", os.O_CREATE|os.O_RDWR, 0o644)
	must(err)
	must(g.Sync()) // durable, so it is there whatever the fault does
	d, err := os.Open("/")
	must(err)
	must(d.Sync())
	d.Close()
	time.Sleep(400 * time.Millisecond)
	_, werr := syscall.Write(int(g.Fd()), []byte("x")) // what a write returns in this state
	at := time.Unix(1, 0)
	fmt.Printf("FAULT write=%s chtimes=%s chtimes-missing=%s chtimes-nodir=%s raw-dir=%s raw-filedir=%s raw-baddir=%s fd=%s fd-dir=%s fd-bad=%s\n",
		res(werr),
		res(os.Chtimes("/f", at, at)),
		res(os.Chtimes("/missing", at, at)),
		// through a file, twice over: not a directory
		res(os.Chtimes("/f/x/y", at, at)),
		// the path form on the preopen, on a file for a dirfd and on an unknown dirfd:
		rawSetTimes(3, "/f"),
		rawSetTimes(int32(g.Fd()), "/f"),
		rawSetTimes(999, "/f"),
		// the fd form on a file, a directory and an unknown fd:
		eno(fdSetTimes(int32(g.Fd()), 1e9, 1e9, setTimes)),
		eno(fdSetTimes(3, 1e9, 1e9, setTimes)),
		eno(fdSetTimes(999, 1e9, 1e9, setTimes)))
}
