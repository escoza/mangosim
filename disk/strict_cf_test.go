package disk

import (
	"bytes"
	"fmt"
	"maps"
	"math/rand/v2"
	"strings"
	"testing"
)

// D9 counterfactual tests (review 370): a tag fires iff the strict model's
// outcome differs from the relaxed model's for the same crash. With torn
// crashes off the relaxed run is an independent oracle: the same script on
// a disk with the relaxing knob on (-ext4 for needs-dir-fsync, TornOrdered
// for rename-over-unsynced).

// renameOverCommitted: "a" durable as "old"; "tmp" written with 1300 bytes
// (unsynced) and renamed over "a"; the rename committed before the crash
// by a dir fsync, or (ext4) by an fsync of another file c under -ext4; then
// after(fs, tmp) if set; crash. It returns the crash report and "a" after it.
func renameOverCommitted(t *testing.T, m Mode, seed uint64, after func(*FS, *Inode)) (CrashReport, string) {
	t.Helper()
	fs := newFS(m, seed)
	fsyncNoDir(t, fs, "a", "old")
	c := fsyncNoDir(t, fs, "c", "c")
	syncRoot(t, fs)
	tmp := mustOpen(t, fs, "tmp", create)
	fs.WriteAt(tmp, bytes.Repeat([]byte("N"), 1300), 0)
	if e := fs.Rename(fs.Root(), "tmp", fs.Root(), "a"); e != OK {
		t.Fatal(e)
	}
	if m.FileSyncCommitsJournal {
		fs.WriteAt(c, []byte("cx"), 0)
		fs.Sync(c)
	} else {
		syncRoot(t, fs)
	}
	if after != nil {
		after(fs, tmp)
	}
	rep := fs.Crash()
	return rep, fs.Dump()["a"]
}

// Review 370 B3: write tmp, rename over a, fsync the dir (or, under -ext4,
// another file), crash: the rename is committed before the crash, so it is
// no longer in the journal, and posix still loses the data ordered keeps.
func TestStrictTagRenameOverCommitted(t *testing.T) {
	full := strings.Repeat("N", 1300)
	for _, m := range []Mode{{Torn: true}, {Torn: true, FileSyncCommitsJournal: true}} {
		fired := 0
		for seed := uint64(1); seed <= 50; seed++ {
			rep, a := renameOverCommitted(t, m, seed, nil)
			if hasTag(rep, TagRenameOverUnsynced) != (a != full) {
				t.Fatalf("%+v seed %d: a=%d bytes, tags %v", m, seed, len(a), rep.Strict)
			}
			if a != full {
				fired++
			}
			o := m
			o.TornProfile = TornOrdered
			if rep, a := renameOverCommitted(t, o, seed, nil); a != full || hasTag(rep, TagRenameOverUnsynced) {
				t.Fatalf("ordered %+v seed %d: a=%d bytes, tags %v", o, seed, len(a), rep.Strict)
			}
		}
		if fired == 0 {
			t.Fatalf("%+v: no seed lost data", m)
		}
	}
	// Torn off: posix loses all of it, ordered none.
	if rep, a := renameOverCommitted(t, Mode{}, 1, nil); a != "" || !hasTag(rep, TagRenameOverUnsynced) {
		t.Fatalf("torn off: a=%q tags %v", a, rep.Strict)
	}
	silent := map[string]func(*FS, *Inode){
		"source fsynced after the commit, then written": func(fs *FS, tmp *Inode) {
			fs.Sync(tmp)
			fs.WriteAt(tmp, []byte("later"), 1300)
		},
		"replaced file unlinked before the crash": func(fs *FS, tmp *Inode) {
			fs.Unlink(fs.Root(), "a")
			syncRoot(t, fs)
		},
	}
	for name, after := range silent {
		for seed := uint64(1); seed <= 50; seed++ {
			if rep, _ := renameOverCommitted(t, Mode{Torn: true}, seed, after); hasTag(rep, TagRenameOverUnsynced) {
				t.Fatalf("%s seed %d: tags %v", name, seed, rep.Strict)
			}
		}
	}
}

// strictNames are the paths strictOps works on.
var strictNames = []string{"a", "b", "c", "d/x", "d/y"}

// renameKinds records, for one disk, which kinds of replacing rename a
// strictOps sequence made: liveOnly, over a name live but not durable
// (jop.liveReplace without jop.replace); durOnly, over a name durable but
// not live (jop.replace without jop.liveReplace, a name unlinked since).
type renameKinds struct{ liveOnly, durOnly bool }

// strictOps runs n random ops drawn from r on every disk in fss, the same op
// on each (their current trees are equal, so each must give the same
// result): creates and writes of fresh bytes, file and dir fsyncs,
// renames, unlinks, mkdir and rmdir of "d". It returns each disk's
// renameKinds.
func strictOps(t *testing.T, r *rand.Rand, n int, fss ...*FS) []renameKinds {
	t.Helper()
	kinds := make([]renameKinds, len(fss))
	for i := 0; i < n; i++ {
		k, p, q := r.IntN(8), strictNames[r.IntN(len(strictNames))], strictNames[r.IntN(len(strictNames))]
		off, size := int64(r.IntN(3)*300), 100+r.IntN(900)
		var first Errno
		for j, fs := range fss {
			e := OK
			switch k {
			case 0, 1: // create or open, write fresh bytes
				var f *Inode
				if f, e = fs.Open(fs.Root(), p, create); e == OK {
					_, e = fs.WriteAt(f, bytes.Repeat([]byte{byte('A' + i)}, size), off)
				}
			case 2: // fsync a file
				var f *Inode
				if f, e = fs.Open(fs.Root(), p, OpenFlags{}); e == OK {
					_, e = fs.Sync(f)
				}
			case 3: // fsync the root (even i) or d (odd i)
				dir := fs.Root()
				if i%2 == 1 {
					if dir, e = fs.Open(fs.Root(), "d", OpenFlags{Directory: true}); e != OK {
						break
					}
				}
				_, e = fs.Sync(dir)
			case 4, 5:
				n := len(fs.journal)
				if e = fs.Rename(fs.Root(), p, fs.Root(), q); e == OK && len(fs.journal) > n {
					op := fs.journal[len(fs.journal)-1]
					kinds[j].liveOnly = kinds[j].liveOnly || op.liveReplace && !op.replace
					kinds[j].durOnly = kinds[j].durOnly || op.replace && !op.liveReplace
				}
			case 6:
				e = fs.Unlink(fs.Root(), p)
			case 7:
				if e = fs.Mkdir(fs.Root(), "d"); e == EEXIST {
					e = fs.Rmdir(fs.Root(), "d")
				}
			}
			if j == 0 {
				first = e
			} else if e != first {
				t.Fatalf("op %d (%d %s %s): disk %d got %v, disk 0 %v", i, k, p, q, j, e, first)
			}
		}
	}
	return kinds
}

// The property (torn crashes off), over random op sequences; the outcome is
// what a guest can see: names, contents and inode numbers (filestat and
// readdir report them), so an empty dir "d" made again under a new inode is
// a different outcome.
//   - posix: needs-dir-fsync fires iff the outcome differs from -ext4's.
//     rename-over-unsynced fires if it differs from TornOrdered's, and
//     otherwise only after a rename over a live, not yet durable name,
//     which the model's TornOrdered does not flush but ext4 does (the
//     carry keys on the durable target; review 384 B4).
//   - ordered (review 384 B4): if the outcome differs from -ext4 with
//     TornOrdered, a tag fires, except after a rename (on either disk) over
//     a name durable but not live, unlinked or renamed away since: the
//     carry flushes data there that ext4, with no live target, does not,
//     so the disk that carried is the lenient one, not the strict one.
//     That is the known carry gap (jop.liveReplace); the test logs how
//     many sequences it excuses.
func TestStrictTagsCounterfactual(t *testing.T) {
	type count struct{ fired, silent int }
	counts := map[string]*count{TagNeedsDirFsync: {}, TagRenameOverUnsynced: {}, "ordered": {}}
	excused := 0
	for seed := uint64(1); seed <= 6000; seed++ {
		strict, ext4 := newFS(Mode{}, 1), newFS(Mode{FileSyncCommitsJournal: true}, 1)
		ordered, ordExt4 := newFS(Mode{Torn: true, TornProfile: TornOrdered}, 1), newFS(Mode{Torn: true, TornProfile: TornOrdered, FileSyncCommitsJournal: true}, 1)
		// New needs Torn for TornOrdered (Mode.Check); off here, its crash differs
		// from the posix one only in the rename flush (jop.carry), which
		// is the rule rename-over-unsynced names.
		ordered.mode.Torn, ordExt4.mode.Torn = false, false
		kinds := strictOps(t, rand.New(rand.NewPCG(seed, 77)), 1+int(seed%25), strict, ext4, ordered, ordExt4)
		rep, ordRep := strict.Crash(), ordered.Crash()
		ext4.Crash()
		ordExt4.Crash()
		got := outcome(strict)
		for tag, relaxed := range map[string]map[string]string{TagNeedsDirFsync: outcome(ext4), TagRenameOverUnsynced: outcome(ordered)} {
			differs := !maps.Equal(got, relaxed)
			if fired := hasTag(rep, tag); fired != differs && !(fired && tag == TagRenameOverUnsynced && kinds[0].liveOnly) {
				t.Fatalf("seed %d %s: tag %v, outcome differs %v\nstrict  %q\nrelaxed %q", seed, tag, fired, differs, got, relaxed)
			}
			if differs {
				counts[tag].fired++
			} else {
				counts[tag].silent++
			}
		}
		ordGot, ordRelaxed := outcome(ordered), outcome(ordExt4)
		switch differs := !maps.Equal(ordGot, ordRelaxed); {
		case differs && len(ordRep.Strict) == 0 && (kinds[2].durOnly || kinds[3].durOnly):
			excused++
		case differs && len(ordRep.Strict) == 0:
			t.Fatalf("seed %d ordered: outcome differs from -ext4 ordered with no tag\nstrict  %q\nrelaxed %q", seed, ordGot, ordRelaxed)
		case differs:
			counts["ordered"].fired++
		default:
			counts["ordered"].silent++
		}
	}
	t.Logf("ordered: %d of 6000 sequences differ untagged after a rename over a durable, not live name (the carry gap)", excused)
	for tag, c := range counts {
		if c.fired < 50 || c.silent < 50 {
			t.Errorf("%s: fired %d, silent %d over 6000 sequences; want both >= 50", tag, c.fired, c.silent)
		}
	}
}

// outcome is what a guest sees of fs: path -> "ino:content" for every
// file and directory ("d/" for a directory, content "").
func outcome(fs *FS) map[string]string {
	out := map[string]string{}
	for p, c := range fs.Dump() {
		in, e := fs.Open(fs.Root(), strings.TrimSuffix(p, "/"), OpenFlags{Directory: strings.HasSuffix(p, "/")})
		if e != OK {
			panic(p)
		}
		out[p] = fmt.Sprintf("%d:%s", in.Ino, c)
	}
	return out
}

// durTree is fs's durable tree as path -> inode, read from durEnts.
func durTree(fs *FS) map[string]uint64 {
	out := map[string]uint64{}
	var walk func(prefix string, d *Inode)
	walk = func(prefix string, d *Inode) {
		for n, c := range d.durEnts {
			out[prefix+n] = c
			if in := fs.inodes[c]; in.Dir {
				walk(prefix+n+"/", in)
			}
		}
	}
	walk("", fs.Root())
	return out
}

// Torn crashes keep a random journal prefix, so there is no independent
// -ext4 run with the same draw; the tag is defined on the coupling
// "-ext4 keeps journal[:max(keep, syncMark)]". This checks that definition
// against the real commit: over random sequences and torn crashes, the tag
// fires iff committing journal[:max(keep, syncMark)] on a copy leaves a
// different durable tree than committing journal[:keep].
func TestStrictTagNeedsDirFsyncTornCoupling(t *testing.T) {
	fired, silent := 0, 0
	for seed := uint64(1); seed <= 2000; seed++ {
		fs := newFS(Mode{Torn: true}, seed)
		strictOps(t, rand.New(rand.NewPCG(seed, 78)), 1+int(seed%25), fs)
		mark := fs.syncMark
		lo, _ := fs.Clone(nil)
		hi, _ := fs.Clone(nil)
		rep := fs.Crash()
		lo.commit(rep.KeptOps)
		hi.commit(max(rep.KeptOps, mark))
		differs := !maps.Equal(durTree(lo), durTree(hi))
		if hasTag(rep, TagNeedsDirFsync) != differs {
			t.Fatalf("seed %d: keep %d mark %d of %d: tag %v, trees differ %v", seed, rep.KeptOps, mark, rep.JournalOps, rep.Strict, differs)
		}
		if differs {
			fired++
		} else {
			silent++
		}
	}
	if fired < 50 || silent < 50 {
		t.Fatalf("fired %d, silent %d over 2000 crashes; want both >= 50", fired, silent)
	}
}

// liveReplaceScript (review 384 B4): "a" created, written and fsynced, its
// directory not, so the name is live but not durable; "tmp" written with
// 1300 bytes (unsynced) and renamed over "a"; then a dir fsync, or (viaC)
// an fsync of another file c; crash. It returns the crash report and "a"
// after it.
func liveReplaceScript(t *testing.T, m Mode, seed uint64, viaC bool) (CrashReport, string) {
	t.Helper()
	fs := newFS(m, seed)
	fsyncNoDir(t, fs, "a", "old")
	tmp := mustOpen(t, fs, "tmp", create)
	fs.WriteAt(tmp, bytes.Repeat([]byte("N"), 1300), 0)
	if e := fs.Rename(fs.Root(), "tmp", fs.Root(), "a"); e != OK {
		t.Fatal(e)
	}
	if viaC {
		fsyncNoDir(t, fs, "c", "c")
	} else {
		syncRoot(t, fs)
	}
	rep := fs.Crash()
	return rep, fs.Dump()["a"]
}

// Review 384 B4: a rename over a name that is live but not yet durable.
// -ext4 has made "a" durable at its fsync, so the rename replaces it, and
// with -tornprofile ordered the data is flushed with the rename; real ext4
// flushes it too (auto_da_alloc keys on the live target). Under both strict
// profiles, every seed where "a" lost data must raise a tag, and
// rename-over-unsynced only where it did.
func TestStrictTagRenameOverLiveTarget(t *testing.T) {
	full := strings.Repeat("N", 1300)
	for _, viaC := range []bool{false, true} {
		for _, prof := range []TornProfileMode{TornPosix, TornOrdered} {
			lost := 0
			for seed := uint64(1); seed <= 50; seed++ {
				rep, a := liveReplaceScript(t, Mode{Torn: true, TornProfile: prof}, seed, viaC)
				if a != full {
					lost++
					if !hasTag(rep, TagRenameOverUnsynced) && !hasTag(rep, TagNeedsDirFsync) {
						t.Errorf("%v viaC %v seed %d: a=%d bytes, no tag (%v)", prof, viaC, seed, len(a), rep.Strict)
					}
				} else if hasTag(rep, TagRenameOverUnsynced) {
					t.Errorf("%v viaC %v seed %d: a kept whole, tags %v", prof, viaC, seed, rep.Strict)
				}
				// The relaxed model keeps it in every seed.
				if _, a := liveReplaceScript(t, Mode{Torn: true, TornProfile: TornOrdered, FileSyncCommitsJournal: true}, seed, viaC); a != full {
					t.Fatalf("ext4 ordered viaC %v seed %d: a=%d bytes", viaC, seed, len(a))
				}
			}
			if lost == 0 {
				t.Errorf("%v viaC %v: no seed lost data", prof, viaC)
			}
		}
	}
}

// A carry in the range -ext4 would have committed counts even when the
// names come out equal (review 384 mutant M4): under TornOrdered, "x"
// durable, written (unsynced), renamed to the new name "b" and back over
// its own durable name (a carry), then another file fsynced. -ext4 commits
// both renames at that fsync, so the carry flushes x; a strict crash that
// drops them loses the data, with the same names.
func TestStrictTagNeedsDirFsyncCarryEqualTree(t *testing.T) {
	full := strings.Repeat("N", 1300)
	script := func(m Mode, seed uint64) (CrashReport, string) {
		fs := newFS(m, seed)
		x := fsyncNoDir(t, fs, "x", "old")
		c := fsyncNoDir(t, fs, "c", "c")
		syncRoot(t, fs)
		fs.WriteAt(x, bytes.Repeat([]byte("N"), 1300), 0)
		for _, r := range [][2]string{{"x", "b"}, {"b", "x"}} {
			if e := fs.Rename(fs.Root(), r[0], fs.Root(), r[1]); e != OK {
				t.Fatal(e)
			}
		}
		fs.WriteAt(c, []byte("cx"), 0)
		fs.Sync(c)
		rep := fs.Crash()
		return rep, fs.Dump()["x"]
	}
	lost := 0
	for seed := uint64(1); seed <= 50; seed++ {
		rep, x := script(Mode{Torn: true, TornProfile: TornOrdered}, seed)
		if x != full {
			lost++
			if !hasTag(rep, TagNeedsDirFsync) {
				t.Errorf("seed %d: x=%d bytes, tags %v", seed, len(x), rep.Strict)
			}
		}
		if hasTag(rep, TagRenameOverUnsynced) {
			t.Errorf("seed %d: tags %v (the carry flushed nothing yet)", seed, rep.Strict)
		}
		if _, x := script(Mode{Torn: true, TornProfile: TornOrdered, FileSyncCommitsJournal: true}, seed); x != full {
			t.Fatalf("ext4 ordered seed %d: x=%d bytes", seed, len(x))
		}
	}
	if lost == 0 {
		t.Fatal("no seed lost data")
	}
}

// A crash clears Inode.renUnsynced (review 384 mutant M5): after a tagged
// crash of a committed rename over "a", "a" is written again with no
// rename and the disk crashes again; the second crash must not raise
// rename-over-unsynced, though it loses the new data.
func TestStrictTagRenameOverUnsyncedClearedByCrash(t *testing.T) {
	first, lostAgain := 0, 0
	for seed := uint64(1); seed <= 50; seed++ {
		fs := newFS(Mode{Torn: true}, seed)
		fsyncNoDir(t, fs, "a", "old")
		syncRoot(t, fs)
		tmp := mustOpen(t, fs, "tmp", create)
		fs.WriteAt(tmp, bytes.Repeat([]byte("N"), 1300), 0)
		if e := fs.Rename(fs.Root(), "tmp", fs.Root(), "a"); e != OK {
			t.Fatal(e)
		}
		syncRoot(t, fs)
		if hasTag(fs.Crash(), TagRenameOverUnsynced) {
			first++
		}
		a := mustOpen(t, fs, "a", OpenFlags{})
		want := bytes.Repeat([]byte("L"), 2000)
		fs.WriteAt(a, want, 0)
		rep := fs.Crash()
		if fs.Dump()["a"] != string(want) {
			lostAgain++
		}
		if hasTag(rep, TagRenameOverUnsynced) {
			t.Errorf("seed %d: second crash tags %v", seed, rep.Strict)
		}
	}
	if first == 0 || lostAgain == 0 {
		t.Fatalf("over 50 seeds: first crash tagged %d, second lost data %d; want both", first, lostAgain)
	}
}
