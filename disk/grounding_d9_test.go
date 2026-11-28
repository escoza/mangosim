package disk

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/probes/linux/probe"
)

// TestGrounding_D9 pins what the sim does on the D9 probe sequences (probes/linux/disk/d2, the
// trunc_* variants; the measured kernels are in probes/linux/testdata/kernel-sets.txt and the
// D9 table of docs/grounding.md): per Mode.FS profile and mark, the crash states over
// groundSeeds seeds, classified as the replay classifies the kernel's (probe.ClassifyTrunc),
// and the errno of the growing truncate on a full disk. It changes no sim behaviour: it records
// it, so a change to either shows up here and the row is re-read.
func TestGrounding_D9(t *testing.T) {
	marks := []int{0, 1, 5, 10, 30, 45}
	profiles := []FSProfile{FSPosix, FSExt4, FSXFS}
	// want: "<profile> <variant>" -> per mark n<s> (power loss s seconds after the ops) the
	// classes seen over the seeds; trunc_up_full's carry the grow's errno first.
	full := "n0 ok new; n1 ok new; n5 ok new; n10 ok new; n30 ok new; n45 ok new"
	synced := "n0 new; n1 new; n5 new; n10 new; n30 new; n45 new"
	want := map[string]string{
		"posix trunc_down_part":  "n0 old; n1 old; n5 old; n10 old; n30 old; n45 old",
		"posix trunc_down_block": "n0 old; n1 old; n5 old; n10 old; n30 old; n45 old",
		"posix trunc_down_fsync": synced,
		"posix trunc_up_full":    full,
		"ext4 trunc_down_part":   "n0 old; n1 old; n5 new,old; n10 new; n30 new; n45 new",
		"ext4 trunc_down_block":  "n0 old; n1 old; n5 new,old; n10 new; n30 new; n45 new",
		"ext4 trunc_down_fsync":  synced,
		"ext4 trunc_up_full":     full,
		"xfs trunc_down_part":    "n0 old; n1 old; n5 old; n10 old; n30 new,old; n45 new",
		"xfs trunc_down_block":   "n0 old; n1 old; n5 old; n10 old; n30 new,old; n45 new",
		"xfs trunc_down_fsync":   synced,
		"xfs trunc_up_full":      full,
	}
	for _, p := range profiles {
		for _, v := range []string{probe.TruncDownPart, probe.TruncDownBlock, probe.TruncDownFsync, probe.TruncUpFull} {
			var cells []string
			for _, n := range marks {
				var got []string
				for seed := uint64(1); seed <= groundSeeds; seed++ {
					if st := simTruncSeed(t, Mode{FS: p}, v, time.Duration(n)*time.Second, seed); !slices.Contains(got, st) {
						got = append(got, st)
					}
				}
				slices.Sort(got)
				cells = append(cells, fmt.Sprintf("n%d %s", n, strings.Join(got, ",")))
			}
			key := fmt.Sprintf("%v %s", p, v)
			if got := strings.Join(cells, "; "); got != want[key] {
				t.Errorf("%q: %q,", key, got)
			}
		}
	}
}

// simTruncSeed runs trunc_* variant v on a fresh disk under m and seed with the guest's ops at
// virtual time 0, powers off at at, and returns the file's class (probe.ClassifyTrunc), after
// the growing truncate's errno for trunc_up_full ("ok new": on a full disk the grow succeeds
// sparsely — it is a hole, no block — and the fsync after it makes the 1 MiB size durable, as
// on ext4 and XFS, where ftruncate to 1 MiB returns 0 and the file reads 1048576 after the
// power loss: the D9 fixtures' trunc_up_full rows).
func simTruncSeed(t *testing.T, m Mode, v string, at time.Duration, seed uint64) string {
	t.Helper()
	var now int64
	fs := newFS(m, seed)
	fs.Clock = func() int64 { return now }
	must := func(e Errno) {
		if e != OK {
			t.Fatalf("%s: %v", v, e)
		}
	}
	must(fs.Mkdir(fs.Root(), "base"))
	base, _ := fs.Lookup(fs.Root(), "base")
	from, to := probe.TruncSizes(v)
	in, e := fs.Open(fs.Root(), "base/a", OpenFlags{Create: true, Write: true})
	must(e)
	_, e = fs.WriteAt(in, probe.TruncData()[:from], 0)
	must(e)
	fs.Fsync(in) // the probe's sync -f before the setup mark: all of it durable
	fs.Fsync(base)
	fs.Fsync(fs.Root())
	pre := ""
	if v == probe.TruncUpFull {
		fs.SetFull(true) // the probe's fill
	}
	if e := fs.Truncate(in, int64(to)); v == probe.TruncUpFull {
		pre = map[Errno]string{OK: "ok", ENOSPC: "ENOSPC"}[e]
		if pre == "" {
			pre = fmt.Sprintf("errno%d", e)
		}
		pre += " "
	} else {
		must(e)
	}
	if v == probe.TruncDownFsync || v == probe.TruncUpFull {
		fs.Fsync(in)
	}
	now = int64(at)
	fs.Crash()
	f, e := fs.Lookup(fs.Root(), "base/a")
	if e != OK {
		return pre + "absent"
	}
	got := make([]byte, 2*max(from, to))
	n, _ := fs.ReadAt(f, got, 0)
	return pre + probe.ClassifyTrunc(v, got[:n])
}
