// Package both has a wasip1 limit and a compile error on every target.
package both

import (
	"os"
	"syscall"
)

// Lock is the limit: wasip1 has no flock.
func Lock(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX) }

// G is the compile error.
func G() int { return missing }
