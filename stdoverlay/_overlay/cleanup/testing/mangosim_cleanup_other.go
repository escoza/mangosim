// Added to package testing by mangosim's "cleanup" overlay set
// (stdoverlay/cleanup.go); not part of the Go distribution.

//go:build !wasip1

package testing

// mangosimCleanupHold and mangosimCleanupRelease are no-ops off wasip1: the
// holds only mean something under the mangosim host, which answers
// mangosim.cleanup_hold.
func mangosimCleanupHold() uint32 { return 0 }

func mangosimCleanupRelease(id uint32) {}
