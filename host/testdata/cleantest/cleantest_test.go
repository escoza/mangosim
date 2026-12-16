package cleantest

// The cleanup-set test guest (host/cleanuphold_test.go): a test whose
// t.TempDir makes the testing package run its RemoveAll cleanup, so a binary
// built with the stdoverlay cleanup set calls mangosim.cleanup_hold and
// cleanup_release and a binary without it does not. Its work is the same in
// both: a fault-free run, for the trace-identity test.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTemp(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 20; i++ {
		if err := os.WriteFile(filepath.Join(dir, "f"+string(rune('a'+i))), []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
