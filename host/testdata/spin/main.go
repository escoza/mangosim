// Command spin is a test guest that loops without ever yielding to the host
// (no poll_oneoff), which only Config.Ctx can stop.
//
//	-at start    spin at once, before the first yield
//	-at 100ms    sleep 100ms of virtual time, then spin
//	-at never    sleep 50ms, print "FINAL ok" and exit (a guest that finishes)
package main

import (
	"flag"
	"fmt"
	"sync/atomic"
	"time"
)

var stop atomic.Bool

func main() {
	at := flag.String("at", "start", "when to spin: start, a duration, or never")
	flag.Parse()
	if *at == "never" {
		time.Sleep(50 * time.Millisecond)
		fmt.Println("FINAL ok")
		return
	}
	if *at != "start" {
		d, err := time.ParseDuration(*at)
		if err != nil {
			panic(err)
		}
		time.Sleep(d)
	}
	n := 0
	for !stop.Load() {
		n++
	}
	fmt.Println("unreachable", n)
}
