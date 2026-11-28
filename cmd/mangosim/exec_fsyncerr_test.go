package main

import (
	"reflect"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
)

// The disk-linux and all-linux MANGOSIM_FAULTS profiles (D6) are disk and all
// with the Linux failed-fsync model, which reaches the Arm (the window's
// disk mode) through any rate; the original profiles stay posix.
func TestLinuxFsyncProfiles(t *testing.T) {
	for _, c := range []struct{ linux, base string }{{"disk-linux", "disk"}, {"all-linux", "all"}} {
		p, b := execProfiles[c.linux], execProfiles[c.base]
		if p.Disk.FsyncErr != disk.FsyncErrLinux || b.Disk.FsyncErr != disk.FsyncErrPosix {
			t.Fatalf("%s: %v, %s: %v", c.linux, p.Disk.FsyncErr, c.base, b.Disk.FsyncErr)
		}
		pd := p.Disk
		pd.FsyncErr = disk.FsyncErrPosix
		if pd != b.Disk || !reflect.DeepEqual(p.Net, b.Net) {
			t.Fatalf("%s rates differ from %s", c.linux, c.base)
		}
		a, err := newArm(p, faultTune{Rate: "10"}, nil)
		if err != nil || a.Disk.FsyncErr != disk.FsyncErrLinux || a.Disk.EIOProb != 0.1 {
			t.Fatalf("%s arm: %+v %v", c.linux, a, err)
		}
		if !strings.Contains(profileHelp(), c.linux) {
			t.Fatalf("help lacks %s:\n%s", c.linux, profileHelp())
		}
	}
	for _, line := range strings.Split(profileHelp(), "\n") {
		if len(line) > 80 {
			t.Fatalf("help line over 80 columns: %q", line)
		}
	}
}
