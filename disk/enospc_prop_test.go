package disk

import (
	"math/rand/v2"
	"testing"
)

// allocBlocks is the brute-force oracle of the block rule: for each block
// of an n-block window it reports whether the block holds at least one
// allocated byte. A byte is allocated when it is below the file's data
// length and in none of its holes; both are read from the inode's own
// state, byte by byte, sharing no code with needsSpace or firstUnalloc.
func allocBlocks(in *Inode, bs int64, n int64) []bool {
	out := make([]bool, n)
	for i := int64(0); i < int64(len(in.data)) && i < n*bs; i++ {
		hole := false
		for _, h := range in.holes {
			if h[0] <= i && i < h[1] {
				hole = true
				break
			}
		}
		if !hole {
			out[i/bs] = true
		}
	}
	return out
}

// oracleFirst is the start of the first block overlapping [from, to) with
// no allocated byte, or -1 when there is none (to <= from: none).
func oracleFirst(alloc []bool, bs, from, to int64) int64 {
	if to <= from {
		return -1 // a zero-length write touches no block
	}
	for b := from / bs; b*bs < to; b++ {
		if b >= int64(len(alloc)) || !alloc[b] {
			return b * bs
		}
	}
	return -1
}

// TestNeedsSpaceOracle (R2, the block rule): over generated files with
// holes at the start, in the middle and at the end, needsSpace, firstUnalloc
// and writeErr under the full state agree with the per-block oracle for
// writes starting and ending on and off block edges, len 0 included; and
// WriteAt under full lands exactly the bytes before the oracle's first
// unallocated block. The layouts are built through the FS's own ops
// (writes past the end and growing truncates make the holes), so the holes
// have the shapes the code makes. A coverage check makes sure the interior
// holes decide some of the cases, so the property is not carried by the
// past-the-end branch alone.
func TestNeedsSpaceOracle(t *testing.T) {
	r := rand.New(rand.NewPCG(880, 4))
	// edge is an offset near a block edge: on it, one before or one after,
	// or anywhere in the block.
	edge := func(bs, b int64) int64 {
		switch r.IntN(4) {
		case 0:
			return b * bs
		case 1:
			return max(b*bs-1, 0)
		case 2:
			return b*bs + 1
		}
		return b*bs + r.Int64N(bs)
	}
	var interior, tail, head, cases int
	for _, ps := range []int{0, 1024} { // the default 4096 block and a small one
		for trial := 0; trial < 300; trial++ {
			fs := newFS(Mode{PageSize: ps}, 1)
			bs := fs.pageSize()
			f := mustOpen(t, fs, "f", create)
			layout := trial
			if trial == 0 {
				// The review's case: one block, then 1 byte at block 3,
				// leaving the interior hole [bs, 3*bs).
				if _, e := fs.WriteAt(f, make([]byte, bs), 0); e != OK {
					t.Fatal(e)
				}
				if _, e := fs.WriteAt(f, []byte{1}, 3*bs); e != OK {
					t.Fatal(e)
				}
			}
			for k := r.IntN(6); trial > 0 && k >= 0; k-- {
				switch r.IntN(5) {
				case 0, 1, 2: // a write, often past the end (a hole before it)
					off := edge(bs, r.Int64N(8))
					n := []int64{1, bs - 1, bs, bs + 1, r.Int64N(3 * bs)}[r.IntN(5)]
					if _, e := fs.WriteAt(f, make([]byte, n), off); e != OK {
						t.Fatalf("layout %d: write %d at %d: %v", layout, n, off, e)
					}
				case 3: // a growing or shrinking truncate (a tail hole, or none)
					if e := fs.Truncate(f, edge(bs, r.Int64N(9))); e != OK {
						t.Fatalf("layout %d: truncate: %v", layout, e)
					}
				case 4: // a hole at the start: grow an empty file, then write past it
					if fs.Size(f) == 0 {
						if e := fs.Truncate(f, edge(bs, 1+r.Int64N(3))); e != OK {
							t.Fatal(e)
						}
					}
				}
			}
			const window = 16
			alloc := allocBlocks(f, bs, window)
			size := fs.Size(f)
			for q := 0; q < 60; q++ {
				from := edge(bs, r.Int64N(window-3))
				var to int64
				switch r.IntN(4) {
				case 0:
					to = from // len 0
				case 1:
					to = edge(bs, from/bs+r.Int64N(3)) // ends on or off an edge
				default:
					to = from + 1 + r.Int64N(3*bs)
				}
				to = max(to, from)
				first := oracleFirst(alloc, bs, from, to)
				want := first >= 0
				cases++
				if want && first < size {
					// decided by a hole below the file's end: at the start,
					// in the middle (an allocated block follows) or the tail
					later := false
					for b := first/bs + 1; b < window; b++ {
						later = later || alloc[b]
					}
					switch {
					case first == 0 && later:
						head++
					case later:
						interior++
					default:
						tail++
					}
				}
				if got := fs.needsSpace(f, from, to); got != want {
					t.Fatalf("page %d layout %d: needsSpace(%d, %d) = %v, oracle %v (size %d, data %d, holes %v, alloc %v)",
						bs, layout, from, to, got, want, size, len(f.data), f.holes, alloc)
				}
				if to > from {
					if got := f.firstUnalloc(bs, from, to); got != first {
						t.Fatalf("page %d layout %d: firstUnalloc(%d, %d) = %d, oracle %d (holes %v, alloc %v)",
							bs, layout, from, to, got, first, f.holes, alloc)
					}
				}
				fs.SetFull(true)
				wantE := OK
				if want {
					wantE = ENOSPC
				}
				if e := fs.writeErr(f, from, int(to-from)); e != wantE {
					t.Fatalf("page %d layout %d: writeErr(%d, len %d) under full = %v, oracle %v (holes %v)",
						bs, layout, from, to-from, e, wantE, f.holes)
				}
				fs.SetFull(false)
				if q%6 == 0 && to > from {
					// WriteAt under full, on a clone: (k, ENOSPC) with k the bytes
					// before the oracle's first unallocated block, or all of it.
					c, m := fs.Clone(rand.New(rand.NewPCG(1, 1)))
					g := m(f)
					c.SetFull(true)
					n, e := c.WriteAt(g, make([]byte, to-from), from)
					wantN := int(to - from)
					if want {
						wantN = int(max(first-from, 0))
					}
					if e != wantE || n != wantN {
						t.Fatalf("page %d layout %d: full WriteAt(%d, len %d) = %d %v, oracle %d %v (holes %v)",
							bs, layout, from, to-from, n, e, wantN, wantE, f.holes)
					}
				}
			}
		}
	}
	// Coverage: the generated cases reach holes at the start, in the
	// middle and at the end of a file, each deciding a needs-space case.
	if interior < 50 || head < 20 || tail < 20 {
		t.Fatalf("coverage: interior %d, head %d, tail %d of %d cases", interior, head, tail, cases)
	}
}
