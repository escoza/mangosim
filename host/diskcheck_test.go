package host

import (
	"errors"
	"testing"

	"go.escoza.com/mangosim/disk"
)

// Run validates Config.Disk before any side effect (R22): a torn profile
// other than posix with Torn false is refused with disk's sentinel, not run
// with torn crashes silently on, as it was before (PR #486 review). The same
// profile with Torn on, and Torn off with posix, pass the check and fail later
// only on the nil module.
func TestRunChecksDiskMode(t *testing.T) {
	for _, c := range []struct {
		mode disk.Mode
		bad  bool
	}{
		{disk.Mode{TornProfile: disk.TornOrdered}, true},
		{disk.Mode{TornProfile: disk.TornWriteback, FS: disk.FSExt4}, true},
		{disk.Mode{TornProfile: disk.TornOrdered, Torn: true}, false},
		{disk.Mode{FS: disk.FSExt4}, false},
	} {
		_, err := Run(nil, Config{RunSpec: RunSpec{Disk: c.mode}})
		if got := errors.Is(err, disk.ErrTornProfileNeedsTorn); got != c.bad {
			t.Errorf("%+v: Run error %v, want refused %v", c.mode, err, c.bad)
		}
	}
}
