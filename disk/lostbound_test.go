package disk

import (
	"testing"
	"time"
)

// E1(b): under -fs ext4 and xfs a lost fsync (-lostfsync) is rescued as an
// absent fsync is (row D2, d2-*.json's nofsync variants; TestGrounding_D2
// checks the outcomes against the fixtures): names at the next periodic
// commit, data at periodic writeback. These tests pin the shape of
// etcdraft seeds 26973 and 83807 (lying fsyncs at 0 s, power loss 9-12 s
// later) and the lost-fsync tag, which a crash now raises only while a
// lost fsync is not yet rescued.

// lostDisk is a disk under profile p on which every fsync is lost
// (-lostfsync 1), with a settable clock.
func lostDisk(t *testing.T, p FSProfile) (*FS, *int64) {
	t.Helper()
	return wbDisk(t, Mode{FS: p, LostFsyncProb: 1})
}

// lostWAL is the etcdraft 26973 shape: at 0 s a file is created and
// written, then it and its directory are fsynced, and both fsyncs lie.
func lostWAL(t *testing.T, fs *FS, data string) *Inode {
	t.Helper()
	in := put(t, fs, "wal", data)
	if !fs.Fsync(in) || !fs.Fsync(fs.inodes[fs.root]) {
		t.Fatal("an fsync was not lost at -lostfsync 1")
	}
	return in
}

// lostDurable is "keep" holding s, durable (its fsyncs not lost).
func lostDurable(t *testing.T, fs *FS, s string) *Inode {
	t.Helper()
	p := fs.mode.LostFsyncProb
	fs.mode.LostFsyncProb = 0
	in := put(t, fs, "keep", s)
	fs.Fsync(in)
	fs.Fsync(fs.inodes[fs.root])
	fs.mode.LostFsyncProb = p
	return in
}

type lostCrash struct {
	at   time.Duration
	name bool   // the WAL name survives
	data string // its content, if it does
	tag  bool   // the crash raises lost-fsync
}

// The 26973 shape on each profile: the name comes back with ext4's 5.1 s
// commit (zeros until writeback at 30 s) and with XFS's 30 s commit; the
// tag stays until both name and data are rescued. Under posix nothing comes
// back.
func TestLostFsyncRescuedByPeriodicCommit(t *testing.T) {
	pinDelays(t)
	for _, tc := range []struct {
		p      FSProfile
		crashs []lostCrash
	}{
		{FSExt4, []lostCrash{{5 * time.Second, false, "", true}, {9 * time.Second, true, "\x00\x00\x00\x00\x00", true},
			{12 * time.Second, true, "\x00\x00\x00\x00\x00", true}, {31 * time.Second, true, "entry", false}}},
		{FSXFS, []lostCrash{{12 * time.Second, false, "", true}, {31 * time.Second, true, "entry", false}}},
		{FSPosix, []lostCrash{{12 * time.Second, false, "", true}, {time.Hour, false, "", true}}},
	} {
		for _, c := range tc.crashs {
			fs, now := lostDisk(t, tc.p)
			lostWAL(t, fs, "entry")
			*now = int64(c.at)
			rep := fs.Crash()
			got, ok := read(fs, "wal")
			if ok != c.name || got != c.data {
				t.Errorf("%v, crash at %v: wal %q %v, want %q %v", tc.p, c.at, got, ok, c.data, c.name)
			}
			if hasTag(rep, TagLostFsync) != c.tag {
				t.Errorf("%v, crash at %v: lost-fsync tag %v, want %v", tc.p, c.at, !c.tag, c.tag)
			}
		}
	}
}

// A lost directory fsync is rescued when the names it should have
// committed commit, not before.
func TestLostDirFsyncTagUntilCommit(t *testing.T) {
	fs, now := lostDisk(t, FSExt4)
	lostDurable(t, fs, "old")
	*now = int64(10 * time.Second)
	put(t, fs, "new", "") // empty: no data to rescue
	fs.Fsync(fs.inodes[fs.root])
	c, _ := fs.Clone(newFS(Mode{}, 2).Rng())
	c.Clock = func() int64 { return int64(15 * time.Second) } // before 10 + 5.1 s
	if rep := c.Crash(); !hasTag(rep, TagLostFsync) {
		t.Error("crash before the commit: no lost-fsync tag")
	}
	c, _ = fs.Clone(newFS(Mode{}, 2).Rng())
	c.Clock = func() int64 { return int64(16 * time.Second) }
	if rep := c.Crash(); hasTag(rep, TagLostFsync) {
		t.Error("clone, crash after the commit: lost-fsync tag")
	}
	*now = int64(16 * time.Second)
	if rep := fs.Crash(); hasTag(rep, TagLostFsync) {
		t.Error("crash after the commit rescued the names: lost-fsync tag")
	}
	if _, ok := read(fs, "new"); !ok {
		t.Error("the committed name is gone")
	}
}

// A file's lost fsync is rescued by a later successful fsync too.
func TestLostFsyncRescuedByLaterFsync(t *testing.T) {
	fs, now := lostDisk(t, FSExt4)
	in := lostDurable(t, fs, "old")
	*now = int64(10 * time.Second)
	fs.WriteAt(in, []byte("new"), 0)
	fs.Fsync(in) // lost
	*now = int64(11 * time.Second)
	fs.mode.LostFsyncProb = 0
	fs.Fsync(in)
	if rep := fs.Crash(); hasTag(rep, TagLostFsync) {
		t.Error("lost-fsync tag after a later fsync persisted the data")
	}
}

// A lost fsync of a clean file had nothing to persist: no tag.
func TestLostFsyncCleanFileNoTag(t *testing.T) {
	fs, _ := lostDisk(t, FSExt4)
	in := lostDurable(t, fs, "old")
	fs.Fsync(in)
	if rep := fs.Crash(); hasTag(rep, TagLostFsync) {
		t.Error("lost-fsync tag for an fsync with nothing to persist")
	}
}

// The tag follows the clone, and a crash forgets the lost fsyncs it
// reported.
func TestLostFsyncCloneAndCrash(t *testing.T) {
	fs, now := lostDisk(t, FSExt4)
	in := lostDurable(t, fs, "old")
	*now = int64(10 * time.Second)
	fs.WriteAt(in, []byte("new"), 0)
	fs.Fsync(in)
	c, _ := fs.Clone(newFS(Mode{}, 2).Rng())
	c.Clock = func() int64 { return int64(11 * time.Second) }
	if rep := c.Crash(); !hasTag(rep, TagLostFsync) {
		t.Error("clone: no lost-fsync tag")
	}
	*now = int64(11 * time.Second)
	fs.Crash()
	fs.mode.LostFsyncProb = 0
	*now = int64(12 * time.Second)
	if rep := fs.Crash(); hasTag(rep, TagLostFsync) {
		t.Error("second crash re-raised a lost fsync the first crash lost")
	}
}

// The list keeps only unrescued fsyncs: a long run with every fsync lost
// does not grow it without bound.
func TestLostFsyncListPruned(t *testing.T) {
	fs, now := lostDisk(t, FSExt4)
	in := lostDurable(t, fs, "old")
	for i := range 1000 {
		*now = int64(i) * int64(time.Second)
		fs.WriteAt(in, []byte{byte(i)}, 0)
		fs.Fsync(in)
	}
	if n := len(fs.lost); n > 40 {
		t.Errorf("%d lost fsyncs kept after 1000 s, want at most one writeback period's", n)
	}
}
