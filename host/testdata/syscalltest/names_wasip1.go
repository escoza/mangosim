package main

import "syscall"

// The access(2) mode bits the "names" mode tests, from the syscall set's
// constants, and the no-POSIX errno of the "errno" mode. The syscalltest
// fixture builds for Linux too (TestSyscallNamesNative runs the "names"
// mode natively), and Linux's syscall package declares none of these names,
// so names_other.go spells them as their values.
const (
	fOK = syscall.F_OK
	xOK = syscall.X_OK
	wOK = syscall.W_OK
	rOK = syscall.R_OK
)

var errnoNotCapable = syscall.Errno(syscall.ENOTCAPABLE)
