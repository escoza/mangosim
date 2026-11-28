// Command guest is one node of the lockclient example: node 0 is the lock
// server, every other node is a client that takes the lock -sections times.
package main

import (
	"flag"
	"fmt"
	"time"

	"go.escoza.com/mangosim/examples/lockclient"
	"go.escoza.com/mangosim/simnet"
)

func main() {
	id := flag.Int("id", 0, "node id; 0 is the lock server")
	fixed := flag.Bool("fixed", false, "the server checks fencing tokens on /work")
	sections := flag.Int("sections", 6, "critical sections per client")
	flag.Parse()

	nw := simnet.Net{}
	if *id == 0 {
		fmt.Println("lock server up")
		if err := (&lockclient.Server{Fenced: *fixed}).Serve(nw); err != nil {
			fmt.Println("serve:", err)
		}
		return
	}
	c := lockclient.NewClient(nw, fmt.Sprintf("c%d", *id))
	for i := 0; i < *sections; i++ {
		c.Critical()
		time.Sleep(10 * time.Millisecond)
	}
	fmt.Println("DONE")
	time.Sleep(time.Hour)
}
