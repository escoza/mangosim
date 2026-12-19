// Copyright 2018 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Fake networking for js/wasm and wasip1/wasm.
// It is intended to allow tests of other package to pass.

//go:build js || wasip1

package net

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe" // mangosim: wasm imports
)

var (
	sockets         sync.Map // fakeSockAddr → *netFD
	fakePorts       sync.Map // int (port #) → *netFD
	nextPortCounter atomic.Int32
)

const defaultBuffer = 65535

type fakeSockAddr struct {
	family  int
	address string
}

func fakeAddr(sa sockaddr) fakeSockAddr {
	return fakeSockAddr{
		family:  sa.family(),
		address: sa.String(),
	}
}

// mangosim: (begin) wildcard keys. A bind of no IP or an unspecified one
// (nil, 0.0.0.0, ::) is registered under the wildcard slots of its port a
// second time — one per family, as Linux's v4 and v6 wildcards of one port
// do not overlap — and a lookup of a loopback destination falls back to its
// family's slot, because a wildcard socket on Linux receives for every
// local address of its protocol — Go rewrites a dial to 0.0.0.0:p or
// [::]:p to loopback before this overlay runs, so the packet's exact key is
// never the wildcard listener's own. A datagram to a non-loopback address
// (another node's, any foreign one) is not a local one: it arrives nowhere,
// as before, and a wildcard sender's source is left as it is.

// mangosimWildcardKey is the registry key of sotype's wildcard slot for
// family fam (syscall.AF_INET or syscall.AF_INET6) on port: two slots per
// socket type, because a v4 wildcard and a v6 one of one port do not
// overlap — Linux's two-sockets dual-stack server binds both — while UDP
// and TCP still hold their ports apart (a DNS server binds udp :53 and
// tcp :53). The family in the key is -(fam+sotype): negative, so no exact
// key (Unix 1, IPv4 2, IPv6 10) collides with it, and the four (fam,
// sotype) pairs are distinct.
func mangosimWildcardKey(sotype, fam, port int) fakeSockAddr {
	return fakeSockAddr{family: -(fam + sotype), address: "*:" + mangosimItoa(port)}
}

// mangosimIPPort is the port of an IP address (wildcard or specific); a
// Unix name has no port and ok is false.
func mangosimIPPort(addr Addr) (port int, ok bool) {
	switch a := addr.(type) {
	case *TCPAddr:
		if a != nil {
			return a.Port, true
		}
	case *UDPAddr:
		if a != nil {
			return a.Port, true
		}
	}
	return 0, false
}

// mangosimWildcardPort is the port of an address bound to no IP or an
// unspecified one (isWildcard's nil address, 0.0.0.0, ::); ok is false for
// a specific IP address and for a Unix name.
func mangosimWildcardPort(addr Addr) (port int, ok bool) {
	if a, isSa := addr.(sockaddr); isSa && a.isWildcard() {
		if port, ok = mangosimIPPort(addr); ok {
			return port, true
		}
	}
	return 0, false
}

// mangosimWildcardHeld reports whether a wildcard socket of sotype holds
// fam's slot on port: its key is in the registry exactly while its bind is
// (Close takes it back), so a held slot refuses a bind of that family, as
// bind(2) without SO_REUSEADDR refuses a wildcard-occupied one.
func mangosimWildcardHeld(port, sotype, fam int) bool {
	_, held := sockets.Load(mangosimWildcardKey(sotype, fam, port))
	return held
}

// mangosimWildcardSlots is the pair of wildcard keys a wildcard bind of fd
// holds on port: the slot of fd.family, and — for a dual-stack v6 socket
// (family AF_INET6 with a net of no 4/6 suffix, IPV6_V6ONLY=0) — the v4
// slot too, because its [::] bind receives for v4 addresses as well. A
// udp4/tcp4 socket holds the v4 slot only, a udp6/tcp6 one the v6 slot
// only; extra is {} when there is no second slot.
func mangosimWildcardSlots(fd *netFD, port int) (own, extra fakeSockAddr) {
	own = mangosimWildcardKey(fd.sotype, fd.family, port)
	if fd.family == syscall.AF_INET6 && (len(fd.net) == 0 || fd.net[len(fd.net)-1] != '6') {
		extra = mangosimWildcardKey(fd.sotype, syscall.AF_INET, port)
	}
	return own, extra
}

// mangosimWildcardRegister is a bind's second registration, after the exact
// one (the caller's LoadOrStore of the exact key has succeeded). A wildcard
// bind holds the wildcard slots of its family (mangosimWildcardSlots); a
// bind whose family's slot is held — another wildcard bind of that family
// (0.0.0.0:p then 0.0.0.0:p), or a specific one of a family a dual-stack
// [::] holder covers (0.0.0.0:p then 127.0.0.1:p) — is refused, as bind(2)
// without SO_REUSEADDR refuses both. A bind of the other family does not
// conflict (udp4 :p then udp6 [::]:p, the two-sockets dual-stack server),
// and a wildcard bind beside specific binds of the port is accepted, as
// with SO_REUSEADDR, the specific address the one its packets reach
// (mangosimSockLookup tries the exact key first) — without SO_REUSEADDR on
// Linux that bind is EADDRINUSE, which the tests tolerate. A Unix bind has
// no port and registers none. ffd keeps the keys; Close takes them back.
func mangosimWildcardRegister(ffd *fakeNetFD, fd *netFD, bind sockaddr) error {
	if bind == nil || bind.isWildcard() {
		port, ok := mangosimIPPort(fd.laddr)
		if !ok {
			return nil
		}
		own, extra := mangosimWildcardSlots(fd, port)
		ffd.mangosimWild[0] = own
		if _, dup := sockets.LoadOrStore(own, fd); dup {
			return syscall.EADDRINUSE
		}
		if extra != (fakeSockAddr{}) {
			ffd.mangosimWild[1] = extra
			if _, dup := sockets.LoadOrStore(extra, fd); dup {
				return syscall.EADDRINUSE
			}
		}
		return nil
	}
	port, ok := mangosimIPPort(fd.laddr)
	if ok && mangosimWildcardHeld(port, fd.sotype, fd.family) {
		return syscall.EADDRINUSE
	}
	return nil
}

// mangosimDestLoopback reports whether dest is a loopback IP address —
// 127/8, ::1, a v4-mapped loopback: the destinations whose route's source
// is the node's own loopback, so the wildcard fallback applies to them
// (mangosimSockLookup) and a wildcard sender's datagram carries a loopback
// source (mangosimFromLoopback). A datagram to any other address is not a
// local one: the fake delivers nothing to it (its exact key misses), and
// Linux would answer it from the route's other source, which needs host
// data (the interfaces, the plan's §6).
func mangosimDestLoopback(dest Addr) bool {
	switch a := dest.(type) {
	case *TCPAddr:
		return a != nil && a.IP.IsLoopback()
	case *UDPAddr:
		return a != nil && a.IP.IsLoopback()
	}
	return false
}

// mangosimSockLookup loads raddr's exact key, then — only for a loopback
// destination (mangosimDestLoopback) — the wildcard slot of raddr's family,
// port and sotype: a specific bind wins (the exact key first), and a
// wildcard-bound socket is reached by a loopback address of its port, the
// 127.0.0.1:port that Go's dial path rewrites a wildcard dial to included.
// A datagram to any other address — another node's, any foreign one —
// arrives nowhere, as before: its exact key misses, and the fallback is not
// for it (Linux hands it to the peer's node, which this fake does not
// model). A Unix name has no port and no fallback.
func mangosimSockLookup(raddr sockaddr, sotype int) (*netFD, bool) {
	if v, ok := sockets.Load(fakeAddr(raddr)); ok {
		ln, _ := v.(*netFD)
		return ln, ln != nil
	}
	port, ok := mangosimIPPort(raddr)
	if !ok || !mangosimDestLoopback(raddr) {
		return nil, false
	}
	v, ok := sockets.Load(mangosimWildcardKey(sotype, raddr.family(), port))
	if !ok {
		return nil, false
	}
	ln, _ := v.(*netFD)
	return ln, ln != nil
}

// mangosimLoopbackIP is the IP a datagram to dest carries as its source
// when the sender is wildcard-bound: Linux's kernel picks the sender's
// source from the route, and the simulation's only routes are the node's
// loopbacks — 127.0.0.1 for an IPv4 or v4-mapped destination (the address
// Go's dial path rewrites a wildcard one to), ::1 for an IPv6 one.
func mangosimLoopbackIP(dest Addr) IP {
	switch a := dest.(type) {
	case *TCPAddr:
		if a != nil && a.IP != nil && a.IP.To4() == nil {
			return IPv6loopback
		}
	case *UDPAddr:
		if a != nil && a.IP != nil && a.IP.To4() == nil {
			return IPv6loopback
		}
	}
	return IPv4(127, 0, 0, 1)
}

// mangosimFromLoopback is the source a datagram from a wildcard-bound
// socket carries to a loopback destination (mangosimDestLoopback): the
// loopback of the route to its destination (mangosimLoopbackIP) with the
// sender's port, instead of the wildcard address the fake would carry and
// no reply could answer. A specific source is kept as it is, and so is a
// wildcard one to a non-loopback destination — Linux's source there comes
// from another route, which the fake does not have.
func mangosimFromLoopback(dest Addr, from sockaddr) sockaddr {
	if !mangosimDestLoopback(dest) {
		return from
	}
	port, wild := mangosimWildcardPort(from)
	if !wild {
		return from
	}
	ip := mangosimLoopbackIP(dest)
	switch a := from.(type) {
	case *TCPAddr:
		return &TCPAddr{IP: ip, Port: port, Zone: a.Zone}
	case *UDPAddr:
		return &UDPAddr{IP: ip, Port: port, Zone: a.Zone}
	}
	return from
}

// mangosim: (end) wildcard keys.

// mangosim: (begin) TCP sockets come from the mangosim host (stdoverlay set
// "net"). Everything else (UDP, Unix sockets) keeps the
// upstream fake network: fakeSocket below is upstream's socket, unchanged,
// and fakeListen's one addition is the file of a Unix bind (mangosimBindFile).

//go:wasmimport mangosim sock_listen
func mangosimSockListen(port int32, fd unsafe.Pointer) int32

//go:wasmimport mangosim sock_dial
func mangosimSockDial(addr unsafe.Pointer, addrLen int32, fd unsafe.Pointer) int32

//go:wasmimport mangosim sock_name
func mangosimSockName(fd int32, out unsafe.Pointer) int32

//go:wasmimport mangosim udp_nomatch
func mangosimUdpNomatch(port int32, addr unsafe.Pointer, addrLen int32)

// mangosimUdpMiss tells the host about a datagram fd's UDP send could not
// deliver: dest is the address it was sent to and no socket held it (the
// send's lookup missed, or the socket it found had no queue). The host counts
// the misses, traces one line per distinct address and its exec verdict names
// the cause of the stall such a send stalls in, which Linux surfaces with an
// ICMP port unreachable (the net-gaps plan, PR B). Only a send that found no
// socket calls it: the send paths stand, and so does every other socket —
// a Unix address has no port to name (mangosimIPPort) and no UDP send.
func mangosimUdpMiss(fd *netFD, dest Addr) {
	if len(fd.net) < 3 || fd.net[:3] != "udp" {
		return
	}
	port, ok := mangosimIPPort(dest)
	if !ok {
		return
	}
	addr := []byte(dest.String())
	mangosimUdpNomatch(int32(port), unsafe.Pointer(&addr[0]), int32(len(addr)))
}

// socket returns a network file descriptor that is ready for I/O: a host
// socket for TCP, the fake network otherwise.
func socket(ctx context.Context, net string, family, sotype, proto int, ipv6only bool, laddr, raddr sockaddr, ctrlCtxFn func(context.Context, string, string, syscall.RawConn) error) (*netFD, error) {
	switch net {
	case "tcp", "tcp4", "tcp6":
		if sotype == syscall.SOCK_STREAM {
			return mangosimSocket(ctx, net, family, laddr, raddr, ctrlCtxFn)
		}
	}
	return fakeSocket(ctx, net, family, sotype, proto, ipv6only, laddr, raddr, ctrlCtxFn)
}

// mangosimSocket listens (raddr nil) or dials through the host. The host has
// one IPv4 address per node plus 127/8 for the node itself; IPv6 loopback
// and the unspecified addresses mean the node itself too. A listener's Addr
// reports the IP it was asked for (127.0.0.1 for loopback; [::] or 0.0.0.0 by
// socket family for none or an unspecified one, mangosimUnspecified) and the
// port the host gave it. ctrlCtxFn is not called for a listener, as in
// the upstream fake network (there is no socket option to set).
func mangosimSocket(ctx context.Context, net string, family int, laddr, raddr sockaddr, ctrlCtxFn func(context.Context, string, string, syscall.RawConn) error) (*netFD, error) {
	if raddr != nil && ctrlCtxFn != nil {
		return nil, os.NewSyscallError("socket", syscall.ENOTSUP)
	}
	if raddr == nil {
		var ip IP
		port := 0
		if a, ok := laddr.(*TCPAddr); ok && a != nil {
			ip, port = a.IP, a.Port
		}
		if port < 0 || port > 65535 {
			return nil, &AddrError{Err: "port out of range", Addr: laddr.String()}
		}
		// An address that is neither the node's nor loopback nor unspecified
		// is refused before any host socket is opened (the host has no
		// listener to unwind and the trace shows nothing).
		switch {
		case ip == nil || ip.IsUnspecified():
			ip = mangosimUnspecified(family)
		case ip.IsLoopback():
			ip = IPv4(127, 0, 0, 1).To4()
		default:
			var b [12]byte
			if e := mangosimSockName(-1, unsafe.Pointer(&b[0])); e != 0 {
				return nil, os.NewSyscallError("getsockname", syscall.Errno(e))
			}
			if !ip.Equal(IP{b[0], b[1], b[2], b[3]}) {
				return nil, os.NewSyscallError("bind", syscall.EADDRNOTAVAIL)
			}
		}
		var sysfd int32
		if e := mangosimSockListen(int32(port), unsafe.Pointer(&sysfd)); e != 0 {
			return nil, os.NewSyscallError("listen", syscall.Errno(e))
		}
		fd, l, _, err := mangosimNewFD(net, family, sysfd)
		if err != nil {
			return nil, err
		}
		fd.setAddr(&TCPAddr{IP: ip, Port: l.Port}, nil)
		return fd, nil
	}
	ra, _ := raddr.(*TCPAddr)
	if ra == nil {
		return nil, os.NewSyscallError("connect", syscall.EINVAL)
	}
	if err := ctx.Err(); err != nil {
		return nil, mapErr(err)
	}
	// The ip == nil and ip.IsUnspecified() disjuncts below are unreachable
	// through net's dial path: internetSocket rewrites a wasip1 wildcard
	// raddr to a loopback one before socket() is called (net/ipsock_posix.go,
	// unchanged from go1.24.4 through go1.27.3, the pin range: mode "dial"
	// && raddr.isWildcard() -> raddr.toLocal, so ra.IP is never nil or
	// unspecified here). They stay fail-closed: a future pin whose rewrite
	// differed dials the node itself instead of handing the host "0.0.0.0"
	// or "[::]", addresses outside the simulation.
	host := "127.0.0.1"
	switch ip := ra.IP; {
	case ip == nil || ip.IsUnspecified() || ip.IsLoopback() && ip.To4() == nil:
	case ip.To4() != nil:
		host = ip.To4().String()
	default:
		host = "[" + ip.String() + "]"
	}
	addr := []byte(host + ":" + mangosimItoa(ra.Port))
	var sysfd int32
	if e := mangosimSockDial(unsafe.Pointer(&addr[0]), int32(len(addr)), unsafe.Pointer(&sysfd)); e != 0 {
		return nil, os.NewSyscallError("connect", syscall.Errno(e))
	}
	fd, l, r, err := mangosimNewFD(net, family, sysfd)
	if err != nil {
		return nil, err
	}
	// Always true today (the dial path rewrote ra, see the host switch
	// above); kept so a wildcard ra can never become the reported remote
	// address, which Linux fills with the concrete peer.
	if ra.IP != nil && !ra.IP.IsUnspecified() {
		r = *ra
	}
	fd.isConnected = true
	fd.setAddr(&l, &r)
	return fd, nil
}

// mangosimUnspecified is the address Linux's getsockname reports for a socket of
// family bound to no IP or an unspecified one: [::] for AF_INET6 (what net
// picks for "tcp" and "tcp6" wildcard listens, favoriteAddrFamily) and
// 0.0.0.0 for AF_INET ("tcp4"). An explicit 0.0.0.0 on "tcp" is an AF_INET6
// socket bound to [::] (ipToSockaddrInet6), so it reports [::] too. The IP
// is fresh, so a caller that modifies Addr's IP cannot touch IPv4zero.
func mangosimUnspecified(family int) IP {
	if family == syscall.AF_INET6 {
		return make(IP, IPv6len)
	}
	return make(IP, IPv4len)
}

// mangosimNewFD wraps the host socket sysfd in a pollable netFD and reads its
// addresses back from the host.
func mangosimNewFD(net string, family int, sysfd int32) (*netFD, TCPAddr, TCPAddr, error) {
	fd := newFD(net, int(sysfd))
	fd.family, fd.sotype = family, syscall.SOCK_STREAM
	if err := fd.init(); err != nil {
		fd.Close()
		return nil, TCPAddr{}, TCPAddr{}, err
	}
	l, r, err := mangosimAddrs(sysfd)
	if err != nil {
		fd.Close()
		return nil, l, r, err
	}
	return fd, l, r, nil
}

// mangosimAddrs is the local and remote address of a host socket:
// [local ip 4][local port 2][remote ip 4][remote port 2], big endian.
func mangosimAddrs(sysfd int32) (l, r TCPAddr, err error) {
	var b [12]byte
	if e := mangosimSockName(sysfd, unsafe.Pointer(&b[0])); e != 0 {
		return l, r, os.NewSyscallError("getsockname", syscall.Errno(e))
	}
	l = TCPAddr{IP: IP{b[0], b[1], b[2], b[3]}, Port: int(b[4])<<8 | int(b[5])}
	r = TCPAddr{IP: IP{b[6], b[7], b[8], b[9]}, Port: int(b[10])<<8 | int(b[11])}
	return l, r, nil
}

// mangosimAccepted gives an accepted host connection its addresses (fd_fake.go's
// accept calls it).
func (fd *netFD) mangosimAccepted() {
	if l, r, err := mangosimAddrs(int32(fd.pfd.Sysfd)); err == nil {
		fd.setAddr(&l, &r)
	}
}

func mangosimItoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b [20]byte
	p := len(b)
	for ; i > 0; i /= 10 {
		p--
		b[p] = byte('0' + i%10)
	}
	return string(b[p:])
}

// mangosim: (end)

// fakeSocket returns a network file descriptor that is ready for
// I/O using the fake network.
func fakeSocket(ctx context.Context, net string, family, sotype, proto int, ipv6only bool, laddr, raddr sockaddr, ctrlCtxFn func(context.Context, string, string, syscall.RawConn) error) (*netFD, error) {
	if raddr != nil && ctrlCtxFn != nil {
		return nil, os.NewSyscallError("socket", syscall.ENOTSUP)
	}
	switch sotype {
	case syscall.SOCK_STREAM, syscall.SOCK_SEQPACKET, syscall.SOCK_DGRAM:
	default:
		return nil, os.NewSyscallError("socket", syscall.ENOTSUP)
	}

	fd := &netFD{
		family: family,
		sotype: sotype,
		net:    net,
	}
	fd.fakeNetFD = newFakeNetFD(fd)

	if raddr == nil {
		if err := fakeListen(fd, laddr); err != nil {
			fd.Close()
			return nil, err
		}
		return fd, nil
	}

	if err := fakeConnect(ctx, fd, laddr, raddr); err != nil {
		fd.Close()
		return nil, err
	}
	return fd, nil
}

func validateResolvedAddr(net string, family int, sa sockaddr) error {
	validateIP := func(ip IP) error {
		switch family {
		case syscall.AF_INET:
			if len(ip) != 4 {
				return &AddrError{
					Err:  "non-IPv4 address",
					Addr: ip.String(),
				}
			}
		case syscall.AF_INET6:
			if len(ip) != 16 {
				return &AddrError{
					Err:  "non-IPv6 address",
					Addr: ip.String(),
				}
			}
		default:
			panic("net: unexpected address family in validateResolvedAddr")
		}
		return nil
	}

	switch net {
	case "tcp", "tcp4", "tcp6":
		sa, ok := sa.(*TCPAddr)
		if !ok {
			return &AddrError{
				Err:  "non-TCP address for " + net + " network",
				Addr: sa.String(),
			}
		}
		if err := validateIP(sa.IP); err != nil {
			return err
		}
		if sa.Port <= 0 || sa.Port >= 1<<16 {
			return &AddrError{
				Err:  "port out of range",
				Addr: sa.String(),
			}
		}
		return nil

	case "udp", "udp4", "udp6":
		sa, ok := sa.(*UDPAddr)
		if !ok {
			return &AddrError{
				Err:  "non-UDP address for " + net + " network",
				Addr: sa.String(),
			}
		}
		if err := validateIP(sa.IP); err != nil {
			return err
		}
		if sa.Port <= 0 || sa.Port >= 1<<16 {
			return &AddrError{
				Err:  "port out of range",
				Addr: sa.String(),
			}
		}
		return nil

	case "unix", "unixgram", "unixpacket":
		sa, ok := sa.(*UnixAddr)
		if !ok {
			return &AddrError{
				Err:  "non-Unix address for " + net + " network",
				Addr: sa.String(),
			}
		}
		if sa.Name != "" {
			i := len(sa.Name) - 1
			for i > 0 && !os.IsPathSeparator(sa.Name[i]) {
				i--
			}
			for i > 0 && os.IsPathSeparator(sa.Name[i]) {
				i--
			}
			if i <= 0 {
				// mangosim: (begin) a name with no directory component
				// ("name:1") is relative to the working directory, which
				// bind(2) accepts: its file is the name in the working
				// directory, which mangosimBindFile makes, relative to the
				// working directory too. An abstract name ("@name") has no
				// file at all, as on Linux (mangosimBindFile makes none for
				// it). Upstream refuses both because its fake network binds
				// nothing to a file, so such a name would bind to nothing
				// there. A name with a separator ("/name:1", "./name:1")
				// keeps the refusal, as upstream's.
				sep := false
				for j := 0; j < len(sa.Name); j++ {
					if os.IsPathSeparator(sa.Name[j]) {
						sep = true
						break
					}
				}
				if !sep {
					return nil
				}
				// mangosim: (end)
				return &AddrError{
					Err:  "unix socket name missing path component",
					Addr: sa.Name,
				}
			}
			if _, err := os.Stat(sa.Name[:i+1]); err != nil {
				return &AddrError{
					Err:  err.Error(),
					Addr: sa.Name,
				}
			}
		}
		return nil

	default:
		return &AddrError{
			Err:  syscall.EAFNOSUPPORT.Error(),
			Addr: sa.String(),
		}
	}
}

func matchIPFamily(family int, addr sockaddr) sockaddr {
	convertIP := func(ip IP) IP {
		switch family {
		case syscall.AF_INET:
			return ip.To4()
		case syscall.AF_INET6:
			return ip.To16()
		default:
			return ip
		}
	}

	switch addr := addr.(type) {
	case *TCPAddr:
		ip := convertIP(addr.IP)
		if ip == nil || len(ip) == len(addr.IP) {
			return addr
		}
		return &TCPAddr{IP: ip, Port: addr.Port, Zone: addr.Zone}
	case *UDPAddr:
		ip := convertIP(addr.IP)
		if ip == nil || len(ip) == len(addr.IP) {
			return addr
		}
		return &UDPAddr{IP: ip, Port: addr.Port, Zone: addr.Zone}
	default:
		return addr
	}
}

type fakeNetFD struct {
	fd           *netFD
	assignedPort int // 0 if no port has been assigned for this socket

	queue         *packetQueue // incoming packets
	peer          *netFD       // connected peer (for outgoing packets); nil for listeners and PacketConns
	readDeadline  atomic.Pointer[deadlineTimer]
	writeDeadline atomic.Pointer[deadlineTimer]

	fakeAddr fakeSockAddr // cached fakeSockAddr equivalent of fd.laddr

	// mangosim: the port's wildcard keys of a wildcard bind ({} for a
	// specific or Unix one), its second registration, taken back by Close.
	mangosimWild [2]fakeSockAddr

	// The incoming channels hold incoming connections that have not yet been accepted.
	// All of these channels are 1-buffered.
	incoming      chan []*netFD // holds the queue when it has >0 but <SOMAXCONN pending connections; closed when the Listener is closed
	incomingFull  chan []*netFD // holds the queue when it has SOMAXCONN pending connections
	incomingEmpty chan bool     // holds true when the incoming queue is empty
}

func newFakeNetFD(fd *netFD) *fakeNetFD {
	ffd := &fakeNetFD{fd: fd}
	ffd.readDeadline.Store(newDeadlineTimer(noDeadline))
	ffd.writeDeadline.Store(newDeadlineTimer(noDeadline))
	return ffd
}

func (ffd *fakeNetFD) Read(p []byte) (n int, err error) {
	n, _, err = ffd.queue.recvfrom(ffd.readDeadline.Load(), p, false, nil)
	return n, err
}

func (ffd *fakeNetFD) Write(p []byte) (nn int, err error) {
	peer := ffd.peer
	if peer == nil {
		if ffd.fd.raddr == nil {
			return 0, os.NewSyscallError("write", syscall.ENOTCONN)
		}
		// mangosim: (begin) the exact key first, then the wildcard key of
		// the port (mangosimSockLookup), so a write to a specific address
		// reaches a wildcard-bound peer.
		if ln, ok := mangosimSockLookup(ffd.fd.raddr.(sockaddr), ffd.fd.sotype); ok {
			peer = ln
		}
		// mangosim: (end)
		if peer == nil {
			// mangosim: the connected write found no socket: the host counts
			// it (mangosimUdpMiss) and upstream's ECONNRESET stands.
			mangosimUdpMiss(ffd.fd, ffd.fd.raddr)
			return 0, os.NewSyscallError("write", syscall.ECONNRESET)
		}
		if peer.queue == nil {
			// mangosim: the connected write found a socket that holds no
			// queue: the host counts it (mangosimUdpMiss) and upstream's
			// ECONNRESET stands, as writeTo's same guard below does.
			mangosimUdpMiss(ffd.fd, ffd.fd.raddr)
			return 0, os.NewSyscallError("write", syscall.ECONNRESET)
		}
	}

	if peer.fakeNetFD == nil {
		return 0, os.NewSyscallError("write", syscall.EINVAL)
	}
	// mangosim: (begin) a wildcard source carries the loopback of the
	// route to the packet's destination (mangosimFromLoopback), on the
	// connected write path as writeTo's send below.
	return peer.queue.write(ffd.writeDeadline.Load(), p, mangosimFromLoopback(ffd.fd.raddr, ffd.fd.laddr.(sockaddr)))
	// mangosim: (end)
}

func (ffd *fakeNetFD) Close() (err error) {
	if ffd.fakeAddr != (fakeSockAddr{}) {
		sockets.CompareAndDelete(ffd.fakeAddr, ffd.fd)
	}
	// mangosim: (begin) the wildcard keys are this socket's registration
	// too, held exactly while the bind is: the port re-binds after the
	// Close (UDP has no TIME_WAIT).
	for _, key := range ffd.mangosimWild {
		if key.address != "" {
			sockets.CompareAndDelete(key, ffd.fd)
		}
	}
	// mangosim: (end)

	if ffd.queue != nil {
		if closeErr := ffd.queue.closeRead(); err == nil {
			err = closeErr
		}
	}
	if ffd.peer != nil {
		if closeErr := ffd.peer.queue.closeWrite(); err == nil {
			err = closeErr
		}
	}
	ffd.readDeadline.Load().Reset(noDeadline)
	ffd.writeDeadline.Load().Reset(noDeadline)

	if ffd.incoming != nil {
		var (
			incoming []*netFD
			ok       bool
		)
		select {
		case _, ok = <-ffd.incomingEmpty:
		case incoming, ok = <-ffd.incoming:
		case incoming, ok = <-ffd.incomingFull:
		}
		if ok {
			// Sends on ffd.incoming require a receive first.
			// Since we successfully received, no other goroutine may
			// send on it at this point, and we may safely close it.
			close(ffd.incoming)

			for _, c := range incoming {
				c.Close()
			}
		}
	}

	if ffd.assignedPort != 0 {
		fakePorts.CompareAndDelete(ffd.assignedPort, ffd.fd)
	}

	return err
}

func (ffd *fakeNetFD) closeRead() error {
	return ffd.queue.closeRead()
}

func (ffd *fakeNetFD) closeWrite() error {
	if ffd.peer == nil {
		return os.NewSyscallError("closeWrite", syscall.ENOTCONN)
	}
	return ffd.peer.queue.closeWrite()
}

func (ffd *fakeNetFD) accept(laddr Addr) (*netFD, error) {
	if ffd.incoming == nil {
		return nil, os.NewSyscallError("accept", syscall.EINVAL)
	}

	var (
		incoming []*netFD
		ok       bool
	)
	expired := ffd.readDeadline.Load().expired
	select {
	case <-expired:
		return nil, os.ErrDeadlineExceeded
	case incoming, ok = <-ffd.incoming:
		if !ok {
			return nil, ErrClosed
		}
		select {
		case <-expired:
			ffd.incoming <- incoming
			return nil, os.ErrDeadlineExceeded
		default:
		}
	case incoming, ok = <-ffd.incomingFull:
		select {
		case <-expired:
			ffd.incomingFull <- incoming
			return nil, os.ErrDeadlineExceeded
		default:
		}
	}

	peer := incoming[0]
	incoming = incoming[1:]
	if len(incoming) == 0 {
		ffd.incomingEmpty <- true
	} else {
		ffd.incoming <- incoming
	}
	return peer, nil
}

func (ffd *fakeNetFD) SetDeadline(t time.Time) error {
	err1 := ffd.SetReadDeadline(t)
	err2 := ffd.SetWriteDeadline(t)
	if err1 != nil {
		return err1
	}
	return err2
}

func (ffd *fakeNetFD) SetReadDeadline(t time.Time) error {
	dt := ffd.readDeadline.Load()
	if !dt.Reset(t) {
		ffd.readDeadline.Store(newDeadlineTimer(t))
	}
	return nil
}

func (ffd *fakeNetFD) SetWriteDeadline(t time.Time) error {
	dt := ffd.writeDeadline.Load()
	if !dt.Reset(t) {
		ffd.writeDeadline.Store(newDeadlineTimer(t))
	}
	return nil
}

const maxPacketSize = 65535

type packet struct {
	buf       []byte
	bufOffset int
	next      *packet
	from      sockaddr
}

func (p *packet) clear() {
	p.buf = p.buf[:0]
	p.bufOffset = 0
	p.next = nil
	p.from = nil
}

var packetPool = sync.Pool{
	New: func() any { return new(packet) },
}

type packetQueueState struct {
	head, tail      *packet // unqueued packets
	nBytes          int     // number of bytes enqueued in the packet buffers starting from head
	readBufferBytes int     // soft limit on nbytes; no more packets may be enqueued when the limit is exceeded
	readClosed      bool    // true if the reader of the queue has stopped reading
	writeClosed     bool    // true if the writer of the queue has stopped writing; the reader sees either io.EOF or syscall.ECONNRESET when they have read all buffered packets
	noLinger        bool    // if true, the reader sees ECONNRESET instead of EOF
}

// A packetQueue is a set of 1-buffered channels implementing a FIFO queue
// of packets.
type packetQueue struct {
	empty chan packetQueueState // contains configuration parameters when the queue is empty and not closed
	ready chan packetQueueState // contains the packets when non-empty or closed
	full  chan packetQueueState // contains the packets when buffer is full and not closed
}

func newPacketQueue(readBufferBytes int) *packetQueue {
	pq := &packetQueue{
		empty: make(chan packetQueueState, 1),
		ready: make(chan packetQueueState, 1),
		full:  make(chan packetQueueState, 1),
	}
	pq.put(packetQueueState{
		readBufferBytes: readBufferBytes,
	})
	return pq
}

func (pq *packetQueue) get() packetQueueState {
	var q packetQueueState
	select {
	case q = <-pq.empty:
	case q = <-pq.ready:
	case q = <-pq.full:
	}
	return q
}

func (pq *packetQueue) put(q packetQueueState) {
	switch {
	case q.readClosed || q.writeClosed:
		pq.ready <- q
	case q.nBytes >= q.readBufferBytes:
		pq.full <- q
	case q.head == nil:
		if q.nBytes > 0 {
			defer panic("net: put with nil packet list and nonzero nBytes")
		}
		pq.empty <- q
	default:
		pq.ready <- q
	}
}

func (pq *packetQueue) closeRead() error {
	q := pq.get()
	q.readClosed = true
	pq.put(q)
	return nil
}

func (pq *packetQueue) closeWrite() error {
	q := pq.get()
	q.writeClosed = true
	pq.put(q)
	return nil
}

func (pq *packetQueue) setLinger(linger bool) error {
	q := pq.get()
	defer func() { pq.put(q) }()

	if q.writeClosed {
		return ErrClosed
	}
	q.noLinger = !linger
	return nil
}

func (pq *packetQueue) write(dt *deadlineTimer, b []byte, from sockaddr) (n int, err error) {
	for {
		dn := len(b)
		if dn > maxPacketSize {
			dn = maxPacketSize
		}

		dn, err = pq.send(dt, b[:dn], from, true)
		n += dn
		if err != nil {
			return n, err
		}

		b = b[dn:]
		if len(b) == 0 {
			return n, nil
		}
	}
}

func (pq *packetQueue) send(dt *deadlineTimer, b []byte, from sockaddr, block bool) (n int, err error) {
	if from == nil {
		return 0, os.NewSyscallError("send", syscall.EINVAL)
	}
	if len(b) > maxPacketSize {
		return 0, os.NewSyscallError("send", syscall.EMSGSIZE)
	}

	var q packetQueueState
	var full chan packetQueueState
	if !block {
		full = pq.full
	}

	select {
	case <-dt.expired:
		return 0, os.ErrDeadlineExceeded

	case q = <-full:
		pq.put(q)
		return 0, os.NewSyscallError("send", syscall.ENOBUFS)

	case q = <-pq.empty:
	case q = <-pq.ready:
	}
	defer func() { pq.put(q) }()

	// Don't allow a packet to be sent if the deadline has expired,
	// even if the select above chose a different branch.
	select {
	case <-dt.expired:
		return 0, os.ErrDeadlineExceeded
	default:
	}
	if q.writeClosed {
		return 0, ErrClosed
	} else if q.readClosed && q.nBytes >= q.readBufferBytes {
		return 0, os.NewSyscallError("send", syscall.ECONNRESET)
	}

	p := packetPool.Get().(*packet)
	p.buf = append(p.buf[:0], b...)
	p.from = from

	if q.head == nil {
		q.head = p
	} else {
		q.tail.next = p
	}
	q.tail = p
	q.nBytes += len(p.buf)

	return len(b), nil
}

func (pq *packetQueue) recvfrom(dt *deadlineTimer, b []byte, wholePacket bool, checkFrom func(sockaddr) error) (n int, from sockaddr, err error) {
	var q packetQueueState
	var empty chan packetQueueState
	if len(b) == 0 {
		// For consistency with the implementation on Unix platforms,
		// allow a zero-length Read to proceed if the queue is empty.
		// (Without this, TestZeroByteRead deadlocks.)
		empty = pq.empty
	}

	select {
	case <-dt.expired:
		return 0, nil, os.ErrDeadlineExceeded
	case q = <-empty:
	case q = <-pq.ready:
	case q = <-pq.full:
	}
	defer func() { pq.put(q) }()

	if q.readClosed {
		return 0, nil, ErrClosed
	}

	p := q.head
	if p == nil {
		switch {
		case q.writeClosed:
			if q.noLinger {
				return 0, nil, os.NewSyscallError("recvfrom", syscall.ECONNRESET)
			}
			return 0, nil, io.EOF
		case len(b) == 0:
			return 0, nil, nil
		default:
			// This should be impossible: pq.full should only contain a non-empty list,
			// pq.ready should either contain a non-empty list or indicate that the
			// connection is closed, and we should only receive from pq.empty if
			// len(b) == 0.
			panic("net: nil packet list from non-closed packetQueue")
		}
	}

	select {
	case <-dt.expired:
		return 0, nil, os.ErrDeadlineExceeded
	default:
	}

	if checkFrom != nil {
		if err := checkFrom(p.from); err != nil {
			return 0, nil, err
		}
	}

	n = copy(b, p.buf[p.bufOffset:])
	from = p.from
	if wholePacket || p.bufOffset+n == len(p.buf) {
		q.head = p.next
		q.nBytes -= len(p.buf)
		p.clear()
		packetPool.Put(p)
	} else {
		p.bufOffset += n
	}

	return n, from, nil
}

// setReadBuffer sets a soft limit on the number of bytes available to read
// from the pipe.
func (pq *packetQueue) setReadBuffer(bytes int) error {
	if bytes <= 0 {
		return os.NewSyscallError("setReadBuffer", syscall.EINVAL)
	}
	q := pq.get() // Use the queue as a lock.
	q.readBufferBytes = bytes
	pq.put(q)
	return nil
}

type deadlineTimer struct {
	timer   chan *time.Timer
	expired chan struct{}
}

func newDeadlineTimer(deadline time.Time) *deadlineTimer {
	dt := &deadlineTimer{
		timer:   make(chan *time.Timer, 1),
		expired: make(chan struct{}),
	}
	dt.timer <- nil
	dt.Reset(deadline)
	return dt
}

// Reset attempts to reset the timer.
// If the timer has already expired, Reset returns false.
func (dt *deadlineTimer) Reset(deadline time.Time) bool {
	timer := <-dt.timer
	defer func() { dt.timer <- timer }()

	if deadline.Equal(noDeadline) {
		if timer != nil && timer.Stop() {
			timer = nil
		}
		return timer == nil
	}

	d := time.Until(deadline)
	if d < 0 {
		// Ensure that a deadline in the past takes effect immediately.
		defer func() { <-dt.expired }()
	}

	if timer == nil {
		timer = time.AfterFunc(d, func() { close(dt.expired) })
		return true
	}
	if !timer.Stop() {
		return false
	}
	timer.Reset(d)
	return true
}

func sysSocket(family, sotype, proto int) (int, error) {
	return 0, os.NewSyscallError("sysSocket", syscall.ENOSYS)
}

func fakeListen(fd *netFD, laddr sockaddr) (err error) {
	wrapErr := func(err error) error {
		if errno, ok := err.(syscall.Errno); ok {
			err = os.NewSyscallError("listen", errno)
		}
		if errors.Is(err, syscall.EADDRINUSE) {
			return err
		}
		if laddr != nil {
			if _, ok := err.(*AddrError); !ok {
				err = &AddrError{
					Err:  err.Error(),
					Addr: laddr.String(),
				}
			}
		}
		return err
	}

	ffd := newFakeNetFD(fd)
	defer func() {
		if fd.fakeNetFD != ffd {
			// Failed to register listener; clean up.
			ffd.Close()
		}
	}()

	if err := ffd.assignFakeAddr(matchIPFamily(fd.family, laddr)); err != nil {
		return wrapErr(err)
	}

	ffd.fakeAddr = fakeAddr(fd.laddr.(sockaddr))
	switch fd.sotype {
	case syscall.SOCK_STREAM, syscall.SOCK_SEQPACKET:
		ffd.incoming = make(chan []*netFD, 1)
		ffd.incomingFull = make(chan []*netFD, 1)
		ffd.incomingEmpty = make(chan bool, 1)
		ffd.incomingEmpty <- true
	case syscall.SOCK_DGRAM:
		ffd.queue = newPacketQueue(defaultBuffer)
	default:
		return wrapErr(syscall.EINVAL)
	}

	// mangosim: (begin) a Unix socket bound to a path makes a file there.
	made, err := mangosimBindFile(fd.laddr)
	if err != nil {
		return wrapErr(err)
	}
	// mangosim: (end)

	fd.fakeNetFD = ffd
	if _, dup := sockets.LoadOrStore(ffd.fakeAddr, fd); dup {
		fd.fakeNetFD = nil
		// mangosim: (begin) the file is not this socket's.
		if made != "" {
			os.Remove(made)
		}
		// mangosim: (end)
		return wrapErr(syscall.EADDRINUSE)
	}

	// mangosim: (begin) a wildcard bind holds the port's wildcard key too,
	// and an overlap refuses (mangosimWildcardRegister; laddr is the bind
	// before the nil IP became 127.0.0.1). On a refusal the exact
	// registration is undone by the deferred Close (fd.fakeNetFD nil).
	if err := mangosimWildcardRegister(ffd, fd, laddr); err != nil {
		fd.fakeNetFD = nil
		if made != "" {
			os.Remove(made)
		}
		return wrapErr(err)
	}
	// mangosim: (end)

	return nil
}

// mangosim: (begin) mangosimBindFile creates the file a Unix socket bound to
// a path has on Linux, so a test that waits for it to appear, or checks it,
// sees it as it would natively; it returns the path it created, "" for an
// address that has none (no name, or an abstract "@" name, or not Unix). A
// path that exists already is EADDRINUSE, as bind(2) answers. The file is an
// empty regular file on the simulated disk (a stat reports no socket mode);
// UnixListener.Close unlinks it as it unlinks a real one (SetUnlinkOnClose),
// and a unixgram socket leaves it behind, as on Linux. Other errors of the
// create (a fault on the disk) are the bind's, as Linux's would be.
func mangosimBindFile(laddr Addr) (string, error) {
	ua, ok := laddr.(*UnixAddr)
	if !ok || ua == nil || ua.Name == "" || ua.Name[0] == '@' {
		return "", nil
	}
	f, err := os.OpenFile(ua.Name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o777)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", syscall.EADDRINUSE
		}
		if pe, ok := err.(*os.PathError); ok {
			return "", pe.Err
		}
		return "", err
	}
	f.Close()
	return ua.Name, nil
}

// mangosim: (end)

func fakeConnect(ctx context.Context, fd *netFD, laddr, raddr sockaddr) error {
	wrapErr := func(err error) error {
		if errno, ok := err.(syscall.Errno); ok {
			err = os.NewSyscallError("connect", errno)
		}
		if errors.Is(err, syscall.EADDRINUSE) {
			return err
		}
		if terr, ok := err.(interface{ Timeout() bool }); !ok || !terr.Timeout() {
			// For consistency with the net implementation on other platforms,
			// if we don't need to preserve the Timeout-ness of err we should
			// wrap it in an AddrError. (Unfortunately we can't wrap errors
			// that convey structured information, because AddrError reduces
			// the wrapped Err to a flat string.)
			if _, ok := err.(*AddrError); !ok {
				err = &AddrError{
					Err:  err.Error(),
					Addr: raddr.String(),
				}
			}
		}
		return err
	}

	if fd.isConnected {
		return wrapErr(syscall.EISCONN)
	}
	if ctx.Err() != nil {
		return wrapErr(syscall.ETIMEDOUT)
	}

	fd.raddr = matchIPFamily(fd.family, raddr)
	if err := validateResolvedAddr(fd.net, fd.family, fd.raddr.(sockaddr)); err != nil {
		return wrapErr(err)
	}

	if err := fd.fakeNetFD.assignFakeAddr(laddr); err != nil {
		return wrapErr(err)
	}
	fd.fakeNetFD.queue = newPacketQueue(defaultBuffer)

	switch fd.sotype {
	case syscall.SOCK_DGRAM:
		if ua, ok := fd.laddr.(*UnixAddr); !ok || ua.Name != "" {
			fd.fakeNetFD.fakeAddr = fakeAddr(fd.laddr.(sockaddr))
			if _, dup := sockets.LoadOrStore(fd.fakeNetFD.fakeAddr, fd); dup {
				return wrapErr(syscall.EADDRINUSE)
			}
			// mangosim: (begin) the port's wildcard key of a wildcard
			// bind, as fakeListen's (laddr is the bind before the nil IP
			// became 127.0.0.1). On a refusal the exact registration is
			// undone by the fd.Close in fakeSocket.
			if err := mangosimWildcardRegister(fd.fakeNetFD, fd, laddr); err != nil {
				return wrapErr(err)
			}
			// mangosim: (end)
		}
		fd.isConnected = true
		return nil

	case syscall.SOCK_STREAM, syscall.SOCK_SEQPACKET:
	default:
		return wrapErr(syscall.EINVAL)
	}

	// mangosim: the exact key only: a stream socket here is a unixpacket
	// one (a tcp stream goes to the mangosim host, socket above), whose
	// name has no port and no wildcard. A tcp wildcard listener's
	// reachability is the host's (a 0.0.0.0 listen receives for every local
	// address of its family there); the fixture's TestStreamWildcard holds
	// it, and passed on main before the wildcard rule existed.
	fa := fakeAddr(raddr)
	lni, ok := sockets.Load(fa)
	if !ok {
		return wrapErr(syscall.ECONNREFUSED)
	}
	ln := lni.(*netFD)
	if ln.sotype != fd.sotype {
		return wrapErr(syscall.EPROTOTYPE)
	}
	if ln.incoming == nil {
		return wrapErr(syscall.ECONNREFUSED)
	}

	peer := &netFD{
		family:      ln.family,
		sotype:      ln.sotype,
		net:         ln.net,
		laddr:       ln.laddr,
		raddr:       fd.laddr,
		isConnected: true,
	}
	peer.fakeNetFD = newFakeNetFD(fd)
	peer.fakeNetFD.queue = newPacketQueue(defaultBuffer)
	defer func() {
		if fd.peer != peer {
			// Failed to connect; clean up.
			peer.Close()
		}
	}()

	var incoming []*netFD
	select {
	case <-ctx.Done():
		return wrapErr(syscall.ETIMEDOUT)
	case ok = <-ln.incomingEmpty:
	case incoming, ok = <-ln.incoming:
	}
	if !ok {
		return wrapErr(syscall.ECONNREFUSED)
	}

	fd.isConnected = true
	fd.peer = peer
	peer.peer = fd

	incoming = append(incoming, peer)
	if len(incoming) >= listenerBacklog() {
		ln.incomingFull <- incoming
	} else {
		ln.incoming <- incoming
	}
	return nil
}

func (ffd *fakeNetFD) assignFakeAddr(addr sockaddr) error {
	validate := func(sa sockaddr) error {
		if err := validateResolvedAddr(ffd.fd.net, ffd.fd.family, sa); err != nil {
			return err
		}
		ffd.fd.laddr = sa
		return nil
	}

	assignIP := func(addr sockaddr) error {
		var (
			ip   IP
			port int
			zone string
		)
		switch addr := addr.(type) {
		case *TCPAddr:
			if addr != nil {
				ip = addr.IP
				port = addr.Port
				zone = addr.Zone
			}
		case *UDPAddr:
			if addr != nil {
				ip = addr.IP
				port = addr.Port
				zone = addr.Zone
			}
		default:
			return validate(addr)
		}

		if ip == nil {
			ip = IPv4(127, 0, 0, 1)
		}
		switch ffd.fd.family {
		case syscall.AF_INET:
			if ip4 := ip.To4(); ip4 != nil {
				ip = ip4
			}
		case syscall.AF_INET6:
			if ip16 := ip.To16(); ip16 != nil {
				ip = ip16
			}
		}
		if ip == nil {
			return syscall.EINVAL
		}

		if port == 0 {
			var prevPort int32
			portWrapped := false
			nextPort := func() (int, bool) {
				for {
					port := nextPortCounter.Add(1)
					if port <= 0 || port >= 1<<16 {
						// nextPortCounter ran off the end of the port space.
						// Bump it back into range.
						for {
							if nextPortCounter.CompareAndSwap(port, 0) {
								break
							}
							if port = nextPortCounter.Load(); port >= 0 && port < 1<<16 {
								break
							}
						}
						if portWrapped {
							// This is the second wraparound, so we've scanned the whole port space
							// at least once already and it's time to give up.
							return 0, false
						}
						portWrapped = true
						prevPort = 0
						continue
					}

					if port <= prevPort {
						// nextPortCounter has wrapped around since the last time we read it.
						if portWrapped {
							// This is the second wraparound, so we've scanned the whole port space
							// at least once already and it's time to give up.
							return 0, false
						} else {
							portWrapped = true
						}
					}

					prevPort = port
					return int(port), true
				}
			}

			for {
				var ok bool
				port, ok = nextPort()
				if !ok {
					ffd.assignedPort = 0
					return syscall.EADDRINUSE
				}

				ffd.assignedPort = int(port)
				if _, dup := fakePorts.LoadOrStore(ffd.assignedPort, ffd.fd); !dup {
					break
				}
			}
		}

		switch addr.(type) {
		case *TCPAddr:
			return validate(&TCPAddr{IP: ip, Port: port, Zone: zone})
		case *UDPAddr:
			return validate(&UDPAddr{IP: ip, Port: port, Zone: zone})
		default:
			panic("unreachable")
		}
	}

	switch ffd.fd.net {
	case "tcp", "tcp4", "tcp6":
		if addr == nil {
			return assignIP(new(TCPAddr))
		}
		return assignIP(addr)

	case "udp", "udp4", "udp6":
		if addr == nil {
			return assignIP(new(UDPAddr))
		}
		return assignIP(addr)

	case "unix", "unixgram", "unixpacket":
		uaddr, ok := addr.(*UnixAddr)
		if !ok && addr != nil {
			return &AddrError{
				Err:  "non-Unix address for " + ffd.fd.net + " network",
				Addr: addr.String(),
			}
		}
		if uaddr == nil {
			return validate(&UnixAddr{Net: ffd.fd.net})
		}
		return validate(&UnixAddr{Net: ffd.fd.net, Name: uaddr.Name})

	default:
		return &AddrError{
			Err:  syscall.EAFNOSUPPORT.Error(),
			Addr: addr.String(),
		}
	}
}

func (ffd *fakeNetFD) readFrom(p []byte) (n int, sa syscall.Sockaddr, err error) {
	if ffd.queue == nil {
		return 0, nil, os.NewSyscallError("readFrom", syscall.EINVAL)
	}

	n, from, err := ffd.queue.recvfrom(ffd.readDeadline.Load(), p, true, nil)

	if from != nil {
		// Convert the net.sockaddr to a syscall.Sockaddr type.
		var saErr error
		sa, saErr = from.sockaddr(ffd.fd.family)
		if err == nil {
			err = saErr
		}
	}

	return n, sa, err
}

func (ffd *fakeNetFD) readFromInet4(p []byte, sa *syscall.SockaddrInet4) (n int, err error) {
	n, _, err = ffd.queue.recvfrom(ffd.readDeadline.Load(), p, true, func(from sockaddr) error {
		fromSA, err := from.sockaddr(syscall.AF_INET)
		if err != nil {
			return err
		}
		if fromSA == nil {
			return os.NewSyscallError("readFromInet4", syscall.EINVAL)
		}
		*sa = *(fromSA.(*syscall.SockaddrInet4))
		return nil
	})
	return n, err
}

func (ffd *fakeNetFD) readFromInet6(p []byte, sa *syscall.SockaddrInet6) (n int, err error) {
	n, _, err = ffd.queue.recvfrom(ffd.readDeadline.Load(), p, true, func(from sockaddr) error {
		fromSA, err := from.sockaddr(syscall.AF_INET6)
		if err != nil {
			return err
		}
		if fromSA == nil {
			return os.NewSyscallError("readFromInet6", syscall.EINVAL)
		}
		*sa = *(fromSA.(*syscall.SockaddrInet6))
		return nil
	})
	return n, err
}

func (ffd *fakeNetFD) readMsg(p []byte, oob []byte, flags int) (n, oobn, retflags int, sa syscall.Sockaddr, err error) {
	if flags != 0 {
		return 0, 0, 0, nil, os.NewSyscallError("readMsg", syscall.ENOTSUP)
	}
	n, sa, err = ffd.readFrom(p)
	return n, 0, 0, sa, err
}

func (ffd *fakeNetFD) readMsgInet4(p []byte, oob []byte, flags int, sa *syscall.SockaddrInet4) (n, oobn, retflags int, err error) {
	if flags != 0 {
		return 0, 0, 0, os.NewSyscallError("readMsgInet4", syscall.ENOTSUP)
	}
	n, err = ffd.readFromInet4(p, sa)
	return n, 0, 0, err
}

func (ffd *fakeNetFD) readMsgInet6(p []byte, oob []byte, flags int, sa *syscall.SockaddrInet6) (n, oobn, retflags int, err error) {
	if flags != 0 {
		return 0, 0, 0, os.NewSyscallError("readMsgInet6", syscall.ENOTSUP)
	}
	n, err = ffd.readFromInet6(p, sa)
	return n, 0, 0, err
}

func (ffd *fakeNetFD) writeMsg(p []byte, oob []byte, sa syscall.Sockaddr) (n int, oobn int, err error) {
	if len(oob) > 0 {
		return 0, 0, os.NewSyscallError("writeMsg", syscall.ENOTSUP)
	}
	n, err = ffd.writeTo(p, sa)
	return n, 0, err
}

func (ffd *fakeNetFD) writeMsgInet4(p []byte, oob []byte, sa4 *syscall.SockaddrInet4) (n int, oobn int, err error) {
	var sa syscall.Sockaddr
	if sa4 != nil {
		sa = sa4
	}
	return ffd.writeMsg(p, oob, sa)
}

func (ffd *fakeNetFD) writeMsgInet6(p []byte, oob []byte, sa6 *syscall.SockaddrInet6) (n int, oobn int, err error) {
	var sa syscall.Sockaddr
	if sa6 != nil {
		sa = sa6
	}
	return ffd.writeMsg(p, oob, sa)
}

func (ffd *fakeNetFD) writeTo(p []byte, sa syscall.Sockaddr) (n int, err error) {
	raddr := ffd.fd.raddr
	if sa != nil {
		if ffd.fd.isConnected {
			return 0, os.NewSyscallError("writeTo", syscall.EISCONN)
		}
		raddr = ffd.fd.addrFunc()(sa)
	}
	if raddr == nil {
		return 0, os.NewSyscallError("writeTo", syscall.EINVAL)
	}

	// mangosim: (begin) the exact key first, then the wildcard key of the
	// port (mangosimSockLookup), so a send to a specific address reaches a
	// wildcard-bound peer.
	peer, _ := mangosimSockLookup(raddr.(sockaddr), ffd.fd.sotype)
	// mangosim: (end)
	if peer == nil {
		// mangosim: the send found no socket: the host counts it
		// (mangosimUdpMiss) before upstream's silent UDP drop stands.
		mangosimUdpMiss(ffd.fd, raddr)
		if len(ffd.fd.net) >= 3 && ffd.fd.net[:3] == "udp" {
			return len(p), nil
		}
		return 0, os.NewSyscallError("writeTo", syscall.ECONNRESET)
	}
	if peer.queue == nil {
		// mangosim: the socket the send found is gone: counted as the miss
		// it is (mangosimUdpMiss) before upstream's drop stands.
		mangosimUdpMiss(ffd.fd, raddr)
		if len(ffd.fd.net) >= 3 && ffd.fd.net[:3] == "udp" {
			return len(p), nil
		}
		return 0, os.NewSyscallError("writeTo", syscall.ECONNRESET)
	}

	block := true
	if len(ffd.fd.net) >= 3 && ffd.fd.net[:3] == "udp" {
		block = false
	}
	// mangosim: (begin) a wildcard source carries the loopback of the
	// route to the packet's destination (mangosimFromLoopback), on the
	// unconnected send path as Write's send above.
	return peer.queue.send(ffd.writeDeadline.Load(), p, mangosimFromLoopback(raddr, ffd.fd.laddr.(sockaddr)), block)
	// mangosim: (end)
}

func (ffd *fakeNetFD) writeToInet4(p []byte, sa *syscall.SockaddrInet4) (n int, err error) {
	return ffd.writeTo(p, sa)
}

func (ffd *fakeNetFD) writeToInet6(p []byte, sa *syscall.SockaddrInet6) (n int, err error) {
	return ffd.writeTo(p, sa)
}

func (ffd *fakeNetFD) dup() (f *os.File, err error) {
	return nil, os.NewSyscallError("dup", syscall.ENOSYS)
}

func (ffd *fakeNetFD) setReadBuffer(bytes int) error {
	if ffd.queue == nil {
		return os.NewSyscallError("setReadBuffer", syscall.EINVAL)
	}
	ffd.queue.setReadBuffer(bytes)
	return nil
}

// mangosim: (begin) a socket's SO_SNDBUF is accepted, as Linux accepts it
// (it clamps the value, never errors): the simulated network has no send
// buffer to size, so the value is ignored. Upstream answered ENOTSUP, and
// servers that set the buffer then failed (libp2p's webrtc transport:
// "set udp 127.0.0.1:2: setWriteBuffer: operation not supported"). The send
// path keeps upstream's behaviour: there is nothing to size, and a packet a
// full queue cannot take still answers ENOBUFS.
func (ffd *fakeNetFD) setWriteBuffer(bytes int) error {
	return nil
}
// mangosim: (end)

func (ffd *fakeNetFD) setLinger(sec int) error {
	if sec < 0 || ffd.peer == nil {
		return os.NewSyscallError("setLinger", syscall.EINVAL)
	}
	ffd.peer.queue.setLinger(sec > 0)
	return nil
}
