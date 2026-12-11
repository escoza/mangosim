package scenario

import (
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"
)

// TestCheckPassesFsyncErr: check hands the run's -fsyncerr to the kit, so a
// linux run's ack-without-effect carries the fsync EIO clause (checker
// SPEC.md invariant 26) and the same trace under posix does not.
func TestCheckPassesFsyncErr(t *testing.T) {
	tr := []byte("0.000000000 n0.0  spawn\n" +
		"0.000000000 n1.0  spawn\n" +
		"1.000000000 n0.0  disk: EIO fsync ino=9 path=data/00001.mem\n" +
		"1.900000000 n1.0  | EV kv.inv id=c0-1 op=put key=k0 val=c0-1\n" +
		"2.000000000 n1.0  | EV kv.ok id=c0-1\n" +
		"5.000000000 n1.0  | EV ack scope=badger id=c0-1\n")
	for _, c := range []struct {
		mode disk.FsyncErrMode
		want bool
	}{{disk.FsyncErrLinux, true}, {disk.FsyncErrPosix, false}} {
		var cfg host.Config
		cfg.Servers = 1
		out := check(cfg, 1, &host.Result{Trace: tr}, sim.RaftOptions{FsyncErr: c.mode})
		if out.Report.Kit == nil {
			t.Fatalf("%v: no kit report", c.mode)
		}
		found, marked := false, false
		for _, v := range out.Report.Kit.Violations {
			if v.Class() == "ack-without-effect" {
				found = true
				marked = marked || strings.HasSuffix(v.Text(), ", after an fsync EIO on n0.0 at 1.000000000s path=data/00001.mem")
			}
		}
		if !found || marked != c.want {
			t.Errorf("%v: ack-without-effect found=%v marked=%v, want marked=%v: %v", c.mode, found, marked, c.want, out.Report.Kit.Violations)
		}
	}
}
