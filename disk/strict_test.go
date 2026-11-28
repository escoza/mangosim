package disk

import (
	"bytes"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// D9 strictness tags: one test per tag (fires in its case, silent in the
// neighbouring cases), plus the no-trace and no-draw properties. A tag is
// metadata; the negative cases matter as much as the positive ones, since a
// tag that fires where the real filesystem behaves the same would discount
// a real violation.

func hasTag(rep CrashReport, tag string) bool { return slices.Contains(rep.Strict, tag) }

// fsyncNoDir creates name, writes data and fsyncs the file but not the
// directory.
func fsyncNoDir(t *testing.T, fs *FS, name, data string) *Inode {
	t.Helper()
	f := mustOpen(t, fs, name, create)
	fs.WriteAt(f, []byte(data), 0)
	if _, e := fs.Sync(f); e != OK {
		t.Fatal(e)
	}
	return f
}

func syncRoot(t *testing.T, fs *FS) {
	t.Helper()
	if _, e := fs.Sync(fs.Root()); e != OK {
		t.Fatal(e)
	}
}

func TestStrictTagNeedsDirFsync(t *testing.T) {
	// Fires: a new file fsynced, its directory not; the crash (torn off:
	// every uncommitted journal op is dropped) loses only the dentry.
	fs := newFS(Mode{}, 1)
	fsyncNoDir(t, fs, "a", "data")
	rep := fs.Crash()
	if _, ok := fs.Dump()["a"]; ok || !hasTag(rep, TagNeedsDirFsync) || fs.Strict[TagNeedsDirFsync] != 1 {
		t.Fatalf("fsynced file without dir fsync: dump %v strict %v %v", fs.Dump(), rep.Strict, fs.Strict)
	}
	// Fires: a durable file renamed to a new name, then fsynced (ext4
	// commits the rename with the file fsync).
	fs = newFS(Mode{}, 1)
	f := fsyncNoDir(t, fs, "a", "data")
	syncRoot(t, fs)
	if e := fs.Rename(fs.Root(), "a", fs.Root(), "b"); e != OK {
		t.Fatal(e)
	}
	fs.Sync(f)
	if rep := fs.Crash(); !hasTag(rep, TagNeedsDirFsync) {
		t.Fatalf("rename to a new name, file fsynced: %v", rep.Strict)
	}

	silent := map[string]func(fs *FS){
		"ext4 commits the journal on file fsync": nil, // mode below
		"file never fsynced": func(fs *FS) {
			f := mustOpen(t, fs, "a", create)
			fs.WriteAt(f, []byte("data"), 0)
		},
		"empty file created, never fsynced": func(fs *FS) { mustOpen(t, fs, "a", create) },
		"dir fsynced too": func(fs *FS) {
			fsyncNoDir(t, fs, "a", "data")
			syncRoot(t, fs)
		},
		"fsync before the rename only": func(fs *FS) {
			fsyncNoDir(t, fs, "tmp", "data")
			syncRoot(t, fs)
			fs.Rename(fs.Root(), "tmp", fs.Root(), "b")
		},
		// (Review 370: a replacing rename then a file fsync is not silent;
		// -ext4 keeps the rename. It is a needsDirScripts case.)
		"replacing rename, dir fsynced after": func(fs *FS) {
			fsyncNoDir(t, fs, "a", "old")
			syncRoot(t, fs)
			f := fsyncNoDir(t, fs, "tmp", "new")
			syncRoot(t, fs)
			fs.Rename(fs.Root(), "tmp", fs.Root(), "a")
			fs.Sync(f)
			syncRoot(t, fs)
		},
		"new directory": func(fs *FS) {
			fs.Mkdir(fs.Root(), "d")
			d := mustOpen(t, fs, "d", OpenFlags{Directory: true})
			fs.Sync(d)
		},
	}
	for name, script := range silent {
		m := Mode{}
		if script == nil {
			m.FileSyncCommitsJournal = true
			script = func(fs *FS) { fsyncNoDir(t, fs, "a", "data") }
		}
		fs := newFS(m, 1)
		script(fs)
		if rep := fs.Crash(); rep.Strict != nil || fs.Strict != nil {
			t.Errorf("%s: tags %v %v", name, rep.Strict, fs.Strict)
		}
	}
}

type needsDirCase struct {
	name   string
	fire   bool         // needs-dir-fsync must fire
	script func(fs *FS) // ends just before the crash; nil = every fsync lost
}

func needsDirScripts(t *testing.T) []needsDirCase {
	return []needsDirCase{
		{"new file fsynced", true, func(fs *FS) { fsyncNoDir(t, fs, "a", "data") }},
		{"written again after the fsync (not fully durable)", true, func(fs *FS) {
			f := fsyncNoDir(t, fs, "a", "data")
			fs.WriteAt(f, []byte("more"), 4)
		}},
		// The WAL pattern (review 365 case A): tmp fsynced, renamed to a new
		// name, appended and fsynced, then an append in flight at the crash.
		{"WAL: rename, append, fsync, append in flight", true, func(fs *FS) {
			f := fsyncNoDir(t, fs, "tmp", "head")
			if e := fs.Rename(fs.Root(), "tmp", fs.Root(), "wal"); e != OK {
				t.Fatal(e)
			}
			fs.WriteAt(f, []byte("rec1"), 4)
			if _, e := fs.Sync(f); e != OK {
				t.Fatal(e)
			}
			fs.WriteAt(f, []byte("rec2"), 8)
		}},
		// Cross-file (review 365 case B'): a and c durable and dir-synced,
		// a renamed to b, then c written and fsynced; ext4 commits the
		// rename with c's fsync.
		{"rename a->b, then fsync of another file c", true, func(fs *FS) {
			fsyncNoDir(t, fs, "a", "data")
			c := fsyncNoDir(t, fs, "c", "other")
			syncRoot(t, fs)
			if e := fs.Rename(fs.Root(), "a", fs.Root(), "b"); e != OK {
				t.Fatal(e)
			}
			fs.WriteAt(c, []byte("x"), 0)
			if _, e := fs.Sync(c); e != OK {
				t.Fatal(e)
			}
		}},
		{"rename a->b, then fsync of a new file c", true, func(fs *FS) {
			fsyncNoDir(t, fs, "a", "data")
			syncRoot(t, fs)
			if e := fs.Rename(fs.Root(), "a", fs.Root(), "b"); e != OK {
				t.Fatal(e)
			}
			fsyncNoDir(t, fs, "c", "other")
		}},
		{"mkdir, then fsync of a file in it", true, func(fs *FS) {
			fs.Mkdir(fs.Root(), "d")
			fsyncNoDir(t, fs, "d/x", "data") // no dir fsync: it commits the whole journal
		}},
		// Review 370 B1': any dropped op below the mark counts, not only
		// links and new names.
		{"replacing rename, then fsync of the source", true, func(fs *FS) {
			fsyncNoDir(t, fs, "a", "old")
			syncRoot(t, fs)
			f := fsyncNoDir(t, fs, "tmp", "new")
			syncRoot(t, fs)
			fs.Rename(fs.Root(), "tmp", fs.Root(), "a")
			fs.Sync(f)
		}},
		{"atomic replace, then fsync of another file c", true, func(fs *FS) {
			fsyncNoDir(t, fs, "a", "old")
			c := fsyncNoDir(t, fs, "c", "c")
			fsyncNoDir(t, fs, "tmp", "new")
			syncRoot(t, fs)
			fs.Rename(fs.Root(), "tmp", fs.Root(), "a")
			fs.WriteAt(c, []byte("cx"), 0)
			fs.Sync(c)
		}},
		{"unlink, then fsync of another file c", true, func(fs *FS) {
			fsyncNoDir(t, fs, "a", "data")
			c := fsyncNoDir(t, fs, "c", "c")
			syncRoot(t, fs)
			if e := fs.Unlink(fs.Root(), "a"); e != OK {
				t.Fatal(e)
			}
			fs.WriteAt(c, []byte("cx"), 0)
			fs.Sync(c)
		}},
		{"rmdir, then fsync of another file c", true, func(fs *FS) {
			fs.Mkdir(fs.Root(), "d")
			c := fsyncNoDir(t, fs, "c", "c")
			syncRoot(t, fs)
			fs.Rmdir(fs.Root(), "d")
			fs.Sync(c)
		}},
		// The tree after the dropped ops is the same: -ext4 ends the same.
		{"rename a->b->a, then fsync of another file c", false, func(fs *FS) {
			fsyncNoDir(t, fs, "a", "data")
			c := fsyncNoDir(t, fs, "c", "c")
			syncRoot(t, fs)
			fs.Rename(fs.Root(), "a", fs.Root(), "b")
			fs.Rename(fs.Root(), "b", fs.Root(), "a")
			fs.Sync(c)
		}},
		{"create then unlink, then fsync of another file c", false, func(fs *FS) {
			c := fsyncNoDir(t, fs, "c", "c")
			syncRoot(t, fs)
			mustOpen(t, fs, "tmp", create)
			fs.Unlink(fs.Root(), "tmp")
			fs.Sync(c)
		}},
		{"file never fsynced", false, func(fs *FS) {
			f := mustOpen(t, fs, "a", create)
			fs.WriteAt(f, []byte("data"), 0)
		}},
		{"rename after the last file fsync", false, func(fs *FS) {
			fsyncNoDir(t, fs, "a", "data")
			syncRoot(t, fs)
			fs.Rename(fs.Root(), "a", fs.Root(), "b")
		}},
		{"dir fsynced after the file fsync", false, func(fs *FS) {
			fsyncNoDir(t, fs, "a", "data")
			fs.Rename(fs.Root(), "a", fs.Root(), "b")
			fsyncNoDir(t, fs, "c", "x")
			syncRoot(t, fs)
		}},
		{"lost fsync only", false, nil},
	}
}

// needs-dir-fsync fires exactly when -ext4 would have kept a dentry the
// strict model dropped: with torn crashes off (every uncommitted op is
// dropped), the tag fires iff the files after the crash (names and
// contents) differ from the same script under -ext4, which raises no tag.
func TestStrictTagNeedsDirFsyncExt4(t *testing.T) {
	for _, c := range needsDirScripts(t) {
		script, m := c.script, Mode{}
		if script == nil {
			m.LostFsyncProb = 1
			script = func(fs *FS) { fsyncNoDir(t, fs, "a", "data") }
		}
		strict, ext4 := newFS(m, 1), newFS(Mode{FileSyncCommitsJournal: true, LostFsyncProb: m.LostFsyncProb}, 1)
		script(strict)
		script(ext4)
		rep, rep4 := strict.Crash(), ext4.Crash()
		files, files4 := strict.Dump(), ext4.Dump()
		if got := hasTag(rep, TagNeedsDirFsync); got != c.fire || got != !maps.Equal(files, files4) {
			t.Errorf("%s: tag %v (want %v), files %v, -ext4 %v", c.name, got, c.fire, files, files4)
		}
		if hasTag(rep4, TagNeedsDirFsync) {
			t.Errorf("%s: -ext4 raised %v", c.name, rep4.Strict)
		}
	}
}

// renameOverScript: "a" durable as "old"; "tmp" written (unsynced) and
// renamed over "a"; crash. It returns the crash report and "a" after it.
func renameOverScript(t *testing.T, m Mode, seed uint64, syncTmp bool) (CrashReport, string) {
	t.Helper()
	fs := newFS(m, seed)
	fsyncNoDir(t, fs, "a", "old")
	syncRoot(t, fs)
	tmp := mustOpen(t, fs, "tmp", create)
	fs.WriteAt(tmp, bytes.Repeat([]byte("N"), 1300), 0)
	if syncTmp {
		fs.Sync(tmp)
	}
	if e := fs.Rename(fs.Root(), "tmp", fs.Root(), "a"); e != OK {
		t.Fatal(e)
	}
	rep := fs.Crash()
	return rep, fs.Dump()["a"]
}

// renameThenWrite: "a" durable as "old"; "tmp" written, fsynced if
// syncBefore, renamed over "a", fsynced if syncAfter, then written again
// (unsynced); crash. It returns the crash report and "a" after it.
func renameThenWrite(t *testing.T, m Mode, seed uint64, syncBefore, syncAfter bool) (CrashReport, string) {
	t.Helper()
	fs := newFS(m, seed)
	fsyncNoDir(t, fs, "a", "old")
	syncRoot(t, fs)
	tmp := mustOpen(t, fs, "tmp", create)
	fs.WriteAt(tmp, bytes.Repeat([]byte("N"), 1300), 0)
	if syncBefore {
		fs.Sync(tmp)
	}
	if e := fs.Rename(fs.Root(), "tmp", fs.Root(), "a"); e != OK {
		t.Fatal(e)
	}
	if syncAfter {
		fs.Sync(tmp)
	}
	fs.WriteAt(tmp, bytes.Repeat([]byte("L"), 1300), 1300)
	rep := fs.Crash()
	return rep, fs.Dump()["a"]
}

// rename-over-unsynced is judged at the rename (review 365 B2): data
// written after the rename is not part of auto_da_alloc's flush, and
// TornOrdered loses it too, so a source clean at the rename (or fsynced
// after it) never raises the tag, though the crash loses the later writes.
func TestStrictTagRenameOverUnsyncedAtRename(t *testing.T) {
	lostLater, orderedLost := 0, 0
	for seed := uint64(1); seed <= 50; seed++ {
		for _, sync := range [][2]bool{{true, false}, {false, true}} {
			rep, a := renameThenWrite(t, Mode{Torn: true}, seed, sync[0], sync[1])
			if hasTag(rep, TagRenameOverUnsynced) {
				t.Fatalf("seed %d sync %v: a=%d bytes, tags %v", seed, sync, len(a), rep.Strict)
			}
			if a != "old" && len(a) < 2600 {
				lostLater++
			}
		}
		if _, a := renameThenWrite(t, Mode{Torn: true, TornProfile: TornOrdered}, seed, true, false); a != "old" && len(a) < 2600 {
			orderedLost++
		}
	}
	// The scenario is live: the later writes were lost under both profiles.
	if lostLater == 0 || orderedLost == 0 {
		t.Fatalf("over 50 seeds: posix lost later writes %d, ordered %d; want both", lostLater, orderedLost)
	}
}

func TestStrictTagRenameOverUnsynced(t *testing.T) {
	full := strings.Repeat("N", 1300)
	fired, keptWhole := 0, 0
	for seed := uint64(1); seed <= 200; seed++ {
		rep, a := renameOverScript(t, Mode{Torn: true}, seed, false)
		kept := a != "old" // the rename survived the crash
		lost := kept && a != full
		if hasTag(rep, TagRenameOverUnsynced) != lost {
			t.Fatalf("seed %d: a=%q (kept %v) tags %v", seed, a, kept, rep.Strict)
		}
		if lost {
			fired++
		} else if kept {
			keptWhole++
		}
	}
	if fired == 0 || keptWhole == 0 {
		t.Fatalf("over 200 seeds: fired %d, kept whole %d; want both", fired, keptWhole)
	}
	for seed := uint64(1); seed <= 200; seed++ {
		if rep, a := renameOverScript(t, Mode{Torn: true, TornProfile: TornOrdered}, seed, false); hasTag(rep, TagRenameOverUnsynced) {
			t.Fatalf("ordered seed %d: a=%q tags %v", seed, a, rep.Strict)
		}
		// (needs-dir-fsync may fire here: tmp's link was fsynced, not its
		// directory.)
		if rep, a := renameOverScript(t, Mode{Torn: true}, seed, true); hasTag(rep, TagRenameOverUnsynced) {
			t.Fatalf("source fsynced, seed %d: a=%q tags %v", seed, a, rep.Strict)
		}
	}
}

// appendScript: "a" durable with one sector of 'o'; three sectors of fill
// appended unsynced; crash. It returns the crash report and "a" after it.
func appendScript(t *testing.T, m Mode, seed uint64, fill byte) (CrashReport, string) {
	t.Helper()
	fs := newFS(m, seed)
	fsyncNoDir(t, fs, "a", strings.Repeat("o", 512))
	syncRoot(t, fs)
	f := mustOpen(t, fs, "a", OpenFlags{})
	fs.WriteAt(f, bytes.Repeat([]byte{fill}, 3*512), 512)
	rep := fs.Crash()
	return rep, fs.Dump()["a"]
}

func TestStrictTagTornAppendNonprefix(t *testing.T) {
	fired, silent := 0, 0
	for seed := uint64(1); seed <= 200; seed++ {
		rep, a := appendScript(t, Mode{Torn: true}, seed, 'x')
		// The real (in-order) outcomes are a prefix of the append with no
		// zero byte; the tag fires exactly for a new size with a zero in it.
		nonprefix := len(a) == 2048 && strings.Contains(a[512:], "\x00")
		if hasTag(rep, TagTornAppendNonprefix) != nonprefix {
			t.Fatalf("seed %d: len %d zeros %v tags %v", seed, len(a), strings.Count(a, "\x00"), rep.Strict)
		}
		if nonprefix {
			fired++
		} else {
			silent++
		}
	}
	if fired == 0 || silent == 0 {
		t.Fatalf("over 200 seeds: fired %d, silent %d; want both", fired, silent)
	}
	for seed := uint64(1); seed <= 200; seed++ {
		for _, p := range []TornProfileMode{TornOrdered, TornWriteback} {
			if rep, _ := appendScript(t, Mode{Torn: true, TornProfile: p}, seed, 'x'); rep.Strict != nil {
				t.Fatalf("%v seed %d: tags %v", p, seed, rep.Strict)
			}
		}
		// Appended zeros read the same whether a sector was kept or not.
		if rep, _ := appendScript(t, Mode{Torn: true}, seed, 0); rep.Strict != nil {
			t.Fatalf("zero append seed %d: tags %v", seed, rep.Strict)
		}
	}
}

func TestStrictTagFsyncRetryPersisted(t *testing.T) {
	// Fires: EIO on an fsync with dirty data, the retry succeeds and
	// persists it (posix), then a crash. Once only: the next crash is
	// silent.
	fs, fail := failingFS(Mode{})
	f := durableOld(t, fs)
	fs.WriteAt(f, []byte("new"), 0)
	*fail = true
	if _, e := fs.Sync(f); e != EIO {
		t.Fatal(e)
	}
	if _, e := fs.Sync(f); e != OK {
		t.Fatal(e)
	}
	if fs.Strict != nil {
		t.Fatalf("tagged before a crash: %v", fs.Strict)
	}
	if rep := fs.Crash(); !hasTag(rep, TagFsyncRetryPersisted) || fs.Dump()["a"] != "new" {
		t.Fatalf("retry persisted: %v %q", rep.Strict, fs.Dump()["a"])
	}
	if rep := fs.Crash(); rep.Strict != nil || fs.Strict[TagFsyncRetryPersisted] != 1 {
		t.Fatalf("second crash: %v %v", rep.Strict, fs.Strict)
	}

	// Fires: a bad-range EIO (D8 state error) under posix, cleared, retry.
	fs = newFS(Mode{}, 1)
	f = durableOld(t, fs)
	fs.WriteAt(f, []byte("new"), 0)
	fs.AddBadRange(f, 0, 512)
	if _, e := fs.Sync(f); e != EIO {
		t.Fatal(e)
	}
	fs.RemoveBadRange(f.Ino, 0, 512)
	fs.Sync(f)
	if rep := fs.Crash(); !hasTag(rep, TagFsyncRetryPersisted) {
		t.Fatalf("bad-range retry: %v", rep.Strict)
	}

	silent := map[string]struct {
		m      Mode
		script func(fs *FS, f *Inode, fail *bool)
	}{
		"linux: the retry persists nothing": {Mode{FsyncErr: FsyncErrLinux}, func(fs *FS, f *Inode, fail *bool) {
			fs.WriteAt(f, []byte("new"), 0)
			*fail = true
			fs.Sync(f)
			fs.Sync(f)
		}},
		"EIO on a clean file": {Mode{}, func(fs *FS, f *Inode, fail *bool) {
			*fail = true
			fs.Sync(f)
			fs.Sync(f)
		}},
		"EIO, no retry before the crash": {Mode{}, func(fs *FS, f *Inode, fail *bool) {
			fs.WriteAt(f, []byte("new"), 0)
			*fail = true
			fs.Sync(f)
		}},
		"EIO on a directory fsync": {Mode{}, func(fs *FS, f *Inode, fail *bool) {
			mustOpen(t, fs, "b", create)
			*fail = true
			fs.Sync(fs.Root())
			fs.Sync(fs.Root())
		}},
		"crash between the EIO and the retry": {Mode{}, func(fs *FS, f *Inode, fail *bool) {
			fs.WriteAt(f, []byte("new"), 0)
			*fail = true
			fs.Sync(f)
			fs.Crash()
			f2 := mustOpen(t, fs, "a", OpenFlags{})
			fs.WriteAt(f2, []byte("two"), 0)
			fs.Sync(f2)
		}},
	}
	for name, c := range silent {
		fs, fail := failingFS(c.m)
		f := durableOld(t, fs)
		c.script(fs, f, fail)
		if rep := fs.Crash(); rep.Strict != nil || fs.Strict != nil {
			t.Errorf("%s: tags %v %v", name, rep.Strict, fs.Strict)
		}
	}
}

func TestStrictTagLostFsync(t *testing.T) {
	fs := newFS(Mode{LostFsyncProb: 1}, 1)
	f := mustOpen(t, fs, "a", create)
	fs.WriteAt(f, []byte("x"), 0)
	if lost, _ := fs.Sync(f); !lost {
		t.Fatal("fsync not lost")
	}
	if fs.Strict != nil {
		t.Fatalf("tagged before a crash: %v", fs.Strict)
	}
	if rep := fs.Crash(); !hasTag(rep, TagLostFsync) {
		t.Fatalf("lost fsync: %v", rep.Strict)
	}
	if rep := fs.Crash(); rep.Strict != nil {
		t.Fatalf("second crash: %v", rep.Strict)
	}
	fs = newFS(Mode{}, 1)
	f = mustOpen(t, fs, "a", create)
	fs.WriteAt(f, []byte("x"), 0)
	fs.Sync(f)
	syncRoot(t, fs)
	if rep := fs.Crash(); rep.Strict != nil {
		t.Fatalf("no lost fsync: %v", rep.Strict)
	}
}

// The tags never reach the trace: the "disk crash:" text ignores them.
func TestStrictNotInCrashString(t *testing.T) {
	r := CrashReport{DirtySectors: 3, KeptSectors: 1, JournalOps: 2, KeptOps: 1, Files: 4, Profile: "ordered"}
	tagged := r
	tagged.Strict = Tags
	if r.String() != tagged.String() {
		t.Fatalf("%q != %q", r.String(), tagged.String())
	}
}

// Tag detection draws nothing: every tag fires in this script, and the
// draw count and contents equal a run of the same script with the tagging
// state erased before each crash (what a build without D9 would do).
func TestStrictTagsDrawNothing(t *testing.T) {
	run := func(erase bool) (int, map[string]string, []string, []string) {
		c := &countSrc{src: rand.NewPCG(5, 9)}
		fs := New(Mode{Torn: true, LostFsyncProb: 0.5, EIOProb: 0.2}, rand.New(c))
		var tags, reps []string
		for i := 0; i < 30; i++ {
			name := string(rune('a' + i%5))
			f, e := fs.Open(fs.Root(), name, create)
			if e != OK {
				continue
			}
			fs.WriteAt(f, bytes.Repeat([]byte{byte('A' + i)}, 700+i*90), int64(i*50))
			fs.Sync(f)
			fs.Sync(f)
			if i%3 == 0 {
				fs.Rename(fs.Root(), name, fs.Root(), string(rune('a'+(i+1)%5)))
			}
			if i%4 == 0 {
				fs.Sync(fs.Root())
			}
			if erase {
				fs.pend, fs.syncMark = nil, 0
				for _, in := range fs.inodes {
					in.lastSyncFailed, in.renUnsynced = false, false
				}
			}
			if i%5 == 4 {
				rep := fs.Crash()
				tags, reps = append(tags, rep.Strict...), append(reps, rep.String())
			}
		}
		return c.n, fs.Dump(), tags, reps
	}
	n1, d1, tags, r1 := run(false)
	n2, d2, _, r2 := run(true)
	if n1 != n2 || len(d1) != len(d2) || !slices.Equal(r1, r2) {
		t.Fatalf("draws %d vs %d, files %d vs %d, crash lines %q vs %q", n1, n2, len(d1), len(d2), r1, r2)
	}
	for k, v := range d1 {
		if d2[k] != v {
			t.Fatalf("%s differs", k)
		}
	}
	if len(tags) == 0 {
		t.Fatal("the script raised no tag")
	}
}

// A snapshot (Clone) carries the tag state: a pending retry event and a
// failed-fsync flag fire on the copy as on the original, and the counts
// are not shared.
func TestStrictClone(t *testing.T) {
	fs, fail := failingFS(Mode{LostFsyncProb: 0})
	f := durableOld(t, fs)
	fs.WriteAt(f, []byte("new"), 0)
	*fail = true
	fs.Sync(f)
	c, cp := fs.Clone(rand.New(rand.NewPCG(1, 2)))
	c.Sync(cp(f))
	if rep := c.Crash(); !hasTag(rep, TagFsyncRetryPersisted) {
		t.Fatalf("clone lost the failed-fsync flag: %v", rep.Strict)
	}
	fs.Sync(f)
	fs.Crash()
	c2, _ := fs.Clone(nil)
	c2.Strict[TagLostFsync]++
	if fs.Strict[TagLostFsync] != 0 || fs.Strict[TagFsyncRetryPersisted] != 1 {
		t.Fatalf("clone shares Strict: %v", fs.Strict)
	}
	// The fsync mark rides along: the copy's crash drops the link the
	// original's fsync would have committed under -ext4.
	fs = newFS(Mode{}, 1)
	fsyncNoDir(t, fs, "a", "data")
	c3, _ := fs.Clone(rand.New(rand.NewPCG(1, 2)))
	if rep := c3.Crash(); !hasTag(rep, TagNeedsDirFsync) {
		t.Fatalf("clone lost the fsync mark: %v", rep.Strict)
	}
	// So does a committed rename over an unsynced source (renUnsynced).
	fs = newFS(Mode{}, 1)
	fsyncNoDir(t, fs, "a", "old")
	syncRoot(t, fs)
	tmp := mustOpen(t, fs, "tmp", create)
	fs.WriteAt(tmp, []byte("new"), 0)
	fs.Rename(fs.Root(), "tmp", fs.Root(), "a")
	syncRoot(t, fs)
	c4, _ := fs.Clone(rand.New(rand.NewPCG(1, 2)))
	if rep := c4.Crash(); !hasTag(rep, TagRenameOverUnsynced) {
		t.Fatalf("clone lost the rename mark: %v", rep.Strict)
	}
}

// TestModelStringFSProfiles holds the report label's fs name: the label
// names the filesystem profile the run used (writeback.go), not the
// journal-commit flag that both ext4 and xfs turn on (New), so an -fs xfs
// run no longer reports "ext4". The newFS rows go through New, the path a
// real run's label takes.
func TestModelStringFSProfiles(t *testing.T) {
	cases := []struct {
		m    Mode
		want string
	}{
		{Mode{}, "fsync=posix torn=off"}, // FSPosix names nothing
		{Mode{Torn: true}, "fsync=posix torn=posix"},
		{Mode{Torn: true, TornProfile: TornOrdered, FS: FSExt4}, "fsync=posix torn=ordered fs=ext4"},
		{Mode{Torn: true, TornProfile: TornOrdered, FS: FSExt4, LostFsyncProb: 0.05}, "fsync=posix torn=ordered fs=ext4 lostfsync"},
		{Mode{Torn: true, TornProfile: TornOrdered, FS: FSXFS}, "fsync=posix torn=ordered fs=xfs"},
		// The -ext4 flag without a profile: ext4's fsync behavior, posix
		// timing, still named fs=ext4.
		{Mode{Torn: true, TornProfile: TornOrdered, FileSyncCommitsJournal: true}, "fsync=posix torn=ordered fs=ext4"},
	}
	for _, c := range cases {
		if got := ModelString(c.m); got != c.want {
			t.Errorf("ModelString(%+v) = %q, want %q", c.m, got, c.want)
		}
	}
	for _, c := range []struct {
		m    Mode
		want string
	}{
		{Mode{}, "fsync=posix torn=off"},
		{Mode{Torn: true, FS: FSExt4}, "fsync=posix torn=ordered fs=ext4"},
		{Mode{Torn: true, FS: FSXFS}, "fsync=posix torn=ordered fs=xfs"},
	} {
		fs := newFS(c.m, 1)
		if got := ModelString(fs.Mode()); got != c.want {
			t.Errorf("ModelString(New(%+v)) = %q, want %q", c.m, got, c.want)
		}
	}
}

func TestModelsAndStrictTags(t *testing.T) {
	cases := map[string]Mode{
		"fsync=posix torn=off":                       {},
		"fsync=posix torn=posix":                     {Torn: true},
		"fsync=linux torn=ordered fs=ext4 lostfsync": {Torn: true, FsyncErr: FsyncErrLinux, TornProfile: TornOrdered, FileSyncCommitsJournal: true, LostFsyncProb: 0.1},
		"fsync=linux torn=writeback":                 {Torn: true, FsyncErr: FsyncErrLinux, TornProfile: TornWriteback},
		"fsync=posix torn=posix fs=ext4":             {Torn: true, FileSyncCommitsJournal: true},
	}
	for want, m := range cases {
		if got := ModelString(m); got != want {
			t.Errorf("ModelString(%+v) = %q, want %q", m, got, want)
		}
	}
	a, b := newFS(Mode{Torn: true}, 1), newFS(Mode{Torn: true, FsyncErr: FsyncErrLinux}, 1)
	if got := Models([]*FS{a, nil, a, b}); got != "fsync=posix torn=posix; fsync=linux torn=posix" {
		t.Fatalf("Models: %q", got)
	}
	if StrictTags([]*FS{a, nil, b}) != nil {
		t.Fatal("tags without a crash")
	}
	a.Strict = map[string]int{TagLostFsync: 2}
	b.Strict = map[string]int{TagNeedsDirFsync: 1, TagLostFsync: 1}
	if got := StrictTags([]*FS{a, nil, b}); !slices.Equal(got, []string{TagLostFsync, TagNeedsDirFsync}) {
		t.Fatalf("StrictTags: %v", got)
	}
	if !slices.IsSorted(Tags) {
		t.Fatal("Tags not sorted")
	}
}
