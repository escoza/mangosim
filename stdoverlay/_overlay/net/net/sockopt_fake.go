// Copyright 2011 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build js || wasip1

package net

import "syscall"

func setDefaultSockopts(s, family, sotype int, ipv6only bool) error {
	return nil
}

func setDefaultListenerSockopts(s int) error {
	return nil
}

func setDefaultMulticastSockopts(s int) error {
	return nil
}

func setReadBuffer(fd *netFD, bytes int) error {
	if fd.fakeNetFD != nil {
		return fd.fakeNetFD.setReadBuffer(bytes)
	}
	if mangosimHostTCP(fd) { // mangosim
		return nil
	}
	return syscall.ENOPROTOOPT
}

func setWriteBuffer(fd *netFD, bytes int) error {
	if fd.fakeNetFD != nil {
		return fd.fakeNetFD.setWriteBuffer(bytes)
	}
	if mangosimHostTCP(fd) { // mangosim
		return nil
	}
	return syscall.ENOPROTOOPT
}

func setKeepAlive(fd *netFD, keepalive bool) error {
	if mangosimHostTCP(fd) { // mangosim
		return nil
	}
	return syscall.ENOPROTOOPT
}

func setLinger(fd *netFD, sec int) error {
	if fd.fakeNetFD != nil {
		return fd.fakeNetFD.setLinger(sec)
	}
	if mangosimHostTCP(fd) { // mangosim
		return nil
	}
	return syscall.ENOPROTOOPT
}

// mangosim: (begin) a TCP socket of the mangosim host (stdoverlay set "net":
// net_fake.go's mangosimSocket, or FileConn/FileListener of a host fd) takes
// the socket options Linux takes and ignores them: the simulated network has
// no keepalive probes, no Nagle delay, no buffer sizes and no linger, so
// there is nothing to set. Upstream answers ENOPROTOOPT, and servers that
// check the error (etcd's keepalive listener) then drop every connection.
// The upstream fake network (fakeNetFD set: UDP, Unix) is unchanged.
func mangosimHostTCP(fd *netFD) bool {
	if fd.fakeNetFD != nil {
		return false
	}
	switch fd.net {
	case "tcp", "tcp4", "tcp6":
		return true
	}
	return false
}

// mangosim: (end)
