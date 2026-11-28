package compat_test

import (
	"fmt"
	"os"
	"runtime/debug"
	"testing"

	"go.escoza.com/mangosim/internal/goenv"
)

// memLimit is the Go runtime's soft memory limit for this test binary. The
// bbolt guests keep gigabytes live (guest memory, a simulated disk with a
// durable copy of each file), and with GOGC alone the heap goal doubles on
// top of that: 15 GB peak for the package, which the OOM killer ended on a
// 32 GB VM. A soft limit makes the collector work before the heap doubles;
// it is not a cap, so a test that needs more still runs, and the collector
// is held to about half the CPU when live data exceeds it. It changes no
// guest behaviour, since the guest's own GC is the guest's.
const memLimit = 3 << 30

func TestMain(m *testing.M) {
	debug.SetMemoryLimit(memLimit)
	var err error
	if goCmd, err = goenv.Tool(); err != nil {
		fmt.Fprintf(os.Stderr, "goenv: %v\n", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// The limit stays set, so that dropping TestMain (and with it the package's
// memory bound) fails a test.
func TestMemoryLimitIsSet(t *testing.T) {
	if got := debug.SetMemoryLimit(-1); got != memLimit {
		t.Fatalf("memory limit %d, want %d", got, memLimit)
	}
}
