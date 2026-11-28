package shard

import (
	"sync"
	"sync/atomic"
)

// ForEachSeed runs fn once per seed in r on min(jobs, r.Count()) goroutines
// (jobs below 1 means one worker) and returns when all have finished. Seeds
// are handed out in increasing order from one atomic counter, as the sweep
// loops did. When fn returns false, no worker takes another seed: the false
// sets a shared stop flag that every worker checks before each hand-out.
// Seeds already taken by other workers may finish. It takes no context: a
// caller that must stop on cancellation or record results keeps its own
// loop (Run).
func ForEachSeed(jobs int, r SeedRange, fn func(seed uint64) bool) {
	n := min(max(jobs, 1), r.Count())
	var next atomic.Uint64
	next.Store(r.First)
	var stop atomic.Bool // set by the first false; ends every worker's hand-out
	var wg sync.WaitGroup
	for w := 0; w < n; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if stop.Load() {
					return
				}
				seed := next.Add(1) - 1
				if seed > r.Last || seed < r.First { // seed < r.First: wrapped
					return
				}
				if !fn(seed) {
					stop.Store(true)
					return
				}
			}
		}()
	}
	wg.Wait()
}
