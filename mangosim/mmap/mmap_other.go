//go:build !wasip1

package mmap

import (
	"errors"
	"os"
)

func Map(f *os.File, off int64, length int, writable bool) ([]byte, error) {
	return nil, errors.ErrUnsupported
}
func Unmap(b []byte) error            { return errors.ErrUnsupported }
func Sync(b []byte) error             { return errors.ErrUnsupported }
func Flock(f *os.File, how int) error { return errors.ErrUnsupported }
