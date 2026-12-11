// reachlock_mlock_test.go is the guest test of the go-secure-stdlib/mlock
// v0.1.3 add (upstream's mlock_unavail.go for wasip1, as
// mlock_unavail_wasip1.go): TestRetagUnderHost copies it into a probe module
// over the package's API. Upstream's own answer for a platform without
// Mlockall: Supported is false and LockMemory is nil. An overlay that gave
// wasip1 mlock_unix.go instead (the plan's rejected alternative, planted by
// TestRetagMutants) reports Supported true for a lock nobody holds, which is
// the line this test fails on.

package main

import (
	"fmt"
	"testing"

	"github.com/hashicorp/go-secure-stdlib/mlock"
)

func TestReachMlock(t *testing.T) {
	if mlock.Supported() {
		t.Error("Supported() is true: wasip1 joined the mlock_unix.go build, which claims a lock the simulated node does not hold")
	}
	if err := mlock.LockMemory(); err != nil {
		t.Errorf("LockMemory(): %v, want nil (upstream's answer for a platform without Mlockall)", err)
	}
	fmt.Printf("REACH MLOCK supported=%v lockerr=%v\n", mlock.Supported(), mlock.LockMemory())
}
