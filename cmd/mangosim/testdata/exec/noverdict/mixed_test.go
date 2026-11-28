package noverdict

// TestMixed sits in its own file so that the line numbers the exec goldens
// print for noverdict_test.go stay put.

import (
	"math/rand/v2"
	"testing"
)

// TestMixed skips at some seeds and makes TestSymlink's unsupported call at
// the others (the seeded rand decides, so the same seeds do the same): one
// test with an inconclusive and an unsupported seed, which only both
// MANGOSIM_INCONCLUSIVE_OK and MANGOSIM_UNSUPPORTED_OK together excuse.
func TestMixed(t *testing.T) {
	if rand.IntN(2) == 0 {
		t.Skip("skipped at this seed")
	}
	TestSymlink(t)
}
