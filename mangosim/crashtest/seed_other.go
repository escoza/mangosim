//go:build !wasip1

package crashtest

// native: no host injects a fault, so a store call's error is the store's
// own failure, and the workload seed is fixed so that a native run and the
// -race step repeat the same operations.
const native = true

// defaultSeed is the workload seed when KVWorkload.Seed is 0: 1.
func defaultSeed() uint64 { return 1 }
