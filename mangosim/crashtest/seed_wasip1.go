//go:build wasip1

package crashtest

import "math/rand/v2"

// Under mangosim exec the host may inject a fault into a store call; the
// kit asks it through crashFaulted whether one that can has been, so a
// call's error ends the workload when the host answers yes, and fails the
// test when it answers no.

// defaultSeed is the workload seed when KVWorkload.Seed is 0: one draw from
// the guest's randomness, which the run's seed seeds (docs/concepts.md), so
// a replay or a plan re-run of the seed runs the same workload. It costs no
// host call, and a guest that never calls a workload never draws it.
func defaultSeed() uint64 { return rand.Uint64() }
