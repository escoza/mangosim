// Package grpcpool is gallery example (b): a pool of stock grpc-go clients
// calling a service that restarts, over the simulated network. The guest's
// watchdog prints VIOLATION when a call is stuck for longer than Budget.
//
// PLANTED BUG (Pool.Fixed == false): calls have no deadline and use
// WaitForReady, so a call to a dead server never returns. The fix drops
// WaitForReady and gives every call a WithTimeout shorter than Budget.
package grpcpool

import (
	"context"
	"net"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

const (
	Port   = 9090                   // the service listens on node 1, "n1:9090"
	Budget = 800 * time.Millisecond // no call may be in flight longer than this
)

// Net is the seam to the (simulated) network.
type Net interface {
	Dial(ctx context.Context, network, addr string) (net.Conn, error)
}

// Pool is a round-robin pool of client connections to one address.
type Pool struct {
	Fixed bool               // a deadline on every call (the fix)
	conns []*grpc.ClientConn // client connections, one per slot
	next  atomic.Uint32      // round-robin cursor
}

// NewPool opens n connections to addr (grpc dials lazily).
func NewPool(nw Net, addr string, n int, fixed bool) (*Pool, error) {
	p := &Pool{Fixed: fixed}
	for i := 0; i < n; i++ {
		cc, err := grpc.NewClient("passthrough:///"+addr,
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithContextDialer(func(ctx context.Context, a string) (net.Conn, error) { return nw.Dial(ctx, "tcp", a) }))
		if err != nil {
			return nil, err
		}
		p.conns = append(p.conns, cc)
	}
	return p, nil
}

// Check calls the health service on the next pooled connection.
func (p *Pool) Check() error {
	cc := p.conns[int(p.next.Add(1))%len(p.conns)]
	ctx, opts := context.Background(), []grpc.CallOption{grpc.WaitForReady(true)}
	if p.Fixed {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, Budget/2)
		defer cancel()
		opts = nil
	}
	_, err := healthpb.NewHealthClient(cc).Check(ctx, &healthpb.HealthCheckRequest{}, opts...)
	return err
}
