// Package diskeio is the mangosim exec fixture for the disk profile's EIO
// draw on writes and fsyncs (TestExecDiskEIOOps): a test that writes and
// fsyncs in a loop, checking every error. It lives in its own package so the
// shared faults fixture (testdata/exec/faults) stays byte-identical to main:
// its pinned mount hash is what the pre-flip fixtures
// (testdata/preflip/exec.txt and execfsync.txt) replay against, and its trace
// and golden pins follow the package's files (see the hang fixture, kept out
// of faults for the same reason). Built for wasip1 only.
package diskeio

import (
	"os"
	"path/filepath"
	"testing"
)

// TestWriteFsyncLoop writes and fsyncs in a loop, checking every error: 10
// rounds of 4 writes and one fsync, so a seed whose writes all drew OK still
// reaches about 9 fsyncs. Under faults it fails at the first injected error,
// the way the faults fixture's TestWriteFsyncRead does; across enough seeds
// it shows both kinds of the profile's EIO draw, the write one (most failing
// seeds) and the fsync one (TestExecDiskEIOOps pins both across seeds 1:200).
func TestWriteFsyncLoop(t *testing.T) {
	p := filepath.Join(t.TempDir(), "data")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	for round := 0; round < 10; round++ {
		for i := 0; i < 4; i++ {
			if _, err := f.Write([]byte("mangosim")); err != nil {
				t.Fatalf("write round %d: %v", round, err)
			}
		}
		if err := f.Sync(); err != nil {
			t.Fatalf("fsync round %d: %v", round, err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}
