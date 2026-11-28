// Added to package runtime by mangosim's "yield" overlay set
// (stdoverlay/yield.go); not part of the Go distribution.

package runtime

import _ "unsafe" // go:linkname

// sync_mangosimYield and time_mangosimYield give packages sync and time the yield
// point the set inserts into their lock and clock functions. mangosimYield is
// a no-op off wasip1 (mangosim_yield_other.go).
//
//go:linkname sync_mangosimYield sync.mangosimYield
func sync_mangosimYield() { mangosimYield() }

//go:linkname time_mangosimYield time.mangosimYield
func time_mangosimYield() { mangosimYield() }
