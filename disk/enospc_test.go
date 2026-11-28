package disk

import "testing"

// pg is the block size of every layout here (the default pageSize).
const pg = 4096

// enospcFile lays out file "f" for the ENOSPC table tests:
//
//   - plain: data [0,5000), so block 0 is full and block 1 partly filled
//     ([4096,5000) allocated, [5000,8192) free space inside the block);
//   - aligned: data [0,8192), two full blocks, EOF on a block boundary;
//   - holed: plain grown by a truncate to 12800, leaving hole [5000,12800),
//     of which block 2 ([8192,12288)) and block 3's part lie wholly in the
//     hole while block 1 still holds its allocated head;
//   - one: data [0,4096), one full block (the fixture's za, zb files);
//   - tail: data [0,6000), block 0 full and block 1 partly filled
//     ([4096,6000) allocated — the fixture's ta, tb files);
//   - head: data [0,1000), block 0 partly filled ([0,1000) allocated —
//     the fixture's ua, ub files).
func enospcFile(t *testing.T, fs *FS, layout string) *Inode {
	t.Helper()
	f := mustOpen(t, fs, "f", create)
	n := 5000
	switch layout {
	case "aligned":
		n = 2 * pg
	case "one":
		n = pg
	case "tail":
		n = 6000
	case "head":
		n = 1000
	}
	if _, e := fs.WriteAt(f, make([]byte, n), 0); e != OK {
		t.Fatal(e)
	}
	if layout == "holed" {
		if e := fs.Truncate(f, 12800); e != OK {
			t.Fatal(e)
		}
	}
	return f
}

// TestENOSPCBlockRules runs one row per write shape, each three ways: under
// the full state, under a picked (forced) ENOSPC on the op, and under a
// picked EIO as the control that proves the op reaches the device and only
// ENOSPC is suppressed (grounding D10: ext4 and XFS fail with ENOSPC only
// writes that allocate a block; a growing truncate allocates none, D9).
func TestENOSPCBlockRules(t *testing.T) {
	wr := func(off int64, p []byte) func(*FS, *Inode) (int, Errno) {
		return func(fs *FS, f *Inode) (int, Errno) { return fs.WriteAt(f, p, off) }
	}
	tr := func(size int64) func(*FS, *Inode) (int, Errno) {
		return func(fs *FS, f *Inode) (int, Errno) { return 0, fs.Truncate(f, size) }
	}
	al := func(off, n int64) func(*FS, *Inode) (int, Errno) {
		return func(fs *FS, f *Inode) (int, Errno) { return 0, fs.Allocate(f, off, n) }
	}
	// pat is a patterned buffer (byte i is i%256), so a landed prefix is
	// visible in a read-back.
	pat := func(n int) []byte {
		b := make([]byte, n)
		for i := range b {
			b[i] = byte(i)
		}
		return b
	}
	// sizeIs checks the file's size after the op (a landed prefix grew it).
	sizeIs := func(want int64) func(*testing.T, *FS, *Inode) {
		return func(t *testing.T, fs *FS, f *Inode) {
			t.Helper()
			if fs.Size(f) != want {
				t.Fatalf("size %d, want %d", fs.Size(f), want)
			}
		}
	}
	// The unaligned row's landed bytes under full: [1000,4096) holds the
	// buffer's first 3096 bytes (the rest of block 0) and nothing past it.
	unalFull := func(t *testing.T, fs *FS, f *Inode) {
		t.Helper()
		if fs.Size(f) != pg {
			t.Fatalf("size %d, want %d: bytes [1000,4096) landed", fs.Size(f), pg)
		}
		got := make([]byte, pg-1000)
		if n, e := fs.ReadAt(f, got, 1000); n != len(got) || e != OK {
			t.Fatalf("read back: %d %v", n, e)
		}
		if string(got) != string(pat(4 * pg)[:pg-1000]) {
			t.Fatal("the landed bytes are not the write's prefix")
		}
	}
	// The unaligned row's injected prefix varies with the draw: it is
	// max(3096, the draw rounded down to a block boundary of offset 1000),
	// so one of 3096, 7192, 11288, 15384 — never the raw draw.
	unalInj := func(n int) bool { return n >= 3096 && (n-3096)%pg == 0 && n < 4*pg }
	// The fixture rows (probes/linux/testdata/d10-{ext4,xfs}.json,
	// variants spc_zerolen, spc_tail and spc_unaligned, merged with #879)
	// pin each measured shape: a zero-length write never reaches the
	// allocator, at offset 0 and at the file end (za, zb: n=0 off=0 and
	// off=4096, both w=0 err=ok, phase zero and small); a write that stays
	// inside the last partly-filled block allocates nothing (ta: n=1000
	// off=6000 of a 6000-byte file, w=1000 err=ok); a write from inside
	// that block that crosses into a new one lands the bytes up to the
	// block's end (ua: n=16384 off=1000 of a 1000-byte file, w=3096 err=ok,
	// a short success, on ext4 and XFS at phase zero). Each fixture file
	// has that one pwrite, so what a Go WriteAt loop's next call for the
	// rest returns is not measured; the sim returns (3096, ENOSPC) under
	// full, taking the rest as failing because its full state has no free
	// block.
	for _, tc := range []struct {
		name   string
		layout string
		op     func(*FS, *Inode) (int, Errno)
		full   Errno // under SetFull: the errno and the landed count
		fullL  int
		inj    Errno // under a picked ENOSPC
		injL   int
		fullCk func(*testing.T, *FS, *Inode) // extra full-arm checks (landed bytes); nil for none
		injCk  func(n int) bool              // a varying injected prefix's shape; nil: injL is exact
	}{
		{"overwrite of allocated", "plain", wr(100, []byte("0123456789")), OK, 10, OK, 10, nil, nil},
		{"zero-length write", "plain", wr(100, nil), OK, 0, OK, 0, nil, nil},
		{"append within the last block", "plain", wr(5000, []byte("0123456789")), OK, 10, OK, 10, nil, nil},
		{"append crossing into a new block", "plain", wr(5000, make([]byte, 4000)), ENOSPC, 3192, ENOSPC, 3192, sizeIs(2 * pg), nil},
		{"extend from block-aligned EOF", "aligned", wr(2*pg, []byte("0123456789")), ENOSPC, 0, ENOSPC, 0, nil, nil},
		{"hole fill", "holed", wr(2*pg, []byte("0123456789")), ENOSPC, 0, ENOSPC, 0, nil, nil},
		{"write spanning an allocated block then a hole", "holed", wr(4000, make([]byte, 5000)), ENOSPC, 4192, ENOSPC, 4192, sizeIs(12800), nil},
		{"growing truncate", "plain", tr(12800), OK, 0, OK, 0, nil, nil},
		{"shrinking truncate", "plain", tr(100), OK, 0, OK, 0, nil, nil},
		{"allocate over a hole", "holed", al(2*pg, 100), ENOSPC, 0, ENOSPC, 0, nil, nil},
		{"zero-length write at offset 0", "one", wr(0, nil), OK, 0, OK, 0, nil, nil},
		{"zero-length write at the file end", "one", wr(int64(pg), nil), OK, 0, OK, 0, nil, nil},
		{"append inside the last partly-filled block (spc_tail)", "tail", wr(6000, pat(1000)), OK, 1000, OK, 1000, sizeIs(7000), nil},
		{"unaligned write crossing out of the last block (spc_unaligned)", "head", wr(1000, pat(4*pg)), ENOSPC, 3096, ENOSPC, -1, unalFull, unalInj},
	} {
		// Under full: the state check fails the allocating ops before any
		// draw, landing the bytes before the first block that needs space;
		// the rest succeed.
		t.Run(tc.name+" full", func(t *testing.T) {
			fs := newFS(Mode{}, 1)
			f := enospcFile(t, fs, tc.layout)
			fs.SetFull(true)
			n, e := tc.op(fs, f)
			if e != tc.full || n != tc.fullL {
				t.Fatalf("got %d %v, want %d %v", n, e, tc.fullL, tc.full)
			}
			if tc.fullCk != nil {
				tc.fullCk(t, fs, f)
			}
			if tc.full == ENOSPC {
				if fs.Stats.ENOSPCs != 0 || fs.Stats.StateErrs != 1 {
					t.Fatalf("stats %+v", fs.Stats)
				}
				if _, ok := fs.TakeLastOp(); ok {
					t.Fatal("a state error left an injected fault")
				}
			}
		})
		// A forced ENOSPC: kept (with the block-rounded prefix) where the op
		// allocates, dropped to OK where it does not, counted and recorded
		// only when kept. Three seeds, so the prefix's pinned value is not
		// one draw's luck; a prefix that varies with the draw runs twelve
		// and pins its shape.
		t.Run(tc.name+" enospc", func(t *testing.T) {
			seeds := uint64(3)
			if tc.injCk != nil {
				seeds = 12
			}
			for seed := uint64(1); seed <= seeds; seed++ {
				fs := newFS(Mode{}, seed)
				f := enospcFile(t, fs, tc.layout)
				fs.SetPicks(map[int]Errno{fs.Ops(): ENOSPC})
				n, e := tc.op(fs, f)
				if tc.injCk != nil {
					if e != tc.inj || !tc.injCk(n) {
						t.Fatalf("seed %d: got %d %v, want %v with a prefix past the allocated bytes ending at a block boundary", seed, n, e, tc.inj)
					}
				} else if e != tc.inj || n != tc.injL {
					t.Fatalf("seed %d: got %d %v, want %d %v", seed, n, e, tc.injL, tc.inj)
				}
				want := tc.inj == ENOSPC
				if (fs.Stats.ENOSPCs == 1) != want {
					t.Fatalf("seed %d: stats %+v (kept %v)", seed, fs.Stats, want)
				}
				if _, ok := fs.TakeLastOp(); ok != want {
					t.Fatalf("seed %d: TakeLastOp ok=%v, want %v", seed, ok, want)
				}
			}
		})
		// EIO control: the same op under a forced EIO fails with EIO and
		// lands nothing, counted as injected, whatever it allocates.
		t.Run(tc.name+" eio", func(t *testing.T) {
			fs := newFS(Mode{}, 1)
			f := enospcFile(t, fs, tc.layout)
			fs.SetPicks(map[int]Errno{fs.Ops(): EIO})
			n, e := tc.op(fs, f)
			if e != EIO || n != 0 {
				t.Fatalf("got %d %v, want 0 EIO", n, e)
			}
			if fs.Stats.EIOs != 1 {
				t.Fatalf("stats %+v", fs.Stats)
			}
			if op, ok := fs.TakeLastOp(); !ok || op != fs.Ops()-1 {
				t.Fatalf("TakeLastOp = %d, %v", op, ok)
			}
		})
	}
}

// A zero-length write reaches neither the journal nor the allocator, so it
// takes no state error but a shutdown (writeErr's first rule): not even a
// read-only filesystem fails it. The other state errors land nothing: only
// the full disk's ENOSPC carries a landed prefix.
func TestZeroWriteStates(t *testing.T) {
	fs := newFS(Mode{}, 1)
	f := enospcFile(t, fs, "plain")
	fs.SetReadonly(true)
	if n, e := fs.WriteAt(f, nil, 100); n != 0 || e != OK {
		t.Fatalf("zero-length write on a read-only filesystem: %d %v", n, e)
	}
	if n, e := fs.WriteAt(f, []byte("x"), 100); n != 0 || e != EROFS {
		t.Fatalf("one-byte write on a read-only filesystem: %d %v", n, e)
	}
	// An allocating write (block 2) whose allocated prefix ([5000,8192))
	// would land under a full disk: read-only is checked before any byte is
	// taken, so nothing lands.
	if n, e := fs.WriteAt(f, make([]byte, 4000), 5000); n != 0 || e != EROFS {
		t.Fatalf("allocating write on a read-only filesystem: %d %v", n, e)
	}
	if fs.Size(f) != 5000 {
		t.Fatalf("size %d, want 5000", fs.Size(f))
	}
	fs.SetReadonly(false)
	fs.SetShutdown(true)
	if n, e := fs.WriteAt(f, make([]byte, 4000), 5000); n != 0 || e != EIO {
		t.Fatalf("allocating write on a shut-down filesystem: %d %v", n, e)
	}
	if fs.Size(f) != 5000 {
		t.Fatalf("size %d, want 5000", fs.Size(f))
	}
}

// Allocate's ENOSPC coin keeps the byte rule (extendsOrHole): an Allocate
// that extends the file inside its last allocated block tosses it (R5: the
// coin stays where it always was) although the block rule suppresses its
// outcome. The absolute count is pinned against a rate-free sibling: one
// Float64 more, nothing else.
func TestAllocateDrawKept(t *testing.T) {
	a, b := newFS(Mode{ENOSPCProb: 1}, 3), newFS(Mode{}, 3)
	f := enospcFileOK(t, a, "plain")
	if e := a.Allocate(f, 5000, 100); e != OK {
		t.Fatalf("allocate inside the last allocated block: %v", e)
	}
	if a.Stats.ENOSPCs != 0 || a.Size(f) != 5100 {
		t.Fatalf("stats %+v size %d", a.Stats, a.Size(f))
	}
	g := enospcFile(t, b, "plain")
	if e := b.Allocate(g, 5000, 100); e != OK {
		t.Fatalf("sibling: %v", e)
	}
	b.Rng().Float64() // the coin a tossed; nothing else drew
	if a.Rng().Uint64() != b.Rng().Uint64() {
		t.Fatal("the Allocate coin was not tossed exactly once")
	}
}

// The mirror of TestAllocateDrawKept: an Allocate wholly over allocated
// bytes ([0,100) of "plain"), which neither extends the file nor covers a
// hole, tosses no coin with the rate at 1 (R5: on main it drew nothing), so
// the stream matches a rate-free sibling's.
func TestAllocateNoDrawOverAllocated(t *testing.T) {
	a, b := newFS(Mode{ENOSPCProb: 1}, 3), newFS(Mode{}, 3)
	f := enospcFileOK(t, a, "plain")
	if e := a.Allocate(f, 0, 100); e != OK {
		t.Fatalf("allocate over allocated bytes: %v", e)
	}
	if a.Stats.ENOSPCs != 0 || a.Size(f) != 5000 {
		t.Fatalf("stats %+v size %d", a.Stats, a.Size(f))
	}
	g := enospcFile(t, b, "plain")
	if e := b.Allocate(g, 0, 100); e != OK {
		t.Fatalf("sibling: %v", e)
	}
	if a.Rng().Uint64() != b.Rng().Uint64() {
		t.Fatal("an Allocate over allocated bytes drew from the source")
	}
}

// A Hook that forces ENOSPC is suppressed like a pick: the op returns OK,
// no fault is recorded and nothing is counted.
func TestENOSPCHookSuppressed(t *testing.T) {
	fs := newFS(Mode{}, 1)
	f := enospcFile(t, fs, "plain")
	calls := 0
	fs.Hook = func(drawn Errno, canEIO, canSpace bool) Errno {
		calls++
		if e := drawn; e != OK {
			return e
		}
		return ENOSPC // force it whatever the op allocated
	}
	if n, e := fs.WriteAt(f, []byte("overwrite"), 100); n != 9 || e != OK {
		t.Fatalf("overwrite under a forcing Hook: %d %v", n, e)
	}
	if calls != 1 {
		t.Fatalf("Hook calls %d", calls)
	}
	if fs.Stats.ENOSPCs != 0 || fs.Stats.EIOs != 0 {
		t.Fatalf("stats %+v", fs.Stats)
	}
	if _, ok := fs.TakeLastOp(); ok {
		t.Fatal("a suppressed Hook ENOSPC left a fault")
	}
	if e := fs.Truncate(f, 12800); e != OK {
		t.Fatalf("growing truncate under a forcing Hook: %v", e)
	}
	if calls != 2 {
		t.Fatalf("Hook calls %d", calls)
	}
}

// The prefix of an ENOSPC'd write is block-rounded and never reaches the
// write's end; it can be 0 only when the first byte needs space, and past
// the first allocating block it ends at a block boundary of the offset.
func TestENOSPCPrefix(t *testing.T) {
	fs := newFS(Mode{ENOSPCProb: 1}, 7)
	f := mustOpenOK(fs)
	// 16384 bytes at a block-aligned offset, 4 blocks: the rounded prefix
	// takes each of 0, 4096, 8192, 12288 over the draws (the fixture's
	// shape: 2 free blocks land 8192 of 16384).
	seen := map[int]bool{}
	for i := 0; i < 200; i++ {
		buf := make([]byte, 4*pg)
		off := int64(i+1) * 4 * pg // a fresh aligned offset every time
		n, e := fs.WriteAt(f, buf, off)
		if e != ENOSPC {
			t.Fatalf("write %d: %v", i, e)
		}
		if n%pg != 0 || n < 0 || n >= len(buf) {
			t.Fatalf("write %d: landed %d, want a block boundary below %d", i, n, len(buf))
		}
		seen[n] = true
	}
	for _, want := range []int{0, pg, 2 * pg, 3 * pg} {
		if !seen[want] {
			t.Fatalf("prefix %d never landed: %v", want, seen)
		}
	}
	// From an offset inside an allocated block, the bytes up to the first
	// block that needs space always land, whatever the draw.
	for i := 0; i < 50; i++ {
		g := newFS(Mode{ENOSPCProb: 1}, uint64(11+i))
		h := enospcFileOK(t, g, "plain")
		n, e := g.WriteAt(h, make([]byte, 4000), 5000)
		if e != ENOSPC || n != 3192 { // [5000,8192): the last allocated block's end
			t.Fatalf("write %d: %d %v, want 3192 ENOSPC", i, n, e)
		}
		if g.Size(h) != 2*pg {
			t.Fatalf("write %d: size %d", i, g.Size(h))
		}
	}
}

// enospcFileOK is enospcFile on a disk whose injected-error rates are
// already on: the setup runs with them forced off (mustOpenOK), so the
// layout is built whatever the rates draw.
func enospcFileOK(t *testing.T, fs *FS, layout string) *Inode {
	t.Helper()
	m := fs.mode
	fs.mode.EIOProb, fs.mode.ENOSPCProb = 0, 0
	f := enospcFile(t, fs, layout)
	fs.mode = m
	return f
}
