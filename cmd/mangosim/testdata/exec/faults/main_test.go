package faults

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestMain does disk I/O after m.Run, checking the error. The fault window
// closes at the test's --- line, so this never sees an injected error; if
// the window stayed open under an always-ENOSPC profile, the create would
// fail and the process would exit 3.
func TestMain(m *testing.M) {
	code := m.Run()
	f, err := os.Create(filepath.Join(os.TempDir(), "teardown"))
	if err != nil {
		fmt.Println("teardown:", err)
		os.Exit(3)
	}
	f.Close()
	os.Exit(code)
}
