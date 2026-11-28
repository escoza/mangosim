// Fixture for TestExecCrossPath (cmd/mangosim/exec_path_test.go): a test binary
// whose bytes and traces could depend on the checkout path. One test panics
// (a stack trace with file paths), one fails with t.Errorf, one prints
// runtime.Caller and runtime.Stack, and one runs clean.
package pathrepro

import (
	"fmt"
	"os"
	"runtime"
	"testing"
	"time"
)

func TestPanics(t *testing.T) {
	time.Sleep(time.Millisecond)
	var m map[string]int
	m["x"] = 1
}

func TestFails(t *testing.T) {
	t.Errorf("failed at %v", time.Now().UnixNano())
}

func TestWhere(t *testing.T) {
	_, file, line, _ := runtime.Caller(0)
	buf := make([]byte, 4096)
	buf = buf[:runtime.Stack(buf, false)]
	wd, _ := os.Getwd()
	_, zerr := time.LoadLocation("America/New_York")
	fmt.Printf("caller %s:%d\nstack %s\ngoroot %q wd %q pwd %q zone %v\n", file, line, buf, runtime.GOROOT(), wd, os.Getenv("PWD"), zerr)
}

func TestClean(t *testing.T) {
	time.Sleep(time.Millisecond)
}
