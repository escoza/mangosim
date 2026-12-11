// schedprobe is the guest the host sched tests build with the stdoverlay
// sched set (TestSchedSpanPlacesChangePoints, TestSchedSpanRefusesOldGuest):
// four goroutines are runnable at once, so the set's hook draws PCT's change
// points, and the program terminates on its own.
package main

import "fmt"

func main() {
	done := make(chan int)
	for i := 0; i < 4; i++ {
		go func(i int) { done <- i }(i)
	}
	for i := 0; i < 4; i++ {
		fmt.Println(<-done)
	}
}
