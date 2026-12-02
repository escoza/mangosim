package scenario

import (
	"flag"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/sim"
)

// -synreturn (host.NetConfig.SYNReturn): absent from the canonical args, the
// run id and the replay line at its default, so older replay lines and run
// ids are unchanged; set, it is in all three, round-trips through the flags
// and reaches host.NetConfig.SYNReturn.
func TestSYNReturnFlag(t *testing.T) {
	d := sim.Defaults()
	replay := ReplayCommand(1, d, GuestWithSched(false))
	if args := sim.Args(d); slices.Contains(args, "-synreturn") || strings.Contains(replay, "synreturn") ||
		strings.Contains(string(sim.RunID(d)), "synreturn") {
		t.Fatalf("defaults wrote -synreturn: %v %q %s", args, replay, sim.RunID(d))
	}
	if Config(1, d).Net.SYNReturn {
		t.Fatal("defaults: Net.SYNReturn on")
	}
	d.SYNReturn = true
	args := sim.Args(d)
	if replay = ReplayCommand(1, d, GuestWithSched(false)); !slices.Contains(args, "-synreturn") || !strings.Contains(replay, " -synreturn") {
		t.Fatalf("-synreturn missing: args %q replay %q", args, replay)
	}
	if id := string(sim.RunID(d)); !strings.Contains(id, `"synreturn":true`) {
		t.Fatalf("run id lacks synreturn: %s", id)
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
	if !o.SYNReturn || !Config(1, o).Net.SYNReturn {
		t.Fatalf("parsed SYNReturn %v, net %+v", o.SYNReturn, Config(1, o).Net)
	}
}
