package disk

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"
)

// The periodic writeback and commit of -fs ext4|xfs (tick) obey the
// persistent fault states as an explicit fsync does (states.go, review 603
// of PR #350): read-only and shutdown write back and commit nothing, and a
// power loss drops what was dirty; a writeback onto a bad range fails and
// the next fsync reports EIO.

const sec = int64(time.Second)

// faultState is one persistent fault state as the host's fault plan sets
// and clears it; f is the file a bad range goes on.
type faultState struct {
	name       string
	set, clear func(fs *FS, f *Inode)
	// dead: the filesystem writes back and commits nothing (read-only,
	// shutdown); false = the journal commits (bad range, full).
	dead bool
	// dataLost: f's dirty data never becomes durable while the state holds.
	dataLost bool
}

var faultStates = []faultState{
	{"readonly", func(fs *FS, _ *Inode) { fs.SetReadonly(true) }, func(fs *FS, _ *Inode) { fs.SetReadonly(false) }, true, true},
	{"shutdown", func(fs *FS, _ *Inode) { fs.SetShutdown(true) }, func(fs *FS, _ *Inode) { fs.SetShutdown(false) }, true, true},
	{"badrange", func(fs *FS, f *Inode) { fs.AddBadRange(f, 0, 0) }, func(fs *FS, f *Inode) { fs.RemoveBadRange(f.Ino, 0, 0) }, false, true},
	{"full", func(fs *FS, _ *Inode) { fs.SetFull(true) }, func(fs *FS, _ *Inode) { fs.SetFull(false) }, false, false},
}

var periodicProfiles = []FSProfile{FSExt4, FSXFS}

// crashRead is file p after a power loss at time at: its content (the
// rebuilt page cache, so a bad range does not hide it) and whether its name
// survived.
func crashRead(fs *FS, now *int64, at int64, p string) (string, bool) {
	*now = at
	fs.Crash()
	in, e := fs.Lookup(fs.Root(), p)
	if e != OK {
		return "", false
	}
	return string(in.data), true
}

// Review 603 case (a) and (b): an unsynced new file, the filesystem dead
// at 1 s, power loss at 31 s with no op in between. Crash ticks while the
// state still holds, so neither the 30 s writeback nor the commit (5.1 s
// ext4, 30 s XFS) applies, and the file is gone. Case (c) is
// TestWritebackBadRangeFsyncEIO.
func TestWritebackDeadFSPowerLoss(t *testing.T) {
	for _, p := range periodicProfiles {
		for _, st := range faultStates[:2] {
			t.Run(p.String()+"/"+st.name, func(t *testing.T) {
				fs, now := wbDisk(t, Mode{FS: p})
				f := put(t, fs, "f", "data")
				*now = 1 * sec
				st.set(fs, f)
				if got, ok := crashRead(fs, now, 31*sec, "f"); ok {
					t.Fatalf("f=%q durable after power loss at 31 s; the filesystem was %s from 1 s, so nothing was written back or committed", got, st.name)
				}
			})
		}
	}
}

// The state matrix: each fault state x {writeback due, commit due, power
// loss, kill}, both profiles. f is durable "old" and rewritten "new!" at
// 0 s (only its data is pending); g is a new file "data" (its name and data
// are pending). The state is set at 1 s.
//   - writeback due: at 31 s (past f's 30 s writeback) an op ticks; f's
//     data is durable only if the state lets writeback run (full).
//   - commit due: g's name is committed at 31 s unless the state is dead
//     (read-only, shutdown); under a bad range on g it is, with no data.
//   - power loss at 32 s: what the two cells made durable is what survives.
//   - kill: the disk sees nothing (no Crash: page cache and timers stay);
//     the fault window then closes at 40 s and writeback resumes at the
//     next period, so f is durable by 61 s, except after a failed writeback
//     onto a bad range under a Linux FsyncErr model, which dropped it.
func TestWritebackStateMatrix(t *testing.T) {
	pinDelays(t)
	for _, p := range periodicProfiles {
		for _, fe := range []FsyncErrMode{FsyncErrPosix, FsyncErrLinux} {
			for _, st := range faultStates {
				t.Run(fmt.Sprintf("%v/%v/%s", p, fe, st.name), func(t *testing.T) {
					stateMatrixRow(t, p, fe, st)
				})
			}
		}
	}
}

func stateMatrixRow(t *testing.T, p FSProfile, fe FsyncErrMode, st faultState) {
	// writeback due, then power loss
	fs, now := wbDisk(t, Mode{FS: p, FsyncErr: fe})
	f := durable(t, fs, "f", "old!")
	if _, e := fs.WriteAt(f, []byte("new!"), 0); e != OK {
		t.Fatal(e)
	}
	*now = 1 * sec
	st.set(fs, f)
	*now = 31 * sec
	fs.tick() // what any op does first
	want := "new!"
	if st.dataLost {
		want = "old!"
	}
	if string(f.dur) != want {
		t.Errorf("writeback due: f durable %q at 31 s, want %q", f.dur, want)
	}
	if got, _ := crashRead(fs, now, 32*sec, "f"); got != want {
		t.Errorf("power loss after writeback due: f=%q, want %q", got, want)
	}

	// commit due, then power loss
	fs, now = wbDisk(t, Mode{FS: p, FsyncErr: fe})
	g := put(t, fs, "g", "data")
	*now = 1 * sec
	st.set(fs, g)
	*now = 31 * sec
	fs.tick()
	if _, ok := fs.Root().durEnts["g"]; ok == st.dead {
		t.Errorf("commit due: g's name committed = %v at 31 s, want %v", ok, !st.dead)
	}
	got, ok := crashRead(fs, now, 32*sec, "g")
	switch {
	case st.dead && ok:
		t.Errorf("power loss after commit due: g=%q survived a dead filesystem", got)
	case !st.dead && !ok:
		t.Errorf("power loss after commit due: g lost, want its name committed")
	case st.dataLost && got == "data":
		t.Errorf("power loss after commit due: g=%q written back onto a bad range", got)
	case !st.dataLost && got != "data":
		t.Errorf("power loss after commit due: g=%q, want data", got)
	}

	// kill: no Crash, the window closes at 40 s, power loss at 61 s
	fs, now = wbDisk(t, Mode{FS: p, FsyncErr: fe})
	f = durable(t, fs, "f", "old!")
	if _, e := fs.WriteAt(f, []byte("new!"), 0); e != OK {
		t.Fatal(e)
	}
	*now = 1 * sec
	st.set(fs, f)
	*now = 31 * sec
	fs.tick()
	*now = 40 * sec
	st.clear(fs, f)
	want = "new!"
	if st.name == "badrange" && fe != FsyncErrPosix {
		want = "old!" // the failed writeback at 30 s dropped the pages
	}
	if got, _ := crashRead(fs, now, 61*sec, "f"); got != want {
		t.Errorf("kill, window closed at 40 s, power loss at 61 s: f=%q, want %q", got, want)
	}
}

// Review 603 case (c): a bad range on f, an unsynced write, fsync at 31 s
// (after the 30 s writeback). The writeback fails as the fsync would have:
// under FsyncErrPosix the data stays dirty and the fsync returns EIO; under
// FsyncErrLinux the writeback dropped the pages and advanced f's error
// sequence, so the fsync finds nothing dirty and the host reports the
// unseen error as EIO (host syncInode). Neither makes the data durable.
func TestWritebackBadRangeFsyncEIO(t *testing.T) {
	pinDelays(t)
	for _, p := range periodicProfiles {
		for _, fe := range []FsyncErrMode{FsyncErrPosix, FsyncErrLinux} {
			t.Run(p.String()+"/"+fe.String(), func(t *testing.T) {
				fs, now := wbDisk(t, Mode{FS: p, FsyncErr: fe})
				f := mustOpen(t, fs, "f", OpenFlags{Create: true, Write: true})
				fs.AddBadRange(f, 0, 0)
				if _, e := fs.WriteAt(f, []byte("data"), 0); e != OK {
					t.Fatal(e)
				}
				*now = 31 * sec
				_, e := fs.Sync(f)
				seq, seen := fs.ErrSeq(f)
				if fe == FsyncErrPosix {
					if e != EIO {
						t.Errorf("fsync at 31 s: errno %d, want EIO", e)
					}
				} else if seq <= seen || fs.Stats.WritebackErrs != 1 {
					t.Errorf("fsync at 31 s: errseq %d seen %d, writeback errors %d; want an unseen error from the failed writeback", seq, seen, fs.Stats.WritebackErrs)
				}
				if string(f.dur) == "data" { // ext4 may hold zeros: the name committed at 5.1 s
					t.Errorf("f durable %q on a bad range", f.dur)
				}
			})
		}
	}
}

// A state set after a writeback fell due does not undo it: the state change
// ticks first, so the writeback at 30 s ran on a live filesystem.
func TestWritebackStateSetAfterDue(t *testing.T) {
	pinDelays(t)
	for _, p := range periodicProfiles {
		for _, st := range faultStates {
			t.Run(p.String()+"/"+st.name, func(t *testing.T) {
				fs, now := wbDisk(t, Mode{FS: p})
				f := durable(t, fs, "f", "old!")
				if _, e := fs.WriteAt(f, []byte("new!"), 0); e != OK {
					t.Fatal(e)
				}
				*now = 31 * sec
				st.set(fs, f)
				if string(f.dur) != "new!" {
					t.Errorf("f durable %q: the %s set at 31 s suppressed the writeback due at 30 s", f.dur, st.name)
				}
			})
		}
	}
}

// A dead filesystem moves its timers on by whole periods: after the window
// closes, writeback runs at the next period of the original phase, not at
// once.
func TestWritebackResumesNextPeriod(t *testing.T) {
	pinDelays(t)
	fs, now := wbDisk(t, Mode{FS: FSExt4})
	f := durable(t, fs, "f", "old!")
	fs.WriteAt(f, []byte("new!"), 0)
	*now = 1 * sec
	fs.SetReadonly(true)
	*now = 45 * sec
	fs.SetReadonly(false)
	*now = 59 * sec
	fs.tick()
	if string(f.dur) != "old!" {
		t.Fatalf("written back at 59 s, before the next period (60 s)")
	}
	*now = 60 * sec
	fs.tick()
	if string(f.dur) != "new!" {
		t.Fatalf("not written back at 60 s: %q", f.dur)
	}
}

// A writeback that failed on a bad range under a Linux FsyncErr model
// dropped the pages (the dirty set) then, not at the next fsync: after the
// range is gone, an fsync persists nothing of them and the error is still
// unseen (host syncInode reports it). Under FsyncErrPosix the data stayed
// dirty and that fsync persists it, as a posix retry does.
func TestWritebackBadRangeDropsAtWriteback(t *testing.T) {
	pinDelays(t)
	for _, p := range periodicProfiles {
		for _, fe := range []FsyncErrMode{FsyncErrPosix, FsyncErrLinux} {
			t.Run(p.String()+"/"+fe.String(), func(t *testing.T) {
				fs, now := wbDisk(t, Mode{FS: p, FsyncErr: fe})
				f := durable(t, fs, "f", "old!")
				fs.AddBadRange(f, 0, 0)
				if _, e := fs.WriteAt(f, []byte("new!"), 0); e != OK {
					t.Fatal(e)
				}
				*now = 31 * sec
				fs.RemoveBadRange(f.Ino, 0, 0) // ticks first: the 30 s writeback failed
				if _, e := fs.Sync(f); e != OK {
					t.Fatalf("fsync at 31 s: errno %d", e)
				}
				seq, seen := fs.ErrSeq(f)
				want, unseen := "new!", false
				if fe != FsyncErrPosix {
					want, unseen = "old!", true
				}
				if string(f.dur) != want || (seq > seen) != unseen {
					t.Errorf("after the range went: durable %q, unseen error %v; want %q, %v", f.dur, seq > seen, want, unseen)
				}
			})
		}
	}
}

// A name committed without its data has one shape whoever closes the
// transaction (review 603 note 1): the periodic commit at 5.1 s, another
// file's fsync, or a directory fsync. ext4 (zeroSize) leaves the file at its
// size in zeros, XFS empty. The fsyncs come at 5.05 s, so the file is past
// ext4's flusher bound as at the timer's commit; a younger file commits
// empty whoever closes the transaction (TestZeroSizeWaitsForFlusher).
func TestCommitShapeSameForFsyncAndTimer(t *testing.T) {
	pinDelays(t)
	for _, p := range periodicProfiles {
		for _, how := range []string{"timer", "file fsync", "dir fsync"} {
			t.Run(p.String()+"/"+how, func(t *testing.T) {
				want := ""
				if fsProfiles[p].zeroSize {
					want = "\x00\x00\x00\x00"
				}
				fs, now := wbDisk(t, Mode{FS: p})
				put(t, fs, "a", "data")
				*now = 5050 * sec / 1000
				switch how {
				case "file fsync":
					if _, e := fs.Sync(put(t, fs, "b", "y")); e != OK {
						t.Fatal(e)
					}
				case "dir fsync":
					if _, e := fs.Sync(fs.Root()); e != OK {
						t.Fatal(e)
					}
				}
				at := 6 * sec
				if how == "timer" && p != FSExt4 {
					at = 31 * sec // XFS: data written back with the commit
					want = "data"
				}
				if got, ok := crashRead(fs, now, at, "a"); !ok || got != want {
					t.Errorf("a=%q (present %v), want %q", got, ok, want)
				}
			})
		}
	}
}

// Fork: a clone of a dead filesystem (Clone, the host's snapshot fork) keeps
// the state and the timers, so its power loss drops the unsynced file too.
func TestWritebackDeadFSClone(t *testing.T) {
	for _, p := range periodicProfiles {
		fs, now := wbDisk(t, Mode{FS: p})
		put(t, fs, "f", "data")
		*now = 1 * sec
		fs.SetShutdown(true)
		c, _ := fs.Clone(rand.New(rand.NewPCG(1, 2)))
		c.Clock = fs.Clock
		if got, ok := crashRead(c, now, 31*sec, "f"); ok {
			t.Errorf("%v: clone kept f=%q after power loss at 31 s on a shut down filesystem", p, got)
		}
	}
}
