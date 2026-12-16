// Command syscalltest is the X8 test guest (host/syscall_test.go): a wasip1
// program built with the stdoverlay "syscall" set. argv[1] picks the mode;
// results are "RESULT ..." lines on stdout.
//
//	flock       two goroutines contend on syscall.Flock(LOCK_EX) of one file
//	            (each through its own open file description), then a
//	            LOCK_EX|LOCK_NB attempt against a held lock sees
//	            EWOULDBLOCK, and a close releases it
//	statfs      calls syscall.Statfs and prints the error
//	unixrights  calls syscall.UnixRights and prints whether it is nil
//	stubs       statfs, then unixrights
//	linger      calls syscall.SetsockoptLinger and prints the error
//	rusage      calls syscall.Getrusage and prints the error
//	stubs2      the new constants (Linux values), linger, then rusage
//	rdev        syscall.Stat_t.Rdev of a file and a directory through
//	            os.Stat, os.Lstat and File.Stat, of a reused Stat_t whose
//	            Rdev the caller set (Linux overwrites it), and of the
//	            character devices: fd 1 (File.Stat and syscall.Fstat) and
//	            an opened /dev/null; os.Symlink fails (the disk has no
//	            symlinks)
//	rdevpipe    os.Pipe (needs the exec set's syscall_pipe), then a pipe's
//	            File.Stat and syscall.Fstat: no character device, Rdev 0
//	link        os.Link (path_link) cases, and a Pebble-style LinkOrCopy
//	errno       Errno.Error() text and errors.Is of a few errnos, then a
//	            write that the host fails with ENOSPC (run it with
//	            Disk.ENOSPCProb 1): the os.PathError's text and errors.Is
//	pagesize    os.Getpagesize and syscall.Getpagesize (Linux's 4096 with
//	            the set, wasm's 65536 without), then a 32 MiB allocation
//	            that grows linear memory
//	names       the names the set gained: O_NONBLOCK on a regular file (the
//	            open ignores it, as Linux's open(2) does), Access (existence
//	            and owner bits), Getpgrp (the caller's pid). NAMES_DIR is
//	            the directory of the probe files (default "/"), so
//	            TestSyscallNamesNative can run the same program natively.
//	mkfifo      syscall.Mkfifo, which the host refuses (nothing created)
package main

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

func main() {
	mode := "flock"
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}
	switch mode {
	case "flock":
		flock()
	case "statfs":
		statfs()
	case "unixrights":
		unixrights()
	case "stubs":
		statfs()
		unixrights()
	case "linger":
		linger()
	case "rusage":
		rusage()
	case "stubs2":
		res("consts SOL_SOCKET=%d SO_LINGER=%d RUSAGE_SELF=%d sizeof(Linger)=%d", syscall.SOL_SOCKET, syscall.SO_LINGER, syscall.RUSAGE_SELF, unsafe.Sizeof(syscall.Linger{}))
		linger()
		rusage()
	case "rdev":
		rdev()
	case "rdevpipe":
		rdevPipe()
	case "link":
		link()
	case "errno":
		errno()
	case "pagesize":
		res("pagesize os=%d syscall=%d", os.Getpagesize(), syscall.Getpagesize())
		b := make([]byte, 32<<20) // grows linear memory, by wasm's 64 KiB pages
		b[len(b)-1] = 1
		res("grew %d MiB", len(b)>>20)
	case "names":
		names()
	case "mkfifo":
		mkfifo()
	default:
		res("unknown mode %q", mode)
		os.Exit(2)
	}
}

// names runs the syscall set's O_NONBLOCK, Access and Getpgrp. The probe
// files live under NAMES_DIR (default "/", the simulated node's root), so a
// native run can use a directory it may write.
func names() {
	dir := os.Getenv("NAMES_DIR")
	if dir == "" {
		dir = "/"
	}
	dir += "/"
	must(os.WriteFile(dir+"f", []byte("payload"), 0o644))
	must(os.Mkdir(dir+"d", 0o755))
	// O_NONBLOCK on a regular file: Linux's open(2) ignores it there, and so
	// does the wasip1 open (it passes the flags it knows to WASI), so the
	// file opens, and reads and writes work as without the flag.
	f, err := os.OpenFile(dir+"f", os.O_RDWR|syscall.O_NONBLOCK, 0)
	res("names nonblock open err=%v", err)
	if err == nil {
		n, werr := f.Write([]byte("x"))
		b := make([]byte, 1)
		n2, rerr := f.ReadAt(b, 0)
		res("names nonblock write=%d(%v) readat=%d %q(%v)", n, werr, n2, b, rerr)
		f.Close()
	}
	fd, serr := syscall.Open(dir+"f", syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
	res("names nonblock syscallopen fd>0=%v err=%v", fd > 0, serr)
	if fd > 0 {
		syscall.Close(fd)
	}
	// Access: existence and owner bits. Both platforms report the owner rw
	// for a 0644 file and rwx for a 0755 directory, so X_OK on the file is
	// EACCES on both.
	acc := func(p string, mode uint32) string {
		err := syscall.Access(p, mode)
		if err == nil {
			return "ok"
		}
		for _, e := range []struct {
			n string
			v syscall.Errno
		}{{"eacces", syscall.EACCES}, {"enoent", syscall.ENOENT}, {"einval", syscall.EINVAL}} {
			if err == e.v {
				return e.n
			}
		}
		return "other:" + err.Error()
	}
	res("names access f r=%s w=%s x=%s", acc(dir+"f", rOK), acc(dir+"f", wOK), acc(dir+"f", xOK))
	res("names access d r=%s x=%s", acc(dir+"d", rOK), acc(dir+"d", xOK))
	res("names access missing=%s badmode=%s", acc(dir+"nope", fOK), acc(dir+"f", 8))
	res("names getpgrp==getpid %v", syscall.Getpgrp() == syscall.Getpid())
}

// mkfifo: the host refuses the call (nothing is created), so the error is
// ENOSYS and the name stays free.
func mkfifo() {
	err := syscall.Mkfifo("/fifo", 0o644)
	res("mkfifo err=%v enosys=%v", err, errors.Is(err, syscall.ENOSYS))
	_, serr := os.Stat("/fifo")
	res("mkfifo left nothing=%v", os.IsNotExist(serr))
}

func res(f string, a ...any) { fmt.Printf("RESULT "+f+"\n", a...) }

func statfs() {
	var st syscall.Statfs_t
	err := syscall.Statfs("/", &st)
	res("statfs err=%v enosys=%v", err, errors.Is(err, syscall.ENOSYS))
}

func unixrights() {
	b := syscall.UnixRights(1, 2)
	res("unixrights nil=%v", b == nil)
}

func linger() {
	l := syscall.Linger{Onoff: 1, Linger: 0}
	err := syscall.SetsockoptLinger(3, syscall.SOL_SOCKET, syscall.SO_LINGER, &l)
	res("linger err=%v enosys=%v", err, errors.Is(err, syscall.ENOSYS))
}

func rusage() {
	var ru syscall.Rusage
	err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	res("rusage err=%v enosys=%v", err, errors.Is(err, syscall.ENOSYS))
}

func rdev() {
	must(os.WriteFile("/f", []byte("x"), 0o644))
	must(os.Mkdir("/d", 0o755))
	// The simulated disk has no symlinks (path_symlink is a host stub), so
	// /l is never one: Symlink fails with ENOSYS and Lstat finds nothing.
	err := os.Symlink("/f", "/l")
	res("rdev symlink err=%v enosys=%v", err, errors.Is(err, syscall.ENOSYS))
	for _, p := range []string{"/f", "/d", "/l"} {
		res("rdev %s stat=%s lstat=%s", p, of(os.Stat(p)), of(os.Lstat(p)))
	}
	f, err := os.Open("/d")
	must(err)
	res("rdev fstat=%s", of(f.Stat()))
	f.Close()
	st := syscall.Stat_t{Rdev: 0x801}
	err = syscall.Stat("/f", &st)
	res("rdev reused err=%v rdev=%#x", err, st.Rdev)
	// Character devices: fd 1 and an opened /dev/null (the host's null
	// device) report Linux's /dev/null number, 1:3.
	fi, err := os.Stdout.Stat()
	res("rdev stdout chardev=%v rdev=%s", err == nil && fi.Mode()&os.ModeCharDevice != 0, of(fi, err))
	st = syscall.Stat_t{Rdev: 0x801}
	err = syscall.Fstat(1, &st)
	res("rdev fstat1 err=%v rdev=%#x", err, st.Rdev)
	n, err := os.Open("/dev/null")
	must(err)
	fi, err = n.Stat()
	res("rdev devnull chardev=%v rdev=%s", err == nil && fi.Mode()&os.ModeCharDevice != 0, of(fi, err))
	n.Close()
	res("rdev devnull path stat=%s", of(os.Stat("/dev/null")))
}

// of formats a file's Stat_t.Rdev as %#x, or the error text.
func of(fi os.FileInfo, err error) string {
	if err != nil {
		return err.Error()
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Sprintf("sys %T", fi.Sys())
	}
	return fmt.Sprintf("%#x", st.Rdev)
}

// rdevPipe: os.Pipe needs the exec set (syscall_pipe); a pipe is no
// character device, so File.Stat reports Rdev 0, and Fstat overwrites the
// caller's Rdev (0x801) with 0, as Linux always writes st_rdev.
func rdevPipe() {
	pr, pw, err := os.Pipe()
	res("rdevpipe pipe err=%v", err)
	if err != nil {
		return
	}
	defer pr.Close()
	defer pw.Close()
	fi, err := pr.Stat()
	res("rdevpipe stat chardev=%v rdev=%s", err == nil && fi.Mode()&os.ModeCharDevice != 0, of(fi, err))
	st := syscall.Stat_t{Rdev: 0x801}
	err = syscall.Fstat(int(pr.Fd()), &st)
	res("rdevpipe fstat err=%v rdev=%#x", err, st.Rdev)
}

func flock() {
	must(os.WriteFile("/lock", nil, 0o644))
	start := time.Now()
	var (
		mu    sync.Mutex
		order []string
		wg    sync.WaitGroup
	)
	for _, id := range []string{"A", "B"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			time.Sleep(time.Duration(rand.IntN(5)) * time.Millisecond)
			f, err := os.OpenFile("/lock", os.O_RDWR, 0)
			must(err)
			defer f.Close()
			must(syscall.Flock(int(f.Fd()), syscall.LOCK_EX))
			mu.Lock()
			order = append(order, id)
			mu.Unlock()
			// The holder keeps running (and is the other goroutine's
			// reason to wait) for 10 ms of virtual time.
			time.Sleep(10 * time.Millisecond)
			must(syscall.Flock(int(f.Fd()), syscall.LOCK_UN))
		}()
	}
	wg.Wait()
	// The second acquirer waited out the first one's hold: >= 10 ms in all.
	res("order %v waited=%v", order, time.Since(start) >= 10*time.Millisecond)

	a, err := os.OpenFile("/lock", os.O_RDWR, 0)
	must(err)
	b, err := os.OpenFile("/lock", os.O_RDWR, 0)
	must(err)
	must(syscall.Flock(int(a.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	err = syscall.Flock(int(b.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	res("nb err=%v ewouldblock=%v eagain=%v", err, err == syscall.EWOULDBLOCK, errors.Is(err, syscall.EAGAIN))
	err = syscall.Flock(int(b.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	res("sh-vs-ex err=%v", err)
	must(a.Close()) // closing the description releases its lock
	err = syscall.Flock(int(b.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	res("after close err=%v", err)
	must(syscall.Flock(int(b.Fd()), syscall.LOCK_UN))
	res("bad fd err=%v", syscall.Flock(99, syscall.LOCK_EX))
	// O_DIRECT is compile-only: the open ignores the flag.
	d, err := os.OpenFile("/lock", os.O_RDWR|syscall.O_DIRECT, 0)
	res("odirect err=%v", err)
	if d != nil {
		d.Close()
	}
}

// link: the disk has no hard links. os.Link fails without ending the
// guest: EXDEV (not a permission error) for a file or a directory, and the
// errors Linux checks first for a missing source, an existing target or a
// missing target directory.
func link() {
	must(os.WriteFile("/src", []byte("payload"), 0o644))
	must(os.Mkdir("/d", 0o755))
	kind := func(err error) string {
		return fmt.Sprintf("%v unsupported=%v perm=%v exist=%v notexist=%v", errors.Unwrap(err),
			errors.Is(err, errors.ErrUnsupported), os.IsPermission(err), os.IsExist(err), os.IsNotExist(err))
	}
	res("link file: %s", kind(os.Link("/src", "/dst")))
	_, err := os.Stat("/dst")
	res("link file left no target: %v", os.IsNotExist(err))
	res("link into dir: %s", kind(os.Link("/src", "/d/dst")))
	res("link missing src: %s", kind(os.Link("/nope", "/dst")))
	res("link existing dst: %s", kind(os.Link("/src", "/d")))
	res("link missing dst dir: %s", kind(os.Link("/src", "/nodir/dst")))
	res("link dst under file: %s", kind(os.Link("/src", "/src/dst")))
	res("link dir: %s", kind(os.Link("/d", "/d2")))
	// Pebble's vfs.LinkOrCopy: any error but exist, not-exist or
	// permission falls back to a copy.
	err = linkOrCopy("/src", "/copy")
	b, rerr := os.ReadFile("/copy")
	res("linkorcopy err=%v copy=%q readerr=%v", err, b, rerr)
}

func linkOrCopy(oldname, newname string) error {
	err := os.Link(oldname, newname)
	if err == nil {
		return nil
	}
	if os.IsExist(err) || os.IsNotExist(err) || os.IsPermission(err) {
		return err
	}
	b, err := os.ReadFile(oldname)
	if err != nil {
		return err
	}
	return os.WriteFile(newname, b, 0o644)
}

func errno() {
	for _, e := range []syscall.Errno{syscall.ENOSPC, syscall.EIO, syscall.EAGAIN, syscall.ENOSYS, errnoNotCapable, syscall.Errno(200)} {
		res("errno %d %q", int(e), e.Error())
	}
	res("is enoent=%v eexist=%v enotempty=%v eacces=%v eperm=%v enosys=%v enospc-exist=%v",
		errors.Is(syscall.ENOENT, os.ErrNotExist), errors.Is(syscall.EEXIST, os.ErrExist),
		errors.Is(syscall.ENOTEMPTY, os.ErrExist), errors.Is(syscall.EACCES, os.ErrPermission),
		errors.Is(syscall.EPERM, os.ErrPermission), errors.Is(syscall.ENOSYS, errors.ErrUnsupported),
		errors.Is(syscall.ENOSPC, os.ErrExist))
	err := os.WriteFile("/full", []byte("payload"), 0o644)
	var pe *os.PathError
	res("write err=%v pathError=%v op=%s enospc=%v", err, errors.As(err, &pe), pathOp(pe), errors.Is(err, syscall.ENOSPC))
}

func pathOp(pe *os.PathError) string {
	if pe == nil {
		return "-"
	}
	return pe.Op
}

func must(err error) {
	if err != nil {
		fmt.Println("ERR", err)
		os.Exit(1)
	}
}
