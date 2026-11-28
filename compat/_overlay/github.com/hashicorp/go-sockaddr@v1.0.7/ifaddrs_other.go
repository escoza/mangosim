// mangosim build overlay (compat, X3): the other platforms keep asking
// the net package, as upstream's GetAllInterfaces does (MPL 2.0 like the
// package).

//go:build !wasip1

package sockaddr

import "net"

func interfaces() ([]net.Interface, error) { return net.Interfaces() }

func interfaceAddrs(i net.Interface) ([]net.Addr, error) { return i.Addrs() }
