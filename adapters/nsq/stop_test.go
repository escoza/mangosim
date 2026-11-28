package nsqadapter

import (
	"flag"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/targets/nsq"
)

// stopOf is the -stop the nsq target's flags give for args.
func stopOf(t *testing.T, args []string) time.Duration {
	t.Helper()
	fs := flag.NewFlagSet("nsq", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	o, resolve := nsq.Target.Flags(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatalf("parse %q: %v", args, err)
	}
	if err := resolve(); err != nil {
		t.Fatalf("resolve %q: %v", args, err)
	}
	return o.StopAt
}

// The default -stop lets the consume window decide: the client decides at
// most DumpWindow after its -dump default (DumpAt), and a stop shorter than
// StopFloor ends the run before the decision exists, so every seed reads
// "consume undecided" as a tool artifact (the agent/nsq-dumpwin experiment:
// a 6 s window raised to 30 s under the old 20 s stop). The constants are
// read from here, the one place the guest also reads them, so this fails the
// day the window grows past the stop. The target's default (targets/nsq
// keeps a literal: it cannot import this module) and the sweep row's own
// -stop are pinned against the same floor (moved from cmd/nsqsim in
// refactor step 6-b).
func TestDefaultStopCoversDumpWindow(t *testing.T) {
	// The floor itself must keep its 5 s margin past the dump deadline: a run
	// that stops at the deadline can cut the decision's own lines.
	if StopFloor < DumpAt+DumpWindow+5*time.Second {
		t.Errorf("StopFloor %v < dump %v + window %v + 5s margin", StopFloor, DumpAt, DumpWindow)
	}
	if def := stopOf(t, nil); def < StopFloor {
		t.Errorf("default stop %v < StopFloor %v (dump %v + window %v + margin)", def, StopFloor, DumpAt, DumpWindow)
	}
	b, err := os.ReadFile(filepath.Join("..", "..", "scripts", "sweep_lib.sh"))
	if err != nil {
		t.Fatal(err)
	}
	row := regexp.MustCompile(`(?s)\n\s*nsq\)[^\n]*\n[^\n]*\n\s*GUEST_ARGS=\(([^)]*)\)`).FindSubmatch(b)
	if row == nil {
		t.Fatal("no nsq row in sweep_lib.sh")
	}
	args := strings.Fields(string(row[1]))
	if len(args) >= 2 && args[0] == "-target" {
		args = args[2:]
	}
	if fromRow := stopOf(t, args); fromRow < StopFloor {
		t.Errorf("sweep row stop %v < StopFloor %v (dump %v + window %v + margin)", fromRow, StopFloor, DumpAt, DumpWindow)
	}
}
