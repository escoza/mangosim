package setupcrash

// The crash-order fixture (exec_setuphold_test.go's TestExecSetupCrashOrders):
// a CrashRecover on both sides of a crashtest.Setup. It is its own package so
// its binary imports crash_arm while testdata/exec/setuphold's stays
// Setup-only (that package's doc comment says why the two do not share).

import (
	"os"
	"path/filepath"
	"testing"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

// storeWrite is the crash fixture's write phase: k1 with its data, synced,
// acked; k2 unsynced after it.
func storeWrite(dir string, ack func(string)) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.Create(filepath.Join(dir, "k1"))
	if err != nil {
		return err
	}
	if _, err := f.WriteString("k1"); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	f.Close()
	ack("k1")
	g, err := os.Create(filepath.Join(dir, "k2"))
	if err != nil {
		return err
	}
	_, err = g.WriteString("k2")
	if cerr := g.Close(); err == nil {
		err = cerr
	}
	return err
}

// storeCheck is the crash fixture's recover phase: every acked key holds its
// own name.
func storeCheck(t *testing.T, c *crashtest.Crash) {
	t.Helper()
	for _, k := range c.Acked() {
		b, err := os.ReadFile(filepath.Join(c.Dir, k))
		if err != nil || string(b) != k {
			t.Errorf("lost acked key %s: %v (%q)", k, err, b)
		}
	}
}

// TestSetupAroundCrash: a CrashRecover inside a Setup: the hold does not
// stop the power loss the helper asks for.
func TestSetupAroundCrash(t *testing.T) {
	crashtest.Setup(t, func() {
		crashtest.CrashRecover(t,
			func(c *crashtest.Crash) {
				if err := storeWrite(c.Dir, c.Ack); err != nil {
					t.Fatalf("write: %v", err)
				}
			},
			func(c *crashtest.Crash) { storeCheck(t, c) })
	})
}

// TestCrashAroundSetup: Setup inside CrashRecover's write: the hold neither
// stops the power loss nor spares the writes their crash candidates.
func TestCrashAroundSetup(t *testing.T) {
	crashtest.CrashRecover(t,
		func(c *crashtest.Crash) {
			crashtest.Setup(t, func() {
				if err := storeWrite(c.Dir, c.Ack); err != nil {
					t.Fatalf("write: %v", err)
				}
			})
		},
		func(c *crashtest.Crash) { storeCheck(t, c) })
}
