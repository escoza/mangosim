package disk

import (
	"bytes"
	"testing"
	"time"
)

// The in-flight rules: which files a torn crash may tear (only one with a write in flight), and the marks each rule clears.

// Rule 1: a periodic writeback due within flight (inclusive) is in flight;
// one due later, or none, is not, on both modelled profiles. The posix
// profile is always in flight.
func TestInFlightRule1(t *testing.T) {
	for _, fsp := range []FSProfile{FSExt4, FSXFS} {
		fs, _ := tornFS(fsp, 1, 0)
		fl := int64(fsProfiles[fsp].flight)
		wb := 10*sec + fl
		in := &Inode{wbAt: wb}
		for _, c := range []struct {
			now  int64
			want bool
		}{{wb - fl, true}, {wb - fl - 1, false}, {wb - fl/2, true}, {wb, true}, {wb + 2*sec, true}, {0, false}} {
			if got := fs.inFlight(in, c.now); got != c.want {
				t.Errorf("fs %d: wbAt=%d now=%d: inFlight=%v, want %v", fsp, wb, c.now, got, c.want)
			}
		}
		if fs.inFlight(&Inode{}, wb-fl) {
			t.Errorf("fs %d: no timer, no fsync, no pull: in flight", fsp)
		}
	}
	px, _ := tornFS(FSPosix, 1, 0)
	if !px.inFlight(&Inode{}, 0) {
		t.Error("posix profile: an idle file must always be in flight")
	}
}

// ownFlight (writeback.go) is inFlight's rules 1 and 2 alone, the file's own
// I/O: its periodic writeback due within flight (inclusive at the boundary)
// or an fsync of it waiting on the device. Rule 3 (another file's fsync
// pulled it in) is in flight without being the file's own I/O, on both
// modelled profiles; tearOrdered's ahead bound turns on the difference.
func TestOwnFlightRules(t *testing.T) {
	for _, fsp := range []FSProfile{FSExt4, FSXFS} {
		fs, _ := tornFS(fsp, 1, 0)
		fl := int64(fsProfiles[fsp].flight)
		wb := 10*sec + fl
		for _, c := range []struct {
			name     string
			in       *Inode
			now      int64
			own, inF bool
		}{
			{"rule 1 at the boundary", &Inode{wbAt: wb}, wb - fl, true, true},
			{"rule 1 past the boundary", &Inode{wbAt: wb}, wb - fl - 1, false, false},
			{"rule 1 inside the window", &Inode{wbAt: wb}, wb - fl/2, true, true},
			{"rule 1 no timer", &Inode{}, wb - fl, false, false},
			{"rule 2 device wait", &Inode{syncAt: 5 * sec}, 0, true, true},
			{"rule 3 pull alone", &Inode{pullAt: 5 * sec, data: []byte{1}}, 6 * sec, false, true},
			{"rule 3 pull lapsed", &Inode{pullAt: 5 * sec, data: []byte{1}}, 5*sec + fl, false, false},
			{"rule 3 pull size durable", &Inode{pullAt: 5 * sec}, 6 * sec, false, false},
		} {
			if got := fs.ownFlight(c.in, c.now); got != c.own {
				t.Errorf("fs %d %s: ownFlight=%v, want %v", fsp, c.name, got, c.own)
			}
			if got := fs.inFlight(c.in, c.now); got != c.inF {
				t.Errorf("fs %d %s: inFlight=%v, want %v", fsp, c.name, got, c.inF)
			}
		}
	}
	px, _ := tornFS(FSPosix, 1, 0)
	if !px.ownFlight(&Inode{}, 0) {
		t.Error("posix profile: flight 0, so every file counts as its own in flight")
	}
}

// flight's bounds (writeback.go, fsProfile.flight). The upper one: a profile
// whose writeback can land at e after the write keeps flight below e less a
// round margin for the fixtures' first crash mark (24 ms after the write),
// else a fresh write is in flight from the instant it is dirtied and the sim
// tears L1 appended files that every kernel left old. e is the profile's
// earliest landing (early, else data, else late) and at most the 5 s flusher
// period (vm.dirty_writeback_centisecs 500 in the fixtures' env), which wakes
// on xfs too. A profile without writeback timers (posix) has flight 0. The
// lower bound (3 s misses the 6.1 ext4 append_nofsync hole) is held by
// probes/linux TestKernelCrossCheck on ext4; no xfs fixture separates the
// values, and both profiles share the flusher the bound comes from, so every
// modelled profile has ext4's flight.
func TestFlightBounds(t *testing.T) {
	const flusherPeriod, margin = 5 * time.Second, 100 * time.Millisecond
	for i, p := range fsProfiles {
		if p.data != 0 && p.flight != fsProfiles[FSExt4].flight {
			t.Errorf("%s: flight %v, ext4 has %v", p.name, p.flight, fsProfiles[FSExt4].flight)
		}
		e := time.Duration(0)
		for _, d := range []time.Duration{p.early, p.data, p.late} {
			if d != 0 && (e == 0 || d < e) {
				e = d
			}
		}
		if e == 0 {
			if p.flight != 0 {
				t.Errorf("%s (%d): no writeback timer but flight %v", p.name, i, p.flight)
			}
			continue
		}
		e = min(e, flusherPeriod)
		if p.flight <= 0 || p.flight >= e-margin {
			t.Errorf("%s: flight %v outside (0, %v)", p.name, p.flight, e-margin)
		}
	}
}

// Rule 2: an fsync waiting on the device (SyncBegin with a delay) puts its file
// in flight until Sync; no delay, and a directory, do not.
func TestInFlightRule2(t *testing.T) {
	for _, fsp := range []FSProfile{FSExt4, FSXFS} {
		fs, now := tornFS(fsp, 1, time.Millisecond)
		*now = 100 * sec
		f := mustOpen(t, fs, "f", create)
		fs.WriteAt(f, []byte("x"), 0)
		if fs.inFlight(f, *now) {
			t.Fatalf("fs %d: fresh write is in flight before any fsync", fsp)
		}
		if d := fs.SyncBegin(f, 1); d == 0 {
			t.Fatalf("fs %d: SyncBegin gave no delay", fsp)
		}
		if !fs.inFlight(f, *now) {
			t.Errorf("fs %d: file waiting in fsync is not in flight", fsp)
		}
		fs.Sync(f)
		if f.syncAt != 0 {
			t.Errorf("fs %d: Sync left syncAt=%d", fsp, f.syncAt)
		}
		fs.SyncBegin(fs.Root(), 1)
		if fs.Root().syncAt != 0 {
			t.Errorf("fs %d: a directory fsync marked the directory in flight", fsp)
		}
	}
	// The default-cost row: FsyncLat 0 on ext4 and xfs waits the profile's
	// fixed syncCost, which puts the file in flight as a drawn wait does
	// until Sync; posix (cost 0) has no wait and no mark.
	for _, fsp := range []FSProfile{FSExt4, FSXFS} {
		fs, now := tornFS(fsp, 1, 0)
		*now = 100 * sec
		f := mustOpen(t, fs, "f", create)
		fs.WriteAt(f, []byte("x"), 0)
		if d := fs.SyncBegin(f, 1); d != fsProfiles[fsp].syncCost || d == 0 || f.syncAt == 0 || !fs.inFlight(f, *now) {
			t.Errorf("fs %d default cost: delay %v syncAt %d inFlight %v", fsp, d, f.syncAt, fs.inFlight(f, *now))
		}
		fs.Sync(f)
		if f.syncAt != 0 {
			t.Errorf("fs %d default cost: Sync left syncAt=%d", fsp, f.syncAt)
		}
	}
	fs, _ := tornFS(FSPosix, 1, 0)
	f := mustOpen(t, fs, "f", create)
	if d := fs.SyncBegin(f, 1); d != 0 || f.syncAt != 0 {
		t.Errorf("posix zero latency: delay %v syncAt %d", d, f.syncAt)
	}
	// An fsync that fails, or is lost, still ends the device wait: Sync
	// clears the mark on every path, not only through persistFile.
	for _, c := range []struct {
		name string
		set  func(*Mode)
	}{{"EIO", func(m *Mode) { m.EIOProb = 1 }}, {"lost", func(m *Mode) { m.LostFsyncProb = 1 }}} {
		fs, now := tornFS(FSExt4, 1, time.Millisecond)
		*now = 100 * sec
		f := mustOpen(t, fs, "f", create)
		fs.WriteAt(f, []byte("x"), 0)
		c.set(&fs.mode)
		fs.SyncBegin(f, 1)
		fs.Sync(f)
		if f.syncAt != 0 || fs.inFlight(f, *now) {
			t.Errorf("%s fsync: syncAt=%d inFlight=%v after Sync", c.name, f.syncAt, fs.inFlight(f, *now))
		}
	}
}

// Rule 3: on ext4 a file fsync's commit pulls in every file whose size is not
// durable, for flight; XFS does not, and a file whose size is durable is
// not marked.
func TestInFlightRule3(t *testing.T) {
	for _, c := range []struct {
		fsp  FSProfile
		pull bool
	}{{FSExt4, true}, {FSXFS, false}} {
		fs, now := tornFS(c.fsp, 1, 0)
		*now = 100 * sec
		f := mustOpen(t, fs, "f", create)
		g := mustOpen(t, fs, "g", create)
		h := mustOpen(t, fs, "h", create)
		fs.WriteAt(h, []byte("h"), 0)
		fs.Fsync(h) // h's size is durable now
		fs.WriteAt(f, []byte("loose"), 0)
		fs.WriteAt(g, []byte("g"), 0)
		fs.Fsync(g) // g's fsync commits f's size
		f.wbAt = 0  // isolate rule 3 from rule 1 (a 5 s early writeback draw)
		if (f.pullAt != 0) != c.pull {
			t.Errorf("fs %d: f.pullAt=%d, want set=%v", c.fsp, f.pullAt, c.pull)
		}
		if h.pullAt != 0 {
			t.Errorf("fs %d: h's size was durable, pullAt=%d", c.fsp, h.pullAt)
		}
		if g.pullAt != 0 {
			t.Errorf("fs %d: the fsynced file itself was marked, pullAt=%d", c.fsp, g.pullAt)
		}
		if fl := int64(fsProfiles[c.fsp].flight); c.pull {
			if !fs.inFlight(f, *now+fl-1) {
				t.Errorf("fs %d: pulled file idle inside flight", c.fsp)
			}
			if fs.inFlight(f, *now+fl) {
				t.Errorf("fs %d: pulled file still in flight %v after the commit", c.fsp, fsProfiles[c.fsp].flight)
			}
		}
		if !c.pull && fs.inFlight(f, *now) {
			t.Errorf("fs %d: unpulled loose file in flight", c.fsp)
		}
		// A directory fsync is not a file fsync: no pull.
		k := mustOpen(t, fs, "k", create)
		fs.WriteAt(k, []byte("k"), 0)
		fs.Fsync(fs.Root())
		if k.pullAt != 0 {
			t.Errorf("fs %d: directory fsync pulled k in", c.fsp)
		}
	}
}

// Rule 3 lapses when the pulled file's size becomes durable by a path other
// than persistFile, which leaves pullAt set: a replacing rename carries the
// file's data (applySnap, in commit), here at a directory fsync and again at
// the crash's journal prefix. An in-place overwrite after that is a new dirty
// page no commit issued, so it is idle and a torn crash keeps the renamed
// data. It kills the mutant that drops the sizeLoose guard of rule 3, which
// plan revision 3 decision 2 had taken for equivalent.
func TestInFlightRule3SizeDurableByRename(t *testing.T) {
	a, b := bytes.Repeat([]byte{'A'}, 4096), bytes.Repeat([]byte{'B'}, 512)
	for seed := uint64(0); seed < 32; seed++ {
		fs, now := tornFS(FSExt4, seed, 0)
		*now = 100 * sec
		x := mustOpen(t, fs, "x", create)
		fs.WriteAt(x, []byte("old"), 0)
		fs.Fsync(x)
		fs.Fsync(fs.Root()) // x's name is durable: the rename below replaces it
		tmp := mustOpen(t, fs, "tmp", create)
		fs.WriteAt(tmp, a, 0)
		g := mustOpen(t, fs, "g", create)
		fs.WriteAt(g, []byte("g"), 0)
		fs.Fsync(g) // pulls tmp (rule 3)
		tmp.wbAt = 0
		if tmp.pullAt == 0 || !fs.inFlight(tmp, *now) {
			t.Fatalf("seed %d: setup: tmp not pulled into flight (pullAt=%d)", seed, tmp.pullAt)
		}
		if e := fs.Rename(fs.Root(), "tmp", fs.Root(), "x"); e != OK {
			t.Fatalf("seed %d: rename: %v", seed, e)
		}
		fs.Fsync(fs.Root()) // commits the rename: tmp's size and data are durable
		if tmp.sizeLoose() || tmp.pullAt == 0 {
			t.Fatalf("seed %d: setup: after the rename commit sizeLoose=%v pullAt=%d, want false and set", seed, tmp.sizeLoose(), tmp.pullAt)
		}
		fs.WriteAt(tmp, b, 0)
		tmp.wbAt = 0 // isolate rule 3 from rule 1
		if fs.inFlight(tmp, *now) {
			t.Fatalf("seed %d: size durable, overwrite never issued: in flight by rule 3", seed)
		}
		fs.Crash()
		if got := fs.Dump()["x"]; got != string(a) {
			t.Fatalf("seed %d: x after a torn crash = %q..., want the renamed data", seed, got[:min(len(got), 8)])
		}
	}
}

// persistFile (here via Fsync of the pulled file) and Crash clear every
// in-flight mark.
func TestInFlightMarksCleared(t *testing.T) {
	fs, now := tornFS(FSExt4, 1, time.Millisecond)
	*now = 100 * sec
	f := mustOpen(t, fs, "f", create)
	g := mustOpen(t, fs, "g", create)
	fs.WriteAt(f, []byte("loose"), 0)
	fs.WriteAt(g, []byte("g"), 0)
	fs.Fsync(g)
	if f.pullAt == 0 {
		t.Fatal("setup: f not pulled")
	}
	fs.Fsync(f)
	if f.pullAt != 0 || f.wbAt != 0 || f.dirtyAt != 0 || f.syncAt != 0 {
		t.Errorf("persistFile left marks: %+v", [4]int64{f.pullAt, f.wbAt, f.dirtyAt, f.syncAt})
	}
}

func TestCrashInvariantAfterTorn(t *testing.T) {
	for seed := uint64(0); seed < 20; seed++ {
		fs, now := tornFS(FSExt4, seed, time.Millisecond)
		*now = 100 * sec
		a := mustOpen(t, fs, "a", create) // pulled
		b := mustOpen(t, fs, "b", create) // idle, with a timer
		c := mustOpen(t, fs, "c", create) // abandoned fsync (kill mid-wait)
		g := mustOpen(t, fs, "g", create)
		fs.WriteAt(b, bytes.Repeat([]byte{'b'}, 3000), 0)
		fs.WriteAt(c, bytes.Repeat([]byte{'c'}, 3000), 0)
		fs.SyncBegin(c, 1)
		fs.WriteAt(g, []byte("g"), 0)
		fs.Fsync(g)
		fs.WriteAt(a, bytes.Repeat([]byte{'a'}, 3000), 0)
		fs.Fsync(g)
		fs.Crash()
		for name, in := range map[string]*Inode{"a": a, "b": b, "c": c, "g": g} {
			if !bytes.Equal(in.data, in.dur) || len(in.dirty) != 0 ||
				in.wbAt != 0 || in.dirtyAt != 0 || in.syncAt != 0 || in.pullAt != 0 {
				t.Fatalf("seed %d %s: after Crash data=%d dur=%d dirty=%d marks=%v", seed, name,
					len(in.data), len(in.dur), len(in.dirty), [4]int64{in.wbAt, in.dirtyAt, in.syncAt, in.pullAt})
			}
		}
	}
}

// A torn crash leaves an idle file alone under ext4 and XFS (it was never
// issued to the device), tears it under posix, and tears it under ext4 and XFS
// once in flight by its own fsync. Near its early writeback the ext4 file
// (9000 bytes, past its empty durable end's page) waits for its map
// commit, so it keeps no size past the durable one (FS.mapWait). "Torn" is
// any durable state other than the old one.
func TestTornOnlyInFlight(t *testing.T) {
	type scen struct {
		name   string
		fsp    FSProfile
		lat    time.Duration
		sync   bool  // SyncBegin before the crash (rule 2)
		crash  int64 // crash time after the write at 0
		wantAt int   // seeds out of 64 that may tear: 0 = none; -1 = some
	}
	// idle: half a second before the earliest writeback (early after the
	// write) is in flight.
	early, fl := int64(earlyLand(fsProfiles[FSExt4])), int64(fsProfiles[FSExt4].flight)
	idle := early - fl - sec/2
	for _, s := range []scen{
		{"ext4 idle", FSExt4, 0, false, idle, 0},
		{"xfs idle", FSXFS, 0, false, idle, 0},
		{"posix idle", FSPosix, 0, false, idle, -1},
		{"ext4 syncing", FSExt4, time.Millisecond, true, idle, -1},
		{"xfs syncing", FSXFS, time.Millisecond, true, idle, -1},
		{"ext4 near its map commit", FSExt4, 0, false, early - fl/2, 0}, // early draw: wbAt=early+mapCommit
	} {
		torn := 0
		for seed := uint64(0); seed < 64; seed++ {
			fs, now := tornFS(s.fsp, seed, s.lat)
			f := mustOpen(t, fs, "f", create)
			fs.Fsync(fs.Root()) // the name is durable: only the data is at stake
			fs.WriteAt(f, bytes.Repeat([]byte{'x'}, 9000), 0)
			if s.sync {
				fs.SyncBegin(f, 1)
			}
			*now = s.crash
			fs.Crash()
			if len(fs.Dump()["f"]) != 0 {
				torn++
			}
		}
		if s.wantAt == 0 && torn != 0 {
			t.Errorf("%s: %d of 64 seeds tore an idle file", s.name, torn)
		}
		if s.wantAt < 0 && torn == 0 {
			t.Errorf("%s: no seed tore the file", s.name)
		}
	}
}

// A file that is in flight tears only the file in flight: with two unsynced
// files and only one syncing, the other keeps nothing, whichever of the two
// the crash reaches first (it clears each file's marks as it reaches it, so
// a rule read off another file shows only when the idle file sorts first).
func TestTornOtherFileIdle(t *testing.T) {
	for _, c := range []struct{ idle, syncing string }{{"b", "a"}, {"a", "b"}} {
		for seed := uint64(0); seed < 64; seed++ {
			fs, now := tornFS(FSExt4, seed, time.Millisecond)
			idle := mustOpen(t, fs, c.idle, create)
			syncing := mustOpen(t, fs, c.syncing, create)
			fs.Fsync(fs.Root())
			fs.WriteAt(idle, bytes.Repeat([]byte{'i'}, 9000), 0)
			fs.WriteAt(syncing, bytes.Repeat([]byte{'s'}, 9000), 0)
			fs.SyncBegin(syncing, 1)
			*now = int64(earlyLand(fsProfiles[FSExt4])-fsProfiles[FSExt4].flight) - sec/2 // idle's writeback is not in flight
			fs.Crash()
			if got := len(fs.Dump()[c.idle]); got != 0 {
				t.Fatalf("idle %s (syncing %s): seed %d: the idle file kept %d bytes", c.idle, c.syncing, seed, got)
			}
		}
	}
}

// Rule 3's truncate shape: a file truncated to 0 and rewritten to the same
// length has a durable length but not a durable size (truncSeq), so an ext4
// file fsync's commit pulls it in and a torn crash may tear it. The commit
// carries the truncate itself on both (commitSizes; ext4 i_disksize, XFS
// di_size), so no seed keeps the old data. XFS does not pull, so there the
// file is idle and empty (the rewrite was never written).
func TestInFlightRule3Truncate(t *testing.T) {
	old, nw := bytes.Repeat([]byte{'A'}, 4096), bytes.Repeat([]byte{'B'}, 4096)
	for _, c := range []struct {
		fsp  FSProfile
		pull bool
	}{{FSExt4, true}, {FSXFS, false}} {
		torn := 0
		for seed := uint64(0); seed < 64; seed++ {
			fs, now := tornFS(c.fsp, seed, 0)
			*now = 100 * sec
			f := mustOpen(t, fs, "f", create)
			fs.WriteAt(f, old, 0)
			fs.Fsync(f)
			fs.Fsync(fs.Root())
			if e := fs.Truncate(f, 0); e != OK {
				t.Fatal(e)
			}
			fs.WriteAt(f, nw, 0)
			if len(f.data) != len(f.dur) || f.wbAt-*now <= int64(fsProfiles[c.fsp].flight) {
				t.Fatalf("fs %d seed %d: setup: len %d dur %d wbAt in %d", c.fsp, seed, len(f.data), len(f.dur), f.wbAt-*now)
			}
			g := mustOpen(t, fs, "g", create)
			fs.WriteAt(g, []byte("g"), 0)
			fs.Fsync(g) // its commit carries f's truncate (rule 3 on ext4)
			if (f.pullAt != 0) != c.pull || fs.inFlight(f, *now) != c.pull {
				t.Fatalf("fs %d seed %d: pullAt=%d inFlight=%v, want pulled=%v", c.fsp, seed, f.pullAt, fs.inFlight(f, *now), c.pull)
			}
			fs.Crash()
			switch got := fs.Dump()["f"]; {
			case got == string(old):
				t.Fatalf("fs %d seed %d: the old data came back after g's commit carried the truncate", c.fsp, seed)
			case got != "":
				torn++
			}
		}
		if c.pull && torn == 0 {
			t.Errorf("fs %d: no seed tore the pulled truncated file", c.fsp)
		}
		if !c.pull && torn != 0 {
			t.Errorf("fs %d: %d of 64 seeds tore an idle truncated file", c.fsp, torn)
		}
	}
}

// A kill mid-fsync abandons the fsync before Sync, so syncAt stays set; the
// periodic writeback that later persists the file (persistFile, from tick)
// ends that wait. A rewrite after it is idle: a torn crash keeps the data the
// writeback persisted, never a tear of the rewrite.
func TestInFlightKillMidFsyncWriteback(t *testing.T) {
	a, b := bytes.Repeat([]byte{'a'}, 9000), bytes.Repeat([]byte{'b'}, 9000)
	// lat 0 is the default-cost pass (the state matrix's child-process
	// kill and writeback-timer rows): FsyncLat 0 waits the profile's fixed
	// syncCost and leaves the same mark as a drawn wait.
	for _, lat := range []time.Duration{time.Millisecond, 0} {
		for _, fsp := range []FSProfile{FSExt4, FSXFS} {
			for seed := uint64(0); seed < 32; seed++ {
				fs, now := tornFS(fsp, seed, lat)
				*now = 100 * sec
				f := mustOpen(t, fs, "f", create)
				fs.Fsync(fs.Root())
				fs.WriteAt(f, a, 0)
				if fs.SyncBegin(f, 1) == 0 || f.syncAt == 0 {
					t.Fatalf("fs %d lat %v seed %d: setup: SyncBegin set no mark", fsp, lat, seed)
				}
				// The process is killed in the device wait: Sync never runs.
				// Past f's writeback draw, a late draw's phase included; max
				// guards it: the setup leaves now at 100 s already, and the
				// clock never moves back (review 1222).
				*now = max(*now, f.wbAt+sec)
				fs.WriteAt(f, b, 0) // ticks first: the writeback persists a
				if !bytes.Equal(f.dur, a) || f.syncAt != 0 {
					t.Fatalf("fs %d seed %d: after the writeback dur=%d bytes syncAt=%d, want a and 0", fsp, seed, len(f.dur), f.syncAt)
				}
				fs.Crash()
				if got := fs.Dump()["f"]; got != string(a) {
					t.Fatalf("fs %d lat %v seed %d: idle rewrite torn after a killed fsync (%d bytes are the rewrite)", fsp, lat, seed, bytes.Count([]byte(got), []byte{'b'}))
				}
			}
		}
	}
}

// Rule 2 has no expiry: an fsync whose device wait outlasts flight (a slow
// disk scales the wait past it) is in flight until it ends. XFS, whose first
// writeback lands 30 s after the write, so rule 1 stays out of the window.
func TestInFlightLongFsync(t *testing.T) {
	fl := int64(fsProfiles[FSXFS].flight)
	torn := 0
	for seed := uint64(0); seed < 64; seed++ {
		fs, now := tornFS(FSXFS, seed, 10*time.Second)
		*now = 100 * sec
		f := mustOpen(t, fs, "f", create)
		fs.Fsync(fs.Root())
		fs.WriteAt(f, bytes.Repeat([]byte{'x'}, 9000), 0)
		d := int64(fs.SyncBegin(f, 1))
		if d <= fl+sec {
			t.Fatalf("seed %d: setup: fsync wait %d not past flight %d", seed, d, fl)
		}
		*now += d - 1 // the wait has not ended
		if f.wbAt-*now <= fl {
			t.Fatalf("seed %d: setup: writeback in %d is inside flight", seed, f.wbAt-*now)
		}
		if !fs.inFlight(f, *now) {
			t.Fatalf("seed %d: fsync waiting %d ns, past flight, not in flight", seed, d-1)
		}
		fs.Crash()
		if len(fs.Dump()["f"]) != 0 {
			torn++
		}
	}
	if torn == 0 {
		t.Error("no seed tore the file of a long fsync")
	}
}

// Clone keeps both in-flight marks: a file waiting in fsync and a pulled
// file are in flight on the clone as on the original.
func TestCloneKeepsInFlightMarks(t *testing.T) {
	fs, now := tornFS(FSExt4, 1, time.Millisecond)
	*now = 100 * sec
	a := mustOpen(t, fs, "a", create)
	b := mustOpen(t, fs, "b", create)
	g := mustOpen(t, fs, "g", create)
	fs.WriteAt(a, []byte("a"), 0)
	fs.WriteAt(b, []byte("b"), 0)
	fs.WriteAt(g, []byte("g"), 0)
	fs.Fsync(g) // pulls a and b
	fs.SyncBegin(a, 1)
	if a.syncAt == 0 || b.pullAt == 0 {
		t.Fatalf("setup: a.syncAt=%d b.pullAt=%d", a.syncAt, b.pullAt)
	}
	c, m := fs.Clone(newFS(Mode{}, 2).Rng())
	for _, in := range []*Inode{a, b} {
		x := m(in)
		if x.syncAt != in.syncAt || x.pullAt != in.pullAt || !c.inFlight(x, *now) {
			t.Errorf("ino %d: clone syncAt=%d pullAt=%d inFlight=%v, original %d %d", in.Ino, x.syncAt, x.pullAt, c.inFlight(x, *now), in.syncAt, in.pullAt)
		}
	}
}

// A file fsync that fails (EIO) or is lost commits nothing, so it pulls no
// other file in (rule 3 needs the commit of a successful file fsync).
func TestInFlightFailedFsyncNoPull(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(*Mode)
	}{{"EIO", func(m *Mode) { m.EIOProb = 1 }}, {"lost", func(m *Mode) { m.LostFsyncProb = 1 }}} {
		fs, now := tornFS(FSExt4, 1, 0)
		*now = 100 * sec
		f := mustOpen(t, fs, "f", create)
		g := mustOpen(t, fs, "g", create)
		fs.WriteAt(f, []byte("loose"), 0)
		fs.WriteAt(g, []byte("g"), 0)
		c.set(&fs.mode)
		fs.Sync(g)
		if f.pullAt != 0 || fs.inFlight(f, *now) {
			t.Errorf("%s fsync of g: f.pullAt=%d inFlight=%v, want no pull", c.name, f.pullAt, fs.inFlight(f, *now))
		}
	}
}

// A failed periodic writeback (a bad sector under FsyncErrLinux) does not
// end a killed fsync's wait: syncAt stays until the next Sync, persist or
// crash. It is harmless there, as the failed writeback emptied the dirty set:
// a torn crash keeps the durable data.
func TestInFlightKillThenFailedWriteback(t *testing.T) {
	old, nw := bytes.Repeat([]byte{'o'}, 4096), bytes.Repeat([]byte{'n'}, 4096)
	for seed := uint64(0); seed < 32; seed++ {
		fs, now := tornFS(FSXFS, seed, time.Millisecond)
		fs.mode.FsyncErr = FsyncErrLinux
		*now = 100 * sec
		f := mustOpen(t, fs, "f", create)
		fs.WriteAt(f, old, 0)
		fs.Fsync(f)
		fs.Fsync(fs.Root())
		fs.WriteAt(f, nw, 0)
		fs.AddBadRange(f, 0, 512)
		fs.SyncBegin(f, 1)                          // killed in the wait: no Sync
		*now += int64(fsProfiles[FSXFS].late) + sec // past every writeback draw
		fs.SetShutdown(false)                       // ticks: the writeback fails
		if len(f.dirty) != 0 || f.wbAt != 0 || f.syncAt == 0 {
			t.Fatalf("seed %d: setup: dirty=%d wbAt=%d syncAt=%d after the failed writeback", seed, len(f.dirty), f.wbAt, f.syncAt)
		}
		fs.Crash()
		if got := fs.Dump()["f"]; got != string(old) {
			t.Fatalf("seed %d: torn crash after a failed writeback changed f (%d bytes new)", seed, bytes.Count([]byte(got), []byte{'n'}))
		}
	}
}
