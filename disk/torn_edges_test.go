package disk

import (
	"bytes"
	"testing"
	"time"
)

// tornDraw is one of ext4's writeback draws in tornDraws: the delay the
// timer drew, named, with the landings that name it.
type tornDraw struct {
	name string                                  // the draw's name, drawOf's word for it
	land func(p fsProfile, d time.Duration) bool // whether d, a landing's delay after the write, is this draw
}

// tornDraws is ext4's writeback draws in armWriteback's pick order (its ds
// table: data first, then the non-zero early and late), each with the
// landing delays that name it. On ext4 the three sets are disjoint (5 or
// 10 s, 30 s, [35, 40) s; TestLateDrawPhase), so the walk's order picks the
// same case the old value comparisons did.
var tornDraws = []tornDraw{
	{"data", func(p fsProfile, d time.Duration) bool { return d == p.data }},
	{"early", func(p fsProfile, d time.Duration) bool { return d == p.early || d == earlyLand(p) }},
	{"late", func(p fsProfile, d time.Duration) bool { return d >= p.late && d < p.late+p.flusher }},
}

// drawOf names the delay file in's writeback timer drew under ext4, read
// off the timer (wbAt - dirtyAt), not off Inode's marks: "early", "data",
// "late" (late plus a phase under flusher), "" with no timer, "?" for none
// of those. The case is picked by the index of the tornDraws entry whose
// land holds, the table armWriteback draws its index into, not by a
// switch comparing the landing against p.late (review 1222's pick index:
// the code sets wbIdle and wbEarly by comparing values, and a profile with
// two equal delays would light both flags).
func drawOf(in *Inode) string {
	if in.wbAt == 0 {
		return ""
	}
	p := fsProfiles[FSExt4]
	d := time.Duration(in.wbAt - in.dirtyAt)
	for _, dr := range tornDraws {
		if dr.land(p, d) {
			return dr.name
		}
	}
	return "?"
}

// TestTearOrderedWindowEdges: tearOrdered's ahead bound (FS.ownMapped) at
// the edges of each writeback draw's flight window, on a file with no
// durable data (a 43-byte write to a fresh file whose name is durable) and
// on one with a durable page (an fsynced page, then a page appended at
// 1 s), with the file's own fsync waiting on the device (rule 2) or not.
// A torn crash at wbAt+off for off in {-flight-1ns (before the window),
// -flight (its start), -1ns (its last instant), 0 and +1ns (landed)}:
//   - landed: the writeback persisted the file, so it reads its whole data.
//   - before the window with no fsync waiting: the file is not in flight,
//     so it reads its durable data.
//   - the early draw with no fsync waiting: both files run past their
//     durable end's page, so the landing waits for its map commit
//     (FS.mapWait) and up to its last instant no size past the durable
//     one: the durable data only, never zeros or the whole data.
//   - bounded (no fsync waiting, the late draw on a file with no durable
//     data): never a committed size over a dropped page (zeros), and some
//     seed keeps the data (the torn draw ran).
//   - the fsync waiting, before or inside the window: in flight by its own
//     fsync (syncOnly) with no journal commit since its own I/O was issued
//     (no write here arms one: a fresh file has no allocated block and the
//     durable page ends page-aligned, sizeRaised), so old or full, never a
//     zero tail (tearSynced), and some seed keeps the data; a writeback in
//     flight raises i_disksize only in a handle no commit carried.
//   - unbounded (no fsync waiting: the data draw, or the late one on a file
//     with a durable page; row D3): some seed gives that size.
//
// So the late bound and the map-commit bound end at the landing, not
// before it (a bound that ends 1 ms or 100 ms early fails the -1ns row),
// and the early bound holds on a file with durable data too.
func TestTearOrderedWindowEdges(t *testing.T) {
	p := fsProfiles[FSExt4]
	meta := bytes.Repeat([]byte{'A'}, 43)
	type cell struct {
		draw          string        // the draw drawOf read off a's timer: "early", "data" or "late"
		durable, sync bool          // a had a durable page before its write; a's own fsync waits on the device at the crash
		off           time.Duration // the crash instant's offset from the landing wbAt, -flight-1ns to +1ns
	}
	// tally counts one cell's seeds.
	type tally struct {
		n    int // seeds whose timer drew the cell
		zero int // of them, crashes that read the data as zeros
		full int // of them, crashes that read the whole data
	}
	got := map[cell]*tally{}
	offs := []time.Duration{-p.flight - 1, -p.flight, -1, 0, 1}
	for _, durable := range []bool{false, true} {
		for _, sync := range []bool{false, true} {
			for _, off := range offs {
				for seed := uint64(0); seed < 300; seed++ {
					fs, now := tornFS(FSExt4, seed, time.Millisecond)
					ps := int(fs.pageSize())
					a := mustOpen(t, fs, "a", create)
					var old []byte
					data := meta
					if durable {
						old = bytes.Repeat([]byte{'B'}, ps)
						data = bytes.Repeat([]byte{'A'}, ps)
						fs.WriteAt(a, old, 0)
						fs.Fsync(a)
					}
					fs.Fsync(fs.Root())
					if durable {
						*now = sec
					}
					fs.WriteAt(a, data, int64(len(old)))
					c := cell{drawOf(a), durable, sync, off}
					if c.draw == "" || c.draw == "?" || len(a.dur) != len(old) {
						t.Fatalf("seed %d: setup: draw %q (wbAt-dirtyAt %v), durable %d bytes, want one of the profile's delays and %d", seed, c.draw, time.Duration(a.wbAt-a.dirtyAt), len(a.dur), len(old))
					}
					*now = a.wbAt + int64(off)
					if sync && (fs.SyncBegin(a, 1) == 0 || a.syncAt == 0) {
						t.Fatalf("seed %d %+v: setup: a's fsync is not waiting on the device", seed, c)
					}
					if !sync && off < 0 && fs.inFlight(a, *now) != (off >= -p.flight) {
						t.Fatalf("seed %d %+v: setup: in flight %v", seed, c, fs.inFlight(a, *now))
					}
					fs.Crash()
					tl := got[c]
					if tl == nil {
						tl = &tally{}
						got[c] = tl
					}
					tl.n++
					switch r := fs.Dump()["a"]; r {
					case string(old) + string(data):
						tl.full++
					case string(old) + string(make([]byte, len(data))):
						tl.zero++
					case string(old):
					default:
						t.Fatalf("seed %d %+v: %d bytes", seed, c, len(r))
					}
				}
			}
		}
	}
	for _, draw := range []string{"early", "data", "late"} {
		for _, durable := range []bool{false, true} {
			for _, sync := range []bool{false, true} {
				for _, off := range offs {
					c := cell{draw, durable, sync, off}
					tl := got[c]
					if tl == nil || tl.n == 0 {
						t.Errorf("%+v: no seed of 300 drew it", c)
						continue
					}
					bounded := !sync && draw == "late" && !durable
					switch {
					case off >= 0:
						if tl.full != tl.n {
							t.Errorf("%+v: %d of %d seeds read the whole data after the landing (%d zero tails)", c, tl.full, tl.n, tl.zero)
						}
					case off < -p.flight && !sync:
						if tl.zero != 0 || tl.full != 0 {
							t.Errorf("%+v: before the window, %d zero tails and %d whole of %d seeds: the file is not in flight", c, tl.zero, tl.full, tl.n)
						}
					case sync:
						if tl.zero != 0 || tl.full == 0 {
							t.Errorf("%+v: with the fsync waiting and no commit, %d zero tails and %d whole of %d seeds: want old or full only, both reached", c, tl.zero, tl.full, tl.n)
						}
					case !sync && draw == "early":
						if tl.zero != 0 || tl.full != 0 {
							t.Errorf("%+v: before the map commit, %d zero tails and %d whole of %d seeds: want the durable data only (mapWait)", c, tl.zero, tl.full, tl.n)
						}
					case bounded:
						if tl.zero != 0 {
							t.Errorf("%+v: %d of %d seeds committed a size over a dropped page before the landing (the ahead bound does not hold up to it)", c, tl.zero, tl.n)
						}
						if tl.full == 0 {
							t.Errorf("%+v: no seed of %d kept the data: the torn draw did not run", c, tl.n)
						}
					default:
						if tl.zero == 0 {
							t.Errorf("%+v: no seed of %d committed a size over a dropped page: the unbounded ahead (row D3) is lost", c, tl.n)
						}
					}
				}
			}
		}
	}
	// The bare early arm of tornDraws: a file whose write ends inside its
	// durable end's page (needsMap false, the matrix's files all run past
	// it) is armed at p.early exactly, with no map commit added
	// (armWriteback: in.wbMap needs fs.needsMap), so drawOf names it through
	// the bare d == p.early alternative, not through earlyLand. Dropping
	// that alternative turns this draw into "?" and fails here.
	t.Run("bare early arm", func(t *testing.T) {
		n := 0
		for seed := uint64(0); seed < 300; seed++ {
			fs, now := tornFS(FSExt4, seed, time.Millisecond)
			ps := int(fs.pageSize())
			a := mustOpen(t, fs, "a", create)
			old := bytes.Repeat([]byte{'B'}, ps+100) // the durable end is not page-aligned
			fs.WriteAt(a, old, 0)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			*now = sec
			fs.WriteAt(a, meta, int64(len(old))) // ends inside the durable end's page: no map commit
			if len(a.dur) != len(old) {
				t.Fatalf("seed %d: setup: %d bytes durable, want %d", seed, len(a.dur), len(old))
			}
			if d := time.Duration(a.wbAt - a.dirtyAt); d != p.early {
				continue // drew data or late, not the early delay
			}
			n++
			if got := drawOf(a); got != "early" {
				t.Fatalf("seed %d: armed at p.early (%v), drawOf says %q: the bare d == p.early arm is gone", seed, p.early, got)
			}
			*now = a.wbAt // the landing runs at p.early, with no map commit to wait for
			fs.Crash()
			if r := fs.Dump()["a"]; r != string(old)+string(meta) {
				t.Fatalf("seed %d: after the landing at p.early: %d bytes, want the whole data", seed, len(r))
			}
		}
		if n == 0 {
			t.Fatal("no seed of 300 drew the bare early delay; the case was not reached")
		}
	})
}

// tornMoveOn is one variant of tornMoveOns, the shared table of ways to
// move a file's writeback timer on one period past a landing that cannot
// run.
type tornMoveOn struct {
	name   string                 // the variant's name, in the tests' failures
	stop   func(fs *FS, a *Inode) // makes the landing's tick skip or its writeback fail
	resume func(fs *FS, a *Inode) // undoes stop, without a power loss
}

// tornMoveOns is the stop/resume table TestTearOrderedMovedOn and
// TestTearOrderedEarlyWindow d walk: a dead filesystem (read-only, shut
// down) skips the landing's writeback, and one onto a bad range under
// FsyncErrPosix fails it; either way the timer re-arms one data period
// later with nothing durable.
var tornMoveOns = []tornMoveOn{
	{"readonly", func(fs *FS, _ *Inode) { fs.SetReadonly(true) }, func(fs *FS, _ *Inode) { fs.SetReadonly(false) }},
	{"shutdown", func(fs *FS, _ *Inode) { fs.SetShutdown(true) }, func(fs *FS, _ *Inode) { fs.SetShutdown(false) }},
	{"bad sector, posix fsync errors", func(fs *FS, a *Inode) { fs.AddBadRange(a, 0, 512) }, func(fs *FS, a *Inode) { fs.RemoveBadRange(a.Ino, 0, 512) }},
}

// TestTearOrderedMovedOn: a writeback timer that drew early or late
// (idle) and then moved on a data period, because the filesystem was dead
// at its landing (read-only, shutdown) or its writeback failed on a bad
// sector under FsyncErrPosix (writebackErr: the failed writeback had
// mapped the blocks and raised i_disksize, fs/ext4/inode.c
// mpage_map_and_submit_extent), keeps neither bound (FS.ownMapped): a
// torn crash with its next writeback in flight may commit the size over
// zeros (row D3), as for the data draw.
func TestTearOrderedMovedOn(t *testing.T) {
	p := fsProfiles[FSExt4]
	meta := bytes.Repeat([]byte{'A'}, 43)
	zeros := string(make([]byte, len(meta)))
	fresh := func(t *testing.T, fs *FS) *Inode {
		t.Helper()
		a := mustOpen(t, fs, "a", create)
		fs.Fsync(fs.Root())
		fs.WriteAt(a, meta, 0)
		return a
	}
	for _, draw := range []string{"early", "late"} {
		for _, c := range tornMoveOns {
			n, z := 0, 0
			for seed := uint64(0); seed < 300; seed++ {
				now := new(int64)
				fs := newFS(Mode{Torn: true, FS: FSExt4, FsyncErr: FsyncErrPosix}, seed)
				fs.Clock = func() int64 { return *now }
				a := fresh(t, fs)
				if drawOf(a) != draw {
					continue
				}
				n++
				land := a.wbAt
				*now = sec
				c.stop(fs, a)
				*now = land + sec
				c.resume(fs, a) // its tick skips or fails the landing: the timer moves on one data period
				next := land + int64(p.data)
				if a.wbAt != next || len(a.dur) != 0 || fs.BadRanges() != 0 {
					t.Fatalf("%s %s seed %d: setup: wbAt=%d durable %d bytes, %d bad ranges; want the timer at %d, nothing durable, none", draw, c.name, seed, a.wbAt, len(a.dur), fs.BadRanges(), next)
				}
				*now = next - int64(p.flight)/2 // its own next writeback is in flight (rule 1)
				fs.Crash()
				switch got := fs.Dump()["a"]; got {
				case "", string(meta):
				case zeros:
					z++
				default:
					t.Fatalf("%s %s seed %d: %d bytes", draw, c.name, seed, len(got))
				}
			}
			if n == 0 || z == 0 {
				t.Errorf("%s %s: %d seeds drew it, %d zeros: a timer moved on past its landing kept the %s bound", draw, c.name, n, z, draw)
			}
		}
	}
}

// TestCommitAllZeroMovedOn: commitAll's zeroSize path on a fresh ext4 file
// whose writeback timer drew the idle delay (Inode.wbIdle) and then moved
// on with its data still dirty and nothing durable. The only move-on that
// leaves wbAt 0 that way is a writeback onto a bad range under a Linux
// FsyncErr model (writebackErr: failWriteback drops the dirty set and stops
// the timer without clearing wbIdle). The file's creation link must still
// be uncommitted then, but the commit timer (5.1 s) always fires before an
// idle landing (late, 35-40 s), so the test holds the filesystem read-only
// and ticks just below the landing: each dead tick pushes the commit
// instant one period on without committing (nextPeriod), and the file's own
// timer is not yet due in them. Revived, the landing fails on the bad range
// and the next due commit — the journal timer armed at the creation, not an
// fsync — closes the transaction still holding the creation link and makes
// the file durable at its current size, all zeros: the guard's first arm
// (in.wbAt == 0) carries it, wbIdle still set. The crash is plain in
// effect: the failed writeback left no dirty sector and the commit no
// uncommitted op, so the torn draw keeps nothing. The idle sibling, the
// same file crashed with its timer still pending, commits empty (length 0):
// the guard's second arm (!in.wbIdle) holds the size back.
func TestCommitAllZeroMovedOn(t *testing.T) {
	meta := bytes.Repeat([]byte{'A'}, 43)
	zeros := string(make([]byte, len(meta)))
	for _, c := range []struct {
		name  string
		moved bool
	}{
		{"idle", false},
		{"moved on", true},
	} {
		n := 0 // seeds whose timer drew the idle delay: the cell this pass pins
		for seed := uint64(0); seed < 300; seed++ {
			now := new(int64)
			fs := newFS(Mode{Torn: true, FS: FSExt4, FsyncErr: FsyncErrLinux}, seed)
			fs.Clock = func() int64 { return *now }
			a := mustOpen(t, fs, "a", create) // logs the creation link, arms the 5.1 s commit timer
			fs.WriteAt(a, meta, 0)            // dirties the file; the timer draws one of ext4's three delays
			if drawOf(a) != "late" {
				continue
			}
			n++
			if len(a.dur) != 0 || !a.wbIdle || a.wbAt == 0 {
				t.Fatalf("%s, seed %d: setup: %d bytes durable, timer at %d idle %v; want nothing durable and the idle timer armed", c.name, seed, len(a.dur), a.wbAt, a.wbIdle)
			}
			land := a.wbAt // the idle landing: late 35 s plus a phase in [0, flusher)
			if c.moved {
				fs.AddBadRange(a, 0, 512) // the landing's writeback fails (badDirty, writebackErr)
				fs.SetReadonly(true)      // its tick at 0 s finds nothing due
				// Dead ticks below the landing push the commit instant past
				// it without committing, so the creation link survives; the
				// file's timer is never due in them (now stays under land).
				*now = land - 1
				fs.SetReadonly(true) // a dead tick: the commit instant moves past now
				for i := 0; fs.commitAt < land; i++ {
					if i > 2 {
						t.Fatalf("%s, seed %d: the commit instant %d never moved past the landing %d", c.name, seed, fs.commitAt, land)
					}
					*now = fs.commitAt
					fs.SetReadonly(true) // a dead tick: the commit moves one period on
				}
				fs.SetReadonly(false) // its tick runs still dead, so nothing is due
				if a.wbAt != land || !a.wbIdle || len(a.dur) != 0 || len(fs.journal) != 1 {
					t.Fatalf("%s, seed %d: setup: timer at %d idle %v, %d bytes durable, %d journal ops; want the timer still idle at %d, nothing durable, the creation link uncommitted", c.name, seed, a.wbAt, a.wbIdle, len(a.dur), len(fs.journal), land)
				}
				*now = land + 6*sec // past the landing and the pushed commit instant (under land+5.1 s)
			} else {
				*now = 6 * sec // past the 5.1 s commit, the idle timer still pending
			}
			fs.Crash() // its tick runs the landing, then the due commit: the journal timer, not an fsync
			in, e := fs.Lookup(fs.Root(), "a")
			if e != OK {
				t.Fatalf("%s, seed %d: the name is gone after the commit: %v", c.name, seed, e)
			}
			want := ""
			if c.moved {
				want = zeros
				if fs.Stats.ZeroSized != 1 || fs.Stats.WritebackErrs != 1 {
					t.Fatalf("%s, seed %d: %d zero-sized commits and %d failed writebacks; want one of each", c.name, seed, fs.Stats.ZeroSized, fs.Stats.WritebackErrs)
				}
			} else if fs.Stats.ZeroSized != 0 {
				t.Fatalf("%s, seed %d: %d zero-sized commits; want none while the timer is idle", c.name, seed, fs.Stats.ZeroSized)
			}
			if got := string(in.data); got != want {
				t.Fatalf("%s, seed %d: %d bytes after the crash; want %d", c.name, seed, len(got), len(want))
			}
		}
		if n == 0 {
			t.Errorf("%s: no seed of 300 drew the idle delay; the case was not reached", c.name)
		}
		t.Logf("%s: %d of 300 seeds drew the idle delay", c.name, n)
	}
}
