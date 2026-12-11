package hang

import (
	"fmt"
	"os"
	"testing"
)

// TestMain makes the read-error file before any test runs, so its first page
// is a hole that no test's fault window saw written: a disk read of it inside
// a test is fault-eligible (an injected EIO). The file is made outside every
// test's window, so the fault window never opens on this I/O.
func TestMain(m *testing.M) {
	if err := makeHangFile(); err != nil {
		fmt.Println("hang file:", err)
		os.Exit(3)
	}
	os.Exit(m.Run())
}
