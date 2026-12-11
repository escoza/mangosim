// Package tablehelper has a non-test helper stored in a static {Name, F}
// struct table (mimicking testing.InternalTest in initial memory) to exercise
// declaredFallback's runtime probe and per-candidate filter.
package tablehelper

//go:noinline
func TestTableHelper(x int) int { return x + 1 }

//go:noinline
func normalHelper(x int) int { return x + 2 }

// FakeReg mimics the {Name string, F funcval} layout of testing.InternalTest.
var FakeReg = []struct {
	Name string        // function name
	F    func(int) int // function value
}{
	{"TestTableHelper", TestTableHelper},
	{"normalHelper", normalHelper},
}
