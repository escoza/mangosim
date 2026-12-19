// Command ifaddrs is a test guest that prints the node's interfaces as
// net.Interfaces, net.InterfaceAddrs and Interface.Addrs report them. Built
// with the stdoverlay "net" set, the interfaces are the node's two (lo, and
// eth0 with the node's own address); without it the wasip1 stub answers
// nothing. One line per interface and one per address:
//
//	IF <index> <name> <mtu> <flags> <mac>
//	ADDR <name> <cidr>
//	FINAL done
//
// TestInterfacesTwoNodes runs it on two nodes: node 1's eth0 is 10.0.0.2
// with a MAC that differs from node 0's, so the table is per node and not a
// constant.
package main

import (
	"fmt"
	"net"
)

func main() {
	ifs, err := net.Interfaces()
	if err != nil {
		fmt.Println("IFERR", err)
		return
	}
	for _, ifc := range ifs {
		mac := ifc.HardwareAddr.String()
		if mac == "" {
			mac = "-" // Linux's lo has no MAC; every IF line keeps its six fields
		}
		fmt.Printf("IF %d %s %d %s %s\n", ifc.Index, ifc.Name, ifc.MTU, ifc.Flags, mac)
		addrs, err := ifc.Addrs()
		if err != nil {
			fmt.Println("ADDRERR", ifc.Name, err)
			continue
		}
		for _, a := range addrs {
			fmt.Println("ADDR", ifc.Name, a.String())
		}
	}
	all, err := net.InterfaceAddrs()
	if err != nil {
		fmt.Println("ALLERR", err)
		return
	}
	for _, a := range all {
		fmt.Println("ALL", a.String())
	}
	fmt.Println("FINAL done")
}
