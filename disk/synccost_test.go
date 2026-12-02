package disk

import (
	"fmt"
	"testing"
	"time"
)

// The fixed fsync cost (fsProfile.syncCost, docs/grounding.md D22): with
// Mode.FsyncLat 0 and no slow-disk window, an fsync under ext4 or
// xfs waits the profile's constant device time and draws nothing; an
// explicit FsyncLat and a slow window draw exactly as before, with the
// cost never added on top; posix stays at 0; no other call is charged.

// drewNothing fails unless fs's stream is where a twin's is: an FS on the
// same mode and seed that made the same create of "f" (a create may draw;
// xfs's does) and none of the calls under test.
func drewNothing(t *testing.T, what string, fs *FS, m Mode, seed uint64) {
	t.Helper()
	twin := newFS(m, seed)
	mustOpen(t, twin, "f", create)
	if a, b := fs.rng.Int64N(1<<62), twin.rng.Int64N(1<<62); a != b {
		t.Fatalf("%s consumed randomness: next draw %d, fresh %d", what, a, b)
	}
}

// TestSyncCostTable: every profile with a fixture charges 0 < syncCost <=
// scaledLat(0, 2)/2, the half of the smallest slow-window base, so the
// shortest slow-disk fsync (scale 2: uniform in [1 ms, 3 ms)) is never
// faster than a normal one; a profile without a fixture (posix) charges
// nothing (its contract: earlier traces unchanged). The two measured
// profiles' values are pinned: changing one moves every ext4 or xfs trace
// (one-way door 2 of the plan).
func TestSyncCostTable(t *testing.T) {
	limit := scaledLat(0, 2) / 2
	for i, p := range fsProfiles {
		switch {
		case p.fixture != "" && (p.syncCost <= 0 || p.syncCost > limit):
			t.Errorf("%s (%d): syncCost %v outside (0, %v]", p.name, i, p.syncCost, limit)
		case p.fixture == "" && p.syncCost != 0:
			t.Errorf("%s (%d): no fixture but syncCost %v, want 0", p.name, i, p.syncCost)
		}
	}
	for _, c := range []struct {
		fs   FSProfile
		want time.Duration
	}{{FSPosix, 0}, {FSExt4, time.Millisecond}, {FSXFS, time.Millisecond}} {
		if got := fsProfiles[c.fs].syncCost; got != c.want {
			t.Errorf("%v: syncCost %v, want %v", c.fs, got, c.want)
		}
	}
}

// TestSyncCostCharged is T4 (a)-(c) and (g): on ext4 and xfs with FsyncLat
// 0 at scale 1 (and 0, the other side of the scale <= 1 guard) SyncBegin
// returns syncCost on every call, a file's fsync marks it in flight
// (syncAt, rule 2) and Sync clears the mark, a directory's fsync is charged
// with no mark, and nothing is drawn; posix returns 0, marks nothing and
// draws nothing.
func TestSyncCostCharged(t *testing.T) {
	for _, fsp := range []FSProfile{FSPosix, FSExt4, FSXFS} {
		for _, scale := range []int{0, 1} {
			m := Mode{FS: fsp}
			fs := newFS(m, 11)
			now := int64(7 * sec)
			fs.Clock = func() int64 { return now }
			want := fsProfiles[fsp].syncCost
			f := mustOpen(t, fs, "f", create)
			for i := 0; i < 3; i++ {
				if d := fs.SyncBegin(f, scale); d != want {
					t.Fatalf("%v scale %d call %d: SyncBegin = %v, want %v", fsp, scale, i, d, want)
				}
				if marked := f.syncAt != 0; marked != (want > 0) {
					t.Fatalf("%v scale %d call %d: syncAt %d, want marked=%v", fsp, scale, i, f.syncAt, want > 0)
				}
				fs.Sync(f)
				if f.syncAt != 0 {
					t.Fatalf("%v: Sync left syncAt %d", fsp, f.syncAt)
				}
			}
			root := fs.Root()
			if d := fs.SyncBegin(root, scale); d != want || root.syncAt != 0 {
				t.Fatalf("%v scale %d: directory fsync = %v syncAt %d, want %v and no mark", fsp, scale, d, root.syncAt, want)
			}
			fs.Sync(root)
			drewNothing(t, fsp.String()+" default fsyncs", fs, m, 11)
		}
	}
}

// TestSyncCostNotAdded is T4 (d) and (e): a slow-disk window (scale 4) and
// an explicit FsyncLat (2 ms) give exactly the drawn value they gave before
// the cost, from exactly one draw, on every profile: the cost is never added
// on top and never replaces a draw.
func TestSyncCostNotAdded(t *testing.T) {
	for _, fsp := range []FSProfile{FSPosix, FSExt4, FSXFS} {
		for _, c := range []struct {
			name  string
			lat   time.Duration
			scale int
			base  time.Duration // scaledLat(lat, scale): the draw's range
		}{
			{"slow-disk scale 4", 0, 4, 4 * time.Millisecond},
			{"slow-disk scale 2", 0, 2, 2 * time.Millisecond},
			{"fsynclat 2ms", 2 * time.Millisecond, 1, 2 * time.Millisecond},
			{"fsynclat 2ms scale 0", 2 * time.Millisecond, 0, 2 * time.Millisecond},
			{"fsynclat 1ns", 1, 1, 1},
			{"fsynclat 2ms slow 3", 2 * time.Millisecond, 3, 6 * time.Millisecond},
		} {
			m := Mode{FS: fsp, FsyncLat: c.lat}
			fs := newFS(m, 21)
			f := mustOpen(t, fs, "f", create)
			twin := newFS(m, 21)
			mustOpen(t, twin, "f", create) // the same create, which may draw
			want := c.base/2 + time.Duration(twin.rng.Int64N(int64(c.base)))
			if d := fs.SyncBegin(f, c.scale); d != want {
				t.Errorf("%v %s: SyncBegin = %v, want the one-draw value %v", fsp, c.name, d, want)
			}
			// exactly one draw: the next values agree
			if a, b := fs.rng.Int64N(1<<62), twin.rng.Int64N(1<<62); a != b {
				t.Errorf("%v %s: not exactly one draw", fsp, c.name)
			}
		}
	}
}

// TestSyncCostOnlyFsync is T4 (f): no other call is charged. Under ext4 and
// xfs with every latency knob 0 a data write's WriteBegin and a read's,
// write's or metadata call's CallDelay return 0, set no write mark and draw
// nothing.
func TestSyncCostOnlyFsync(t *testing.T) {
	for _, fsp := range []FSProfile{FSExt4, FSXFS} {
		m := Mode{FS: fsp}
		fs := newFS(m, 31)
		f := mustOpen(t, fs, "f", create)
		if d := fs.WriteBegin(f, 1); d != 0 || f.writeAt != 0 {
			t.Fatalf("%v: WriteBegin = %v writeAt %d, want 0", fsp, d, f.writeAt)
		}
		for _, lat := range []time.Duration{m.ReadLat, m.WriteLat, m.OpLat} {
			if d := fs.CallDelay(lat, 1); d != 0 {
				t.Fatalf("%v: CallDelay(%v, 1) = %v, want 0", fsp, lat, d)
			}
		}
		drewNothing(t, fsp.String()+" other calls", fs, m, 31)
	}
}

// TestSyncCostDecidedAtSync is the state matrix's injected-fault and
// abandoned-wait rows at the disk, for a file and a directory under ext4
// and xfs with FsyncLat 0: an EIO or a lost fsync is decided by Sync, after
// the wait (SyncBegin returns the cost, draws nothing and decides nothing),
// as with a drawn wait; and a wait abandoned before Sync (a child process's
// kill, the run's end) leaves a file's mark, which the next Sync or a
// crash clears (docs/grounding.md D16). A directory's wait has no mark.
func TestSyncCostDecidedAtSync(t *testing.T) {
	for _, fsp := range []FSProfile{FSExt4, FSXFS} {
		cost := fsProfiles[fsp].syncCost
		for _, dir := range []bool{false, true} {
			for _, c := range []struct {
				name string
				set  func(*Mode)
			}{{"EIO", func(m *Mode) { m.EIOProb = 1 }}, {"lost", func(m *Mode) { m.LostFsyncProb = 1 }}} {
				base := Mode{FS: fsp}
				fs := newFS(base, 1)
				in := mustOpen(t, fs, "f", create) // before the fault mode: the create would draw it
				if dir {
					in = fs.Root()
				}
				m := base
				c.set(&m)
				fs.SetMode(m)
				if d := fs.SyncBegin(in, 1); d != cost {
					t.Fatalf("%v dir=%v %s: SyncBegin %v, want %v", fsp, dir, c.name, d, cost)
				}
				drewNothing(t, fmt.Sprintf("%v dir=%v %s SyncBegin", fsp, dir, c.name), fs, base, 1)
				lost, e := fs.Sync(in)
				if c.name == "EIO" && e != EIO || c.name == "lost" && (e != OK || !lost) {
					t.Errorf("%v dir=%v %s: Sync lost=%v e=%v", fsp, dir, c.name, lost, e)
				}
			}
			for _, end := range []string{"crash", "sync"} {
				fs, now := tornFS(fsp, 1, 0)
				*now = 100 * sec
				in := mustOpen(t, fs, "f", create)
				if dir {
					in = fs.Root()
				}
				fs.SyncBegin(in, 1) // abandoned: no Sync
				if want := !dir; (in.syncAt != 0) != want {
					t.Fatalf("%v dir=%v: abandoned wait syncAt=%d, want a mark %v", fsp, dir, in.syncAt, want)
				}
				if end == "crash" {
					fs.Crash()
				} else {
					fs.SyncBegin(in, 1)
					fs.Sync(in)
				}
				if in.syncAt != 0 {
					t.Errorf("%v dir=%v: %s left syncAt=%d", fsp, dir, end, in.syncAt)
				}
			}
		}
	}
}
