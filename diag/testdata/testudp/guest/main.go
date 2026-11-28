// Command guest calls UDP APIs in its own module.
package main

import (
	"fmt"
	"net"
)

func main() {
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	fmt.Println("listen:", err, c != nil)
}
