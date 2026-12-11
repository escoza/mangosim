// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

// mangosim build overlay (compat, reach fix F): this is upstream's
// mlock_unavail.go, its answer for a platform without Mlockall (Supported
// false, LockMemory nil), under the wasip1 name. Upstream's own constraint
// is `// +build darwin nacl netbsd plan9 windows`, the platforms without
// Mlockall: an explicit list wasip1 is not on, and compat's retag only
// appends !wasip1 to a constraint, so the file joins the wasip1 build as
// this copy. Giving wasip1 mlock_unix.go instead would set supported true
// and make LockMemory call the x/sys overlay's no-op Mlockall: a lock
// nobody holds (the plan's rejected alternative, planted by TestRetagMutants).

//go:build wasip1

package mlock

func init() {
	supported = false
}

func lockMemory() error {
	// XXX: No good way to do this on Windows. There is the VirtualLock
	// method, but it requires a specific address and offset.
	return nil
}
