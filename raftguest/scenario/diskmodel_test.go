package scenario

import (
	"flag"
	"fmt"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"
)

// Defaults takes the disk model from disk.DefaultModel (WP4 PR3, R1), and the
// model reaches the host's disk mode.
func TestDefaultsDiskModel(t *testing.T) {
	d := sim.Defaults()
	if d.Model() != disk.DefaultModel() {
		t.Fatalf("sim.Defaults().Model() = %v, want disk.DefaultModel() %v", d.Model(), disk.DefaultModel())
	}
	if m := Config(1, d).Disk; m.FS != disk.FSExt4 || m.FsyncErr != disk.FsyncErrLinux {
		t.Fatalf("Config(sim.Defaults()).Disk: fs=%v fsyncerr=%v, want ext4 and linux", m.FS, m.FsyncErr)
	}
}

// An explicit -fs / -fsyncerr wins over the default, each on its own; both
// posix select the strict model exactly (R4).
func TestExplicitModelFlagsWin(t *testing.T) {
	for _, c := range []struct {
		args []string
		fs   disk.FSProfile
		ferr disk.FsyncErrMode
	}{
		{nil, disk.FSExt4, disk.FsyncErrLinux},
		{[]string{"-fs", "posix"}, disk.FSPosix, disk.FsyncErrLinux},
		{[]string{"-fsyncerr", "posix"}, disk.FSExt4, disk.FsyncErrPosix},
		{[]string{"-fs", "posix", "-fsyncerr", "posix"}, disk.FSPosix, disk.FsyncErrPosix},
		{[]string{"-fs=xfs"}, disk.FSXFS, disk.FsyncErrLinux},
		{[]string{"-fsyncerr=btrfs"}, disk.FSExt4, disk.FsyncErrLinux}, // the alias
		{[]string{"-fs=ext4", "-fsyncerr=linux"}, disk.FSExt4, disk.FsyncErrLinux},
	} {
		o := parseOpts(t, c.args)
		m := Config(1, o).Disk
		if m.FS != c.fs || m.FsyncErr != c.ferr {
			t.Errorf("%v: disk.Mode fs=%v fsyncerr=%v, want %v %v", c.args, m.FS, m.FsyncErr, c.fs, c.ferr)
		}
	}
	if o := parseOpts(t, []string{"-fs", "posix", "-fsyncerr", "posix"}); o.Model() != disk.Strict {
		t.Fatalf("-fs posix -fsyncerr posix = %v, want disk.Strict", o.Model())
	}
}

// sim.Args and ReplayCommand name the model under every model, the
// default included, so a recorded command is model-explicit; the args
// re-parsed over a base with any other model give the model back.
func TestOptionArgsAlwaysEmitsModel(t *testing.T) {
	models := []disk.Model{disk.DefaultModel(), disk.Strict, {FS: disk.FSXFS, FsyncErr: disk.FsyncErrPosix}, {FS: disk.FSPosix, FsyncErr: disk.FsyncErrLinux}}
	for _, m := range models {
		o := sim.Defaults()
		ApplyModel(&o, m)
		args := " " + strings.Join(sim.Args(o), " ") + " "
		line := ReplayCommand(1, o, GuestWithSched(false)) + " "
		for _, want := range []string{fmt.Sprintf(" -fs %v ", m.FS), fmt.Sprintf(" -fsyncerr %v ", m.FsyncErr)} {
			if !strings.Contains(args, want) {
				t.Errorf("%v: sim.Args %q lacks %q", m, args, want)
			}
			if !strings.Contains(line, want) {
				t.Errorf("%v: ReplayCommand %q lacks %q", m, line, want)
			}
		}
		for _, base := range models {
			if base == m {
				continue
			}
			b := sim.Defaults()
			ApplyModel(&b, base)
			if got := parseOver(t, b, sim.Args(o)).Model(); got != m {
				t.Errorf("sim.Args of %v over a %v base: %v", m, base, got)
			}
		}
	}
}

// parseOver is base with args parsed over it, as a replay parses a trace's
// args over the header's model.
func parseOver(t *testing.T, base sim.RaftOptions, args []string) sim.RaftOptions {
	t.Helper()
	o := base
	fs := flag.NewFlagSet("over", flag.ContinueOnError)
	resolve := sim.Register(fs, &o)
	if err := fs.Parse(args); err != nil {
		t.Fatalf("parse %v: %v", args, err)
	}
	if err := resolve(); err != nil {
		t.Fatalf("resolve %v: %v", args, err)
	}
	return o
}

// The -swarm-modes fsyncerr draw is unchanged by the flip (WP4 PR3; a
// coherent (FS, FsyncErr) draw is its own PR): it overwrites only FsyncErr,
// FS stays the base's ext4, so the draw can yield ext4+posix, and the model
// a -swarm run records in its header (the resolved options' Model, as
// raftsim writes it) is the model its recorded args reproduce. Moving the
// draw must move this test on purpose.
func TestSwarmFsyncErrDrawOverDefault(t *testing.T) {
	seen := map[string]int{}
	for seed := uint64(1); seed <= 60; seed++ {
		o := swarmOpts(host.SwarmModeFsyncErr)
		ro, c, err := Resolve(seed, o, GuestWithSched(false))
		if err != nil {
			t.Fatal(err)
		}
		want := disk.Model{FS: disk.FSExt4, FsyncErr: disk.FsyncErrLinux}
		if c.Has(host.SwarmModeFsyncErr) {
			want.FsyncErr = c.FsyncErr
		}
		if ro.Model() != want {
			t.Fatalf("seed %d: resolved model %v, want %v (draw %v)", seed, ro.Model(), want, c.FsyncErr)
		}
		hargs, _, err := SwarmHeaderArgs(seed, []string{"-swarm", "-swarm-modes", "fsyncerr"}, o, GuestWithSched(false))
		if err != nil {
			t.Fatal(err)
		}
		if got := parseOver(t, sim.Defaults(), hargs).Model(); got != ro.Model() {
			t.Fatalf("seed %d: header args %v replay as %v, the header records %v", seed, hargs, got, ro.Model())
		}
		seen[ro.Model().String()]++
	}
	for _, m := range []string{"ext4+posix", "ext4+linux"} {
		if seen[m] == 0 {
			t.Errorf("60 fsyncerr draws never gave %s: %v", m, seen)
		}
	}
}
