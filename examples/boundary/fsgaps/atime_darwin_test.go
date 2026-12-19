//go:build darwin

package fsgaps

import (
	"os"
	"syscall"
)

// atimeOf is fi's access time in ns (the Stat_t a darwin FileInfo.Sys
// holds).
func atimeOf(fi os.FileInfo) int64 {
	ts := fi.Sys().(*syscall.Stat_t).Atimespec
	return int64(ts.Sec)*1e9 + int64(ts.Nsec)
}
