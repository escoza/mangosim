//go:build wasip1

package fsgaps

import (
	"os"
	"syscall"
)

// atimeOf is fi's access time in ns (the Stat_t a wasip1 FileInfo.Sys
// holds: Atime is ns since the epoch).
func atimeOf(fi os.FileInfo) int64 { return int64(fi.Sys().(*syscall.Stat_t).Atime) }
