// mangosim build overlay (compat, X7 then X3, MPL 2.0 like the package):
// go-sockaddr v1.0.7 has no route information for wasip1, so the package does
// not build. The routing table of a simulated node is one default route on the
// interface the host names in mangosim.node_addrs (ifaddrs_wasip1.go), so
// GetDefaultInterfaceName answers as route_info_linux.go does on a machine
// with a default route, and a host that names none gets what
// route_info_default.go (js, plan9, nacl) answers.

//go:build wasip1

package sockaddr

// getDefaultIfName is the default interface function for wasip1.
func getDefaultIfName() (string, error) {
	sn, err := nodeInfo()
	if err != nil {
		return "", err
	}
	if sn.defName == "" {
		return "", ErrNoInterface
	}
	return sn.defName, nil
}

func NewRouteInfo() (routeInfo, error) {
	return routeInfo{}, nil
}

// GetDefaultInterfaceName returns the interface name attached to the default
// route on the default interface.
func (ri routeInfo) GetDefaultInterfaceName() (string, error) {
	return getDefaultIfName()
}
