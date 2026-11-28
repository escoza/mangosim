package disk

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

// The size a growing truncate or fallocate gives a file under ext4 or XFS
// joins the running journal transaction, so any later journal commit (a
// file or directory fsync, or the periodic commit) makes it durable, with
// zeros, without the file's data. Probe basis: on Linux 6.18.60 and 7.2.15
// (3/3 each), truncate or fallocate to 1 MiB, then an fsync of another
// file, then power loss leaves the file at 1 MiB; a pwrite past the end
// leaves it at 0; with no fsync at all the change is lost.

const sizeMiB = 1 << 20

// sizeOrig is the truncated file's durable content: one whole page, so
// the grown range starts on a sector boundary.
var sizeOrig = strings.Repeat("o", 4096)

// sizeDisk is a disk under m with a settable clock and the file "a"
// durable (data and name) at sizeOrig.
func sizeDisk(t *testing.T, m Mode) (*FS, *int64, *Inode) {
	t.Helper()
	fs, now := wbDisk(t, m)
	a := put(t, fs, "a", sizeOrig)
	if _, e := fs.Sync(a); e != OK {
		t.Fatal(e)
	}
	if _, e := fs.Sync(fs.Root()); e != OK {
		t.Fatal(e)
	}
	return fs, now, a
}

// otherFsync creates file b and fsyncs it (not a).
func otherFsync(t *testing.T, fs *FS) {
	t.Helper()
	b := put(t, fs, "b", "bb")
	if _, e := fs.Sync(b); e != OK {
		t.Fatal(e)
	}
}

// wantA checks a's content after the crash: sizeOrig, then zeros up to
// size.
func wantA(t *testing.T, fs *FS, size int, why string) {
	t.Helper()
	got, ok := read(fs, "a")
	if !ok {
		t.Fatalf("a lost (%s)", why)
	}
	if len(got) != size || got[:min(len(got), len(sizeOrig))] != sizeOrig[:min(size, len(sizeOrig))] ||
		strings.Trim(got[min(len(got), len(sizeOrig)):], "\x00") != "" {
		t.Fatalf("a is %d bytes (prefix ok %v), want %d: sizeOrig then zeros (%s)", len(got),
			strings.HasPrefix(got, sizeOrig), size, why)
	}
}

var sizeProfiles = []FSProfile{FSExt4, FSXFS}

func TestSizeCommitTruncateOtherFsync(t *testing.T) {
	pinDelays(t)
	for _, p := range sizeProfiles {
		t.Run(p.String(), func(t *testing.T) {
			fs, _, a := sizeDisk(t, Mode{FS: p})
			if e := fs.Truncate(a, sizeMiB); e != OK {
				t.Fatal(e)
			}
			otherFsync(t, fs)
			if fs.Stats.SizeCommitted != 1 || a.sizePending || fs.sizePend != nil {
				t.Errorf("after the commit: Stats.SizeCommitted %d, a pending %v, list %d; want 1, false, nil",
					fs.Stats.SizeCommitted, a.sizePending, len(fs.sizePend))
			}
			fs.Crash()
			wantA(t, fs, sizeMiB, "b's fsync committed the transaction holding a's size")
		})
	}
}

func TestSizeCommitAllocateOtherFsync(t *testing.T) {
	pinDelays(t)
	for _, p := range sizeProfiles {
		t.Run(p.String(), func(t *testing.T) {
			fs, _, a := sizeDisk(t, Mode{FS: p})
			if e := fs.Allocate(a, 0, sizeMiB); e != OK {
				t.Fatal(e)
			}
			otherFsync(t, fs)
			fs.Crash()
			wantA(t, fs, sizeMiB, "b's fsync committed the transaction holding a's fallocated size")
		})
	}
}

func TestSizeCommitDirFsync(t *testing.T) {
	pinDelays(t)
	for _, p := range sizeProfiles {
		t.Run(p.String(), func(t *testing.T) {
			fs, _, a := sizeDisk(t, Mode{FS: p})
			if e := fs.Truncate(a, sizeMiB); e != OK {
				t.Fatal(e)
			}
			if _, e := fs.Sync(fs.Root()); e != OK {
				t.Fatal(e)
			}
			fs.Crash()
			wantA(t, fs, sizeMiB, "the directory fsync committed the transaction")
		})
	}
}

// With no fsync, the periodic commit carries the size: ext4 at 5.1 s, so a
// crash at 6 s keeps it while a's data writeback (30 s) has not run.
func TestSizeCommitPeriodic(t *testing.T) {
	t.Run("ext4", func(t *testing.T) {
		pinDelays(t)
		fs, now, a := sizeDisk(t, Mode{FS: FSExt4})
		const t0 = int64(10 * time.Second)
		*now = t0
		if e := fs.Truncate(a, sizeMiB); e != OK {
			t.Fatal(e)
		}
		*now = t0 + int64(6*time.Second)
		fs.Crash() // its tick runs the commit due at t0+5.1 s
		wantA(t, fs, sizeMiB, "the periodic commit at 5.1 s carried the size")
	})
	// XFS commits after 30 s (or 32 s with the slack coin) and writes the
	// data back after 30 or 60 s; a seed whose data draw is 60 s separates
	// the commit from the data writeback.
	t.Run("xfs", func(t *testing.T) {
		const t0 = int64(10 * time.Second)
		for seed := uint64(1); seed <= 64; seed++ {
			var now int64
			fs := newFS(Mode{FS: FSXFS}, seed)
			fs.Clock = func() int64 { return now }
			a := put(t, fs, "a", sizeOrig)
			if _, e := fs.Sync(a); e != OK {
				t.Fatal(e)
			}
			now = t0
			if e := fs.Truncate(a, sizeMiB); e != OK {
				t.Fatal(e)
			}
			if a.wbAt-t0 != int64(60*time.Second) {
				continue
			}
			now = t0 + int64(40*time.Second)
			fs.Crash()
			wantA(t, fs, sizeMiB, "the periodic commit by 32 s carried the size; the data writeback is at 60 s")
			return
		}
		t.Fatal("no seed in 1..64 drew the 60 s data delay for a")
	})
}

// A transaction a truncate opened takes the journal ops made after it:
// the name of a file created 4 s later commits with it at 5.1 s.
func TestSizeCommitOneTransaction(t *testing.T) {
	pinDelays(t)
	fs, now, a := sizeDisk(t, Mode{FS: FSExt4})
	if e := fs.Truncate(a, sizeMiB); e != OK {
		t.Fatal(e)
	}
	*now = int64(4 * time.Second)
	put(t, fs, "b", "bb")
	*now = int64(6 * time.Second)
	fs.Crash()
	wantA(t, fs, sizeMiB, "the commit at 5.1 s")
	if _, ok := read(fs, "b"); !ok {
		t.Error("b lost at 6 s; its create joined the transaction the truncate opened at 0 s, which committed at 5.1 s")
	}
}

func TestSizeCommitNoCommitReverts(t *testing.T) {
	pinDelays(t)
	for _, p := range sizeProfiles {
		t.Run(p.String(), func(t *testing.T) {
			fs, now, a := sizeDisk(t, Mode{FS: p})
			if e := fs.Truncate(a, sizeMiB); e != OK {
				t.Fatal(e)
			}
			*now = int64(5 * time.Second) // before any commit (5.1 s, 30 s)
			fs.Crash()
			wantA(t, fs, len(sizeOrig), "no commit after the truncate")
		})
	}
}

// A buffered write past the end logs no size (delalloc): a foreign fsync
// leaves the file at its durable size, as the probe's pwrite cell.
func TestSizeCommitWritePastEOFStays(t *testing.T) {
	pinDelays(t)
	for _, p := range sizeProfiles {
		t.Run(p.String(), func(t *testing.T) {
			fs, _, a := sizeDisk(t, Mode{FS: p})
			if _, e := fs.WriteAt(a, []byte("x"), sizeMiB); e != OK {
				t.Fatal(e)
			}
			otherFsync(t, fs)
			fs.Crash()
			wantA(t, fs, len(sizeOrig), "a write past the end is not a logged size")
			if fs.Stats.SizeCommitted != 0 {
				t.Errorf("Stats.SizeCommitted %d, want 0", fs.Stats.SizeCommitted)
			}
		})
	}
}

// Strict POSIX keeps a size only through the file's own fsync, whatever
// else commits.
func TestSizeCommitPosixStrict(t *testing.T) {
	fs, _, a := sizeDisk(t, Mode{})
	if e := fs.Truncate(a, sizeMiB); e != OK {
		t.Fatal(e)
	}
	otherFsync(t, fs)
	if _, e := fs.Sync(fs.Root()); e != OK {
		t.Fatal(e)
	}
	fs.Crash()
	wantA(t, fs, len(sizeOrig), "posix: no fsync of a")
	if fs.Stats.SizeCommitted != 0 || len(fs.sizePend) != 0 || a.sizePending {
		t.Errorf("posix: SizeCommitted %d, pending list %d, a pending %v; want none", fs.Stats.SizeCommitted, len(fs.sizePend), a.sizePending)
	}
}

func TestSizeCommitLastOpWins(t *testing.T) {
	pinDelays(t)
	fs, _, a := sizeDisk(t, Mode{FS: FSExt4})
	for _, n := range []int64{2 * sizeMiB, sizeMiB} {
		if e := fs.Truncate(a, n); e != OK {
			t.Fatal(e)
		}
	}
	if len(fs.sizePend) != 1 {
		t.Errorf("pending list %d after two truncates of a, want 1", len(fs.sizePend))
	}
	otherFsync(t, fs)
	fs.Crash()
	wantA(t, fs, sizeMiB, "the last truncate (1 MiB) is the transaction's size")
}

// A shrink is logged in the running transaction as a growth is (ext4
// i_disksize with the orphan entry, XFS di_size): a commit with no growth
// after it makes the file durable at the shrunk size, and a growth back to
// exactly the durable size after a shrink is still carried (zeros past the
// shrink). With no commit the crash keeps the old durable data.
func TestSizeCommitShrinkCommits(t *testing.T) {
	pinDelays(t)
	for _, c := range []struct {
		name   string
		sizes  []int64
		commit bool
		low    int // the old bytes kept
		size   int // the size after the crash
	}{
		{"shrink", []int64{2048}, true, 2048, 2048},
		{"shrink to 0", []int64{0}, true, 0, 0},
		{"grow-then-shrink", []int64{sizeMiB, 2048}, true, 2048, 2048},
		{"shrink then back to the durable size", []int64{0, 4096}, true, 0, 4096},
		{"shrink, no commit", []int64{2048}, false, 4096, 4096},
	} {
		for _, p := range sizeProfiles {
			t.Run(c.name+"/"+p.String(), func(t *testing.T) {
				fs, now, a := sizeDisk(t, Mode{FS: p})
				for _, n := range c.sizes {
					if e := fs.Truncate(a, n); e != OK {
						t.Fatal(e)
					}
				}
				if c.commit {
					otherFsync(t, fs)
				} else {
					*now = int64(5 * time.Second) // before any commit (5.1 s, 30 s)
				}
				fs.Crash()
				wantLow(t, fs, c.low, c.size, c.name)
			})
		}
	}
}

// wantLow checks a's content after the crash: low bytes of sizeOrig, then
// zeros up to size.
func wantLow(t *testing.T, fs *FS, low, size int, why string) {
	t.Helper()
	got, ok := read(fs, "a")
	if !ok {
		t.Fatalf("a lost (%s)", why)
	}
	k := min(low, len(got))
	if len(got) != size || got[:k] != sizeOrig[:k] || strings.Trim(got[k:], "\x00") != "" {
		t.Fatalf("a is %d bytes, %d of them o-bytes; want %d: %d o-bytes then zeros (%s)", len(got),
			strings.Count(got, "o"), size, low, why)
	}
}

// A shrink, then a growth, then a commit (review 1950 B1): the commit
// carries the shrink with the growth, so the file is low old bytes and
// then zeros, never the old bytes past the shrink. Also with a commit
// between the shrink and the growth, and a crash after only the first.
func TestSizeCommitShrinkThenGrow(t *testing.T) {
	pinDelays(t)
	for _, p := range sizeProfiles {
		for _, low := range []int{0, 2048} {
			for _, mid := range []string{"one commit", "commit between", "crash after the first commit"} {
				t.Run(fmt.Sprintf("%v/low=%d/%s", p, low, mid), func(t *testing.T) {
					fs, _, a := sizeDisk(t, Mode{FS: p})
					if e := fs.Truncate(a, int64(low)); e != OK {
						t.Fatal(e)
					}
					if mid != "one commit" {
						otherFsync(t, fs)
					}
					if mid == "crash after the first commit" {
						fs.Crash()
						wantLow(t, fs, low, low, mid)
						return
					}
					if e := fs.Truncate(a, sizeMiB); e != OK {
						t.Fatal(e)
					}
					otherFsync(t, fs)
					fs.Crash()
					wantLow(t, fs, low, sizeMiB, mid)
				})
			}
		}
	}
}

// After a commit carried a shrink and a growth, a torn crash never cuts
// the file below the committed size, nor brings back old bytes past the
// shrink (review 1950 B2): the commit carried the truncate to 0 too
// (truncDur), so the crash does not tear the file as truncate-then-append.
// 200 seeds, the crash 1 s before a's writeback, inside fsProfile.flight.
func TestSizeCommitTornAfterShrinkGrow(t *testing.T) {
	for _, p := range sizeProfiles {
		for _, low := range []int{0, 2048} {
			t.Run(fmt.Sprintf("%v/low=%d", p, low), func(t *testing.T) {
				m := Mode{FS: p, Torn: true, TornProfile: TornOrdered}
				below, oldPast := 0, 0
				ws := map[int]bool{} // the counts of new bytes kept: more than one shows the crash tore a
				for seed := uint64(1); seed <= 200; seed++ {
					var now int64
					fs := newFS(m, seed)
					fs.Clock = func() int64 { return now }
					a := put(t, fs, "a", sizeOrig)
					if _, e := fs.Sync(a); e != OK {
						t.Fatal(e)
					}
					for _, n := range []int64{int64(low), sizeMiB} {
						if e := fs.Truncate(a, n); e != OK {
							t.Fatal(e)
						}
					}
					if _, e := fs.WriteAt(a, []byte(strings.Repeat("w", 8192)), 0); e != OK {
						t.Fatal(e)
					}
					otherFsync(t, fs)
					if a.truncSeq != a.truncDur || len(a.dur) != sizeMiB {
						t.Fatalf("seed %d: after the commit truncSeq %d truncDur %d, durable %d bytes; want equal, 1 MiB",
							seed, a.truncSeq, a.truncDur, len(a.dur))
					}
					now = a.wbAt - int64(time.Second)
					fs.Crash()
					got, ok := read(fs, "a")
					if !ok || len(got) < sizeMiB {
						below++
					}
					if strings.Contains(got[min(low, len(got)):], "o") {
						oldPast++
					}
					ws[strings.Count(got, "w")] = true
				}
				if len(ws) < 2 {
					t.Fatalf("every seed kept the same new bytes (%v): no torn crash, the test is vacuous", ws)
				}
				if below != 0 || oldPast != 0 {
					t.Fatalf("of 200 seeds, %d cut a below the committed 1 MiB and %d kept old bytes past %d", below, oldPast, low)
				}
			})
		}
	}
}

// commitSizes skips a listed entry whose size is no longer pending or is
// already durable, and still applies the entries after it (review 1950
// B3): a stale or no-op entry first, a live one second.
func TestSizeCommitSkipThenApply(t *testing.T) {
	pinDelays(t)
	for _, first := range []string{"stale", "no-op"} {
		t.Run(first, func(t *testing.T) {
			fs, _, a := sizeDisk(t, Mode{FS: FSExt4})
			c := put(t, fs, "c", "cc")
			d := put(t, fs, "d", "dd")
			if _, e := fs.Sync(c); e != OK { // commits c's and d's names
				t.Fatal(e)
			}
			if _, e := fs.Sync(d); e != OK {
				t.Fatal(e)
			}
			if e := fs.Truncate(a, sizeMiB); e != OK {
				t.Fatal(e)
			}
			if first == "stale" {
				if e := fs.Truncate(a, int64(len(sizeOrig))); e != OK { // back to the durable size: cleared
					t.Fatal(e)
				}
			} else if e := fs.Rename(fs.Root(), "a", fs.Root(), "c"); e != OK { // the snapshot carries the size
				t.Fatal(e)
			}
			if e := fs.Truncate(d, sizeMiB); e != OK {
				t.Fatal(e)
			}
			if len(fs.sizePend) != 2 || fs.sizePend[0] != a || fs.sizePend[1] != d {
				t.Fatalf("pending list %d, want [a d]", len(fs.sizePend))
			}
			if _, e := fs.Sync(fs.Root()); e != OK {
				t.Fatal(e)
			}
			if len(d.dur) != sizeMiB || d.sizePending || fs.Stats.SizeCommitted != 1 {
				t.Fatalf("d durable %d bytes, pending %v, SizeCommitted %d; want 1 MiB, false, 1 (only d)",
					len(d.dur), d.sizePending, fs.Stats.SizeCommitted)
			}
		})
	}
}

// A truncate to exactly the durable size logs nothing (review 1950 B4):
// no pending entry, no transaction, and on xfs no commitSlack coin, so
// the stream is where a twin disk without the truncate has it.
func TestSizeCommitTruncateToDurableSize(t *testing.T) {
	for _, p := range sizeProfiles {
		t.Run(p.String(), func(t *testing.T) {
			fs, _, a := sizeDisk(t, Mode{FS: p})
			twin, _, _ := sizeDisk(t, Mode{FS: p})
			if fs.commitAt != 0 {
				t.Fatalf("commitAt %d before the truncate, want 0", fs.commitAt)
			}
			if e := fs.Truncate(a, int64(len(sizeOrig))); e != OK {
				t.Fatal(e)
			}
			if a.sizePending || len(fs.sizePend) != 0 || fs.commitAt != 0 {
				t.Errorf("pending %v, list %d, commitAt %d; want false, 0, 0", a.sizePending, len(fs.sizePend), fs.commitAt)
			}
			if x, y := fs.rng.Uint64(), twin.rng.Uint64(); x != y {
				t.Errorf("the next draw %d, the twin's %d: the truncate drew", x, y)
			}
		})
	}
}

// A replacing rename made after a shrink carries the data written since in
// its snapshot (applySnap): the commit must not cut the snapshot at the
// shrink, while a shrink made after the rename still applies to it.
func TestSizeCommitRenameAfterShrink(t *testing.T) {
	pinDelays(t)
	for _, c := range []struct {
		name  string
		write string
		after int64 // a truncate after the rename; -1 = none
		want  string
	}{
		{"shrink, write, rename", "new", -1, "new"},
		{"then a shrink after the rename", "new", 1, "n"},
		// The snapshot (8 KiB) is longer than a's old durable data (4 KiB):
		// a truncate to the snapshot's size must not cut it at the old size.
		{"then a truncate to the snapshot size", strings.Repeat("w", 8192), 8192, strings.Repeat("w", 8192)},
	} {
		t.Run(c.name, func(t *testing.T) {
			fs, _, a := sizeDisk(t, Mode{FS: FSExt4})
			c0 := put(t, fs, "c", "cc")
			if _, e := fs.Sync(c0); e != OK {
				t.Fatal(e)
			}
			if e := fs.Truncate(a, 0); e != OK {
				t.Fatal(e)
			}
			if _, e := fs.WriteAt(a, []byte(c.write), 0); e != OK {
				t.Fatal(e)
			}
			if e := fs.Rename(fs.Root(), "a", fs.Root(), "c"); e != OK {
				t.Fatal(e)
			}
			if c.after >= 0 {
				if e := fs.Truncate(a, c.after); e != OK {
					t.Fatal(e)
				}
			}
			if _, e := fs.Sync(fs.Root()); e != OK {
				t.Fatal(e)
			}
			fs.Crash()
			if got, ok := read(fs, "c"); !ok || got != c.want {
				t.Fatalf("c is %d bytes %.8q (present %v), want %d bytes %.8q", len(got), got, ok, len(c.want), c.want)
			}
		})
	}
}

// Property: for any sequence of truncates and commits, each commit cuts
// the durable data at the lowest size truncated to since the commit
// before and grows it with zeros to the last size; a truncate after the
// last commit is lost at the crash. The reference model below is written
// from that rule alone.
func TestSizeCommitTruncateSequences(t *testing.T) {
	pinDelays(t)
	sizes := []int64{0, 1000, 2048, 4096, 6000, sizeMiB}
	r := rand.New(rand.NewPCG(7, 7))
	for i := 0; i < 300; i++ {
		p := sizeProfiles[i%2]
		fs, _, a := sizeDisk(t, Mode{FS: p})
		ref := []byte(sizeOrig)
		var plan []string
		low, last, logged := int64(0), int64(0), false
		commit := func() {
			otherFsync(t, fs)
			plan = append(plan, "commit")
			nd := make([]byte, last)
			copy(nd, ref[:min(int64(len(ref)), low)])
			ref, logged = nd, false
		}
		for n := 1 + r.IntN(6); n > 0; n-- {
			if logged && r.IntN(3) == 0 {
				commit()
				continue
			}
			sz := sizes[r.IntN(len(sizes))]
			if e := fs.Truncate(a, sz); e != OK {
				t.Fatal(e)
			}
			plan = append(plan, fmt.Sprint(sz))
			if !logged {
				low = sz
			}
			low, last, logged = min(low, sz), sz, true
		}
		if logged && r.IntN(2) == 0 {
			commit()
		}
		fs.Crash()
		if got, ok := read(fs, "a"); !ok || got != string(ref) {
			t.Fatalf("%v %v: a is %d bytes with %d o-bytes, want %d with %d", p, plan, len(got), strings.Count(got, "o"),
				len(ref), strings.Count(string(ref), "o"))
		}
	}
}

// After the commit the grown range is durable zeros like the page cache's
// hole, so a torn crash has nothing of it to tear: the crash keeps exactly
// 1 MiB and reports the sectors of a run without the truncate. The crash
// is 1 s before a's writeback timer, inside fsProfile.flight, so a dirty
// sector of a would be in flight.
func TestSizeCommitTornNotTorn(t *testing.T) {
	m := Mode{FS: FSExt4, Torn: true, TornProfile: TornOrdered}
	run := func(seed uint64, trunc bool, at int64) (CrashReport, *FS, int64) {
		var now int64
		fs := newFS(m, seed)
		fs.Clock = func() int64 { return now }
		a := put(t, fs, "a", sizeOrig)
		if _, e := fs.Sync(a); e != OK {
			t.Fatal(e)
		}
		if trunc {
			if e := fs.Truncate(a, sizeMiB); e != OK {
				t.Fatal(e)
			}
		}
		otherFsync(t, fs)
		wb := a.wbAt
		now = at
		if at == 0 {
			now = wb - int64(time.Second)
		}
		return fs.Crash(), fs, wb
	}
	for seed := uint64(1); seed <= 200; seed++ {
		rep, fs, wb := run(seed, true, 0)
		if wb < int64(2*time.Second) {
			t.Fatalf("seed %d: a's writeback timer %d ns, want one past 2 s", seed, wb)
		}
		ctl, _, _ := run(seed, false, wb-int64(time.Second))
		if got, ok := read(fs, "a"); !ok || len(got) != sizeMiB {
			t.Fatalf("seed %d: a is %d bytes (present %v), want 1 MiB", seed, len(got), ok)
		}
		if rep.DirtySectors != ctl.DirtySectors || rep.KeptSectors != ctl.KeptSectors {
			t.Fatalf("seed %d: sectors kept %d/%d, without the truncate %d/%d", seed,
				rep.KeptSectors, rep.DirtySectors, ctl.KeptSectors, ctl.DirtySectors)
		}
	}
}

// Only the sectors of the grown range that lie wholly in a hole and wholly
// at or past the durable data the commit keeps become clean: a sector
// written since, one that ends past the pending size, and one the old
// durable data kept below a shrink reaches stay dirty.
func TestSizeCommitHoleBoundaries(t *testing.T) {
	pinDelays(t)
	const ss = 512
	t.Run("written", func(t *testing.T) {
		fs, _, a := sizeDisk(t, Mode{FS: FSExt4})
		if e := fs.Truncate(a, sizeMiB); e != OK {
			t.Fatal(e)
		}
		if _, e := fs.WriteAt(a, []byte("x"), 600*ss+10); e != OK {
			t.Fatal(e)
		}
		otherFsync(t, fs)
		if _, d := a.dirty[600]; !d || len(a.dirty) != 1 {
			t.Errorf("dirty sectors %d (600 dirty %v), want only 600, the one written after the truncate", len(a.dirty), d)
		}
	})
	t.Run("past the pending size", func(t *testing.T) {
		fs, _, a := sizeDisk(t, Mode{FS: FSExt4})
		if e := fs.Truncate(a, sizeMiB+100); e != OK {
			t.Fatal(e)
		}
		if _, e := fs.WriteAt(a, []byte("x"), 2*sizeMiB); e != OK {
			t.Fatal(e)
		}
		otherFsync(t, fs)
		if _, d := a.dirty[sizeMiB/ss]; !d {
			t.Errorf("sector %d (ends past the pending size) clean, want dirty", sizeMiB/ss)
		}
		if _, d := a.dirty[sizeMiB/ss-1]; d {
			t.Errorf("sector %d (inside the pending size, a hole) dirty, want clean", sizeMiB/ss-1)
		}
	})
	t.Run("below the old durable size", func(t *testing.T) {
		fs, _ := wbDisk(t, Mode{FS: FSExt4})
		a := put(t, fs, "a", strings.Repeat("o", 700))
		if _, e := fs.Sync(a); e != OK {
			t.Fatal(e)
		}
		for _, n := range []int64{600, sizeMiB} {
			if e := fs.Truncate(a, n); e != OK {
				t.Fatal(e)
			}
		}
		otherFsync(t, fs)
		if _, d := a.dirty[1]; !d {
			t.Error("sector 1 (the old durable data kept below the shrink reaches into it) clean, want dirty")
		}
		if _, d := a.dirty[2]; d {
			t.Error("sector 2 (past the shrink, a hole) dirty, want clean")
		}
		if len(a.dur) != sizeMiB || strings.Count(string(a.dur), "o") != 600 {
			t.Errorf("durable %d bytes with %d o-bytes, want 1 MiB with 600", len(a.dur), strings.Count(string(a.dur), "o"))
		}
	})
	t.Run("between the shrink and the old durable end", func(t *testing.T) {
		fs, _, a := sizeDisk(t, Mode{FS: FSExt4}) // 4096 bytes: sectors 0-7
		for _, n := range []int64{600, sizeMiB} {
			if e := fs.Truncate(a, n); e != OK {
				t.Fatal(e)
			}
		}
		otherFsync(t, fs)
		for s := int64(2); s < 8; s++ {
			if _, d := a.dirty[s]; d {
				t.Errorf("sector %d (old durable data the commit cut, now a hole) dirty, want clean", s)
			}
		}
	})
}

// The pending size is cleared by the file's own data persist and by a
// crash; a crash loses it, and a truncate after the crash is pending again.
func TestSizeCommitClears(t *testing.T) {
	pinDelays(t)
	t.Run("persistFile", func(t *testing.T) {
		// a's writeback timer (30 s, from a write at 0 s) runs before the
		// commit the truncate at 28 s opened (33.1 s).
		fs, now := wbDisk(t, Mode{FS: FSExt4})
		a := put(t, fs, "a", sizeOrig)
		b := put(t, fs, "b", "bb")
		if _, e := fs.Sync(fs.Root()); e != OK {
			t.Fatal(e)
		}
		*now = int64(28 * time.Second)
		if e := fs.Truncate(a, sizeMiB); e != OK {
			t.Fatal(e)
		}
		if !a.sizePending || len(fs.sizePend) != 1 {
			t.Fatalf("after the truncate: a pending %v, list %d; want true, 1", a.sizePending, len(fs.sizePend))
		}
		*now = int64(31 * time.Second)
		if _, e := fs.WriteAt(b, []byte("B"), 0); e != OK { // ticks: a's writeback at 30 s
			t.Fatal(e)
		}
		if a.wbAt != 0 || a.sizePending {
			t.Errorf("after a's writeback: wbAt %d, pending %v; want 0, false", a.wbAt, a.sizePending)
		}
	})
	t.Run("crash", func(t *testing.T) {
		fs, _, a := sizeDisk(t, Mode{FS: FSExt4})
		if e := fs.Truncate(a, sizeMiB); e != OK {
			t.Fatal(e)
		}
		fs.Crash()
		if a.sizePending || fs.sizePend != nil {
			t.Fatalf("after the crash: a pending %v, list %d; want false, nil", a.sizePending, len(fs.sizePend))
		}
		otherFsync(t, fs)
		fs.Crash()
		wantA(t, fs, len(sizeOrig), "the crash lost the transaction holding the size")
		a, _ = fs.Lookup(fs.Root(), "a")
		if e := fs.Truncate(a, sizeMiB); e != OK {
			t.Fatal(e)
		}
		otherFsync(t, fs)
		fs.Crash()
		wantA(t, fs, sizeMiB, "a truncate after the crash is pending again")
	})
}

// A replacing rename's snapshot lands before the size: the commit applies
// the rename (applySnap) and then the size the later truncate gave.
func TestSizeCommitRenameThenTruncate(t *testing.T) {
	pinDelays(t)
	fs, _, a := sizeDisk(t, Mode{FS: FSExt4})
	c := put(t, fs, "c", "cc")
	if _, e := fs.Sync(c); e != OK {
		t.Fatal(e)
	}
	if e := fs.Rename(fs.Root(), "a", fs.Root(), "c"); e != OK {
		t.Fatal(e)
	}
	if e := fs.Truncate(a, sizeMiB); e != OK {
		t.Fatal(e)
	}
	if _, e := fs.Sync(fs.Root()); e != OK {
		t.Fatal(e)
	}
	fs.Crash()
	got, ok := read(fs, "c")
	if !ok || len(got) != sizeMiB || !strings.HasPrefix(got, sizeOrig) {
		t.Fatalf("c is %d bytes (present %v), want 1 MiB starting with a's data", len(got), ok)
	}
}

// A size committed once leaves the file ready for the next one: a second
// growth after the first commit is carried by the second commit.
func TestSizeCommitTwoCommits(t *testing.T) {
	pinDelays(t)
	fs, _, a := sizeDisk(t, Mode{FS: FSExt4})
	for _, n := range []int64{sizeMiB, 2 * sizeMiB} {
		if e := fs.Truncate(a, n); e != OK {
			t.Fatal(e)
		}
		otherFsync(t, fs)
	}
	fs.Crash()
	wantA(t, fs, 2*sizeMiB, "the second commit carried the second size")
}

// A replacing rename made after the truncate carries the grown size in its
// snapshot (applySnap), so the size pass has nothing left to do; a later
// growth is still carried by the next commit.
func TestSizeCommitTruncateThenRename(t *testing.T) {
	pinDelays(t)
	fs, _, a := sizeDisk(t, Mode{FS: FSExt4})
	c := put(t, fs, "c", "cc")
	if _, e := fs.Sync(c); e != OK {
		t.Fatal(e)
	}
	if e := fs.Truncate(a, sizeMiB); e != OK {
		t.Fatal(e)
	}
	if e := fs.Rename(fs.Root(), "a", fs.Root(), "c"); e != OK {
		t.Fatal(e)
	}
	if _, e := fs.Sync(fs.Root()); e != OK {
		t.Fatal(e)
	}
	if got := len(a.dur); got != sizeMiB || fs.Stats.SizeCommitted != 0 || a.sizePending {
		t.Fatalf("after the commit: durable %d bytes, SizeCommitted %d, pending %v; want 1 MiB from the snapshot, 0, false",
			got, fs.Stats.SizeCommitted, a.sizePending)
	}
	if e := fs.Truncate(a, 2*sizeMiB); e != OK {
		t.Fatal(e)
	}
	if _, e := fs.Sync(fs.Root()); e != OK {
		t.Fatal(e)
	}
	fs.Crash()
	if got, ok := read(fs, "c"); !ok || len(got) != 2*sizeMiB {
		t.Fatalf("c is %d bytes (present %v), want 2 MiB", len(got), ok)
	}
}

// A snapshot taken while a size is pending carries it: the copy's next
// commit makes the size durable on the copy's inode, and the original's
// pending size stays its own.
func TestSizeCommitClone(t *testing.T) {
	pinDelays(t)
	for _, p := range sizeProfiles {
		t.Run(p.String(), func(t *testing.T) {
			fs, now, a := sizeDisk(t, Mode{FS: p})
			if e := fs.Truncate(a, sizeMiB); e != OK {
				t.Fatal(e)
			}
			c, mapIn := fs.Clone(newFS(Mode{}, 2).Rng())
			c.Clock = func() int64 { return *now }
			ca := mapIn(a)
			if !ca.sizePending || ca.sizePend != sizeMiB || len(c.sizePend) != 1 || c.sizePend[0] != ca {
				t.Fatalf("clone: a pending %v size %d, list %d (holds the copy's inode %v); want true, %d, 1, true",
					ca.sizePending, ca.sizePend, len(c.sizePend), len(c.sizePend) == 1 && c.sizePend[0] == ca, sizeMiB)
			}
			otherFsync(t, c)
			if !a.sizePending || len(fs.sizePend) != 1 {
				t.Errorf("the copy's commit changed the original: pending %v, list %d", a.sizePending, len(fs.sizePend))
			}
			c.Crash()
			wantA(t, c, sizeMiB, "the copy's commit carried the snapshot's pending size")
		})
	}
}

// zfill is the first n bytes of s, then zeros up to n.
func zfill(s string, n int) string {
	if n <= len(s) {
		return s[:n]
	}
	return s + strings.Repeat("\x00", n-len(s))
}

// baseModes are the disks the commit-base rows run on: ext4, and XFS
// under TornOrdered, carry a replacing rename's snapshot (Rename,
// applySnap); XFS by default does not, the control.
var baseModes = []struct {
	name  string
	m     Mode
	carry bool
}{
	{"ext4", Mode{FS: FSExt4}, true},
	{"xfs", Mode{FS: FSXFS}, false},
	{"xfs-ordered", Mode{FS: FSXFS, Torn: true, TornProfile: TornOrdered}, true},
}

// wantDurable fsyncs the root directory, which commits the transaction,
// then checks in's durable data and, on a disk without torn crashes,
// name's content after a crash: both must be want.
func wantDurable(t *testing.T, fs *FS, m Mode, in *Inode, name, want string) {
	t.Helper()
	syncRoot(t, fs)
	if got := string(in.dur); got != want {
		t.Fatalf("after the commit %s is durable at %d bytes %.8q, want %d bytes %.8q (pending %v)",
			name, len(got), got, len(want), want, in.sizePending)
	}
	if m.Torn {
		return // a torn crash may keep data written after the commit
	}
	fs.Crash()
	if got, ok := read(fs, name); !ok || got != want {
		t.Fatalf("after the crash %s is %d bytes %.8q (present %v), want %d bytes %.8q", name, len(got), got, ok, len(want), want)
	}
}

func sizeWrite(t *testing.T, fs *FS, in *Inode, s string) {
	t.Helper()
	if _, e := fs.WriteAt(in, []byte(s), 0); e != OK {
		t.Fatal(e)
	}
}

func sizeRename(t *testing.T, fs *FS, from, to string) {
	t.Helper()
	if e := fs.Rename(fs.Root(), from, fs.Root(), to); e != OK {
		t.Fatal(e)
	}
}

func sizeTrunc(t *testing.T, fs *FS, in *Inode, n int) {
	t.Helper()
	if e := fs.Truncate(in, int64(n)); e != OK {
		t.Fatal(e)
	}
}

// A truncate is measured against the size the commit gives the file
// before its sizes apply (durAtCommit), not the durable size before the
// commit (review 1962 N1). Each row is one way those differ, or a control
// where they do not; the truncate sizes are the old durable size, the
// snapshot's, 0, and a growth. Rows rename and new-file-rename hold the
// review's probe cells (ext4, to=4096 and to=0).
func TestSizeCommitBase(t *testing.T) {
	pinDelays(t)
	w8 := strings.Repeat("w", 8192)
	for _, bm := range baseModes {
		for _, n := range []int{4096, 8192, 0, sizeMiB} {
			// A carry rename, nothing pending before it: the snapshot
			// (8192 "w") is the base, not a's durable 4096 "o".
			t.Run(fmt.Sprintf("%s/rename/to=%d", bm.name, n), func(t *testing.T) {
				fs, _, a := sizeDisk(t, bm.m)
				put(t, fs, "c", "cc")
				syncRoot(t, fs)
				sizeWrite(t, fs, a, w8)
				sizeRename(t, fs, "a", "c")
				sizeTrunc(t, fs, a, n)
				want := zfill(sizeOrig, n)
				if bm.carry {
					want = zfill(w8, n)
				}
				wantDurable(t, fs, bm.m, a, "c", want)
			})
			// A carry rename with a shrink pending before it (the rename
			// rebases the pending size on the snapshot).
			t.Run(fmt.Sprintf("%s/shrink-rename/to=%d", bm.name, n), func(t *testing.T) {
				fs, _, a := sizeDisk(t, bm.m)
				put(t, fs, "c", "cc")
				syncRoot(t, fs)
				sizeTrunc(t, fs, a, 0)
				sizeWrite(t, fs, a, w8)
				sizeRename(t, fs, "a", "c")
				sizeTrunc(t, fs, a, n)
				want := zfill("", n)
				if bm.carry {
					want = zfill(w8, n)
				}
				wantDurable(t, fs, bm.m, a, "c", want)
			})
		}
		w1 := strings.Repeat("w", 100)
		for _, n := range []int{0, 50, 100, sizeMiB} {
			// A new file (durable empty, its name pending) renamed over a
			// durable one: the snapshot (100 "w") is the base.
			t.Run(fmt.Sprintf("%s/new-file-rename/to=%d", bm.name, n), func(t *testing.T) {
				fs, _, _ := sizeDisk(t, bm.m)
				put(t, fs, "c", "cc")
				syncRoot(t, fs)
				x := put(t, fs, "x", w1)
				sizeRename(t, fs, "x", "c")
				sizeTrunc(t, fs, x, n)
				want := zfill("", n)
				if bm.carry {
					want = zfill(w1, n)
				}
				wantDurable(t, fs, bm.m, x, "c", want)
			})
			// A new file, no rename: the base is its empty durable data.
			t.Run(fmt.Sprintf("%s/new-file/to=%d", bm.name, n), func(t *testing.T) {
				fs, _, _ := sizeDisk(t, bm.m)
				x := put(t, fs, "x", w1)
				sizeTrunc(t, fs, x, n)
				wantDurable(t, fs, bm.m, x, "x", zfill("", n))
			})
		}
		// A pending growth, then back to the durable size: nothing logged.
		t.Run(bm.name+"/grow-back", func(t *testing.T) {
			fs, _, a := sizeDisk(t, bm.m)
			sizeTrunc(t, fs, a, sizeMiB)
			sizeTrunc(t, fs, a, 4096)
			wantDurable(t, fs, bm.m, a, "a", sizeOrig)
		})
		// A pending shrink, then back to the durable size: the shrink stays.
		t.Run(bm.name+"/shrink-back", func(t *testing.T) {
			fs, _, a := sizeDisk(t, bm.m)
			sizeTrunc(t, fs, a, 0)
			sizeTrunc(t, fs, a, 4096)
			wantDurable(t, fs, bm.m, a, "a", zfill("", 4096))
		})
		// Two carry renames of a: the last snapshot (12288 "w") is the
		// base, not the first (8192 "w").
		t.Run(bm.name+"/two-renames", func(t *testing.T) {
			fs, _, a := sizeDisk(t, bm.m)
			put(t, fs, "c", "cc")
			put(t, fs, "d", "dd")
			syncRoot(t, fs)
			sizeWrite(t, fs, a, w8)
			sizeRename(t, fs, "a", "c")
			sizeWrite(t, fs, a, strings.Repeat("w", 12288))
			sizeRename(t, fs, "c", "d")
			sizeTrunc(t, fs, a, 8192)
			want := zfill(sizeOrig, 8192)
			if bm.carry {
				want = w8
			}
			wantDurable(t, fs, bm.m, a, "d", want)
		})
		// A carry rename, then another journal op: the walk finds the
		// rename behind the last op.
		t.Run(bm.name+"/rename-then-link", func(t *testing.T) {
			fs, _, a := sizeDisk(t, bm.m)
			put(t, fs, "c", "cc")
			syncRoot(t, fs)
			sizeWrite(t, fs, a, w8)
			sizeRename(t, fs, "a", "c")
			put(t, fs, "z", "zz")
			sizeTrunc(t, fs, a, 4096)
			want := sizeOrig
			if bm.carry {
				want = w8[:4096]
			}
			wantDurable(t, fs, bm.m, a, "c", want)
		})
		// A new file made durable by a committed carry rename (100 "w",
		// never persisted itself), then renamed to a new name, which
		// carries nothing: that rename does not set the base.
		t.Run(bm.name+"/plain-rename", func(t *testing.T) {
			fs, _, _ := sizeDisk(t, bm.m)
			put(t, fs, "c", "cc")
			syncRoot(t, fs)
			x := put(t, fs, "x", strings.Repeat("w", 100))
			sizeRename(t, fs, "x", "c")
			syncRoot(t, fs)
			sizeRename(t, fs, "c", "e")
			sizeTrunc(t, fs, x, 0)
			if x.persistSeq != 0 || (bm.carry && len(x.dur) != 100) {
				t.Fatalf("persistSeq %d, durable %d bytes: want 0 and the snapshot's 100", x.persistSeq, len(x.dur))
			}
			wantDurable(t, fs, bm.m, x, "e", "")
		})
		// Another file's carry rename (snapshot 2 bytes) is pending: a's
		// base is its own 4096.
		t.Run(bm.name+"/other-rename", func(t *testing.T) {
			fs, _, a := sizeDisk(t, bm.m)
			put(t, fs, "c", "cc")
			syncRoot(t, fs)
			put(t, fs, "y", "yy")
			sizeRename(t, fs, "y", "c")
			sizeTrunc(t, fs, a, 2)
			wantDurable(t, fs, bm.m, a, "a", "oo")
		})
	}
}

// A carry rename whose snapshot a writeback superseded (snapApplies is
// false) does not set the base: the persisted data does. a is written at
// 0 s, renamed and written again at 26 s, and its writeback at 30 s
// persists 12288 "w" before the commit (ext4 31.1 s, XFS 56 s).
func TestSizeCommitBaseSnapSuperseded(t *testing.T) {
	pinDelays(t)
	for _, bm := range baseModes {
		for _, n := range []int{8192, 12288} {
			t.Run(fmt.Sprintf("%s/to=%d", bm.name, n), func(t *testing.T) {
				fs, now, a := sizeDisk(t, bm.m)
				put(t, fs, "c", "cc")
				syncRoot(t, fs)
				sizeWrite(t, fs, a, strings.Repeat("w", 8192))
				*now = int64(26 * time.Second)
				sizeRename(t, fs, "a", "c")
				sizeWrite(t, fs, a, strings.Repeat("w", 12288))
				*now = int64(30 * time.Second)
				p := a.persistSeq
				sizeTrunc(t, fs, a, n) // ticks first: the writeback persists a
				if a.persistSeq == p || len(fs.journal) == 0 {
					t.Fatalf("persistSeq %d (was %d), journal %d: want the writeback done and the rename pending", a.persistSeq, p, len(fs.journal))
				}
				wantDurable(t, fs, bm.m, a, "c", strings.Repeat("w", n))
			})
		}
	}
}

// A commit of a shrink to a size above 0 after a truncate to 0 makes the
// truncate durable (truncDur), so a torn crash never cuts the file below
// the committed size (review 1962 N2).
func TestSizeCommitTornAfterShrinkCommit(t *testing.T) {
	for _, p := range sizeProfiles {
		t.Run(p.String(), func(t *testing.T) {
			m := Mode{FS: p, Torn: true, TornProfile: TornOrdered}
			below := 0
			ws := map[int]bool{} // the counts of new bytes kept: more than one shows the crash tore a
			for seed := uint64(1); seed <= 200; seed++ {
				var now int64
				fs := newFS(m, seed)
				fs.Clock = func() int64 { return now }
				a := put(t, fs, "a", sizeOrig)
				if _, e := fs.Sync(a); e != OK {
					t.Fatal(e)
				}
				sizeTrunc(t, fs, a, 0)
				sizeTrunc(t, fs, a, 2048)
				sizeWrite(t, fs, a, strings.Repeat("w", 2048))
				otherFsync(t, fs)
				now = a.wbAt - int64(time.Second)
				fs.Crash()
				got, ok := read(fs, "a")
				if !ok || len(got) < 2048 {
					below++
				}
				ws[strings.Count(got, "w")] = true
			}
			if len(ws) < 2 {
				t.Fatalf("every seed kept the same new bytes (%v): no torn crash, the test is vacuous", ws)
			}
			if below != 0 {
				t.Fatalf("of 200 seeds, %d cut a below the committed 2048", below)
			}
		})
	}
}
