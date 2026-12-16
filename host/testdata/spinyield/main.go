// Command spinyield is a test guest that spin-waits on a condition no other
// goroutine ever sets, yielding with a time.Sleep each turn. Each sleep is a
// poll_oneoff whose deadline the virtual clock reaches at once, so every turn
// ends a scheduler step while virtual time advances by only the sleep: many
// steps, a nearly frozen clock, the shape host/spinwatch.go reports at a
// wall timeout (TestStoppedSpinReport). Built for wasip1 only.
//
//	-mode spin    sleep 20us a turn, forever (a spin-wait that yields)
//	-mode sleep   sleep 2ms a turn, forever (only slow: its waits are real,
//	              milliseconds each, so virtual time advances with them)
//	-mode busy    two goroutines hand values over unbuffered channels and
//	              read the clock a turn, no timers (CPU-bound work that never
//	              waits: it takes scheduler steps only when Config.SpinYield
//	              forces a wait, so the counter-case row arms it)
//	-mode never   sleep 50ms, print "FINAL ok" and exit (a guest that finishes)
package main

import (
	"flag"
	"fmt"
	"time"
)

func main() {
	mode := flag.String("mode", "spin", "how to wait: spin, sleep, or never")
	flag.Parse()
	if *mode == "never" {
		time.Sleep(50 * time.Millisecond)
		fmt.Println("FINAL ok")
		return
	}
	if *mode == "busy" {
		in, out := make(chan int), make(chan int)
		go func() {
			for v := range in {
				_ = time.Now().UnixNano() // a host call a turn, no timer
				out <- v
			}
		}()
		for i := 0; ; i++ {
			in <- i
			<-out
		}
	}
	d := 20 * time.Microsecond
	if *mode == "sleep" {
		d = 2 * time.Millisecond
	}
	for {
		time.Sleep(d)
	}
}
