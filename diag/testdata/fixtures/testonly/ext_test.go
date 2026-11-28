package testonly_test

import (
	"testing"

	_ "go.escoza.com/mangosim/diag/testdata/fixtures/udp" // imported by the external test only
)

// maxDepth is declared in an amd64 and an arm64 test file only.
func TestDepth(t *testing.T) { _ = maxDepth }
