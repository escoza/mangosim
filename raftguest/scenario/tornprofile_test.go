package scenario

import (
	"errors"
	"flag"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"
)

// -tornprofile (D7): absent from the canonical args and the replay line
// under posix, so older replay lines and plan args are unchanged; ordered
// round-trips through the flags and reaches the disk mode with Torn on.
func TestTornProfileFlag(t *testing.T) {
	d := sim.Defaults()
	if slices.Contains(sim.Args(d), "-tornprofile") || strings.Contains(ReplayCommand(1, d, GuestWithSched(false)), "tornprofile") {
		t.Fatalf("posix wrote -tornprofile: %v", sim.Args(d))
	}
	if Config(1, d).Disk.TornProfile != disk.TornPosix {
		t.Fatal("default is not posix")
	}
	d.TornProfile = disk.TornOrdered
	args := sim.Args(d)
	if !strings.Contains(strings.Join(args, " "), "-tornprofile ordered") || !strings.Contains(ReplayCommand(1, d, GuestWithSched(false)), " -tornprofile ordered") {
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
	if o.TornProfile != disk.TornOrdered || Config(1, o).Disk.TornProfile != disk.TornOrdered {
		t.Fatalf("parsed %v", o.TornProfile)
	}
	if m := disk.New(Config(1, o).Disk, nil).Mode(); !m.Torn {
		t.Fatal("ordered is not torn")
	}
	if err := fs.Parse([]string{"-tornprofile", "ext4"}); err == nil {
		t.Fatal("-tornprofile ext4 accepted")
	}
}

// -tornprofile ordered512 (the sector-coin opt-in) rides every carrier
// ordered does: the canonical args, the replay line, the parsed options and
// the disk mode, unchanged by the effective-profile rule on ext4.
func TestTornProfileFlagOrdered512(t *testing.T) {
	d := sim.Defaults()
	d.TornProfile = disk.TornOrdered512
	args := sim.Args(d)
	if !strings.Contains(strings.Join(args, " "), "-tornprofile ordered512") || !strings.Contains(ReplayCommand(1, d, GuestWithSched(false)), " -tornprofile ordered512") {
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
	if o.TornProfile != disk.TornOrdered512 {
		t.Fatalf("parsed %v", o.TornProfile)
	}
	if m := disk.New(Config(1, o).Disk, nil).Mode(); !m.Torn || m.TornProfile != disk.TornOrdered512 {
		t.Fatalf("disk mode %+v, want torn ordered512", m)
	}
}

// -torn=false with a torn profile other than posix, or with -swarm-modes
// tornprofile (which can draw one), is refused at parse time, in either flag
// order; every other combination parses, and -tornprofile alone keeps the
// default -torn. Before the fix the contradiction parsed and ran torn
// (disk.New turned Torn back on), so a "torn off" run was torn on.
func TestTornProfileNeedsTornFlags(t *testing.T) {
	for _, c := range []struct {
		args []string
		bad  bool
	}{
		{nil, false},
		{[]string{"-torn=false"}, false},
		{[]string{"-tornprofile", "ordered"}, false},
		{[]string{"-torn=false", "-tornprofile", "posix"}, false},
		{[]string{"-torn=false", "-tornprofile", "ordered"}, true},
		{[]string{"-tornprofile", "writeback", "-torn=false"}, true},
		{[]string{"-torn=false", "-tornprofile", "ordered512"}, true},
		{[]string{"-tornprofile", "ordered512"}, false},
		{[]string{"-torn=false", "-fs", "ext4", "-tornprofile", "ordered"}, true},
		{[]string{"-torn=false", "-swarm", "-swarm-modes", "tornprofile"}, true},
		{[]string{"-torn=false", "-swarm", "-swarm-modes", "fsyncerr,tornprofile,sched"}, true},
		{[]string{"-torn=false", "-swarm", "-swarm-modes", "fsyncerr,sched"}, false},
		{[]string{"-swarm", "-swarm-modes", "tornprofile"}, false},
	} {
		o := sim.Defaults()
		fs := flag.NewFlagSet("x", flag.ContinueOnError)
		resolve := sim.Register(fs, &o)
		if err := fs.Parse(c.args); err != nil {
			t.Fatalf("%q: parse: %v", c.args, err)
		}
		err := resolve()
		if (err != nil) != c.bad || (c.bad && !strings.Contains(err.Error(), "needs -torn")) {
			t.Errorf("%q: resolve() = %v, want refused %v", c.args, err, c.bad)
		}
		if err == nil && o.TornProfile != disk.TornPosix && !o.Torn {
			t.Errorf("%q: parsed a torn profile with torn off", c.args)
		}
	}
}

// Options built in code (as adapter tests do) skip the flags, so the host
// refuses the contradiction: Config passes Torn and TornProfile through,
// and host.Run fails with disk's sentinel before building the sim, instead
// of running with torn crashes on.
func TestTornProfileWithoutTornRefusedByRun(t *testing.T) {
	o := sim.Defaults()
	o.Torn, o.TornProfile, o.FS = false, disk.TornOrdered, disk.FSExt4
	if _, err := host.Run(nil, Config(1, o)); !errors.Is(err, disk.ErrTornProfileNeedsTorn) {
		t.Fatalf("Run with Torn false and the ordered profile: %v", err)
	}
	o.TornProfile = disk.TornPosix
	if m := Config(1, o).Disk; m.Check() != nil || m.Torn {
		t.Fatalf("Torn false with posix: mode %+v, check %v", m, m.Check())
	}
}
