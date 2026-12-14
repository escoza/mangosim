//go:build unix

package main

import (
	"os"
	"syscall"
)

// initLinkCount returns info's hard-link count on a Unix host.
func initLinkCount(info os.FileInfo) (uint64, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return uint64(st.Nlink), true
}
