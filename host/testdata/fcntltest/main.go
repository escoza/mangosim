// Command fcntltest is the guest of host/fcntllock_test.go: fcntl(2) record
// locks through syscall.FcntlFlock, between a parent and its child processes.
// It uses only the standard library and prints the same RESULT lines on
// Linux and on mangosim (errors as their class), so TestFcntlLockNative can
// hold the expectations of TestFcntlLock to the real kernel. LOCK_DIR is the
// directory of the lock file (default "/").
//
// argv[1] "child" is the child side: child <op> <path>, where op is
//
//	<set|get><r|w|u>:<start>:<len>   one F_SETLK or F_GETLK on path, "-" for
//	                                 stdin, and the result on stdout
//	hold:<start>:<len>:<ms>          a write lock, "held" on stdout, then a
//	                                 sleep of ms milliseconds before exit
package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	if len(os.Args) == 4 && os.Args[1] == "child" {
		child(os.Args[2], os.Args[3])
		return
	}
	dir := os.Getenv("LOCK_DIR")
	if dir == "" {
		dir = "/"
	}
	parent(filepath.Join(dir, "lockf"), filepath.Join(dir, "lockf2"))
}

func res(format string, args ...any) { fmt.Printf("RESULT "+format+"\n", args...) }

func class(err error) string {
	for _, c := range []struct {
		e    syscall.Errno
		name string
	}{{syscall.EAGAIN, "EAGAIN"}, {syscall.EBADF, "EBADF"}, {syscall.EINVAL, "EINVAL"}, {syscall.EOVERFLOW, "EOVERFLOW"}, {syscall.EFAULT, "EFAULT"}} {
		if errors.Is(err, c.e) {
			return c.name
		}
	}
	if err == nil {
		return "ok"
	}
	return err.Error()
}

func typ(c byte) int16 {
	switch c {
	case 'r':
		return syscall.F_RDLCK
	case 'w':
		return syscall.F_WRLCK
	}
	return syscall.F_UNLCK
}

// do is one request, op as in the command's comment.
func do(f *os.File, op string) string { return doAt(f, op, io.SeekStart) }

func doAt(f *os.File, op string, whence int) string {
	part := strings.Split(op, ":")
	start, err1 := strconv.ParseInt(part[1], 10, 64)
	ln, err2 := strconv.ParseInt(part[2], 10, 64)
	if err := errors.Join(err1, err2); err != nil {
		return err.Error()
	}
	lk := syscall.Flock_t{Type: typ(part[0][3]), Whence: int16(whence), Start: start, Len: ln, Pid: -7}
	if strings.HasPrefix(op, "set") {
		return class(syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &lk))
	}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_GETLK, &lk); err != nil {
		return class(err)
	}
	if lk.Type == syscall.F_UNLCK {
		return fmt.Sprintf("free whence=%d start=%d len=%d pid=%d", lk.Whence, lk.Start, lk.Len, lk.Pid)
	}
	name := map[int16]string{syscall.F_RDLCK: "read", syscall.F_WRLCK: "write"}[lk.Type]
	return fmt.Sprintf("%s whence=%d start=%d len=%d pid>0=%v", name, lk.Whence, lk.Start, lk.Len, lk.Pid > 0)
}

func child(op, path string) {
	f := os.Stdin
	if path != "-" {
		var err error
		if f, err = os.OpenFile(path, os.O_RDWR, 0); err != nil {
			fmt.Println("open", err)
			os.Exit(1)
		}
	}
	if rest, ok := strings.CutPrefix(op, "hold:"); ok {
		part := strings.Split(rest, ":")
		if r := do(f, "setw:"+part[0]+":"+part[1]); r != "ok" {
			fmt.Println(r)
			os.Exit(1)
		}
		fmt.Println("held")
		ms, _ := strconv.Atoi(part[2])
		time.Sleep(time.Duration(ms) * time.Millisecond)
		return
	}
	fmt.Println(do(f, op))
}

func must(err error) {
	if err != nil {
		res("error %v", err)
		os.Exit(1)
	}
}

func parent(path, path2 string) {
	must(os.WriteFile(path, make([]byte, 100), 0o644))
	must(os.WriteFile(path2, nil, 0o644))
	open := func(p string, flag int) *os.File {
		f, err := os.OpenFile(p, flag, 0)
		must(err)
		return f
	}
	run := func(stdin *os.File, op, p string) string {
		c := exec.Command(os.Args[0], "child", op, p)
		if stdin != nil {
			c.Stdin = stdin
		}
		out, err := c.Output()
		if err != nil {
			return err.Error()
		}
		return strings.TrimSpace(string(out))
	}
	f := open(path, os.O_RDWR)
	me := func(what, op string) { res("%s: parent %s: %s", what, op, do(f, op)) }
	kid := func(what, op string) { res("%s: child %s: %s", what, op, run(nil, op, path)) }

	kid("free", "getw:0:1")
	me("lock 0-9", "setw:0:10")
	g := open(path, os.O_RDWR)
	res("same process, other fd: %s", do(g, "setw:5:10"))
	me("own locks are free to get", "getw:0:1")
	me("back to 0-9", "setu:10:5")
	kid("overlap", "setw:9:1")
	kid("overlap", "setr:0:1")
	kid("beside", "setw:10:1")
	kid("which", "getr:3:50")
	res("other file: %s", run(nil, "setw:0:10", path2))

	me("split", "setu:3:3")
	kid("split", "setw:3:3")
	kid("split", "setw:2:1")
	kid("split", "setw:6:1")
	kid("split", "getw:4:0")
	me("convert 0-2", "setr:0:3")
	kid("converted", "setr:0:3")
	kid("converted", "setw:0:1")
	kid("converted", "getr:0:0")
	kid("converted", "getw:0:0")
	me("fill", "setw:0:7")
	kid("merged", "getw:0:0")
	me("touching", "setw:20:5")
	me("touching", "setw:10:10")
	kid("merged", "getw:12:0")
	me("bridge", "setr:8:4")
	kid("merged not", "getw:10:0")

	me("all", "setu:0:0")
	me("to the end", "setw:50:0")
	kid("past the end", "setw:100000:1")
	kid("to the end", "getw:60:1")
	me("cut the end", "setu:70:10")
	kid("cut", "getw:70:0")
	me("all", "setu:0:0")
	me("negative length", "setw:20:-5")
	kid("negative length", "getw:0:0")
	me("negative length before 0", "setw:3:-5")
	me("negative start", "setw:-1:1")
	me("overflow", "setw:9223372036854775807:2")
	me("get unlock", "getu:0:1")
	me("all", "setu:0:0")
	_, err := f.Seek(30, io.SeekStart)
	must(err)
	res("from the offset: %s", doAt(f, "setw:5:2", io.SeekCurrent))
	kid("from the offset", "getw:0:0")
	res("from the end: %s", doAt(f, "setw:-10:2", io.SeekEnd))
	kid("from the end", "getw:40:0")
	res("overflow from the end: %s", doAt(f, "setw:9223372036854775807:1", io.SeekEnd))
	res("bad whence: %s", doAt(f, "setw:0:1", 7))

	r, w := open(path, os.O_RDONLY), open(path, os.O_WRONLY)
	res("write lock, read-only fd: %s", do(r, "setw:0:1"))
	res("read lock, read-only fd: %s", do(r, "setr:0:1"))
	res("read lock, write-only fd: %s", do(w, "setr:0:1"))
	res("write lock, write-only fd: %s", do(w, "setw:0:1"))
	res("get, write-only fd: %s", do(w, "getr:0:1"))
	lk := syscall.Flock_t{Type: syscall.F_WRLCK}
	res("bad fd: %s", class(syscall.FcntlFlock(999, syscall.F_SETLK, &lk)))
	lk.Type = 77
	res("bad type: %s", class(syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &lk)))
	lk.Type = syscall.F_WRLCK
	res("unknown command: %s", class(syscall.FcntlFlock(f.Fd(), 999, &lk)))
	res("nil: %s", class(syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, nil)))

	// closing any fd of the file drops the process's locks
	me("before close", "setw:0:10")
	kid("before close", "setw:0:1")
	must(g.Close())
	kid("after close of another fd", "setw:0:1")
	kid("after close of another fd", "getw:0:0")

	// a child's locks are its own, also through the parent's description,
	// and go with it
	me("inherited", "setw:0:10")
	res("inherited: child setw:0:1: %s", run(f, "setw:0:1", "-"))
	kid("after the inherited fd's exit", "setw:0:1")
	me("all", "setu:0:0")
	start := func(c *exec.Cmd) *exec.Cmd {
		out, err := c.StdoutPipe()
		must(err)
		must(c.Start())
		line, _ := bufio.NewReader(out).ReadString('\n')
		res("child: %s", strings.TrimSpace(line))
		return c
	}
	hold := func(ms string) *exec.Cmd { return start(exec.Command(os.Args[0], "child", "hold:0:10:"+ms, path)) }
	c := hold("3600000")
	me("child holds", "setw:5:1")
	me("child holds", "getw:5:1")
	lk = syscall.Flock_t{Type: syscall.F_WRLCK}
	err = syscall.FcntlFlock(f.Fd(), syscall.F_GETLK, &lk)
	res("child holds: %s, its pid=%v", class(err), int(lk.Pid) == c.Process.Pid)
	me("child holds", "setu:0:0")
	must(c.Process.Kill())
	res("child wait: %v", c.Wait())
	me("child killed", "setw:5:1")
	me("all", "setu:0:0")

	// closing the parent's fd of a description that a child still has drops
	// the parent's locks and not the child's
	h := open(path, os.O_RDWR)
	c = exec.Command(os.Args[0], "child", "hold:50:1:3600000", "-")
	c.Stdin = h
	start(c)
	me("shared fd", "setw:0:10")
	must(h.Close())
	kid("shared fd closed", "setw:0:10")
	kid("shared fd closed", "getw:0:0")
	must(c.Process.Kill())
	res("child wait: %v", c.Wait())

	// F_SETLKW waits until the child exits
	c = hold("200")
	t0 := time.Now()
	lk = syscall.Flock_t{Type: syscall.F_WRLCK, Len: 1}
	err = syscall.FcntlFlock(f.Fd(), syscall.F_SETLKW, &lk)
	res("wait: %s, waited=%v", class(err), time.Since(t0) >= 100*time.Millisecond)
	res("child wait: %v", c.Wait())
	kid("after the wait", "setw:0:1")

	// a wait keeps the range it began with when the offset moves
	me("all", "setu:0:0")
	c = hold("200")
	_, err = f.Seek(0, io.SeekStart)
	must(err)
	moved := make(chan error)
	go func() {
		time.Sleep(50 * time.Millisecond)
		_, err := f.Seek(50, io.SeekStart)
		moved <- err
	}()
	t0 = time.Now()
	lk = syscall.Flock_t{Type: syscall.F_WRLCK, Whence: io.SeekCurrent, Len: 1}
	err = syscall.FcntlFlock(f.Fd(), syscall.F_SETLKW, &lk)
	res("wait from the offset: %s, waited=%v", class(err), time.Since(t0) >= 100*time.Millisecond)
	must(<-moved)
	res("child wait: %v", c.Wait())
	kid("after the wait", "getw:0:0")
}
