// Package flock locks a file with syscall.Flock, which wasip1 does not have.
package flock

import (
	"os"
	"syscall"
)

func Lock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}
