// Package udpdep is a dependency (its own module) that dials UDP, the way a
// statsd metrics sink does.
package udpdep

import "net"

func Statsd(addr string) (net.Conn, error) { return net.Dial("udp", addr) }
