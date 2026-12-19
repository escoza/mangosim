//go:build linux

package fsgaps

import (
	"os"
	"syscall"
)

// atimeOf is fi's access time in ns (the Stat_t a Linux FileInfo.Sys
// holds).
func atimeOf(fi os.FileInfo) int64 {
	ts := fi.Sys().(*syscall.Stat_t).Atim
	return int64(ts.Sec)*1e9 + int64(ts.Nsec)
}
