//go:build linux

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// execSupervised says this OS runs mangosim exec's worker: Linux alone has
// the parent-death signal that ends the worker when go test kills its
// supervisor. Elsewhere (exec_super_other.go) newExecSup returns nil, and
// every run is checked in one process, as before the worker existed.
const execSupervised = true

// execSupParentPoll is how often the parent watch looks at Getppid: far
// under a second, so an orphaned supervisor stops its worker promptly (the
// reproduction's 5 s listing sees none of it), and seldom enough that hours
// of watching cost a few thousand system calls.
const execSupParentPoll = 250 * time.Millisecond

// execSupAttr gives the worker SIGKILL when the thread that forked it exits
// (Pdeathsig): go test kills only P at its own limit, and W must not outlive
// it. The signal follows the forking thread, not the process, so the
// goroutine that starts W locks its thread until W is gone (execSup.run).
func execSupAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}

// execSupParentWatch watches P's own parent, for the death of go test
// itself: go test kills only P at its limit, but a run whose go test dies
// elsewhere (a kill -9, a timeout that ended it) leaves P running with its
// worker, writing verdicts nobody will read. It sends once on the channel it
// returns when P's parent is no longer the process that started P (its pid
// here), which is the re-parenting that follows that death, and stops at
// stop (the loop has ended; P is on its way out either way). It polls
// Getppid rather than arming a Pdeathsig on P itself, because that signal
// follows the forking thread (go test's, here) and would kill P as soon as
// that thread exits, while go test goes on; a live parent keeps its pid and
// its children, so the poll cannot fire in a run whose go test is alive.
// The pid is read once, when the watch starts (right after W is up): a
// parent that died in the few microseconds before that read is one the watch
// never saw, and the deadline still bounds its worker.
func execSupParentWatch() (parent chan struct{}, stop func()) {
	orig := syscall.Getppid()
	parent = make(chan struct{}, 1)
	done := make(chan struct{})
	var once sync.Once
	stop = func() { once.Do(func() { close(done) }) }
	go func() {
		t := time.NewTicker(execSupParentPoll)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if syscall.Getppid() != orig {
					select { // the loop may have taken W's own exit first: the send must not block
					case parent <- struct{}{}:
					default:
					}
					return
				}
			}
		}
	}()
	return parent, stop
}

// execSupFifo makes the control pipe in a private temporary directory: a
// FIFO only P and W (its path in the worker's environment) can name. The
// cleanup removes the directory.
func execSupFifo() (fifo string, cleanup func(), err error) {
	dir, err := os.MkdirTemp("", "mangosim-exec-")
	if err != nil {
		return "", nil, err
	}
	cleanup = func() { os.RemoveAll(dir) }
	fifo = filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		cleanup()
		return "", nil, err
	}
	return fifo, cleanup, nil
}

// execSupEnded says whether W (process pid, P's child) has ended: its status
// is waitable (a zombie), or cmd.Wait has reaped it already (ECHILD). It
// looks with waitid(WNOHANG|WNOWAIT), which reaps nothing, so cmd.Wait still
// collects the status. Any other error says W lives: P then sends its
// SIGKILL, and a SIGKILL status counts as P's kill (the checked pass).
func execSupEnded(pid int) bool {
	const pPID = 1 // idtype_t P_PID
	var info struct {
		signo int32     // si_signo: SIGCHLD when a child's state was found, 0 when none (WNOHANG)
		_     [31]int32 // the rest of siginfo_t (128 bytes on every Linux)
	}
	for {
		_, _, e := syscall.Syscall6(syscall.SYS_WAITID, pPID, uintptr(pid), uintptr(unsafe.Pointer(&info)), syscall.WEXITED|syscall.WNOHANG|syscall.WNOWAIT, 0, 0)
		switch e {
		case 0:
			return info.signo == int32(syscall.SIGCHLD)
		case syscall.EINTR:
			continue
		case syscall.ECHILD:
			return true
		default:
			return false
		}
	}
}
