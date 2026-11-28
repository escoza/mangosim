package disk

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

// The state matrix of the map-commit fields (Inode.wbMap, Inode.wbSnap):
// each clear (truncate, Crash), each Clone copy and each landWriteback
// guard arm, exercised inside the map window (PR #825 review r2 B4).

// mapOp is a write of b at off on file "a" at virtual time at; b nil is a
// tick only (WriteAt of nothing).
type mapOp struct {
	at  time.Duration
	off int64
	b   []byte
}

// mapState is file in's map-commit state and contents, for comparing two
// runs that must agree.
func mapState(in *Inode) string {
	return fmt.Sprintf("wbAt=%d wbMap=%v snap=%v/%x dirtyAt=%d dirty=%d data=%x dur=%x",
		in.wbAt, in.wbMap, in.wbSnap != nil, in.wbSnap, in.dirtyAt, len(in.dirty), in.data, in.dur)
}

// crashContent crashes fs and returns file "a"'s contents.
func crashContent(t *testing.T, fs *FS) string {
	t.Helper()
	fs.Crash()
	f, e := fs.Lookup(fs.Root(), "a")
	if e != OK {
		return "<absent>"
	}
	b := make([]byte, 1<<16)
	n, _ := fs.ReadAt(f, b, 0)
	return string(b[:n])
}

// TestMapWindowForkMatchesParent: a fork (Clone) taken at any instant of
// an early map-commit timer's life, before the first write, around the
// flusher wakeup, inside the map window, at the landing and after it,
// continues exactly as the parent does on the same stream: the same timer
// and snapshot state at every later op and the same file after a crash.
// A fork that lost wbMap would land the whole file at the early time; one
// that lost wbSnap would take its snapshot at its next op, after the
// parent took its own.
func TestMapWindowForkMatchesParent(t *testing.T) {
	p := fsProfiles[FSExt4]
	const base = time.Second
	w, land := base+p.early, base+p.early+p.mapCommit
	ops := []mapOp{
		{base, 0, bytes.Repeat([]byte{'a'}, 8192)},
		{base + 2*time.Second, 0, []byte{'x'}},
		{w + 500*time.Millisecond, 8192, bytes.Repeat([]byte{'b'}, 4096)},
		{w + 2*time.Second, 1, []byte{'y'}},
		{land + 2*time.Second, 12288, bytes.Repeat([]byte{'c'}, 100)},
	}
	forks := []time.Duration{base / 2, base + time.Second, w - 1, w, w + 1, w + 250*time.Millisecond, w + 500*time.Millisecond, w + time.Second, land - 1, land, land + 1, land + time.Second}
	ends := []time.Duration{w + 600*time.Millisecond, w + 3*time.Second, land - 1, land + 1, land + 3*time.Second, 2 * land}
	for _, torn := range []bool{false, true} {
		mapped := 0
		for seed := uint64(0); seed < 40; seed++ {
			for _, f := range forks {
				for _, end := range ends {
					if end < f {
						continue
					}
					var now int64
					fs := newFS(Mode{FS: FSExt4, Torn: torn}, seed)
					fs.Clock = func() int64 { return now }
					a := mustOpen(t, fs, "a", create)
					fs.Fsync(fs.Root())
					i := 0
					for ; i < len(ops) && ops[i].at <= f; i++ {
						now = int64(ops[i].at)
						fs.WriteAt(a, ops[i].b, ops[i].off)
					}
					if f >= base && !a.wbMap && a.persistSeq == 0 {
						break // this seed drew no early map-commit timer
					}
					now = int64(f)
					fs.rng = rand.New(rand.NewPCG(seed, 77))
					fork, m := fs.Clone(rand.New(rand.NewPCG(seed, 77)))
					fork.Clock = func() int64 { return now }
					b := m(a)
					for ; i < len(ops) && ops[i].at <= end; i++ {
						now = int64(ops[i].at)
						fs.WriteAt(a, ops[i].b, ops[i].off)
						fork.WriteAt(b, ops[i].b, ops[i].off)
						if pa, fb := mapState(a), mapState(b); pa != fb {
							t.Fatalf("torn=%v seed %d fork at %v, op at %v:\nparent %s\nfork   %s", torn, seed, f, ops[i].at, pa, fb)
						}
					}
					now = int64(end)
					fs.WriteAt(a, nil, 0)
					fork.WriteAt(b, nil, 0)
					if pa, fb := mapState(a), mapState(b); pa != fb {
						t.Fatalf("torn=%v seed %d fork at %v, tick at %v:\nparent %s\nfork   %s", torn, seed, f, end, pa, fb)
					}
					if pc, fc := crashContent(t, fs), crashContent(t, fork); pc != fc {
						t.Fatalf("torn=%v seed %d fork at %v, crash at %v: parent keeps %d bytes, fork %d", torn, seed, f, end, len(pc), len(fc))
					}
					if f == forks[1] && end == ends[0] {
						mapped++
					}
				}
			}
		}
		if mapped == 0 {
			t.Fatalf("torn=%v: no seed drew the early map-commit timer", torn)
		}
	}
}

// TestMapWindowCrashRewriteMatchesFresh: a crash inside the map window
// after the wakeup's snapshot leaves file "a" as a fresh empty file: a
// rewrite after it, on the same stream, lands as the same rewrite of a
// fresh file does, with a snapshot of the rewrite's own wakeup, never the
// pre-crash one (Crash clears wbMap and wbSnap).
func TestMapWindowCrashRewriteMatchesFresh(t *testing.T) {
	p := fsProfiles[FSExt4]
	const base, re = time.Second, 8 * time.Second
	rw := []mapOp{
		{re, 0, bytes.Repeat([]byte{'r'}, 8192)},
		{re + p.early + time.Second, 0, []byte{'s'}},
		{re + p.early + p.mapCommit + time.Second, 0, nil},
		{re + 2*(p.early+p.mapCommit), 0, nil},
	}
	early := 0
	for seed := uint64(0); seed < 200; seed++ {
		var now int64
		fs := newFS(Mode{FS: FSExt4}, seed)
		fs.Clock = func() int64 { return now }
		a := mustOpen(t, fs, "a", create)
		fs.Fsync(fs.Root())
		now = int64(base)
		fs.WriteAt(a, bytes.Repeat([]byte{'a'}, 8192), 0)
		if !a.wbMap {
			continue
		}
		now = int64(base + p.early + 500*time.Millisecond)
		fs.WriteAt(a, []byte{'x'}, 0) // the tick takes the wakeup's snapshot
		if a.wbSnap == nil {
			t.Fatalf("seed %d: no snapshot after the wakeup", seed)
		}
		now = int64(base + p.early + time.Second)
		fs.Crash()
		if len(a.dur) != 0 {
			t.Fatalf("seed %d: %d bytes durable after a crash before the map commit, want 0", seed, len(a.dur))
		}
		var fnow int64
		fresh := newFS(Mode{FS: FSExt4}, seed)
		fresh.Clock = func() int64 { return fnow }
		fa := mustOpen(t, fresh, "a", create)
		fresh.Fsync(fresh.Root())
		fs.rng, fresh.rng = rand.New(rand.NewPCG(seed, 78)), rand.New(rand.NewPCG(seed, 78))
		for i, o := range rw {
			now, fnow = int64(o.at), int64(o.at)
			fs.WriteAt(a, o.b, o.off)
			fresh.WriteAt(fa, o.b, o.off)
			if i == 0 && a.wbMap {
				early++
			}
			if ca, cf := mapState(a), mapState(fa); ca != cf {
				t.Fatalf("seed %d at %v:\ncrashed %s\nfresh   %s", seed, o.at, ca, cf)
			}
		}
	}
	if early == 0 {
		t.Fatal("no seed drew the early map-commit timer for the rewrite")
	}
}

// TestMapWindowTruncateRewrite: a truncate to 0 inside the map window,
// after the wakeup took its snapshot of data never durable, then a
// rewrite: no landing and no crash, at any instant, makes a byte of the
// truncated data durable (truncate clears wbMap and wbSnap; the rewrite
// starts its own map wait).
func TestMapWindowTruncateRewrite(t *testing.T) {
	p := fsProfiles[FSExt4]
	const base = time.Second
	w := base + p.early
	ops := []mapOp{
		{base, 0, bytes.Repeat([]byte{'a'}, 8192)},
		{w + 500*time.Millisecond, 8192, []byte{'a'}}, // the tick takes the snapshot
		{w + time.Second, -1, nil},                    // truncate to 0
		{w + 1500*time.Millisecond, 0, bytes.Repeat([]byte{'r'}, 12000)},
	}
	var probes []time.Duration
	for d := w + time.Second; d <= 4*w; d += 500 * time.Millisecond {
		probes = append(probes, d)
	}
	for _, torn := range []bool{false, true} {
		mapped := 0
		for seed := uint64(0); seed < 60; seed++ {
			for _, probe := range probes {
				var now int64
				fs := newFS(Mode{FS: FSExt4, Torn: torn}, seed)
				fs.Clock = func() int64 { return now }
				a := mustOpen(t, fs, "a", create)
				fs.Fsync(fs.Root())
				skip := false
				for _, o := range ops {
					if o.at > probe {
						break
					}
					now = int64(o.at)
					if o.off < 0 {
						fs.Truncate(a, 0)
					} else {
						fs.WriteAt(a, o.b, o.off)
					}
					if o.at == base && !a.wbMap {
						skip = true
						break
					}
				}
				if skip {
					break
				}
				now = int64(probe)
				fs.WriteAt(a, nil, 0)
				if bytes.IndexByte(a.dur, 'a') >= 0 {
					t.Fatalf("torn=%v seed %d at %v: truncated bytes durable (%d bytes)", torn, seed, probe, len(a.dur))
				}
				if c := crashContent(t, fs); bytes.IndexByte([]byte(c), 'a') >= 0 {
					t.Fatalf("torn=%v seed %d crash at %v: truncated bytes kept (%d bytes)", torn, seed, probe, len(c))
				}
				mapped++
			}
		}
		if mapped == 0 {
			t.Fatalf("torn=%v: no seed drew the early map-commit timer", torn)
		}
	}
}

// TestMapWaitTruncRewriteTorn: a file truncated to 0 (not yet committed)
// and rewritten past its durable end's page under an early timer waits
// for the map commit; a torn crash in flight before it keeps the old
// durable data or the empty file, never a prefix of the rewrite (the
// truncate's commit carries size 0, and no commit carries the rewrite's
// size before the map commit). The landing then persists the rewrite. The
// old data is under one sector and two pages long: a bound at the old
// durable size instead of the truncate's 0 admits a prefix of the rewrite
// only in the second (PR #825 review r3 B6).
func TestMapWaitTruncRewriteTorn(t *testing.T) {
	for _, size := range []int{100, 8192} {
		mapWaitTruncRewriteTorn(t, size)
	}
}

func mapWaitTruncRewriteTorn(t *testing.T, size int) {
	p := fsProfiles[FSExt4]
	old := string(bytes.Repeat([]byte{'o'}, size))
	rewrite := bytes.Repeat([]byte{'r'}, 20000)
	waits, inflight := 0, 0
	for seed := uint64(0); seed < 300; seed++ {
		for _, at := range []time.Duration{7 * time.Second, 8500 * time.Millisecond, 10 * time.Second, 11*time.Second - 1, 11*time.Second + 1} {
			var now int64
			fs := newFS(Mode{FS: FSExt4, Torn: true}, seed)
			fs.Clock = func() int64 { return now }
			a := mustOpen(t, fs, "a", create)
			fs.WriteAt(a, []byte(old), 0)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			now = int64(time.Second)
			fs.WriteAt(a, []byte{'w'}, 100) // in its page: an early timer lands at 6 s
			if !a.wbEarly || a.wbMap {
				break
			}
			now = int64(5 * time.Second)
			fs.Truncate(a, 0)
			now = int64(5500 * time.Millisecond)
			fs.WriteAt(a, rewrite, 0)
			if !a.wbMap || a.wbAt != int64(time.Second+p.early+p.mapCommit) || a.truncSeq == a.truncDur {
				t.Fatalf("old %d seed %d: rewrite after the truncate: wbMap %v, lands at %v, truncate pending %v; want the map commit at 11 s, pending", size, seed, a.wbMap, time.Duration(a.wbAt), a.truncSeq != a.truncDur)
			}
			now = int64(at)
			fl := a.truncSeq != a.truncDur && fs.inFlight(a, now)
			fs.Crash()
			f, _ := fs.Lookup(fs.Root(), "a")
			b := make([]byte, 1<<16)
			n, _ := fs.ReadAt(f, b, 0)
			got := string(b[:n])
			if at > 11*time.Second {
				if got != string(rewrite) {
					t.Fatalf("old %d seed %d crash at %v, after the map commit: %d bytes, want the rewrite's 20000", size, seed, at, n)
				}
				continue
			}
			waits++
			if fl {
				inflight++
			}
			if got != old && got != "" {
				t.Fatalf("old %d seed %d crash at %v before the map commit: %d bytes (%q...), want the old data or empty", size, seed, at, n, got[:min(n, 8)])
			}
		}
	}
	if waits == 0 || inflight == 0 {
		t.Fatalf("old %d: %d crashes in the map wait, %d of them in flight with the truncate pending; want both > 0", size, waits, inflight)
	}
}

// TestMapLandingDroppedPersistsWhole: a landing that waited for a map
// commit on a file whose failed fsync dropped pages (Inode.dropped)
// persists as an fsync at the landing does (persistDirty): the page
// dirtied after the wakeup is durable, the dropped page reads as zeros;
// the wakeup's snapshot (all zeros then) is not used.
func TestMapLandingDroppedPersistsWhole(t *testing.T) {
	p := fsProfiles[FSExt4]
	const base = time.Second
	n := 0
	for seed := uint64(0); seed < 200; seed++ {
		var now int64
		fs, fail := failingFSSeed(Mode{FS: FSExt4, FsyncErr: FsyncErrLinux}, seed)
		fs.Clock = func() int64 { return now }
		a := mustOpen(t, fs, "a", create)
		fs.Fsync(fs.Root())
		now = int64(base)
		fs.WriteAt(a, bytes.Repeat([]byte{'a'}, 8192), 0)
		if !a.wbMap {
			continue
		}
		now = int64(base + time.Second)
		*fail = true
		if _, e := fs.Sync(a); e != EIO || !a.dropped || !a.wbMap {
			t.Fatalf("seed %d: failed fsync %v, dropped %v, wbMap %v; want EIO, dropped, still waiting", seed, e, a.dropped, a.wbMap)
		}
		now = int64(base + p.early + time.Second)
		fs.WriteAt(a, []byte{'x'}, 0) // after the wakeup's snapshot
		now = int64(base + p.early + p.mapCommit + 1)
		fs.WriteAt(a, nil, 0) // the landing
		want := append(append([]byte{'x'}, bytes.Repeat([]byte{'a'}, 4095)...), make([]byte, 4096)...)
		if !bytes.Equal(a.dur, want) {
			t.Fatalf("seed %d: durable %d bytes, first byte %q, page 1 zero %v; want page 0 as written after the wakeup, page 1 zeros", seed, len(a.dur), a.dur[:min(1, len(a.dur))], len(a.dur) == 8192 && bytes.Equal(a.dur[4096:], make([]byte, 4096)))
		}
		n++
	}
	if n == 0 {
		t.Fatal("no seed drew the early map-commit timer")
	}
}

// TestMapLandingAfterRenameOver: a file renamed over a durable name after
// its flusher wakeup, with a write between the two, then the rename made
// durable by a dir fsync: the rename's commit makes the data at the rename
// durable (auto_da_alloc, applySnap), and the map commit after it never
// takes that back to the wakeup's older snapshot.
func TestMapLandingAfterRenameOver(t *testing.T) {
	p := fsProfiles[FSExt4]
	const base = time.Second
	full := string(bytes.Repeat([]byte{'a'}, 8192)) + string(bytes.Repeat([]byte{'n'}, 4096))
	n := 0
	for seed := uint64(0); seed < 200; seed++ {
		var now int64
		fs := newFS(Mode{FS: FSExt4}, seed)
		fs.Clock = func() int64 { return now }
		b := mustOpen(t, fs, "b", create)
		fs.WriteAt(b, []byte("old"), 0)
		fs.Fsync(b)
		a := mustOpen(t, fs, "a", create)
		fs.Fsync(fs.Root())
		now = int64(base)
		fs.WriteAt(a, bytes.Repeat([]byte{'a'}, 8192), 0)
		if !a.wbMap {
			continue
		}
		n++
		now = int64(base + p.early + 500*time.Millisecond)
		fs.WriteAt(a, bytes.Repeat([]byte{'n'}, 4096), 8192)
		now = int64(base + p.early + 600*time.Millisecond)
		if e := fs.Rename(fs.Root(), "a", fs.Root(), "b"); e != OK {
			t.Fatal(e)
		}
		fs.Fsync(fs.Root())
		if string(a.dur) != full {
			t.Fatalf("seed %d: %d bytes durable after the rename's commit, want %d", seed, len(a.dur), len(full))
		}
		for _, at := range []time.Duration{base + p.early + p.mapCommit + 1, 3 * (base + p.early + p.mapCommit)} {
			now = int64(at)
			fs.WriteAt(a, nil, 0)
			if string(a.dur) != full {
				t.Fatalf("seed %d at %v: %d bytes durable, want the rename's %d", seed, at, len(a.dur), len(full))
			}
		}
	}
	if n == 0 {
		t.Fatal("no seed drew the early map-commit timer")
	}
}

// TestMapLandingNoStrandedData pins the reason landWriteback's length arm
// never decides: over random writes (in place, appending, past the end),
// truncates, renames over a durable name, dir fsyncs and crashes, with the
// early map-commit timer in play, a file whose data differs from its
// durable data, with no dropped pages, always has a writeback timer armed,
// and a dirty sector when it is longer than its durable data: no landing
// leaves data with no way to reach the disk. Nor does any step but a
// truncate or a crash lower the durable size (PR #825 review r3 B5).
func TestMapLandingNoStrandedData(t *testing.T) {
	landings := 0
	for seed := uint64(0); seed < 300; seed++ {
		var now int64
		fs := newFS(Mode{FS: FSExt4}, seed)
		fs.Clock = func() int64 { return now }
		r := rand.New(rand.NewPCG(seed, 79))
		mustOpen(t, fs, "b", create)
		a := mustOpen(t, fs, "a", create)
		fs.Fsync(fs.Root())
		name := "a"
		var hist []string
		truncPend := false // a truncate's size not yet committed (Inode.sizePending)
		for step := 0; step < 60; step++ {
			now += r.Int64N(int64(3 * time.Second))
			wasMap, wasSnap := a.wbMap, a.wbSnap != nil
			durBefore, truncBefore := len(a.dur), truncPend
			k := r.IntN(20)
			switch {
			case k < 12:
				off := r.Int64N(int64(len(a.data)) + 6000)
				fs.WriteAt(a, bytes.Repeat([]byte{byte('c' + step%20)}, 1+r.IntN(6000)), off)
			case k < 14:
				fs.Truncate(a, r.Int64N(int64(len(a.data))+1))
			case k < 16:
				other := map[string]string{"a": "b", "b": "a"}[name]
				f := mustOpen(t, fs, other, create)
				fs.WriteAt(f, []byte("x"), 0)
				fs.Fsync(f)
				fs.Fsync(fs.Root())
				if fs.Rename(fs.Root(), name, fs.Root(), other) == OK {
					name = other
				}
				if r.IntN(2) == 0 {
					fs.Fsync(fs.Root())
				}
			case k < 19:
				fs.WriteAt(a, nil, 0) // a tick only
			default:
				fs.Crash()
				f, e := fs.Lookup(fs.Root(), name)
				if e != OK {
					break
				}
				a = f
			}
			if wasMap && wasSnap && a.wbAt == 0 || wasMap && wasSnap && !a.wbMap {
				landings++
			}
			// A truncate lowers the size when its commit lands, so the
			// whole time it is pending is exempt, as a crash is.
			hist = append(hist, fmt.Sprintf("step %d k %d at %v: ino %d data %d dur %d wbMap %v snap %d persist %d", step, k, time.Duration(now), a.Ino, len(a.data), len(a.dur), a.wbMap, len(a.wbSnap), a.persistSeq))
			trunc := k >= 12 && k < 14
			truncPend = (truncPend || trunc) && a.sizePending && k != 19
			if cut := trunc || k == 19 || truncBefore; !cut && len(a.dur) < durBefore {
				t.Fatalf("seed %d step %d at %v: durable size %d -> %d with no truncate or crash\n%s", seed, step, time.Duration(now), durBefore, len(a.dur), strings.Join(hist[max(0, len(hist)-8):], "\n"))
			}
			// A pending truncate alone is journal state, which the next
			// commit carries (commitSizes); only data needs the timer.
			if !bytes.Equal(a.data, a.dur) && !a.dropped && (a.wbAt == 0 || len(a.dirty) == 0 && len(a.data) > len(a.dur)) {
				t.Fatalf("seed %d step %d at %v: data %d bytes, durable %d, %d dirty sectors, timer %v: data with no way to the disk", seed, step, time.Duration(now), len(a.data), len(a.dur), len(a.dirty), time.Duration(a.wbAt))
			}
		}
	}
	if landings == 0 {
		t.Fatal("no map-commit landing in the random runs")
	}
}

// TestMapWindowZeroSizeBounded: a new file whose link commit closes inside
// its map window, after the flusher wakeup took its snapshot and a write
// appended past it, is durable at the wakeup's size in zeros, never at the
// size with the later append (no commit carries a delalloc write's size:
// ext4_da_should_update_i_disksize), and the landing then only grows it.
// At a commit on the wakeup's instant, before the snapshot (wbDue is one
// ns later), the data is the data the wakeup maps, so the zeros take its
// whole size. PR #825 review r3 B5: before the cap, 12288 zeros at 6.1 s,
// then 8192 bytes at the landing. With a wakeup size of 8000 the append
// starts in the mapped, partly written last block and ends in a delalloc
// one, so it raises no i_disksize either: the zeros stop at 8000, not at
// that block's end.
func TestMapWindowZeroSizeBounded(t *testing.T) {
	p := fsProfiles[FSExt4]
	for _, c := range []struct {
		name          string
		create, write time.Duration
		appendAt      time.Duration // 0 = none
		size          int           // the first write's, the wakeup's size
	}{
		{"commit after the wakeup", time.Second, time.Second + 10*time.Millisecond, time.Second + 10*time.Millisecond + p.early + 20*time.Millisecond, 8192},
		{"commit after the wakeup, part block", time.Second, time.Second + 10*time.Millisecond, time.Second + 10*time.Millisecond + p.early + 20*time.Millisecond, 8000},
		{"commit on the wakeup", 0, p.commit - p.early, 0, 8192},
	} {
		zero := make([]byte, c.size)
		full := append(bytes.Repeat([]byte{'a'}, c.size), bytes.Repeat([]byte{'n'}, 4096)...)
		n := 0
		for seed := uint64(0); seed < 100; seed++ {
			var now int64
			fs := newFS(Mode{FS: FSExt4}, seed)
			fs.Clock = func() int64 { return now }
			fs.Fsync(fs.Root())
			now = int64(c.create)
			a := mustOpen(t, fs, "a", create)
			now = int64(c.write)
			fs.WriteAt(a, bytes.Repeat([]byte{'a'}, c.size), 0)
			if !a.wbMap {
				continue
			}
			n++
			commitAt, land := c.create+p.commit, c.write+p.early+p.mapCommit
			if c.appendAt != 0 {
				now = int64(c.appendAt)
				fs.WriteAt(a, bytes.Repeat([]byte{'n'}, 4096), int64(c.size))
				if len(a.wbSnap) != c.size {
					t.Fatalf("%s seed %d: snapshot %d bytes at %v, want the wakeup's %d", c.name, seed, len(a.wbSnap), c.appendAt, c.size)
				}
			}
			now = int64(commitAt + 1)
			fs.WriteAt(a, nil, 0)
			if !bytes.Equal(a.dur, zero) {
				t.Fatalf("%s seed %d: after the link commit at %v, durable %d bytes, want the wakeup's %d in zeros", c.name, seed, commitAt, len(a.dur), c.size)
			}
			fork, _ := fs.Clone(rand.New(rand.NewPCG(seed, 81)))
			fork.Clock = func() int64 { return now }
			// A torn crash may keep data sectors under the zeros (mapWait);
			// the size is the wakeup's either way.
			if got := crashContent(t, fork); len(got) != len(zero) {
				t.Fatalf("%s seed %d: a crash before the landing keeps %d bytes, want the wakeup's %d", c.name, seed, len(got), c.size)
			}
			prev := len(a.dur)
			for _, at := range []time.Duration{land - 1, land + 1, 3 * land, 6 * land} {
				now = int64(at)
				fs.WriteAt(a, nil, 0)
				if len(a.dur) < prev {
					t.Fatalf("%s seed %d at %v: durable size %d -> %d with no truncate", c.name, seed, at, prev, len(a.dur))
				}
				prev = len(a.dur)
			}
			want := full
			if c.appendAt == 0 {
				want = full[:c.size]
			}
			if !bytes.Equal(a.dur, want) {
				t.Fatalf("%s seed %d: finally %d bytes durable, want %d", c.name, seed, len(a.dur), len(want))
			}
		}
		if n == 0 {
			t.Fatalf("%s: no seed drew the early map-commit timer", c.name)
		}
	}
}

// TestMapWindowDurableSizeMonotonic: over random writes, ticks, other-file
// fsyncs (each commits the journal, a's link with it) and dir fsyncs on a
// new file written within 100 ms of its link, so the link's commit can
// close inside the map window, the durable size never decreases (there is
// no truncate and no crash), and a zeroSize inside the window never passes
// the wakeup's snapshot (PR #825 review r3 B5).
func TestMapWindowDurableSizeMonotonic(t *testing.T) {
	inWindow := 0
	for seed := uint64(0); seed < 400; seed++ {
		var now int64
		fs := newFS(Mode{FS: FSExt4}, seed)
		fs.Clock = func() int64 { return now }
		r := rand.New(rand.NewPCG(seed, 80))
		o := mustOpen(t, fs, "o", create)
		fs.Fsync(fs.Root())
		now = int64(time.Second)
		a := mustOpen(t, fs, "a", create)
		now += r.Int64N(int64(100 * time.Millisecond))
		fs.WriteAt(a, bytes.Repeat([]byte{'a'}, 1+r.IntN(12000)), 0)
		for step := 0; step < 40; step++ {
			now += r.Int64N(int64(1500 * time.Millisecond))
			prev, zs := len(a.dur), fs.Stats.ZeroSized
			switch k := r.IntN(10); {
			case k < 5:
				off := r.Int64N(int64(len(a.data)) + 6000)
				fs.WriteAt(a, bytes.Repeat([]byte{byte('b' + step%20)}, 1+r.IntN(6000)), off)
			case k < 7:
				fs.WriteAt(a, nil, 0) // a tick only
			case k < 9:
				fs.WriteAt(o, []byte{byte('b' + step%20)}, 0)
				fs.Fsync(o)
			default:
				fs.Fsync(fs.Root())
			}
			if len(a.dur) < prev {
				t.Fatalf("seed %d step %d at %v: durable size %d -> %d with no truncate or crash", seed, step, time.Duration(now), prev, len(a.dur))
			}
			if fs.Stats.ZeroSized > zs && a.wbSnap != nil {
				inWindow++
				if len(a.dur) > len(a.wbSnap) {
					t.Fatalf("seed %d step %d at %v: zeros at %d bytes, past the wakeup's %d", seed, step, time.Duration(now), len(a.dur), len(a.wbSnap))
				}
			}
		}
	}
	if inWindow == 0 {
		t.Fatal("no zeroSize inside a map window in the random runs")
	}
}

// TestMapRenameOverBeforeWakeup: a file renamed over a durable name before
// its flusher wakeup, then written, lands at the map commit with the
// wakeup's snapshot, which holds that write: the rename sets no snapshot of
// its own before the wakeup (Rename's guard), so tick takes it. With a
// snapshot of the rename's data the write would stay dirty past the
// landing and a crash after it would lose it (PR #825 review r3 B6).
func TestMapRenameOverBeforeWakeup(t *testing.T) {
	p := fsProfiles[FSExt4]
	const base = time.Second
	full := string(bytes.Repeat([]byte{'a'}, 8192)) + string(bytes.Repeat([]byte{'n'}, 4096))
	for _, dirSync := range []bool{false, true} {
		n := 0
		for seed := uint64(0); seed < 200; seed++ {
			var now int64
			fs := newFS(Mode{FS: FSExt4}, seed)
			fs.Clock = func() int64 { return now }
			b := mustOpen(t, fs, "b", create)
			fs.WriteAt(b, []byte("old"), 0)
			fs.Fsync(b)
			a := mustOpen(t, fs, "a", create)
			fs.Fsync(fs.Root())
			now = int64(base)
			fs.WriteAt(a, bytes.Repeat([]byte{'a'}, 8192), 0)
			if !a.wbMap {
				continue
			}
			n++
			w := base + p.early
			now = int64(w - time.Second)
			if e := fs.Rename(fs.Root(), "a", fs.Root(), "b"); e != OK {
				t.Fatal(e)
			}
			if dirSync {
				fs.Fsync(fs.Root())
			}
			if a.wbSnap != nil {
				t.Fatalf("dirSync %v seed %d: a snapshot before the wakeup", dirSync, seed)
			}
			now = int64(w - 500*time.Millisecond)
			fs.WriteAt(a, bytes.Repeat([]byte{'n'}, 4096), 8192)
			now = int64(w + p.mapCommit + 1)
			fs.WriteAt(a, nil, 0) // the landing
			if string(a.dur) != full {
				t.Fatalf("dirSync %v seed %d: %d bytes durable after the landing, want the wakeup's %d", dirSync, seed, len(a.dur), len(full))
			}
			fs.Crash()
			f, e := fs.Lookup(fs.Root(), "b")
			if e != OK {
				t.Fatalf("dirSync %v seed %d: b %v after a crash", dirSync, seed, e)
			}
			got := make([]byte, 1<<16)
			k, _ := fs.ReadAt(f, got, 0)
			if string(got[:k]) != full {
				t.Fatalf("dirSync %v seed %d: a crash after the landing keeps %d bytes under b, want %d", dirSync, seed, k, len(full))
			}
		}
		if n == 0 {
			t.Fatalf("dirSync %v: no seed drew the early map-commit timer", dirSync)
		}
	}
}
