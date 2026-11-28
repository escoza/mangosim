// mangosim build overlay (compat, X8 blocker 3): speakeasy v0.1.0 has
// getPassword only for Unix and Windows, so speakeasy.go's Ask and FAsk do
// not build for wasip1. Upstream's speakeasy_unix.go (MIT like the package)
// turns echo off by running /bin/stty and fails first if that cannot be
// started. A simulated machine has no /bin/stty (and no terminal), so this
// getPassword returns the error upstream returns on a Linux machine without
// it (ForkExec's ENOENT), with the same text, and reads nothing.

//go:build wasip1

package speakeasy

import (
	"fmt"
	"syscall"
)

func getPassword() (password string, err error) {
	return "", fmt.Errorf("failed turning off console echo for password entry:\n\t%s", syscall.ENOENT)
}
