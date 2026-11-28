// Command guest is one node of the httpretry example: node 0 is the payment
// server, every other node is a client that makes -payments charges. Build it
// for the simulator with GOOS=wasip1 GOARCH=wasm (sim.Run does that).
package main

import (
	"flag"
	"fmt"
	"math/rand/v2"
	"time"

	"go.escoza.com/mangosim/examples/httpretry"
	"go.escoza.com/mangosim/mangosim"
	"go.escoza.com/mangosim/simnet"
)

func main() {
	id := flag.Int("id", 0, "node id; 0 is the server")
	fixed := flag.Bool("fixed", false, "reserve the idempotency key before charging (no planted bug)")
	payments := flag.Int("payments", 6, "charges per client")
	flag.Parse()

	nw := simnet.Net{}
	if *id == 0 {
		fmt.Println("server up")
		if err := httpretry.NewServer(*fixed).Serve(nw); err != nil {
			fmt.Println("serve:", err)
		}
		return
	}
	c := httpretry.NewClient(nw)
	for i := 0; i < *payments; i++ {
		time.Sleep(time.Duration(rand.Int64N(int64(100 * time.Millisecond))))
		key := fmt.Sprintf("c%d-pay-%d", *id, i) // the same key after a restart
		if _, err := c.Pay(key, 100+i); err != nil {
			fmt.Printf("GIVEUP %s: %v\n", key, err)
			continue
		}
		mangosim.Event("ack", "id", key)
	}
	fmt.Println("DONE")
	time.Sleep(time.Hour)
}
