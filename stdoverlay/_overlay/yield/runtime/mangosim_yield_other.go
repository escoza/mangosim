// Added to package runtime by mangosim's "yield" overlay set
// (stdoverlay/yield.go); not part of the Go distribution.

//go:build !wasip1

package runtime

// mangosimYield is a no-op off wasip1: the set's yield points only mean
// something under the mangosim host, which answers mangosim.yield_seed.
func mangosimYield() {}
