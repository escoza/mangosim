// Package crashhelper is the fixture of the crash helper's exec tests
// (exec_crash_test.go): a recover that always fails, a scope opened inside
// another, a plain fail, two sequential scopes, and a scope with no disk ops.
package crashhelper

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

// TestRecoverAlwaysFails fails with and without a crash: fail, never
// fault-fail.
func TestRecoverAlwaysFails(t *testing.T) {
	crashtest.CrashRecover(t,
		func(c *crashtest.Crash) {
			if err := os.WriteFile(filepath.Join(c.Dir, "a"), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			c.Ack("a")
		},
		func(c *crashtest.Crash) {
			t.Errorf("recover always fails (crashed: %v)", c.Crashed())
		})
}

// TestRecoverAlwaysFailsOneOp is TestRecoverAlwaysFails with a write that
// makes exactly one disk-modifying call (one Mkdir = one candidate), so
// shrink -exec exercises the one-candidate boundary of crash_end's
// c.ops > c.first guard.
func TestRecoverAlwaysFailsOneOp(t *testing.T) {
	crashtest.CrashRecover(t,
		func(c *crashtest.Crash) {
			if err := os.Mkdir(filepath.Join(c.Dir, "d"), 0o755); err != nil {
				t.Fatal(err)
			}
			c.Ack("d")
		},
		func(c *crashtest.Crash) {
			t.Errorf("recover always fails (crashed: %v)", c.Crashed())
		})
}

// TestNestedScope opens a second scope inside the first one's write: the
// host refuses it (EBUSY) and the helper fails the test naming the cause.
func TestNestedScope(t *testing.T) {
	crashtest.CrashRecover(t,
		func(c *crashtest.Crash) {
			if err := os.WriteFile(filepath.Join(c.Dir, "a"), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			crashtest.CrashRecover(t, func(*crashtest.Crash) {}, func(*crashtest.Crash) {})
		},
		func(c *crashtest.Crash) {})
}

// TestPlainFail fails without calling the helper: under no fault profile it
// injects nothing, so it has no faults.json and no faults-off baseline.
func TestPlainFail(t *testing.T) {
	t.Error("plain failure")
}

// TestTwoScopes calls CrashRecover twice; each write writes its key with no
// fsync (the buggy store) and acks it, so each crash after the write loses
// an acked key.
func TestTwoScopes(t *testing.T) {
	for i := range 2 {
		key := fmt.Sprintf("k%d", i)
		crashtest.CrashRecover(t,
			func(c *crashtest.Crash) {
				if err := os.WriteFile(filepath.Join(c.Dir, key), []byte(key), 0o644); err != nil {
					t.Fatal(err)
				}
				c.Ack(key)
			},
			func(c *crashtest.Crash) {
				for _, k := range c.Acked() {
					if _, err := os.Stat(filepath.Join(c.Dir, k)); err != nil {
						t.Errorf("lost acked key %s", k)
					}
				}
			})
	}
}

// TestNoDiskOps opens a crash scope whose write makes no disk-modifying
// call, so no crash is injected even under CrashSeeded and the helper logs
// its no-crash message.
func TestNoDiskOps(t *testing.T) {
	crashtest.CrashRecover(t,
		func(c *crashtest.Crash) {
			c.Ack("k")
		},
		func(c *crashtest.Crash) {
			if c.Crashed() {
				t.Error("Crashed() = true with no disk-modifying call")
			}
			if got := c.Acked(); len(got) != 1 || got[0] != "k" {
				t.Errorf("Acked() = %q, want [k]", got)
			}
		})
}
