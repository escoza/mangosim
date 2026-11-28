// Package execproc is the mangosim exec fixture for os/exec (X5,
// TestExecProcClassify): a helper process, a shell script, and a missing
// program. Built for wasip1 only.
package execproc

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestHelperProcess is the Go helper-process pattern's child: it only does
// anything when the parent asks for it through the environment.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	in, _ := io.ReadAll(os.Stdin)
	fmt.Printf("child got %q\n", strings.ToUpper(string(in)))
	fmt.Fprintln(os.Stderr, "child stderr")
	os.Exit(3)
}

// TestExecSelf runs this test binary as a child (os.Args[0]): stdin and
// stdout through pipes, stderr captured, an exit code.
func TestExecSelf(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
	cmd.Env = append(os.Environ(), "GO_WANT_HELPER_PROCESS=1")
	cmd.Stdin = strings.NewReader("hello")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 3 {
		t.Fatalf("err = %v, want exit status 3", err)
	}
	if string(out) != "child got \"HELLO\"\n" || stderr.String() != "child stderr\n" {
		t.Fatalf("stdout %q stderr %q", out, stderr.String())
	}
}

// TestExecSh runs a shell script from testdata: not a wasm module, so the
// host cannot run it and mangosim exec classifies the test unsupported(exec).
func TestExecSh(t *testing.T) {
	out, err := exec.Command("./testdata/hello.sh").Output()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s", out)
}

// TestExecMissing: a program that is not on the simulated disk fails the
// way it does natively, with the stock error, which the test asserts.
func TestExecMissing(t *testing.T) {
	_, err := exec.LookPath("git")
	if !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("LookPath(git) = %v, want exec.ErrNotFound", err)
	}
	err = exec.Command("git", "version").Run()
	if !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("Run = %v, want exec.ErrNotFound", err)
	}
}
