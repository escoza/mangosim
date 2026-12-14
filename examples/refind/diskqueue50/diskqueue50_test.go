package diskqueue50

import (
	"os"
	"testing"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

// TestDiskQueue50 publishes acknowledged messages to a topic diskqueue and
// transfers them to a channel diskqueue under a seeded power loss. The
// handoff is crash-safe on the caller's side (Transfer), so the bug arm's
// losses all come from the channel's missing meta.dat.
//
// Upstream has no fix for nsqio/go-diskqueue issue 50 (v1.1.0 is the newest
// release; master at v1.1.1-0.20250912154844-ff2a02e5299f leaves
// retrieveMetaData unchanged), so the two arms run the same workload on
// v1.1.0 and differ in one step only:
//
//   - MANGOSIM_DEMO_BUG=1 (BugArm): the channel's meta.dat is first written
//     at the channel's Close after the last message. A power loss after the
//     topic's read position passed a message and before that Close finds the
//     channel without a meta.dat, and the message is lost.
//   - unset (AfterArm, the default): an empty channel meta.dat is created
//     and dir-synced before the loop. retrieveMetaData reads it as stale and
//     salvages the data file, so the loss cannot happen.
func TestDiskQueue50(t *testing.T) {
	arm := AfterArm
	if os.Getenv("MANGOSIM_DEMO_BUG") != "" {
		arm = BugArm
	}
	crashtest.CrashRecover(t,
		func(c *crashtest.Crash) {
			if err := Transfer(c.Dir, arm, c.Ack); err != nil {
				t.Fatalf("transfer (%s arm): %v", arm, err)
			}
		},
		func(c *crashtest.Crash) {
			acked := c.Acked()
			lost, err := Lost(c.Dir, acked)
			if err != nil {
				t.Fatalf("recover (%s arm): %v", arm, err)
			}
			for _, m := range lost {
				t.Errorf("acked message %s lost after recovery (crashed=%v, %d acked)", m, c.Crashed(), len(acked))
			}
		})
}
