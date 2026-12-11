package disk

import (
	"math/rand/v2"
	"testing"
)

func TestFSPathMatrix(t *testing.T) {
	fs := New(Mode{}, rand.New(rand.NewPCG(1, 2)))
	root := fs.Root()

	// nil inode and root.
	if got := fs.Path(nil); got != "" {
		t.Fatalf("Path(nil) = %q, want \"\"", got)
	}
	if got := fs.Path(root); got != "/" {
		t.Fatalf("Path(root) = %q, want \"/\"", got)
	}

	// Preloaded file.
	fs.Preload("pre/loaded.dat", []byte("hi"), false)
	pre, e := fs.Lookup(root, "pre/loaded.dat")
	if e != OK {
		t.Fatalf("Lookup preloaded: %v", e)
	}
	if got := fs.Path(pre); got != "pre/loaded.dat" {
		t.Fatalf("Path(preloaded) = %q, want \"pre/loaded.dat\"", got)
	}

	// Created file and mkdir dir.
	if e := fs.Mkdir(root, "dir1"); e != OK {
		t.Fatalf("Mkdir dir1: %v", e)
	}
	dir1, e := fs.Lookup(root, "dir1")
	if e != OK {
		t.Fatalf("Lookup dir1: %v", e)
	}
	if got := fs.Path(dir1); got != "dir1" {
		t.Fatalf("Path(dir1) = %q, want \"dir1\"", got)
	}
	f, e := fs.Open(dir1, "a.txt", OpenFlags{Create: true, Write: true})
	if e != OK {
		t.Fatalf("Open a.txt: %v", e)
	}
	if got := fs.Path(f); got != "dir1/a.txt" {
		t.Fatalf("Path(created) = %q, want \"dir1/a.txt\"", got)
	}

	// In-dir rename.
	if e := fs.Rename(dir1, "a.txt", dir1, "b.txt"); e != OK {
		t.Fatalf("in-dir Rename: %v", e)
	}
	if got := fs.Path(f); got != "dir1/b.txt" {
		t.Fatalf("Path(in-dir rename) = %q, want \"dir1/b.txt\"", got)
	}

	// Cross-dir rename.
	if e := fs.Mkdir(root, "dir2"); e != OK {
		t.Fatalf("Mkdir dir2: %v", e)
	}
	dir2, _ := fs.Lookup(root, "dir2")
	if e := fs.Rename(dir1, "b.txt", dir2, "c.txt"); e != OK {
		t.Fatalf("cross-dir Rename: %v", e)
	}
	if got := fs.Path(f); got != "dir2/c.txt" {
		t.Fatalf("Path(cross-dir rename) = %q, want \"dir2/c.txt\"", got)
	}

	// Parent-dir rename.
	if e := fs.Rename(root, "dir2", root, "dir3"); e != OK {
		t.Fatalf("parent-dir Rename: %v", e)
	}
	if got := fs.Path(f); got != "dir3/c.txt" {
		t.Fatalf("Path(parent-dir rename) = %q, want \"dir3/c.txt\"", got)
	}

	// Unlinked-while-open file retains last live path.
	unlinked, e := fs.Open(root, "tmp.log", OpenFlags{Create: true, Write: true})
	if e != OK {
		t.Fatalf("Open tmp.log: %v", e)
	}
	if e := fs.Unlink(root, "tmp.log"); e != OK {
		t.Fatalf("Unlink tmp.log: %v", e)
	}
	if got := fs.Path(unlinked); got != "tmp.log" {
		t.Fatalf("Path(unlinked-while-open) = %q, want \"tmp.log\"", got)
	}

	// Rename-overwritten victim while open retains overwritten path.
	victim, e := fs.Open(dir2, "victim.dat", OpenFlags{Create: true, Write: true})
	if e != OK {
		t.Fatalf("Open victim.dat: %v", e)
	}
	repl, e := fs.Open(dir2, "repl.dat", OpenFlags{Create: true, Write: true})
	if e != OK {
		t.Fatalf("Open repl.dat: %v", e)
	}
	if e := fs.Rename(dir2, "repl.dat", dir2, "victim.dat"); e != OK {
		t.Fatalf("Rename overwrite: %v", e)
	}
	if got := fs.Path(victim); got != "dir3/victim.dat" {
		t.Fatalf("Path(rename-overwritten victim) = %q, want \"dir3/victim.dat\"", got)
	}
	if got := fs.Path(repl); got != "dir3/victim.dat" {
		t.Fatalf("Path(rename replacement) = %q, want \"dir3/victim.dat\"", got)
	}

	// Live path takes precedence over stale unlinkedPath (order check).
	repl.unlinkedPath = "stale/path"
	if got := fs.Path(repl); got != "dir3/victim.dat" {
		t.Fatalf("Path(live with stale unlinkedPath) = %q, want \"dir3/victim.dat\"", got)
	}
	repl.unlinkedPath = ""

	// Faulted unlink does not set unlinkedPath.
	fs.Hook = func(Errno, bool, bool) Errno { return EIO }
	if e := fs.Unlink(dir2, "victim.dat"); e != EIO {
		t.Fatalf("faulted Unlink = %v, want EIO", e)
	}
	fs.Hook = nil
	if repl.unlinkedPath != "" {
		t.Fatalf("faulted Unlink left unlinkedPath = %q, want \"\"", repl.unlinkedPath)
	}

	// Unlinked empty dir retains path before Crash, cleared on Crash.
	if e := fs.Mkdir(root, "empty"); e != OK {
		t.Fatalf("Mkdir empty: %v", e)
	}
	emptyDir, _ := fs.Lookup(root, "empty")
	if e := fs.Rmdir(root, "empty"); e != OK {
		t.Fatalf("Rmdir empty: %v", e)
	}
	if got := fs.Path(emptyDir); got != "empty" {
		t.Fatalf("Path(unlinked dir) = %q, want \"empty\"", got)
	}

	// Cloned FS preserves both live and unlinkedPath.
	clone, cp := fs.Clone(rand.New(rand.NewPCG(3, 4)))
	if got := clone.Path(cp(f)); got != "dir3/c.txt" {
		t.Fatalf("clone.Path(live) = %q, want \"dir3/c.txt\"", got)
	}
	if got := clone.Path(cp(unlinked)); got != "tmp.log" {
		t.Fatalf("clone.Path(unlinked) = %q, want \"tmp.log\"", got)
	}
	if got := clone.Path(cp(victim)); got != "dir3/victim.dat" {
		t.Fatalf("clone.Path(victim) = %q, want \"dir3/victim.dat\"", got)
	}

	// Durable survivor and rolled-back unsynced rename across Crash.
	fs.Fsync(root)
	fs.Fsync(dir2)
	if e := fs.Rename(dir2, "c.txt", dir2, "unsynced.txt"); e != OK {
		t.Fatalf("unsynced Rename: %v", e)
	}
	if got := fs.Path(f); got != "dir3/unsynced.txt" {
		t.Fatalf("Path(before crash) = %q, want \"dir3/unsynced.txt\"", got)
	}
	fs.Crash()
	if got := fs.Path(pre); got != "pre/loaded.dat" {
		t.Fatalf("Path(post-Crash durable survivor) = %q, want \"pre/loaded.dat\"", got)
	}
	if got := fs.Path(f); got != "dir3/c.txt" {
		t.Fatalf("Path(post-Crash rolled-back rename) = %q, want \"dir3/c.txt\"", got)
	}
	if got := fs.Path(unlinked); got != "" {
		t.Fatalf("Path(post-Crash unlinked file) = %q, want \"\"", got)
	}
	if got := fs.Path(emptyDir); got != "" {
		t.Fatalf("Path(post-Crash unlinked dir) = %q, want \"\"", got)
	}
}
