package scenario

import (
	"slices"
	"testing"
	"time"

	"go.escoza.com/mangosim/sim"
)

// Options.WallLimit reaches host.Config.WallLimit, and is not run identity:
// the raftsim args (the sweep's plan args and run id input) and the replay
// line are the same with and without it (R1; the sweep's -seed-timeout must
// not change a run id or a replay command).
func TestWallLimitNotRunIdentity(t *testing.T) {
	base := sim.Defaults()
	o := sim.Defaults()
	o.WallLimit = 10 * time.Minute
	if got := Config(1, o).WallLimit; got != 10*time.Minute {
		t.Fatalf("host.Config.WallLimit = %v, want 10m0s (sim.RaftOptions.WallLimit not passed through)", got)
	}
	if got := Config(1, base).WallLimit; got != 0 {
		t.Fatalf("default host.Config.WallLimit = %v, want 0 (off)", got)
	}
	if a, b := sim.Args(o), sim.Args(base); !slices.Equal(a, b) {
		t.Fatalf("sim.Args carries WallLimit: %q, want %q", a, b)
	}
	if a, b := ReplayCommand(1, o, Guest{}), ReplayCommand(1, base, Guest{}); a != b {
		t.Fatalf("ReplayCommand carries WallLimit:\n%s\nwant\n%s", a, b)
	}
}
