// Command guest is one node of the cachemutex example. Node 0 runs the
// workload on a cache from several goroutines at once; node 1 is the oracle
// and runs the same calls one after another. Each prints its final cache
// state as a FINAL line, and mangosim's sweep flags a seed whose nodes end in
// different states. A caller that got two values for one key also prints
// VIOLATION.
package main

import (
	"flag"
	"fmt"
	"sync"
	"time"

	"go.escoza.com/mangosim/examples/cachemutex"
)

const (
	callers = 4 // goroutines asking at once
	rounds  = 3 // GetOrLoad calls per caller, over the same keys
)

var keys = []string{"a", "b", "c"}

func main() {
	id := flag.Int("id", 0, "node id")
	fixed := flag.Bool("fixed", false, "hold the lock across the load")
	flag.Parse()

	c := cachemutex.New(*fixed)
	var mu sync.Mutex
	seen := map[string]int{} // first value any caller got for a key
	call := func(key string) {
		v := c.GetOrLoad(key)
		mu.Lock()
		defer mu.Unlock()
		if first, ok := seen[key]; ok && first != v {
			fmt.Printf("VIOLATION node %d: key %s returned %d and %d\n", *id, key, first, v)
		}
		seen[key] = v
	}
	if *id == 0 {
		var wg sync.WaitGroup
		for g := 0; g < callers; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for r := 0; r < rounds; r++ {
					for _, k := range keys {
						call(k)
					}
				}
			}()
		}
		wg.Wait()
	} else {
		for g := 0; g < callers*rounds; g++ {
			for _, k := range keys {
				call(k)
			}
		}
	}
	time.Sleep(time.Second) // both nodes print at the same virtual time
	fmt.Printf("FINAL %s\n", c.State())
}
