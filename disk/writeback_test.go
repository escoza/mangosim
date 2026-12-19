package disk

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestFSProfileParse(t *testing.T) {
	for p := range fsProfiles {
		q, err := ParseFSProfile(FSProfile(p).String())
		if err != nil || q != FSProfile(p) || FSProfile(p).Doc() == "" {
			t.Errorf("profile %d: round trip %v %v, doc %q", p, q, err, FSProfile(p).Doc())
		}
	}
	for _, s := range []string{"", "EXT4", "btrfs", "ordered", " posix"} {
		var p FSProfile
		if err := p.UnmarshalText([]byte(s)); err == nil {
			t.Errorf("%q parsed as %v", s, p)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("New accepted an unknown profile")
		}
	}()
	New(Mode{FS: FSProfile(len(fsProfiles))}, nil)
}

// pinDelays makes the -fs profiles draw nothing for their delays for the
// rest of the test: data only (no early or late pick) and no XFS commit
// slack, the 6.1 rules these timer-path tests were written against. The
// union's draws are TestProfileSets'. Tests do not run in parallel (R27),
// so changing the table is safe.
func pinDelays(t *testing.T) {
	t.Helper()
	saved := fsProfiles
	for i := range fsProfiles {
		fsProfiles[i].early, fsProfiles[i].late, fsProfiles[i].commitSlack = 0, 0, 0
	}
	t.Cleanup(func() { fsProfiles = saved })
}

// wbDisk is a disk under p with a settable clock (virtual ns).
func wbDisk(t *testing.T, m Mode) (*FS, *int64) {
	t.Helper()
	var now int64
	fs := newFS(m, 1)
	fs.Clock = func() int64 { return now }
	return fs, &now
}

func put(t *testing.T, fs *FS, path, s string) *Inode {
	t.Helper()
	in := mustOpen(t, fs, path, OpenFlags{Create: true, Write: true})
	if _, e := fs.WriteAt(in, []byte(s), 0); e != OK {
		t.Fatal(e)
	}
	return in
}

func read(fs *FS, path string) (string, bool) {
	in, e := fs.Lookup(fs.Root(), path)
	if e != OK {
		return "", false
	}
	b := make([]byte, fs.Size(in))
	fs.ReadAt(in, b, 0)
	return string(b), true
}

// A periodic commit is one transaction: an op made after the first one
// commits with it (jbd2), not one period after itself.
func TestPeriodicCommitIsOneTransaction(t *testing.T) {
	fs, now := wbDisk(t, Mode{FS: FSExt4})
	put(t, fs, "a", "x")
	*now = int64(5 * time.Second)
	put(t, fs, "b", "y")
	*now = int64(5200 * time.Millisecond)
	fs.Crash()
	for _, p := range []string{"a", "b"} {
		if _, ok := read(fs, p); !ok {
			t.Errorf("%s lost at 5.2 s; the transaction its create joined committed at 5.1 s", p)
		}
	}
}

// Without a clock nothing is ever committed periodically: -fs ext4 is then
// only the D1 rule.
func TestNoClockNoPeriodicCommit(t *testing.T) {
	fs := newFS(Mode{FS: FSExt4}, 1)
	put(t, fs, "a", "x")
	fs.Crash()
	if _, ok := read(fs, "a"); ok {
		t.Error("an un-fsynced file survived on a disk with no clock")
	}
}

// Writeback persists the data as it is when it is due, and a later write
// starts a new period.
func TestWritebackPersistsDueData(t *testing.T) {
	pinDelays(t)
	fs, now := wbDisk(t, Mode{FS: FSXFS})
	in := put(t, fs, "a", "old!")
	*now = int64(31 * time.Second)
	fs.WriteAt(in, []byte("new!"), 0) // ticks first: "old!" is written back at 30 s
	*now = int64(40 * time.Second)
	fs.Crash()
	if got, _ := read(fs, "a"); got != "old!" {
		t.Errorf("after a crash at 40 s: %q, want the data of the 30 s writeback", got)
	}
}

// Under FsyncErr linux the pages a failed fsync dropped are clean, so a
// periodic writeback must not resurrect them (C5).
func TestWritebackKeepsDroppedPagesDropped(t *testing.T) {
	fs, now := wbDisk(t, Mode{FS: FSExt4, FsyncErr: FsyncErrLinux})
	in := put(t, fs, "a", "data")
	fs.Fsync(in) // durable "data"
	fs.WriteAt(in, []byte("lost"), 0)
	fs.SetPicks(map[int]Errno{fs.Ops(): EIO})
	if _, e := fs.Sync(in); e != EIO {
		t.Fatalf("picked fsync: %v", e)
	}
	*now = int64(60 * time.Second)
	fs.Crash()
	if got, _ := read(fs, "a"); got != "data" {
		t.Errorf("writeback persisted pages a failed fsync dropped: %q", got)
	}
}

// Clone carries the pending timers; the copy's clock is its own.
func TestCloneKeepsTimers(t *testing.T) {
	pinDelays(t)
	fs, _ := wbDisk(t, Mode{FS: FSExt4})
	put(t, fs, "a", "abcd")
	c, _ := fs.Clone(newFS(Mode{}, 2).Rng())
	at := int64(31 * time.Second)
	c.Clock = func() int64 { return at }
	c.Crash()
	if got, ok := read(c, "a"); !ok || got != "abcd" {
		t.Errorf("clone after 31 s: %q %v, want the written-back file", got, ok)
	}
}

// Clone (clone.go) copies Inode field by field, so a field added to Inode
// without a line there would be silently zero on every clone. This list is
// the fields clone.go copies; a new field fails here until it is copied
// there and named here.
func TestCloneCopiesEveryInodeField(t *testing.T) {
	copied := []string{"Ino", "Dir", "data", "dur", "dirty", "cache", "ents", "durEnts", "errSeq", "errSeen",
		"holes", "dropped", "persistSeq", "truncSeq", "truncDur", "dirGrown", "lastSyncFailed", "wbAt", "wbIdle", "wbEarly", "wbMap", "wbSnap", "dirtyAt", "syncAt", "writeAt", "pullAt", "commitSize", "floorSize", "wLive", "wDur", "sizeUp", "syncCommit", "looseListed", "renUnsynced", "sizePend", "sizeLow", "sizePending", "growFrom", "growTo", "cutLow", "logMark", "logTo", "baseSet", "baseSize", "baseLow", "baseTrunc", "unlinkedPath",
		"Symlink", "target", "atime", "mtime", "atimeSet", "mtimeSet", "atimeDur", "mtimeDur",
		"atimeDurSet", "mtimeDurSet", "timesPending"}
	var have []string
	for typ, i := reflect.TypeOf(Inode{}), 0; i < typ.NumField(); i++ {
		have = append(have, typ.Field(i).Name)
	}
	if !slices.Equal(have, copied) {
		t.Errorf("Inode fields %v, clone.go copies %v: copy the new field in Clone and list it here", have, copied)
	}
}

// The default (posix) disk's crash text and draws are as before: Mode.FS
// adds nothing to the trace unless set.
func TestFSPosixCrashText(t *testing.T) {
	r := CrashReport{Profile: "posix", FS: "posix"}
	if s := r.String(); bytes.Contains([]byte(s), []byte("fs=")) {
		t.Errorf("posix crash text names the profile: %s", s)
	}
	if s := (CrashReport{FS: "ext4"}).String(); !bytes.HasSuffix([]byte(s), []byte(" fs=ext4")) {
		t.Errorf("ext4 crash text: %s", s)
	}
}

// Under ext4 (zeroSize) a commit makes a new, never-written-back file
// durable as zeros only once a flusher could have mapped it
// (fsProfile.flusher after its first dirtying). A commit before that,
// whether another file's fsync or the periodic timer closes it, leaves the
// file durable empty, and its data still lands at its writeback timer. The
// writes are at 10 s, so a dirtyAt left 0 (never set, or lost by Clone)
// reads as a file 10 s old.
func TestZeroSizeWaitsForFlusher(t *testing.T) {
	pinDelays(t)
	const t0 = int64(10 * time.Second)
	meta := strings.Repeat("m", 43)
	zeros := string(make([]byte, len(meta)))
	at := func(d time.Duration) int64 { return t0 + int64(d) }
	show := func(s string) string {
		if s != "" && strings.Trim(s, "\x00") == "" {
			return fmt.Sprintf("%d zeros", len(s))
		}
		return fmt.Sprintf("%q", s)
	}
	// foreign writes meta and dat at t0, fsyncs dat at sync (its commit
	// links meta too), crashes at crash and returns meta's content; clone
	// runs the fsync and the crash on a Clone made at t0.
	foreign := func(sync, crash int64, clone bool) (string, *FS) {
		t.Helper()
		fs, now := wbDisk(t, Mode{FS: FSExt4})
		*now = t0
		put(t, fs, "meta", meta)
		put(t, fs, "dat", "data")
		if clone {
			fs, _ = fs.Clone(newFS(Mode{}, 2).Rng())
			fs.Clock = func() int64 { return *now }
		}
		*now = sync
		dat, e := fs.Lookup(fs.Root(), "dat")
		if e != OK {
			t.Fatal(e)
		}
		if _, e := fs.Sync(dat); e != OK {
			t.Fatal(e)
		}
		*now = crash
		fs.Crash()
		got, ok := read(fs, "meta")
		if !ok {
			t.Fatalf("meta absent after dat's fsync at +%v; its link rode dat's commit", time.Duration(sync-t0))
		}
		return got, fs
	}
	for _, c := range []struct {
		name         string
		sync, crash  int64
		clone        bool
		want, reason string
	}{
		{"2s", at(2 * time.Second), at(4500 * time.Millisecond), false, "", "a commit 2 s after the write: no flusher mapped meta, i_disksize 0"},
		{"4.999s", at(4999 * time.Millisecond), at(5050 * time.Millisecond), false, "", "a commit just inside the flusher bound"},
		{"5s", at(5 * time.Second), at(5050 * time.Millisecond), false, zeros, "a commit at exactly the flusher bound: zeros"},
		{"6s", at(6 * time.Second), at(6050 * time.Millisecond), false, zeros, "a commit after the flusher bound: zeros"},
		{"2s-full", at(2 * time.Second), at(30100 * time.Millisecond), false, meta, "the data still lands at the 30 s writeback"},
		{"2s-clone", at(2 * time.Second), at(4500 * time.Millisecond), true, "", "Clone keeps the first-dirtied time"},
	} {
		got, fs := foreign(c.sync, c.crash, c.clone)
		if got != c.want {
			t.Errorf("%s: meta %s, want %s: %s", c.name, show(got), show(c.want), c.reason)
		}
		// dat, as old as meta, is zero-sized too until its own fsync
		// persists its data over the zeros.
		if want := 2 * strings.Count(c.want, "\x00") / len(meta); fs.Stats.ZeroSized != want {
			t.Errorf("%s: Stats.ZeroSized %d, want %d (meta and dat)", c.name, fs.Stats.ZeroSized, want)
		}
	}

	// Periodic twin: meta at t0 opens the transaction, late is linked into
	// it at t0+4 s and the timer commits it at t0+5.1 s: meta is 5.1 s old
	// (zeros), late 1.1 s (empty). The crash at t0+20 s applies that commit
	// late (tick), and the ages are the commit's, not the crash's.
	fs, now := wbDisk(t, Mode{FS: FSExt4})
	*now = t0
	put(t, fs, "meta", meta)
	*now = at(4 * time.Second)
	put(t, fs, "late", "late")
	*now = at(20 * time.Second)
	fs.Crash()
	if got, ok := read(fs, "meta"); !ok || got != zeros {
		t.Errorf("periodic: meta %s %v, want 43 zeros (5.1 s old at the commit)", show(got), ok)
	}
	if got, ok := read(fs, "late"); !ok || got != "" {
		t.Errorf("periodic: late %s %v, want present and empty (1.1 s old at the commit)", show(got), ok)
	}
	if fs.Stats.ZeroSized != 1 {
		t.Errorf("periodic: Stats.ZeroSized %d, want 1 (meta only)", fs.Stats.ZeroSized)
	}
}
