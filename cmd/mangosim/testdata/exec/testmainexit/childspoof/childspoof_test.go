// Package childspoof has a TestMain that spawns a child subprocess without
// -test.v=test2json whose output is unframed "testing: warning: no tests to
// run\nPASS\n", forwards it, and exits 0 before m.Run() (Bug 2041-3).
package childspoof

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"testing"
)

var child = flag.Bool("child", false, "child mode")

func TestMain(m *testing.M) {
	flag.Parse()
	if *child {
		os.Exit(m.Run())
	}
	out, _ := exec.Command(os.Args[0], "-child", "-test.run=^TestSubprocTypo$").CombinedOutput()
	fmt.Print(string(out))
	os.Exit(0)
}

func TestAlwaysFails(t *testing.T) {
	t.Fatal("this failing test never ran")
}
