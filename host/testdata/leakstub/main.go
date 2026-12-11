// leakstub is the guest of TestLeakSetStubTraceIdentity
// (host/leakstub_test.go). It prints a line after each of three sleeps and
// ends in os.Exit(0), the call the stdoverlay leak set hooks, so a build
// with the set runs the hook on its last step.
package main

import (
	"flag"
	"fmt"
	"os"
	"time"
)

func main() {
	writes := flag.Int("writes", 0, "when > 0, reset spin via 1ms sleep, do N stdout writes, and exit")
	flag.Parse()
	if *writes > 0 {
		// Reset host's n.spin to 0 via a blocking poll_oneoff.
		time.Sleep(time.Millisecond)
		buf := []byte(".")
		for i := 0; i < *writes; i++ {
			_, _ = os.Stdout.Write(buf)
		}
		os.Exit(0)
	}
	for i := 1; i <= 3; i++ {
		time.Sleep(10 * time.Millisecond)
		fmt.Println("line", i)
	}
	os.Exit(0)
}
