package host

import (
	"testing"

	"go.escoza.com/mangosim/internal/finals"
)

// finalsFor parses r's trace with nodes: the test's own Config.RunSpec.Nodes.
// The parser's shape and boundary table lives in internal/finals/finals_test.go (TestOf).
func finalsFor(t *testing.T, r *Result, nodes int) (map[int]string, bool) {
	t.Helper()
	if r == nil {
		t.Fatal("finalsFor: nil Result")
	}
	return finals.Of(r.Trace, nodes)
}
