// Package pairs is the fixture of the pair coverage's exec test
// (exec_pairs_test.go): a test that declares two pairs, reaches one and then
// fails on purpose, so mangosim exec keeps a trace for every seed.
package pairs

import (
	"sync"
	"testing"

	"go.escoza.com/mangosim/mangosim"
)

// TestPairs declares the pairs Put-while-flush and Get-while-compaction and
// reaches the first only: a Put starts while a flush runs, and the Get
// starts after the flush ended, so it overlaps nothing (compaction never
// begins). It then fails on purpose.
func TestPairs(t *testing.T) {
	mangosim.Want("Put", "flush")
	mangosim.Want("Get", "compaction")
	mangosim.Begin("flush")
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		end := mangosim.Op("Put")
		end()
	}()
	wg.Wait() // the Put's lines are written before the flush ends
	mangosim.End("flush")
	end := mangosim.Op("Get")
	end()
	t.Fatal("planted")
}
