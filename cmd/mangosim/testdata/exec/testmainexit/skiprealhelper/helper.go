// Package skiprealhelper has TestAlwaysFails, a non-inlined helper named
// TestHelper, and a TestMain that exits 0 before m.Run (Bug 2041-2b).
package skiprealhelper

//go:noinline
func TestHelper(x int) int { return x + 1 }
