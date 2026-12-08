package disk

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"testing"
	"time"
)

// TestCloneThenCrash: the host's crash scope (host/crashscope.go) crashes a
// CrashImage taken at time T in the live disk's place, later. For a table
// of dirty states on a clocked, torn ext4 disk, CrashImage at T, the live
// clock moved on, then Crash with stream S, leaves the same tree, the same
// report and the same stream position as a Crash of the original at T
// given S. The "pulled" row is the case a clock-less image gets wrong: f's
// writeback was issued at 5 s and lapsed by 100 s, so a crash at 100 s
// does not tear it, while one judged at t=0 does.
func TestCloneThenCrash(t *testing.T) {
	sec := func(s int64) int64 { return s * int64(time.Second) }
	write := func(t *testing.T, fs *FS, p, data string, sync bool) {
		in := mustOpen(t, fs, p, OpenFlags{Create: true, Write: true})
		if _, e := fs.WriteAt(in, []byte(data), 0); e != OK {
			t.Fatalf("write %s: %v", p, e)
		}
		if sync {
			if _, e := fs.Sync(in); e != OK {
				t.Fatalf("sync %s: %v", p, e)
			}
		}
	}
	type state struct {
		name  string
		build func(t *testing.T, fs *FS, now *int64) // leaves *now at the crash time
	}
	states := []state{
		{"clean", func(t *testing.T, fs *FS, now *int64) {
			*now = sec(1)
			write(t, fs, "a", "aaaa", true)
			*now = sec(2)
		}},
		{"unsynced create and write", func(t *testing.T, fs *FS, now *int64) {
			*now = sec(1)
			write(t, fs, "b", strings.Repeat("b", 9000), false)
		}},
		{"pulled", func(t *testing.T, fs *FS, now *int64) {
			*now = sec(5)
			write(t, fs, "f", strings.Repeat("f", 9000), false)
			write(t, fs, "g", "gggg", true)
			*now = sec(100)
		}},
		{"in flight", func(t *testing.T, fs *FS, now *int64) {
			*now = sec(1)
			write(t, fs, "h", strings.Repeat("h", 9000), true)
			*now = sec(99)
			write(t, fs, "h", strings.Repeat("H", 5000), false)
			*now = sec(99) + int64(time.Millisecond)
		}},
		{"journal", func(t *testing.T, fs *FS, now *int64) {
			*now = sec(3)
			for _, d := range []string{"d", "d/e", "d/e/f"} {
				if e := fs.Mkdir(fs.Root(), d); e != OK {
					t.Fatal(e)
				}
			}
			write(t, fs, "d/x", "xxxx", false)
			if e := fs.Rename(fs.Root(), "d/x", fs.Root(), "d/e/y"); e != OK {
				t.Fatal(e)
			}
		}},
	}
	mode := Mode{FS: FSExt4, Torn: true}
	build := func(t *testing.T, st state) (*FS, *int64) {
		var now int64
		fs := newFS(mode, 1)
		fs.Clock = func() int64 { return now }
		st.build(t, fs, &now)
		return fs, &now
	}
	tree := func(fs *FS) string {
		var b strings.Builder
		_ = fs.Walk(func(p []string, dir bool, data []byte) error {
			fmt.Fprintf(&b, "%s %v %q\n", strings.Join(p, "/"), dir, data)
			return nil
		})
		return b.String()
	}
	for _, st := range states {
		for s := uint64(1); s <= 40; s++ {
			orig, at := build(t, st)
			live, liveNow := build(t, st)
			img, _ := live.CrashImage(rand.New(rand.NewPCG(s, 7)), *liveNow)
			*liveNow += sec(500) // the live disk runs on; the image's clock stays at T
			orig.rng = rand.New(rand.NewPCG(s, 7))
			_ = at
			ro, ri := orig.Crash(), img.Crash()
			if ro.String() != ri.String() {
				t.Fatalf("%s, S=%d: report %q, the image's %q", st.name, s, ro, ri)
			}
			if a, b := tree(orig), tree(img); a != b {
				t.Fatalf("%s, S=%d: tree\n%s\nthe image's\n%s", st.name, s, a, b)
			}
			if a, b := orig.rng.Uint64(), img.rng.Uint64(); a != b {
				t.Fatalf("%s, S=%d: the stream's next draw %x, the image's %x (a different number of draws)", st.name, s, a, b)
			}
		}
	}
}

// TestCrashImageDropsPick: a pending cross-file pick stays the original's:
// the image's Crash applies none, the original's still has it.
func TestCrashImageDropsPick(t *testing.T) {
	fs := newFS(Mode{Torn: true}, 1)
	for _, p := range []string{"a", "b"} {
		in := mustOpen(t, fs, p, OpenFlags{Create: true, Write: true})
		if _, e := fs.WriteAt(in, []byte("data"), 0); e != OK {
			t.Fatal(e)
		}
	}
	fs.SetCrashPick("a", "b")
	img, _ := fs.CrashImage(rand.New(rand.NewPCG(1, 2)), 0)
	if r := img.Crash(); r.CrossFile != "" {
		t.Errorf("the image's crash spent the pick: %q", r.CrossFile)
	}
	if r := fs.Crash(); r.CrossFile == "" {
		t.Error("the original lost its pick")
	}
}

// TestCrashImageInodeMap: CrashImage's second result maps an inode of the
// original to the image's copy, so a Poke through it changes the image's
// page cache and dirty sectors and leaves the original's as they were.
func TestCrashImageInodeMap(t *testing.T) {
	fs := newFS(Mode{Torn: true}, 1)
	in := mustOpen(t, fs, "f", OpenFlags{Create: true, Write: true})
	if _, e := fs.WriteAt(in, make([]byte, 1024), 0); e != OK {
		t.Fatal(e)
	}
	if _, e := fs.Sync(in); e != OK {
		t.Fatal(e)
	}
	img, cp := fs.CrashImage(rand.New(rand.NewPCG(1, 2)), 0)
	ii := cp(in)
	if ii == in || ii.Ino != in.Ino {
		t.Fatalf("cp(in) = %p ino %d, want the image's copy of ino %d", ii, ii.Ino, in.Ino)
	}
	img.Poke(ii, []byte("x"), 600)
	if fs.Peek(in)[600] != 0 || len(in.dirty) != 0 {
		t.Errorf("the original changed: byte %q, %d dirty sectors", fs.Peek(in)[600], len(in.dirty))
	}
	if img.Peek(ii)[600] != 'x' || len(ii.dirty) != 1 {
		t.Errorf("the image: byte %q, %d dirty sectors, want x and 1", img.Peek(ii)[600], len(ii.dirty))
	}
}

// TestCrashImageTearsUntornDisk: on an untorn posix disk (Mode{}, whose
// crash keeps no unsynced byte) the image CrashImage takes tears. T is
// synced with 512 bytes, then three sectors (a, b, c) are appended and C is
// written, unsynced. Over 64 streams: some image keeps an appended sector
// and some loses one (one draw keeps a prefix of the three and T's size
// ends at it: TornOrdered, Mode.imageTornProfile, since the live disk has
// no torn rule of its own); some image keeps C's name and some loses it;
// the report names the image's profile, ordered. fs itself is not torn:
// its own crash is the plain one, which keeps nothing. A read-only or a
// shut-down image is a plain crash that draws nothing.
func TestCrashImageTearsUntornDisk(t *testing.T) {
	build := func(t *testing.T) *FS {
		fs := newFS(Mode{}, 1)
		in := mustOpen(t, fs, "T", OpenFlags{Create: true, Write: true})
		if _, e := fs.WriteAt(in, []byte(strings.Repeat("t", 512)), 0); e != OK {
			t.Fatal(e)
		}
		if _, e := fs.Sync(in); e != OK {
			t.Fatal(e)
		}
		if _, e := fs.Sync(fs.Root()); e != OK {
			t.Fatal(e)
		}
		return fs
	}
	tail := func(t *testing.T, fs *FS) { // three sectors appended to T, and C written: none of it synced
		in := mustOpen(t, fs, "T", OpenFlags{Write: true})
		if _, e := fs.WriteAt(in, []byte(strings.Repeat("a", 512)+strings.Repeat("b", 512)+strings.Repeat("c", 512)), 512); e != OK {
			t.Fatal(e)
		}
		c := mustOpen(t, fs, "C", OpenFlags{Create: true, Write: true})
		if _, e := fs.WriteAt(c, []byte("cccc"), 0); e != OK {
			t.Fatal(e)
		}
	}
	// after is the image's tree after its crash: T's length, how many of
	// its three appended sectors are in place below it (each its own
	// letter), and C's bytes (nil = no file).
	after := func(fs *FS) (tLen, kept int, c []byte) {
		_ = fs.Walk(func(p []string, dir bool, data []byte) error {
			switch strings.Join(p, "/") {
			case "T":
				tLen = len(data)
				for i, ch := range []byte("abc") {
					if tLen >= 512*(i+2) && bytes.Equal(data[512*(i+1):512*(i+2)], bytes.Repeat([]byte{ch}, 512)) {
						kept++
					}
				}
			case "C":
				c = data
			}
			return nil
		})
		return tLen, kept, c
	}
	keptSec, lostSec, keptName, lostName := 0, 0, 0, 0
	for s := uint64(1); s <= 64; s++ {
		fs := build(t)
		tail(t, fs)
		img, _ := fs.CrashImage(rand.New(rand.NewPCG(s, 7)), 0)
		rep := img.Crash()
		if rep.Profile != TornOrdered.String() || !strings.HasSuffix(rep.String(), " profile=ordered") {
			t.Errorf("stream %d: the image's report %q (profile %q), want the image's profile, ordered", s, rep, rep.Profile)
		}
		tLen, kept, c := after(img)
		if tLen != 512*(kept+1) {
			t.Fatalf("stream %d: T is %d bytes after the crash with %d of its appended sectors in place, want its size to end at the kept prefix: 512 bytes and 0, 1024 and 1, 1536 and 2, or 2048 and 3", s, tLen, kept)
		}
		if kept > 0 {
			keptSec++
		}
		if kept < 3 {
			lostSec++
		}
		if c != nil {
			keptName++
			if rep.KeptOps == 0 {
				t.Errorf("stream %d: C survived with no journal op kept: %q", s, rep)
			}
		} else {
			lostName++
		}
		if fs.mode.Torn {
			t.Fatalf("stream %d: CrashImage tore fs itself", s)
		}
	}
	if keptSec == 0 || lostSec == 0 || keptName == 0 || lostName == 0 {
		t.Errorf("over 64 images: an appended sector kept in %d and lost in %d; C's name kept in %d and lost in %d; want all four above zero", keptSec, lostSec, keptName, lostName)
	}
	// The live disk's own crash is the plain one.
	fs := build(t)
	tail(t, fs)
	_, _ = fs.CrashImage(rand.New(rand.NewPCG(1, 7)), 0)
	if rep := fs.Crash(); rep.KeptSectors != 0 || rep.KeptOps != 0 {
		t.Errorf("the untorn disk's own crash: %q, want nothing kept", rep)
	}
	if tLen, kept, c := after(fs); tLen != 512 || kept != 0 || c != nil {
		t.Errorf("the untorn disk after its crash: T %d bytes, %d sectors kept, C %q; want 512, 0, none", tLen, kept, c)
	}
	for _, row := range []struct {
		name string
		set  func(fs *FS)
	}{{"a read-only", func(fs *FS) { fs.readonly = true }}, {"a shut-down", func(fs *FS) { fs.shutdown = true }}} {
		fs := build(t)
		tail(t, fs)
		row.set(fs)
		img, _ := fs.CrashImage(rand.New(rand.NewPCG(1, 7)), 0)
		rep := img.Crash()
		if tLen, kept, c := after(img); rep.KeptSectors != 0 || rep.KeptOps != 0 || tLen != 512 || kept != 0 || c != nil {
			t.Errorf("%s image: %q, T %d bytes, %d sectors kept, C %q; want the plain crash", row.name, rep, tLen, kept, c)
		}
		if a, b := img.rng.Uint64(), rand.New(rand.NewPCG(1, 7)).Uint64(); a != b {
			t.Errorf("%s image: the stream's next draw is %x, want a fresh stream's %x (a plain crash draws nothing)", row.name, a, b)
		}
	}
}

// sector is one 512-byte sector of ch.
func sector(ch byte) []byte { return bytes.Repeat([]byte{ch}, 512) }

// sectors is one sector per letter of letters, in order.
func sectors(letters string) []byte {
	var b []byte
	for i := 0; i < len(letters); i++ {
		b = append(b, sector(letters[i])...)
	}
	return b
}

// prefixDisk is the live disk of TestCrashImageAppendPrefix and
// TestCrashImageOverwriteTears under mode: app and over are created,
// written and synced with their directory; then app grows by three sectors
// (a, b, c), new is created and written with three (1, 2, 3) and over is
// overwritten in place (x, y, z), and none of that is synced.
func prefixDisk(t *testing.T, mode Mode) *FS {
	t.Helper()
	fs := newFS(mode, 1)
	for _, f := range []struct {
		p    string
		data []byte
	}{{"app", sector('t')}, {"over", sectors("ooo")}} {
		in := mustOpen(t, fs, f.p, OpenFlags{Create: true, Write: true})
		if _, e := fs.WriteAt(in, f.data, 0); e != OK {
			t.Fatal(e)
		}
		if _, e := fs.Sync(in); e != OK {
			t.Fatal(e)
		}
	}
	if _, e := fs.Sync(fs.Root()); e != OK {
		t.Fatal(e)
	}
	for _, f := range []struct {
		p    string
		off  int64
		data []byte
		newF bool
	}{
		{"app", 512, sectors("abc"), false},
		{"new", 0, sectors("123"), true},
		{"over", 0, sectors("xyz"), false},
	} {
		flags := OpenFlags{Write: true}
		if f.newF {
			flags.Create = true
		}
		in := mustOpen(t, fs, f.p, flags)
		if _, e := fs.WriteAt(in, f.data, f.off); e != OK {
			t.Fatal(e)
		}
	}
	return fs
}

// crashTree is a crashed image's files by name.
func crashTree(fs *FS) map[string][]byte {
	m := map[string][]byte{}
	_ = fs.Walk(func(p []string, dir bool, data []byte) error {
		m[strings.Join(p, "/")] = data
		return nil
	})
	return m
}

// keptPrefix is how many of secs the file holds in order after its durable
// bytes dur, and -1 when its size is not a whole number of sectors or a
// sector below the size is not its own letter.
func keptPrefix(dur, data []byte, secs string) int {
	n := len(data) - len(dur)
	if n < 0 || n%512 != 0 || n/512 > len(secs) {
		return -1
	}
	want := append([]byte(nil), dur...)
	for i := 0; i < n/512; i++ {
		want = append(want, sector(secs[i])...)
	}
	if !bytes.Equal(data, want) {
		return -1
	}
	return n / 512
}

// sectorShape names each 512-byte sector of data by its first byte, 0 for
// a zeroed one, so a failure says which sector was lost below the size.
func sectorShape(data []byte) string {
	var b strings.Builder
	for i := 0; i < len(data); i += 512 {
		ch := byte('0')
		if data[i] != 0 {
			ch = data[i]
		}
		b.WriteByte(ch)
	}
	return b.String()
}

// TestCrashImageAppendPrefix: the image of a disk whose own crash keeps no
// unsynced byte (mangosim exec's) tears under TornOrdered, so a file that
// grew never comes back with its new size over a lost sector (review 1 of
// PR #1960: under TornPosix a new file came back at 12288 bytes whose
// sectors all read zero). Over 300 images of prefixDisk(Mode{}): for each
// file that survives (new's create is a journal op, on its own coin) the
// size is a whole number of sectors and every sector below it is its own
// letter. The image moves an append's size in whole 4 KiB pages
// (FS.ext4Image, tearGrain), and each file's three sectors lie in one
// page, so new is 0 or 1536 bytes and app 512 or 2048, each seen, and no
// image keeps one or two of them (review 4310 of PR #1960: a sector prefix
// gave go-sqlite3 a size inside a page). The last rows are disks whose own
// crash tears: the image follows the disk's rule.
func TestCrashImageAppendPrefix(t *testing.T) {
	// newK and appK count the streams by how many appended sectors the file
	// kept; newGone the streams whose image lost new's create; holes the
	// images with a lost or a zeroed sector below a file's size, the first
	// three kept as the test reports them.
	var newK, appK [4]int
	newGone, holes := 0, 0
	var first []string
	hole := func(s uint64, name string, data []byte, want string) {
		holes++
		if len(first) < 3 {
			first = append(first, fmt.Sprintf("stream %d: %s came back as %d bytes, sectors %s; want %s with every sector below the size its own", s, name, len(data), sectorShape(data), want))
		}
	}
	for s := uint64(1); s <= 300; s++ {
		img, _ := prefixDisk(t, Mode{}).CrashImage(rand.New(rand.NewPCG(s, 7)), 0)
		if rep := img.Crash(); rep.Profile != TornOrdered.String() {
			t.Errorf("stream %d: the image's report %q, want profile ordered: the live disk's own crash keeps nothing, so it has no rule of its own", s, rep)
		}
		tr := crashTree(img)
		if d, ok := tr["new"]; !ok {
			newGone++
		} else if k := keptPrefix(nil, d, "123"); k >= 0 {
			newK[k]++
		} else {
			hole(s, "new", d, "0, 512, 1024 or 1536 bytes (123)")
		}
		if k := keptPrefix(sector('t'), tr["app"], "abc"); k >= 0 {
			appK[k]++
		} else {
			hole(s, "app", tr["app"], "512 to 2048 bytes (tabc)")
		}
	}
	if holes > 0 {
		t.Errorf("%d of 300 images hold a file whose size covers a lost or a zeroed sector: %s", holes, strings.Join(first, "; "))
	}
	for _, f := range []struct {
		name string
		k    [4]int
		gone int
	}{{"new", newK, newGone}, {"app", appK, 0}} {
		if f.k[3] == 0 || f.k[0]+f.gone == 0 {
			t.Errorf("%s over 300 images: all three appended sectors kept in %d, none kept in %d (no file in %d); want both above zero", f.name, f.k[3], f.k[0], f.gone)
		}
		for i := 1; i < 3; i++ {
			if f.k[i] != 0 {
				t.Errorf("%s over 300 images: a prefix of %d sectors kept in %d images (counts by kept sectors %v, no file %d); want the page whole or none of it", f.name, i, f.k[i], f.k, f.gone)
			}
		}
	}
	// A disk whose own crash tears keeps its rule: the image's report names
	// the disk's effective profile, so a run that chose posix keeps it.
	for _, row := range []struct {
		name string
		mode Mode
		want TornProfileMode
	}{
		{"a torn posix disk", Mode{Torn: true}, TornPosix},
		{"a torn disk set to ordered", Mode{Torn: true, TornProfile: TornOrdered}, TornOrdered},
		{"a torn disk set to writeback", Mode{Torn: true, TornProfile: TornWriteback}, TornWriteback},
	} {
		img, _ := prefixDisk(t, row.mode).CrashImage(rand.New(rand.NewPCG(1, 7)), 0)
		if rep := img.Crash(); rep.Profile != row.want.String() || strings.Contains(rep.String(), "profile=") != (row.want != TornPosix) {
			t.Errorf("%s: the image's report %q, want profile %v (the disk's own)", row.name, rep, row.want)
		}
	}
}

// TestCrashImageOverwriteTears: under TornOrdered512 (a torn disk hands
// its image its own profile) the image's overwrite tear is not
// all-or-nothing. over of prefixDisk is durable at three sectors and then
// overwritten in place; its dirty sectors lie below its durable size, so
// each keeps its own coin (C44: a sector-atomic device). Over 300 images
// the old bytes, the overwrite and a mix of them by sector all appear, and
// the file is always its durable length. Under TornOrdered, the image's
// rule with Torn off, the page is whole (TestCrashImageOverwritePage).
// Both run ordered512 on FSPosix, where its grain is the sector anyway:
// on ext4 and xfs, where the two profiles differ, see
// TestCrashImageOverwriteSectorGrain.
func TestCrashImageOverwriteTears(t *testing.T) {
	// overs counts the images by over's sectors after the crash: o for its
	// durable bytes, else the overwrite's letter.
	overs := map[string]int{}
	for s := uint64(1); s <= 300; s++ {
		img, _ := prefixDisk(t, Mode{Torn: true, TornProfile: TornOrdered512}).CrashImage(rand.New(rand.NewPCG(s, 7)), 0)
		img.Crash()
		over := crashTree(img)["over"]
		if len(over) != 1536 {
			t.Fatalf("stream %d: over is %d bytes after the crash, want its durable 1536", s, len(over))
		}
		var pat strings.Builder
		for i, ch := range "xyz" {
			switch {
			case bytes.Equal(over[512*i:512*(i+1)], sector(byte(ch))):
				pat.WriteByte(byte(ch))
			case bytes.Equal(over[512*i:512*(i+1)], sector('o')):
				pat.WriteByte('o')
			default:
				t.Fatalf("stream %d: over's sector %d is neither its durable bytes nor its overwrite", s, i)
			}
		}
		overs[pat.String()]++
	}
	t.Logf("over after 300 crashes, by its sectors (o = durable, x, y, z = the overwrite): %v", overs)
	// nonPrefix counts the mixes that are not a kept prefix (an o before
	// a letter): only a coin per sector gives them, not one prefix draw
	// over the overwrite (C44; the page grain of an append must not reach
	// an overwrite below the durable size, review 4310 of PR #1960).
	mixed, nonPrefix := 0, 0
	for p, n := range overs {
		if p != "ooo" && p != "xyz" {
			mixed += n
		}
		if i := strings.IndexByte(p, 'o'); i >= 0 && strings.Trim(p[i:], "o") != "" {
			nonPrefix += n
		}
	}
	if overs["ooo"] == 0 || overs["xyz"] == 0 || mixed == 0 || nonPrefix == 0 {
		t.Errorf("over after 300 crashes, by its sectors (o = durable, x, y, z = the overwrite): %v; want the old, the new, a mix and a mix that is not a kept prefix (%d)", overs, nonPrefix)
	}
	// A file that also grew tears by tearOrdered: under ordered512 its
	// overwrite below the durable size keeps its coin per sector there too,
	// never the append's prefix draw (review 4310). Under TornOrdered the
	// page is whole (TestOverwriteGrownFile).
	grew := map[string]int{}
	for s := uint64(1); s <= 300; s++ {
		fs := newFS(Mode{Torn: true, TornProfile: TornOrdered512}, 1)
		in := mustOpen(t, fs, "g", OpenFlags{Create: true, Write: true})
		if _, e := fs.WriteAt(in, sectors("ooo"), 0); e != OK {
			t.Fatal(e)
		}
		if _, e := fs.Sync(in); e != OK {
			t.Fatal(e)
		}
		// A torn disk's file fsync does not commit the create (FSPosix):
		// the directory fsync makes g's name durable for the image.
		if _, e := fs.Sync(fs.Root()); e != OK {
			t.Fatal(e)
		}
		if _, e := fs.WriteAt(in, sectors("xyza"), 0); e != OK {
			t.Fatal(e)
		}
		img, _ := fs.CrashImage(rand.New(rand.NewPCG(s, 7)), 0)
		img.Crash()
		g := crashTree(img)["g"]
		if len(g) < 1536 {
			t.Fatalf("stream %d: g is %d bytes after the crash, want at least its durable 1536", s, len(g))
		}
		grew[sectorShape(g[:1536])]++
	}
	if len(grew) < 3 {
		t.Errorf("a grown file's overwrite after 300 crashes, by its sectors: %v; want the old, the new and a mix", grew)
	}
}

// growDisk is the start of each live disk (Torn off, mangosim exec's) of
// TestCrashImageTruncateUp: f is created, grown to old bytes by a
// truncate, written with old bytes of 'o', and synced with its directory,
// so its growth is durable (persistFile ends it).
func growDisk(t *testing.T, old int64) (*FS, *Inode) {
	t.Helper()
	fs := newFS(Mode{}, 1)
	in := mustOpen(t, fs, "f", OpenFlags{Create: true, Write: true})
	if old > 0 {
		if e := fs.Truncate(in, old); e != OK {
			t.Fatal(e)
		}
		if _, e := fs.WriteAt(in, bytes.Repeat([]byte("o"), int(old)), 0); e != OK {
			t.Fatal(e)
		}
	}
	if _, e := fs.Sync(in); e != OK {
		t.Fatal(e)
	}
	if _, e := fs.Sync(fs.Root()); e != OK {
		t.Fatal(e)
	}
	return fs, in
}

// TestCrashImageTruncateUp (review 4310 of PR #1960, go-sqlite3 v0.38.2
// seed 13: t.db came back 5632 bytes, every kept sector zero, after a
// truncate-up to 12288): the image of a disk with Torn off crashes as ext4
// data=ordered does. A growing truncate's size is logged whole, so its
// image keeps the old size or the new one, and appended data moves the
// size in whole pages: over 300 streams each row gives exactly its sizes,
// never one inside a page below the file's length, and each 4 KiB page
// below the size is wholly what was written there or wholly zero.
func TestCrashImageTruncateUp(t *testing.T) {
	const pg = 4096
	trunc := func(t *testing.T, fs *FS, in *Inode, n int64) {
		if e := fs.Truncate(in, n); e != OK {
			t.Fatal(e)
		}
	}
	write := func(t *testing.T, fs *FS, in *Inode, ch byte, a, b int64) {
		if _, e := fs.WriteAt(in, bytes.Repeat([]byte{ch}, int(b-a)), a); e != OK {
			t.Fatal(e)
		}
	}
	for _, row := range []struct {
		name  string
		old   int64                                 // f's durable size (growDisk)
		live  func(t *testing.T, fs *FS, in *Inode) // the unsynced history
		sizes []int64                               // every size the 300 streams give, in order
	}{
		// sqlite's shape: an empty file grown to 3 pages, then page 1 and
		// a part of page 2 written into it.
		{"seed-13 shape", 0, func(t *testing.T, fs *FS, in *Inode) {
			trunc(t, fs, in, 3*pg)
			write(t, fs, in, 'A', 0, pg)
			write(t, fs, in, 'B', pg+512, pg+1536)
		}, []int64{0, 3 * pg}},
		{"truncate-up alone", 1000, func(t *testing.T, fs *FS, in *Inode) { trunc(t, fs, in, 3*pg) }, []int64{1000, 3 * pg}},
		// Two growths are one: page 1, written after both, needs them.
		{"two truncate-ups", 0, func(t *testing.T, fs *FS, in *Inode) {
			trunc(t, fs, in, pg)
			trunc(t, fs, in, 3*pg)
			write(t, fs, in, 'A', 0, pg)
		}, []int64{0, 3 * pg}},
		// Written before the growth (5000 is inside page 2), then grown:
		// without the growth the write's pages carry the size to a page
		// end or to 5000, its length then, never past it. f grew to 512
		// before its fsync, so the growth after it starts afresh at 5000.
		{"append then grow", 512, func(t *testing.T, fs *FS, in *Inode) {
			write(t, fs, in, 'A', 512, 5000)
			trunc(t, fs, in, 3*pg)
		}, []int64{512, pg, 5000, 3 * pg}},
		// A shrink after the growth cuts it: kept, the size is the shrink's
		// 6000 or, with the write, 7000.
		{"grow then shrink", 0, func(t *testing.T, fs *FS, in *Inode) {
			trunc(t, fs, in, 3*pg)
			trunc(t, fs, in, 6000)
			write(t, fs, in, 'A', 6000, 7000)
		}, []int64{0, 6000, 7000}},
		// A live power loss drops the growth (Torn off): nothing grows the
		// file after it, so the image's sizes are the sparse write's alone,
		// never the lost growth's 12288.
		{"growth lost at a live crash", 512, func(t *testing.T, fs *FS, in *Inode) {
			trunc(t, fs, in, 3*pg)
			fs.Crash()
			write(t, fs, fs.inodes[in.Ino], 'A', 4*pg, 4*pg+512)
		}, []int64{512, 4*pg + 512}},
		// A bad sector in the zero extension no write filled is never
		// written, so it cuts no append: page 3, written after the growth,
		// is kept on some stream.
		{"bad sector in the zero extension", 0, func(t *testing.T, fs *FS, in *Inode) {
			trunc(t, fs, in, 3*pg)
			fs.AddBadRange(in, 0, 512)
			write(t, fs, in, 'A', 2*pg, 3*pg)
		}, []int64{0, 3 * pg}},
		// Shrunk below the durable size, then grown and written at the
		// growth's start: the write needs the growth, so at the old size f
		// is its durable bytes, and with the growth the cut bytes read zero.
		{"shrink, grow, write at the growth's start", 1000, func(t *testing.T, fs *FS, in *Inode) {
			trunc(t, fs, in, 512)
			trunc(t, fs, in, 3*pg)
			write(t, fs, in, 'A', 512, 600)
		}, []int64{1000, 3 * pg}},
		// Written to 2 pages, grown, shrunk below where that growth started
		// (8192), grown again and written in page 2, below that old start:
		// the shrink ended the first growth, so the second starts at 1000
		// and the write needs it. Nothing was durable, so f is empty, its
		// first 1000 bytes, or 3 pages with the write.
		{"regrow after a shrink below the growth's start", 0, func(t *testing.T, fs *FS, in *Inode) {
			write(t, fs, in, 'x', 0, 2*pg)
			trunc(t, fs, in, 3*pg)
			trunc(t, fs, in, 1000)
			trunc(t, fs, in, 3*pg)
			write(t, fs, in, 'A', pg, pg+512)
		}, []int64{0, 1000, 3 * pg}},
	} {
		t.Run(row.name, func(t *testing.T) {
			sizes := map[int64]int{}
			page3 := 0 // streams that kept page 3 whole (the bad-sector row)
			for s := uint64(1); s <= 300; s++ {
				fs, in := growDisk(t, row.old)
				row.live(t, fs, in)
				live := append([]byte(nil), fs.Peek(fs.inodes[in.Ino])...)
				img, _ := fs.CrashImage(rand.New(rand.NewPCG(s, 7)), 0)
				img.Crash()
				d, ok := crashTree(img)["f"]
				if !ok {
					t.Fatalf("stream %d: f is gone, its name was durable", s)
				}
				n := int64(len(d))
				sizes[n]++
				if n == row.old && !bytes.Equal(d, bytes.Repeat([]byte("o"), int(row.old))) {
					t.Errorf("stream %d: f is its old size %d with sectors %s, want its durable bytes", s, n, sectorShape(d))
				}
				if strings.HasPrefix(row.name, "shrink") && n > row.old && bytes.ContainsRune(d[512:row.old], 'o') {
					t.Errorf("stream %d: f is %d bytes and holds durable bytes past 512, which the shrink cut (sectors %s)", s, n, sectorShape(d))
				}
				if n >= 3*pg && d[2*pg] == 'A' {
					page3++
				}
				for a, b := row.old, int64(0); a < n; a = b {
					b = min(n, (a/pg+1)*pg)
					if !bytes.Equal(d[a:b], live[a:min(b, int64(len(live)))]) && !bytes.Equal(d[a:b], make([]byte, b-a)) {
						t.Errorf("stream %d: f's bytes %d to %d (sectors %s) are neither what was written nor zero: a page tears whole", s, a, b, sectorShape(d[a:b]))
					}
				}
			}
			var got []int64
			for n := range sizes {
				got = append(got, n)
			}
			sort.Slice(got, func(i, j int) bool { return got[i] < got[j] })
			t.Logf("f's size after 300 image crashes: %v (bytes: streams)", sizes)
			if row.name == "bad sector in the zero extension" && page3 == 0 {
				t.Errorf("page 3 kept on no stream: the unwritten bad sector cut the append")
			}
			if fmt.Sprint(got) != fmt.Sprint(row.sizes) {
				t.Errorf("f's sizes over 300 streams %v (bytes: streams), want each of %v and no other", sizes, row.sizes)
			}
		})
	}
}

// TestCrashImageFsyncCommitsName (review 4310 of PR #1960: sqlite's hot
// journal lost its name after its own fsync): on ext4 a file fsync commits
// the running transaction (jbd2), the new file's directory entry with it,
// so the image of a disk with Torn off keeps a fsynced new file and its
// data with no directory fsync, on every stream; a file created after the
// fsync and never synced is lost on some stream (the journal's own draw).
// A torn live disk's image keeps its own rule (TornPosix: only a directory
// fsync makes a name durable), so there the fsynced file is lost on some
// stream.
func TestCrashImageFsyncCommitsName(t *testing.T) {
	for _, row := range []struct {
		name     string
		mode     Mode
		keepsAll bool
	}{{"untorn live disk", Mode{}, true}, {"torn posix live disk", Mode{Torn: true}, false}} {
		jGone, lGone := 0, 0
		for s := uint64(1); s <= 200; s++ {
			fs := newFS(row.mode, 1)
			j := mustOpen(t, fs, "j", OpenFlags{Create: true, Write: true})
			if _, e := fs.WriteAt(j, sectors("jj"), 0); e != OK {
				t.Fatal(e)
			}
			if _, e := fs.Sync(j); e != OK {
				t.Fatal(e)
			}
			mustOpen(t, fs, "late", OpenFlags{Create: true, Write: true})
			img, _ := fs.CrashImage(rand.New(rand.NewPCG(s, 7)), 0)
			cl, _ := img.Clone(rand.New(rand.NewPCG(s, 8))) // a clone of the image crashes as the image
			img.Crash()
			cl.Crash()
			tr := crashTree(img)
			if _, ok := crashTree(cl)["j"]; !ok {
				jGone++
			}
			if d, ok := tr["j"]; !ok {
				jGone++
			} else if !bytes.Equal(d, sectors("jj")) {
				t.Errorf("%s, stream %d: j came back %q sectors, want its fsynced jj", row.name, s, sectorShape(d))
			}
			if _, ok := tr["late"]; !ok {
				lGone++
			}
		}
		if row.keepsAll && jGone > 0 {
			t.Errorf("%s: the fsynced new file j is gone in %d of 400 crashes (200 images and their clones); ext4's file fsync commits its name", row.name, jGone)
		}
		if !row.keepsAll && jGone == 0 {
			t.Errorf("%s: j is kept in all 200 images; the torn disk's own rule needs a directory fsync for the name", row.name)
		}
		if lGone == 0 {
			t.Errorf("%s: the unsynced late file is kept in all 200 images; want its name lost on some stream", row.name)
		}
	}
}
