package deadlib

import "testing"

// TestTestOnly reaches testOnly, as a test reaches test-only code in the
// tree.
func TestTestOnly(t *testing.T) {
	if testOnly() != 1 {
		t.Fatal("testOnly")
	}
}
