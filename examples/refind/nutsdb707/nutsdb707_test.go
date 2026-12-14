package nutsdb707

import (
	"testing"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

// TestNutsDB707 writes 16 acknowledged 3-key transactions across 4 KiB
// segments with SyncEnable on, loses power at a seeded disk operation, then
// reopens, commits one more acknowledged transaction (post/0), closes cleanly,
// reopens again, and verifies every acknowledged key is present.
//
// go.mod selects the build: v1.2.0, which holds the fix, by default, and the
// bug commit through the replace line commented out below it (README.md).
func TestNutsDB707(t *testing.T) {
	crashtest.CrashRecover(t,
		func(c *crashtest.Crash) {
			if err := Write(c.Dir, c.Ack); err != nil {
				t.Fatalf("write: %v", err)
			}
		},
		func(c *crashtest.Crash) {
			acked := c.Acked()
			if len(acked) == 0 {
				return
			}
			lost, err := Recover(c.Dir, acked)
			if err != nil {
				t.Fatalf("recover: %v", err)
			}
			for _, k := range lost {
				t.Errorf("acked key %s lost after recovery (crashed=%v, %d acked)", k, c.Crashed(), len(acked)+1)
			}
		})
}
