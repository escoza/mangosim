package disk

import (
	"maps"
	"math/rand/v2"
	"testing"
)

// stateFS is a disk with injected-error rates and a counting Hook, so a test
// can check that an op a state fails makes no draw and no Hook call.
func stateFS(m Mode) (fs *FS, draws *int, hooks *int) {
	src := &countSrc{src: rand.NewPCG(3, 9)}
	m.EIOProb, m.ENOSPCProb = 1e-9, 1e-9 // draw on every op, practically never fail
	fs = New(m, rand.New(src))
	h := new(int)
	fs.Hook = func(drawn Errno, canEIO, canSpace bool) Errno { *h++; return drawn }
	return fs, &src.n, h
}

// noDraw runs op and fails the test if it drew randomness or called Hook,
// or returned something other than want.
func noDraw(t *testing.T, name string, draws, hooks *int, want Errno, op func() Errno) {
	t.Helper()
	d, h := *draws, *hooks
	if e := op(); e != want {
		t.Fatalf("%s: got errno %d, want %d", name, e, want)
	}
	if *draws != d || *hooks != h {
		t.Fatalf("%s: a state error drew %d values and made %d Hook calls", name, *draws-d, *hooks-h)
	}
}

// durable makes file p hold data, durably, with its entry.
func durable(t *testing.T, fs *FS, p string, data string) *Inode {
	t.Helper()
	f := mustOpen(t, fs, p, create)
	if _, e := fs.WriteAt(f, []byte(data), 0); e != OK {
		t.Fatal(e)
	}
	if _, e := fs.Sync(f); e != OK {
		t.Fatal(e)
	}
	if _, e := fs.Sync(fs.Root()); e != OK {
		t.Fatal(e)
	}
	return f
}

// disk-full: every op that can take ENOSPC (a write into a block with no
// allocated byte, Allocate, and on posix create, mkdir, rename) returns it, a write
// landing the bytes before the first block that needs space (the tail of
// the file's last allocated block, D10); writes that allocate nothing, and
// truncates, work; it survives a crash; clearing it restores everything.
func TestDiskFull(t *testing.T) {
	fs, draws, hooks := stateFS(Mode{})
	f := durable(t, fs, "a", "hello")
	fs.Mkdir(fs.Root(), "d")
	fs.SetFull(true)
	before := fs.Dump()["a"]
	// A write into an unallocated block fails (block 1 here, past the file's
	// last allocated block 0) and lands nothing: its first byte needs space.
	noDraw(t, "write past the last block", draws, hooks, ENOSPC, func() Errno { _, e := fs.WriteAt(f, []byte("more"), 4096); return e })
	if got := fs.Dump()["a"]; got != before {
		t.Fatalf("a full disk landed bytes: %q", got)
	}
	// A write spanning from the last allocated block into a new one lands
	// the bytes before the first block that needs space (2 of 3 here, the
	// tail of block 0) and fails the rest, as ext4 and XFS do (D10, the
	// unaligned write: 3096 of 16384).
	n := 0
	noDraw(t, "write spanning into it", draws, hooks, ENOSPC, func() Errno { var e Errno; n, e = fs.WriteAt(f, []byte("JJJ"), 4094); return e })
	if n != 2 {
		t.Fatalf("the spanning write landed %d, want 2", n)
	}
	// Writes that allocate no block: an in-place overwrite of allocated
	// bytes (ext4, XFS), an append inside the last partly-filled block, and
	// one past the end but still inside it.
	if n, e := fs.WriteAt(f, []byte("J"), 0); n != 1 || e != OK {
		t.Fatalf("overwrite: %d %v", n, e)
	}
	if n, e := fs.WriteAt(f, []byte("ELLO"), 1); n != 4 || e != OK {
		t.Fatalf("overwrite to the end: %d %v", n, e)
	}
	if n, e := fs.WriteAt(f, []byte("app"), 5); n != 3 || e != OK {
		t.Fatalf("append within the last block: %d %v", n, e)
	}
	if n, e := fs.WriteAt(f, []byte("far"), 4000); n != 3 || e != OK {
		t.Fatalf("write past the end within the last block: %d %v", n, e)
	}
	if got := fs.Dump()["a"]; len(got) != 4096 || got[:8] != "JELLOapp" || got[4000:4003] != "far" || got[4094:] != "JJ" {
		t.Fatalf("after the writes: %d bytes, %q..%q..%q", len(got), got[:8], got[4000:4003], got[4094:])
	}
	// A truncate never allocates (a growing one is a hole, no block).
	if e := fs.Truncate(f, 8192); e != OK {
		t.Fatalf("growing truncate: %v", e)
	}
	noDraw(t, "create", draws, hooks, ENOSPC, func() Errno { _, e := fs.Open(fs.Root(), "b", create); return e })
	noDraw(t, "mkdir", draws, hooks, ENOSPC, func() Errno { return fs.Mkdir(fs.Root(), "e") })
	noDraw(t, "rename", draws, hooks, ENOSPC, func() Errno { return fs.Rename(fs.Root(), "a", fs.Root(), "c") })
	if fs.Stats.StateErrs != 5 || fs.Stats.ENOSPCs != 0 {
		t.Fatalf("stats: %+v", fs.Stats)
	}
	// Not ENOSPC ops: they draw as before and succeed.
	if e := fs.Truncate(f, 2); e != OK {
		t.Fatalf("shrinking truncate: %v", e)
	}
	if _, e := fs.ReadAt(f, make([]byte, 2), 0); e != OK {
		t.Fatalf("read: %v", e)
	}
	if _, e := fs.Sync(f); e != OK {
		t.Fatalf("fsync: %v", e)
	}
	if e := fs.Rmdir(fs.Root(), "d"); e != OK {
		t.Fatalf("rmdir: %v", e)
	}
	if n, e := fs.WriteAt(f, nil, 0); n != 0 || e != OK {
		t.Fatalf("zero-length write: %d %v", n, e)
	}
	fs.Crash()
	if !fs.Full() {
		t.Fatal("a crash cleared disk-full")
	}
	f, _ = fs.Lookup(fs.Root(), "a")
	if _, e := fs.WriteAt(f, []byte("x"), 8192); e != ENOSPC {
		t.Fatalf("write after crash: %v", e)
	}
	fs.SetFull(false)
	if _, e := fs.WriteAt(f, []byte("x"), 0); e != OK {
		t.Fatalf("write after clear: %v", e)
	}
}

// Holes: a hole a growing truncate or a write past the end left unwritten
// needs a new block only where it spans one (a whole block lies inside it);
// a hole inside the file's last partly-filled block is in an allocated
// block and needs none. Writing a hole allocates it; a shrinking truncate
// drops it; a clone keeps it.
func TestDiskFullHoles(t *testing.T) {
	fs, _, _ := stateFS(Mode{})
	// 5000 bytes: block 0 full, block 1 partly ([4096,5000)).
	f := durable(t, fs, "a", string(make([]byte, 5000)))
	if e := fs.Truncate(f, 3*4096+512); e != OK { // hole [5000,12800)
		t.Fatal(e)
	}
	fs.SetFull(true)
	w := func(off int64, n int) Errno { _, e := fs.WriteAt(f, make([]byte, n), off); return e }
	for _, tc := range []struct {
		off  int64
		n    int
		want Errno
	}{
		{0, 10, OK},        // allocated
		{4996, 4, OK},      // up to the last allocated byte
		{4998, 5, OK},      // allocated into the hole, all inside block 1
		{6000, 8, OK},      // the hole's middle, still block 1
		{8190, 8, ENOSPC},  // spans from block 1 into block 2 (wholly in the hole)
		{8192, 1, ENOSPC},  // first byte of block 2
		{12280, 8, ENOSPC}, // the hole's end, block 2
		{12288, 8, ENOSPC}, // block 3, wholly in the hole
		{8100, 200, ENOSPC},
		{6000, 0, OK}, // empty
	} {
		if got := w(tc.off, tc.n); got != tc.want {
			t.Errorf("write %d bytes at %d: errno %d, want %d", tc.n, tc.off, got, tc.want)
		}
	}
	// Writing the hole's first whole block allocates it; the block after it
	// still fails.
	fs.SetFull(false)
	if e := w(8192, 4096); e != OK {
		t.Fatal(e)
	}
	fs.SetFull(true)
	if e := w(8192, 10); e != OK {
		t.Fatalf("overwrite of the filled block: %d", e)
	}
	if e := w(12288+4, 4); e != ENOSPC {
		t.Fatalf("past the filled block: %d", e)
	}
	c, _ := fs.Clone(nil)
	cf, _ := c.Lookup(c.Root(), "a")
	if _, e := c.WriteAt(cf, []byte("x"), 12288+100); e != ENOSPC {
		t.Fatalf("clone lost the holes: %d", e)
	}
	fs.SetFull(false)
	if e := fs.Truncate(f, 6000); e != OK {
		t.Fatal(e)
	}
	fs.SetFull(true)
	if e := w(5000, 5); e != OK {
		t.Fatalf("after shrinking over the whole blocks: %d", e)
	}
	if e := w(8192, 1); e != ENOSPC {
		t.Fatalf("extend after shrink: %d", e)
	}
}

// bad-range: an uncached read in the range fails, writes land in the page
// cache, an fsync with a dirty sector in the range fails (and drops the
// dirty set under FsyncErrLinux); the range survives a crash.
func TestBadRange(t *testing.T) {
	for _, fe := range []FsyncErrMode{FsyncErrPosix, FsyncErrLinux} {
		t.Run(fe.String(), func(t *testing.T) {
			fs, draws, hooks := stateFS(Mode{FsyncErr: fe})
			durable(t, fs, "a", string(make([]byte, 2048))) // sectors 0-3
			durable(t, fs, "g", "other file")
			fs.Crash() // empty the page cache
			// the post-crash inodes: every read now goes to the disk, not the cache
			f, _ := fs.Lookup(fs.Root(), "a")
			g, _ := fs.Lookup(fs.Root(), "g")
			fs.AddBadRange(f, 1024, 1536) // sector 2
			noDraw(t, "read in range", draws, hooks, EIO, func() Errno { _, e := fs.ReadAt(f, make([]byte, 100), 1100); return e })
			noDraw(t, "read across", draws, hooks, EIO, func() Errno { _, e := fs.ReadAt(f, make([]byte, 1024), 512); return e })
			if _, e := fs.ReadAt(f, make([]byte, 512), 0); e != OK {
				t.Fatalf("read outside the range: %v", e)
			}
			if _, e := fs.ReadAt(g, make([]byte, 5), 0); e != OK {
				t.Fatalf("read of another file: %v", e)
			}
			// A write lands in the page cache; then the sector is cached.
			if _, e := fs.WriteAt(f, []byte("NEW"), 1100); e != OK {
				t.Fatalf("write: %v", e)
			}
			buf := make([]byte, 3)
			if _, e := fs.ReadAt(f, buf, 1100); e != OK || string(buf) != "NEW" {
				t.Fatalf("cached read: %q %v", buf, e)
			}
			noDraw(t, "fsync", draws, hooks, EIO, func() Errno { _, e := fs.Sync(f); return e })
			retry := func() Errno { _, e := fs.Sync(f); return e }
			if fe == FsyncErrPosix {
				// The data stays dirty: the retry fails again.
				noDraw(t, "retry", draws, hooks, EIO, retry)
				if len(f.dirty) != 1 {
					t.Fatalf("posix: dirty %v", f.dirty)
				}
			} else {
				// fsyncgate: the dirty set is gone, the retry returns OK and
				// persists nothing.
				if len(f.dirty) != 0 || fs.Stats.FsyncDropped != 1 {
					t.Fatalf("linux: dirty %v dropped %d", f.dirty, fs.Stats.FsyncDropped)
				}
				if seq, _ := fs.ErrSeq(f); seq != 1 {
					t.Fatalf("errseq %d", seq)
				}
				if e := retry(); e != OK {
					t.Fatalf("linux retry: %v", e)
				}
			}
			if fs.Stats.EIOs != 0 {
				t.Fatalf("state errors counted as injected: %+v", fs.Stats)
			}
			fs.Crash()
			f, _ = fs.Lookup(fs.Root(), "a")
			if string(f.data[1100:1103]) == "NEW" {
				t.Fatal("the bad-range write became durable")
			}
			if fs.BadRanges() != 1 {
				t.Fatal("a crash cleared the bad range")
			}
			if _, e := fs.ReadAt(f, make([]byte, 10), 1100); e != EIO {
				t.Fatalf("read after crash: %v", e)
			}
			if !fs.RemoveBadRange(f.Ino, 1024, 1536) {
				t.Fatal("remove")
			}
			if _, e := fs.ReadAt(f, make([]byte, 10), 1100); e != OK {
				t.Fatalf("read after remove: %v", e)
			}
		})
	}
}

// A bad range with to <= 0 runs to the end of the file, however it grows.
func TestBadRangeOpenEnded(t *testing.T) {
	fs := newFS(Mode{}, 1)
	f := durable(t, fs, "a", "x")
	fs.AddBadRange(f, 4096, 0)
	fs.WriteAt(f, []byte("y"), 100)
	if _, e := fs.Sync(f); e != OK {
		t.Fatalf("fsync below the range: %v", e)
	}
	fs.WriteAt(f, []byte("z"), 1<<20)
	if _, e := fs.Sync(f); e != EIO {
		t.Fatalf("fsync of a sector far past from: %v", e)
	}
}

// fs-readonly: mutating ops return EROFS; reads work; every fsync, clean or
// dirty, returns EROFS (ext4 v5.10 fsync.c:143-148) and persists nothing; a
// crash clears it.
func TestReadonly(t *testing.T) {
	fs, draws, hooks := stateFS(Mode{})
	f := durable(t, fs, "a", "hello")
	fs.Mkdir(fs.Root(), "d")
	fs.Sync(fs.Root())
	clean := durable(t, fs, "k", "x")
	fs.WriteAt(f, []byte("J"), 0) // dirty at the remount
	fs.SetReadonly(true)
	ro := []struct {
		name string
		op   func() Errno
	}{
		{"write", func() Errno { _, e := fs.WriteAt(f, []byte("x"), 0); return e }},
		{"truncate", func() Errno { return fs.Truncate(f, 1) }},
		{"grow", func() Errno { return fs.Truncate(f, 100) }},
		{"create", func() Errno { _, e := fs.Open(fs.Root(), "b", create); return e }},
		{"open O_TRUNC", func() Errno { _, e := fs.Open(fs.Root(), "a", OpenFlags{Trunc: true}); return e }},
		{"open for write", func() Errno { _, e := fs.Open(fs.Root(), "a", OpenFlags{Write: true}); return e }},
		{"mkdir", func() Errno { return fs.Mkdir(fs.Root(), "e") }},
		{"rmdir", func() Errno { return fs.Rmdir(fs.Root(), "d") }},
		{"unlink", func() Errno { return fs.Unlink(fs.Root(), "a") }},
		{"rename", func() Errno { return fs.Rename(fs.Root(), "a", fs.Root(), "c") }},
		{"dirty fsync", func() Errno { _, e := fs.Sync(f); return e }},
		{"clean dir fsync", func() Errno { _, e := fs.Sync(fs.Root()); return e }},
		{"clean file fsync", func() Errno { _, e := fs.Sync(clean); return e }},
	}
	for _, c := range ro {
		noDraw(t, c.name, draws, hooks, EROFS, c.op)
	}
	if len(f.dirty) != 1 || string(f.dur) != "hello" {
		t.Fatalf("EROFS fsync changed the data: dirty %v dur %q", f.dirty, f.dur)
	}
	// Reads and read-only opens: as before.
	buf := make([]byte, 5)
	if _, e := fs.ReadAt(f, buf, 0); e != OK || string(buf) != "Jello" {
		t.Fatalf("read: %q %v", buf, e)
	}
	if _, e := fs.Open(fs.Root(), "a", OpenFlags{}); e != OK {
		t.Fatalf("read-only open: %v", e)
	}
	if _, e := fs.Open(fs.Root(), "a", create); e != OK {
		t.Fatalf("O_CREAT open of an existing file, read-only: %v", e)
	}
	rep := fs.Crash()
	if fs.Readonly() {
		t.Fatal("a crash (remount) did not clear fs-readonly")
	}
	f, _ = fs.Lookup(fs.Root(), "a")
	if string(f.data) != "hello" || rep.DirtySectors != 1 {
		t.Fatalf("after crash: %q %+v", f.data, rep)
	}
	if _, e := fs.WriteAt(f, []byte("x"), 0); e != OK {
		t.Fatalf("write after remount: %v", e)
	}
}

// A directory fsync with uncommitted namespace ops fails too.
func TestReadonlyDirtyDirFsync(t *testing.T) {
	fs := newFS(Mode{}, 1)
	mustOpen(t, fs, "a", create)
	fs.SetReadonly(true)
	if _, e := fs.Sync(fs.Root()); e != EROFS {
		t.Fatalf("dir fsync with a pending create: %v", e)
	}
}

// On a read-only filesystem the mount check comes before the victim lookup:
// Linux's do_unlinkat, do_rmdir and do_renameat2 (fs/namei.c) call
// mnt_want_write (EROFS when sb_rdonly) right after resolving the parent
// and before they look up the victim or the source, so every errno those
// lookups derive — a missing name or source, unlink of a directory, rmdir
// of a file, a wrong-type rename target each way, a non-empty target
// directory, a rename of a directory into its own subtree — is EROFS, not
// ENOENT/EISDIR/ENOTDIR/ENOTEMPTY/EINVAL. A guest's "remove if present"
// (os.Remove ignoring ENOENT) must not see a name error on a dead
// filesystem. Each row first proves itself on a writable filesystem (the
// op returns the errno the row names, so the error path is real and the row
// mutates nothing), then asserts EROFS on the read-only one. The states
// draw nothing, so each read-only op is also checked for that.
func TestReadonlyNameOpsErrnoOrder(t *testing.T) {
	fs, draws, hooks := stateFS(Mode{})
	durable(t, fs, "a", "A")
	fs.Mkdir(fs.Root(), "d")
	mustOpen(t, fs, "d/f", create)
	fs.Mkdir(fs.Root(), "e")
	fs.Mkdir(fs.Root(), "c")
	fs.Sync(fs.Root())
	rows := []struct {
		name string
		want Errno // the errno on a writable filesystem, proving the row is real
		op   func() Errno
	}{
		{"unlink missing", ENOENT, func() Errno { return fs.Unlink(fs.Root(), "missing") }},
		{"unlink a dir", EISDIR, func() Errno { return fs.Unlink(fs.Root(), "d") }},
		{"rmdir a file", ENOTDIR, func() Errno { return fs.Rmdir(fs.Root(), "a") }},
		{"rmdir non-empty", ENOTEMPTY, func() Errno { return fs.Rmdir(fs.Root(), "d") }},
		{"rename missing source", ENOENT, func() Errno { return fs.Rename(fs.Root(), "missing", fs.Root(), "x") }},
		{"rename file over dir", EISDIR, func() Errno { return fs.Rename(fs.Root(), "a", fs.Root(), "e") }},
		{"rename dir over file", ENOTDIR, func() Errno { return fs.Rename(fs.Root(), "d", fs.Root(), "a") }},
		{"rename into non-empty dir", ENOTEMPTY, func() Errno { return fs.Rename(fs.Root(), "c", fs.Root(), "d") }},
		{"rename dir into own subtree", EINVAL, func() Errno { return fs.Rename(fs.Root(), "d", fs.Root(), "d/g") }},
	}
	for _, r := range rows {
		if e := r.op(); e != r.want {
			t.Fatalf("%s on a writable fs: errno %d, want %d (the row must be real)", r.name, e, r.want)
		}
	}
	fs.SetReadonly(true)
	for _, r := range rows {
		noDraw(t, r.name, draws, hooks, EROFS, r.op)
	}
}

// fs-shutdown: every op returns EIO, reads and opens included; a crash
// clears it.
func TestShutdown(t *testing.T) {
	fs, draws, hooks := stateFS(Mode{})
	f := durable(t, fs, "a", "hello")
	fs.SetShutdown(true)
	ops := []struct {
		name string
		op   func() Errno
	}{
		{"read", func() Errno { _, e := fs.ReadAt(f, make([]byte, 5), 0); return e }},
		{"open", func() Errno { _, e := fs.Open(fs.Root(), "a", OpenFlags{}); return e }},
		{"open missing", func() Errno { _, e := fs.Open(fs.Root(), "zz", OpenFlags{}); return e }},
		{"write", func() Errno { _, e := fs.WriteAt(f, []byte("x"), 0); return e }},
		{"zero write", func() Errno { _, e := fs.WriteAt(f, nil, 0); return e }},
		{"truncate", func() Errno { return fs.Truncate(f, 1) }},
		{"create", func() Errno { _, e := fs.Open(fs.Root(), "b", create); return e }},
		{"mkdir", func() Errno { return fs.Mkdir(fs.Root(), "e") }},
		{"unlink", func() Errno { return fs.Unlink(fs.Root(), "a") }},
		{"rename", func() Errno { return fs.Rename(fs.Root(), "a", fs.Root(), "c") }},
		{"clean fsync", func() Errno { _, e := fs.Sync(f); return e }},
		{"dir fsync", func() Errno { _, e := fs.Sync(fs.Root()); return e }},
		{"stat", func() Errno { return fs.StatErr() }},
	}
	for _, c := range ops {
		noDraw(t, c.name, draws, hooks, EIO, c.op)
	}
	if fs.Stats.EIOs != 0 {
		t.Fatalf("state errors counted as injected: %+v", fs.Stats)
	}
	fs.Crash()
	if fs.Shutdown() {
		t.Fatal("a crash (remount) did not clear fs-shutdown")
	}
	f, _ = fs.Lookup(fs.Root(), "a")
	if _, e := fs.ReadAt(f, make([]byte, 5), 0); e != OK {
		t.Fatalf("read after remount: %v", e)
	}
}

// Clone copies the states (snapshots fork a disk mid-fault).
func TestCloneCopiesStates(t *testing.T) {
	fs := newFS(Mode{}, 1)
	f := durable(t, fs, "a", "x")
	fs.SetFull(true)
	fs.SetReadonly(true)
	fs.SetShutdown(true)
	fs.AddBadRange(f, 0, 512)
	c, _ := fs.Clone(rand.New(rand.NewPCG(1, 2)))
	if !c.Full() || !c.Readonly() || !c.Shutdown() || c.BadRanges() != 1 {
		t.Fatal("clone lost a state")
	}
	c.RemoveBadRange(f.Ino, 0, 512)
	if fs.BadRanges() != 1 {
		t.Fatal("clone shares the bad-range list")
	}
}

// nameOps are the ops that create a name, each on an fs holding the
// durable files a and b: an O_CREAT open of new name n, a mkdir, a rename
// of a onto b, a rename of a to new name c. ok checks that a successful op
// made its change.
var nameOps = []struct {
	name string
	op   func(fs *FS) Errno
	ok   func(fs *FS) bool
}{
	{"create", func(fs *FS) Errno { _, e := fs.Open(fs.Root(), "n", create); return e },
		func(fs *FS) bool { _, e := fs.Lookup(fs.Root(), "n"); return e == OK }},
	{"mkdir", func(fs *FS) Errno { return fs.Mkdir(fs.Root(), "m") },
		func(fs *FS) bool { _, e := fs.Lookup(fs.Root(), "m"); return e == OK }},
	{"rename over", func(fs *FS) Errno { return fs.Rename(fs.Root(), "a", fs.Root(), "b") },
		func(fs *FS) bool { _, e := fs.Lookup(fs.Root(), "a"); return e == ENOENT && fs.Dump()["b"] == "A" }},
	{"rename new", func(fs *FS) Errno { return fs.Rename(fs.Root(), "a", fs.Root(), "c") },
		func(fs *FS) bool { _, e := fs.Lookup(fs.Root(), "a"); return e == ENOENT && fs.Dump()["c"] == "A" }},
}

// nameOpRule is the D10 rule per profile, in nameOps order: true = the op
// takes ENOSPC on a full disk. ext4 created an empty file and renamed on a
// full disk, XFS renamed; both failed mkdir (grounding D10 name-op cells);
// posix fails all three, stricter than Linux.
var nameOpRule = map[FSProfile][]bool{
	FSPosix: {true, true, true, true},
	FSExt4:  {false, true, false, false},
	FSXFS:   {true, true, false, false},
}

// D10, name ops: under disk-full a create, mkdir and rename fail with
// ENOSPC exactly where the -fs profile's measured rule says; a failing one
// draws nothing and changes nothing, a passing one does its work, and
// Stats.StateErrs counts only the failing ones.
func TestDiskFullNameOps(t *testing.T) {
	for _, p := range []FSProfile{FSPosix, FSExt4, FSXFS} {
		for i, c := range nameOps {
			t.Run(p.String()+"/"+c.name, func(t *testing.T) {
				fs, draws, hooks := stateFS(Mode{FS: p})
				durable(t, fs, "a", "A")
				durable(t, fs, "b", "B")
				fs.SetFull(true)
				before := fs.Dump()
				if nameOpRule[p][i] {
					noDraw(t, c.name, draws, hooks, ENOSPC, func() Errno { return c.op(fs) })
					if got := fs.Dump(); !maps.Equal(got, before) {
						t.Fatalf("a failed %s changed the tree: %v, was %v", c.name, got, before)
					}
					if fs.Stats.StateErrs != 1 {
						t.Fatalf("stats: %+v", fs.Stats)
					}
					return
				}
				if e := c.op(fs); e != OK {
					t.Fatalf("-fs %v full: %s = %v, want ok (D10)", p, c.name, e)
				}
				if !c.ok(fs) {
					t.Fatalf("-fs %v full: %s returned ok but did nothing: %v", p, c.name, fs.Dump())
				}
				if fs.Stats.StateErrs != 0 || fs.Stats.ENOSPCs != 0 {
					t.Fatalf("stats: %+v", fs.Stats)
				}
			})
		}
	}
}

// spaceErr checks read-only before ENOSPC: on a disk that is both full and
// read-only every op that could take ENOSPC returns EROFS, with no draw.
func TestSpaceErrReadonlyWins(t *testing.T) {
	fs, draws, hooks := stateFS(Mode{})
	f := durable(t, fs, "a", "A")
	fs.SetFull(true)
	fs.SetReadonly(true)
	noDraw(t, "allocating write", draws, hooks, EROFS, func() Errno { _, e := fs.WriteAt(f, []byte("x"), 8192); return e })
	noDraw(t, "create", draws, hooks, EROFS, func() Errno { _, e := fs.Open(fs.Root(), "n", create); return e })
	noDraw(t, "mkdir", draws, hooks, EROFS, func() Errno { return fs.Mkdir(fs.Root(), "m") })
	noDraw(t, "rename", draws, hooks, EROFS, func() Errno { return fs.Rename(fs.Root(), "a", fs.Root(), "c") })
}
