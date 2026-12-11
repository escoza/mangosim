// Package regkinds exercises static test-registration detection across every
// Go test kind (internal Test, external _test Test, Fuzz, Example with and
// without Output, Benchmark, TestMain, direct helper, and address-taken helper).
package regkinds

//go:noinline
func TestHelper(x int) int { return x + 1 }

//go:noinline
func TestHelperAddr(x int) int { return x + 2 }

// HelperFn keeps TestHelperAddr's funcval live in initial memory.
var HelperFn = TestHelperAddr
