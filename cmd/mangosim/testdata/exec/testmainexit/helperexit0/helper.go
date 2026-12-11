// Package helperexit0 has zero real tests, non-inlined helpers named TestHelper
// and TestHelperAddr (address taken), and a TestMain that exits 0 before m.Run
// (Bug 2041-2a).
package helperexit0

//go:noinline
func TestHelper(x int) int { return x + 1 }

//go:noinline
func TestHelperAddr(x int) int { return x + 2 }

//go:noinline
func normalHelper(x int) int { return x + 3 }

// HelperFn keeps TestHelperAddr's funcval live in initial memory.
var HelperFn = TestHelperAddr

// NonTestTable keeps a non-Test* {Name, F} entry in initial memory so
// declaredFallback's isTestFunc filter is exercised even when TestMain exits 0.
var NonTestTable = []struct {
	Name string        // function name
	F    func(int) int // function value
}{
	{"normalHelper", normalHelper},
}
