//go:build !linux

package main

import (
	"fmt"
	"net"
)

// Off Linux the probe only builds; the queue and TCP_INFO reads report as unreadable.

func listen(addr string) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("tcpgap: listen %s: %w", addr, err)
	}
	return ln, nil
}

func dial(addr string) (net.Conn, error) {
	c, err := net.Dial("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("tcpgap: dial %s: %w", addr, err)
	}
	return c, nil
}

func outq(net.Conn) int64 {
	return -1
}

func bufInfo(net.Conn) string {
	return "sndbuf=-1 rcvbuf=-1"
}

func bufInfoKeyed(_ net.Conn, p string) string {
	return p + "sndbuf=-1 " + p + "rcvbuf=-1"
}

func tcpInfo(net.Conn) string {
	return "na=1"
}
