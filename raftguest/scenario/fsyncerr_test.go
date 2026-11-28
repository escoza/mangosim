package scenario

import (
	"flag"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/sim"
)

// -fsyncerr (D6): the canonical args and the replay line always name it
// (WP4 PR3), posix included, so a strict line is complete on its own; linux
// round-trips through the flags from a strict base and reaches the disk mode.
func TestFsyncErrFlag(t *testing.T) {
	d := sim.Defaults()
	d.FsyncErr = disk.FsyncErrPosix
	if !slices.Contains(sim.Args(d), "-fsyncerr") || !strings.Contains(ReplayCommand(1, d, GuestWithSched(false)), " -fsyncerr posix") {
		t.Fatalf("posix did not write -fsyncerr: %v", sim.Args(d))
	}
	if Config(1, d).Disk.FsyncErr != disk.FsyncErrPosix {
		t.Fatal("-fsyncerr posix did not reach the disk mode")
	}
	d.FsyncErr = disk.FsyncErrLinux
	args := sim.Args(d)
	if !strings.Contains(strings.Join(args, " "), "-fsyncerr linux") || !strings.Contains(ReplayCommand(1, d, GuestWithSched(false)), " -fsyncerr linux") {
		t.Fatalf("args %v replay %q", args, ReplayCommand(1, d, GuestWithSched(false)))
	}
	o := sim.Defaults()
	ApplyModel(&o, disk.Strict) // the args, not the default, must set linux
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	resolve := sim.Register(fs, &o)
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	if err := resolve(); err != nil {
		t.Fatal(err)
	}
	if o.FsyncErr != disk.FsyncErrLinux || Config(1, o).Disk.FsyncErr != disk.FsyncErrLinux {
		t.Fatalf("parsed %v", o.FsyncErr)
	}
	if err := fs.Parse([]string{"-fsyncerr", "ext4"}); err == nil {
		t.Fatal("-fsyncerr ext4 accepted")
	}
}
