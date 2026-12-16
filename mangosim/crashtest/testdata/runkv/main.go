// Command runkv is a guest that calls crashtest.RunKV (crashtest
// TestEventOnlyGuestImportsNoCrash, the RunKV positive control): it imports
// crash_arm, crash_mark, crash_end and crash_faulted, the kit's four calls.
package main

import (
	"errors"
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
	crashtest.RunKV(tb{}, crashtest.KVWorkload{Open: func(string) (crashtest.KVStore, error) {
		return crashtest.KVStore{}, errors.New("unused: the run only links the calls")
	}})
}
