// Command finalsguest is the sim tests' FINAL-line guest: nodes 0, 1 and 2
// print the same FINAL line and exit, node 3 prints none. It drives
// runCfg -> Converge at node counts other than 3: a 2-node run converges,
// and a 4-node run has node 3 missing its FINAL line.
package main

import (
	"flag"
	"fmt"
)

func main() {
	id := flag.Int("id", 0, "node id")
	flag.Parse()
	if *id < 3 {
		fmt.Println("FINAL x")
	}
}
