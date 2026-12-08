package disk

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The page grain of an overwrite (overGrain, overKeep): under TornOrdered
// on ext4, xfs and an ext4 image a dirty overwrite below the durable size
// tears per page, its sectors on the coin of the page's first; under
// TornOrdered512, TornPosix, TornWriteback and FSPosix per sector, with
// the draws and outcomes the sector coin always had.

// orderedFSes are the filesystem profiles whose ordered rule tears an
// overwrite per page.
var orderedFSes = []FSProfile{FSExt4, FSXFS}

// secNew reports whether sector s of got holds ch over all 512 bytes, and
// fails t when it is neither ch nor old (a sector torn inside).
func secNew(t *testing.T, got string, s int, ch, old byte) bool {
	t.Helper()
	sec := got[s*512 : (s+1)*512]
	switch sec {
	case strings.Repeat(string(ch), 512):
		return true
	case strings.Repeat(string(old), 512):
		return false
	}
	t.Fatalf("sector %d is torn inside: %q", s, sec[:16])
	return false
}

// TestOverwritePageWhole (the failing-on-old test): a 4096-byte durable
// file whose bytes 0..1023 (sectors 0 and 1 of page 0) are rewritten
// comes back, on ext4 and xfs under the default ordered rule, with both
// sectors new or both old on every seed 1..200, and both outcomes appear.
// The crash line still counts sectors (0/2 or 2/2), not pages. Before the
// page grain about half the seeds kept one sector and dropped the other.
func TestOverwritePageWhole(t *testing.T) {
	for _, fsp := range orderedFSes {
		n := map[string]int{}
		for seed := uint64(1); seed <= 200; seed++ {
			fs, _, now := overFS(Mode{Torn: true, FS: fsp}, seed)
			rep := crashInFlight(fs, overHistories[0].run(t, fs), now)
			got := fs.Dump()["a"]
			a, b := secNew(t, got, 0, 'n', 'o'), secNew(t, got, 1, 'n', 'o')
			if a != b {
				t.Fatalf("fs %v seed %d: page 0 kept sector 0=%v and sector 1=%v: a page tears whole or not at all", fsp, seed, a, b)
			}
			want := "sectors kept 0/2,"
			if a {
				want = "sectors kept 2/2,"
				n["new"]++
			} else {
				n["old"]++
			}
			if !strings.HasPrefix(rep.String(), want) || !strings.HasSuffix(rep.String(), " profile=ordered fs="+fsp.String()) {
				t.Fatalf("fs %v seed %d: crash line %q, want prefix %q and profile=ordered", fsp, seed, rep, want)
			}
		}
		if n["new"] == 0 || n["old"] == 0 {
			t.Errorf("fs %v: over 200 seeds the page came back %v; want new and old both", fsp, n)
		}
	}
}

// TestOverwritePagesIndependent: a rewrite of sectors 6..9 of a durable
// 8192-byte file straddles byte 4096 (sectors 6, 7 in page 0; 8, 9 in
// page 1). Each page is whole, and over seeds 1..200 all four outcomes
// appear, page 0 new and page 1 old among them (the real state nutsdb
// reaches on 4 KiB-atomic storage).
func TestOverwritePagesIndependent(t *testing.T) {
	for _, fsp := range orderedFSes {
		seen := map[[2]bool]int{}
		for seed := uint64(1); seed <= 200; seed++ {
			fs, _, now := overFS(Mode{Torn: true, FS: fsp}, seed)
			f := durableFile(t, fs, "a", bytes.Repeat([]byte{'o'}, 8192))
			fs.WriteAt(f, bytes.Repeat([]byte{'n'}, 2048), 3072)
			crashInFlight(fs, f, now)
			got := fs.Dump()["a"]
			var p [2]bool
			for i, pg := range [2][2]int{{6, 7}, {8, 9}} {
				x, y := secNew(t, got, pg[0], 'n', 'o'), secNew(t, got, pg[1], 'n', 'o')
				if x != y {
					t.Fatalf("fs %v seed %d: page %d torn inside (sectors %v: %v, %v)", fsp, seed, i, pg, x, y)
				}
				p[i] = x
			}
			seen[p]++
		}
		if len(seen) != 4 {
			t.Errorf("fs %v: page outcomes (page 0 new, page 1 new) over 200 seeds: %v; want all four", fsp, seen)
		}
	}
}

// ordered512Main is overDigest of each history under TornOrdered at the
// parent commit f7187f34e (before the page grain), captured there with
// the same histories and seeds: TornOrdered512 must reproduce it, byte
// for byte and draw for draw.
var ordered512Main = []struct {
	fs   FSProfile
	h    int
	want string
}{
	{FSExt4, 0, "e20e7f6ec2df5e258eae228ba2fcd0259253fb8dab9abcb754afade1e34cd165"},
	{FSExt4, 1, "7909b652d40a37dc6c7fd949df20fdc4ca64a41d9d163281f2919c44c8c8ee23"},
	{FSExt4, 2, "d803d3aa2adb782212f4de03242e528ea60b8f9b68b4085d02f01af699301514"},
	{FSXFS, 0, "a3872a799aa6e1d45356181bc215c55e05b9d22875d7390f2e534288ed5ffc46"},
	{FSXFS, 1, "6f9bb29974648d915a0920498f5670560a6e29b528561153d0fb10775adfa0d6"},
	{FSXFS, 2, "240d0a1a7c77055270a3a7c93d07e0aa4662719c3d42d0fd788863b6d4d32165"},
}

// TestOrdered512KeepsSectorCoin (the opt-in test): under TornOrdered512
// the page history tears inside the page on some seed (sector 0 kept,
// sector 1 dropped), the crash line names the profile, and for every
// history and seed the durable bytes, the sector counts and the rng's
// state after the crash equal TornOrdered's at the parent commit.
func TestOrdered512KeepsSectorCoin(t *testing.T) {
	for _, fsp := range orderedFSes {
		split := 0
		for seed := uint64(1); seed <= 200; seed++ {
			fs, _, now := overFS(Mode{Torn: true, FS: fsp, TornProfile: TornOrdered512}, seed)
			rep := crashInFlight(fs, overHistories[0].run(t, fs), now)
			got := fs.Dump()["a"]
			if secNew(t, got, 0, 'n', 'o') && !secNew(t, got, 1, 'n', 'o') {
				split++
			}
			if !strings.HasSuffix(rep.String(), " profile=ordered512 fs="+fsp.String()) {
				t.Fatalf("fs %v seed %d: crash line %q", fsp, seed, rep)
			}
		}
		if split == 0 {
			t.Errorf("fs %v: no seed in 1..200 kept sector 0 and dropped sector 1 under ordered512", fsp)
		}
	}
	for _, r := range ordered512Main {
		if got := overDigest(t, Mode{Torn: true, FS: r.fs, TornProfile: TornOrdered512}, r.h, false); got != r.want {
			t.Errorf("fs %v history %s: ordered512 digest %s, want TornOrdered's at the parent commit %s", r.fs, overHistories[r.h].name, got, r.want)
		}
	}
}

// unchangedMain is overDigest (with the crash line) at the parent commit
// f7187f34e for the profiles whose overwrite grain is the sector: FSPosix
// under every profile, and TornWriteback on ext4.
var unchangedMain = []struct {
	m    Mode
	h    int
	want string
}{
	{Mode{Torn: true}, 0, "26ecb1af63a60aa4fc370d3231dff8055e472a0ac161625b07c6c30bb29c4645"},
	{Mode{Torn: true}, 1, "867033130e012eaa1fb1996d511dff7ef1c255fa7a230d22f84aa004b370c2a9"},
	{Mode{Torn: true}, 2, "6c43d754126a1fd23566c03107dcadcab93869dfdd4f4ebceaeebcbc3b314acc"},
	{Mode{Torn: true, TornProfile: TornOrdered}, 0, "22948bcd5e2cd03bd42332e9b0b343d5468f5fcd6b35da4e425a7368a0b46ba5"},
	{Mode{Torn: true, TornProfile: TornOrdered}, 1, "3dad212a63128f703cd254aa1e6c69af9ee4c8eecd98a9ad89651e65abe22930"},
	{Mode{Torn: true, TornProfile: TornOrdered}, 2, "fff248e45191e6b47d337604042eb4536298624f77f5b2ee74e0811ba3c300d9"},
	{Mode{Torn: true, TornProfile: TornWriteback}, 0, "ed9025d1ff42e27c1b3721c293c3a158f8f22d27acf9642968902ea9757b07f3"},
	{Mode{Torn: true, TornProfile: TornWriteback}, 1, "92080d1434924effedc21b2e832f946c34ed52fe2166eb2e9382fce20255fcc5"},
	{Mode{Torn: true, TornProfile: TornWriteback}, 2, "e8f566e715a427f9972d965b765805c9d000ad14d763e3a69c1c419f397ce637"},
	{Mode{Torn: true, FS: FSExt4, TornProfile: TornWriteback}, 0, "3c2e69d834d15998193a095dae91abd7baa056631a1c6f2809af8fc0ec62f007"},
	{Mode{Torn: true, FS: FSExt4, TornProfile: TornWriteback}, 1, "d6ecaea0953c8f60a0c5ae2ac756f10359c20668f0af98f1afc29ffa9c35b6d7"},
	{Mode{Torn: true, FS: FSExt4, TornProfile: TornWriteback}, 2, "39cefdb4c3441c1717aebc590819360b4c77e052f89fcdec8631a205f946930a"},
}

// TestOverwritePosixUnchanged (passes on old): FSPosix under ordered,
// posix and writeback, and ext4 under writeback, keep the sector coin:
// every history's bytes, crash lines and rng state equal the parent's.
func TestOverwritePosixUnchanged(t *testing.T) {
	for _, r := range unchangedMain {
		if got := overDigest(t, r.m, r.h, true); got != r.want {
			t.Errorf("fs %v profile %v history %s: digest %s, want the parent's %s", r.m.FS, r.m.TornProfile, overHistories[r.h].name, got, r.want)
		}
	}
}

// overSnap is a file's state just before a crash: the dirty sectors and
// the live and durable bytes.
type overSnap struct {
	secs      []int64
	live, dur []byte
}

func snapFile(f *Inode) overSnap {
	return overSnap{dirtySecs(f), append([]byte(nil), f.data...), append([]byte(nil), f.dur...)}
}

// mixedPage reports whether got, the file after a crash under the sector
// coin, holds a page whose dirty overwrite sectors (wholly below the
// durable size) were partly kept and partly dropped, and ok false when a
// sector's live bytes equal its durable ones (its fate cannot be read).
func (s overSnap) mixedPage(got []byte) (mixed, ok bool) {
	dsize := int64(len(s.dur))
	fate := map[int64]int{} // page -> 1 kept, 2 dropped, 3 both
	for _, sec := range s.secs {
		a, b := sec*512, (sec+1)*512
		if b > dsize {
			continue
		}
		live, dur := s.live[a:b], s.dur[a:b]
		if bytes.Equal(live, dur) {
			return false, false
		}
		switch {
		case bytes.Equal(got[a:b], live):
			fate[a/4096] |= 1
		case bytes.Equal(got[a:b], dur):
			fate[a/4096] |= 2
		default:
			return false, false
		}
	}
	for _, v := range fate {
		if v == 3 {
			return true, true
		}
	}
	return false, true
}

// randomHistory makes "a" durable at a sector-aligned size and then
// rewrites and appends to it at random, from r; each write's bytes are
// its own letter, so a sector's fate is readable.
func randomHistory(t *testing.T, fs *FS, r *rand.Rand) *Inode {
	dsize := (1 + r.IntN(24)) * 512
	f := durableFile(t, fs, "a", bytes.Repeat([]byte{'o'}, dsize))
	for w := range 1 + r.IntN(4) {
		off := r.IntN(dsize + 2048)
		fs.WriteAt(f, bytes.Repeat([]byte{byte('A' + w)}, 1+r.IntN(5000)), int64(off))
	}
	return f
}

// TestOverGrainDrawsEqual (metamorphic): over 300 random histories on ext4
// and xfs, TornOrdered and TornOrdered512 leave the rng in the same state
// after the crash, and the same bytes whenever the sector coin left no
// page mixed; every history whose bytes differ had a mixed page, and
// both kinds occur.
func TestOverGrainDrawsEqual(t *testing.T) {
	same, differ, clean := 0, 0, 0
	for seed := uint64(1); seed <= 300; seed++ {
		fsp := orderedFSes[seed%2]
		var got [2][]byte
		var st [2][]byte
		var snap overSnap
		for i, p := range []TornProfileMode{TornOrdered, TornOrdered512} {
			fs, src, now := overFS(Mode{Torn: true, FS: fsp, TornProfile: p}, seed)
			f := randomHistory(t, fs, rand.New(rand.NewPCG(seed, 77)))
			snap = snapFile(f)
			crashInFlight(fs, f, now)
			got[i] = []byte(fs.Dump()["a"])
			var err error
			if st[i], err = src.MarshalBinary(); err != nil {
				t.Fatal(err)
			}
		}
		if !bytes.Equal(st[0], st[1]) {
			t.Fatalf("seed %d fs %v: the rng's state after the crash differs between ordered and ordered512", seed, fsp)
		}
		mixed, ok := snap.mixedPage(got[1])
		if !ok {
			continue
		}
		switch {
		case !mixed && !bytes.Equal(got[0], got[1]):
			t.Fatalf("seed %d fs %v: no page mixed under the sector coin, yet the bytes differ", seed, fsp)
		case mixed && !bytes.Equal(got[0], got[1]):
			differ++
		case mixed:
			same++ // cannot be: the page grain gives a mixed page's sectors one fate
		default:
			clean++
		}
	}
	if differ == 0 || clean == 0 {
		t.Errorf("over 300 histories: %d with a mixed page and different bytes, %d with none and equal bytes; want both above zero", differ, clean)
	}
	if same != 0 {
		t.Errorf("%d histories had a mixed page under the sector coin and the same bytes under the page grain", same)
	}
}

// TestOverwritePageFirstCoin: the page follows its first (lowest) dirty
// sector's coin. The sector coin (TornOrdered512, the same draws) reads the
// two coins of the page history: where they were 1,0 the page comes back
// new, where 0,1 old, and both cases occur. A page kept on the last coin,
// on either (OR) or on both (AND) fails one of them.
func TestOverwritePageFirstCoin(t *testing.T) {
	for _, fsp := range orderedFSes {
		n := map[string]int{}
		for seed := uint64(1); seed <= 200; seed++ {
			var got [2]string
			for i, p := range []TornProfileMode{TornOrdered512, TornOrdered} {
				fs, _, now := overFS(Mode{Torn: true, FS: fsp, TornProfile: p}, seed)
				crashInFlight(fs, overHistories[0].run(t, fs), now)
				got[i] = fs.Dump()["a"]
			}
			c0, c1 := secNew(t, got[0], 0, 'n', 'o'), secNew(t, got[0], 1, 'n', 'o')
			if c0 == c1 {
				continue
			}
			want := c0
			if pg := secNew(t, got[1], 0, 'n', 'o'); pg != want || secNew(t, got[1], 1, 'n', 'o') != want {
				t.Fatalf("fs %v seed %d: coins %v,%v; the page came back new=%v, want the first coin's %v", fsp, seed, c0, c1, pg, want)
			}
			n[fmt.Sprintf("%v,%v", c0, c1)]++
		}
		if n["true,false"] == 0 || n["false,true"] == 0 {
			t.Errorf("fs %v: coin pairs seen %v; want 1,0 and 0,1", fsp, n)
		}
	}
}

// TestOverwritePageBadSector: with one sector of the page history (the
// first, then the second) in a bad range, the page's write fails: the
// other sector never comes back new under the page grain, though its own
// coin keeps it on some seed under TornOrdered512 (the control).
func TestOverwritePageBadSector(t *testing.T) {
	for _, fsp := range orderedFSes {
		for _, bad := range []int{0, 1} {
			other := 1 - bad
			kept := map[TornProfileMode]int{}
			for seed := uint64(1); seed <= 200; seed++ {
				for _, p := range []TornProfileMode{TornOrdered, TornOrdered512} {
					fs, _, now := overFS(Mode{Torn: true, FS: fsp, TornProfile: p}, seed)
					f := overHistories[0].run(t, fs)
					fs.AddBadRange(f, int64(bad*512), int64(bad*512+512))
					crashInFlight(fs, f, now)
					got := fs.Dump()["a"]
					if secNew(t, got, bad, 'n', 'o') {
						t.Fatalf("fs %v %v seed %d: the bad sector %d came back new", fsp, p, seed, bad)
					}
					if secNew(t, got, other, 'n', 'o') {
						kept[p]++
					}
				}
			}
			if kept[TornOrdered] != 0 || kept[TornOrdered512] == 0 {
				t.Errorf("fs %v bad sector %d: sector %d kept on %d seeds under ordered (want 0: its page has a bad sector) and %d under ordered512 (want some)", fsp, bad, other, kept[TornOrdered], kept[TornOrdered512])
			}
		}
	}
}

// TestOverwriteKeepsFsynced: sector 1 of page 0 is rewritten and fsynced
// (f), then sectors 0 and 2 are rewritten unsynced. Kept or dropped, the
// page keeps sector 1's fsynced bytes, and sectors 0 and 2 share a fate.
func TestOverwriteKeepsFsynced(t *testing.T) {
	for _, fsp := range orderedFSes {
		n := map[bool]int{}
		for seed := uint64(1); seed <= 200; seed++ {
			fs, _, now := overFS(Mode{Torn: true, FS: fsp}, seed)
			f := durableFile(t, fs, "a", bytes.Repeat([]byte{'o'}, 4096))
			fs.WriteAt(f, bytes.Repeat([]byte{'f'}, 512), 512)
			if _, e := fs.Sync(f); e != OK {
				t.Fatal(e)
			}
			fs.WriteAt(f, bytes.Repeat([]byte{'n'}, 512), 0)
			fs.WriteAt(f, bytes.Repeat([]byte{'n'}, 512), 1024)
			crashInFlight(fs, f, now)
			got := fs.Dump()["a"]
			if !secNew(t, got, 1, 'f', 'o') {
				t.Fatalf("fs %v seed %d: sector 1 lost its fsynced bytes", fsp, seed)
			}
			a, b := secNew(t, got, 0, 'n', 'o'), secNew(t, got, 2, 'n', 'o')
			if a != b {
				t.Fatalf("fs %v seed %d: sectors 0 and 2 of one page: %v, %v", fsp, seed, a, b)
			}
			n[a]++
		}
		if n[true] == 0 || n[false] == 0 {
			t.Errorf("fs %v: page kept/dropped %v over 200 seeds; want both", fsp, n)
		}
	}
}

// TestOverwriteGrownFile: a file that also grew tears in tearOrdered. Its
// overwrite sectors 0 and 1 share a fate, both fates occur, and the
// appended part (size and bytes past the durable 4096) is the same on
// every seed as under TornOrdered512, the parent's draws: the append is
// not grouped.
func TestOverwriteGrownFile(t *testing.T) {
	for _, fsp := range orderedFSes {
		n := map[bool]int{}
		sizes := map[int]int{}
		for seed := uint64(1); seed <= 200; seed++ {
			var got [2]string
			for i, p := range []TornProfileMode{TornOrdered, TornOrdered512} {
				fs, _, now := overFS(Mode{Torn: true, FS: fsp, TornProfile: p}, seed)
				f := durableFile(t, fs, "a", bytes.Repeat([]byte{'o'}, 4096))
				fs.WriteAt(f, bytes.Repeat([]byte{'n'}, 1024), 0)
				fs.WriteAt(f, pattern(8192, 1), 4096)
				crashInFlight(fs, f, now)
				got[i] = fs.Dump()["a"]
			}
			a, b := secNew(t, got[0], 0, 'n', 'o'), secNew(t, got[0], 1, 'n', 'o')
			if a != b {
				t.Fatalf("fs %v seed %d: the grown file's overwrite page tore inside: %v, %v", fsp, seed, a, b)
			}
			if got[0][4096:] != got[1][4096:] {
				t.Fatalf("fs %v seed %d: the append differs from the sector coin's: %d vs %d bytes", fsp, seed, len(got[0]), len(got[1]))
			}
			n[a]++
			sizes[len(got[0])]++
		}
		if n[true] == 0 || n[false] == 0 || len(sizes) < 2 {
			t.Errorf("fs %v: overwrite page kept/dropped %v, sizes %v over 200 seeds; want both fates and more than one size", fsp, n, sizes)
		}
	}
}

// TestOverwriteStraddlePage: in the page that holds the durable end
// (durable size 2048), the overwrite sectors 0 and 1 and the append over
// sectors 4..7 are independent: all four combinations of the overwrite
// kept or not and the append kept or not occur, and the overwrite
// sectors always share a fate.
func TestOverwriteStraddlePage(t *testing.T) {
	for _, fsp := range orderedFSes {
		seen := map[[2]bool]int{}
		for seed := uint64(1); seed <= 300; seed++ {
			fs, _, now := overFS(Mode{Torn: true, FS: fsp}, seed)
			f := durableFile(t, fs, "a", bytes.Repeat([]byte{'o'}, 2048))
			fs.WriteAt(f, bytes.Repeat([]byte{'n'}, 1024), 0)
			fs.WriteAt(f, bytes.Repeat([]byte{'p'}, 2048), 2048)
			crashInFlight(fs, f, now)
			got := fs.Dump()["a"]
			a, b := secNew(t, got, 0, 'n', 'o'), secNew(t, got, 1, 'n', 'o')
			if a != b {
				t.Fatalf("fs %v seed %d: overwrite sectors 0, 1: %v, %v", fsp, seed, a, b)
			}
			seen[[2]bool{a, len(got) > 2048}]++
		}
		if len(seen) != 4 {
			t.Errorf("fs %v: (overwrite kept, append kept) over 300 seeds: %v; want all four", fsp, seen)
		}
	}
}

// TestCrashImageOverwritePage: the image a power loss leaves under
// mangosim exec (Torn off, so the image tears under TornOrdered) keeps
// over, three sectors of one page rewritten in place, whole or old: never
// a mix. A torn disk under TornOrdered512 hands its image the sector coin
// (imageTornProfile), so there the mixes come back.
func TestCrashImageOverwritePage(t *testing.T) {
	for _, row := range []struct {
		mode  Mode
		mixes bool
	}{{Mode{}, false}, {Mode{Torn: true, TornProfile: TornOrdered512}, true}} {
		overs := map[string]int{}
		for s := uint64(1); s <= 300; s++ {
			img, _ := prefixDisk(t, row.mode).CrashImage(rand.New(rand.NewPCG(s, 7)), 0)
			img.Crash()
			over := crashTree(img)["over"]
			if len(over) != 1536 {
				t.Fatalf("%+v stream %d: over is %d bytes after the crash, want its durable 1536", row.mode, s, len(over))
			}
			var pat strings.Builder
			for i, ch := range "xyz" {
				if secNew(t, string(over), i, byte(ch), 'o') {
					pat.WriteByte(byte(ch))
				} else {
					pat.WriteByte('o')
				}
			}
			overs[pat.String()]++
		}
		mixed := 300 - overs["ooo"] - overs["xyz"]
		if overs["ooo"] == 0 || overs["xyz"] == 0 || (mixed > 0) != row.mixes {
			t.Errorf("%+v: over after 300 crashes, by its sectors (o = durable): %v; want old and new, and mixes %v", row.mode, overs, row.mixes)
		}
	}
}

// TestCrashImageOverwriteSectorGrain: on ext4 and xfs too, a torn disk under
// TornOrdered512 hands its image the sector coin. TestCrashImageOverwritePage
// and TestCrashImageOverwriteTears run ordered512 on FSPosix only, where the
// page grain is the sector's, so a bug that tore per page under ordered512
// passes them. a is durable at two pages and page 0 is rewritten in place,
// unsynced; the image crashes just before a's writeback lands, so a is in
// flight. Over seeds 1..200 under ordered512 some image's page is mixed
// (sectors new and sectors old: eight coins) and under ordered none is:
// every page is whole, new or old, and both appear.
func TestCrashImageOverwriteSectorGrain(t *testing.T) {
	// shape is page 0's sectors after a crash: n for the overwrite's bytes, o for the durable ones.
	shape := func(t *testing.T, a string) string {
		t.Helper()
		var b strings.Builder
		for i := range 8 {
			if secNew(t, a, i, 'n', 'o') {
				b.WriteByte('n')
			} else {
				b.WriteByte('o')
			}
		}
		return b.String()
	}
	const newPage, oldPage = "nnnnnnnn", "oooooooo"
	for _, fsp := range orderedFSes {
		pages := map[TornProfileMode]map[string]int{}
		for seed := uint64(1); seed <= 200; seed++ {
			for _, p := range []TornProfileMode{TornOrdered512, TornOrdered} {
				fs, _, now := overFS(Mode{Torn: true, FS: fsp, TornProfile: p}, seed)
				f := durableFile(t, fs, "a", bytes.Repeat([]byte{'o'}, 8192))
				fs.WriteAt(f, bytes.Repeat([]byte{'n'}, 4096), 0)
				if f.wbAt > 0 {
					*now = f.wbAt - 1 // in flight by its own writeback (crashInFlight)
				}
				img, _ := fs.CrashImage(rand.New(rand.NewPCG(seed, 7)), *now)
				if rep := img.Crash(); rep.Profile != p.String() || rep.FS != fsp.String() {
					t.Fatalf("fs %v %v seed %d: the image's crash %q, want its disk's profile on %v", fsp, p, seed, rep, fsp)
				}
				a := img.Dump()["a"]
				if len(a) != 8192 || a[4096:] != strings.Repeat("o", 4096) {
					t.Fatalf("fs %v %v seed %d: a is %d bytes after the crash, sectors %s; want its durable 8192 with page 1 untouched", fsp, p, seed, len(a), sectorShape([]byte(a)))
				}
				if pages[p] == nil {
					pages[p] = map[string]int{}
				}
				s := shape(t, a)
				pages[p][s]++
				if p == TornOrdered && s != newPage && s != oldPage {
					t.Fatalf("fs %v seed %d: under TornOrdered page 0 came back %s: a page tears whole or not at all", fsp, seed, s)
				}
			}
		}
		if n := pages[TornOrdered512]; n[newPage]+n[oldPage] == 200 {
			t.Errorf("fs %v: under TornOrdered512 no seed in 1..200 left page 0 mixed, %v; the image tears an overwrite per page, not per 512-byte sector", fsp, n)
		}
		if n := pages[TornOrdered]; n[newPage] == 0 || n[oldPage] == 0 {
			t.Errorf("fs %v: under TornOrdered page 0 over 200 seeds %v; want it whole new and whole old, both", fsp, n)
		}
	}
}

// TestTornProfileTable: every TornProfileMode up to tornProfileEnd has a
// row: its name round-trips through ParseTornProfile, ordered() is as
// stated, and overGrain is as stated on FSPosix, ext4, xfs and an ext4
// image. A new value with no row fails.
func TestTornProfileTable(t *testing.T) {
	type grains struct{ posix, ext4, xfs, image int64 }
	page, sec := grains{512, 4096, 4096, 4096}, grains{512, 512, 512, 512}
	rows := map[TornProfileMode]struct {
		name    string
		ordered bool
		g       grains
	}{
		TornPosix:      {"posix", false, sec},
		TornOrdered:    {"ordered", true, page},
		TornWriteback:  {"writeback", false, sec},
		TornOrdered512: {"ordered512", true, sec},
	}
	n := 0
	for m := TornPosix; m < tornProfileEnd; m++ {
		n++
		r, ok := rows[m]
		if !ok {
			t.Errorf("profile %d (%v) has no row", m, m)
			continue
		}
		if m.String() != r.name || m.ordered() != r.ordered {
			t.Errorf("%v: name %q ordered %v, want %q %v", m, m.String(), m.ordered(), r.name, r.ordered)
		}
		if p, err := ParseTornProfile(m.String()); err != nil || p != m {
			t.Errorf("%v: Parse(String()) = %v, %v", m, p, err)
		}
		grain := func(fsp FSProfile, image bool) int64 {
			fs := newFS(Mode{Torn: true, FS: fsp}, 1)
			fs.mode.TornProfile, fs.ext4Image = m, image
			return fs.overGrain()
		}
		if got := (grains{grain(FSPosix, false), grain(FSExt4, false), grain(FSXFS, false), grain(FSPosix, true)}); got != r.g {
			t.Errorf("%v: overGrain posix/ext4/xfs/image %v, want %v", m, got, r.g)
		}
	}
	if n != len(rows) {
		t.Errorf("%d profiles below tornProfileEnd, %d rows", n, len(rows))
	}
	if _, err := ParseTornProfile("ordered-512"); err == nil || !strings.Contains(err.Error(), "want posix, ordered, writeback or ordered512") {
		t.Errorf("unknown name: %v", err)
	}
}

// TestNoBareOrderedCompare: in gosim2's non-test code the name TornOrdered
// appears only where a site may name that one value: its
// declaration, a struct field's value (fsProfiles' torn), a return
// value, and inside String, ordered and overGrain (the one rule
// TornOrdered512 does not share). Any other use, a comparison or a switch
// case among them, must ask ordered(), so TornOrdered512 cannot miss a
// rule meant for both. The scan is every non-test .go file under gosim2
// (.., the module root: go test runs in disk/), outside testdata/, vendor/
// and the _ and dot directories the go tool ignores. Another package
// names it disk.TornOrdered: the selector's surroundings are judged, an
// assignment's right-hand side is a value stored like a struct field's,
// and the three methods are disk's own.
func TestNoBareOrderedCompare(t *testing.T) {
	allowFunc := map[string]bool{"String": true, "ordered": true, "overGrain": true}
	const root = ".."
	files, err := goFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	uses, outside := 0, 0 // uses of the name; files parsed outside disk/
	for _, p := range files {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(root, p))
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, p, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Dir(p) != "disk" {
			outside++
		}
		var stack []ast.Node
		ast.Inspect(f, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			defer func() { stack = append(stack, n) }()
			id, ok := n.(*ast.Ident)
			if !ok || id.Name != "TornOrdered" {
				return true
			}
			uses++
			parent := stack[len(stack)-1]
			if sel, ok := parent.(*ast.SelectorExpr); ok && sel.Sel == id { // disk.TornOrdered
				parent = stack[len(stack)-2]
			}
			for _, a := range stack {
				if fd, ok := a.(*ast.FuncDecl); ok && fd.Recv != nil && filepath.Dir(p) == "disk" && allowFunc[fd.Name.Name] {
					return true
				}
			}
			switch pn := parent.(type) {
			case *ast.ValueSpec: // the declaration
				return true
			case *ast.KeyValueExpr:
				if pn.Value == id {
					return true
				}
			case *ast.ReturnStmt:
				return true
			case *ast.AssignStmt: // a value stored: o.TornProfile = disk.TornOrdered
				if id.Pos() > pn.TokPos {
					return true
				}
			}
			t.Errorf("%s: TornOrdered used in a %T: ask TornProfileMode.ordered() (or extend the allowlist with a reason)", fset.Position(id.Pos()), parent)
			return true
		})
	}
	if uses < 4 || outside == 0 {
		t.Fatalf("only %d uses of TornOrdered found, in %d non-test files outside disk/: the scan is broken", uses, outside)
	}
}

// goFiles is every .go file under root, as slash paths relative to it,
// outside testdata/, vendor/ and the _ and dot directories the go tool
// ignores (the _overlay files are not Go).
func goFiles(root string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir():
			if p != root && (d.Name() == "testdata" || d.Name() == "vendor" || strings.HasPrefix(d.Name(), "_") || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
		case strings.HasSuffix(p, ".go"):
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	return files, err
}
