package scenario

import (
	"flag"
	"io"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"
)

// -clockphase reaches every place a scenario option goes: the flag, the run
// args, the replay line and the host config (R1, A4). Off writes nothing.
func TestClockPhaseOption(t *testing.T) {
	d := sim.Defaults()
	if c := Config(1, d); c.ClockPhase != host.ClockPhaseNone {
		t.Fatalf("default Config.ClockPhase = %v, want none", c.ClockPhase)
	}
	if rc := ReplayCommand(1, d, GuestWithSched(false)); strings.Contains(rc, "clockphase") {
		t.Fatalf("off replay line names clockphase: %q", rc)
	}
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	o := sim.Defaults()
	sim.Register(fs, &o)
	if err := fs.Parse([]string{"-clockphase", "seed"}); err != nil {
		t.Fatal(err)
	}
	if o.ClockPhase != host.ClockPhaseSeed {
		t.Fatalf("-clockphase seed parsed as %v", o.ClockPhase)
	}
	if c := Config(1, o); c.ClockPhase != host.ClockPhaseSeed {
		t.Fatalf("Config.ClockPhase = %v, want seed", c.ClockPhase)
	}
	if rc := ReplayCommand(1, o, GuestWithSched(false)); !strings.Contains(rc, " -clockphase seed") {
		t.Fatalf("replay line lacks -clockphase seed: %q", rc)
	}
	if args := strings.Join(sim.Args(o), " "); !strings.Contains(args, "-clockphase seed") {
		t.Fatalf("sim.Args lacks -clockphase seed: %q", args)
	}
	bad := flag.NewFlagSet("t", flag.ContinueOnError)
	bad.SetOutput(io.Discard)
	o2 := sim.Defaults()
	sim.Register(bad, &o2)
	if err := bad.Parse([]string{"-clockphase", "on"}); err == nil {
		t.Fatal("-clockphase on accepted")
	}
}
