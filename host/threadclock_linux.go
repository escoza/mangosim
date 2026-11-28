//go:build linux

package host

import (
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

// lockThread locks the calling goroutine to its OS thread and returns the
// thread id (Config.Watchdog: a node's guest goroutine, node.bindThread).
func lockThread() int32 {
	runtime.LockOSThread()
	return int32(syscall.Gettid())
}

// currentThread is the id of the OS thread the caller runs on now. The
// caller is not locked, so it is only good for probing that the clock reads.
func currentThread() int32 { return int32(syscall.Gettid()) }

// threadCPU is the CPU time OS thread tid of this process has used so far:
// clock_gettime on its per-thread clock, the clockid glibc's
// pthread_getcpuclockid builds (MAKE_THREAD_CPUCLOCK(tid, CPUCLOCK_SCHED)).
func threadCPU(tid int32) (time.Duration, error) {
	clk := (^int64(tid))<<3 | 6 // CPUCLOCK_SCHED (2) | CPUCLOCK_PERTHREAD_MASK (4)
	var ts syscall.Timespec
	if _, _, e := syscall.Syscall(syscall.SYS_CLOCK_GETTIME, uintptr(clk), uintptr(unsafe.Pointer(&ts)), 0); e != 0 {
		return 0, e
	}
	return time.Duration(ts.Nano()), nil
}
