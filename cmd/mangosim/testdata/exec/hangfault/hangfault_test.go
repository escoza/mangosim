// Package hangfault is the mangosim shrink -exec fixture for a hang under an
// injected fault (decision 0046): six independent mkdirs each draw a disk
// fault, and when any of them reports an injected error the test blocks on a
// channel, so the run reaches -test.timeout in virtual time; with no fault it
// passes. The mkdirs happen whatever the earlier ones did, so a plan's op
// numbers mean the same thing after shrink drops one of its faults. Built for
// wasip1 only.
package hangfault

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestHangOnFault does six mkdirs under TMPDIR, tolerating every error, then
// hangs in virtual time if any failed.
func TestHangOnFault(t *testing.T) {
	tmp := os.Getenv("TMPDIR")
	if tmp == "" {
		tmp = "/tmp"
	}
	failed := false
	for i := 0; i < 6; i++ {
		if err := os.Mkdir(filepath.Join(tmp, fmt.Sprintf("hangfault-%d", i)), 0o755); err != nil {
			failed = true
		}
	}
	if failed {
		<-make(chan struct{}) // the fault landed: block; -test.timeout fires in virtual time
	}
}
