// Package helperonly has no real tests, only a non-inlined helper function
// whose name matches isTestFunc (present in pclntab).
package helperonly

//go:noinline
func TestHelper(x int) int { return x + 1 }
