// Command mainudp is a main package that opens a UDP socket.
package main

import "net"

func main() { _, _ = net.ListenUDP("udp", &net.UDPAddr{}) }
