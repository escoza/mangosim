package scenario

import (
	"flag"
	"reflect"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"
)

// N2 (review 583): every -faultpick survives sim.Args (the replay line,
// plan args and run id) and reaches the host config, with two picks, so an
// sim.Args that keeps only the first fails here. (The nats copy is
// adapters/nats/scenario TestOptionArgsRoundTripPicks.)
func TestOptionArgsRoundTripPicks(t *testing.T) {
	o := sim.Defaults()
	o.EIO = 0.0002
	o.Picks = []host.DiskPick{{Node: 2, Op: 4123, Errno: disk.OK}, {Node: 0, Op: 7, Errno: disk.EIO}}
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	back := sim.Defaults()
	resolve := sim.Register(fs, &back)
	if err := fs.Parse(sim.Args(o)); err != nil || resolve() != nil {
		t.Fatalf("sim.Args %q: %v", sim.Args(o), err)
	}
	if !reflect.DeepEqual(sim.Args(back), sim.Args(o)) || len(back.Picks) != 2 {
		t.Fatalf("sim.Args %q parsed back to %q (picks %v)", sim.Args(o), sim.Args(back), back.Picks)
	}
	if cfg := Config(9, back); len(cfg.DiskPicks) != 2 {
		t.Fatalf("Config.DiskPicks %v", cfg.DiskPicks)
	}
}
