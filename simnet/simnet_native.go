//go:build !wasip1

package simnet

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// Net maps node addresses "nX:port" to 127.0.0.1:(port+1000*X) so the same
// guest code can run natively, as 3 OS processes, for the baseline.
type Net struct {
	ID int // node index X in "nX"; offsets every port by 1000*ID
}

func hostPort(id, port int) string { return fmt.Sprintf("127.0.0.1:%d", port+1000*id) }

func (n Net) Listen(port int) (net.Listener, error) {
	return net.Listen("tcp", hostPort(n.ID, port))
}

func (n Net) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	h, p, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	id, err := strconv.Atoi(strings.TrimPrefix(h, "n"))
	if err != nil {
		return nil, err
	}
	port, _ := strconv.Atoi(p)
	var d net.Dialer
	return d.DialContext(ctx, "tcp", hostPort(id, port))
}

// ListenPacket binds a UDP socket on the same 127.0.0.1:(port+1000*X) mapping
// as Listen. Natively there is no simulated address space, so the host part
// of address is ignored.
//
// Experimental: UDP may change or be removed in any 0.x release.
func (n Net) ListenPacket(network, address string) (net.PacketConn, error) {
	_, p, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(p)
	if err != nil {
		return nil, err
	}
	return net.ListenPacket(network, hostPort(n.ID, port))
}
