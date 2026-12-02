//go:build !linux

package main

import (
	"errors"
	"time"
)

// prepareCln is the cln_* variants' durable starting names; they need Linux
// (see cln_linux.go).
func prepareCln(base, variant string) error {
	return errors.New("cln_* variants need Linux: no prepareCln on this platform")
}

// clnOps is the cln_* variants' ops (row D17): raw rename, fsync and fstat
// syscalls, so there is no clnOps on this platform (see cln_linux.go).
func clnOps(base, variant string, t0 time.Time, mark func(string) error) error {
	return errors.New("cln_* variants need Linux: no clnOps on this platform")
}
