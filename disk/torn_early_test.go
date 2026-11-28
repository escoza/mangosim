package disk

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// earlyLand is when an early-drawn writeback of a file that needsMap lands
// after its write (fsProfile.mapCommit): every fresh file the early-window
// tests write runs past its empty durable end's page.
func earlyLand(p fsProfile) time.Duration { return p.early + p.mapCommit }

// TestTearOrderedEarlyWindow: tearOrdered's ahead bound before an early
// writeback timer lands. A fresh file written and not fsynced whose
// writeback timer drew the profile's early delay is in flight by rule 1 for
// fsProfile.flight before the timer fires, but nothing has mapped its blocks
// yet (ext4 delalloc: i_disksize stays at the durable size until writeback
// maps the extents; the b5 kernels left the file empty at n7.52 and n20,
// testdata/conform-table.txt), so a torn crash there commits its size only
// within its last already-allocated block: never a size over dropped
// sectors; and since the file runs past its empty durable end's page, its
// landing waits for its map commit (FS.mapWait), so no size past the
// durable one at all. Cases: (a) the b5 workload crashed inside the early
// window never reads zeros; (b) the same shape alone: the early-drawn
// seeds, in flight by rule 1 only, reach empty only, never zeros or full; (c) an early timer
// beside the file's own fsync waiting on the device (rule 2), with a
// journal commit landing inside the fsync (another file's fsync), keeps the
// unbounded draw; (d) an early timer that a dead filesystem or a failed
// writeback moved on to the next period is no longer early, so the file
// keeps the unbounded draw when its next writeback is in flight; (e) a
// clone keeps the early mark (clone.go copies Inode field by field). The early
// draw is read off the timer (wbAt - dirtyAt), not off Inode's mark, so the
// test holds the behaviour, not the field.
func TestTearOrderedEarlyWindow(t *testing.T) {
	p := fsProfiles[FSExt4]
	meta := bytes.Repeat([]byte{'A'}, 43)
	zeros := string(make([]byte, len(meta)))
	early := func(in *Inode) bool { return in.wbAt != 0 && in.wbAt-in.dirtyAt == int64(earlyLand(p)) }
	// Marks inside the window: a timer drawn at 0 lands at early, and the
	// file is in flight by rule 1 for flight before it.
	win := []time.Duration{earlyLand(p) - p.flight, earlyLand(p) - p.flight/2, earlyLand(p) - 500*time.Millisecond, earlyLand(p) - time.Millisecond}

	t.Run("a the b5 workload inside the early window", func(t *testing.T) {
		for _, at := range win {
			seen := map[string]int{}
			for seed := uint64(1); seed <= profileSeeds; seed++ {
				seen[b5Sim(Mode{FS: FSExt4, Torn: true}, seed, at)]++
			}
			if seen["zeros"] > 0 {
				t.Errorf("b5 at %v: zeros in %d of %d seeds (a committed size over a never-mapped block before the early writeback landed): %v", at, seen["zeros"], profileSeeds, seen)
			}
			if seen["empty"] == 0 {
				t.Errorf("b5 at %v: never empty: %v", at, seen)
			}
		}
	})

	// fresh writes meta to a new file whose name is durable at 0 and
	// reports the file and whether its timer drew the early delay.
	fresh := func(t *testing.T, fs *FS) (*Inode, bool) {
		t.Helper()
		a := mustOpen(t, fs, "a", create)
		fs.Fsync(fs.Root()) // the name is durable; no journal op of a's is left
		fs.WriteAt(a, meta, 0)
		return a, early(a)
	}

	t.Run("b a fresh file before its early timer lands", func(t *testing.T) {
		for _, at := range win {
			seen := map[string]bool{}
			n := 0
			for seed := uint64(0); seed < 300; seed++ {
				fs, now := tornFS(FSExt4, seed, 0)
				a, e := fresh(t, fs)
				*now = int64(at)
				if e {
					n++
					if !fs.ownFlight(a, *now) || a.syncAt != 0 || a.pullAt != 0 {
						t.Fatalf("seed %d at %v: setup: ownFlight=%v syncAt=%d pullAt=%d, want rule 1 alone", seed, at, fs.ownFlight(a, *now), a.syncAt, a.pullAt)
					}
				}
				fs.Crash()
				switch got := fs.Dump()["a"]; got {
				case "", string(meta):
					if e {
						seen[got] = true
					}
				case zeros:
					t.Fatalf("seed %d at %v: early=%v: a torn crash left %d zero bytes before the early writeback landed (a size over a never-mapped block)", seed, at, e, len(got))
				default:
					t.Fatalf("seed %d at %v: %d bytes", seed, at, len(got))
				}
			}
			if n == 0 || !seen[""] || seen[string(meta)] {
				t.Errorf("at %v: %d early-drawn seeds, seen %v: want empty only before the map commit (mapWait)", at, n, seen)
			}
		}
	})

	t.Run("c an early timer beside the file's own fsync", func(t *testing.T) {
		n, z := 0, 0
		for seed := uint64(0); seed < 300; seed++ {
			fs, now := tornFS(FSExt4, seed, time.Millisecond)
			a, e := fresh(t, fs)
			if !e {
				continue
			}
			n++
			*now = int64(earlyLand(p) - 500*time.Millisecond)
			if fs.SyncBegin(a, 1) == 0 || a.syncAt == 0 {
				t.Fatalf("seed %d: setup: a's fsync is not waiting on the device", seed)
			}
			fsyncOther(t, fs, "b") // its commit lands inside a's fsync
			if !a.syncCommit || fs.syncOnly(a, *now) {
				t.Fatalf("seed %d: setup: syncCommit=%v syncOnly=%v, want true false", seed, a.syncCommit, fs.syncOnly(a, *now))
			}
			fs.Crash()
			switch got := fs.Dump()["a"]; got {
			case "", string(meta):
			case zeros:
				z++ // row D3: the fsync mapped the blocks, the commit carried the size
			default:
				t.Fatalf("seed %d: %d bytes", seed, len(got))
			}
		}
		if n == 0 || z == 0 {
			t.Errorf("%d early-drawn seeds, %d zeros: a file whose own fsync waits on the device lost the unbounded sizeAhead draw", n, z)
		}
	})

	t.Run("d an early timer moved on to the next period", func(t *testing.T) {
		// stop runs at 1 s, before the early landing (earlyLand after the
		// write), and resume one second past it, without a power loss, off
		// the shared tornMoveOns table TestTearOrderedMovedOn also walks.
		for _, c := range tornMoveOns {
			n, z := 0, 0
			for seed := uint64(0); seed < 300; seed++ {
				now := new(int64)
				fs := newFS(Mode{Torn: true, FS: FSExt4, FsyncErr: FsyncErrPosix}, seed)
				fs.Clock = func() int64 { return *now }
				a, e := fresh(t, fs)
				if !e {
					continue
				}
				n++
				*now = sec
				c.stop(fs, a)
				*now = int64(earlyLand(p)) + sec
				c.resume(fs, a) // its tick skips or fails the early writeback: the timer moves on one data period
				next := int64(earlyLand(p) + p.data)
				if a.wbAt != next || len(a.dur) != 0 || fs.BadRanges() != 0 {
					t.Fatalf("%s seed %d: setup: wbAt=%d durable %d bytes, %d bad ranges; want the timer at %d, nothing durable, none", c.name, seed, a.wbAt, len(a.dur), fs.BadRanges(), next)
				}
				*now = next - int64(p.flight)/2 // its own next writeback is in flight (rule 1)
				fs.Crash()
				switch got := fs.Dump()["a"]; got {
				case "", string(meta):
				case zeros:
					z++
				default:
					t.Fatalf("%s seed %d: %d bytes", c.name, seed, len(got))
				}
			}
			if n == 0 || z == 0 {
				t.Errorf("%s: %d early-drawn seeds, %d zeros: a timer moved on past its early landing kept the early bound", c.name, n, z)
			}
		}
	})

	t.Run("e a clone keeps the early mark", func(t *testing.T) {
		n := 0
		for seed := uint64(0); seed < 30; seed++ {
			fs, now := tornFS(FSExt4, seed, 0)
			a, e := fresh(t, fs)
			if !e {
				continue
			}
			n++
			*now = int64(earlyLand(p) - 500*time.Millisecond)
			c, m := fs.Clone(newFS(Mode{}, 2).Rng())
			if x := m(a); !c.ownFlight(x, *now) || c.ownMapped(x, *now) || fs.ownMapped(a, *now) {
				t.Errorf("seed %d: clone ownFlight=%v ownMapped=%v, original ownMapped=%v; want true false false", seed, c.ownFlight(x, *now), c.ownMapped(x, *now), fs.ownMapped(a, *now))
			}
		}
		if n == 0 {
			t.Error("no early-drawn seed")
		}
	})
}

// TestLateDrawPhase: dirtied's writeback draw. On ext4 (a flusher bound) a
// timer that drew late lands late plus a phase uniform in [0, flusher), the
// kupdate pass's place in its period (fsProfile.late); one that drew early
// or data lands exactly that long after the write (fsProfile.early, data).
// XFS has no flusher bound, so its late is fixed too. The phase comes from
// the FS's seeded stream (H1): a seed gives the same landing again, and the
// seeds spread over the period.
func TestLateDrawPhase(t *testing.T) {
	if p := fsProfiles[FSExt4]; earlyLand(p) == p.early || earlyLand(p) == p.data || earlyLand(p) == p.late {
		t.Fatalf("ext4 early %v plus mapCommit %v is another delay: the draws cannot be told apart", p.early, p.mapCommit)
	}
	for _, fsp := range []FSProfile{FSExt4, FSXFS} {
		p := fsProfiles[fsp]
		land := func(seed uint64) (time.Duration, int64) {
			fs, now := tornFS(fsp, seed, 0)
			*now = 7 * sec
			f := mustOpen(t, fs, "f", create)
			fs.Fsync(fs.Root())
			fs.WriteAt(f, []byte("x"), 0)
			if f.dirtyAt != *now {
				t.Fatalf("fs %d seed %d: setup: dirtyAt %d, want %d", fsp, seed, f.dirtyAt, *now)
			}
			return time.Duration(f.wbAt - f.dirtyAt), f.wbAt
		}
		drew := map[string]int{}
		phases := map[time.Duration]bool{}
		for seed := uint64(0); seed < 400; seed++ {
			d, at := land(seed)
			if _, again := land(seed); again != at {
				t.Fatalf("fs %d seed %d: landing %d then %d: not the seeded stream", fsp, seed, at, again)
			}
			switch {
			case d == p.data:
				drew["data"]++
			case p.early != 0 && d == earlyLand(p): // a fresh file needsMap
				drew["early"]++
			case p.late != 0 && d >= p.late && d < p.late+max(p.flusher, 1):
				drew["late"]++
				phases[d-p.late] = true
			default:
				t.Errorf("fs %d seed %d: lands %v after the write: not data %v, early %v, or late %v plus a phase under %v", fsp, seed, d, p.data, p.early, p.late, p.flusher)
			}
		}
		for _, k := range []string{"data", "early", "late"} {
			if want := k == "data" || (k == "early" && p.early != 0) || (k == "late" && p.late != 0); want != (drew[k] > 0) {
				t.Errorf("fs %d: %d of 400 seeds drew %s", fsp, drew[k], k)
			}
		}
		if p.flusher == 0 {
			if len(phases) != 1 || !phases[0] {
				t.Errorf("fs %d: late phases %v, want only 0 (no flusher bound)", fsp, phases)
			}
			continue
		}
		// The late draws spread over the period: most phases distinct, both
		// halves of it reached.
		lo, hi := false, false
		for ph := range phases {
			lo = lo || ph < p.flusher/2
			hi = hi || ph >= p.flusher/2
		}
		if len(phases) < drew["late"]*9/10 || !lo || !hi {
			t.Errorf("fs %d: %d late draws, %d distinct phases, low half %v, high half %v: not uniform over [0, %v)", fsp, drew["late"], len(phases), lo, hi, p.flusher)
		}
	}
}

// TestAppendHoleAt45s: the ext4 profile reaches the hole 6.1 and 6.1.190
// gave for append_nofsync at n45 (kernel-sets.txt hole:40). The appends'
// late writeback lands at a drawn phase after 35 s (fsProfile.late), so a
// torn crash at 45 s finds some seeds with it in flight; a fixed 35 s
// landing has written every append back by then.
func TestAppendHoleAt45s(t *testing.T) {
	if !kernelGave(t, "ext4 append_nofsync n45", "hole") {
		t.Fatal("setup: no kernel gave hole at ext4 append_nofsync n45")
	}
	at := markElapsed(t, "d3", "ext4")["append_nofsync"]["n45"]
	if at < 45*time.Second || at > 46*time.Second {
		t.Fatalf("setup: n45 at %v", at)
	}
	got := simLabels(FSExt4, "append_nofsync", at)
	for l := range got {
		if strings.HasPrefix(l, "hole:") {
			return
		}
	}
	t.Errorf("ext4 append_nofsync at %v gives %s over %d seeds: no hole", at, spellSet(got), profileSeeds)
}

// TestTearOrderedLateWindow: tearOrdered's ahead bound before a late (idle)
// writeback timer lands (FS.ownMapped). A file with no durable data whose
// timer drew the late delay has no allocated block of its own until that
// writeback issues (ext4 delalloc), so a torn crash in flight by rule 1
// before the landing commits its size only within its last
// already-allocated block. Cases: (a) the b5 workload at n35, which the
// late draw's phase puts in flight for some seeds, never reads zeros and
// reaches the kernels' empty; (b) a fresh file before its late timer lands
// reaches empty and full but never zeros; (c) a late timer on a file that
// already has durable data keeps the unbounded draw (row D3): a torn crash
// may commit the appended page's size over zeros, the side the 6.1 n45
// append hole needs (TestAppendHoleAt45s). The late draw is read off
// the timer (wbAt - dirtyAt in [late, late+flusher)), not off Inode's mark.
func TestTearOrderedLateWindow(t *testing.T) {
	p := fsProfiles[FSExt4]
	if p.late == 0 || p.flusher == 0 {
		t.Fatalf("setup: ext4 late %v flusher %v", p.late, p.flusher)
	}
	late := func(in *Inode) bool {
		d := time.Duration(in.wbAt - in.dirtyAt)
		return in.wbAt != 0 && d >= p.late && d < p.late+p.flusher
	}

	t.Run("a the b5 workload at n35", func(t *testing.T) {
		seen := map[string]int{}
		for seed := uint64(1); seed <= profileSeeds; seed++ {
			seen[b5Sim(Mode{FS: FSExt4, Torn: true}, seed, 35*time.Second)]++
		}
		if seen["zeros"] > 0 || seen["empty"] == 0 {
			t.Errorf("b5 at n35 over %d seeds: %v; want no zeros (a committed size over a never-allocated block before the late writeback landed) and some empty (every measured kernel)", profileSeeds, seen)
		}
	})

	meta := bytes.Repeat([]byte{'A'}, 43)
	zeros := string(make([]byte, len(meta)))
	t.Run("b a fresh file before its late timer lands", func(t *testing.T) {
		n := 0
		seen := map[string]bool{}
		for seed := uint64(0); seed < 300; seed++ {
			fs, now := tornFS(FSExt4, seed, 0)
			a := mustOpen(t, fs, "a", create)
			fs.Fsync(fs.Root())
			fs.WriteAt(a, meta, 0)
			if !late(a) {
				continue
			}
			n++
			*now = a.wbAt - int64(p.flight)/2
			if !fs.ownFlight(a, *now) || a.syncAt != 0 || a.pullAt != 0 || len(a.dur) != 0 {
				t.Fatalf("seed %d: setup: ownFlight=%v syncAt=%d pullAt=%d durable %d bytes, want rule 1 alone on a file with nothing durable", seed, fs.ownFlight(a, *now), a.syncAt, a.pullAt, len(a.dur))
			}
			fs.Crash()
			switch got := fs.Dump()["a"]; got {
			case "", string(meta):
				seen[got] = true
			case zeros:
				t.Fatalf("seed %d: a torn crash at %v left %d zero bytes before the late writeback landed (a size over a never-allocated block)", seed, time.Duration(*now), len(got))
			default:
				t.Fatalf("seed %d: %d bytes", seed, len(got))
			}
		}
		if n == 0 || !seen[""] || !seen[string(meta)] {
			t.Errorf("%d late-drawn seeds, seen %v: the torn draw did not run before the late landing", n, seen)
		}
	})

	t.Run("c a late timer on a file with durable data", func(t *testing.T) {
		n, z := 0, 0
		for seed := uint64(0); seed < 300; seed++ {
			fs, now := tornFS(FSExt4, seed, 0)
			ps := int(fs.pageSize())
			old, app := bytes.Repeat([]byte{'B'}, ps), bytes.Repeat([]byte{'A'}, ps)
			a := mustOpen(t, fs, "a", create)
			fs.WriteAt(a, old, 0)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			*now = sec
			fs.WriteAt(a, app, int64(ps))
			if !late(a) {
				continue
			}
			n++
			if len(a.dur) != ps {
				t.Fatalf("seed %d: setup: durable %d bytes, want %d", seed, len(a.dur), ps)
			}
			*now = a.wbAt - int64(p.flight)/2
			fs.Crash()
			switch got := fs.Dump()["a"]; got {
			case string(old), string(old) + string(app):
			case string(old) + string(make([]byte, ps)):
				z++ // row D3: the size ran ahead of the kept prefix
			default:
				t.Fatalf("seed %d: %d bytes", seed, len(got))
			}
		}
		if n == 0 || z == 0 {
			t.Errorf("%d late-drawn seeds, %d zero tails: a late timer on a file with durable data lost the unbounded sizeAhead draw", n, z)
		}
	})
}
