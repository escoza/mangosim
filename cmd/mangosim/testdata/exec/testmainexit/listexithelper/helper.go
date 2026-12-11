// Package listexithelper has TestPass, a non-inlined helper named TestHelper,
// and a TestMain that exits 0 only on -test.list (Bug 2041-1b).
package listexithelper

//go:noinline
func TestHelper(x int) int { return x + 1 }
