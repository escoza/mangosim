// Command yieldlong is the Config.Watchdog negative probe
// (host/watchdog_test.go): a guest that computes for a long wall time in
// total but makes a host call (a 1 ms virtual sleep) after every short
// slice of work, so no single scheduler step runs long.
//
//	-rounds N  slices of work (0 = forever)
//	-work N    loop iterations per slice
package main

import (
	"flag"
	"fmt"
	"time"
)

func main() {
	rounds := flag.Int("rounds", 1000, "slices of work, 0 = forever")
	work := flag.Int("work", 20000, "loop iterations per slice")
	flag.Parse()
	x := uint64(1)
	for i := 0; *rounds == 0 || i < *rounds; i++ {
		for j := 0; j < *work; j++ {
			x = x*6364136223846793005 + uint64(j)
		}
		time.Sleep(time.Millisecond)
	}
	fmt.Println("FINAL ok", x)
}
