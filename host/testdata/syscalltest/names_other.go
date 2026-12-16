//go:build !wasip1

package main

import "syscall"

// The access(2) mode bits the "names" mode tests, Linux's values, and the
// no-POSIX errno of the "errno" mode (wasip1's syscall package has
// ENOTCAPABLE, Linux's has none; the native run only builds this mode, it
// does not compare its lines). The fixture's wasip1 half, names_wasip1.go,
// takes the constants from the syscall overlay instead.
const (
	fOK = 0x0
	xOK = 0x1
	wOK = 0x2
	rOK = 0x4
)

var errnoNotCapable = syscall.Errno(0x3e)
