package scenario

import (
	"encoding/json"
	"reflect"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"
)

// Relax replaces exactly the one beyond-real model, a torn crash under
// -tornprofile posix on -fs posix, with ordered. Real behaviour is left as
// drawn: fsyncerr linux is the real ext4/XFS/btrfs fsyncgate and
// netclose linux is real Linux close (the posix variants are the idealised
// ones), and ordered and writeback are real filesystem rules. Under -fs ext4
// (the default) and xfs a torn crash already runs the ordered rule
// (disk.Mode.EffectiveTornProfile), so nothing is beyond real. An already
// realistic config is untouched.
func TestRelax(t *testing.T) {
	off := sim.Defaults()
	ApplyModel(&off, disk.Strict) // -fs posix -fsyncerr posix: the posix torn rule is in effect
	off.Torn = false              // no torn crash: nothing beyond real in the disk rule
	for _, c := range []struct {
		name   string
		mod    func(*sim.RaftOptions)
		strict []string
	}{
		{"torn off, all posix", func(o *sim.RaftOptions) {}, nil},
		{"strict model, torn posix is beyond real", func(o *sim.RaftOptions) { o.Torn = true }, []string{"tornprofile=posix"}},
		{"default model (ext4+linux), torn on: ordered in effect", func(o *sim.RaftOptions) {
			ApplyModel(o, disk.DefaultModel())
			o.Torn = true
		}, nil},
		{"fs ext4, torn posix: ordered in effect", func(o *sim.RaftOptions) { o.FS, o.Torn = disk.FSExt4, true }, nil},
		{"fs xfs, torn posix: ordered in effect", func(o *sim.RaftOptions) { o.FS, o.Torn = disk.FSXFS, true }, nil},
		{"fs xfs, fsyncerr linux, torn posix: ordered in effect", func(o *sim.RaftOptions) {
			o.FS, o.FsyncErr, o.Torn = disk.FSXFS, disk.FsyncErrLinux, true
		}, nil},
		{"fs ext4, torn writeback is real", func(o *sim.RaftOptions) {
			o.FS, o.Torn, o.TornProfile = disk.FSExt4, true, disk.TornWriteback
		}, nil},
		{"strict fs, fsyncerr linux, torn posix is beyond real", func(o *sim.RaftOptions) {
			o.Torn, o.FsyncErr = true, disk.FsyncErrLinux
		}, []string{"tornprofile=posix"}},
		{"ordered is realistic", func(o *sim.RaftOptions) { o.Torn, o.TornProfile = true, disk.TornOrdered }, nil},
		{"writeback is real (ext4 data=writeback)", func(o *sim.RaftOptions) { o.TornProfile = disk.TornWriteback }, nil},
		{"fsyncerr linux is real", func(o *sim.RaftOptions) { o.FsyncErr = disk.FsyncErrLinux }, nil},
		{"netclose linux is real", func(o *sim.RaftOptions) { o.NetClose = host.CloseLinux }, nil},
		{"fsyncerr and netclose linux, torn off", func(o *sim.RaftOptions) {
			o.FsyncErr, o.NetClose = disk.FsyncErrLinux, host.CloseLinux
		}, nil},
		{"all three drawn, only torn posix relaxed", func(o *sim.RaftOptions) {
			o.Torn, o.FsyncErr, o.NetClose = true, disk.FsyncErrLinux, host.CloseLinux
		}, []string{"tornprofile=posix"}},
	} {
		o := off
		c.mod(&o)
		r, strict := Relax(o)
		if !reflect.DeepEqual(strict, c.strict) {
			t.Errorf("%s: relaxed = %v, want %v", c.name, strict, c.strict)
		}
		if len(c.strict) == 0 {
			if !reflect.DeepEqual(r, o) {
				t.Errorf("%s: nothing beyond real, but the options changed", c.name)
			}
		} else if r.TornProfile != disk.TornOrdered {
			t.Errorf("%s: torn crash not relaxed to ordered: %v", c.name, r.TornProfile)
		}
		if r.FsyncErr != o.FsyncErr || r.NetClose != o.NetClose {
			t.Errorf("%s: fsyncerr/netclose changed: %v %v", c.name, r.FsyncErr, r.NetClose)
		}
		if _, again := Relax(r); again != nil {
			t.Errorf("%s: relaxing is not idempotent: %v", c.name, again)
		}
		// Only the torn profile may differ.
		x, y := r, o
		x.TornProfile, y.TornProfile = 0, 0
		if !reflect.DeepEqual(x, y) {
			t.Errorf("%s: Relax changed more than the torn profile", c.name)
		}
	}
}

// The relaxed run replays the violating run's own faults: the plan drawn for
// the strict options and for the relaxed ones is the same schedule, because
// the modes only change what a fault does, not when it fires. (RelaxCheck
// materialises the strict plan once, through PlanFor, and runs it under the
// relaxed models.)
func TestRelaxPlanIndependentOfModes(t *testing.T) {
	g := GuestWithSched(true)
	o := sim.Defaults()
	o.Faults = 8
	o.MixSpec = "power=2,kill=2,partition=2,slowdisk=2"
	if err := host.ParseMix(o.MixSpec, &o.Mix); err != nil {
		t.Fatal(err)
	}
	o.FS = disk.FSPosix // the posix torn rule is in effect only on the strict FS
	o.Torn, o.FsyncErr, o.NetClose = true, disk.FsyncErrLinux, host.CloseLinux
	rel, strict := Relax(o)
	if len(strict) != 1 {
		t.Fatalf("strict = %v", strict)
	}
	for seed := uint64(1); seed <= 20; seed++ {
		a, err := PlanFor(seed, o, g)
		if err != nil {
			t.Fatal(err)
		}
		b, err := PlanFor(seed, rel, g)
		if err != nil {
			t.Fatal(err)
		}
		fa, _ := json.Marshal([]any{a.Faults, a.Gen})
		fb, _ := json.Marshal([]any{b.Faults, b.Gen})
		if string(fa) != string(fb) {
			t.Fatalf("seed %d: the plan depends on the models:\n%s\n%s", seed, fa, fb)
		}
	}
}

// The commands' default run (Defaults(): ext4+linux, torn on) has nothing
// beyond real, so the relax check is n/a on it rather than a "relaxed" run
// identical to the strict one. Every FS profile but posix runs its own torn
// rule for -tornprofile posix (disk.Mode.EffectiveTornProfile); btrfs is an
// -fsyncerr model, not an -fs profile, and is a TestRelax case.
func TestRelaxDefaultIsNA(t *testing.T) {
	o := sim.Defaults()
	if !o.Torn || o.TornProfile != disk.TornPosix || o.Model() != disk.DefaultModel() {
		t.Fatalf("Defaults: torn=%v tornprofile=%v model=%v, want torn posix under %v", o.Torn, o.TornProfile, o.Model(), disk.DefaultModel())
	}
	if r, beyond := Relax(o); beyond != nil || !reflect.DeepEqual(r, o) {
		t.Errorf("Relax(sim.Defaults()): beyond real %v, options unchanged %v; want nothing beyond real", beyond, reflect.DeepEqual(r, o))
	}
	for _, name := range []string{"posix", "ext4", "xfs"} {
		fs, err := disk.ParseFSProfile(name)
		if err != nil {
			t.Fatal(err)
		}
		o.FS = fs
		if _, beyond := Relax(o); (beyond != nil) != (fs == disk.FSPosix) {
			t.Errorf("-fs %s, torn posix: beyond real %v, want beyond real only under posix", name, beyond)
		}
	}
}
