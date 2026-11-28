//go:build wasip1

// Package simnet is the guest-side shim: the ONLY non-standard code a guest
// needs. WASI preview 1 has sock_accept/recv/send/shutdown but no way to
// create a socket (no socket/bind/listen/connect), so Go's net.Listen/net.Dial
// cannot reach the host on wasip1. We add two host imports that return a
// socket fd, then wrap it with the standard net.FileListener / net.FileConn.
// From there on, all I/O goes through Go's own netpoller on wasip1
// (fd_read/fd_write/sock_accept + poll_oneoff), which the host controls.
package simnet

import (
	"context"
	"net"
	"os"
	"syscall"
	"unsafe"
)

//go:wasmimport mangosim sock_listen
func sock_listen(port int32, fd unsafe.Pointer) int32

//go:wasmimport mangosim sock_dial
func sock_dial(addr unsafe.Pointer, addrLen int32, fd unsafe.Pointer) int32

type Net struct{}

func (Net) Listen(port int) (net.Listener, error) {
	var fd int32
	if e := sock_listen(int32(port), unsafe.Pointer(&fd)); e != 0 {
		return nil, &net.OpError{Op: "listen", Net: "tcp", Err: syscall.Errno(e)}
	}
	f := os.NewFile(uintptr(fd), "simlisten")
	defer f.Close()
	return net.FileListener(f)
}

func (Net) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	var fd int32
	b := []byte(addr)
	if e := sock_dial(unsafe.Pointer(&b[0]), int32(len(b)), unsafe.Pointer(&fd)); e != 0 {
		return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.Errno(e)}
	}
	f := os.NewFile(uintptr(fd), "simconn")
	defer f.Close()
	return net.FileConn(f)
}
