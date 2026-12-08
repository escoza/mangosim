package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const syscallStubDir = "testdata/exec/syscallstub"

// TestExecSyscallStub (X8 criterion 4): the fixture compiles with the
// default -std (the syscall set is in it) and not with the pre-X8 default
// fastpath,net,exec; under mangosim exec the Flock test passes and the Statfs
// and UnixRights tests are unsupported, named by the host's call, because
// the stubs reach the host (never fail from an in-guest ENOSYS).
func TestExecSyscallStub(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a guest")
	}
	old, err := stdSets("fastpath,net,exec")
	if err != nil {
		t.Fatal(err)
	}
	kvs, err := stdEnvPairs(old, t.TempDir(), os.Getenv("GOFLAGS"), os.Getenv("PATH"))
	if err != nil {
		skipNoOverlay(t, err)
	}
	cmd := exec.Command("go", "test", "-c", "-o", filepath.Join(t.TempDir(), "old.wasm"), ".")
	cmd.Dir = filepath.Join(testWd, syscallStubDir)
	cmd.Env = append(os.Environ(), kvs...)
	if b, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(b), "undefined: syscall.Flock") {
		t.Errorf("-std fastpath,net,exec: err %v, want undefined: syscall.Flock\n%s", err, b)
	}

	wasm := buildStdWasm(t, filepath.Join(testWd, syscallStubDir), defaultStd)
	rc, out, rep := runExec(t, syscallStubDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:2", "MANGOSIM_J": "2"})
	want := map[string]string{
		"TestFlock":      rollStablePass,
		"TestStatfs":     rollUnsupported,
		"TestUnixRights": rollUnsupported,
		// syscall-cov2 PR 5: Rdev is compile-only; the two stubs reach the host.
		"TestRdev":             rollStablePass,
		"TestSetsockoptLinger": rollUnsupported,
		"TestGetrusage":        rollUnsupported,
	}
	got := classes(rep)
	for name, c := range want {
		if got[name] != c {
			t.Errorf("%s: %q, want %q\n%s", name, got[name], c, out)
		}
	}
	for name, call := range map[string]string{"TestStatfs": "syscall: statfs", "TestUnixRights": "syscall: unixrights", "TestSetsockoptLinger": "syscall: setsockopt_linger", "TestGetrusage": "syscall: getrusage"} {
		if tt := testByName(rep, name); tt == nil || !strings.Contains(tt.Reason, call+" is not implemented") {
			t.Errorf("%s: %+v, want a reason naming %q", name, tt, call)
		}
	}
	if rc != 3 {
		t.Errorf("exit %d, want 3 (unsupported tests)\n%s", rc, out)
	}
	if !strings.Contains(rep.StdSets, "syscall") {
		t.Errorf("std sets %q, want the syscall set", rep.StdSets)
	}
}
