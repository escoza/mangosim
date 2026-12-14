package disk

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"
)

// The written-block guard of the commit floor (Inode.wDur, commitFloor;
// row D16), round 2 of its review: ext4's delalloc write-end raises
// i_disksize only when the append ends in a block that is mapped and
// written (ext4_da_should_update_i_disksize: !buffer_mapped, buffer_delay
// and buffer_unwritten all return 0), and only for a write that ends past
// i_size. Each case below is one of the review's sequences, its want the
// ext4 outcome by that reading; "lax" marks a case where ext4's outcome is
// not certain and the model keeps the old size.

// floorTail names file content got against durable size s: st(s) for
// the old size, zt(n) for a longer file whose bytes past s are zeros, and
// "<n>?" for anything else.
func floorTail(got []byte, s int64) string {
	switch {
	case int64(len(got)) == s:
		return st(s)
	case int64(len(got)) > s && bytes.Count(got[s:], []byte{0}) == len(got)-int(s):
		return zt(int64(len(got)))
	}
	return fmt.Sprintf("%d?", len(got))
}

// floorCase is one sequence: prep builds it on seed up to the final crash
// and returns the disk, its clock and the file's name then, or a nil disk
// to skip the seed (a state the sequence needs was not reached).
type floorCase struct {
	name string                                                         // what the sequence is
	s    int64                                                          // the file's durable size before the append
	want string                                                         // the only state allowed after the final crash
	prep func(t *testing.T, seed uint64) (fs *FS, now *int64, f string) // the sequence; nil fs = skip the seed
}

// runFloorCases runs each case on 50 seeds, a plain crash 1 s after prep,
// and fails unless every judged seed leaves c.want and at least one was judged.
func runFloorCases(t *testing.T, cases []floorCase) {
	t.Helper()
	runFloorCasesN(t, 50, cases)
}

// runFloorCasesN is runFloorCases on seeds seeds.
func runFloorCasesN(t *testing.T, seeds uint64, cases []floorCase) {
	t.Helper()
	for _, c := range cases {
		seen := map[string]int{}
		for seed := uint64(0); seed < seeds; seed++ {
			fs, now, f := c.prep(t, seed)
			if fs == nil {
				continue
			}
			*now += int64(time.Second)
			fs.Crash()
			seen[floorTail([]byte(fs.Dump()[f]), c.s)]++
		}
		if len(seen) == 0 {
			t.Fatalf("%s: no seed judged", c.name)
		}
		wantStates(t, c.name, seen, c.want)
	}
}

// openA creates file a on a plain ext4 disk at 100 s (floorPlain).
func openA(t *testing.T, seed uint64) (*FS, *int64, *Inode) {
	fs, now := floorPlain(seed)
	return fs, now, mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
}

// appendCommit appends [s, e) of data to a and commits it by another
// file's fsync (a carrying commit).
func appendCommit(t *testing.T, fs *FS, a *Inode, data []byte, s, e int64) {
	fs.WriteAt(a, data[s:e], s)
	fsyncOther(t, fs, "g")
}

// Claim 1: a hole or an unwritten extent below a written higher block that
// a shrink cut off: the durable end's block is not written (a hole is not
// buffer_mapped, an unwritten extent is buffer_unwritten), so ext4 keeps
// 3000. A written block below the cut keeps its floor (ext4_block_truncate_page
// leaves the block mapped).
func TestCommitFloorShrunkBelowWrite(t *testing.T) {
	data := pageEndData(8192)
	shrunk := func(alloc, written, crash bool) func(t *testing.T, seed uint64) (*FS, *int64, string) {
		return func(t *testing.T, seed uint64) (*FS, *int64, string) {
			fs, now, a := openA(t, seed)
			if alloc {
				fs.Allocate(a, 0, 8192)
			}
			if written {
				fs.WriteAt(a, data[:5000], 0)
			} else {
				fs.WriteAt(a, data[4096:4196], 4096)
			}
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			fs.Truncate(a, 3000)
			fs.Fsync(a)
			if crash {
				*now += int64(time.Second)
				fs.Crash()
				a = mustOpen(t, fs, "a", OpenFlags{Write: true})
			}
			appendCommit(t, fs, a, data, 3000, 4096)
			return fs, now, "a"
		}
	}
	runFloorCases(t, []floorCase{
		{"hole below a shrunk write", 3000, st(3000), shrunk(false, false, false)},
		{"hole below a shrunk write, power loss", 3000, st(3000), shrunk(false, false, true)},
		{"unwritten extent below a shrunk write", 3000, st(3000), shrunk(true, false, false)},
		{"unwritten extent below a shrunk write, power loss", 3000, st(3000), shrunk(true, false, true)},
		{"written block below the cut", 3000, zt(4096), shrunk(false, true, false)},
		{"written block below the cut, power loss", 3000, zt(4096), shrunk(false, true, true)},
	})
}

// Claim 2: the gap [3000,4096) is a hole when the commit closes (the
// append [4096,5000) ends in an unmapped block, so ext4's i_disksize stays
// 3000), and a write filling it afterwards ends below i_size (no raise) with
// no commit after it: ext4 keeps 3000.
func TestCommitFloorFilledAfterCommit(t *testing.T) {
	data := pageEndData(8192)
	// durable3000 is a, durable at [0,3000), then the writes w in order
	// and, after the one at index commitAt, another file's fsync.
	durable3000 := func(commitAt int, w ...[2]int64) func(t *testing.T, seed uint64) (*FS, *int64, string) {
		return func(t *testing.T, seed uint64) (*FS, *int64, string) {
			fs, now, a := openA(t, seed)
			fs.WriteAt(a, data[:3000], 0)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			for i, x := range w {
				fs.WriteAt(a, data[x[0]:x[1]], x[0])
				if i == commitAt {
					fsyncOther(t, fs, "g")
				}
			}
			return fs, now, "a"
		}
	}
	runFloorCases(t, []floorCase{
		{"gap filled after the commit", 3000, st(3000), durable3000(0, [2]int64{4096, 5000}, [2]int64{3000, 4096})},
		// Siblings: the gap filled before the commit (the filling write ends
		// below i_size, so it raises nothing), a write into the mapped block
		// below i_size, and two appends in an unmapped block.
		{"gap filled before the commit", 3000, st(3000), durable3000(1, [2]int64{4096, 5000}, [2]int64{3000, 4096})},
		{"a write below i_size into the mapped block", 3000, st(3000), durable3000(1, [2]int64{5000, 6000}, [2]int64{3200, 3300})},
		{"two appends in an unmapped block", 3000, st(3000), durable3000(1, [2]int64{4096, 4200}, [2]int64{4200, 4300})},
		{"an append ending in the mapped block, then a gap", 3000, zt(3500), durable3000(1, [2]int64{3000, 3500}, [2]int64{5000, 6000})},
		{"one write across the block end", 3000, zt(4096), durable3000(0, [2]int64{3000, 5000})},
	})
}

// Claim 3: a write that never reached disk does not make a block written:
// one made after the flusher wakeup's snapshot (Inode.wbSnap) that the map
// landing leaves dirty and a power loss drops, and one a failed fsync
// dropped (FsyncErrLinux) before a retry. Lax: whether ext4 converts the
// unwritten extent of a failed bio is not probed, so the model keeps 3000.
func TestCommitFloorUnpersistedWrite(t *testing.T) {
	data := pageEndData(8192)
	runFloorCases(t, []floorCase{
		{"write after the wakeup, landing, power loss", 3000, st(3000), func(t *testing.T, seed uint64) (*FS, *int64, string) {
			fs, now, a := openA(t, seed)
			fs.Fsync(fs.Root())
			fs.Truncate(a, 3000)
			*now = 106 * sec
			fs.tick()
			if !a.wbMap || a.wbSnap == nil {
				return nil, nil, ""
			}
			fs.WriteAt(a, data[:100], 0)
			*now = 110*sec + 100*int64(time.Millisecond)
			fs.tick()
			if a.wbSnap != nil {
				return nil, nil, "" // not landed yet
			}
			fs.Crash()
			a = mustOpen(t, fs, "a", OpenFlags{Write: true})
			appendCommit(t, fs, a, data, 3000, 4096)
			return fs, now, "a"
		}},
		{"write dropped by a failed fsync, retried", 3000, st(3000), func(t *testing.T, seed uint64) (*FS, *int64, string) {
			now := new(int64)
			fs, fail := failingFSSeed(Mode{FS: FSExt4, FsyncErr: FsyncErrLinux, FsyncLat: time.Millisecond}, seed)
			fs.Clock = func() int64 { return *now }
			*now = 100 * sec
			a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
			fs.Truncate(a, 3000)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			fs.WriteAt(a, data[:100], 0)
			*fail = true
			if _, e := fs.Sync(a); e != EIO {
				t.Fatalf("seed %d: fsync %v, want EIO", seed, e)
			}
			if _, e := fs.Sync(a); e != OK {
				t.Fatalf("seed %d: retried fsync %v, want OK", seed, e)
			}
			appendCommit(t, fs, a, data, 3000, 4096)
			return fs, now, "a"
		}},
	})
}

// Claim 4: data made durable by a path other than a file fsync or a
// writeback is written too: a replacing rename's flush (auto_da_alloc,
// applySnap), a preloaded file, an mmap store (Poke) then an fsync. ext4
// floors: 4096z.
func TestCommitFloorOtherDurablePaths(t *testing.T) {
	data := pageEndData(8192)
	runFloorCases(t, []floorCase{
		{"replacing rename's flush", 3000, zt(4096), func(t *testing.T, seed uint64) (*FS, *int64, string) {
			fs, now := floorPlain(seed)
			mustOpen(t, fs, "b", OpenFlags{Create: true, Write: true})
			fs.Fsync(fs.Root())
			a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
			fs.WriteAt(a, data[:3000], 0)
			fs.Rename(fs.Root(), "a", fs.Root(), "b")
			fs.Fsync(fs.Root())
			if len(a.dur) != 3000 {
				return nil, nil, "" // the rename's snapshot did not become durable
			}
			appendCommit(t, fs, a, data, 3000, 4096)
			return fs, now, "b"
		}},
		{"preloaded file", 3000, zt(4096), func(t *testing.T, seed uint64) (*FS, *int64, string) {
			fs, now := floorPlain(seed)
			fs.Preload("a", data[:3000], false)
			a := mustOpen(t, fs, "a", OpenFlags{Write: true})
			appendCommit(t, fs, a, data, 3000, 4096)
			return fs, now, "a"
		}},
		{"mmap store, fsync", 3000, zt(4096), func(t *testing.T, seed uint64) (*FS, *int64, string) {
			fs, now, a := openA(t, seed)
			fs.Truncate(a, 3000)
			fs.Poke(a, data[:3000], 0)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			appendCommit(t, fs, a, data, 3000, 4096)
			return fs, now, "a"
		}},
	})
}

// Claim 5: the written-end marks survive a second fsync, a lower rewrite
// and a fork (Clone). ext4 floors in each. The rows after them pin each
// site of the marks (FS.wrote's run, Inode.sizeUp's clears and copy); "an
// append, a shrink, a commit" pins the truncate's size, not the floor (its
// zeros are the model's truncate, not a probed ext4 state), and the two
// shrink rows after it pin the truncate's clear of Inode.sizeUp.
func TestCommitFloorWrittenMarks(t *testing.T) {
	data := pageEndData(8192)
	runFloorCases(t, []floorCase{
		// R4: a one-byte append is enough; the floor starts one byte past
		// the durable size (commitFloor's n <= d).
		{"a one-byte append, a commit", 3000, zt(3001), func(t *testing.T, seed uint64) (*FS, *int64, string) {
			fs, now, a := openA(t, seed)
			fs.WriteAt(a, data[:3000], 0)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			appendCommit(t, fs, a, data, 3000, 3001)
			return fs, now, "a"
		}},
		{"two fsyncs", 3000, zt(4096), func(t *testing.T, seed uint64) (*FS, *int64, string) {
			fs, now, a := openA(t, seed)
			fs.WriteAt(a, data[:3000], 0)
			fs.Fsync(a)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			appendCommit(t, fs, a, data, 3000, 4096)
			return fs, now, "a"
		}},
		{"a lower rewrite before the fsync", 5000, zt(6000), func(t *testing.T, seed uint64) (*FS, *int64, string) {
			fs, now, a := openA(t, seed)
			fs.WriteAt(a, data[:5000], 0)
			fs.WriteAt(a, data[:10], 0)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			appendCommit(t, fs, a, data, 5000, 6000)
			return fs, now, "a"
		}},
		{"two writes, the second starting the next block", 4500, zt(5000), func(t *testing.T, seed uint64) (*FS, *int64, string) {
			fs, now, a := openA(t, seed)
			fs.WriteAt(a, data[:4096], 0)
			fs.WriteAt(a, data[4096:4500], 4096)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			appendCommit(t, fs, a, data, 4500, 5000)
			return fs, now, "a"
		}},
		{"a write starting the next block after an fsync, past a gap", 5000, zt(6000), func(t *testing.T, seed uint64) (*FS, *int64, string) {
			fs, now, a := openA(t, seed)
			fs.WriteAt(a, data[:3000], 0)
			fs.Fsync(a)
			fs.WriteAt(a, data[4096:5000], 4096)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			appendCommit(t, fs, a, data, 5000, 6000)
			return fs, now, "a"
		}},
		{"an append, a shrink, a commit", 3000, zt(3500), func(t *testing.T, seed uint64) (*FS, *int64, string) {
			fs, now, a := openA(t, seed)
			fs.WriteAt(a, data[:3000], 0)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			fs.WriteAt(a, data[3000:4096], 3000)
			fs.Truncate(a, 3500)
			fsyncOther(t, fs, "g")
			return fs, now, "a"
		}},
		// W19: a shrink sets i_disksize to its size, so a raise from the
		// write before it never comes back. A write after the shrink below
		// the old end raises it to that write's end only; one past a gap
		// (a hole block) raises nothing. Both keep data past the durable
		// size, so the commit sets floorSize.
		{"an append, a shrink, a shorter append, a commit", 3000, zt(3600), func(t *testing.T, seed uint64) (*FS, *int64, string) {
			fs, now, a := openA(t, seed)
			fs.WriteAt(a, data[:3000], 0)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			fs.WriteAt(a, data[3000:4096], 3000)
			fs.Truncate(a, 3500)
			appendCommit(t, fs, a, data, 3500, 3600)
			return fs, now, "a"
		}},
		{"an append, a shrink, a write past a gap, a commit", 3000, zt(3500), func(t *testing.T, seed uint64) (*FS, *int64, string) {
			fs, now, a := openA(t, seed)
			fs.WriteAt(a, data[:3000], 0)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			fs.WriteAt(a, data[3000:4096], 3000)
			fs.Truncate(a, 3500)
			appendCommit(t, fs, a, data, 5000, 5001)
			return fs, now, "a"
		}},
		{"an append lost at a power loss, a write past a gap, a commit", 3000, st(3000), func(t *testing.T, seed uint64) (*FS, *int64, string) {
			fs, now, a := openA(t, seed)
			fs.WriteAt(a, data[:3000], 0)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			fs.WriteAt(a, data[3000:4096], 3000)
			*now += int64(time.Second)
			fs.Crash()
			a = mustOpen(t, fs, "a", OpenFlags{Write: true})
			appendCommit(t, fs, a, data, 5000, 5001)
			return fs, now, "a"
		}},
		{"an append, then a fork", 3000, zt(4096), func(t *testing.T, seed uint64) (*FS, *int64, string) {
			fs, now, a := openA(t, seed)
			fs.WriteAt(a, data[:3000], 0)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			fs.WriteAt(a, data[3000:4096], 3000)
			c, _ := fs.Clone(rand.New(rand.NewPCG(seed, 1)))
			c.Clock = fs.Clock
			fsyncOther(t, c, "g")
			return c, now, "a"
		}},
		// F37: the fork keeps the durable written run (Inode.wDur), so an
		// append in the fork that ends in that block raises the size.
		{"a fork, then an append", 3000, zt(4096), func(t *testing.T, seed uint64) (*FS, *int64, string) {
			fs, now, a := openA(t, seed)
			fs.WriteAt(a, data[:3000], 0)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			c, cp := fs.Clone(rand.New(rand.NewPCG(seed, 1)))
			c.Clock = fs.Clock
			appendCommit(t, c, cp(a), data, 3000, 4096)
			return c, now, "a"
		}},
		{"an unsynced write, then a fork", 3000, zt(4096), func(t *testing.T, seed uint64) (*FS, *int64, string) {
			fs, now, a := openA(t, seed)
			fs.WriteAt(a, data[:3000], 0)
			c, cp := fs.Clone(rand.New(rand.NewPCG(seed, 1)))
			c.Clock = fs.Clock
			ca := cp(a)
			c.Fsync(ca)
			c.Fsync(c.Root())
			appendCommit(t, c, ca, data, 3000, 4096)
			return c, now, "a"
		}},
	})
}

// W20: a replacing rename inside the map window after the wakeup, its
// commit (applySnap makes the snapshot durable and its last block written,
// mid-block), an append ending in that block (sizeUp 63400), the map
// landing (durable data back to the wakeup's snapshot), a carrying commit,
// a plain crash. ext4's write-end raised i_disksize in the mapped, written
// block and the commit carries it, so the landing keeps sizeUp: {63400z}.
// Before, the landing dropped it ({63341}, shorter than ext4).
func TestCommitFloorRenameInWindow(t *testing.T) {
	const s, n = 57341, 6000
	all := pageEndData(s + n + 59)
	seen := map[string]int{}
	for seed := uint64(0); seed < 200; seed++ {
		fs, now := floorPlain(seed)
		mustOpen(t, fs, "t", OpenFlags{Create: true, Write: true})
		a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
		fs.WriteAt(a, all[:s], 0)
		fs.Fsync(a)
		fs.Fsync(fs.Root())
		fs.WriteAt(a, all[s:s+n], s)
		at := *now
		mustOpen(t, fs, "e", OpenFlags{Create: true, Write: true})
		fs.Sync(fs.Root())
		*now = at + int64(5050*time.Millisecond) // after the wakeup, before the map commit
		fs.tick()
		if !a.wbMap || a.wbSnap == nil {
			continue // not in the window after the wakeup on this seed
		}
		if e := fs.Rename(fs.Root(), "a", fs.Root(), "t"); e != OK {
			t.Fatalf("seed %d: rename: %v", seed, e)
		}
		fs.Fsync(fs.Root())
		if !a.wbMap || int64(len(a.dur)) != s+n {
			t.Fatalf("seed %d: after the rename's commit wbMap %v, durable size %d, want the window and %d", seed, a.wbMap, len(a.dur), s+n)
		}
		fs.WriteAt(a, all[s+n:], s+n)
		for i := 0; i < 600 && a.wbMap; i++ {
			*now += int64(100 * time.Millisecond)
			fs.tick()
		}
		if a.wbMap {
			t.Fatalf("seed %d: no landing within 60 s", seed)
		}
		fsyncOther(t, fs, "g")
		*now += int64(time.Second)
		fs.Crash()
		seen[floorTail([]byte(fs.Dump()["t"]), s+n)]++
	}
	if len(seen) == 0 {
		t.Fatal("no seed reached the window after the wakeup")
	}
	wantStates(t, "rename in the map window", seen, zt(s+n+59))
}

// landedA builds file a's map window after the wakeup on seed: a durable at
// 3000 bytes (its name durable), the append [3000, 9000) of data, another
// file's create and the directory's sync, the clock past the wakeup (a
// snapshot of 9000 bytes) and before the map commit. mid runs there; then
// the clock runs to the landing. It returns a nil disk when the seed does
// not reach the window, or the landing does not bring a's durable data back
// to the snapshot.
func landedA(t *testing.T, seed uint64, data []byte, mid func(fs *FS, a *Inode)) (*FS, *int64, *Inode) {
	fs, now, a := openA(t, seed)
	fs.WriteAt(a, data[:3000], 0)
	fs.Fsync(a)
	fs.Fsync(fs.Root())
	fs.WriteAt(a, data[3000:9000], 3000)
	at := *now
	mustOpen(t, fs, "e", OpenFlags{Create: true, Write: true})
	fs.Sync(fs.Root())
	*now = at + int64(5050*time.Millisecond) // after the wakeup, before the map commit
	fs.tick()
	if !a.wbMap || len(a.wbSnap) != 9000 {
		return nil, nil, nil
	}
	mid(fs, a)
	for i := 0; i < 6000 && a.wbMap; i++ {
		*now += int64(10 * time.Millisecond)
		fs.tick()
	}
	if a.wbMap || len(a.dur) != 9000 {
		return nil, nil, nil
	}
	return fs, now, a
}

// The map landing (landWriteback) keeps three marks across its return of
// the durable data to the wakeup's snapshot: sizeUp, wLive and wDur. One
// case per mark, each failing when the landing drops or widens that mark
// (rows R1, R3b and R3c of testdata/commitfloor-mutants.tsv; W20 and
// TestCommitFloorRenameInWindow pin the kept sizeUp from the other side).
func TestCommitFloorLandingMarks(t *testing.T) {
	data := pageEndData(13100)
	runFloorCasesN(t, 200, []floorCase{
		// R1: a write after the wakeup past the unmapped block 2 raises
		// nothing on ext4, so the landing keeps sizeUp as it was and never
		// raises it to the live size: the carrying commit keeps 9000.
		{"sizeUp: a write past an unmapped block after the wakeup", 9000, st(9000), func(t *testing.T, seed uint64) (*FS, *int64, string) {
			fs, now, _ := landedA(t, seed, data, func(fs *FS, a *Inode) {
				fs.WriteAt(a, data[13000:13100], 13000)
			})
			if fs == nil {
				return nil, nil, ""
			}
			fsyncOther(t, fs, "g")
			return fs, now, "a"
		}},
		// R3b: a write after the wakeup into the snapshot's last block; the
		// landing keeps its written run (wLive), the file's fsync makes it
		// durable, so an in-block append that a commit carries raises the
		// size (block 2 is mapped and written): zero tail to 9600.
		{"wLive: a write after the wakeup in the snapshot's last block", 9500, zt(9600), func(t *testing.T, seed uint64) (*FS, *int64, string) {
			fs, now, a := landedA(t, seed, data, func(fs *FS, a *Inode) {
				fs.WriteAt(a, data[9000:9500], 9000)
			})
			if fs == nil {
				return nil, nil, ""
			}
			fs.Fsync(a)
			appendCommit(t, fs, a, data, 9500, 9600)
			return fs, now, "a"
		}},
		// R3c: the durable written run (wDur) the landing keeps outlives a
		// power loss right after it (Crash clears wLive); a shrink into
		// block 0 and an append ending in it, carried: zero tail to 3600.
		{"wDur: a power loss after the landing, a shrink, an append", 3500, zt(3600), func(t *testing.T, seed uint64) (*FS, *int64, string) {
			fs, now, _ := landedA(t, seed, data, func(*FS, *Inode) {})
			if fs == nil {
				return nil, nil, ""
			}
			*now += int64(time.Second)
			fs.Crash()
			a := mustOpen(t, fs, "a", OpenFlags{Write: true})
			if len(a.dur) != 9000 {
				return nil, nil, ""
			}
			fs.Truncate(a, 3500)
			appendCommit(t, fs, a, data, 3500, 3600)
			return fs, now, "a"
		}},
	})
}
