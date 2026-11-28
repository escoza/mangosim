package main

import (
	"os"
	"syscall"
)

// flock is Linux's flock(2): TestProcFlockNative runs the "flock" mode
// natively too and requires the same results.
func flock(f *os.File, how int) error { return syscall.Flock(int(f.Fd()), how) }
