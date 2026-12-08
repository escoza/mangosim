// Package crashmain is the fixture of the listing run's crash helper mode
// (exec_crash_test.go, TestExecCrashListingOff): its TestMain opens a crash
// scope during -test.list only, and exits 3 when that scope crashed, which
// it does under any mode but CrashOff (its write makes a disk candidate).
package crashmain

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

// mainTB is the crashtest.TB of TestMain, which has no *testing.T.
type mainTB struct{}

func (mainTB) Helper() {}

func (mainTB) Logf(format string, args ...any) {}

func (mainTB) Fatalf(format string, args ...any) {
	fmt.Printf(format+"\n", args...)
	os.Exit(4)
}

func (mainTB) TempDir() string {
	d, err := os.MkdirTemp("", "crashmain")
	if err != nil {
		panic(err)
	}
	return d
}

func TestMain(m *testing.M) {
	flag.Parse()
	if f := flag.Lookup("test.list"); f != nil && f.Value.String() != "" {
		crashtest.CrashRecover(mainTB{},
			func(c *crashtest.Crash) {
				if err := os.WriteFile(filepath.Join(c.Dir, "a"), []byte("x"), 0o644); err != nil {
					panic(err)
				}
			},
			func(c *crashtest.Crash) {
				if c.Crashed() {
					fmt.Println("crashmain: the listing run crashed")
					os.Exit(3)
				}
			})
	}
	os.Exit(m.Run())
}

func TestOK(t *testing.T) {}
