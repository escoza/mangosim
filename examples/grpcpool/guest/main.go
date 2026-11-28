// Command guest is one node of the grpcpool example. Node 1 serves the gRPC
// health service; node 0 (never faulted) calls it through a pool every 50 ms
// and watches for a call that has been in flight longer than the budget.
package main

import (
	"flag"
	"fmt"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"go.escoza.com/mangosim/simnet"
	"grpcpool"
)

func main() {
	id := flag.Int("id", 0, "node id")
	fixed := flag.Bool("fixed", false, "per-call deadline")
	flag.Parse()
	nw := simnet.Net{}
	if *id == 1 {
		l, err := nw.Listen(grpcpool.Port)
		if err != nil {
			panic(err)
		}
		s := grpc.NewServer()
		healthpb.RegisterHealthServer(s, health.NewServer())
		s.Serve(l)
		return
	}
	time.Sleep(100 * time.Millisecond)
	p, err := grpcpool.NewPool(nw, fmt.Sprintf("n1:%d", grpcpool.Port), 2, *fixed)
	if err != nil {
		panic(err)
	}
	var started atomic.Int64 // virtual ns when the call in flight began, 0 if none
	go func() {              // the watchdog
		for range time.Tick(50 * time.Millisecond) {
			if s := started.Load(); s != 0 && time.Since(time.Unix(0, s)) > grpcpool.Budget {
				fmt.Printf("VIOLATION grpcpool: a call has been stuck for %v\n", time.Since(time.Unix(0, s)).Round(time.Millisecond))
				return
			}
		}
	}()
	for i := 0; ; i++ {
		started.Store(time.Now().UnixNano())
		err := p.Check()
		started.Store(0)
		if err == nil {
			fmt.Printf("OK %d\n", i)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
