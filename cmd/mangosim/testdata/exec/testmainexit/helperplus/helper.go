// Package helperplus has TestPass, a TestMain that prints "TestMain" before
// m.Run(), and a non-inlined helper function named TestHelper.
package helperplus

//go:noinline
func TestHelper(x int) int { return x + 1 }
