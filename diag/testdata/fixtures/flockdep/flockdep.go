// Package flockdep has one wasip1 error: syscall.Flock.
package flockdep

import "syscall"

// Lock is the only use.
var Lock = syscall.Flock
