// mangosim build overlay (compat, X8 blocker 3): speakeasy has
// getPassword only for Unix and Windows, so speakeasy.go's Ask and FAsk do
// not build for wasip1. On Unix, upstream's speakeasy_unix.go (MIT like the
// package) turns echo off by running stty from $PATH and fails first if
// there is none. A simulated machine has no stty binary (and no terminal),
// so this getPassword returns the error upstream returns on a Linux machine
// without stty, with the same text, and reads nothing.

//go:build wasip1

package speakeasy

import "fmt"

const sttyBin = "stty"

func getPassword() (password string, err error) {
	return "", fmt.Errorf("%s binary not found:\n\t%s", sttyBin, `exec: "stty": executable file not found in $PATH`)
}
