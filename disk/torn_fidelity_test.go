package disk

import (
	"bytes"
	"fmt"
	"maps"
	"testing"
	"time"
)

// Tests of the torn-crash fidelity change (the plan
// document): a torn crash under the ext4 and XFS profiles tears only files
// whose write is in flight (FS.inFlight, three rules), and a torn append keeps
// whole pages and a page-end size (FS.tearGrain, FS.tearSize). Every timing
// reads fsProfiles[...].flight, so a change of the value cannot turn a test
// vacuous.

func tornFS(fsp FSProfile, seed uint64, lat time.Duration) (*FS, *int64) {
	now := new(int64)
	fs := newFS(Mode{Torn: true, FS: fsp, FsyncLat: lat}, seed)
	fs.Clock = func() int64 { return *now }
	return fs, now
}

// TestTearOrderedPulledUnmapped: tearOrdered's pulled-unmapped guard. A file
// in flight only by rule 3 (another file's fsync's commit pulled it in), with
// no durable data, no writeback of its own landed and no fsync of its own,
// has no allocated block: under ext4 delalloc a buffered write maps none
// (ext4_da_get_block_prep, fs/ext4/inode.c:2034-2042 on v6.18.60) and the
// commit another file's fsync forced writes ordered data only for the inodes
// on its transaction's inode list (journal_submit_data_buffers over
// t_inode_list, fs/jbd2/commit.c), which such a file is not on. So a torn
// crash keeps none of its sectors — its link and a zero size may be
// committed (zeroSize), never its data (the b5 kernels' empty at n7.52).
// The controls hold the sides the guard must not touch: a file the pull
// found with durable data still tears (its last allocated block ends at its
// page), and a file with I/O of its own in flight at the crash — an early
// writeback timer due, or an fsync waiting on the device — keeps its draw,
// as TestTearOrderedEarlyWindow b and c hold for the unpulled shape.
func TestTearOrderedPulledUnmapped(t *testing.T) {
	p := fsProfiles[FSExt4]
	meta := bytes.Repeat([]byte{'A'}, 43)
	zeros := string(make([]byte, len(meta)))

	t.Run("a new file pulled by another fsync keeps nothing", func(t *testing.T) {
		// The companion d, pulled with durable data, keeps whole prefixes of
		// its loose append over the seeds: the crash tears pulled files, so
		// a's constant empty is the guard, not a draw that never ran.
		const dsize, app = 4096, 1024
		sizes := map[int]bool{}
		for seed := uint64(0); seed < 300; seed++ {
			fs, now := tornFS(FSExt4, seed, 0)
			*now = 100 * sec
			a := mustOpen(t, fs, "a", create)
			d := mustOpen(t, fs, "d", create)
			fs.WriteAt(d, bytes.Repeat([]byte{'D'}, dsize), 0)
			fs.Fsync(d)
			fs.Fsync(fs.Root()) // the names are durable; the journal empties
			fs.WriteAt(a, meta, 0)
			fs.WriteAt(d, bytes.Repeat([]byte{'E'}, app), dsize)
			b := mustOpen(t, fs, "b", create)
			fs.WriteAt(b, []byte("b"), 0)
			fs.Fsync(b) // its commit pulls a and d in (rule 3)
			if fs.ownFlight(a, *now) || !fs.inFlight(a, *now) || len(a.dur) != 0 {
				t.Fatalf("seed %d: setup: ownFlight=%v inFlight=%v durable %d bytes, want a pulled with nothing durable", seed, fs.ownFlight(a, *now), fs.inFlight(a, *now), len(a.dur))
			}
			fs.Crash()
			if got := fs.Dump()["a"]; got != "" {
				t.Fatalf("seed %d: a torn crash kept %d of a new pulled file's %d bytes (a commit another file forced carries no data of a file with no allocated block)", seed, len(got), len(meta))
			}
			got := []byte(fs.Dump()["d"])
			// The append (1024 bytes) lies inside d's next page, so the page
			// grain keeps it whole or drops it: only dsize and dsize+app can
			// be reached, never a sector prefix of the append between them.
			if len(got) != dsize && len(got) != dsize+app {
				t.Fatalf("seed %d: the pulled companion kept %d bytes, want its durable %d or the whole %d-byte append", seed, len(got), dsize, app)
			}
			if !bytes.Equal(got, append(bytes.Repeat([]byte{'D'}, dsize), bytes.Repeat([]byte{'E'}, len(got)-dsize)...)) {
				t.Fatalf("seed %d: the pulled companion's %d bytes are not its data", seed, len(got))
			}
			sizes[len(got)] = true
		}
		if len(sizes) < 2 {
			t.Errorf("the pulled companion reached only %v over 300 seeds: the torn draw did not run", sizes)
		}
	})

	t.Run("b the pull found durable data", func(t *testing.T) {
		// a has a durable page and a 43-byte append inside the next one; the
		// pull tears the append (the guard does not ask: len(dur) != 0), the
		// file keeps whole prefixes of it.
		const dsize, app = 4096, 43
		old, nw := bytes.Repeat([]byte{'A'}, dsize), bytes.Repeat([]byte{'C'}, app)
		seen := map[int]bool{}
		for seed := uint64(0); seed < 300; seed++ {
			fs, now := tornFS(FSExt4, seed, 0)
			*now = 100 * sec
			a := mustOpen(t, fs, "a", create)
			fs.WriteAt(a, old, 0)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			fs.WriteAt(a, nw, dsize)
			b := mustOpen(t, fs, "b", create)
			fs.WriteAt(b, []byte("b"), 0)
			fs.Fsync(b) // pulls a in (rule 3)
			if fs.ownFlight(a, *now) || !fs.inFlight(a, *now) || len(a.dur) != dsize {
				t.Fatalf("seed %d: setup: ownFlight=%v inFlight=%v durable %d bytes, want pulled with a durable page", seed, fs.ownFlight(a, *now), fs.inFlight(a, *now), len(a.dur))
			}
			fs.Crash()
			got := []byte(fs.Dump()["a"])
			switch {
			case len(got) == dsize:
			case len(got) == dsize+app && bytes.Equal(got[dsize:], nw):
			default:
				t.Fatalf("seed %d: the pulled file kept %d bytes, want its durable %d or the whole %d-byte append too", seed, len(got), dsize, app)
			}
			seen[len(got)] = true
		}
		if len(seen) < 2 {
			t.Errorf("the pulled file reached only %v over 300 seeds: the torn draw did not run", seen)
		}
	})

	// pullEarly leaves a fresh never-fsynced a whose timer drew the early
	// delay, pulled by b's fsync at win, and reports whether the setup stands.
	pullEarly := func(t *testing.T, seed uint64) (*FS, *Inode, bool) {
		t.Helper()
		fs, now := tornFS(FSExt4, seed, 0)
		a := mustOpen(t, fs, "a", create)
		fs.Fsync(fs.Root())
		fs.WriteAt(a, meta, 0)
		if a.wbAt-a.dirtyAt != int64(earlyLand(p)) {
			return fs, a, false
		}
		*now = int64(earlyLand(p)) - int64(p.flight)/2
		b := mustOpen(t, fs, "b", create)
		fs.WriteAt(b, []byte("b"), 0)
		fs.Fsync(b) // pulls a in (rule 3) beside its own early writeback
		if !fs.ownFlight(a, *now) || !fs.inFlight(a, *now) || a.pullAt == 0 || len(a.dur) != 0 {
			t.Fatalf("seed %d: setup: ownFlight=%v inFlight=%v pullAt=%d durable %d bytes, want own I/O in flight and pulled with nothing durable", seed, fs.ownFlight(a, *now), fs.inFlight(a, *now), a.pullAt, len(a.dur))
		}
		return fs, a, true
	}

	t.Run("c an early timer of its own in flight beside the pull", func(t *testing.T) {
		// a's own writeback (rule 1, the early draw) is in flight at the
		// crash, so the commit carries its data: the guard must not fire
		// (ownFlight), and a still reaches full.
		n := 0
		seen := map[string]bool{}
		for seed := uint64(0); seed < 300; seed++ {
			fs, _, ok := pullEarly(t, seed)
			if !ok {
				continue
			}
			n++
			fs.Crash()
			switch got := fs.Dump()["a"]; got {
			case "", string(meta):
				seen[got] = true
			default:
				t.Fatalf("seed %d: a torn crash left %d bytes", seed, len(got))
			}
		}
		if n == 0 || !seen[""] || !seen[string(meta)] {
			t.Errorf("%d early-drawn seeds, seen %v: a file whose own writeback is in flight lost its draw to the pull", n, seen)
		}
	})

	t.Run("d a truncate-rewrite of a never-durable file", func(t *testing.T) {
		// The truncate branch is metadata: the guard must not fire for it
		// (trunc), even on a file with no durable data at all. A pulled
		// truncate-rewrite still tears — the truncate leads the prefix, so
		// the file is empty (the truncate was not kept) or the whole page of
		// the rewrite (TestInFlightRule3Truncate holds the shape with durable
		// old data).
		const n = 3000
		nw := bytes.Repeat([]byte{'T'}, n)
		seen := map[string]bool{}
		for seed := uint64(0); seed < 300; seed++ {
			fs, now := tornFS(FSExt4, seed, 0)
			*now = 100 * sec
			a := mustOpen(t, fs, "a", create)
			fs.WriteAt(a, nw, 0)
			fs.Fsync(fs.Root()) // the name is durable; a's data never was
			if e := fs.Truncate(a, 0); e != OK {
				t.Fatal(e)
			}
			fs.WriteAt(a, nw, 0)
			b := mustOpen(t, fs, "b", create)
			fs.WriteAt(b, []byte("b"), 0)
			fs.Fsync(b) // pulls the truncate-rewrite in (rule 3)
			if fs.ownFlight(a, *now) || !fs.inFlight(a, *now) || len(a.dur) != 0 || a.truncSeq == a.truncDur {
				t.Fatalf("seed %d: setup: ownFlight=%v inFlight=%v durable %d bytes truncSeq %d/%d, want a pulled unsynced truncate with nothing durable", seed, fs.ownFlight(a, *now), fs.inFlight(a, *now), len(a.dur), a.truncSeq, a.truncDur)
			}
			fs.Crash()
			switch got := fs.Dump()["a"]; got {
			case "", string(nw):
				seen[got] = true
			default:
				t.Fatalf("seed %d: the pulled truncate-rewrite kept %d bytes, want empty or the whole rewrite", seed, len(got))
			}
		}
		if !seen[""] || !seen[string(nw)] {
			t.Errorf("the pulled truncate-rewrite reached only %v over 300 seeds: the torn draw did not run", seen)
		}
	})

	t.Run("e an fsync of its own waiting beside the pull", func(t *testing.T) {
		// a's own fsync is waiting on the device at the crash (rule 2), so it
		// has mapped its blocks and the sizeAhead draw is unbounded: the
		// guard must not fire (syncAt), and a still reaches zeros.
		z := 0
		for seed := uint64(0); seed < 300; seed++ {
			fs, now := tornFS(FSExt4, seed, time.Millisecond)
			*now = 100 * sec
			a := mustOpen(t, fs, "a", create)
			fs.Fsync(fs.Root())
			fs.WriteAt(a, meta, 0)
			if fs.SyncBegin(a, 1) == 0 || a.syncAt == 0 {
				t.Fatalf("seed %d: setup: a's fsync is not waiting on the device", seed)
			}
			b := mustOpen(t, fs, "b", create)
			fs.WriteAt(b, []byte("b"), 0)
			fs.Fsync(b) // pulls a in (rule 3) beside its own fsync
			if !fs.ownFlight(a, *now) || a.pullAt == 0 || len(a.dur) != 0 {
				t.Fatalf("seed %d: setup: ownFlight=%v pullAt=%d durable %d bytes, want own I/O in flight and pulled with nothing durable", seed, fs.ownFlight(a, *now), a.pullAt, len(a.dur))
			}
			fs.Crash()
			switch got := fs.Dump()["a"]; got {
			case "", string(meta):
			case zeros:
				z++ // row D3: the fsync mapped the blocks, the commit carried the size
			default:
				t.Fatalf("seed %d: a torn crash left %d bytes", seed, len(got))
			}
		}
		if z == 0 {
			t.Errorf("no seed committed a's size over dropped sectors: a file whose own fsync waits lost the unbounded sizeAhead draw to the pull")
		}
	})

	t.Run("f the own flight window opens between the pull and the crash", func(t *testing.T) {
		// The pull finds a's own I/O not in flight and the crash, later,
		// finds it in flight: the guard is judged at the crash
		// (ownFlight(in, now)), not remembered from the pull instant
		// (ownFlight(in, pullAt)), so a keeps its draw — full is reached
		// over the early-drawn seeds, as in c, whose crash-time state this
		// is with an earlier pull.
		n := 0
		seen := map[string]bool{}
		for seed := uint64(0); seed < 300; seed++ {
			fs, now, a, ok := tornPullBeforeFlight(t, seed)
			if !ok {
				continue
			}
			n++
			*now = int64(earlyLand(p)) - int64(p.flight)/2 // inside the window: wbAt - now = flight/2, still before the landing
			if !fs.ownFlight(a, *now) || !fs.inFlight(a, *now) {
				t.Fatalf("seed %d: setup: after the clock moved, ownFlight=%v inFlight=%v, want a's own flight open at the crash", seed, fs.ownFlight(a, *now), fs.inFlight(a, *now))
			}
			fs.Crash()
			switch got := fs.Dump()["a"]; got {
			case "", string(meta):
				seen[got] = true
			default:
				t.Fatalf("seed %d: a torn crash left %d bytes", seed, len(got))
			}
		}
		if n == 0 || !seen[""] || !seen[string(meta)] {
			t.Errorf("%d early-drawn seeds, seen %v: the own flight window opened before the crash, so a kept its draw (a guard judged at the pull instant drops it)", n, seen)
		}
	})

	t.Run("g still outside its own flight after the pull", func(t *testing.T) {
		// The control side of f: the clock moves the same way past the pull
		// but the crash stays before wbAt - flight, so a's own I/O is still
		// not in flight at the crash and the guard fires as arm a holds —
		// moving the clock alone, without the window opening, keeps nothing.
		n := 0
		for seed := uint64(0); seed < 300; seed++ {
			fs, now, a, ok := tornPullBeforeFlight(t, seed)
			if !ok {
				continue
			}
			n++
			*now = (*now + int64(earlyLand(p)) - int64(p.flight)) / 2 // past the pull, still before wbAt - flight
			if fs.ownFlight(a, *now) || !fs.inFlight(a, *now) {
				t.Fatalf("seed %d: setup: ownFlight=%v inFlight=%v, want the own-flight window still shut at the crash", seed, fs.ownFlight(a, *now), fs.inFlight(a, *now))
			}
			fs.Crash()
			if got := fs.Dump()["a"]; got != "" {
				t.Fatalf("seed %d: a torn crash kept %d of a new pulled file's %d bytes with no I/O of its own in flight at the crash", seed, len(got), len(meta))
			}
		}
		if n == 0 {
			t.Error("no seed drew the early writeback delay: the torn draw never ran")
		}
	})
}

// tornPullBeforeFlight leaves a fresh never-fsynced a whose timer drew the
// early delay, pulled by b's fsync while a's own flight window is still shut
// (wbAt - pullAt > flight), and reports whether the setup stands: the crash
// may then land anywhere between the pull and the writeback, across the
// window's opening (review r1, blocking 1; TestTearOrderedPulledUnmapped f
// and g, and the crash-instant sweep TestTearOrderedCrashInstant).
func tornPullBeforeFlight(t *testing.T, seed uint64) (*FS, *int64, *Inode, bool) {
	t.Helper()
	p := fsProfiles[FSExt4]
	meta := bytes.Repeat([]byte{'A'}, 43)
	fs, now := tornFS(FSExt4, seed, 0)
	a := mustOpen(t, fs, "a", create)
	fs.Fsync(fs.Root())
	fs.WriteAt(a, meta, 0)
	if a.wbAt-a.dirtyAt != int64(earlyLand(p)) {
		return fs, now, a, false
	}
	// After the commit a's create armed (p.commit after 0) and before wbAt -
	// flight: the own-flight window is shut and nothing is due until a's
	// writeback (TestTearOrderedCrashInstant sweeps that span).
	*now = (int64(p.commit) + int64(earlyLand(p)) - int64(p.flight)) / 2
	pullT := *now
	b := mustOpen(t, fs, "b", create)
	fs.WriteAt(b, []byte("b"), 0)
	fs.Fsync(b) // pulls a in (rule 3) before its own flight window opens
	if fs.ownFlight(a, *now) || !fs.inFlight(a, *now) || a.pullAt != pullT || len(a.dur) != 0 {
		t.Fatalf("seed %d: setup: ownFlight=%v inFlight=%v pullAt=%d durable %d bytes, want pulled with the own-flight window shut and nothing durable", seed, fs.ownFlight(a, *now), fs.inFlight(a, *now), a.pullAt, len(a.dur))
	}
	return fs, now, a, true
}

// TestTearOrderedCrashInstant is the property over the crash instant the
// pulledUnmapped guard's time class needs (review r2, blocking 1): a file
// pulled before its own flight window opens (tornPullBeforeFlight) may crash
// anywhere between the pull and its own writeback, so the crash instant
// sweeps [pullAt, wbAt), every 50 ms plus the window's opening wbAt-flight
// to 1 ns on both sides. At every instant the guard must be judged at the
// crash itself, ownFlight(in, now): before the opening (ownFlight false, so
// the pull is the file's only flight) no seed may keep a sector, and from
// the opening into the writeback (ownFlight true, rule 1) some seed must
// keep its draw — the whole 43-byte sector; only "" and the full file are
// reachable, as arm c holds at one instant, because ownMapped stays false
// (the early draw), so no size is ever committed over the data. A guard
// judged at any other instant — the pull's (W1), half the crash time (W3),
// halfway pull-to-crash (W4) — fires inside the window and keeps nothing
// where the property demands data. Each seed's state is built once and
// cloned per instant (FS.Clone, its own clock, the crash draws off the
// stand's stream), and nothing is due before the writeback (asserted), so
// the crash's own clock is the only difference between two instants. The
// sweep is 93 instants over up to 24 early-drawn stands (about 2.2k cloned
// crashes, well under 0.1 s).
func TestTearOrderedCrashInstant(t *testing.T) {
	p := fsProfiles[FSExt4]
	meta := bytes.Repeat([]byte{'A'}, 43)
	type stand struct {
		fs *FS
		a  *Inode
	}
	var stands []stand
	for seed := uint64(0); seed < 96 && len(stands) < 24; seed++ {
		fs, _, a, ok := tornPullBeforeFlight(t, seed)
		if !ok {
			continue
		}
		if fs.due != a.wbAt {
			t.Fatalf("seed %d: something is due at %d before a's writeback %d: the sweep would cross a landing", seed, fs.due, a.wbAt)
		}
		stands = append(stands, stand{fs, a})
	}
	if len(stands) < 8 {
		t.Fatalf("%d early-drawn seeds: too few to hold the some-seed side of the property", len(stands))
	}
	pullT, wbAt := stands[0].a.pullAt, stands[0].a.wbAt
	openAt := wbAt - int64(p.flight)
	for _, s := range stands { // one geometry on every stand
		if s.a.pullAt != pullT || s.a.wbAt != wbAt || s.a.syncAt != 0 || !s.a.wbEarly {
			t.Fatalf("stand geometry: pullAt %d wbAt %d syncAt %d wbEarly %v, want %d %d 0 true", s.a.pullAt, s.a.wbAt, s.a.syncAt, s.a.wbEarly, pullT, wbAt)
		}
	}
	// the instants: every 50 ms over [pullAt, wbAt), plus the window's
	// opening to 1 ns on both sides
	ts := []int64{openAt - 1, openAt, openAt + 1}
	for t0 := pullT; t0 < wbAt; t0 += int64(50 * time.Millisecond) {
		ts = append(ts, t0)
	}
	ownInst := 0
	for _, at := range ts {
		own := at >= openAt
		kept := 0
		for i, s := range stands {
			if fs := s.fs; fs.ownFlight(s.a, at) != own { // the property's side is the window arithmetic
				t.Fatalf("stand %d at %d ns: ownFlight disagrees with the window arithmetic (wbAt %d, flight %d)", i, at, s.a.wbAt, p.flight)
			}
			c, _ := s.fs.Clone(s.fs.Rng())
			c.Clock = func() int64 { return at }
			c.Crash()
			got := c.Dump()["a"]
			if got != "" && got != string(meta) {
				t.Fatalf("instant %d ns (stand %d): a torn crash left %d bytes, want the whole file or nothing", at, i, len(got))
			}
			if got == "" {
				continue
			}
			if !own {
				t.Fatalf("instant %d ns (stand %d): the own-flight window opens at %d but a torn crash kept %d bytes", at, i, openAt, len(got))
			}
			kept++
		}
		if own {
			ownInst++
			if kept == 0 {
				t.Errorf("instant %d ns: a's own flight is open (window opened at %d, writeback at %d) but no seed kept its draw: the guard was judged at an instant other than the crash", at, openAt, wbAt)
			}
		}
	}
	if ownInst == 0 {
		t.Fatalf("the sweep never crossed the window opening at %d", openAt)
	}
}

// tearSize rounds up to the page under ext4 and xfs and to the sector under
// posix (tearGrain), and caps at the file size. The 52757-byte case is the L1
// probe's: sector end 52736 rounds to 53248, above the size.
func TestTearSize(t *testing.T) {
	for _, fsp := range []FSProfile{FSExt4, FSXFS, FSPosix} {
		fs, _ := tornFS(fsp, 1, 0)
		for _, c := range []struct{ end, size, page, sector int64 }{
			{52736, 52757, 52757, 52736},
			{4096, 10000, 4096, 4096},
			{4097, 10000, 8192, 4608},
			{512, 10000, 4096, 512},
			{0, 100, 0, 0},
			{5, 3, 3, 3},
			{8192, 8192, 8192, 8192},
		} {
			want := c.page
			if fsp == FSPosix {
				want = c.sector
			}
			if got := fs.tearSize(c.end, c.size); got != want {
				t.Errorf("fs %d: tearSize(%d, %d) = %d, want %d", fsp, c.end, c.size, got, want)
			}
		}
	}
}

// tearLimit: no cut leaves the file size; a cut caps at its own offset on
// ext4 and posix, and on xfs (fsProfile.ioendCut) at its page's start, never
// below the durable size.
func TestTearLimit(t *testing.T) {
	for _, c := range []struct{ cut, csize, dsize, ext4, xfs int64 }{
		{8192, 8192, 0, 8192, 8192},        // no cut
		{10000, 10000, 0, 10000, 10000},    // no cut, size inside a page
		{9000, 8192, 0, 8192, 8192},        // a gap past the size is no cut
		{1536, 4096, 0, 1536, 0},           // inside page 0, new file
		{3072, 4096, 2048, 3072, 2048},     // page 0, durable end below the cut
		{1536, 4096, 1000, 1536, 1000},     // durable end inside a sector
		{6144, 8192, 2048, 6144, 4096},     // page 1, floor above the durable end
		{4096, 8192, 0, 4096, 4096},        // on a page boundary
		{12800, 16384, 4500, 12800, 12288}, // page 3, durable end in page 1
	} {
		for _, fsp := range []FSProfile{FSPosix, FSExt4, FSXFS} {
			fs, _ := tornFS(fsp, 1, 0)
			want := c.ext4
			if fsp == FSXFS {
				want = c.xfs
			}
			if got := fs.tearLimit(c.cut, c.csize, c.dsize); got != want {
				t.Errorf("fs %d: tearLimit(%d, %d, %d) = %d, want %d", fsp, c.cut, c.csize, c.dsize, got, want)
			}
		}
	}
}

// A torn append under ext4 and xfs keeps whole pages and ends its size at a
// page end or at the file's size (Fix 2 of the plan). The file is 52664 bytes
// durable (the L1 probe's prefix; page 12 ends at 53248); a 93-byte append
// gives only the old size or the full one, never the sector end 52736; a
// 5000-byte one only {52664, 53248, 57344, 57664}, each reached. Below the
// size the bytes are the written data up to the kept end and zeros after it;
// zeros come only from ext4's sizeAhead (xfs: none), and the kept end is
// itself the old size, a page end or the full size.
func TestTearOrderedBlockSize(t *testing.T) {
	const dsize = 52664
	for _, c := range []struct {
		fsp   FSProfile
		n     int
		sizes []int
	}{
		{FSExt4, 93, []int{dsize, dsize + 93}},
		{FSXFS, 93, []int{dsize, dsize + 93}},
		{FSExt4, 5000, []int{dsize, 53248, 57344, dsize + 5000}},
		{FSXFS, 5000, []int{dsize, 53248, 57344, dsize + 5000}},
	} {
		ok := map[int]bool{}
		for _, n := range c.sizes {
			ok[n] = true
		}
		seen, zeros := map[int]bool{}, 0
		want := append(bytes.Repeat([]byte{'o'}, dsize), bytes.Repeat([]byte{'n'}, c.n)...)
		for seed := uint64(0); seed < 200; seed++ {
			fs, now := tornFS(c.fsp, seed, time.Millisecond)
			f := mustOpen(t, fs, "f", create)
			fs.WriteAt(f, want[:dsize], 0)
			fs.Fsync(f)
			fs.Fsync(fs.Root())
			fs.WriteAt(f, want[dsize:], dsize)
			*now = f.wbAt - 1 // in flight (rule 1: its writeback is due; rule 2 alone tears whole, TestPageEnd*)
			fs.Crash()
			got := []byte(fs.Dump()["f"])
			if !ok[len(got)] {
				t.Fatalf("fs %d +%d seed %d: size %d not in %v", c.fsp, c.n, seed, len(got), c.sizes)
			}
			seen[len(got)] = true
			z := 0 // the kept end: the data runs to z, zeros from z to the size
			for z < len(got) && got[z] == want[z] {
				z++
			}
			if !ok[z] {
				t.Fatalf("fs %d +%d seed %d: kept end %d not in %v", c.fsp, c.n, seed, z, c.sizes)
			}
			if bytes.Count(got[z:], []byte{0}) != len(got)-z {
				t.Fatalf("fs %d +%d seed %d: bytes %d-%d are neither the data nor zeros", c.fsp, c.n, seed, z, len(got))
			}
			if z < len(got) {
				zeros++
			}
		}
		for _, n := range c.sizes {
			if !seen[n] {
				t.Errorf("fs %d +%d: size %d never reached over 200 seeds (seen %v)", c.fsp, c.n, n, seen)
			}
		}
		if c.fsp == FSXFS && zeros != 0 {
			t.Errorf("xfs +%d: %d seeds left a zero tail (xfs has no sizeAhead)", c.n, zeros)
		}
		if c.fsp == FSExt4 && zeros == 0 {
			t.Errorf("ext4 +%d: no seed reached the sizeAhead zero tail", c.n)
		}
	}
}

// A sparse append writes a page whole, holes included: the kept prefix takes
// every appended sector of its last page, and the size rounds to that page's
// end. The file is 49252 bytes durable (page 12 is 49152-53247); three writes
// of 100 bytes at 49252 (sector 96), 51000 (sector 99; 97-98 a hole) and 54000
// (page 13). Sizes: the old one, 53248 or the full 54100, never a sector end
// (49664 or 51200), and every byte below the size is the file's data, the
// hole's zeros included (xfs: no sizeAhead, so always; ext4: up to its kept
// end, then zeros).
func TestTearOrderedSparseAppend(t *testing.T) {
	const dsize = 49252
	ok := map[int]bool{dsize: true, 53248: true, 54100: true}
	for _, fsp := range []FSProfile{FSExt4, FSXFS} {
		seen := map[int]bool{}
		for seed := uint64(0); seed < 200; seed++ {
			fs, now := tornFS(fsp, seed, time.Millisecond)
			f := mustOpen(t, fs, "f", create)
			fs.WriteAt(f, bytes.Repeat([]byte{'o'}, dsize), 0)
			fs.Fsync(f)
			fs.Fsync(fs.Root())
			fs.WriteAt(f, bytes.Repeat([]byte{'n'}, 100), dsize)
			fs.WriteAt(f, bytes.Repeat([]byte{'m'}, 100), 51000)
			fs.WriteAt(f, bytes.Repeat([]byte{'p'}, 100), 54000)
			want := string(f.data)
			*now = f.wbAt - 1 // in flight (rule 1: its writeback is due; rule 2 alone tears whole, TestPageEnd*)
			fs.Crash()
			got := fs.Dump()["f"]
			if !ok[len(got)] {
				t.Fatalf("fs %d seed %d: size %d not in {49252, 53248, 54100}", fsp, seed, len(got))
			}
			if fsp == FSXFS && got != want[:len(got)] {
				t.Fatalf("xfs seed %d: the %d bytes are not the file's data (a write of the kept page lost)", seed, len(got))
			}
			seen[len(got)] = true
		}
		if !seen[53248] {
			t.Errorf("fs %d: the page-end size of the kept page never reached (seen %v)", fsp, seen)
		}
	}
}

// tornSig names a torn crash's durable state for TestTearOrderedAheadDraws:
// the size and the kept end (the bytes that are the file's data; the rest
// reads as zeros).
func tornSig(got, data []byte) string {
	z := 0
	for z < len(got) && got[z] == data[z] {
		z++
	}
	return fmt.Sprintf("%d/%d", len(got), z)
}

// TestTearOrderedAheadBound: tearOrdered's ahead bound. Under ext4 the
// sizeAhead coin may carry a torn crash's committed size past the dropped
// append only up to ahead: without a bound for a file whose own writeback is
// in flight (ownFlight: the flusher mapped its blocks, row D3 and L1's
// in-block commit), and for a file in flight only by rule 3 (another file's
// fsync pulled it in; its blocks were never mapped) only to the end of its
// last already-allocated block, the durable size rounded up to the page
// (fs/ext4/inode.c ext4_da_should_update_i_disksize: a delayed-allocation
// block never raises i_disksize, and an unrelated fsync commits none of
// them). Cases: (a) a new never-fsynced file (litmus B5's bucket.Meta at
// n7.52: durable size 0, no allocated block, so never a committed size over
// zeros, and — pulled only, no allocated block for the commit to write —
// no kept sector either, pulledUnmapped); (b) the L1 committed shape, an
// append that ends inside the last
// allocated block (kept whole); (c) a file torn by its own writeback (rule
// 1, the unbounded draw of row D3); (d) a truncate-rewrite pulled by rule 3
// (the durable size is 0: never a size over the dropped rewrite); (e) an
// append that crosses past the last allocated block: the coin may cover the
// in-block tail but never the new block; (f) a third file whose own fsync
// is live at the crash does not unbound a (the bound is judged on the file
// alone, not on any file in its own flight); (g) the mirror: a file torn by
// its own I/O beside a pulled file keeps the unbounded draw.
func TestTearOrderedAheadBound(t *testing.T) {
	// pullTorn leaves file a written (old, then the append at dsize) and in
	// flight only by rule 3: another file's fsync pulled it in, its own
	// writeback (armed by the append) is at least fsProfiles[FSExt4].early
	// away, and the crash follows at once.
	pullTorn := func(t *testing.T, seed uint64, old, app []byte) (*FS, *Inode) {
		t.Helper()
		fs, now := tornFS(FSExt4, seed, 0)
		a := mustOpen(t, fs, "a", create)
		if len(old) > 0 {
			fs.WriteAt(a, old, 0)
			fs.Fsync(a)
		}
		fs.Fsync(fs.Root()) // the name is durable; no journal op of a's is left to commit its size
		fs.WriteAt(a, app, int64(len(old)))
		b := mustOpen(t, fs, "b", create)
		fs.WriteAt(b, []byte("b"), 0)
		fs.Fsync(b) // its commit pulls the size-loose a in (rule 3)
		if fs.ownFlight(a, *now) {
			t.Fatalf("seed %d: setup: a is its own in flight", seed)
		}
		if !fs.inFlight(a, *now) {
			t.Fatalf("seed %d: setup: a not pulled into flight", seed)
		}
		return fs, a
	}

	t.Run("a new file pulled by another fsync", func(t *testing.T) {
		// pulledUnmapped: no allocated block, so the commit another file's
		// fsync forced carries none of the file's data either — it keeps
		// nothing, never full and never zeros. The draw still runs over the
		// seeds (TestTearOrderedPulledUnmapped a holds that with a companion:
		// a pulled file with durable data tears in the same crash).
		for seed := uint64(0); seed < 200; seed++ {
			fs, _ := pullTorn(t, seed, nil, bytes.Repeat([]byte{'A'}, 43))
			fs.Crash()
			if got := fs.Dump()["a"]; got != "" {
				t.Fatalf("seed %d: a torn crash left a new %d-byte never-fsynced file %d bytes (a kept sector or a committed size over a never-allocated block)", seed, 43, len(got))
			}
		}
	})

	t.Run("f a sibling fsync live at the crash", func(t *testing.T) {
		// The bound is judged on the file alone, not on the crash's other
		// files: a rule-3 file keeps nothing beside a third file whose own
		// fsync is still waiting on the device at the crash (rule 2), the
		// shape of a real nutsdb run, where 0.dat is fsynced every 36 ms
		// with fsync latency. A bound — or the pulledUnmapped guard — read
		// off any other file (the class of review r1's survivor X4) brings
		// the kept sectors back here. c, torn by its own fsync in the same
		// crash, is the witness that the crash tears.
		ct := 0
		for seed := uint64(0); seed < 200; seed++ {
			fs, now := tornFS(FSExt4, seed, time.Millisecond)
			*now = 100 * sec
			a := mustOpen(t, fs, "a", create) // pulled (rule 3)
			b := mustOpen(t, fs, "b", create)
			c := mustOpen(t, fs, "c", create) // its own fsync waits at the crash (rule 2)
			fs.Fsync(fs.Root())
			fs.WriteAt(a, bytes.Repeat([]byte{'A'}, 43), 0)
			fs.WriteAt(c, bytes.Repeat([]byte{'c'}, 512), 0)
			if fs.SyncBegin(c, 1) == 0 || !fs.ownFlight(c, *now) {
				t.Fatalf("seed %d: setup: c's fsync is not waiting on the device", seed)
			}
			fs.WriteAt(b, []byte("b"), 0)
			fs.Fsync(b) // its commit pulls a in (rule 3); c is own in flight
			if fs.ownFlight(a, *now) || !fs.inFlight(a, *now) {
				t.Fatalf("seed %d: setup: ownFlight=%v inFlight=%v, want false true", seed, fs.ownFlight(a, *now), fs.inFlight(a, *now))
			}
			fs.Crash()
			if got := fs.Dump()["a"]; got != "" {
				t.Fatalf("seed %d: beside a sibling fsync live at the crash, a torn crash left a new %d-byte never-fsynced file %d bytes (the pull or its bound judged on another file)", seed, 43, len(got))
			}
			if got := fs.Dump()["c"]; got != "" {
				ct++ // c's own fsync is in flight: the crash tears its files
				if got != string(bytes.Repeat([]byte{'c'}, 512)) && got != string(make([]byte, 512)) {
					t.Fatalf("seed %d: c kept %d bytes that are neither its data nor zeros", seed, len(got))
				}
			}
		}
		if ct == 0 {
			t.Error("no seed tore c: the crash never tore a file of its own")
		}
	})

	t.Run("g an own-I/O file beside a pulled one, each judged on its own", func(t *testing.T) {
		// The mirror of f: a file torn by its own I/O (an fsync waiting on
		// the device) beside a rule-3 pulled file. Each file's bound is its
		// own: the own-I/O file keeps the unbounded sizeAhead draw (a size
		// over dropped sectors is still reached), the pulled one keeps
		// nothing (pulledUnmapped). A bound read off every file together
		// (all instead of the file itself) would bound f and drop its zero
		// tails, or keep a's sectors.
		const nf = 10000
		data := bytes.Repeat([]byte{'x'}, nf)
		zt := 0
		for seed := uint64(0); seed < 200; seed++ {
			fs, now := tornFS(FSExt4, seed, time.Millisecond)
			*now = 100 * sec
			a := mustOpen(t, fs, "a", create) // pulled (rule 3)
			f := mustOpen(t, fs, "f", create) // torn by its own I/O (rule 2)
			b := mustOpen(t, fs, "b", create)
			fs.Fsync(fs.Root())
			fs.WriteAt(a, bytes.Repeat([]byte{'A'}, 43), 0)
			fs.WriteAt(f, data, 0)
			if fs.SyncBegin(f, 1) == 0 || !fs.ownFlight(f, *now) {
				t.Fatalf("seed %d: setup: f's fsync is not waiting on the device", seed)
			}
			fs.WriteAt(b, []byte("b"), 0)
			fs.Fsync(b) // its commit pulls a in (rule 3); f is own in flight too
			if fs.ownFlight(a, *now) || !fs.inFlight(a, *now) {
				t.Fatalf("seed %d: setup: ownFlight=%v inFlight=%v, want false true", seed, fs.ownFlight(a, *now), fs.inFlight(a, *now))
			}
			fs.Crash()
			if got := fs.Dump()["a"]; got != "" {
				t.Fatalf("seed %d: a pulled file beside an own-I/O file was left %d bytes (the pull or its bound judged on another file)", seed, len(got))
			}
			got := []byte(fs.Dump()["f"])
			switch len(got) {
			case 0, 4096, 8192, nf:
			default:
				t.Fatalf("seed %d: f size %d not a page end or the size", seed, len(got))
			}
			z := 0
			for z < len(got) && got[z] == data[z] {
				z++
			}
			if !bytes.Equal(got[z:], bytes.Repeat([]byte{0}, len(got)-z)) {
				t.Fatalf("seed %d: f bytes %d-%d are neither the data nor zeros", seed, z, len(got))
			}
			if z < len(got) {
				zt++ // the own-I/O draw committed a size over dropped sectors
			}
		}
		if zt == 0 {
			t.Error("no seed committed f's size over dropped sectors (an own-I/O file's sizeAhead draw is unbounded)")
		}
	})

	t.Run("b an append inside the last allocated block", func(t *testing.T) {
		const dsize, tail = 52664, 93 // litmus L1: the append ends inside block 12
		old := bytes.Repeat([]byte{'o'}, dsize)
		data := append(append([]byte(nil), old...), bytes.Repeat([]byte{'n'}, tail)...)
		zt := false
		for seed := uint64(0); seed < 200; seed++ {
			fs, _ := pullTorn(t, seed, old, data[dsize:])
			fs.Crash()
			got := []byte(fs.Dump()["a"])
			if len(got) != dsize && len(got) != dsize+tail {
				t.Fatalf("seed %d: size %d, want %d or %d", seed, len(got), dsize, dsize+tail)
			}
			z := 0
			for z < len(got) && got[z] == data[z] {
				z++
			}
			if !bytes.Equal(got[z:], bytes.Repeat([]byte{0}, len(got)-z)) {
				t.Fatalf("seed %d: bytes %d-%d are neither the data nor zeros", seed, z, len(got))
			}
			if len(got) == dsize+tail && z < len(got) {
				zt = true // the committed size covers the unflushed in-block tail: the kernel-seen zerotail
			}
		}
		if !zt {
			t.Error("no seed committed the size over the unflushed in-block tail (the l1_commit committed zerotail, 5 of 5 on three kernels)")
		}
	})

	t.Run("c a file torn by its own writeback", func(t *testing.T) {
		zeros := false
		for seed := uint64(0); seed < 200; seed++ {
			fs, now := tornFS(FSExt4, seed, 0)
			a := mustOpen(t, fs, "a", create)
			fs.Fsync(fs.Root()) // the name is durable; the journal holds no op of a's
			fs.WriteAt(a, bytes.Repeat([]byte{'x'}, 43), 0)
			// 3.5 s before a 30 s writeback draw: rule 1, the file's own I/O.
			*now = int64(26500 * time.Millisecond)
			fs.Crash()
			got := fs.Dump()["a"]
			switch got {
			case "", string(bytes.Repeat([]byte{'x'}, 43)):
			case string(make([]byte, 43)):
				zeros = true // row D3: the commit carried the size over the unwritten extent
			default:
				t.Fatalf("seed %d: a torn crash left %d bytes", seed, len(got))
			}
		}
		if !zeros {
			t.Error("no seed tore the file by its own writeback into zeros (row D3's unbounded sizeAhead)")
		}
	})

	t.Run("d a truncate-rewrite pulled by another fsync", func(t *testing.T) {
		old, nw := bytes.Repeat([]byte{'d'}, 4096), bytes.Repeat([]byte{'n'}, 3000)
		full := false
		for seed := uint64(0); seed < 200; seed++ {
			fs, now := tornFS(FSExt4, seed, 0)
			a := mustOpen(t, fs, "a", create)
			fs.WriteAt(a, old, 0)
			fs.Fsync(a)
			fs.Fsync(fs.Root()) // the name is durable; the rewrite journals nothing
			fs.Truncate(a, 0)   // not synced: the durable size the bound counts from is 0
			fs.WriteAt(a, nw, 0)
			b := mustOpen(t, fs, "b", create)
			fs.WriteAt(b, []byte("b"), 0)
			fs.Fsync(b) // pulls the truncate-rewrite in (rule 3); its own writeback is a draw away
			if fs.ownFlight(a, *now) || !fs.inFlight(a, *now) {
				t.Fatalf("seed %d: setup: ownFlight=%v inFlight=%v", seed, fs.ownFlight(a, *now), fs.inFlight(a, *now))
			}
			fs.Crash()
			switch got := fs.Dump()["a"]; got {
			case string(old), "", string(nw):
				full = full || got == string(nw)
			default:
				t.Fatalf("seed %d: a torn crash left a %d-byte rewrite neither dropped nor whole (a committed size over never-allocated blocks)", seed, len(got))
			}
		}
		if !full {
			t.Error("no seed kept a prefix of the rewrite (the torn draw did not run)")
		}
	})

	t.Run("e an append past the last allocated block", func(t *testing.T) {
		const dsize, pg = 3584, 4096 // the last allocated block ends at pg; the append crosses into a new one
		old := bytes.Repeat([]byte{'d'}, dsize)
		data := append(append([]byte(nil), old...), bytes.Repeat([]byte{'n'}, 1024)...)
		zt := false
		for seed := uint64(0); seed < 200; seed++ {
			fs, _ := pullTorn(t, seed, old, data[dsize:])
			fs.Crash()
			got := []byte(fs.Dump()["a"])
			z := 0
			for z < len(got) && got[z] == data[z] {
				z++
			}
			if !bytes.Equal(got[z:], bytes.Repeat([]byte{0}, len(got)-z)) {
				t.Fatalf("seed %d: bytes %d-%d are neither the data nor zeros", seed, z, len(got))
			}
			switch {
			case len(got) == dsize && z == dsize: // the append dropped whole
			case len(got) == pg && z == pg: // the kept prefix fills the allocated block
			case len(got) == pg && z == dsize:
				zt = true // the commit covered the unflushed in-block tail only
			case len(got) == dsize+1024 && z == dsize+1024: // full: every covered block was kept
			default:
				t.Fatalf("seed %d: size %d kept end %d: a committed size over a never-allocated block", seed, len(got), z)
			}
		}
		if !zt {
			t.Error("no seed committed the size over the unflushed in-block tail (the in-block bound, not a removal)")
		}
	})
}

// TestTearOrderedAheadDraws pins the draw stream of the sizeAhead coin for a
// file torn by its own writeback (rule 1), where the ahead bound is not
// binding (ahead == limit) and the coin's range stays every appended sector
// past the prefix, as before the bound: the last appended sector can end
// past the file's size (an append need not be sector aligned; tearSize caps
// the size at limit), so narrowing the range would move every later draw of
// the crash. The counts below are the pre-bound code's over these 500 seeds
// (verified by running this test against the unbound tearOrdered), so the
// branch the bound does not touch is byte-identical (H1).
func TestTearOrderedAheadDraws(t *testing.T) {
	const n = 10000
	data := bytes.Repeat([]byte{'n'}, n)
	counts := map[string]int{}
	for seed := uint64(0); seed < 500; seed++ {
		fs, now := tornFS(FSExt4, seed, 0)
		f := mustOpen(t, fs, "f", create)
		fs.Fsync(fs.Root()) // the name is durable; the journal holds no op of f's
		fs.WriteAt(f, data, 0)
		// 3.5 s before a 30 s writeback draw: in flight by rule 1 (a 5 s
		// draw has landed by then, a 35 s one is idle), so ahead == limit.
		*now = int64(26500 * time.Millisecond)
		fs.Crash()
		counts[tornSig([]byte(fs.Dump()["f"]), data)]++
	}
	// The pre-bound stream: 176 empty (a 35 s writeback draw leaves the file
	// idle, or the prefix draw kept nothing and the coin fell tails), 194
	// full, and the six torn shapes the prefix draw and the coin build.
	want := map[string]int{"0/0": 176, "4096/4096": 25, "8192/0": 3, "8192/4096": 24, "8192/8192": 31, "10000/4096": 12, "10000/8192": 35, "10000/10000": 194}
	if !maps.Equal(counts, want) {
		t.Errorf("draw stream moved: got %v\nwant %v", counts, want)
	}
}
