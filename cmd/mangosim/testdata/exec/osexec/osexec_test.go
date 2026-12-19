// Package osexec is the mangosim exec fixture for os.Executable
// (TestExecOsExecutable): a resource detector's first call. It passes
// natively; under mangosim exec it passes in a binary built with the exec
// set and fails on the stock wasip1 error in one built without it. Built
// for wasip1 only.
package osexec

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// wantExe is host.SelfExe (host/proc.go), the path mangosim runs this binary
// by and what os.Executable answers in a guest built with the exec set. The
// literal: the fixture builds without mangosim's host.
const wantExe = "/mangosim/self.wasm"

// TestExecutable: os.Executable answers the path of this binary with no
// error, the path is absolute, it has a name, and under mangosim exec it is
// exactly wantExe — the value is logged, so a wrong-value mutant shows in
// the failure output too.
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

// TestLookPathMissing is what makes this binary import the exec set's
// mangosim.proc_spawn (exec.Cmd.Start reaches syscall.StartProcess), the
// import mangosim exec reads to run the binary as argv[0] host.SelfExe. The
// name exists nowhere, so the stock error is what it asserts, natively and
// under mangosim exec.
func TestLookPathMissing(t *testing.T) {
	_, err := exec.LookPath("mangosim-nosuch-helper")
	if !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("LookPath = %v, want exec.ErrNotFound", err)
	}
	err = exec.Command("mangosim-nosuch-helper").Run()
	if !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("Run = %v, want exec.ErrNotFound", err)
	}
}
