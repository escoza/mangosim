package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const sysProcAttrDir = "testdata/exec/sysprocattr"

// TestExecSysProcAttr: the fixture compiles with the default -std (the exec
// set declares SysProcAttr.Setsid, Setpgid and Pgid) and not without the
// exec set; under mangosim exec a test whose spawn sets one of them is
// unsupported, named by the host's call (never a fail from an in-guest
// ENOSYS), and the test with a zero SysProcAttr passes.
func TestExecSysProcAttr(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a guest")
	}
	noExec, err := stdSets("fastpath,net,syscall")
	if err != nil {
		t.Fatal(err)
	}
	kvs, err := stdEnvPairs(noExec, t.TempDir(), os.Getenv("GOFLAGS"), os.Getenv("PATH"))
	if err != nil {
		skipNoOverlay(t, err)
	}
	cmd := exec.Command("go", "test", "-c", "-o", filepath.Join(t.TempDir(), "old.wasm"), ".")
	cmd.Dir = filepath.Join(testWd, sysProcAttrDir)
	cmd.Env = append(os.Environ(), kvs...)
	if b, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(b), "unknown field Setsid") {
		t.Errorf("-std fastpath,net,syscall: err %v, want unknown field Setsid\n%s", err, b)
	}

	wasm := buildStdWasm(t, filepath.Join(testWd, sysProcAttrDir), defaultStd)
	rc, out, rep := runExec(t, sysProcAttrDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:2", "MANGOSIM_J": "2"})
	want := map[string]string{
		"TestHelperProcess": rollStablePass,
		"TestSetsid":        rollUnsupported,
		"TestSetpgid":       rollUnsupported,
		"TestPgid":          rollUnsupported,
		"TestForeground":    rollUnsupported,
		"TestSetctty":       rollUnsupported,
		"TestCtty":          rollUnsupported,
		"TestNoctty":        rollUnsupported,
		"TestPdeathsig":     rollUnsupported,
		"TestCredential":    rollUnsupported,
		"TestZero":          rollStablePass,
	}
	got := classes(rep)
	for name, c := range want {
		if got[name] != c {
			t.Errorf("%s: %q, want %q\n%s", name, got[name], c, out)
		}
	}
	// The refusal names exactly the fields the spawn set.
	for _, c := range []struct{ name, fields string }{
		{"TestSetsid", "setsid"}, {"TestSetpgid", "setpgid"}, {"TestPgid", "pgid"},
		{"TestForeground", "foreground ctty"}, {"TestSetctty", "setctty ctty"}, {"TestCtty", "ctty"},
		{"TestNoctty", "noctty"}, {"TestPdeathsig", "pdeathsig"}, {"TestCredential", "credential"},
	} {
		want := "exec: sysprocattr " + c.fields + " is not implemented"
		if tt := testByName(rep, c.name); tt == nil || !strings.HasPrefix(tt.Reason, want) {
			t.Errorf("%s: %+v, want a reason that starts %q", c.name, tt, want)
		}
	}
	if rc != 3 {
		t.Errorf("exit %d, want 3 (unsupported tests)\n%s", rc, out)
	}
}
