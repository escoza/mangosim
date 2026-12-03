// reachlock_pb_test.go is the guest test of the cheggaaa/pb v3.0.8 termutil
// stub (termutil/term_wasip1.go): TestReachFixCStubs copies it into a probe
// module over the package's API. A node has no terminal, so RawModeOn must
// fail and never claim a raw mode it did not set, and TerminalWidth must
// fail; RawModeOff after no RawModeOn is upstream's no-op.

package main

import (
	"testing"

	"github.com/cheggaaa/pb/v3/termutil"
)

func TestReachPbTerm(t *testing.T) {
	if _, err := termutil.TerminalWidth(); err == nil {
		t.Error("TerminalWidth succeeded on a node with no terminal")
	}
	if _, err := termutil.RawModeOn(); err == nil {
		t.Error("RawModeOn succeeded on a node with no terminal")
	}
	if err := termutil.RawModeOff(); err != nil {
		t.Errorf("RawModeOff after no RawModeOn: %v", err)
	}
}
