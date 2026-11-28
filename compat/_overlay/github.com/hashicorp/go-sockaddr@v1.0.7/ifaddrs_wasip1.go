// mangosim build overlay (compat, X3, MPL 2.0 like the package): on
// wasip1 the net package has no interfaces, so the node's simulated ones come
// from the host's mangosim.node_addrs import. The answer is the one a Linux
// machine on that network would give: a loopback interface and eth0 with the
// node's address, which is what GetPrivateIP and GetInterfaceIP look for.

//go:build wasip1

package sockaddr

import (
	"net"
	"strings"
	"unsafe"
)

//go:wasmimport mangosim node_addrs
func node_addrs(buf unsafe.Pointer, capacity int32, n unsafe.Pointer) int32

// simNode is the host's description of this node: interface names with their
// CIDR addresses, in order, and the name of the interface with the default
// route.
type simNode struct {
	names   []string
	addrs   map[string][]net.Addr
	defName string
}

// nodeInfo asks the host. It is cheap and the answer never changes for a node,
// but is not cached, so a restarted node needs no invalidation.
func nodeInfo() (simNode, error) {
	buf := make([]byte, 512)
	var n uint32
	if e := node_addrs(unsafe.Pointer(&buf[0]), int32(len(buf)), unsafe.Pointer(&n)); e != 0 {
		return simNode{}, ErrNoInterface
	}
	sn := simNode{addrs: map[string][]net.Addr{}}
	for _, line := range strings.Split(string(buf[:n]), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		if f[0] == "default" {
			sn.defName = f[1]
			continue
		}
		ip, ipnet, err := net.ParseCIDR(f[1])
		if err != nil {
			return simNode{}, err
		}
		if _, ok := sn.addrs[f[0]]; !ok {
			sn.names = append(sn.names, f[0])
		}
		sn.addrs[f[0]] = append(sn.addrs[f[0]], &net.IPNet{IP: ip, Mask: ipnet.Mask})
	}
	return sn, nil
}

func interfaces() ([]net.Interface, error) {
	sn, err := nodeInfo()
	if err != nil {
		return nil, err
	}
	var ifs []net.Interface
	for i, name := range sn.names {
		ifi := net.Interface{Index: i + 1, Name: name, MTU: 1500, Flags: net.FlagUp | net.FlagRunning | net.FlagBroadcast | net.FlagMulticast}
		if name == "lo" {
			ifi.MTU, ifi.Flags = 65536, net.FlagUp|net.FlagRunning|net.FlagLoopback
		} else if ip := sn.addrs[name][0].(*net.IPNet).IP.To4(); ip != nil {
			ifi.HardwareAddr = net.HardwareAddr{0x02, 0, ip[0], ip[1], ip[2], ip[3]}
		}
		ifs = append(ifs, ifi)
	}
	return ifs, nil
}

func interfaceAddrs(i net.Interface) ([]net.Addr, error) {
	sn, err := nodeInfo()
	if err != nil {
		return nil, err
	}
	return sn.addrs[i.Name], nil
}
