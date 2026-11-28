// Copyright 2009 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build js || wasip1

package net

import (
	"syscall"
	"time"
)

// mangosim: each function accepts a host TCP socket (mangosimHostTCP,
// sockopt_fake.go) and ignores the setting, as the simulated network has
// nothing to set; the upstream fake network still gets ENOPROTOOPT.

func setNoDelay(fd *netFD, noDelay bool) error {
	if mangosimHostTCP(fd) { // mangosim
		return nil
	}
	return syscall.ENOPROTOOPT
}

func setKeepAliveIdle(fd *netFD, d time.Duration) error {
	if mangosimHostTCP(fd) { // mangosim
		return nil
	}
	return syscall.ENOPROTOOPT
}

func setKeepAliveInterval(fd *netFD, d time.Duration) error {
	if mangosimHostTCP(fd) { // mangosim
		return nil
	}
	return syscall.ENOPROTOOPT
}

func setKeepAliveCount(fd *netFD, n int) error {
	if mangosimHostTCP(fd) { // mangosim
		return nil
	}
	return syscall.ENOPROTOOPT
}
