//go:build !linux

package host

import (
	"errors"
	"time"
)

// errNoThreadClock: per-thread CPU clocks are read through Linux's
// clock_gettime clockids only (threadclock_linux.go).
var errNoThreadClock = errors.New("per-thread CPU clocks need Linux")

// lockThread is never reached: Config.Watchdog is refused before a run
// starts where threadCPU fails (checkWatchdog).
func lockThread() int32 { return 0 }

// currentThread has no thread id to give here.
func currentThread() int32 { return 0 }

// threadCPU always fails here, so an armed run is refused (checkWatchdog).
func threadCPU(int32) (time.Duration, error) { return 0, errNoThreadClock }
