package disk

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// ---- symlink kind ----

// A link to a file: Lookup follows it, LookupNoFollow and Readlink act on
// the link itself, the dirent carries the kind, and readlink of a regular
// file is EINVAL.
func TestSymlinkToFile(t *testing.T) {
	fs := newFS(Mode{}, 1)
	f := put(t, fs, "f", "data")
	if e := fs.Symlink(fs.Root(), "l", "f"); e != OK {
		t.Fatal(e)
	}
	in, e := fs.Lookup(fs.Root(), "l")
	if e != OK {
		t.Fatal(e)
	}
	if in != f {
		t.Errorf("Lookup(l) is a different inode than f")
	}
	if got, _ := read(fs, "l"); got != "data" {
		t.Errorf("read through the link: %q", got)
	}
	l, e := fs.LookupNoFollow(fs.Root(), "l")
	if e != OK {
		t.Fatal(e)
	}
	if l == f || !l.Symlink || l.target != "f" {
		t.Errorf("LookupNoFollow(l): symlink=%v target=%q (f=%p l=%p)", l.Symlink, l.target, f, l)
	}
	if s, e := fs.Readlink(fs.Root(), "l"); e != OK || s != "f" {
		t.Errorf("Readlink(l) = %q, %v; want f, OK", s, e)
	}
	if _, e := fs.Readlink(fs.Root(), "f"); e != EINVAL {
		t.Errorf("Readlink(f) = %v, want EINVAL", e)
	}
	for _, de := range fs.List(fs.Root()) {
		if de.Name == "l" && (!de.Symlink || de.Dir) {
			t.Errorf("List: l is symlink=%v dir=%v, want symlink, not dir", de.Symlink, de.Dir)
		}
	}
	// a link to a link: Readlink gives the first link's target, Lookup the file
	if e := fs.Symlink(fs.Root(), "l2", "l"); e != OK {
		t.Fatal(e)
	}
	if s, e := fs.Readlink(fs.Root(), "l2"); e != OK || s != "l" {
		t.Errorf("Readlink(l2) = %q, %v; want l, OK", s, e)
	}
	if in, e = fs.Lookup(fs.Root(), "l2"); e != OK || in != f {
		t.Errorf("Lookup(l2) reached %v, %v; want f", in, e)
	}
}

// A link to a directory, and a link as a directory component: the target's
// entries are reachable through it, a relative target resolves from the
// directory holding the link, an absolute one from the root.
func TestSymlinkToDir(t *testing.T) {
	fs := newFS(Mode{}, 1)
	if e := fs.Mkdir(fs.Root(), "d"); e != OK {
		t.Fatal(e)
	}
	f := put(t, fs, "d/f", "in-d")
	if e := fs.Symlink(fs.Root(), "ld", "d"); e != OK {
		t.Fatal(e)
	}
	in, e := fs.Lookup(fs.Root(), "ld")
	if e != OK || in != fs.inodes[fs.Root().ents["d"]] {
		t.Fatalf("Lookup(ld) = %v, %v; want the directory d", in, e)
	}
	if in, e = fs.Lookup(fs.Root(), "ld/f"); e != OK || in != f {
		t.Fatalf("Lookup(ld/f) = %v, %v; want d/f", in, e)
	}
	// LookupNoFollow follows the components before the last, not the last
	if in, e = fs.LookupNoFollow(fs.Root(), "ld/f"); e != OK || in != f {
		t.Fatalf("LookupNoFollow(ld/f) = %v, %v; want d/f", in, e)
	}
	if l, e := fs.LookupNoFollow(fs.Root(), "ld"); e != OK || !l.Symlink {
		t.Fatalf("LookupNoFollow(ld) = %v, %v; want the link", l, e)
	}
	if _, e := fs.Open(fs.Root(), "ld/f", OpenFlags{Directory: true}); e != ENOTDIR {
		t.Errorf("open ld/f as a directory = %v, want ENOTDIR", e)
	}
	// relative target, from the directory holding the link
	if e := fs.Symlink(fs.Root(), "d/rel", "f"); e != OK {
		t.Fatal(e)
	}
	if in, e = fs.Lookup(fs.Root(), "d/rel"); e != OK || in != f {
		t.Errorf("Lookup(d/rel) = %v, %v; want d/f", in, e)
	}
	// absolute target, from the root even though the link sits in d
	if e := fs.Symlink(fs.Root(), "d/abs", "/d/f"); e != OK {
		t.Fatal(e)
	}
	if in, e = fs.Lookup(fs.Root(), "d/abs"); e != OK || in != f {
		t.Errorf("Lookup(d/abs) = %v, %v; want d/f", in, e)
	}
	// a symlinked component whose target is a file is ENOTDIR past it
	if _, e := fs.Lookup(fs.Root(), "d/rel/x"); e != ENOTDIR {
		t.Errorf("Lookup(d/rel/x) = %v, want ENOTDIR", e)
	}
}

// A dangling link: LookupNoFollow finds it, following it is ENOENT.
func TestSymlinkDangling(t *testing.T) {
	fs := newFS(Mode{}, 1)
	if e := fs.Symlink(fs.Root(), "dang", "missing"); e != OK {
		t.Fatal(e)
	}
	if _, e := fs.LookupNoFollow(fs.Root(), "dang"); e != OK {
		t.Errorf("LookupNoFollow(dang) = %v, want OK", e)
	}
	if _, e := fs.Lookup(fs.Root(), "dang"); e != ENOENT {
		t.Errorf("Lookup(dang) = %v, want ENOENT", e)
	}
	if _, e := fs.Lookup(fs.Root(), "dang/f"); e != ENOENT {
		t.Errorf("Lookup(dang/f) = %v, want ENOENT", e)
	}
}

// The follow budget: a chain of exactly maxFollows links resolves, one
// more is ELOOP, and a link that points at itself (or at its resolution
// chain) is ELOOP, however it is reached.
func TestSymlinkLoop(t *testing.T) {
	fs := newFS(Mode{}, 1)
	put(t, fs, "f", "end")
	link := func(name, target string) {
		t.Helper()
		if e := fs.Symlink(fs.Root(), name, target); e != OK {
			t.Fatalf("symlink %s: %v", name, e)
		}
	}
	for i := maxFollows; i >= 2; i-- {
		link(fmt.Sprintf("l%d", i), fmt.Sprintf("l%d", i-1))
	}
	link("l1", "f")
	if in, e := fs.Lookup(fs.Root(), "l1"); e != OK {
		t.Errorf("Lookup of a %d-link chain = %v, want OK", maxFollows, e)
	} else if got, _ := read(fs, "l1"); in == nil || got != "end" {
		t.Errorf("the chain did not reach f")
	}
	link("l41", "l40")
	if _, e := fs.Lookup(fs.Root(), "l41"); e != ELOOP {
		t.Errorf("Lookup past %d follows = %v, want ELOOP", maxFollows, e)
	}
	// a self-loop, through the last component and through a directory one
	link("loop", "loop")
	if _, e := fs.Lookup(fs.Root(), "loop"); e != ELOOP {
		t.Errorf("Lookup(loop) = %v, want ELOOP", e)
	}
	if _, e := fs.Lookup(fs.Root(), "loop/f"); e != ELOOP {
		t.Errorf("Lookup(loop/f) = %v, want ELOOP", e)
	}
	// a two-link cycle
	link("a", "b")
	link("b", "a")
	if _, e := fs.Lookup(fs.Root(), "a"); e != ELOOP {
		t.Errorf("Lookup(cycle) = %v, want ELOOP", e)
	}
}

// Unlink and Rename act on the link itself: removing or moving it leaves
// the target alone.
func TestSymlinkUnlinkRename(t *testing.T) {
	fs := newFS(Mode{}, 1)
	put(t, fs, "f", "data")
	if e := fs.Symlink(fs.Root(), "l", "f"); e != OK {
		t.Fatal(e)
	}
	if e := fs.Unlink(fs.Root(), "l"); e != OK {
		t.Fatal(e)
	}
	if _, ok := read(fs, "f"); !ok {
		t.Errorf("unlinking the link removed the target")
	}
	if _, e := fs.LookupNoFollow(fs.Root(), "l"); e != ENOENT {
		t.Errorf("the link survives its unlink: %v", e)
	}
	// renaming the link moves the link, not the target
	if e := fs.Symlink(fs.Root(), "l", "f"); e != OK {
		t.Fatal(e)
	}
	if e := fs.Mkdir(fs.Root(), "d"); e != OK {
		t.Fatal(e)
	}
	if e := fs.Rename(fs.Root(), "l", fs.Root(), "d/l"); e != OK {
		t.Fatal(e)
	}
	if _, e := fs.LookupNoFollow(fs.Root(), "l"); e != ENOENT {
		t.Errorf("the link is still at l after the rename")
	}
	if s, e := fs.Readlink(fs.Root(), "d/l"); e != OK || s != "f" {
		t.Errorf("Readlink(d/l) = %q, %v; want f, OK", s, e)
	}
	if got, _ := read(fs, "f"); got != "data" {
		t.Errorf("renaming the link changed the target: %q", got)
	}
}

// Open follows a symlink that names the file itself: a read, a write and a
// truncate through the link land in the target, NoFollow (O_NOFOLLOW) is
// ELOOP on the link and fine on a regular file, with Create or not
// (O_CREAT|O_NOFOLLOW on a link is ELOOP: the symlink-attack-safe create
// pattern), a dangling link is ENOENT unless Create makes the target's
// file, as Linux's open(O_CREAT) does, and O_CREAT|O_EXCL on a link is
// EEXIST checked before the follow, as Linux's do_last does.
func TestOpenFollowsLastSymlink(t *testing.T) {
	fs := newFS(Mode{}, 1)
	f := put(t, fs, "f", "abc")
	if e := fs.Symlink(fs.Root(), "l", "f"); e != OK {
		t.Fatal(e)
	}
	in, e := fs.Open(fs.Root(), "l", OpenFlags{Write: true})
	if e != OK || in != f {
		t.Fatalf("Open(l) = %v, %v; want the target f", in, e)
	}
	if _, e := fs.WriteAt(in, []byte("X"), 0); e != OK {
		t.Fatal(e)
	}
	if got, ok := read(fs, "f"); !ok || got != "Xbc" {
		t.Errorf("a write through the link: f holds %q (%v), want Xbc", got, ok)
	}
	if _, e := fs.Open(fs.Root(), "l", OpenFlags{Trunc: true}); e != OK {
		t.Fatal(e)
	}
	if got := fs.Size(f); got != 0 {
		t.Errorf("an O_TRUNC open through the link left f at %d bytes, want 0", got)
	}
	if _, e := fs.Open(fs.Root(), "l", OpenFlags{NoFollow: true}); e != ELOOP {
		t.Errorf("an O_NOFOLLOW open of a link = %v, want ELOOP", e)
	}
	if _, e := fs.Open(fs.Root(), "l", OpenFlags{Create: true, NoFollow: true}); e != ELOOP {
		t.Errorf("an O_CREAT|O_NOFOLLOW open of a link = %v, want ELOOP", e)
	}
	if _, e := fs.Open(fs.Root(), "f", OpenFlags{NoFollow: true}); e != OK {
		t.Errorf("an O_NOFOLLOW open of a regular file = %v, want OK", e)
	}
	if e := fs.Symlink(fs.Root(), "dang", "missing"); e != OK {
		t.Fatal(e)
	}
	if _, e := fs.Open(fs.Root(), "dang", OpenFlags{}); e != ENOENT {
		t.Errorf("an open of a dangling link = %v, want ENOENT", e)
	}
	// a create through a dangling link makes the target's file, as Linux's
	// open(O_CREAT|O_WRONLY) does (os.Symlink("cur.log","log") then
	// os.WriteFile("log", ...)): the link is still a link
	if _, e := fs.Open(fs.Root(), "dang", OpenFlags{Create: true, Write: true}); e != OK {
		t.Fatalf("a create through a dangling link = %v, want OK (Linux creates the target)", e)
	}
	if got, ok := read(fs, "missing"); !ok || got != "" {
		t.Errorf("the dangling link's target: %q (%v), want an empty file", got, ok)
	}
	if l, e := fs.LookupNoFollow(fs.Root(), "dang"); e != OK || !l.Symlink {
		t.Errorf("the create replaced the link: symlink=%v (%v)", l.Symlink, e)
	}
	// the created target is writable and readable through the link
	if _, e := fs.Open(fs.Root(), "dang", OpenFlags{Trunc: true}); e != OK {
		t.Fatalf("an open of the now-existing target = %v, want OK", e)
	}
	// O_CREAT|O_EXCL on the dangling link is EEXIST: the name of the link
	// exists, as Linux's does (the check ran on the link)
	if e := fs.Symlink(fs.Root(), "dang2", "missing2"); e != OK {
		t.Fatal(e)
	}
	if _, e := fs.Open(fs.Root(), "dang2", OpenFlags{Create: true, Excl: true}); e != EEXIST {
		t.Errorf("an O_CREAT|O_EXCL open of a dangling link = %v, want EEXIST", e)
	}
	if _, ok := read(fs, "missing2"); ok {
		t.Errorf("the EEXIST create made the dangling link's target")
	}
	// a create through a dangling link whose target's parent is missing is
	// ENOENT, as open(2) does
	if e := fs.Symlink(fs.Root(), "dang3", "nodir/f"); e != OK {
		t.Fatal(e)
	}
	if _, e := fs.Open(fs.Root(), "dang3", OpenFlags{Create: true, Write: true}); e != ENOENT {
		t.Errorf("a create through a dangling link to nodir/f = %v, want ENOENT", e)
	}
	// a dangling link whose target is itself is ELOOP, Create or not: the
	// follows spend the shared budget
	if e := fs.Symlink(fs.Root(), "self", "self"); e != OK {
		t.Fatal(e)
	}
	if _, e := fs.Open(fs.Root(), "self", OpenFlags{Create: true}); e != ELOOP {
		t.Errorf("a create through a self-looping link = %v, want ELOOP", e)
	}
	// the budget holds for a create through a link chain: a chain of 40
	// links ending in a dangling name creates the target, a 41st link is
	// ELOOP and creates nothing
	link := func(name, target string) {
		t.Helper()
		if e := fs.Symlink(fs.Root(), name, target); e != OK {
			t.Fatalf("symlink %s -> %s: %v", name, target, e)
		}
	}
	link("c1", "end40")
	for i := 2; i <= 40; i++ {
		link(fmt.Sprintf("c%d", i), fmt.Sprintf("c%d", i-1))
	}
	link("c41", "c40")
	if _, e := fs.Open(fs.Root(), "c41", OpenFlags{Create: true, Write: true}); e != ELOOP {
		t.Errorf("a create through a 41-link chain = %v, want ELOOP", e)
	}
	if _, e := fs.LookupNoFollow(fs.Root(), "end40"); e != ENOENT {
		t.Errorf("the over-budget create made the chain's target: %v", e)
	}
	if _, e := fs.Open(fs.Root(), "c40", OpenFlags{Create: true, Write: true}); e != OK {
		t.Errorf("a create through a 40-link chain = %v, want OK", e)
	}
	if _, e := fs.Lookup(fs.Root(), "end40"); e != OK {
		t.Errorf("the create through the 40-link chain did not make the target: %v", e)
	}
	// O_DIRECTORY|O_CREAT on the dangling link is ENOENT: a create makes no
	// directory
	if e := fs.Symlink(fs.Root(), "dang4", "missing4"); e != OK {
		t.Fatal(e)
	}
	if _, e := fs.Open(fs.Root(), "dang4", OpenFlags{Create: true, Directory: true}); e != ENOENT {
		t.Errorf("an O_DIRECTORY|O_CREAT open of a dangling link = %v, want ENOENT", e)
	}
	if _, e := fs.Open(fs.Root(), "l", OpenFlags{Create: true, Excl: true}); e != EEXIST {
		t.Errorf("an O_CREAT|O_EXCL open of a link = %v, want EEXIST", e)
	}
	if e := fs.Mkdir(fs.Root(), "d"); e != OK {
		t.Fatal(e)
	}
	if e := fs.Symlink(fs.Root(), "ld", "d"); e != OK {
		t.Fatal(e)
	}
	in, e = fs.Open(fs.Root(), "ld", OpenFlags{Directory: true})
	if e != OK || !in.Dir {
		t.Errorf("an O_DIRECTORY open of a link to a directory = %v, %v; want the directory", in, e)
	}
}

// A link is a journal op, like a create: a crash before the directory fsync
// loses it, one after keeps it.
func TestSymlinkNeedsDirSync(t *testing.T) {
	for _, sync := range []bool{false, true} {
		fs := newFS(Mode{}, 1)
		put(t, fs, "f", "data")
		if e := fs.Symlink(fs.Root(), "l", "f"); e != OK {
			t.Fatal(e)
		}
		if sync {
			fs.Fsync(fs.Root())
		}
		fs.Crash()
		_, e := fs.LookupNoFollow(fs.Root(), "l")
		if (e == OK) != sync {
			t.Errorf("synced=%v: the link survived the crash: %v", sync, e)
		}
	}
}

// Symlink takes Mkdir's fault gates: a picked EIO or ENOSPC fails it and
// creates nothing; an existing name is EEXIST; an empty target is ENOENT.
func TestSymlinkGates(t *testing.T) {
	fs := newFS(Mode{}, 1)
	put(t, fs, "f", "data")
	fs.SetPicks(map[int]Errno{fs.Ops(): EIO}) // the Symlink op is the next one
	if e := fs.Symlink(fs.Root(), "l", "f"); e != EIO {
		t.Errorf("Symlink under an EIO pick = %v, want EIO", e)
	}
	if _, e := fs.LookupNoFollow(fs.Root(), "l"); e != ENOENT {
		t.Errorf("the failed symlink created l: %v", e)
	}
	fs = newFS(Mode{}, 2)
	put(t, fs, "f", "data")
	fs.SetPicks(map[int]Errno{fs.Ops(): ENOSPC})
	if e := fs.Symlink(fs.Root(), "l", "f"); e != ENOSPC {
		t.Errorf("Symlink under an ENOSPC pick = %v, want ENOSPC", e)
	}
	if _, e := fs.LookupNoFollow(fs.Root(), "l"); e != ENOENT {
		t.Errorf("the failed symlink created l: %v", e)
	}
	fs = newFS(Mode{}, 3)
	put(t, fs, "f", "data")
	if e := fs.Symlink(fs.Root(), "f", "x"); e != EEXIST {
		t.Errorf("Symlink over a file = %v, want EEXIST", e)
	}
	if e := fs.Mkdir(fs.Root(), "d"); e != OK {
		t.Fatal(e)
	}
	if e := fs.Symlink(fs.Root(), "d", "x"); e != EEXIST {
		t.Errorf("Symlink over a directory = %v, want EEXIST", e)
	}
	if e := fs.Symlink(fs.Root(), "d/../x", "x"); e == OK {
		t.Errorf("Symlink through .. succeeded, want EPERM")
	}
	if e := fs.Symlink(fs.Root(), "e", ""); e != ENOENT {
		t.Errorf("Symlink with an empty target = %v, want ENOENT", e)
	}
	// the link is never followed on the way in
	if e := fs.Symlink(fs.Root(), "l", "f"); e != OK {
		t.Fatal(e)
	}
	if e := fs.Symlink(fs.Root(), "l", "f"); e != EEXIST {
		t.Errorf("Symlink over a link = %v, want EEXIST", e)
	}
}

// ---- stored file times ----

// setTimes is SetTimes with both times, for the tests below.
func setTimes(t *testing.T, fs *FS, in *Inode, atime, mtime int64) {
	t.Helper()
	fs.SetTimes(in, atime, mtime, true, true)
}

// A stored time reads back exactly, per time; setting one keeps the other.
func TestSetTimesReadback(t *testing.T) {
	fs := newFS(Mode{}, 1)
	a := put(t, fs, "a", "x")
	setTimes(t, fs, a, 100, 200)
	if a.atime != 100 || a.mtime != 200 {
		t.Fatalf("read back atime=%d mtime=%d, want 100, 200", a.atime, a.mtime)
	}
	fs.SetTimes(a, 0, 300, false, true) // mtime only
	if a.atime != 100 || a.mtime != 300 {
		t.Errorf("after setting mtime only: atime=%d mtime=%d, want 100, 300", a.atime, a.mtime)
	}
	fs.SetTimes(a, 0, 0, false, false) // neither: nothing changes
	if a.atime != 100 || a.mtime != 300 {
		t.Errorf("a set of nothing changed the pair: atime=%d mtime=%d", a.atime, a.mtime)
	}
}

// A stored time of exactly 0 reads back as 0, not as "not set": the set
// bits say the pair is stored apart from its values, so os.Chtimes(f,
// time.Unix(0,0), time.Unix(0,0)) (the epoch pin of reproducible builds)
// reads 0 on a Stat, as Linux's os.utime does. The stored 0 is durable like
// any stored pair (an fsync and a crash bring it back), and a write or a
// truncate clears it, set bits included.
func TestSetTimesZeroReadsBack(t *testing.T) {
	fs := newFS(Mode{}, 1)
	a := put(t, fs, "a", "x")
	if _, _, atSet, mtSet := a.StoredTimes(); atSet || mtSet {
		t.Fatalf("a fresh inode reports stored times set=%v,%v", atSet, mtSet)
	}
	setTimes(t, fs, a, 0, 0)
	if at, mt, atSet, mtSet := a.StoredTimes(); !atSet || !mtSet || at != 0 || mt != 0 {
		t.Fatalf("a set pair of zeros reads back %d,%d set=%v,%v; want 0,0 set both", at, mt, atSet, mtSet)
	}
	// one side at a time: the set side's 0 is the value, the unset side's
	// is "not set" (the clock's answer)
	b := put(t, fs, "b", "y")
	fs.SetTimes(b, 0, 0, false, true) // mtime only, epoch 0
	if at, mt, atSet, mtSet := b.StoredTimes(); atSet || !mtSet || mt != 0 {
		t.Errorf("mtime-only epoch 0: %d,%d set=%v,%v; want mtime 0 set, atime unset", at, mt, atSet, mtSet)
	}
	fs.SetTimes(b, 0, 7, true, false) // atime only, epoch 0: mtime keeps the 0 it holds
	if at, mt, atSet, mtSet := b.StoredTimes(); at != 0 || !atSet || !mtSet || mt != 0 {
		t.Errorf("atime-only epoch 0: %d,%d set=%v,%v; want atime 0 set, mtime 0 (kept) set", at, mt, atSet, mtSet)
	}
	// the stored 0 survives an fsync and a crash, like any durable pair
	fs.Fsync(a)
	fs.Fsync(fs.Root()) // the name is durable
	fs.Crash()
	if at, mt, atSet, mtSet := a.StoredTimes(); !atSet || !mtSet || at != 0 || mt != 0 {
		t.Fatalf("after fsync and crash: %d,%d set=%v,%v; want the stored 0,0", at, mt, atSet, mtSet)
	}
	// a write clears the stored pair, the set bits included, so the clock
	// is reported again
	if _, e := fs.WriteAt(a, []byte("y"), 0); e != OK {
		t.Fatal(e)
	}
	if at, mt, atSet, mtSet := a.StoredTimes(); atSet || mtSet || at != 0 || mt != 0 {
		t.Errorf("after a write: %d,%d set=%v,%v; want both unset", at, mt, atSet, mtSet)
	}
}

// A write or a truncate zeroes the live pair, so the clock is reported
// again; an empty write changes nothing, times included.
func TestWriteTruncateClearsTimes(t *testing.T) {
	fs := newFS(Mode{}, 1)
	a := put(t, fs, "a", "old")
	setTimes(t, fs, a, 100, 200)
	if _, e := fs.WriteAt(a, []byte("new"), 0); e != OK {
		t.Fatal(e)
	}
	if a.atime != 0 || a.mtime != 0 {
		t.Errorf("after a write: atime=%d mtime=%d, want both 0", a.atime, a.mtime)
	}
	setTimes(t, fs, a, 100, 200)
	if _, e := fs.WriteAt(a, []byte{}, 0); e != OK {
		t.Fatal(e)
	}
	if a.atime != 100 || a.mtime != 200 {
		t.Errorf("an empty write cleared the pair: atime=%d mtime=%d", a.atime, a.mtime)
	}
	setTimes(t, fs, a, 100, 200)
	if e := fs.Truncate(a, 0); e != OK {
		t.Fatal(e)
	}
	if a.atime != 0 || a.mtime != 0 {
		t.Errorf("after a truncate: atime=%d mtime=%d, want both 0", a.atime, a.mtime)
	}
}

// The crash rule: a stored time that no fsync or journal commit made
// durable is lost, and the durable pair (here: unset) comes back.
func TestTimesCrashBeforeFsync(t *testing.T) {
	fs := newFS(Mode{}, 1)
	a := put(t, fs, "a", "x")
	fs.Fsync(a)
	fs.Fsync(fs.Root()) // the file's name is durable, so the crash keeps the file
	setTimes(t, fs, a, 100, 200)
	fs.Crash()
	if a.atime != 0 || a.mtime != 0 {
		t.Errorf("after a crash before any fsync: atime=%d mtime=%d, want both 0", a.atime, a.mtime)
	}
}

// An fsync of the file makes its stored pair durable; a later write zeroes
// the live pair, and only a commit after it makes "unset" durable.
func TestTimesDurableAtFsync(t *testing.T) {
	fs := newFS(Mode{}, 1)
	a := put(t, fs, "a", "x")
	fs.Fsync(a)
	fs.Fsync(fs.Root()) // the name is durable
	setTimes(t, fs, a, 100, 200)
	fs.Fsync(a)
	fs.Crash()
	if a.atime != 100 || a.mtime != 200 {
		t.Fatalf("after fsync and crash: atime=%d mtime=%d, want 100, 200", a.atime, a.mtime)
	}
	// a write zeroes the live pair; the write's zeroed pair folds at the
	// fsync that follows it, as the write's mtime would on Linux
	if _, e := fs.WriteAt(a, []byte("y"), 0); e != OK {
		t.Fatal(e)
	}
	fs.Crash() // no fsync since the write: the stored pair comes back
	if a.atime != 100 || a.mtime != 200 {
		t.Errorf("after a write and a crash: atime=%d mtime=%d, want the durable 100, 200", a.atime, a.mtime)
	}
	// the recovered pair is the live one now, so a write, an fsync and a
	// crash make "unset" durable (the write's mtime on Linux)
	if _, e := fs.WriteAt(a, []byte("z"), 0); e != OK {
		t.Fatal(e)
	}
	fs.Fsync(a)
	fs.Crash()
	if a.atime != 0 || a.mtime != 0 {
		t.Errorf("after write, fsync and crash: atime=%d mtime=%d, want both 0", a.atime, a.mtime)
	}
}

// An fsync of the directory makes a file's stored pair durable, as the
// journal commit it closes carries the inode's metadata (strict POSIX: a
// file fsync of another file commits no journal and folds nothing).
func TestTimesDurableAtDirFsync(t *testing.T) {
	fs := newFS(Mode{}, 1)
	a := put(t, fs, "a", "x")
	b := put(t, fs, "b", "y")
	fs.Fsync(a)
	fs.Fsync(b)
	fs.Fsync(fs.Root()) // both names durable
	setTimes(t, fs, a, 100, 200)
	fs.Fsync(b) // a file fsync under FSPosix commits no journal
	fs.Crash()
	if a.atime != 0 || a.mtime != 0 {
		t.Fatalf("after another file's fsync and a crash: atime=%d mtime=%d, want both 0", a.atime, a.mtime)
	}
	setTimes(t, fs, a, 100, 200)
	fs.Fsync(fs.Root()) // the directory fsync commits the journal
	fs.Crash()
	if a.atime != 100 || a.mtime != 200 {
		t.Errorf("after a directory fsync and a crash: atime=%d mtime=%d, want 100, 200", a.atime, a.mtime)
	}
}

// A journal commit with no fsync of the file itself (another file's fsync
// under a journaling profile, or the periodic one) folds the pair too.
func TestTimesDurableAtCommit(t *testing.T) {
	fs := newFS(Mode{FileSyncCommitsJournal: true}, 1)
	a := put(t, fs, "a", "x")
	b := put(t, fs, "b", "y")
	fs.Fsync(a)
	fs.Fsync(b)
	fs.Fsync(fs.Root())
	setTimes(t, fs, a, 100, 200)
	fs.Fsync(b) // ext4-like: the fsync commits the journal
	fs.Crash()
	if a.atime != 100 || a.mtime != 200 {
		t.Errorf("after a journal commit and a crash: atime=%d mtime=%d, want 100, 200", a.atime, a.mtime)
	}
}

// The stored-times state matrix: one row per stored field pair (both sides,
// the epoch zeros, one side alone, never set, cleared by a write) times the
// durability path (no sync, the file's fsync, the directory's journal
// commit) times the end (still running, power loss, clone). Each row states
// what a stat reads and what Linux does there: a stored time reads back
// exactly on every path that carried it — live until an end, the durable
// one after a crash, the copy's own on a clone; a stored time no sync
// carried is lost at a crash and the clock is reported again; a write
// clears the pair with its set bits, and no sync invents a set bit on an
// inode that stored no time — so a never-set field is the clock, never 1970,
// whatever value the unset side holds. Its mutants are rows T01-T06 of
// testdata/times-matrix-mutants.tsv (the set bit of the restore, the Sync
// fold, the commit fold, clearedTimes and the clone), each killed here.
type timesSpec int

const (
	tsBoth    timesSpec = iota // SetTimes(a, 100, 200, true, true)
	tsEpoch                    // SetTimes(a, 0, 0, true, true): a stored 0 is a value, not "unset"
	tsAtime                    // SetTimes(a, 100, 0, true, false): atime stored, mtime unset
	tsMtime                    // SetTimes(a, 0, 200, false, true): mtime stored, atime unset
	tsNever                    // nothing stored
	tsCleared                  // both stored, then a write clears the live pair
)

type timesCell struct {
	name               string
	spec               timesSpec
	path               string // "none", "file" (the file's fsync), "dir" (the directory's journal commit)
	end                string // "run", "crash", "clone"
	wantA, wantM       int64
	wantASet, wantMSet bool
	why                string // Linux's answer for the cell
}

func timesMatrix() []timesCell {
	stored := "Linux: utimensat's stored time survives this path"
	cells := []timesCell{}
	// The four stored pairs: what SetTimes holds and what every path and end
	// but one reads. With no sync before a crash nothing carried the pair,
	// so that one cell (none/crash) reads the unset pair — the zero cell,
	// the clock on both sides, its values unused — and its why says so.
	for _, s := range []struct {
		name       string
		spec       timesSpec
		aVal, mVal int64
		aSet, mSet bool
		why        map[string]string
	}{
		{
			name: "both", spec: tsBoth, aVal: 100, mVal: 200, aSet: true, mSet: true,
			why: map[string]string{
				"none/run":   "the live pair is what a stat reads before any sync",
				"none/crash": "utimensat reached no fsync or commit; power loss restores the durable pair, which stored nothing: the clock again, not 1970",
				"none/clone": "the clone carries the live pair",
				"file/run":   "the fsync folds the live pair and leaves it live",
				"file/crash": stored + " (fsync of the file)",
				"file/clone": "the clone carries the live pair the fsync folded",
				"dir/run":    "the journal commit the directory fsync closes folds the pair; it stays live",
				"dir/crash":  stored + " (the commit the directory fsync forces)",
				"dir/clone":  "the clone carries the live pair the commit folded",
			},
		},
		{
			name: "epoch0", spec: tsEpoch, aVal: 0, mVal: 0, aSet: true, mSet: true,
			why: map[string]string{
				"none/run":   "a stored 0 is a value: it reads 0 with its set bit, not the clock",
				"none/crash": "a stored 0 no sync carried is lost like any stored time: the clock again, not the epoch",
				"none/clone": "the clone carries the stored 0s",
				"file/run":   "the fold keeps the stored 0 a value",
				"file/crash": "a stored 0 is durable like any stored pair: it reads 0 (set) after the crash",
				"file/clone": "the clone carries the stored 0s the fsync folded",
				"dir/run":    "the commit keeps the stored 0 a value",
				"dir/crash":  "a stored 0 carried by the commit reads 0 (set) after the crash",
				"dir/clone":  "the clone carries the stored 0s the commit folded",
			},
		},
		{
			name: "atime", spec: tsAtime, aVal: 100, mVal: 0, aSet: true,
			why: map[string]string{
				"none/run":   "the stored atime reads back; the unset mtime is the clock",
				"none/crash": "neither side is durable: the clock on both",
				"none/clone": "the clone carries the stored atime and the unset mtime",
				"file/run":   "the fsync folds the pair as it is, the unset side included",
				"file/crash": stored + "; the mtime was never stored, so it stays the clock",
				"file/clone": "the clone carries the pair as folded",
				"dir/run":    "the commit folds the pair as it is",
				"dir/crash":  stored + "; the mtime was never stored, so it stays the clock",
				"dir/clone":  "the clone carries the pair as folded",
			},
		},
		{
			name: "mtime", spec: tsMtime, mVal: 200, mSet: true,
			why: map[string]string{
				"none/run":   "the stored mtime reads back; the unset atime is the clock",
				"none/crash": "neither side is durable: the clock on both",
				"none/clone": "the clone carries the stored mtime and the unset atime",
				"file/run":   "the fsync folds the pair as it is, the unset side included",
				"file/crash": stored + "; the atime was never stored, so it stays the clock",
				"file/clone": "the clone carries the pair as folded",
				"dir/run":    "the commit folds the pair as it is",
				"dir/crash":  stored + "; the atime was never stored, so it stays the clock",
				"dir/clone":  "the clone carries the pair as folded",
			},
		},
	} {
		for _, path := range []string{"none", "file", "dir"} {
			for _, end := range []string{"run", "crash", "clone"} {
				p := path + "/" + end
				c := timesCell{name: s.name + "/" + p, spec: s.spec, path: path, end: end, why: s.why[p]}
				if path != "none" || end != "crash" { // a pair a sync carried (or no crash) survives this cell
					c.wantA, c.wantASet, c.wantM, c.wantMSet = s.aVal, s.aSet, s.mVal, s.mSet
				}
				cells = append(cells, c)
			}
		}
	}
	// The never-set pair (nothing stored) and the cleared one (both stored,
	// then a write): every cell of both reads the unset pair, the clock
	// again, so the zero cell is the row.
	for _, s := range []struct {
		name string
		spec timesSpec
		why  map[string]string
	}{
		{
			name: "never", spec: tsNever,
			why: map[string]string{
				"none/run":   "never set: the clock, not 1970",
				"none/crash": "the durable pair stored nothing: the clock again",
				"none/clone": "the copy stores nothing either",
				"file/run":   "an fsync of an inode that stored no time invents no set bit",
				"file/crash": "a sync cannot make the pair stored: after the crash, the clock again",
				"file/clone": "the copy holds the unset pair the fsync folded",
				"dir/run":    "a commit of an inode that stored no time invents no set bit",
				"dir/crash":  "a commit cannot make the pair stored: after the crash, the clock again",
				"dir/clone":  "the copy holds the unset pair the commit folded",
			},
		},
		{
			name: "cleared", spec: tsCleared,
			why: map[string]string{
				"none/run":   "the write reports mtime=now (the model: no stored time), so the stored pair is gone with its set bits",
				"none/crash": "the cleared pair never folded; the durable pair stored nothing",
				"none/clone": "the clone carries the cleared live pair",
				"file/run":   "the write's fsync folds the cleared pair",
				"file/crash": "Linux: the write's mtime=now is durable; the model: unset",
				"file/clone": "the clone carries the cleared pair as folded",
				"dir/run":    "the commit folds the cleared pair",
				"dir/crash":  "Linux: the commit carries the write's mtime=now; the model: unset durable",
				"dir/clone":  "the clone carries the cleared pair as folded",
			},
		},
	} {
		for _, path := range []string{"none", "file", "dir"} {
			for _, end := range []string{"run", "crash", "clone"} {
				p := path + "/" + end
				cells = append(cells, timesCell{name: s.name + "/" + p, spec: s.spec, path: path, end: end, why: s.why[p]})
			}
		}
	}
	return cells
}

func TestStoredTimesMatrix(t *testing.T) {
	for _, c := range timesMatrix() {
		t.Run(c.name, func(t *testing.T) {
			fs := newFS(Mode{}, 1)
			a := put(t, fs, "a", "x")
			fs.Fsync(fs.Root()) // the name is durable; nothing stored yet, so the commit folds nothing
			switch c.spec {
			case tsBoth:
				setTimes(t, fs, a, 100, 200)
			case tsEpoch:
				setTimes(t, fs, a, 0, 0)
			case tsAtime:
				fs.SetTimes(a, 100, 0, true, false)
			case tsMtime:
				fs.SetTimes(a, 0, 200, false, true)
			case tsCleared:
				setTimes(t, fs, a, 100, 200)
				if _, e := fs.WriteAt(a, []byte("y"), 0); e != OK {
					t.Fatal(e)
				}
			}
			switch c.path {
			case "file":
				fs.Fsync(a)
			case "dir":
				fs.Fsync(fs.Root()) // the journal commit folds every pending pair
			}
			switch c.end {
			case "crash":
				fs.Crash() // the durable pair is the live one on a now
			case "clone":
				cc, _ := fs.Clone(newFS(Mode{}, 2).Rng())
				a = cc.inodes[a.Ino]
			}
			at, mt, atSet, mtSet := a.StoredTimes()
			if at != c.wantA || mt != c.wantM || atSet != c.wantASet || mtSet != c.wantMSet {
				t.Errorf("read atime=%d set=%v mtime=%d set=%v; want %d,%v %d,%v (Linux: %s)",
					at, atSet, mt, mtSet, c.wantA, c.wantASet, c.wantM, c.wantMSet, c.why)
			}
		})
	}
}

// Clone keeps the symlink fields and the stored times, the pending list
// included, so the copy's own commit folds the copied pending pair.
func TestCloneKeepsSymlinkAndTimes(t *testing.T) {
	fs := newFS(Mode{}, 1)
	a := put(t, fs, "a", "x")
	setTimes(t, fs, a, 100, 200)
	fs.Fsync(a) // the durable pair is 100, 200
	// live 100, 300, pending
	fs.SetTimes(a, 0, 300, false, true)
	if e := fs.Symlink(fs.Root(), "l", "a"); e != OK {
		t.Fatal(e)
	}
	c, _ := fs.Clone(newFS(Mode{}, 2).Rng())
	ca := c.inodes[a.Ino]
	if ca.atime != 100 || ca.mtime != 300 || ca.atimeDur != 100 || ca.mtimeDur != 200 || !ca.timesPending {
		t.Fatalf("the clone's times: live %d,%d durable %d,%d pending %v", ca.atime, ca.mtime, ca.atimeDur, ca.mtimeDur, ca.timesPending)
	}
	cl, e := c.LookupNoFollow(c.Root(), "l")
	if e != OK || !cl.Symlink || cl.target != "a" {
		t.Fatalf("the clone's link: %v, %v", cl, e)
	}
	if in, e := c.Lookup(c.Root(), "l"); e != OK || in != ca {
		t.Errorf("the clone's link does not reach the clone's file")
	}
	// the copied pending list folds at the copy's commit, and the folded
	// pair survives the copy's crash
	c.Fsync(c.Root())
	if ca.atimeDur != 100 || ca.mtimeDur != 300 || ca.timesPending {
		t.Errorf("the copy's commit did not fold the copied pending pair: durable %d,%d pending %v", ca.atimeDur, ca.mtimeDur, ca.timesPending)
	}
	c.Crash()
	if ca.atime != 100 || ca.mtime != 300 {
		t.Errorf("after the copy's crash: atime=%d mtime=%d, want 100, 300", ca.atime, ca.mtime)
	}
}

// ---- the follow budget counts components too ----

// The budget counts every followed link, a component's as much as the last
// component's (Linux's total_link_count): 40 self -> . components resolve,
// 41 are ELOOP, and a 2-link component chain plus a 38-link tail resolves
// where a 39-link tail is ELOOP (40 follows either way).
func TestSymlinkBudgetComponents(t *testing.T) {
	fs := newFS(Mode{}, 1)
	if e := fs.Mkdir(fs.Root(), "d"); e != OK {
		t.Fatal(e)
	}
	f := put(t, fs, "d/f", "data")
	link := func(name, target string) {
		t.Helper()
		if e := fs.Symlink(fs.Root(), "d/"+name, target); e != OK {
			t.Fatalf("symlink %s: %v", name, e)
		}
	}
	link("self", ".")
	deep := func(n int) string { return "d/" + strings.Repeat("self/", n) + "f" }
	if in, e := fs.Lookup(fs.Root(), deep(40)); e != OK || in != f {
		t.Errorf("40 self components = %v, want d/f (%v)", in, e)
	}
	if _, e := fs.Lookup(fs.Root(), deep(41)); e != ELOOP {
		t.Errorf("41 self components = %v, want ELOOP", e)
	}
	// x1 -> x2 -> . : a component chain of two follows
	link("x1", "x2")
	link("x2", ".")
	if in, e := fs.Lookup(fs.Root(), "d/x1/"+strings.Repeat("self/", 38)+"f"); e != OK || in != f {
		t.Errorf("2-link chain + 38-link tail = %v, %v; want d/f (40 follows)", in, e)
	}
	if _, e := fs.Lookup(fs.Root(), "d/x1/"+strings.Repeat("self/", 39)+"f"); e != ELOOP {
		t.Errorf("2-link chain + 39-link tail = %v, want ELOOP (41 follows)", e)
	}
}

// ---- stored times and the writeback landing ----

// A writeback landing persists the file's data but folds no stored time:
// only an fsync of the file, of a directory, or a journal commit does. The
// review's sequence: put, fsync, fsync root, write (arms the timer), set
// times, tick to the landing, then the fsync that folds, then a crash.
func TestTimesNotFoldedAtLanding(t *testing.T) {
	fs, now := wbDisk(t, Mode{FS: FSExt4})
	a := put(t, fs, "a", "x")
	fs.Fsync(a)
	fs.Fsync(fs.Root())
	if _, e := fs.WriteAt(a, []byte("y"), 0); e != OK { // same size: arms the writeback timer, no commit timer
		t.Fatal(e)
	}
	setTimes(t, fs, a, 100, 200)
	*now = int64(40 * time.Second)
	fs.tick() // the landing: persistFile, no fold
	if a.atimeDur != 0 || a.mtimeDur != 0 || !a.timesPending || a.atime != 100 || a.mtime != 200 {
		t.Fatalf("the landing folded the stored pair: live %d,%d durable %d,%d pending %v",
			a.atime, a.mtime, a.atimeDur, a.mtimeDur, a.timesPending)
	}
	fs.Fsync(a) // the file's own fsync folds it
	if a.atimeDur != 100 || a.mtimeDur != 200 {
		t.Fatalf("after the fsync: durable %d,%d, want 100, 200", a.atimeDur, a.mtimeDur)
	}
	fs.Crash()
	if a.atime != 100 || a.mtime != 200 {
		t.Errorf("after the crash: atime=%d mtime=%d, want 100, 200", a.atime, a.mtime)
	}
}

// A failed or lost fsync folds nothing: the pending mark and the durable
// pair are untouched, and the live pair survives the crash unchanged
// because the durable pair is still the old one.
func TestTimesSurviveFailedFsync(t *testing.T) {
	// a lost fsync (LostFsyncProb 1 returns OK and persists nothing)
	fs := newFS(Mode{LostFsyncProb: 1}, 1)
	a := put(t, fs, "a", "x")
	fs.Fsync(a)
	fs.Fsync(fs.Root())
	setTimes(t, fs, a, 100, 200)
	if lost := fs.Fsync(a); !lost {
		t.Fatalf("precondition: the fsync was not lost")
	}
	if a.atimeDur != 0 || a.mtimeDur != 0 || !a.timesPending {
		t.Fatalf("a lost fsync folded the pair: durable %d,%d pending %v", a.atimeDur, a.mtimeDur, a.timesPending)
	}
	fs.Crash()
	if a.atime != 0 || a.mtime != 0 {
		t.Errorf("after the crash: atime=%d mtime=%d, want the durable pair 0, 0", a.atime, a.mtime)
	}
	// an fsync that fails with a picked EIO folds nothing either
	fs = newFS(Mode{}, 2)
	a = put(t, fs, "a", "x")
	fs.Fsync(a)
	fs.Fsync(fs.Root())
	setTimes(t, fs, a, 100, 200)
	fs.SetPicks(map[int]Errno{fs.Ops(): EIO})
	if _, e := fs.Sync(a); e != EIO {
		t.Fatalf("precondition: the fsync returned %v, want EIO", e)
	}
	if a.atimeDur != 0 || a.mtimeDur != 0 || !a.timesPending {
		t.Fatalf("a failed fsync folded the pair: durable %d,%d pending %v", a.atimeDur, a.mtimeDur, a.timesPending)
	}
	fs.Crash()
	if a.atime != 0 || a.mtime != 0 {
		t.Errorf("after the crash: atime=%d mtime=%d, want the durable pair 0, 0", a.atime, a.mtime)
	}
}

// ---- symlink gates under the persistent fault states, and type checks ----

// SetFull(true) fails Symlink with ENOSPC (a link takes the space gate like
// a mkdir); a shut-down filesystem fails it with the shut error.
func TestSymlinkGatesStates(t *testing.T) {
	fs := newFS(Mode{}, 1)
	put(t, fs, "f", "data")
	fs.SetFull(true)
	if e := fs.Symlink(fs.Root(), "l", "f"); e != ENOSPC {
		t.Errorf("Symlink on a full disk = %v, want ENOSPC", e)
	}
	if _, e := fs.LookupNoFollow(fs.Root(), "l"); e != ENOENT {
		t.Errorf("the failed symlink created l: %v", e)
	}
	fs.SetFull(false)
	if e := fs.Symlink(fs.Root(), "l", "f"); e != OK {
		t.Errorf("Symlink after the full state cleared = %v, want OK", e)
	}
	fs = newFS(Mode{}, 2)
	put(t, fs, "f", "data")
	fs.SetShutdown(true)
	want := fs.shutErr()
	if want == OK {
		t.Fatalf("precondition: shutErr on a shut-down filesystem is OK")
	}
	if e := fs.Symlink(fs.Root(), "l", "f"); e != want {
		t.Errorf("Symlink on a shut-down filesystem = %v, want %v", e, want)
	}
	if _, e := fs.LookupNoFollow(fs.Root(), "l"); e != ENOENT {
		t.Errorf("the failed symlink created l: %v", e)
	}
	// the state gate precedes the target check: an empty target on a
	// shut-down filesystem is the state error, not ENOENT
	if e := fs.Symlink(fs.Root(), "e", ""); e != want {
		t.Errorf("Symlink with an empty target on a shut-down filesystem = %v, want %v", e, want)
	}
}

// Rmdir and the rename type checks act on the link itself: a link is not a
// directory (Rmdir is ENOTDIR, renaming a directory onto a link is ENOTDIR,
// renaming a link onto a directory is EISDIR), and a rename over a link
// replaces the link.
func TestSymlinkTypeChecks(t *testing.T) {
	fs := newFS(Mode{}, 1)
	put(t, fs, "f", "data")
	if e := fs.Symlink(fs.Root(), "l", "f"); e != OK {
		t.Fatal(e)
	}
	if e := fs.Rmdir(fs.Root(), "l"); e != ENOTDIR {
		t.Errorf("Rmdir(link) = %v, want ENOTDIR", e)
	}
	if s, e := fs.Readlink(fs.Root(), "l"); e != OK || s != "f" {
		t.Errorf("Rmdir changed the link: Readlink = %q, %v", s, e)
	}
	if e := fs.Mkdir(fs.Root(), "d"); e != OK {
		t.Fatal(e)
	}
	if e := fs.Rename(fs.Root(), "l", fs.Root(), "d"); e != EISDIR {
		t.Errorf("Rename(link, dir) = %v, want EISDIR", e)
	}
	if e := fs.Rename(fs.Root(), "d", fs.Root(), "l"); e != ENOTDIR {
		t.Errorf("Rename(dir, link) = %v, want ENOTDIR", e)
	}
	// a rename over a link replaces the link, not the target
	if e := fs.Rename(fs.Root(), "f", fs.Root(), "l"); e != OK {
		t.Fatal(e)
	}
	if s, e := fs.Readlink(fs.Root(), "l"); e != EINVAL {
		t.Errorf("the rename left a link at l: Readlink = %q, %v", s, e)
	}
	if _, e := fs.LookupNoFollow(fs.Root(), "f"); e != ENOENT {
		t.Errorf("the renamed file is still at f: %v", e)
	}
	if got, ok := read(fs, "l"); !ok || got != "data" {
		t.Errorf("l holds %q, %v; want the renamed file's data", got, ok)
	}
}
