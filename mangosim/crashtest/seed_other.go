//go:build !wasip1

package crashtest

// No host: no fault can be injected (crashFaulted answers false, so a
// store call's error fails the test), and the workload seed is fixed so
// that a native run and the -race step repeat the same operations.

// defaultSeed is the workload seed when KVWorkload.Seed is 0: 1.
func defaultSeed() uint64 { return 1 }
