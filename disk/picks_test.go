package disk

import (
	"testing"
)

// pickWriteLen is the length pickOps writes: two blocks, so every write
// allocates and can take ENOSPC (an overwrite or an append inside the last
// partly-filled block cannot).
const pickWriteLen = 8192

// pickOps runs a fixed sequence of n write+fsync pairs on file f (ops 2i
// and 2i+1) and returns each op's errno and each write's landed count. Each
// write spans two fresh blocks, so the outcomes depend only on the draws
// (and picks), not on the file's state.
func pickOps(fs *FS, f *Inode, n int) (errs []Errno, landed []int) {
	buf := make([]byte, pickWriteLen)
	for i := 0; i < n; i++ {
		c, e := fs.WriteAt(f, buf, int64(i)*pickWriteLen)
		errs, landed = append(errs, e), append(landed, c)
		_, e = fs.Sync(f)
		errs, landed = append(errs, e), append(landed, 0)
	}
	return errs, landed
}

// pickFS is a disk with high EIO and ENOSPC rates and one open file; its
// first eligible op is the fixture's op 0 (the open is op 0 of the disk,
// so the file ops start at 1).
func pickFS(t *testing.T, seed uint64, picks map[int]Errno) (*FS, *Inode) {
	t.Helper()
	fs := newFS(Mode{EIOProb: 0.2, ENOSPCProb: 0.2}, seed)
	fs.SetPicks(picks)
	for {
		// retry the create until it succeeds: a failed create is an op too
		if f, e := fs.Open(fs.Root(), "f", create); e == OK {
			return fs, f
		}
	}
}

// firstDrawn finds, over seeds 1.., a run whose sequence has an op (after the
// first two) that drew want; it returns the seed and the op's disk ordinal.
func firstDrawn(t *testing.T, want Errno) (seed uint64, op int, base []Errno, baseLanded []int, baseNext uint64, f0 int) {
	t.Helper()
	for seed = 1; seed < 200; seed++ {
		fs, f := pickFS(t, seed, nil)
		f0 = fs.Ops()
		errs, landed := pickOps(fs, f, 40)
		for i := 2; i < len(errs); i++ {
			if errs[i] == want {
				return seed, f0 + i, errs, landed, fs.Rng().Uint64(), f0
			}
		}
	}
	t.Fatalf("no seed draws %v", want)
	return
}

// Suppressing op k turns only op k into OK: every later op of the disk
// gets the outcome (and a write the landed count) it had without the pick,
// and the disk's stream ends where it ended, for a drawn EIO and for a
// drawn ENOSPC (whose landed-prefix draw is taken either way).
func TestPickSuppressKeepsLaterDraws(t *testing.T) {
	for _, want := range []Errno{EIO, ENOSPC} {
		seed, op, base, baseLanded, baseNext, f0 := firstDrawn(t, want)
		fs, f := pickFS(t, seed, map[int]Errno{op: OK})
		if fs.Ops() != f0 {
			t.Fatalf("%v: the pick changed the ops before it (%d != %d)", want, fs.Ops(), f0)
		}
		errs, landed := pickOps(fs, f, 40)
		for i := range errs {
			wantE, wantC := base[i], baseLanded[i]
			if f0+i == op {
				wantE = OK
				wantC = pickWriteLen
				if i%2 == 1 {
					wantC = 0
				}
			}
			if errs[i] != wantE || landed[i] != wantC {
				t.Fatalf("%v seed %d pick %d: op %d = %v/%d, want %v/%d (unpicked %v)", want, seed, op, f0+i, errs[i], landed[i], wantE, wantC, base)
			}
		}
		if next := fs.Rng().Uint64(); next != baseNext {
			t.Fatalf("%v seed %d: suppressing op %d moved the disk's stream", want, seed, op)
		}
		ref, rf := pickFS(t, seed, nil)
		pickOps(ref, rf, 40)
		if got, all := fs.Stats.EIOs+fs.Stats.ENOSPCs, ref.Stats.EIOs+ref.Stats.ENOSPCs; got != all-1 {
			t.Fatalf("%v: %d faults, want one less than %d", want, got, all)
		}
	}
}

// Forcing works at zero rates: the counter moves on every eligible op even
// when nothing is drawn, a forced EIO makes no draw (the stream stays the
// sibling's), a forced ENOSPC on a write that allocates lands a prefix, and
// ENOSPC on an op that cannot take it (an fsync, an overwrite) is dropped
// with no draw.
func TestPickForceAtZeroRates(t *testing.T) {
	a, b := newFS(Mode{}, 3), newFS(Mode{}, 3)
	a.SetPicks(map[int]Errno{2: EIO, 3: ENOSPC, 4: ENOSPC})
	fa := mustOpen(t, a, "f", create) // op 0
	fb := mustOpen(t, b, "f", create)
	var got []Errno
	for i := 0; i < 2; i++ {
		_, e := a.WriteAt(fa, []byte("abcd"), 0) // ops 1, 3
		got = append(got, e)
		_, e = a.Sync(fa) // ops 2, 4: Sync cannot take ENOSPC
		got = append(got, e)
		b.WriteAt(fb, []byte("abcd"), 0)
		b.Sync(fb)
	}
	// Op 3's force is dropped (the write overwrites allocated bytes, so it
	// allocates no block), like op 4's (a Sync).
	want := []Errno{OK, EIO, OK, OK}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ops 1..4 = %v, want %v", got, want)
		}
	}
	if a.Ops() != 5 || b.Ops() != 5 {
		t.Fatalf("ops counted %d/%d, want 5", a.Ops(), b.Ops())
	}
	// A forced EIO on an uncached read (power loss empties the page cache).
	c := newFS(Mode{}, 3)
	c.Preload("p", []byte("data"), false)
	c.Crash()
	c.SetPicks(map[int]Errno{0: EIO})
	pc, _ := c.Lookup(c.Root(), "p")
	if _, e := c.ReadAt(pc, make([]byte, 4), 0); e != EIO {
		t.Fatalf("forced read EIO: %v", e)
	}
	if op, ok := c.TakeLastOp(); !ok || op != 0 {
		t.Fatalf("TakeLastOp = %d, %v; want 0", op, ok)
	}
	if _, ok := c.TakeLastOp(); ok {
		t.Fatal("TakeLastOp twice")
	}
	if a.Stats.EIOs != 1 || a.Stats.ENOSPCs != 0 {
		t.Fatalf("stats %+v", a.Stats)
	}
	// The dropped forces drew nothing: a and b drew nothing at all so far.
	if a.Rng().Uint64() != b.Rng().Uint64() {
		t.Fatal("a dropped ENOSPC force drew")
	}
	// A forced ENOSPC on a write that allocates (a fresh block) is kept and
	// takes exactly one prefix draw; nothing else drew, so a is one IntN
	// ahead of b.
	a.SetPicks(map[int]Errno{5: ENOSPC})
	if _, e := a.WriteAt(fa, []byte("wxyz"), 8192); e != ENOSPC {
		t.Fatalf("forced ENOSPC on an allocating write: %v", e)
	}
	if a.Stats.ENOSPCs != 1 {
		t.Fatalf("stats %+v", a.Stats)
	}
	b.Rng().IntN(4)
	if a.Rng().Uint64() != b.Rng().Uint64() {
		t.Fatal("forcing drew more than the ENOSPC prefix")
	}
}

// A forced EIO on a cached read and a forced ENOSPC on a read are dropped,
// as a Hook result the op cannot take is; the ordinal still advances.
func TestPickDroppedOnReads(t *testing.T) {
	fs := newFS(Mode{}, 1)
	f := mustOpen(t, fs, "f", create) // op 0
	fs.WriteAt(f, []byte("abcd"), 0)  // op 1: now cached
	fs.SetPicks(map[int]Errno{2: EIO, 3: ENOSPC})
	for op := 2; op <= 3; op++ {
		if _, e := fs.ReadAt(f, make([]byte, 4), 0); e != OK {
			t.Fatalf("op %d: %v", op, e)
		}
	}
	if fs.Ops() != 4 {
		t.Fatalf("ops %d, want 4", fs.Ops())
	}
	if _, ok := fs.TakeLastOp(); ok {
		t.Fatal("a dropped pick reported as injected")
	}
}

// Hook sees the picked outcome (so host.Arm records the fault the op
// really returned), and a state error leaves no op to take.
func TestPickBeforeHook(t *testing.T) {
	fs := newFS(Mode{}, 1)
	fs.SetPicks(map[int]Errno{1: EIO})
	var seen []Errno
	fs.Hook = func(drawn Errno, canEIO, canSpace bool) Errno {
		seen = append(seen, drawn)
		return drawn
	}
	f := mustOpen(t, fs, "f", create)
	if _, e := fs.WriteAt(f, []byte("x"), 0); e != EIO {
		t.Fatalf("picked write: %v", e)
	}
	if len(seen) != 2 || seen[0] != OK || seen[1] != EIO {
		t.Fatalf("Hook saw %v, want [OK EIO]", seen)
	}
	fs.TakeLastOp()
	fs.SetFull(true)
	if _, e := fs.WriteAt(f, []byte("y"), 1); e != ENOSPC {
		t.Fatalf("full disk: %v", e)
	}
	if _, ok := fs.TakeLastOp(); ok {
		t.Fatal("a state error reported as an injected fault")
	}
}

// A clone carries the counter and the picks, so a forked run keeps the
// ordinals of its prefix.
func TestPickClone(t *testing.T) {
	fs := newFS(Mode{}, 1)
	fs.SetPicks(map[int]Errno{2: EIO})
	f := mustOpen(t, fs, "f", create)
	fs.WriteAt(f, []byte("x"), 0)
	c, in := fs.Clone(fs.Rng())
	if c.Ops() != 2 {
		t.Fatalf("clone ops %d", c.Ops())
	}
	if _, e := c.WriteAt(in(f), []byte("x"), 0); e != EIO {
		t.Fatalf("clone lost the pick: %v", e)
	}
}
