// Command calls is a guest that calls crashtest.CrashRecover and Ack
// (crashtest TestEventOnlyGuestImportsNoCrash, the positive control): it
// imports crash_arm, crash_mark and crash_end.
package main

import (
	"fmt"
	"os"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

// tb is a crashtest.TB that prints.
type tb struct{}

func (tb) Helper()                   {}
func (tb) TempDir() string           { return os.TempDir() }
func (tb) Logf(f string, a ...any)   { fmt.Printf(f+"\n", a...) }
func (tb) Fatalf(f string, a ...any) { fmt.Printf(f+"\n", a...); os.Exit(1) }

func main() {
	crashtest.CrashRecover(tb{},
		func(c *crashtest.Crash) { c.Ack("k") },
		func(c *crashtest.Crash) { fmt.Println(c.Acked(), c.Crashed()) })
}
