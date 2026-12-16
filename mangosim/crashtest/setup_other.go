//go:build !wasip1

package crashtest

// No host, no hold: Setup's calls are no-ops, so under plain `go test` it
// only calls f. The id is fixed: there is nothing to name.

func setupHold() uint32 { return 0 }

func setupRelease(id uint32, abnormal bool) {}
