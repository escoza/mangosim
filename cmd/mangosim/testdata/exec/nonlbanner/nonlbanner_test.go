// Package nonlbanner is the fixture of TestExecNoNewlineBanner (review 3758):
// TestMain prints a banner with no newline, so the first frame of a run is
// mid-line, and each test ends with no verdict line. Built for wasip1 only.
package nonlbanner

import (
	"flag"
	"fmt"
	"os"
	"testing"
)

// TestMain prints the banner unless mangosim exec is listing the tests.
func TestMain(m *testing.M) {
	flag.Parse()
	if flag.Lookup("test.list").Value.String() == "" {
		fmt.Print("starting ")
	}
	os.Exit(m.Run())
}

// TestExit fails, then ends the binary before its --- FAIL line.
func TestExit(t *testing.T) {
	t.Error("boom")
	os.Exit(3)
}

// TestHang logs, then blocks until -test.timeout fires (in virtual time).
func TestHang(t *testing.T) {
	t.Log("waiting")
	select {}
}
