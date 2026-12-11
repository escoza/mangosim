// Package sysprocattr is the mangosim exec fixture for the exec set's
// SysProcAttr fields (TestExecSysProcAttr): Setsid, Setpgid and Pgid compile
// only with the exec set (stock wasip1's SysProcAttr has no fields), and a
// spawn that sets one reaches the host, which refuses it, so mangosim exec
// classifies the test unsupported, not fail. A zero SysProcAttr spawns.
// Built for wasip1 only.
package sysprocattr

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"testing"
)

// TestHelperProcess is the child: it only does anything when the parent
// asks for it through the environment.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	fmt.Print("child")
	os.Exit(0)
}

// spawn runs this test binary as a child with attr and wants its output.
func spawn(t *testing.T, attr *syscall.SysProcAttr) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
	cmd.Env = append(os.Environ(), "GO_WANT_HELPER_PROCESS=1")
	cmd.SysProcAttr = attr
	out, err := cmd.Output()
	if err != nil || string(out) != "child" {
		t.Fatalf("out %q err %v", out, err)
	}
}

// TestSetsid starts the child in a new session on Linux (dolt's gitauth);
// under mangosim exec the host refuses the spawn (unsupported: exec:
// sysprocattr).
func TestSetsid(t *testing.T) { spawn(t, &syscall.SysProcAttr{Setsid: true}) }

// TestSetpgid starts the child in a new process group on Linux (gocron);
// under mangosim exec the host refuses the spawn.
func TestSetpgid(t *testing.T) { spawn(t, &syscall.SysProcAttr{Setpgid: true}) }

// TestPgid sets Pgid alone, which Linux ignores without Setpgid; the exec
// set refuses it too (it refuses a spawn that sets any of the three).
func TestPgid(t *testing.T) { spawn(t, &syscall.SysProcAttr{Pgid: 1}) }

// TestZero: a zero SysProcAttr spawns as before.
func TestZero(t *testing.T) { spawn(t, &syscall.SysProcAttr{}) }
