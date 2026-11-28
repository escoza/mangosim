// Package udp opens UDP sockets. It compiles for wasip1 and fails when it runs.
package udp

import "net"

func Listen() (net.PacketConn, error) { return net.ListenPacket("udp", "127.0.0.1:0") }

func Dial(a *net.UDPAddr) (*net.UDPConn, error) { return net.DialUDP("udp", nil, a) }

func Server() (*net.UDPConn, error) {
	return net.ListenUDP("udp", &net.UDPAddr{})
}
