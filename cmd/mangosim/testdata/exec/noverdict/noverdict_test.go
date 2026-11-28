// Package noverdict is the fixture of the NO VERDICT line (TestExecNoVerdict,
// TestExecNoVerdictGoTest, the exec/no-verdict-* goldens): one test per
// outcome that keeps a run from a verdict, a pass, a failure, and one test
// whose seeds mix two such outcomes. Built for wasip1 only.
package noverdict

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPass(t *testing.T) {}

// TestSymlink calls os.Symlink (path_symlink), which the host does not
// implement: mangosim exec ends the guest there, so the test is unsupported.
func TestSymlink(t *testing.T) {
	if err := os.Symlink("x", filepath.Join(t.TempDir(), "l")); err != nil {
		t.Fatal(err)
	}
}

// TestSkip skips: inconclusive, with the typed skip field set.
func TestSkip(t *testing.T) { t.Skip("needs a real network") }

// TestExitZero exits 0 before its verdict: inconclusive, not a skip. Run it
// without -test.paniconexit0 (with it, the exit panics and the test fails).
func TestExitZero(t *testing.T) { os.Exit(0) }

func TestFail(t *testing.T) { t.Fatal("got 1, want 2") }
