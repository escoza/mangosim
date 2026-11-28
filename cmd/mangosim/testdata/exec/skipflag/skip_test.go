// Package skipflag is the fixture of TestExecSkipFlag (bug hunt 2026-11-03,
// BH1): go test -skip excludes tests from the run.
package skipflag

import "testing"

func TestA(t *testing.T) {}

func TestB(t *testing.T) {}

func TestC(t *testing.T) {
	t.Run("x", func(t *testing.T) {})
	t.Run("y", func(t *testing.T) {})
}
