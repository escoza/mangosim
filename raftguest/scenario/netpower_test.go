package scenario

import (
	"flag"
	"slices"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"
)

// -netpower and -keepalive (D11): absent from the canonical args and the
// replay line at their defaults, so older replay lines and run ids are
// unchanged; set, they round-trip through the flags and reach
// host.NetConfig.PowerLoss and KeepAlive.
func TestNetPowerFlags(t *testing.T) {
	d := sim.Defaults()
	replay := ReplayCommand(1, d, GuestWithSched(false))
	if args := sim.Args(d); slices.Contains(args, "-netpower") || slices.Contains(args, "-keepalive") ||
		strings.Contains(replay, "netpower") || strings.Contains(replay, "keepalive") {
		t.Fatalf("defaults wrote the D11 flags: %v %q", args, replay)
	}
	if n := Config(1, d).Net; n.PowerLoss != host.PowerLossReset || n.KeepAlive != 0 {
		t.Fatalf("defaults: %+v", n)
	}
	d.PowerLoss, d.KeepAlive = host.PowerLossSilent, 40*time.Second
	args := sim.Args(d)
	joined := strings.Join(args, " ")
	replay = ReplayCommand(1, d, GuestWithSched(false))
	for _, want := range []string{"-netpower silent", "-keepalive 40s"} {
		if !strings.Contains(joined, want) || !strings.Contains(replay, " "+want) {
			t.Fatalf("%q missing: args %q replay %q", want, joined, replay)
		}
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
	if n := Config(1, o).Net; o.PowerLoss != host.PowerLossSilent || n.PowerLoss != host.PowerLossSilent || n.KeepAlive != 40*time.Second {
		t.Fatalf("parsed %v %v, net %+v", o.PowerLoss, o.KeepAlive, n)
	}
	if err := fs.Parse([]string{"-netpower", "loud"}); err == nil {
		t.Fatal("-netpower loud accepted")
	}
	// -keepalive does nothing in the reset mode: refused, not recorded.
	o = sim.Defaults()
	fs = flag.NewFlagSet("x", flag.ContinueOnError)
	resolve = sim.Register(fs, &o)
	if err := fs.Parse([]string{"-keepalive", "40s"}); err != nil {
		t.Fatal(err)
	}
	if err := resolve(); err == nil || !strings.Contains(err.Error(), "-keepalive needs -netpower silent") {
		t.Fatalf("-keepalive without -netpower silent: resolve() = %v", err)
	}
	// -keepalive -1 (never) is a value, not an absent flag.
	d.KeepAlive = -1
	if a := strings.Join(sim.Args(d), " "); !strings.Contains(a, "-keepalive -1") {
		t.Fatalf("keepalive -1 not written: %q", a)
	}
}
