// Package outreplay2 is a second package for exec_outreplay_test.go: its
// TestSkip has the same name as outreplay's.
package outreplay2

import "testing"

func TestSkip(t *testing.T) { t.Skip("another package's skip") }
