package disk

import (
	"bytes"
	"math/rand/v2"
	"testing"
	"time"
)

// The disk-call latency knobs (Mode.ReadLat, WriteLat, OpLat; grounding row
// L1): same draw shape as the fsync's, one draw at one place per call, and
// off means off — no draw, no wait, every earlier trace byte-identical (H1).

// TestCallLatOffDrawsNothing: with all three knobs at 0, a read and a write
// of a file consume no randomness: the next value of fs.rng equals a fresh
// FS's (the plan's off-state test; a mutant that draws when lat == 0 shifts
// every later draw and every earlier seed's trace with it).
func TestCallLatOffDrawsNothing(t *testing.T) {
	fs := newFS(Mode{}, 1)
	f := mustOpen(t, fs, "a", create)
	if _, e := fs.ReadAt(f, make([]byte, 8), 0); e != OK {
		t.Fatalf("read: %v", e)
	}
	if _, e := fs.WriteAt(f, []byte("x"), 0); e != OK {
		t.Fatalf("write: %v", e)
	}
	fresh := newFS(Mode{}, 1)
	if a, b := fs.rng.Int64N(1<<62), fresh.rng.Int64N(1<<62); a != b {
		t.Fatalf("read+write with the knobs off consumed randomness: next draw %d, fresh %d", a, b)
	}
}

// nextOf returns what one Int64N(n) draw from a fresh seed-s FS yields: the
// value a single-draw site must leave the stream at.
func nextOf(t *testing.T, seed uint64, n int64) int64 {
	t.Helper()
	return newFS(Mode{}, seed).rng.Int64N(n)
}

// TestCallLatDrawShape: each knob's delay is uniform in [lat/2, 3lat/2), is
// a pure function of the seed, and consumes exactly one draw — the next
// value of the stream is a fresh FS's after that one draw.
func TestCallLatDrawShape(t *testing.T) {
	lat := 4 * time.Millisecond
	read := newFS(Mode{ReadLat: lat}, 2)
	if d := read.CallDelay(read.Mode().ReadLat, 1); d != lat/2+time.Duration(nextOf(t, 2, int64(lat))) {
		t.Fatalf("ReadLat: %v, want lat/2 + one draw", d)
	}
	op := newFS(Mode{OpLat: lat}, 2)
	if d := op.CallDelay(op.Mode().OpLat, 1); d != lat/2+time.Duration(nextOf(t, 2, int64(lat))) {
		t.Fatalf("OpLat: %v, want lat/2 + one draw", d)
	}
	fs := newFS(Mode{WriteLat: lat}, 3)
	f := mustOpen(t, fs, "a", create)
	if d := fs.WriteBegin(f, 1); d != lat/2+time.Duration(nextOf(t, 3, int64(lat))) {
		t.Fatalf("WriteLat: %v, want lat/2 + one draw", d)
	}
	// A pure function of the seed: two FSes on one seed agree.
	a := newFS(Mode{ReadLat: lat}, 4)
	b := newFS(Mode{ReadLat: lat}, 4)
	if a.CallDelay(a.Mode().ReadLat, 1) != b.CallDelay(b.Mode().ReadLat, 1) {
		t.Fatal("delay not a pure function of the seed")
	}
}

// TestCallLatBoundaries: the lat <= 0 guard at its boundary and both sides,
// and the least on value: 0 and a negative latency return 0 and draw
// nothing; 1ns returns 0 (the draw's range is [0, 1)) and consumes one draw.
func TestCallLatBoundaries(t *testing.T) {
	for _, lat := range []time.Duration{0, -time.Nanosecond} {
		fs := newFS(Mode{}, 5)
		if d := fs.CallDelay(lat, 1); d != 0 {
			t.Fatalf("CallDelay(%v) = %v, want 0", lat, d)
		}
		fresh := newFS(Mode{}, 5)
		if a, b := fs.rng.Int64N(1<<62), fresh.rng.Int64N(1<<62); a != b {
			t.Fatalf("CallDelay(%v) consumed a draw", lat)
		}
	}
	lat := time.Nanosecond
	fs := newFS(Mode{ReadLat: lat}, 5)
	if d := fs.CallDelay(lat, 1); d != 0 {
		t.Fatalf("CallDelay(1ns) = %v, want 0", d)
	}
	fresh := newFS(Mode{}, 5)
	fresh.rng.Int64N(int64(lat))
	if a, b := fs.rng.Int64N(1<<62), fresh.rng.Int64N(1<<62); a != b {
		t.Fatal("CallDelay(1ns) did not consume exactly one draw")
	}
}

// TestWriteBeginInFlight: while a write waits its WriteLat, the file's
// writes are in flight for a torn crash under ext4 (ownFlight, rule 2), as
// an fsync wait's are; WriteEnd clears the mark; a directory never gets one.
// A mutant that drops the writeAt term from ownFlight (or marks a directory)
// survives every off-state test.
func TestWriteBeginInFlight(t *testing.T) {
	lat := 4 * time.Millisecond
	fs := newFS(Mode{FS: FSExt4, WriteLat: lat}, 7)
	f := mustOpen(t, fs, "a", create)
	d := fs.WriteBegin(f, 1)
	if d < lat/2 || d >= lat*3/2 {
		t.Fatalf("WriteBegin = %v, want in [%v, %v)", d, lat/2, lat*3/2)
	}
	if !fs.ownFlight(f, fs.now()) {
		t.Fatal("a write waiting its WriteLat is not in flight (ownFlight false)")
	}
	fs.WriteEnd(f)
	if fs.ownFlight(f, fs.now()) {
		t.Fatal("WriteEnd left the write in flight")
	}
	if d := fs.WriteBegin(fs.Root(), 1); d == 0 || fs.Root().writeAt != 0 {
		t.Fatalf("a directory got a write mark (d %v, writeAt %d)", d, fs.Root().writeAt)
	}
	fs.WriteEnd(fs.Root())
	// A write with WriteLat 0 (or a call with the knob off) sets no mark.
	off := newFS(Mode{FS: FSExt4}, 7)
	f2 := mustOpen(t, off, "b", create)
	if d := off.WriteBegin(f2, 1); d != 0 || f2.writeAt != 0 {
		t.Fatalf("WriteBegin with WriteLat 0: d %v, writeAt %d", d, f2.writeAt)
	}
}

// TestSetModeCarriesCallLat: SetMode copies the three knobs (a mutant that
// drops them silently runs every call at lat 0), and switching them off
// mid-run stops the draws again.
func TestSetModeCarriesCallLat(t *testing.T) {
	lat := 4 * time.Millisecond
	fs := newFS(Mode{}, 9)
	fs.SetMode(Mode{ReadLat: lat, WriteLat: lat, OpLat: lat})
	if m := fs.Mode(); m.ReadLat != lat || m.WriteLat != lat || m.OpLat != lat {
		t.Fatalf("SetMode dropped the call lats: %+v", m)
	}
	if d := fs.CallDelay(fs.Mode().ReadLat, 1); d != lat/2+time.Duration(nextOf(t, 9, int64(lat))) {
		t.Fatalf("CallDelay after SetMode: %v, want lat/2 + one draw", d)
	}
	fs.SetMode(Mode{})
	fresh := newFS(Mode{}, 9)
	fresh.rng.Int64N(int64(lat)) // fs consumed one draw from the on-state CallDelay above; consume the same one here
	if a, b := fs.rng.Int64N(1<<62), fresh.rng.Int64N(1<<62); a != b {
		t.Fatal("CallDelay after SetMode off consumed a draw")
	}
}

// TestWriteBeginCloneCarriesMark: a clone (snapshot fork) of an inode with a
// write in flight keeps the mark, so a fork mid-write tears like the source.
func TestWriteBeginCloneCarriesMark(t *testing.T) {
	fs := newFS(Mode{FS: FSExt4, WriteLat: 4 * time.Millisecond, Torn: true}, 11)
	f := mustOpen(t, fs, "a", create)
	fs.WriteAt(f, []byte("x"), 0)
	if fs.WriteBegin(f, 1) == 0 {
		t.Fatal("no write wait")
	}
	c, _ := fs.Clone(rand.New(rand.NewPCG(1, 2)))
	cf := c.inodes[f.Ino]
	if cf == nil || cf.writeAt != f.writeAt {
		t.Fatalf("clone lost the write mark: %d vs %d", cf.writeAt, f.writeAt)
	}
}

// TestPowerLossInWriteWaitClearsMark: a power loss while a write waits its
// WriteLat (WriteBegin with no WriteEnd: the guest never returns from the
// call) clears the write's in-flight mark (Crash), so after the restart the
// file behaves as if the knob had set none. That first crash may tear the
// waiting write (it is in flight, rule 2: its bytes and draws differ from a
// run with no wait), so the control is taken after it: a twin of the
// crashed FS (Clone) with its mark zeroed by hand, both given the same fresh
// randomness. After a truncate-only recovery (the restarted guest writes
// nothing) the file is out of flight on both, and a second power loss gives
// both the same report, the same bytes and the same next draw. With the
// mark left set, the file stays in flight under ext4 and its truncate is
// torn on coins the control never draws.
func TestPowerLossInWriteWaitClearsMark(t *testing.T) {
	type out struct {
		inFlight bool
		rep      CrashReport
		data     string
		next     int64
	}
	fs := newFS(Mode{FS: FSExt4, Torn: true, WriteLat: 4 * time.Millisecond}, 13)
	f := mustOpen(t, fs, "a", create)
	if _, e := fs.WriteAt(f, bytes.Repeat([]byte("x"), 8192), 0); e != OK {
		t.Fatalf("write: %v", e)
	}
	if _, e := fs.Sync(f); e != OK {
		t.Fatalf("sync: %v", e)
	}
	if _, e := fs.Sync(fs.Root()); e != OK {
		t.Fatalf("dir sync: %v", e)
	}
	if _, e := fs.WriteAt(f, bytes.Repeat([]byte("y"), 4096), 0); e != OK { // unsynced, in the page cache
		t.Fatalf("write: %v", e)
	}
	if d := fs.WriteBegin(f, 1); d == 0 || f.writeAt == 0 {
		t.Fatalf("no write wait: d %v, writeAt %d", d, f.writeAt)
	}
	fs.Crash() // the power loss in the wait
	if f.writeAt != 0 {
		t.Fatalf("writeAt %d after Crash, want 0", f.writeAt)
	}
	ctlFS, twin := fs.Clone(rand.New(rand.NewPCG(7, 8)))
	ctlF := twin(f)
	ctlF.writeAt = 0 // the control: no mark, whatever Crash left
	fs.rng = rand.New(rand.NewPCG(7, 8))
	run := func(fs *FS, f *Inode) out {
		if e := fs.Truncate(f, 4096); e != OK { // truncate-only recovery
			t.Fatalf("truncate: %v", e)
		}
		o := out{inFlight: fs.ownFlight(f, fs.now())}
		o.rep = fs.Crash() // the second power loss
		o.data = string(f.data)
		o.next = fs.rng.Int64N(1 << 62)
		return o
	}
	ctl, got := run(ctlFS, ctlF), run(fs, f)
	if ctl.inFlight {
		t.Fatal("control: the truncated file is in flight with no mark; the test cannot see a stale one")
	}
	if got.inFlight || got.rep.String() != ctl.rep.String() || got.data != ctl.data || got.next != ctl.next {
		t.Fatalf("after a power loss in a write wait: %+v, want the control's %+v", got, ctl)
	}
}

// TestWriteEndClearsMark: a completed write (WriteBegin then WriteEnd)
// leaves no mark, whatever the order of writes to two files, and a second
// write's wait marks only its own file.
func TestWriteEndClearsMark(t *testing.T) {
	fs := newFS(Mode{FS: FSExt4, WriteLat: 4 * time.Millisecond}, 15)
	a, b := mustOpen(t, fs, "a", create), mustOpen(t, fs, "b", create)
	fs.WriteBegin(a, 1)
	if a.writeAt == 0 || b.writeAt != 0 {
		t.Fatalf("a waiting: a %d, b %d", a.writeAt, b.writeAt)
	}
	fs.WriteEnd(a)
	fs.WriteBegin(b, 1)
	if a.writeAt != 0 || b.writeAt == 0 {
		t.Fatalf("b waiting: a %d, b %d", a.writeAt, b.writeAt)
	}
	fs.WriteEnd(b)
	if a.writeAt != 0 || b.writeAt != 0 {
		t.Fatalf("both done: a %d, b %d", a.writeAt, b.writeAt)
	}
}
