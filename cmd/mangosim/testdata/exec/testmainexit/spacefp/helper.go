// Package spacefp has real tests plus a non-inlined helper named Test_Helper,
// with no TestMain, to test Bug 2041-1a (-test.run with a space).
package spacefp

//go:noinline
func Test_Helper(x int) int { return x + 1 }
