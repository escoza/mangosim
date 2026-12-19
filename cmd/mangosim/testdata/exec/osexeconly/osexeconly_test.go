// Package osexeconly is the mangosim exec fixture for os.Executable in a
// binary that never touches os/exec (TestExecOsExeconly): the resource
// detector's own shape. It imports no function of the exec set, so mangosim
// exec gives it the default argv[0] and no marker file; os.Executable must
// still answer. It passes natively; built without the exec set it fails on
// the stock wasip1 error. Built for wasip1 only.
package osexeconly

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// wantExe is host.SelfExe (host/proc.go), what os.Executable answers in a
// guest built with the exec set, whatever its argv[0]. The literal: the
// fixture builds without mangosim's host.
const wantExe = "/mangosim/self.wasm"

// TestExecutable: as package osexec's, with no os/exec use anywhere in the
// binary.
func TestExecutable(t *testing.T) {
	p, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	t.Logf("os.Executable = %s", p)
	if p == "" {
		t.Fatal("os.Executable returned an empty path")
	}
	if !filepath.IsAbs(p) {
		t.Fatalf("os.Executable = %q, want an absolute path", p)
	}
	if base := filepath.Base(p); base == "" {
		t.Fatalf("filepath.Base(%q) = %q, want a non-empty name", p, base)
	}
	if runtime.GOOS == "wasip1" {
		if p != wantExe {
			t.Fatalf("os.Executable = %s, want %s (the path mangosim runs the binary by)", p, wantExe)
		}
		return
	}
	// Natively os.Executable is os.Args[0] resolved (procfs): the same file.
	pi, err1 := os.Stat(p)
	ai, err2 := os.Stat(os.Args[0])
	if err1 != nil || err2 != nil || !os.SameFile(pi, ai) {
		t.Fatalf("os.Executable = %s is not os.Args[0] = %s (%v %v)", p, os.Args[0], err1, err2)
	}
}
