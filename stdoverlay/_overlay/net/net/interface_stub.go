// Copyright 2011 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build js || wasip1

package net

import (
	"os"
	"syscall"
	"unsafe" // mangosim: wasm imports
)

// mangosim: the interfaces of the simulated node. Upstream's file answers
// nil, nil everywhere, so net.Interfaces() was empty and a framework that
// walks the interfaces for an address of its own (an RPC server advertising
// the first non-loopback IPv4) had none to advertise. The node has Linux's
// two: lo, and eth0, whose IPv4 is the node's own (mangosim.sock_name(-1),
// the address the host maps back to the node, mangosimSocket listens on and
// hostPortAddr dials) with Linux's MTU, flags (lo up|loopback|running, eth0
// up|broadcast|multicast|running, as Go's net lists them on Linux) and a MAC
// derived from the node's address, so two nodes of one run list different
// eth0 rows. The
// import is declared by net_fake.go, which this set always replaces with
// this file. Everything below is a pure function of the node's address: no
// draw, no clock, no trace line, so a guest that never calls these keeps
// the traces it had.

// mangosimNodeAddr is the node's own IPv4 address: sock_name with fd -1
// asks for the node itself (host/loopback.go). The port bytes are zero.
func mangosimNodeAddr() (IP, error) {
	var b [12]byte
	if e := mangosimSockName(-1, unsafe.Pointer(&b[0])); e != 0 {
		return nil, os.NewSyscallError("getsockname", syscall.Errno(e))
	}
	return IP{b[0], b[1], b[2], b[3]}, nil
}

// If the ifindex is zero, interfaceTable returns mappings of all
// network interfaces. Otherwise it returns a mapping of a specific
// interface.
func interfaceTable(ifindex int) ([]Interface, error) {
	ip, err := mangosimNodeAddr()
	if err != nil {
		return nil, err
	}
	// Linux's flags as Go's net lists them: lo is up|loopback|running (the
	// loopback device has no FlagMulticast), eth0 is
	// up|broadcast|multicast|running (the carrier is up, IFF_RUNNING).
	all := []Interface{
		{Index: 1, MTU: 65536, Name: "lo", Flags: FlagUp | FlagLoopback | FlagRunning},
		{Index: 2, MTU: 1500, Name: "eth0", HardwareAddr: HardwareAddr{0x02, 0x0a, 0x00, 0x00, 0x01, ip[3]}, Flags: FlagUp | FlagBroadcast | FlagMulticast | FlagRunning},
	}
	if ifindex == 0 {
		return all, nil
	}
	for _, ifi := range all {
		if ifi.Index == ifindex {
			return []Interface{ifi}, nil
		}
	}
	return nil, nil
}

// If the ifi is nil, interfaceAddrTable returns addresses for all
// network interfaces. Otherwise it returns addresses for a specific
// interface.
func interfaceAddrTable(ifi *Interface) ([]Addr, error) {
	ip, err := mangosimNodeAddr()
	if err != nil {
		return nil, err
	}
	lo := []Addr{
		&IPNet{IP: IPv4(127, 0, 0, 1), Mask: CIDRMask(8, 32)},
		&IPNet{IP: IPv6loopback, Mask: CIDRMask(128, 128)},
	}
	eth0 := []Addr{&IPNet{IP: ip, Mask: CIDRMask(24, 32)}}
	switch {
	case ifi == nil:
		return append(lo, eth0...), nil
	case ifi.Name == "lo" || ifi.Name == "" && ifi.Index == 1:
		return lo, nil
	case ifi.Name == "eth0" || ifi.Name == "" && ifi.Index == 2:
		return eth0, nil
	}
	return nil, nil
}

// interfaceMulticastAddrTable returns addresses for a specific
// interface. The simulated node joins no multicast groups; Linux would
// list the all-nodes group of each multicast-capable interface.
func interfaceMulticastAddrTable(ifi *Interface) ([]Addr, error) {
	return nil, nil
}
