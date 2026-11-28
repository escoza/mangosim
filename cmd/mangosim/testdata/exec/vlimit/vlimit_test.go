// Package vlimit is the MANGOSIM_VIRTUAL_LIMIT fixture
// (TestExecVirtualLimitFlakyOK): TestSometimesLong sleeps an hour of virtual
// time at about half the seeds (math/rand is seeded from random_get, so from
// the seed) and passes at the others. Built for wasip1 only.
package vlimit

import (
	"math/rand"
	"testing"
	"time"
)

func TestSometimesLong(t *testing.T) {
	if rand.Intn(2) == 0 {
		time.Sleep(time.Hour) // virtual
	}
}
