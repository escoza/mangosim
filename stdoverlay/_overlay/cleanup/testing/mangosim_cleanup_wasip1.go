// Added to package testing by mangosim's "cleanup" overlay set
// (stdoverlay/cleanup.go); not part of the Go distribution.

//go:build wasip1

package testing

// The host's TempDir-cleanup holds (host/arm.go cleanupHold, cleanupRelease).
// The TempDir cleanup opens one before its RemoveAll and releases it on every
// path out, so the removal draws and counts nothing; the host closes and
// reopens the fault window around it like around a crashtest.Setup.
//
// cleanupSet is a host no-op that marks a wasm as built with this set: the
// host's own testdata guest (host/testdata/setuphold) declares the two hold
// imports raw, so they cannot identify the set (Set.Detect). The var below
// calls it always; the host neither traces it nor spends time on it.
//
//go:wasmimport mangosim cleanup_set
func mangosimCleanupSet() uint32

var _ = mangosimCleanupSet()

//go:wasmimport mangosim cleanup_hold
func mangosimCleanupHold() uint32

//go:wasmimport mangosim cleanup_release
func mangosimCleanupRelease(id uint32)
