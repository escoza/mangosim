package disk

import (
	"bytes"
	"testing"
	"time"
)

// The carve-outs of FS.mapWait (writeback.go), whose false side lets a torn
// crash inside the map window keep a size past the durable one while the
// wait itself keeps the durable data only: its comment excludes "no fsync
// of its own and no other file's fsync commit pulling it in", and no #825
// test held either state on a file whose early map-commit timer
// (Inode.wbMap, the only draw that arms it) was still waiting. Each test
// keeps the seeds that drew the early map-commit timer and pins one
// excluded state against its control arm, the same seeds without it. The
// control crashes in flight too, by rule 1 of inFlight alone: after the
// flusher wakeup and within fsProfile.flight of the landing (the crash
// sits between wbAt-flight and wbAt), so its torn draw runs, and over it
// only the map wait keeps the size at the durable one.

// TestMapWaitPullKeepsSizePastDurable: a file with 100 durable bytes whose
// 8 KiB append at 2 s crosses its durable end's page under an early-drawn
// timer (landing at 12 s), pulled by another file's fsync's commit at 3 s
// (inFlight rule 3: "the ordered-mode commit flushed its data first"), torn
// crash at 9 s: in flight by rule 1 alone (3 s before the landing, within
// the 4 s flight) and before the map commit. In the control arm, with no
// pull, "no other file's fsync commit pulling it in" (mapWait) is the only
// thing that keeps the size at the durable one over a torn draw that runs;
// with the pull, the torn draw keeps whole prefixes of the append past it.
func TestMapWaitPullKeepsSizePastDurable(t *testing.T) {
	p := fsProfiles[FSExt4]
	const dsize = 100
	old := bytes.Repeat([]byte{'d'}, dsize)
	app := bytes.Repeat([]byte{'w'}, 8192)
	n, past, ctl := 0, 0, 0
	for seed := uint64(0); seed < 300; seed++ {
		for _, pull := range []bool{false, true} {
			var now int64
			fs := newFS(Mode{FS: FSExt4, Torn: true}, seed)
			fs.Clock = func() int64 { return now }
			a := mustOpen(t, fs, "a", create)
			b := mustOpen(t, fs, "b", create)
			fs.WriteAt(a, old, 0)
			fs.Fsync(a)
			fs.Fsync(fs.Root()) // both names durable, the journal empty
			now = int64(2 * time.Second)
			fs.WriteAt(a, app, dsize)
			if !a.wbMap || a.wbAt != int64(2*time.Second+p.early+p.mapCommit) {
				continue // this seed drew another delay: no map wait
			}
			n++
			now = int64(3 * time.Second)
			if pull {
				fs.WriteAt(b, []byte("b"), 0)
				fs.Fsync(b) // its commit pulls a in (rule 3)
				if a.pullAt == 0 || a.syncAt != 0 {
					t.Fatalf("pull=%v seed %d: setup: pullAt=%d syncAt=%d, want pulled, no fsync of its own", pull, seed, a.pullAt, a.syncAt)
				}
			} else if a.pullAt != 0 || a.syncAt != 0 || a.syncCommit {
				t.Fatalf("pull=%v seed %d: setup: syncAt=%d syncCommit=%v pullAt=%d, want no fsync of its own, no fsync commit, no pull", pull, seed, a.syncAt, a.syncCommit, a.pullAt)
			}
			now = int64(9 * time.Second)
			if !pull {
				ctl++
				if !fs.inFlight(a, now) {
					t.Fatalf("pull=%v seed %d: control not in flight at the crash, %d ns before the landing (flight %s)", pull, seed, a.wbAt-now, p.flight)
				}
			}
			fs.Crash()
			got := fs.Dump()["a"]
			if !bytes.HasPrefix([]byte(got), old) {
				t.Fatalf("pull=%v seed %d: %d bytes whose durable data is not a prefix", pull, seed, len(got))
			}
			if pull && len(got) > dsize {
				past++
			}
			if !pull && len(got) != dsize {
				t.Fatalf("pull=%v seed %d: %d bytes without the pull, in flight, want the durable %d only (mapWait)", pull, seed, len(got), dsize)
			}
		}
	}
	if n == 0 {
		t.Fatal("no seed drew the early map-commit timer")
	}
	if ctl == 0 {
		t.Fatal("no control arm reached the in-flight and durable-size checks")
	}
	if past == 0 {
		t.Fatalf("of %d early-drawn runs none kept a size past the durable %d: the pull does not end the map wait", n, dsize)
	}
}

// TestMapWaitOwnFsyncKeepsSizePastDurable: the same file with its own
// fsync waiting on the device, torn crash at 8.2 s: in flight by rule 1
// alone in the control arm (3.9 s before the landing at 12.1 s, within the
// 4 s flight) and before the map commit. There "no fsync of its own"
// (mapWait) is the only thing that keeps the size at the durable one over
// a torn draw that runs. The fsync arms differ only in when the fsync
// begins against the append's own journal commit: the write at 2.1 s raised
// the size from inside the durable end's page, arming the commit due at
// 7.2 s (sizeRaised), which the 7.25 s tick closes. The commit arm begins
// the fsync at the flusher wakeup (7.1 s), so the commit closes after the
// fsync began (Inode.syncCommit) and the crash is not syncOnly's — the
// fsync "has mapped the file's blocks, so a journal commit may carry
// i_disksize over extents whose data is not written yet" (ownFlight) — so
// the torn draw keeps whole prefixes of the append past the durable size.
// The no-commit arm begins at 7.3 s, after the tick, so no commit has
// closed since the fsync began and the crash is syncOnly's (tearSynced):
// old, full (min(limit, csize)) or the size an earlier commit carried
// (Inode.commitSize, the durable end's page here) — every outcome but the
// old one past the durable size. Both arms pin mapWait's own-fsync clause
// (in.syncAt == 0), not the commit's closing after the fsync began.
func TestMapWaitOwnFsyncKeepsSizePastDurable(t *testing.T) {
	p := fsProfiles[FSExt4]
	const dsize = 100
	old := bytes.Repeat([]byte{'d'}, dsize)
	app := bytes.Repeat([]byte{'w'}, 8192)
	n, ctl, pastCommit, pastNone := 0, 0, 0, 0
	for seed := uint64(0); seed < 300; seed++ {
		for _, arm := range []string{"control", "commit", "no-commit"} {
			var now int64
			fs := newFS(Mode{FS: FSExt4, Torn: true, FsyncLat: time.Millisecond}, seed)
			fs.Clock = func() int64 { return now }
			a := mustOpen(t, fs, "a", create)
			fs.WriteAt(a, old, 0)
			fs.Fsync(a)
			fs.Fsync(fs.Root()) // both names durable, the journal empty
			now = int64(2100 * time.Millisecond)
			fs.WriteAt(a, app, dsize) // arms the journal commit, due 7.2 s
			if !a.wbMap || a.wbAt != int64(2100*time.Millisecond+p.early+p.mapCommit) {
				continue // this seed drew another delay: no map wait
			}
			n++
			if arm == "commit" {
				now = int64(7100 * time.Millisecond) // the flusher wakeup
				if fs.SyncBegin(a, 1) == 0 || a.syncAt == 0 {
					t.Fatalf("arm %q seed %d: setup: a's fsync is not waiting on the device", arm, seed)
				}
			}
			now = int64(7250 * time.Millisecond)
			fs.WriteAt(a, nil, 0) // ticks: the wakeup's snapshot, and the append's own commit at 7.2 s closes
			if arm == "no-commit" {
				now = int64(7300 * time.Millisecond)
				if fs.SyncBegin(a, 1) == 0 || a.syncAt == 0 {
					t.Fatalf("arm %q seed %d: setup: a's fsync is not waiting on the device", arm, seed)
				}
				if a.syncCommit || !fs.syncOnly(a, int64(8200*time.Millisecond)) {
					t.Fatalf("arm %q seed %d: setup: syncAt=%d syncCommit=%v, want the fsync waiting, no commit since it began (syncOnly)", arm, seed, a.syncAt, a.syncCommit)
				}
			}
			switch {
			case arm == "control" && (a.syncAt != 0 || a.syncCommit || a.pullAt != 0):
				t.Fatalf("arm %q seed %d: setup: syncAt=%d syncCommit=%v pullAt=%d, want no fsync of its own, no pull", arm, seed, a.syncAt, a.syncCommit, a.pullAt)
			case arm == "commit" && (a.syncAt == 0 || !a.syncCommit):
				t.Fatalf("arm %q seed %d: setup: syncAt=%d syncCommit=%v, want the fsync waiting, its size committed", arm, seed, a.syncAt, a.syncCommit)
			}
			now = int64(8200 * time.Millisecond)
			if arm == "control" {
				ctl++
				if !fs.inFlight(a, now) {
					t.Fatalf("arm %q seed %d: control not in flight at the crash, %d ns before the landing (flight %s)", arm, seed, a.wbAt-now, p.flight)
				}
			}
			fs.Crash()
			got := fs.Dump()["a"]
			if !bytes.HasPrefix([]byte(got), old) {
				t.Fatalf("arm %q seed %d: %d bytes whose durable data is not a prefix", arm, seed, len(got))
			}
			if arm != "control" && len(got) > dsize {
				if arm == "commit" {
					pastCommit++
				} else {
					pastNone++
				}
			}
			if arm == "control" && len(got) != dsize {
				t.Fatalf("arm %q seed %d: %d bytes with no fsync of its own, in flight, want the durable %d only (mapWait)", arm, seed, len(got), dsize)
			}
		}
	}
	if n == 0 {
		t.Fatal("no seed drew the early map-commit timer")
	}
	if ctl == 0 {
		t.Fatal("no control arm reached the in-flight and durable-size checks")
	}
	if pastCommit == 0 {
		t.Fatalf("of %d early-drawn runs none kept a size past the durable %d: a commit after the fsync does not end the map wait", n, dsize)
	}
	if pastNone == 0 {
		t.Fatalf("of %d early-drawn runs none kept a size past the durable %d: an fsync of its own does not end the map wait", n, dsize)
	}
}
