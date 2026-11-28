// mangosim build overlay (compat, X7): go-sockaddr v1.0.0 has no route
// information for wasip1, so the package does not build. v1.0.0's
// route_info_default.go (android, nacl, plan9) answers "No default interface
// found (unsupported platform)" but does not define routeInfo or
// NewRouteInfo, which only the OS files do, so this file defines both with
// the same answer. A guest has no routing table. (MPL 2.0, like the
// package.)

//go:build wasip1

package sockaddr

import "errors"

type routeInfo struct {
	cmds map[string][]string
}

// NewRouteInfo returns the route information of a platform without any.
func NewRouteInfo() (routeInfo, error) {
	return routeInfo{}, nil
}

// GetDefaultInterfaceName returns the interface name attached to the default
// route on the default interface.
func (ri routeInfo) GetDefaultInterfaceName() (string, error) {
	return "", errors.New("No default interface found (unsupported platform)")
}
