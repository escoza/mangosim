package pebbleadapter

import (
	"flag"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/sim"

	"go.escoza.com/mangosim/targets/pebble"
)

// optionsOf is the options the pebble target's flags resolve for args.
func optionsOf(t *testing.T, args []string) sim.RaftOptions {
	t.Helper()
	fs := flag.NewFlagSet("pebble", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	o, resolve := pebble.Target.Flags(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatalf("parse %q: %v", args, err)
	}
	if err := resolve(); err != nil {
		t.Fatalf("resolve %q: %v", args, err)
	}
	return *o
}

// sweepRowArgs is the GUEST_ARGS of the pebble row in scripts/sweep_lib.sh
// (the sweep's own, read from the file so a copy cannot drift), without its
// -target pair.
func sweepRowArgs(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "scripts", "sweep_lib.sh"))
	if err != nil {
		t.Fatal(err)
	}
	row := regexp.MustCompile(`(?s)\n\s*pebble\)[^\n]*\n.*?\n\s*GUEST_ARGS=\(([^)]*)\)`).FindSubmatch(b)
	if row == nil {
		t.Fatal("no pebble row with GUEST_ARGS in sweep_lib.sh")
	}
	args := strings.Fields(string(row[1]))
	if len(args) < 2 || args[0] != "-target" || args[1] != "pebble" {
		t.Fatalf("the pebble row's GUEST_ARGS do not start with -target pebble: %v", args)
	}
	return args[2:]
}

// The constants the window is sized from are the harness's own, read through
// the registry target's flags from the sweep row (scripts/sweep_lib.sh): the
// supervisor's restart delay the host will apply and the network's
// retransmit delay. A row that changed either would leave DumpWindow sized
// for a harness that no longer runs.
func TestTimingMatchesHarness(t *testing.T) {
	c := sim.HostConfig(1, optionsOf(t, sweepRowArgs(t)))
	if c.Supervisor == nil {
		t.Fatal("the sweep row switches no supervisor on: the restart delay cannot be read")
	}
	if got := c.Supervisor.Delay.D(); got != RestartDelay {
		t.Errorf("RestartDelay %v, but the sweep row restarts a server %v after its exit", RestartDelay, got)
	}
	for _, args := range [][]string{nil, sweepRowArgs(t)} {
		if got := sim.HostConfig(1, optionsOf(t, args)).Net.RTO; got != Retransmit {
			t.Errorf("%q: Retransmit %v, but the host retransmits a dropped segment after %v", args, Retransmit, got)
		}
	}
}

// The window is the four terms, none dropped: the restart delay, the retry
// that finds the server still restarting, the reopen allowance and one
// retransmit (timing.go DumpWindow). A window below their sum is the shape
// DumpWindow exists for, cut short again.
func TestDumpWindowIsTheSumOfItsTerms(t *testing.T) {
	want := RestartDelay + RetryBackoff + RetryBackoff + Retransmit
	if DumpWindow != want {
		t.Errorf("DumpWindow %v is not RestartDelay + 2*RetryBackoff + Retransmit = %v", DumpWindow, want)
	}
}

// The whole window and the tail land before the run stops: the default stop
// and the sweep row's are at least StopFloor, and the dump starts after the
// clients' last request can still be pending (-client-stop 16 s plus a
// request's timeout, opTimeout 1.5 s in guest/main.go).
func TestStopCoversDumpWindow(t *testing.T) {
	if StopFloor != DumpAt+DumpWindow+DumpTail {
		t.Errorf("StopFloor %v, want DumpAt + DumpWindow + DumpTail = %v", StopFloor, DumpAt+DumpWindow+DumpTail)
	}
	const clientStop, opTimeout = 16 * time.Second, 1500 * time.Millisecond
	if DumpAt < clientStop+opTimeout {
		t.Errorf("DumpAt %v is before the clients' last request is decided (%v + %v)", DumpAt, clientStop, opTimeout)
	}
	for _, args := range [][]string{nil, sweepRowArgs(t)} {
		if o := optionsOf(t, args); o.StopAt < StopFloor {
			t.Errorf("%q: stop %v is below StopFloor %v (dump %v + window %v + tail %v)", args, o.StopAt, StopFloor, DumpAt, DumpWindow, DumpTail)
		}
	}
}
