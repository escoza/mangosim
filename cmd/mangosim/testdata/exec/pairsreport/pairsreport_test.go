// Package pairsreport is the fixture of the pair report's all-seen,
// missing-only and no-pair forms (exec_pairs_report_test.go). Its tests pass,
// so they write no trace file: the report reads the pairs from the run's
// in-memory trace, as it reads the knobs.
package pairsreport

import (
	"testing"

	"go.escoza.com/mangosim/mangosim"
)

// TestAllSeen declares Put-while-flush and reaches it: the Put starts while
// the flush runs. It passes.
func TestAllSeen(t *testing.T) {
	mangosim.Want("Put", "flush")
	mangosim.Begin("flush")
	end := mangosim.Op("Put")
	end()
	mangosim.End("flush")
}

// TestMissing declares Get-while-compaction and reaches it in no seed: no
// compaction begins. It passes, so without MANGOSIM_PAIRS_REQUIRE the package
// exits 0.
func TestMissing(t *testing.T) {
	mangosim.Want("Get", "compaction")
}

// TestNoPairs declares and reaches no pair: the report must leave it out, so
// its bytes are the ones a run without the markers writes.
func TestNoPairs(t *testing.T) {}

// TestNoPairsFail fails on purpose and declares and reaches no pair: it has
// a summary row, and the summary must still print no pairs line for it.
func TestNoPairsFail(t *testing.T) {
	t.Fatal("planted")
}
