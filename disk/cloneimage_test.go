package disk

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"testing"
)

// runs names data by its runs of equal bytes, each as the byte and its
// length, '.' for zero: "o1000 .11288" is 1000 bytes of 'o' then 11288
// zero bytes, "" an empty file.
func runs(data []byte) string {
	var parts []string
	for i := 0; i < len(data); {
		j := i
		for j < len(data) && data[j] == data[i] {
			j++
		}
		ch := data[i]
		if ch == 0 {
			ch = '.'
		}
		parts = append(parts, fmt.Sprintf("%c%d", ch, j-i))
		i = j
	}
	return strings.Join(parts, " ")
}

// imageCell is one cell of an image test: the unsynced history after
// growDisk(old) and the exact set of f's outcomes over 300 image crashes,
// each named by label (runs when nil).
type imageCell struct {
	name  string
	old   int64                                 // f's durable size (growDisk)
	live  func(t *testing.T, fs *FS, in *Inode) // the history after growDisk
	label func(d []byte) string                 // f's outcome name; nil = runs
	want  []string                              // every outcome, sorted
	names []string                              // files besides f every image keeps
}

// runImageCells crashes the image of each cell's live disk (Torn off,
// mangosim exec's) on streams 1 to 300 and fails a cell whose outcome set
// is not exactly its want, or whose image lost one of its names.
func runImageCells(t *testing.T, cells []imageCell) {
	t.Helper()
	for _, c := range cells {
		t.Run(c.name, func(t *testing.T) {
			got := map[string]int{}
			for s := uint64(1); s <= 300; s++ {
				fs, in := growDisk(t, c.old)
				c.live(t, fs, in)
				img, _ := fs.CrashImage(rand.New(rand.NewPCG(s, 7)), 0)
				img.Crash()
				tr := crashTree(img)
				d, ok := tr["f"]
				if !ok {
					t.Fatalf("stream %d: f is gone, its name was durable", s)
				}
				for _, n := range c.names {
					if _, ok := tr[n]; !ok {
						t.Errorf("stream %d: %s is gone; a fsync committed its name", s, n)
					}
				}
				label := runs
				if c.label != nil {
					label = c.label
				}
				got[label(d)]++
			}
			var keys []string
			for k := range got {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			want := append([]string(nil), c.want...)
			sort.Strings(want)
			t.Logf("f over 300 image crashes: %v", got)
			if fmt.Sprint(keys) != fmt.Sprint(want) {
				t.Errorf("f's outcomes over 300 streams %v, want each of %q and no other", got, want)
			}
		})
	}
}

// cellTrunc and cellWrite are the cells' truncate and write of in.
func cellTrunc(t *testing.T, fs *FS, in *Inode, n int64) {
	t.Helper()
	if e := fs.Truncate(in, n); e != OK {
		t.Fatal(e)
	}
}

func cellWrite(t *testing.T, fs *FS, in *Inode, ch byte, a, b int64) {
	t.Helper()
	if _, e := fs.WriteAt(in, bytes.Repeat([]byte{ch}, int(b-a)), a); e != OK {
		t.Fatal(e)
	}
}

// cellNew creates name and writes 1024 bytes of its first letter into it;
// cellSync fsyncs in.
func cellNew(t *testing.T, fs *FS, name string) *Inode {
	t.Helper()
	in := mustOpen(t, fs, name, OpenFlags{Create: true, Write: true})
	cellWrite(t, fs, in, name[0], 0, 1024)
	return in
}

func cellSync(t *testing.T, fs *FS, in *Inode) {
	t.Helper()
	if _, e := fs.Sync(in); e != OK {
		t.Fatal(e)
	}
}

// TestCrashImageGrowthCommitted (review 4314 of PR #1960, cell A): on ext4
// a fsync of any file or directory commits the running jbd2 transaction,
// and a growing truncate logged before it (ext4_setattr's i_disksize
// handle) is in that transaction, so the image keeps the growth whole on
// every stream, as it keeps the names logged before FS.syncMark. Before
// the fix f came back at its old 1000 bytes in 203 of 300 images while g,
// committed by the same fsync, was always kept. A growth after the last
// fsync, or one only a failed fsync followed, stays on its draw.
func TestCrashImageGrowthCommitted(t *testing.T) {
	const pg = 4096
	grown := "o1000 .11288"
	runImageCells(t, []imageCell{
		// Two names before the fsync: the names' rule keeps the whole
		// prefix up to FS.syncMark, not one op (mutant R4).
		{"another file's fsync", 1000, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 3*pg)
			g := cellNew(t, fs, "g")
			cellNew(t, fs, "h")
			cellSync(t, fs, g)
		}, nil, []string{grown}, []string{"g", "h"}},
		// The directory fsync has a change of its own to commit (g's name),
		// so on ext4 it is a real jbd2 commit (review 4316 F5).
		{"a directory fsync", 1000, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 3*pg)
			cellNew(t, fs, "g")
			cellSync(t, fs, fs.Root())
		}, nil, []string{grown}, []string{"g"}},
		{"a fsync before the growth", 1000, func(t *testing.T, fs *FS, in *Inode) {
			cellSync(t, fs, cellNew(t, fs, "g"))
			cellTrunc(t, fs, in, 3*pg)
		}, nil, []string{"o1000", grown}, []string{"g"}},
		{"a failed fsync", 1000, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 3*pg)
			g := cellNew(t, fs, "g")
			fs.mode.EIOProb = 1
			if _, e := fs.Sync(g); e != EIO {
				t.Fatalf("fsync of g: %v, want EIO", e)
			}
		}, nil, []string{"o1000", grown}, nil},
		// A lost fsync returns OK and commits nothing (review 4316 B2: a
		// lost fsync counted as a commit, mutant X5, keeps the growth).
		{"a lost fsync", 1000, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 3*pg)
			g := cellNew(t, fs, "g")
			fs.mode.LostFsyncProb = 1
			if lost, e := fs.Sync(g); e != OK || !lost {
				t.Fatalf("fsync of g: lost %v, %v; want a lost fsync", lost, e)
			}
		}, nil, []string{"o1000", grown}, nil},
		// The truncate to 0 came before the growth, so the commit holds it.
		{"truncate to 0, grow, another file's fsync", 1000, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 0)
			cellTrunc(t, fs, in, 3*pg)
			cellSync(t, fs, cellNew(t, fs, "g"))
		}, nil, []string{".12288"}, []string{"g"}},
		// Delalloc data written before the growth is in no commit: the
		// size is the growth's, the written pages are kept in order or
		// read zero.
		{"append, grow, another file's fsync", 512, func(t *testing.T, fs *FS, in *Inode) {
			cellWrite(t, fs, in, 'A', 512, 5000)
			cellTrunc(t, fs, in, 3*pg)
			cellSync(t, fs, cellNew(t, fs, "g"))
		}, nil, []string{"o512 .11776", "o512 A3584 .8192", "o512 A4488 .7288"}, []string{"g"}},
		// The commit holds the first growth (applyBase), the growth after
		// it stays on its draw: 4096 or 12288, never the 1000 ext4 cannot
		// give.
		{"grow, another file's fsync, grow again", 1000, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, pg)
			cellSync(t, fs, cellNew(t, fs, "g"))
			cellTrunc(t, fs, in, 3*pg)
		}, nil, []string{"o1000 .3096", grown}, []string{"g"}},
		// An appended sector straddling the growth's start (4196, just past
		// a page start) is written before it, so it precedes the growth in
		// the prefix: f can end at 4196, the growth not kept (mutant R7).
		{"append across a page start, then grow", 512, func(t *testing.T, fs *FS, in *Inode) {
			cellWrite(t, fs, in, 'A', 512, pg+100)
			cellTrunc(t, fs, in, 3*pg)
		}, nil, []string{"o512", "o512 A3584", "o512 A3684", "o512 A3684 .8092"}, nil},
	})
}

// TestCrashImageShrinkKeepsOld (review 4314 of PR #1960, cell B): on ext4 a
// shrink frees the cut blocks in the running transaction, and no freed
// block is written before that commit; a later write past the new size
// lands in a fresh delalloc block. So at the old size f holds its durable
// bytes, never zeros or new bytes in the cut range, and once something
// after the shrink is kept the cut range reads zero or what was written
// there. Before the fix a shrink alone gave the old size with the old
// bytes in 0 of 300 images (tearPosix tore the cut sectors to zeros), and
// a shrink, regrow and write gave "ooo0o0o0Aooo0o0o" at the old size.
func TestCrashImageShrinkKeepsOld(t *testing.T) {
	const pg = 4096
	old := "o8192"
	runImageCells(t, []imageCell{
		{"shrink alone", 2 * pg, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 1000)
		}, nil, []string{"o1000", old}, nil},
		// The row of 1499121c6; with the growth kept, bytes 1000 to 1023
		// (the cut inside sector 1) read zero (mutant R3).
		{"shrink, regrow, write below the old size", 2 * pg, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 3*pg)
			cellTrunc(t, fs, in, 1000)
			cellTrunc(t, fs, in, 3*pg)
			cellWrite(t, fs, in, 'A', pg, pg+512)
		}, nil, []string{old, "o1000 .11288", "o1000 .3096 A512 .7680"}, nil},
		{"shrink, write past the old size", 2 * pg, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 1000)
			cellWrite(t, fs, in, 'A', 2*pg, 2*pg+512)
		}, nil, []string{old, "o1000 .7192 A512"}, nil},
		// Rewritten inside the old size (tearPosix: f did not grow past
		// it): at the old size the cut range holds no zero and no A; at
		// the new size it reads zero or the A.
		{"shrink, write inside the old size", 2 * pg, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 1000)
			cellWrite(t, fs, in, 'A', pg, pg+512)
		}, nil, []string{old, "o1000 .3096 A512", "o1000 .3608"}, nil},
		// A live crash and a fsync of f each end the shrink (Inode.cutLow):
		// the bytes past 1000 are durable again, so a write past the size
		// after them clears nothing.
		{"shrink, live crash, write past the size", 2 * pg, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 1000)
			fs.Crash()
			cellWrite(t, fs, fs.inodes[in.Ino], 'A', 2*pg, 2*pg+512)
		}, nil, []string{old, "o8192 A512"}, nil},
		{"shrink, regrow, fsync f, write past the size", 2 * pg, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 1000)
			cellWrite(t, fs, in, 'B', 1000, 2*pg)
			cellSync(t, fs, in)
			cellWrite(t, fs, in, 'A', 2*pg, 2*pg+512)
		}, nil, []string{"o1000 B7192", "o1000 B7192 A512"}, nil},
		// The cut starts at the lowest size since f was durable (1000),
		// not at the later 2000: at the old size the B written in between
		// is not there, and with the A kept each byte past 1000 is what
		// was written there or zero.
		{"shrink, write, shrink less, write past the old size", 2 * pg, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 1000)
			cellWrite(t, fs, in, 'B', 1000, 3000)
			cellTrunc(t, fs, in, 2000)
			cellWrite(t, fs, in, 'A', 2*pg, 2*pg+512)
		}, func(d []byte) string {
			if len(d) != 2*pg+512 || runs(d[:1000]) != "o1000" || runs(d[2*pg:]) != "A512" {
				return runs(d)
			}
			for i := 1000; i < 2*pg; i++ {
				if d[i] != 0 && (i >= 2000 || d[i] != 'B') {
					return runs(d)
				}
			}
			return "new: each cut byte written or zero"
		}, []string{old, "new: each cut byte written or zero"}, nil},
	})
}

// TestCrashImageSizeCommitted (review 4316 of PR #1964, B1): every size
// change a fsync of any file or directory committed is in the image's
// durable data (applyBase), a shrink and a truncate to 0 as a growth: ext4
// logs each in the running jbd2 transaction (i_disksize, the freed
// extents), so after that commit the old size is no state of ext4's. A
// store that truncates its WAL and then fsyncs its manifest never gets the
// discarded tail back. On 3132f52a5 the shrink rows gave the old 8192
// bytes in about half the images, and a committed growth cut and regrown
// came back at its first size. A size change after the last commit, or
// one only a failed or lost fsync followed, stays on its draw.
func TestCrashImageSizeCommitted(t *testing.T) {
	const pg = 4096
	old := "o8192"
	failSync := func(t *testing.T, fs *FS, prob *float64, want Errno, wantLost bool) {
		g := cellNew(t, fs, "g")
		*prob = 1
		if lost, e := fs.Sync(g); e != want || lost != wantLost {
			t.Fatalf("fsync of g: lost %v, %v; want lost %v, %v", lost, e, wantLost, want)
		}
	}
	runImageCells(t, []imageCell{
		{"shrink, another file's fsync", 2 * pg, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 1000)
			cellSync(t, fs, cellNew(t, fs, "g"))
		}, nil, []string{"o1000"}, []string{"g"}},
		{"shrink, a directory fsync", 2 * pg, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 1000)
			cellNew(t, fs, "h")
			cellSync(t, fs, fs.Root())
		}, nil, []string{"o1000"}, []string{"h"}},
		{"truncate to 0, another file's fsync", 2 * pg, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 0)
			cellSync(t, fs, cellNew(t, fs, "g"))
		}, nil, []string{""}, []string{"g"}},
		{"truncate to 0, a directory fsync", 2 * pg, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 0)
			cellNew(t, fs, "h")
			cellSync(t, fs, fs.Root())
		}, nil, []string{""}, []string{"h"}},
		// The PR's follow-up 4: the committed growth is the floor; the
		// shrink and the regrow after it are one later change. ext4 also
		// gives "o500 .11788" (both kept): the model has no coin for a
		// shrink regrown to the base size, an under-reach.
		{"grow, another file's fsync, shrink, regrow", 1000, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 3*pg)
			cellSync(t, fs, cellNew(t, fs, "g"))
			cellTrunc(t, fs, in, 500)
			cellTrunc(t, fs, in, 3*pg)
		}, nil, []string{"o1000 .11288"}, []string{"g"}},
		// Regrown less, the later change is on the size coin: the
		// committed 12288, or 8192 with the bytes past 500 cut.
		{"grow, another file's fsync, shrink, regrow less", 1000, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 3*pg)
			cellSync(t, fs, cellNew(t, fs, "g"))
			cellTrunc(t, fs, in, 500)
			cellTrunc(t, fs, in, 2*pg)
		}, nil, []string{"o1000 .11288", "o500 .7692"}, []string{"g"}},
		// A shrink committed, then a write past its size: the write is a
		// fresh delalloc page, kept whole or not, at the committed size or
		// past it; never the old 8192.
		{"shrink, another file's fsync, write past the size", 2 * pg, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 1000)
			cellSync(t, fs, cellNew(t, fs, "g"))
			cellWrite(t, fs, in, 'A', pg, pg+1024)
		}, nil, []string{"o1000", "o1000 .3096 A1024"}, []string{"g"}},
		// A committed growth, then writes in two of its pages: each page
		// whole or not, in offset order, the size the committed one.
		{"grow, another file's fsync, write two pages", 1000, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 3*pg)
			cellSync(t, fs, cellNew(t, fs, "g"))
			cellWrite(t, fs, in, 'A', pg, 2*pg+1024)
		}, nil, []string{"o1000 .11288", "o1000 .3096 A4096 .4096", "o1000 .3096 A5120 .3072"}, []string{"g"}},
		// Two commits: the second base keeps the first one's cut (bytes
		// 3000 to 8192 read zero), not the durable bytes (foldLog).
		{"shrink, another file's fsync, grow, another fsync", 2 * pg, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 3000)
			cellSync(t, fs, cellNew(t, fs, "g"))
			cellTrunc(t, fs, in, 3*pg)
			cellSync(t, fs, cellNew(t, fs, "h"))
		}, nil, []string{"o3000 .9288"}, []string{"g", "h"}},
		// One commit over a shrink and a growth: its cut is the shrink's,
		// and a later write in the grown range is a fresh page, kept or
		// not (the fold restarts the cut mark: a cut kept at 3000 would
		// drop the A whatever its draw).
		{"shrink, grow, another file's fsync, write in the grown range", 2 * pg, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 3000)
			cellTrunc(t, fs, in, 3*pg)
			cellSync(t, fs, cellNew(t, fs, "g"))
			cellWrite(t, fs, in, 'A', 2*pg, 2*pg+512)
		}, nil, []string{"o3000 .9288", "o3000 .5192 A512 .3584"}, []string{"g"}},
		// A shrink after the commit cuts below the committed size, not
		// the durable one (Inode.baseLen): at the committed 12288 the A
		// written in the cut range is not there.
		{"grow, another file's fsync, shrink, write in the cut range", 1000, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 3*pg)
			cellSync(t, fs, cellNew(t, fs, "g"))
			cellTrunc(t, fs, in, 5000)
			cellWrite(t, fs, in, 'A', 2*pg, 2*pg+512)
		}, nil, []string{"o1000 .11288", "o1000 .7704", "o1000 .7192 A512"}, []string{"g"}},
		// A fsync of f ends the base with the log (persistFile,
		// clearImageMarks): the later shrink is on its own coin over the
		// data f's fsync made durable.
		{"shrink, another file's fsync, regrow, fsync f, shrink", 2 * pg, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 3000)
			cellSync(t, fs, cellNew(t, fs, "g"))
			cellTrunc(t, fs, in, 1000)
			cellWrite(t, fs, in, 'B', 1000, 2*pg)
			cellSync(t, fs, in)
			cellTrunc(t, fs, in, 4000)
		}, nil, []string{"o1000 B3000", "o1000 B7192"}, []string{"g"}},
		// Controls: a fsync before the shrink, a failed fsync and a lost
		// fsync commit nothing of it (mutant X5 for the lost one).
		{"another file's fsync, then shrink", 2 * pg, func(t *testing.T, fs *FS, in *Inode) {
			cellSync(t, fs, cellNew(t, fs, "g"))
			cellTrunc(t, fs, in, 1000)
		}, nil, []string{"o1000", old}, []string{"g"}},
		{"shrink, a failed fsync", 2 * pg, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 1000)
			failSync(t, fs, &fs.mode.EIOProb, EIO, false)
		}, nil, []string{"o1000", old}, nil},
		{"shrink, a lost fsync", 2 * pg, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 1000)
			failSync(t, fs, &fs.mode.LostFsyncProb, OK, true)
		}, nil, []string{"o1000", old}, nil},
		{"truncate to 0, a lost fsync", 2 * pg, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 0)
			failSync(t, fs, &fs.mode.LostFsyncProb, OK, true)
		}, nil, []string{"", old}, nil},
		// A fsync of f itself makes everything durable (clearImageMarks):
		// the committed shrink's base is gone with it, and a later shrink
		// is on its own draw.
		{"shrink, another file's fsync, fsync f, shrink", 2 * pg, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 3000)
			cellSync(t, fs, cellNew(t, fs, "g"))
			cellSync(t, fs, in)
			cellTrunc(t, fs, in, 1000)
		}, nil, []string{"o1000", "o3000"}, []string{"g"}},
	})
}

// TestCrashImageNamesBeforeFsync (mutant R4): FS.syncMark keeps every name
// logged before the last successful file fsync, not the first one. Two
// creates and a rename logged before fsync(b) all survive on every stream:
// b and the renamed c are always there, a never comes back, and the create
// after the fsync is lost on some stream (the journal's draw stays).
func TestCrashImageNamesBeforeFsync(t *testing.T) {
	lateGone := 0
	for s := uint64(1); s <= 300; s++ {
		fs := newFS(Mode{}, 1)
		cellNew(t, fs, "a")
		b := cellNew(t, fs, "b")
		if e := fs.Rename(fs.Root(), "a", fs.Root(), "c"); e != OK {
			t.Fatal(e)
		}
		cellSync(t, fs, b)
		cellNew(t, fs, "late")
		img, _ := fs.CrashImage(rand.New(rand.NewPCG(s, 7)), 0)
		img.Crash()
		tr := crashTree(img)
		for _, n := range []string{"b", "c"} {
			if _, ok := tr[n]; !ok {
				t.Errorf("stream %d: %s is gone; its name was logged before the file fsync", s, n)
			}
		}
		if _, ok := tr["a"]; ok {
			t.Errorf("stream %d: a is back; its rename away was logged before the file fsync", s)
		}
		if _, ok := tr["late"]; !ok {
			lateGone++
		}
	}
	if lateGone == 0 {
		t.Errorf("late, created after the fsync, is kept in all 300 images; want its name lost on some stream")
	}
}

// TestCrashImageStraddlingSector (mutant R7): an appended sector that
// straddles the growth's start (Inode.growFrom) precedes the growth in the
// prefix, and one starting exactly there follows it. f is grown to 3 pages
// and written into page 1. From 4196 (f durable at 4196, 100 bytes past
// the page start) sector 8 straddles growFrom: f ends at 4196, or at 12288
// with page 1 written; the growth is never kept over a zeroed page 1. From
// 4096 the write is the zero extension's own: f is 4096, 12288 over a
// zeroed page 1, or 12288 with it written.
func TestCrashImageStraddlingSector(t *testing.T) {
	const pg = 4096
	runImageCells(t, []imageCell{
		{"append from just past the growth's start", pg + 100, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 3*pg)
			cellWrite(t, fs, in, 'A', pg+100, 2*pg)
		}, nil, []string{"o4196", "o4196 A3996 .4096"}, nil},
		{"write at the growth's start", pg, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 3*pg)
			cellWrite(t, fs, in, 'A', pg, 2*pg)
		}, nil, []string{"o4096", "o4096 .8192", "o4096 A4096 .4096"}, nil},
	})
}

// TestCrashImageShrinkClear (mutant R3): a shrink clears the cut bytes in
// the page cache from its own size, not from the next sector boundary. f
// is durable at 8192, shrunk to 4196 and grown again: at the old size it
// is its durable bytes; with the growth it is its 4196 durable bytes then
// zeros, in the 412 bytes up to sector 8's end too, whatever overwrite
// sectors the crash keeps (a kept sector 8 brings the page cache's zeros).
func TestCrashImageShrinkClear(t *testing.T) {
	const pg = 4096
	runImageCells(t, []imageCell{
		{"shrink off a sector boundary, regrow", 2 * pg, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, pg+100)
			cellTrunc(t, fs, in, 3*pg)
		}, nil, []string{"o8192", "o4196 .8092"}, nil},
	})
}

// TestCrashImageFoldRestartsGrowth (mutant Y2): a fold (Inode.foldLog)
// ends the growth marks with the log it commits, so the next growth starts
// where that one was committed (12288). A growth, another file's fsync, a
// write at its end, a second growth: f is the committed 12288 zeros, 12800
// with the written sector 24, or 16384 with it and the growth. A stale
// growFrom (1000) places the sector after the growth: 16384 without it,
// and never 12800.
func TestCrashImageFoldRestartsGrowth(t *testing.T) {
	const pg = 4096
	runImageCells(t, []imageCell{
		{"grow, another file's fsync, write at its end, grow again", 1000, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 3*pg)
			cellSync(t, fs, cellNew(t, fs, "g"))
			cellWrite(t, fs, in, 'A', 3*pg, 3*pg+512)
			cellTrunc(t, fs, in, 4*pg)
		}, nil, []string{"o1000 .11288", "o1000 .11288 A512", "o1000 .11288 A512 .3584"}, []string{"g"}},
	})
}

// TestCrashImageCloneKeepsCommittedTruncate (mutant Y4): Clone copies
// Inode.baseTrunc, the truncate to 0 a fsync committed, into the image. f
// is truncated to 0, grown to 6000, both committed by another file's
// fsync, then grown to 3 pages: the image's crash starts from the committed
// 6000 zeros, so f is 6000 or 12288 bytes. A clone that forgot the commit
// tears as truncate-then-append and also gives the empty file.
func TestCrashImageCloneKeepsCommittedTruncate(t *testing.T) {
	const pg = 4096
	runImageCells(t, []imageCell{
		{"truncate to 0, grow, another file's fsync, grow again", 2 * pg, func(t *testing.T, fs *FS, in *Inode) {
			cellTrunc(t, fs, in, 0)
			cellTrunc(t, fs, in, 6000)
			cellSync(t, fs, cellNew(t, fs, "g"))
			cellTrunc(t, fs, in, 3*pg)
		}, nil, []string{".6000", ".12288"}, []string{"g"}},
	})
}
