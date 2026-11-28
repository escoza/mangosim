// Package filemode is the fixture of TestExecFileMode
// (cmd/mangosim/exec_filemode_test.go): a module of one package whose test
// stats data.txt, a file of its own directory, by a relative path, and
// prints the mode it saw. The host test copies this directory, gives the
// copy's data.txt its execute bits, and runs the test here natively (it
// must report those bits and fail) and under mangosim exec (it must report
// -rw------- and pass).
package filemode

import (
	"fmt"
	"os"
	"testing"
)

// modeMark begins the line TestFileMode prints for the mode it saw; the
// host test finds the line by it.
const modeMark = "FILEMODE "

// snapshotMode is the mode mangosim exec's package snapshot gives a file
// (docs/exec.md, "File modes"): no permission bits.
const snapshotMode = "-rw-------"

// TestFileMode prints the mode of data.txt, then fails unless it is the
// snapshot's. mangosim exec prints one seed's output per test, so what a
// run on any other seed saw shows in its verdict alone.
func TestFileMode(t *testing.T) {
	fi, err := os.Stat("data.txt")
	if err != nil {
		t.Fatalf("Stat data.txt: %v", err)
	}
	mode := fi.Mode().String()
	fmt.Printf("%s%s\n", modeMark, mode)
	if mode != snapshotMode {
		t.Errorf("Stat data.txt: mode %s, want %s", mode, snapshotMode)
	}
}
