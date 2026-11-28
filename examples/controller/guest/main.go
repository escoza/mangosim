// Command guest is one node of the controller example: node 0 is the API
// server, node 1 runs the controller.
package main

import (
	"flag"
	"fmt"
	"time"

	"go.escoza.com/mangosim/examples/controller"
	"go.escoza.com/mangosim/simnet"
)

func main() {
	id := flag.Int("id", 0, "node id; 0 is the API server")
	fixed := flag.Bool("fixed", false, "serialise reconciles and count expectations")
	flag.Parse()

	nw := simnet.Net{}
	if *id == 0 {
		fmt.Println("api server up")
		if err := (&controller.APIServer{}).Serve(nw); err != nil {
			fmt.Println("serve:", err)
		}
		return
	}
	go controller.NewController(nw, *fixed).Run()
	time.Sleep(time.Hour)
}
