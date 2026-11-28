package disk

import (
	"bytes"
	"testing"
	"time"
)

// The torn truncate cut: which cut sizes a torn crash may keep or drop (tornCut).

// tornCut is one shape of a torn append cut short: dsize durable bytes 'd'
// (synced), then the append; cut is the first byte the append could not
// write (a bad sector, or the first gap after dropped pages). With trunc,
// tornTruncOld durable bytes 'd' are truncated to 0 (not synced) before the
// append, so the file tears as truncate-then-append over durable size 0
// (dsize is 0), and a crash may also keep the old data whole.
type tornCut struct {
	dsize, cut int
	trunc      bool
}

// tornTruncOld is the durable size a trunc shape truncates away; it lies
// above every trunc shape's cap, so a cap taken from len(Inode.dur) in place
// of the truncate's 0 shows as a size past the cap.
const tornTruncOld = 8192

// tornCutCap is the highest size a torn crash may give the shape on fsp
// (old data aside): ext4 the cutting sector's start (a sim choice), xfs the
// start of its page but never below the durable size (FS.tearLimit).
func tornCutCap(fsp FSProfile, c tornCut) int {
	if fsp == FSXFS {
		return max(c.dsize, c.cut/4096*4096)
	}
	return c.cut
}

// tornDurable creates f, makes it durable with c.dsize bytes 'd' (with
// c.trunc, tornTruncOld bytes, then truncates it to 0 without a sync), and
// leaves the clock at 100 s.
func tornDurable(t *testing.T, fsp FSProfile, seed uint64, c tornCut) (*FS, *Inode) {
	t.Helper()
	fs, now := tornFS(fsp, seed, time.Millisecond)
	*now = 100 * sec
	f := mustOpen(t, fs, "f", create)
	fs.Fsync(fs.Root())
	dsize := c.dsize
	if c.trunc {
		dsize = tornTruncOld
	}
	if dsize > 0 {
		fs.WriteAt(f, bytes.Repeat([]byte{'d'}, dsize), 0)
		if _, e := fs.Sync(f); e != 0 || len(f.dur) != dsize {
			t.Fatalf("fs %d seed %d: setup: sync %v dur %d", fsp, seed, e, len(f.dur))
		}
	}
	if c.trunc {
		if e := fs.Truncate(f, 0); e != OK || c.dsize != 0 {
			t.Fatalf("fs %d %+v seed %d: setup: truncate %v", fsp, c, seed, e)
		}
	}
	return fs, f
}

// A torn append that a bad sector cuts short never gets a size over the cut,
// nor under the durable size: on ext4 the size stops at the bad sector's
// start, on xfs at the start of its page or at the durable size, whichever is
// higher (tornCutCap). The shapes cover a new file (review r0 item 1: 4096
// bytes, sector 3 bad), durable data ending on a sector (2048) and inside one
// (1000), a cut in the second page, where the xfs floor lies above the
// durable size, and a truncate to 0 of 8192 durable bytes rewritten whole
// with sector 11 bad (trunc: the cap counts from size 0, not from the old
// 8192; review r2 item 1). Below the size every byte is the durable data, then the data
// (xfs) or the data up to the kept end and zeros after it (ext4's sizeAhead
// line, which stays below the cut too). Every seed's appended sectors that
// survived lie below the size.
func TestTearOrderedBadCutSize(t *testing.T) {
	for _, c := range []tornCut{{0, 1536, false}, {2048, 3072, false}, {1000, 1536, false}, {2048, 6144, false}, {0, 5632, true}} {
		for _, fsp := range []FSProfile{FSExt4, FSXFS} {
			full, old := 0, 0
			for seed := uint64(0); seed < 64; seed++ {
				fs, f := tornDurable(t, fsp, seed, c)
				fs.WriteAt(f, bytes.Repeat([]byte{'x'}, 8192-c.dsize), int64(c.dsize))
				fs.AddBadRange(f, int64(c.cut), int64(c.cut)+512)
				data := append([]byte(nil), f.data...)
				fs.SyncBegin(f, 1) // in flight (rule 2)
				rep := fs.Crash()
				got := []byte(fs.Dump()["f"])
				if tornTruncKeptOld(c, got) {
					old++
					continue
				}
				full += tornCutCheck(t, fsp, seed, got, data, c, rep)
			}
			tornCutReached(t, fsp, c, full, old)
		}
	}
}

// The same for the first gap of an append after a failed fsync dropped pages
// (FsyncErrLinux, Inode.dropped): the sector at cut holds dropped bytes, the
// sectors before and after it are dirty, so the append ends at cut. Shapes:
// a new file (cut 512), durable data ending on a sector (2048, cut 2560) and
// inside one (1000, cut 1536), a cut in the second page (2048, cut 5120),
// and the trunc shape: 8192 durable bytes truncated to 0, the failed fsync
// (which leaves the truncate unsynced), then the rewrite around cut 5632.
func TestTearOrderedDroppedCutSize(t *testing.T) {
	for _, c := range []tornCut{{0, 512, false}, {2048, 2560, false}, {1000, 1536, false}, {2048, 5120, false}, {0, 5632, true}} {
		for _, fsp := range []FSProfile{FSExt4, FSXFS} {
			full, old := 0, 0
			for seed := uint64(0); seed < 64; seed++ {
				fs, f := tornDurable(t, fsp, seed, c)
				fs.mode.FsyncErr = FsyncErrLinux
				fs.WriteAt(f, bytes.Repeat([]byte{'b'}, 512), int64(c.cut))
				fs.Hook = func(Errno, bool, bool) Errno { return EIO }
				_, e := fs.Sync(f)
				fs.Hook = nil
				if unsynced := f.truncSeq != f.truncDur; e != EIO || !f.dropped || unsynced != c.trunc {
					t.Fatalf("fs %d %+v seed %d: setup: fsync %v dropped %v truncate unsynced %v", fsp, c, seed, e, f.dropped, unsynced)
				}
				fs.WriteAt(f, bytes.Repeat([]byte{'a'}, c.cut-c.dsize), int64(c.dsize))
				fs.WriteAt(f, bytes.Repeat([]byte{'c'}, 512), int64(c.cut)+512)
				data := append([]byte(nil), f.data...)
				fs.SyncBegin(f, 1) // in flight (rule 2)
				rep := fs.Crash()
				got := []byte(fs.Dump()["f"])
				if tornTruncKeptOld(c, got) {
					old++
					continue
				}
				full += tornCutCheck(t, fsp, seed, got, data, c, rep)
			}
			tornCutReached(t, fsp, c, full, old)
		}
	}
}

// tornTruncKeptOld reports whether got is a trunc shape's old durable data
// whole (the crash did not keep the truncate).
func tornTruncKeptOld(c tornCut, got []byte) bool {
	return c.trunc && bytes.Equal(got, bytes.Repeat([]byte{'d'}, tornTruncOld))
}

// tornCutReached fails unless some seed of the shape kept the data up to the
// cap (full) and, for a trunc shape, some seed kept the old data whole (old).
func tornCutReached(t *testing.T, fsp FSProfile, c tornCut, full, old int) {
	t.Helper()
	if full == 0 {
		t.Errorf("fs %d %+v: no seed kept the data up to the cap %d", fsp, c, tornCutCap(fsp, c))
	}
	if c.trunc && old == 0 {
		t.Errorf("fs %d %+v: no seed kept the old data whole", fsp, c)
	}
}

// tornCutCheck fails unless got, a torn file's durable bytes, ends at or
// above c.dsize and at or below tornCutCap, holds data's bytes up to its kept
// end (at least c.dsize) and zeros after it, with no zeros at all under xfs
// (no sizeAhead), and rep counts no kept sector at or past the size (all of
// the shapes' dirty sectors are appended ones). It returns 1 when got is
// the data up to the cap, else 0.
func tornCutCheck(t *testing.T, fsp FSProfile, seed uint64, got, data []byte, c tornCut, rep CrashReport) int {
	t.Helper()
	cp := tornCutCap(fsp, c)
	if len(got) < c.dsize {
		t.Fatalf("fs %d %+v seed %d: size %d shrank the durable data", fsp, c, seed, len(got))
	}
	if len(got) > cp {
		t.Fatalf("fs %d %+v seed %d: size %d runs past the cap at %d", fsp, c, seed, len(got), cp)
	}
	z := 0
	for z < len(got) && got[z] == data[z] {
		z++
	}
	if z < c.dsize || bytes.Count(got[z:], []byte{0}) != len(got)-z {
		t.Fatalf("fs %d %+v seed %d: bytes %d-%d are neither the data nor zeros", fsp, c, seed, z, len(got))
	}
	if fsp == FSXFS && z != len(got) {
		t.Fatalf("xfs %+v seed %d: size %d with a zero tail from %d", c, seed, len(got), z)
	}
	if below := (len(got)+511)/512 - c.dsize/512; rep.KeptSectors > below {
		t.Fatalf("fs %d %+v seed %d: %d sectors kept, %d lie below the size %d", fsp, c, seed, rep.KeptSectors, below, len(got))
	}
	if len(got) == cp && bytes.Equal(got, data[:cp]) {
		return 1
	}
	return 0
}
