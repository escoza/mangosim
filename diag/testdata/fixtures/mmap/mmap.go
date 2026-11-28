// Package mmap maps a file with syscall.Mmap, which wasip1 does not have.
package mmap

import (
	"os"
	"syscall"
)

func Map(f *os.File, n int) ([]byte, error) {
	return syscall.Mmap(int(f.Fd()), 0, n, syscall.PROT_READ, syscall.MAP_SHARED)
}
