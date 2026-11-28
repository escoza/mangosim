//go:build !wasip1

package main

import "time"

// clockTimeGet is the native stand-in (TestProcFlockNative builds this
// program for Linux too): the clockphase mode never runs natively, so the
// host wall clock is enough.
func clockTimeGet(id uint32, precision uint64, out *uint64) uint32 {
	*out = uint64(time.Now().UnixNano())
	return 0
}
