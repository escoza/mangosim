package disk

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"go.escoza.com/mangosim/probes/linux"
	"go.escoza.com/mangosim/probes/linux/probe"
)

// dirName is the i'th name of length n in a test directory: unique, like
// the D10 probe's longName (a 4-digit prefix padded with x).
func dirName(i, n int) string {
	s := []byte(strings.Repeat("x", n))
	copy(s, fmt.Sprintf("%04d", i))
	return string(s[:n])
}

// fillDir creates names from..to-1 of n bytes in directory d of fs (made if
// absent), each expected to succeed.
func fillDir(t *testing.T, fs *FS, d string, from, to, n int) {
	t.Helper()
	if _, e := fs.Lookup(fs.Root(), d); e == ENOENT {
		if e := fs.Mkdir(fs.Root(), d); e != OK {
			t.Fatal(e)
		}
	}
	for i := from; i < to; i++ {
		if _, e := fs.Open(fs.Root(), d+"/"+dirName(i, n), create); e != OK {
			t.Fatalf("%s: name %d of %d bytes: %v", d, i+1, n, e)
		}
	}
}

func lookupDir(t *testing.T, fs *FS, d string) *Inode {
	t.Helper()
	in, e := fs.Lookup(fs.Root(), d)
	if e != OK || !in.Dir {
		t.Fatalf("%s: %v", d, e)
	}
	return in
}

// D10 spc_rename_full, the ext4 dir-block rule (the
// plan document, code step 8): under disk-full an ext4
// create or new-name rename fails only when its entry does not fit the
// directory's first block (dirBudget 4060, recLen 8 + roundup4(len)); once
// the directory has grown past it the rule is off for good. Each case
// starts from a fresh fs.
func TestDirBlockRule(t *testing.T) {
	// k names of n bytes fit, the k+1'th fails: 255 (the measured cell:
	// dirfill n=15, then ENOSPC), 101 (pins the round-up: recLen 112, 36
	// fit; 8+101 would fit 37), 8 (pins the 4060 budget: 253 fit; 4072
	// would fit 254) and 12 (recLen 20: 203 names sum to exactly 4060, so
	// it pins > rather than >=).
	for _, c := range []struct{ n, k int }{{255, 15}, {101, 36}, {8, 253}, {12, 203}} {
		t.Run(fmt.Sprintf("create/%d", c.n), func(t *testing.T) {
			fs, draws, hooks := stateFS(Mode{FS: FSExt4})
			fillDir(t, fs, "d", 0, c.k, c.n)
			fs.SetFull(true)
			noDraw(t, "create past the block", draws, hooks, ENOSPC, func() Errno {
				_, e := fs.Open(fs.Root(), "d/"+dirName(c.k, c.n), create)
				return e
			})
			if fs.Stats.StateErrs != 1 {
				t.Fatalf("stats %+v", fs.Stats)
			}
			if lookupDir(t, fs, "d").dirGrown {
				t.Fatal("a failed create marked the directory grown")
			}
		})
	}
	t.Run("rename/255", func(t *testing.T) {
		fs, draws, hooks := stateFS(Mode{FS: FSExt4})
		fillDir(t, fs, "d", 0, 15, 255)
		durable(t, fs, "src", "S")
		durable(t, fs, "src2", "T")
		fs.SetFull(true)
		noDraw(t, "rename to a 16th name", draws, hooks, ENOSPC, func() Errno {
			return fs.Rename(fs.Root(), "src", fs.Root(), "d/"+dirName(15, 255))
		})
		if e := fs.Rename(fs.Root(), "src2", fs.Root(), "d/"+dirName(3, 255)); e != OK {
			t.Fatalf("rename over one of the 15 names: %v, want ok (no new entry)", e)
		}
		if fs.Stats.StateErrs != 1 {
			t.Fatalf("stats %+v", fs.Stats)
		}
		// A rename that adds the 16th name with room grows the directory:
		// from then on a create under full is ok.
		fs.SetFull(false)
		if e := fs.Rename(fs.Root(), "src", fs.Root(), "d/"+dirName(15, 255)); e != OK {
			t.Fatal(e)
		}
		fs.SetFull(true)
		if _, e := fs.Open(fs.Root(), "d/"+dirName(16, 255), create); e != OK || !lookupDir(t, fs, "d").dirGrown {
			t.Fatalf("a create after a rename grew the dir: %v, want ok", e)
		}
	})
	// A mkdir adds its dirent as a create does (#894 r1 item 1): under
	// full it fails whatever the directory (a new inode and block); with
	// room, as the 16th 255-byte name, it grows the parent, so a later
	// create under full is ok (real ext4: an htree leaf with room).
	t.Run("mkdir/255", func(t *testing.T) {
		fs, draws, hooks := stateFS(Mode{FS: FSExt4})
		fillDir(t, fs, "d", 0, 15, 255) // its mkdir of d adds a short name to the root: no growth
		if fs.Root().dirGrown || lookupDir(t, fs, "d").dirGrown {
			t.Fatal("a mkdir with room in its parent's first block marked a directory grown")
		}
		fs.SetFull(true)
		// The name that would grow d (the 16th 255-byte one), so a mkdir that
		// marked before its gates fails here (#894 r2 item 1).
		noDraw(t, "mkdir under full", draws, hooks, ENOSPC, func() Errno { return fs.Mkdir(fs.Root(), "d/"+dirName(15, 255)) })
		if lookupDir(t, fs, "d").dirGrown {
			t.Fatal("a failed mkdir marked the directory grown")
		}
		fs.SetFull(false)
		if e := fs.Mkdir(fs.Root(), "d/"+dirName(15, 255)); e != OK {
			t.Fatal(e)
		}
		if !lookupDir(t, fs, "d").dirGrown {
			t.Fatal("a mkdir that added the 16th name did not mark the directory grown")
		}
		fs.SetFull(true)
		if _, e := fs.Open(fs.Root(), "d/a", create); e != OK {
			t.Fatalf("create in a dir a mkdir grew past its first block: %v, want ok (real ext4: htree leaf with room)", e)
		}
	})
	// Rename over a name that is live but not yet durable (#894 r1 item
	// 3): no new entry, so ok under full, whatever durEnts says.
	t.Run("rename over unsynced", func(t *testing.T) {
		fs, _, _ := stateFS(Mode{FS: FSExt4})
		durable(t, fs, "src", "S")
		fillDir(t, fs, "d", 0, 15, 255)
		tgt := dirName(3, 255)
		d := lookupDir(t, fs, "d")
		if _, ok := d.durEnts[tgt]; ok {
			t.Fatal("precondition: the target name is already durable")
		}
		fs.SetFull(true)
		if e := fs.Rename(fs.Root(), "src", fs.Root(), "d/"+tgt); e != OK {
			t.Fatalf("rename over a live, unsynced name of a 15-name dir under full: %v, want ok (no new entry)", e)
		}
		if d.dirGrown {
			t.Fatal("a replacing rename marked the directory grown")
		}
	})
	t.Run("same-dir rename", func(t *testing.T) {
		fs, draws, hooks := stateFS(Mode{FS: FSExt4})
		fillDir(t, fs, "d", 0, 15, 255)
		fs.SetFull(true)
		noDraw(t, "same-dir rename to a new name", draws, hooks, ENOSPC, func() Errno {
			return fs.Rename(fs.Root(), "d/"+dirName(0, 255), fs.Root(), "d/"+dirName(15, 255))
		})
	})
	t.Run("unlink", func(t *testing.T) {
		fs, _, _ := stateFS(Mode{FS: FSExt4})
		fillDir(t, fs, "d", 0, 15, 255)
		fs.SetFull(true)
		if e := fs.Unlink(fs.Root(), "d/"+dirName(4, 255)); e != OK {
			t.Fatal(e)
		}
		if _, e := fs.Open(fs.Root(), "d/"+dirName(15, 255), create); e != OK {
			t.Fatalf("after an unlink, the 15th live name: %v, want ok", e)
		}
		if _, e := fs.Open(fs.Root(), "d/"+dirName(16, 255), create); e != ENOSPC {
			t.Fatalf("the 16th live name: %v, want ENOSPC", e)
		}
	})
	t.Run("grown", func(t *testing.T) {
		fs, _, _ := stateFS(Mode{FS: FSExt4})
		fillDir(t, fs, "d", 0, 15, 255)
		if lookupDir(t, fs, "d").dirGrown {
			t.Fatal("15 names marked the directory grown")
		}
		fillDir(t, fs, "d", 15, 16, 255) // the 16th grows it (disk not full)
		if !lookupDir(t, fs, "d").dirGrown {
			t.Fatal("the 16th name did not mark the directory grown")
		}
		for _, in := range []*Inode{lookupDir(t, fs, "d"), fs.Root()} {
			if _, e := fs.Sync(in); e != OK {
				t.Fatal(e)
			}
		}
		fs.SetFull(true)
		for i := range 10 {
			if e := fs.Unlink(fs.Root(), "d/"+dirName(i, 255)); e != OK {
				t.Fatal(e)
			}
		}
		fs.Crash()
		fs.SetFull(true)
		if !lookupDir(t, fs, "d").dirGrown {
			t.Fatal("an unlink or a crash cleared dirGrown")
		}
		for i := 100; i < 120; i++ {
			if _, e := fs.Open(fs.Root(), "d/"+dirName(i, 255), create); e != OK {
				t.Fatalf("create %d in a grown dir: %v, want ok (the rule is off for an htree dir)", i, e)
			}
		}
		c, _ := fs.Clone(rand.New(rand.NewPCG(1, 2)))
		if !lookupDir(t, c, "d").dirGrown {
			t.Fatal("Clone dropped dirGrown")
		}
	})
	t.Run("preload", func(t *testing.T) {
		fs, _, _ := stateFS(Mode{FS: FSExt4})
		for i := range 20 {
			fs.Preload("d/"+dirName(i, 255), nil, false)
		}
		fs.SetFull(true)
		if _, e := fs.Open(fs.Root(), "d/"+dirName(30, 255), create); e != OK {
			t.Fatalf("a preloaded 20-name dir is grown: %v, want ok", e)
		}
	})
	t.Run("posix and xfs", func(t *testing.T) {
		fs, _, _ := stateFS(Mode{FS: FSPosix})
		fs.SetFull(true)
		if _, e := fs.Open(fs.Root(), "n", create); e != ENOSPC {
			t.Fatalf("posix: the first create on a full disk: %v, want ENOSPC (createSpace)", e)
		}
		fs, _, _ = stateFS(Mode{FS: FSXFS})
		fillDir(t, fs, "d", 0, 15, 255)
		durable(t, fs, "src", "S")
		fs.SetFull(true)
		if e := fs.Rename(fs.Root(), "src", fs.Root(), "d/"+dirName(15, 255)); e != OK {
			t.Fatalf("xfs: a 16th 255-byte name renamed in: %v, want ok (no dirBlock, the XFS gap)", e)
		}
	})
	// -enospc 1: the 16th create takes the drawn ENOSPC on ext4, a create
	// with room does not; posix takes both. Both draw the same count.
	t.Run("memoryless", func(t *testing.T) {
		var draws [2]int
		for i, p := range []FSProfile{FSExt4, FSPosix} {
			src := &countSrc{src: rand.NewPCG(3, 9)}
			fs := New(Mode{FS: p}, rand.New(src))
			fillDir(t, fs, "d", 0, 15, 255)
			fs.SetMode(Mode{FS: p, ENOSPCProb: 1})
			_, e := fs.Open(fs.Root(), "d/"+dirName(15, 255), create)
			_, e2 := fs.Open(fs.Root(), "e", create)
			want2 := map[FSProfile]Errno{FSExt4: OK, FSPosix: ENOSPC}[p]
			if e != ENOSPC || e2 != want2 {
				t.Fatalf("-fs %v -enospc 1: the 16th create %v (want ENOSPC), a create with room %v (want %v)", p, e, e2, want2)
			}
			draws[i] = src.n
		}
		if draws[0] != draws[1] {
			t.Fatalf("draws: ext4 %d, posix %d", draws[0], draws[1])
		}
	})
}

// TestDirGrownOps pins Inode.dirGrown after every op that adds or
// replaces a name, against a parent that is one block with 15 names of
// 255 bytes (the op's entry is the 16th) and one already grown (#894 r1
// item 2): an op that adds the 16th entry sets it, a replacing rename
// leaves it as it was, and no op clears it once set.
func TestDirGrownOps(t *testing.T) {
	ops := []struct {
		name string
		adds bool // the op adds an entry (a rename over one does not)
		do   func(fs *FS, n string) Errno
	}{
		{"create", true, func(fs *FS, n string) Errno { _, e := fs.Open(fs.Root(), "d/"+n, create); return e }},
		{"mkdir", true, func(fs *FS, n string) Errno { return fs.Mkdir(fs.Root(), "d/"+n) }},
		{"rename new name", true, func(fs *FS, n string) Errno { return fs.Rename(fs.Root(), "src", fs.Root(), "d/"+n) }},
		{"rename over", false, func(fs *FS, _ string) Errno {
			return fs.Rename(fs.Root(), "src", fs.Root(), "d/"+dirName(3, 255))
		}},
		{"preload", true, func(fs *FS, n string) Errno { return fs.Preload("d/"+n, nil, false) }},
		{"preload path", true, func(fs *FS, n string) Errno { return fs.Preload("d/"+n+"/f", []byte("x"), false) }},
	}
	for _, op := range ops {
		for _, grown := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/grown=%v", op.name, grown), func(t *testing.T) {
				fs, _, _ := stateFS(Mode{FS: FSExt4})
				durable(t, fs, "src", "S")
				n := 15
				if grown {
					n = 16 // the 16th create grows it
				}
				fillDir(t, fs, "d", 0, n, 255)
				d := lookupDir(t, fs, "d")
				if d.dirGrown != grown {
					t.Fatalf("precondition: dirGrown %v", d.dirGrown)
				}
				if e := op.do(fs, dirName(20, 255)); e != OK {
					t.Fatal(e)
				}
				if want := grown || op.adds; d.dirGrown != want {
					t.Fatalf("dirGrown after %s: %v, want %v", op.name, d.dirGrown, want)
				}
			})
		}
	}
	// The failing-op column (#894 r3 item 1): a create, mkdir or new-name
	// rename of the name that would grow d fails under full and on a drawn
	// fault, and leaves d one block; a mark placed before either gate fails
	// here (Rename sets np.dirGrown only after its space and fault gates,
	// disk.go Rename). The same op with room then grows d, so the name is
	// the growing one.
	for _, op := range ops {
		if op.name != "create" && op.name != "mkdir" && op.name != "rename new name" {
			continue
		}
		for _, cause := range []string{"full", "drawn EIO"} {
			t.Run(fmt.Sprintf("%s/fails %s", op.name, cause), func(t *testing.T) {
				fs, _, _ := stateFS(Mode{FS: FSExt4})
				if op.name == "rename new name" {
					durable(t, fs, "src", "S") // the source must exist, as the success column makes it
				}
				fillDir(t, fs, "d", 0, 15, 255)
				d := lookupDir(t, fs, "d")
				want := ENOSPC
				if cause == "full" {
					fs.SetFull(true)
				} else {
					want = EIO
					fs.Hook = func(Errno, bool, bool) Errno { return EIO }
				}
				if e := op.do(fs, dirName(15, 255)); e != want {
					t.Fatalf("%s %s: %v, want %v", op.name, cause, e, want)
				}
				if op.name == "rename new name" {
					if _, e := fs.Lookup(fs.Root(), "src"); e != OK {
						t.Fatalf("%s %s: the failed rename moved or dropped src: %v", op.name, cause, e)
					}
				}
				if d.dirGrown {
					t.Fatalf("a %s that failed (%s) marked the directory grown", op.name, cause)
				}
				fs.SetFull(false)
				fs.Hook = nil
				if e := op.do(fs, dirName(15, 255)); e != OK {
					t.Fatal(e)
				}
				if !d.dirGrown {
					t.Fatalf("a %s of the 16th 255-byte name with room did not mark the directory grown", op.name)
				}
			})
		}
	}
	// Preload walks one name at a time: with an odd count the last name
	// lands in a dir an earlier name grew (19 names: the 16th grows it,
	// the 17th-19th must keep it).
	t.Run("preload/19", func(t *testing.T) {
		fs, _, _ := stateFS(Mode{FS: FSExt4})
		for i := range 19 {
			if e := fs.Preload("d/"+dirName(i, 255), nil, false); e != OK {
				t.Fatal(e)
			}
		}
		if !lookupDir(t, fs, "d").dirGrown {
			t.Fatal("a 19-name preload left the directory one block")
		}
		fs.SetFull(true)
		if _, e := fs.Open(fs.Root(), "d/"+dirName(30, 255), create); e != OK {
			t.Fatalf("a preloaded 19-name dir is grown: %v, want ok", e)
		}
	})
}

// D10 spc_rename_full ties the dir-block rule to the fixture: ext4 has
// dirBlock and the number of 255-byte names its first block holds is the
// fixture's dirfill n, whose next rename failed at zero; xfs has no
// dirBlock (its rename_full ENOSPC is the recorded gap).
func TestD10DirBlockFixture(t *testing.T) {
	for fs, p := range groundProfiles {
		var n int
		fill := d10Line(t, fs, "spc_rename_full", "dirfill")
		if _, err := fmt.Sscan(fill["n"], &n); err != nil || fill["size"] != "4096" {
			t.Fatalf("%s dirfill %v", fs, fill)
		}
		zero := d10Cell(t, fs, "spc_rename_full", "rename", "zero")["err"]
		if zero != "ENOSPC" {
			t.Fatalf("%s spc_rename_full at zero: %s", fs, zero)
		}
		if got := fsProfiles[p].dirBlock; got != (fs == "ext4") {
			t.Errorf("-fs %v: dirBlock %v", p, got)
		}
		if fs == "ext4" {
			if k := dirBudget / recLen(dirName(0, 255)); k != n {
				t.Errorf("ext4: the first block holds %d names of 255 bytes, the fixture %d", k, n)
			}
		}
	}
}

// d10Line is the kv of the first d2 line of variant with op in the D10
// fixture of fs (dirfill lines carry no phase).
func d10Line(t *testing.T, fs, variant, op string) map[string]string {
	t.Helper()
	b, err := linux.Fixtures.ReadFile("testdata/d10-" + fs + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var fx probe.Fixture
	if err := json.Unmarshal(b, &fx); err != nil {
		t.Fatal(err)
	}
	for _, o := range fx.Obs {
		if o.ID == "d2" && o.KV["variant"] == variant && o.KV["op"] == op {
			return o.KV
		}
	}
	t.Fatalf("d10-%s.json: no %s %s line", fs, variant, op)
	return nil
}
