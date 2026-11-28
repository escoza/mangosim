// Package retain is the fixture of TestExecRunsReleased: TestOK always
// passes (the faults-off case: every run is a stable pass that writes no
// trace), and TestWriteSync does disk I/O whose create, write and sync
// errors are all fatal, so under MANGOSIM_FAULTS=disk MANGOSIM_FAULTS_MIN=1
// every seed fails under faults and is re-run with faults off (the
// faults-off baseline).
package retain

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOK(t *testing.T) {}

func TestWriteSync(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := f.Write([]byte("mango")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := f.Sync(); err != nil {
		t.Fatalf("sync: %v", err)
	}
}
