package scenario

import (
	"flag"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"
)

// -netclose (D10): absent from the canonical args and the replay line under
// posix, so older replay lines and plan args are unchanged; linux
// round-trips through the flags and reaches host.NetConfig.Close.
func TestNetCloseFlag(t *testing.T) {
	d := sim.Defaults()
	if slices.Contains(sim.Args(d), "-netclose") || strings.Contains(ReplayCommand(1, d, GuestWithSched(false)), "netclose") {
		t.Fatalf("posix wrote -netclose: %v", sim.Args(d))
	}
	if Config(1, d).Net.Close != host.ClosePosixSim {
		t.Fatal("default is not posix")
	}
	d.NetClose = host.CloseLinux
	args := sim.Args(d)
	if !strings.Contains(strings.Join(args, " "), "-netclose linux") || !strings.Contains(ReplayCommand(1, d, GuestWithSched(false)), " -netclose linux") {
		t.Fatalf("args %v replay %q", args, ReplayCommand(1, d, GuestWithSched(false)))
	}
	o := sim.Defaults()
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	resolve := sim.Register(fs, &o)
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	if err := resolve(); err != nil {
		t.Fatal(err)
	}
	if o.NetClose != host.CloseLinux || Config(1, o).Net.Close != host.CloseLinux {
		t.Fatalf("parsed %v", o.NetClose)
	}
	if err := fs.Parse([]string{"-netclose", "bsd"}); err == nil {
		t.Fatal("-netclose bsd accepted")
	}
}
