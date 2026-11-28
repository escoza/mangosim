package disk

import (
	"bytes"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
	"time"
)

func newFS(m Mode, seed uint64) *FS { return New(m, rand.New(rand.NewPCG(seed, 9))) }

func mustOpen(t *testing.T, fs *FS, p string, fl OpenFlags) *Inode {
	t.Helper()
	in, e := fs.Open(fs.Root(), p, fl)
	if e != OK {
		t.Fatalf("open %s: %v", p, e)
	}
	return in
}

var create = OpenFlags{Create: true}

// Crash drops writes that were never fsynced; fsynced data survives.
func TestCrashDropsUnsynced(t *testing.T) {
	fs := newFS(Mode{}, 1)
	f := mustOpen(t, fs, "a", create)
	fs.WriteAt(f, []byte("durable"), 0)
	fs.Fsync(f)
	fs.Fsync(fs.Root())
	fs.WriteAt(f, []byte("-volatile"), 7)
	if got := fs.Dump()["a"]; got != "durable-volatile" {
		t.Fatalf("page cache: %q", got)
	}
	fs.Crash()
	if got := fs.Dump()["a"]; got != "durable" {
		t.Fatalf("after crash: %q", got)
	}
}

// A process kill (no Crash call) keeps the page cache: nothing to test in
// the FS beyond "no call, no change"; the host decides which kind it is.

// Strict POSIX: a created+fsynced file without a directory fsync is gone
// after a crash. With FileSyncCommitsJournal it survives.
func TestNewFileNeedsDirSync(t *testing.T) {
	for _, ext4 := range []bool{false, true} {
		fs := newFS(Mode{FileSyncCommitsJournal: ext4}, 1)
		f := mustOpen(t, fs, "new", create)
		fs.WriteAt(f, []byte("x"), 0)
		fs.Fsync(f)
		fs.Crash()
		_, ok := fs.Dump()["new"]
		if ok != ext4 {
			t.Fatalf("ext4=%v: file present after crash = %v", ext4, ok)
		}
	}
}

// rename is atomic and needs a dir fsync; the classic "rename without
// fsyncing the data" gives an empty file.
func TestRenameSemantics(t *testing.T) {
	fs := newFS(Mode{}, 1)
	f := mustOpen(t, fs, "cfg", create)
	fs.WriteAt(f, []byte("old"), 0)
	fs.Fsync(f)
	fs.Fsync(fs.Root())

	tmp := mustOpen(t, fs, "cfg.tmp", create)
	fs.WriteAt(tmp, []byte("new"), 0)
	if e := fs.Rename(fs.Root(), "cfg.tmp", fs.Root(), "cfg"); e != OK {
		t.Fatal(e)
	}
	// No dir fsync: the rename is lost, old content stays.
	fs.Crash()
	if d := fs.Dump(); d["cfg"] != "old" || len(d) != 1 {
		t.Fatalf("rename without dir fsync: %v", d)
	}

	// Rename + dir fsync but no data fsync: zero-length file.
	tmp = mustOpen(t, fs, "cfg.tmp", create)
	fs.WriteAt(tmp, []byte("new"), 0)
	fs.Rename(fs.Root(), "cfg.tmp", fs.Root(), "cfg")
	fs.Fsync(fs.Root())
	fs.Crash()
	if d := fs.Dump(); d["cfg"] != "" || len(d) != 1 {
		t.Fatalf("rename with dir fsync, no data fsync: %v", d)
	}

	// Correct protocol: write, fsync file, rename, fsync dir.
	tmp = mustOpen(t, fs, "cfg.tmp", create)
	fs.WriteAt(tmp, []byte("new"), 0)
	fs.Fsync(tmp)
	fs.Rename(fs.Root(), "cfg.tmp", fs.Root(), "cfg")
	fs.Fsync(fs.Root())
	fs.Crash()
	if d := fs.Dump(); d["cfg"] != "new" || len(d) != 1 {
		t.Fatalf("correct protocol: %v", d)
	}
}

// Under Torn, a crash keeps an arbitrary subset of dirty sectors: each
// sector is all-old or all-new, never mixed inside a sector, and across
// seeds both outcomes occur.
func TestTornSectors(t *testing.T) {
	const ss = 512
	seen := map[string]bool{}
	for seed := uint64(0); seed < 64; seed++ {
		fs := newFS(Mode{Torn: true, SectorSize: ss}, seed)
		f := mustOpen(t, fs, "f", create)
		fs.WriteAt(f, bytes.Repeat([]byte{'o'}, 4*ss), 0)
		fs.Fsync(f)
		fs.Fsync(fs.Root())
		fs.WriteAt(f, bytes.Repeat([]byte{'n'}, 4*ss), 0)
		fs.Crash()
		d := fs.Dump()["f"]
		if len(d) != 4*ss {
			t.Fatalf("seed %d: size %d", seed, len(d))
		}
		pat := ""
		for s := 0; s < 4; s++ {
			sec := d[s*ss : (s+1)*ss]
			if sec != string(bytes.Repeat([]byte{sec[0]}, ss)) {
				t.Fatalf("seed %d: sector %d is mixed", seed, s)
			}
			pat += sec[:1]
		}
		seen[pat] = true
	}
	if len(seen) < 8 {
		t.Fatalf("torn patterns too few: %v", seen)
	}
	t.Logf("%d distinct sector patterns over 64 seeds", len(seen))
}

// Torn appends past the durable size may leave the new size with zero
// holes, or the old size.
func TestTornAppendSize(t *testing.T) {
	sizes := map[int]bool{}
	zeros := false
	for seed := uint64(0); seed < 32; seed++ {
		fs := newFS(Mode{Torn: true}, seed)
		f := mustOpen(t, fs, "log", create)
		fs.WriteAt(f, []byte("hdr"), 0)
		fs.Fsync(f)
		fs.Fsync(fs.Root())
		fs.WriteAt(f, bytes.Repeat([]byte{'r'}, 2000), 3)
		fs.Crash()
		d := fs.Dump()["log"]
		sizes[len(d)] = true
		if len(d) > 3 && bytes.IndexByte([]byte(d[3:]), 0) >= 0 {
			zeros = true
		}
		if d[:3] != "hdr" {
			t.Fatalf("seed %d lost durable header: %q", seed, d[:3])
		}
	}
	if !sizes[3] || !sizes[2003] || !zeros {
		t.Fatalf("sizes=%v zeros=%v", sizes, zeros)
	}
}

// Torn keeps a prefix of the namespace journal, never a later op without
// the earlier ones.
func TestTornJournalPrefix(t *testing.T) {
	outcomes := map[string]bool{}
	for seed := uint64(0); seed < 40; seed++ {
		fs := newFS(Mode{Torn: true, FileSyncCommitsJournal: false}, seed)
		for _, n := range []string{"a", "b", "c"} {
			f := mustOpen(t, fs, n, create)
			fs.WriteAt(f, []byte(n), 0)
			fs.Fsync(f)
		}
		fs.Crash()
		d := fs.Dump()
		k := ""
		for _, n := range []string{"a", "b", "c"} {
			if _, ok := d[n]; ok {
				k += n
			}
		}
		if k != "" && k != "a" && k != "ab" && k != "abc" {
			t.Fatalf("seed %d: non-prefix %q", seed, k)
		}
		outcomes[k] = true
	}
	if len(outcomes) != 4 {
		t.Fatalf("outcomes %v", outcomes)
	}
}

// Lost fsync: returns OK, data not durable.
func TestLostFsync(t *testing.T) {
	fs := newFS(Mode{LostFsyncProb: 1}, 1)
	f := mustOpen(t, fs, "a", create)
	fs.WriteAt(f, []byte("x"), 0)
	if !fs.Fsync(f) {
		t.Fatal("fsync should be reported lost")
	}
	fs.Fsync(fs.Root())
	fs.Crash()
	if len(fs.Dump()) != 0 {
		t.Fatalf("lost fsync still persisted: %v", fs.Dump())
	}
}

func TestNamespaceOps(t *testing.T) {
	fs := newFS(Mode{}, 1)
	r := fs.Root()
	if e := fs.Mkdir(r, "d"); e != OK {
		t.Fatal(e)
	}
	if e := fs.Mkdir(r, "d"); e != EEXIST {
		t.Fatal(e)
	}
	f := mustOpen(t, fs, "d/x", create)
	fs.WriteAt(f, []byte("1"), 0)
	if _, e := fs.Open(r, "d/x", OpenFlags{Create: true, Excl: true}); e != EEXIST {
		t.Fatal(e)
	}
	if e := fs.Rmdir(r, "d"); e != ENOTEMPTY {
		t.Fatal(e)
	}
	if e := fs.Rename(r, "d", r, "d/sub"); e != EINVAL {
		t.Fatalf("rename into self: %v", e)
	}
	if _, e := fs.Open(r, "nope/x", create); e != ENOENT {
		t.Fatal(e)
	}
	if e := fs.Unlink(r, "d/x"); e != OK {
		t.Fatal(e)
	}
	if e := fs.Rmdir(r, "d"); e != OK {
		t.Fatal(e)
	}
	// unlinked inode still readable through its handle
	b := make([]byte, 1)
	if n, _ := fs.ReadAt(f, b, 0); n != 1 || b[0] != '1' {
		t.Fatal("unlinked handle unreadable")
	}
	if len(fs.Dump()) != 0 {
		t.Fatal(fs.Dump())
	}
	f2 := mustOpen(t, fs, "t", create)
	fs.WriteAt(f2, []byte("hello"), 0)
	fs.Truncate(f2, 2)
	fs.WriteAt(f2, []byte("!"), 4)
	if got := fs.Dump()["t"]; got != "he\x00\x00!" {
		t.Fatalf("%q", got)
	}
}

// Same seed and same operations give the same post-crash state.
func TestCrashDeterministic(t *testing.T) {
	run := func() map[string]string {
		fs := newFS(Mode{Torn: true, LostFsyncProb: 0.3}, 77)
		for i := 0; i < 20; i++ {
			f := mustOpen(t, fs, string(rune('a'+i%5)), create)
			fs.WriteAt(f, bytes.Repeat([]byte{byte('A' + i)}, 700), int64(i*100))
			if i%3 == 0 {
				fs.Fsync(f)
			}
			if i%7 == 0 {
				fs.Fsync(fs.Root())
			}
		}
		fs.Crash()
		return fs.Dump()
	}
	a, b := run(), run()
	if !reflect.DeepEqual(a, b) {
		t.Fatal("crash not deterministic")
	}
}

// X1: injected EIO. Every op kind that can fail does so at probability 1
// with no side effect; at probability 0 nothing is injected; and a given
// seed injects the same sequence of errors.
func TestEIO(t *testing.T) {
	fs := newFS(Mode{EIOProb: 1}, 1)
	if _, e := fs.Open(fs.Root(), "a", create); e != EIO {
		t.Fatalf("create: %v", e)
	}
	if e := fs.Mkdir(fs.Root(), "d"); e != EIO {
		t.Fatalf("mkdir: %v", e)
	}
	if len(fs.Dump()) != 0 {
		t.Fatalf("failed creates left entries: %v", fs.Dump())
	}
	ok := newFS(Mode{}, 1)
	f := mustOpen(t, ok, "f", create)
	ok.WriteAt(f, []byte("data"), 0)
	ok.Fsync(f)
	ok.Fsync(ok.Root())
	ok.Crash()          // empty the page cache, so the read below reaches the device
	ok.mode.EIOProb = 1 // switch faults on for an existing file
	if n, e := ok.WriteAt(f, []byte("more"), 4); e != EIO || n != 0 {
		t.Fatalf("write: %d %v", n, e)
	}
	if got := ok.Dump()["f"]; got != "data" {
		t.Fatalf("failed write changed data: %q", got)
	}
	if _, e := ok.ReadAt(f, make([]byte, 4), 0); e != EIO {
		t.Fatalf("read: %v", e)
	}
	if e := ok.Truncate(f, 1); e != EIO {
		t.Fatalf("truncate: %v", e)
	}
	if e := ok.Unlink(ok.Root(), "f"); e != EIO {
		t.Fatalf("unlink: %v", e)
	}
	if e := ok.Rename(ok.Root(), "f", ok.Root(), "g"); e != EIO {
		t.Fatalf("rename: %v", e)
	}
	if got := ok.Dump(); len(got) != 1 || got["f"] != "data" {
		t.Fatalf("failed ops changed state: %v", got)
	}
	// A failed fsync persists nothing and leaves the data dirty.
	ok.mode.EIOProb = 0
	ok.WriteAt(f, []byte("-new"), 4)
	ok.mode.EIOProb = 1
	if _, e := ok.Sync(f); e != EIO {
		t.Fatalf("fsync: %v", e)
	}
	ok.Crash()
	if got := ok.Dump()["f"]; got != "data" {
		t.Fatalf("EIO fsync made data durable: %q", got)
	}
	if ok.Stats.EIOs != 6 {
		t.Fatalf("EIOs counted: %d", ok.Stats.EIOs)
	}
	// p=0.3: a plausible fraction fails, identically for the same seed.
	seq := func(seed uint64) (s []Errno) {
		fs := newFS(Mode{EIOProb: 0.3}, seed)
		g := mustOpenOK(fs)
		for i := 0; i < 200; i++ {
			_, e := fs.WriteAt(g, []byte("x"), int64(i))
			s = append(s, e)
		}
		return s
	}
	a, b := seq(5), seq(5)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("EIO sequence not deterministic")
	}
	n := 0
	for _, e := range a {
		if e == EIO {
			n++
		}
	}
	if n < 30 || n > 90 {
		t.Fatalf("EIO rate off: %d/200 at p=0.3", n)
	}
	if reflect.DeepEqual(a, seq(6)) {
		t.Fatal("different seeds gave the same EIO sequence")
	}
	// p=0 draws nothing from the rng: crash results are unchanged by an
	// unused fault config.
	if (Mode{}).EIOProb != 0 {
		t.Fatal("zero value must be off")
	}
}

// mustOpenOK creates a file on an fs whose faults might fire by temporarily
// disabling them.
func mustOpenOK(fs *FS) *Inode {
	m := fs.mode
	fs.mode.EIOProb, fs.mode.ENOSPCProb = 0, 0
	in, _ := fs.Open(fs.Root(), "x", create)
	fs.mode = m
	return in
}

// X1: ENOSPC applies to writes that allocate a block (landing a seeded,
// block-rounded prefix) and, on posix, to create, mkdir and rename (the
// per-profile rule is TestENOSPCNameOpsProfile); a truncate never fails with it
// (a growing one is a hole, no block); reads, fsync and unlink never fail
// with it either.
func TestENOSPC(t *testing.T) {
	fs := newFS(Mode{ENOSPCProb: 1}, 3)
	if _, e := fs.Open(fs.Root(), "a", create); e != ENOSPC {
		t.Fatalf("create: %v", e)
	}
	if e := fs.Mkdir(fs.Root(), "d"); e != ENOSPC {
		t.Fatalf("mkdir: %v", e)
	}
	g := newFS(Mode{}, 3)
	f := mustOpen(t, g, "f", create)
	g.WriteAt(f, []byte("0123456789"), 0)
	g.Fsync(f)
	g.mode.ENOSPCProb = 1
	// An append that stays in the file's last partly-filled block (block 0
	// here) allocates nothing, so it never takes ENOSPC.
	if n, e := g.WriteAt(f, bytes.Repeat([]byte("ab"), 20), g.Size(f)); n != 40 || e != OK {
		t.Fatalf("append within the last block: %d %v", n, e)
	}
	landed := map[int]bool{}
	for i := 0; i < 40; i++ {
		// 5 blocks per write, so the block-rounded prefix takes any of
		// the write's 5 boundary values.
		buf := bytes.Repeat([]byte("ab"), 10240)
		off := g.Size(f)
		n, e := g.WriteAt(f, buf, off)
		if e != ENOSPC || n >= len(buf) {
			t.Fatalf("write: n=%d e=%v", n, e)
		}
		if g.Size(f) != off+int64(n) {
			t.Fatalf("size %d after landing %d at %d", g.Size(f), n, off)
		}
		landed[n] = true
	}
	if len(landed) < 5 {
		t.Fatalf("landed prefixes not varied: %v", landed)
	}
	if e := g.Truncate(f, g.Size(f)+100); e != OK {
		t.Fatalf("growing truncate must not ENOSPC (a hole, no block): %v", e)
	}
	if e := g.Truncate(f, 1); e != OK {
		t.Fatalf("shrinking truncate must not ENOSPC: %v", e)
	}
	if _, e := g.ReadAt(f, make([]byte, 1), 0); e != OK {
		t.Fatalf("read: %v", e)
	}
	if _, e := g.Sync(f); e != OK {
		t.Fatalf("fsync: %v", e)
	}
	if e := g.Unlink(g.Root(), "f"); e != OK {
		t.Fatalf("unlink: %v", e)
	}
	// On posix (stricter than Linux) a rename can fail with ENOSPC and
	// leaves state alone; ext4 and XFS never failed one on a full disk
	// with room in the dir block (D10 spc_rename_over, spc_rename_new).
	h := newFS(Mode{}, 3)
	mustOpen(t, h, "x", create)
	h.mode.ENOSPCProb = 1
	if e := h.Rename(h.Root(), "x", h.Root(), "y"); e != ENOSPC {
		t.Fatalf("rename: %v", e)
	}
	if _, ok := h.Dump()["x"]; !ok {
		t.Fatal("failed rename moved the file")
	}
	if g.Stats.ENOSPCs == 0 || g.Stats.EIOs != 0 {
		t.Fatalf("stats %+v", g.Stats)
	}
}

// X1: fsync latency is seeded, within [lat/2, 3lat/2), scaled by a slow-disk
// factor, zero when off, and consumes no randomness when off.
func TestFsyncLatency(t *testing.T) {
	off := newFS(Mode{}, 1)
	if d := off.SyncBegin(off.Root(), 1); d != 0 {
		t.Fatalf("latency without FsyncLat: %v", d)
	}
	if d := off.SyncBegin(off.Root(), 50); d < 500*time.Microsecond || d >= 75*time.Millisecond {
		t.Fatalf("slow-disk default base: %v", d)
	}
	lat := 4 * time.Millisecond
	seq := func(seed uint64, scale int) (s []time.Duration) {
		fs := newFS(Mode{FsyncLat: lat}, seed)
		for i := 0; i < 100; i++ {
			s = append(s, fs.SyncBegin(fs.Root(), scale))
		}
		return s
	}
	a := seq(2, 1)
	if !reflect.DeepEqual(a, seq(2, 1)) || reflect.DeepEqual(a, seq(3, 1)) {
		t.Fatal("latency not a pure function of the seed")
	}
	var sum time.Duration
	for _, d := range a {
		if d < lat/2 || d >= lat*3/2 {
			t.Fatalf("latency %v outside [%v, %v)", d, lat/2, lat*3/2)
		}
		sum += d
	}
	if mean := sum / 100; mean < 3*time.Millisecond || mean > 5*time.Millisecond {
		t.Fatalf("mean latency %v, want about %v", mean, lat)
	}
	for _, d := range seq(2, 10) {
		if d < 5*lat || d >= 15*lat {
			t.Fatalf("scaled latency %v", d)
		}
	}
	// no randomness consumed when off: a crash after unused SyncBegin(1)
	// calls equals one without them.
	crash := func(calls bool) map[string]string {
		fs := newFS(Mode{Torn: true}, 77)
		for i := 0; i < 10; i++ {
			f := mustOpen(t, fs, string(rune('a'+i%3)), create)
			fs.WriteAt(f, bytes.Repeat([]byte{byte('A' + i)}, 700), int64(i*100))
			if calls {
				fs.SyncBegin(f, 1)
			}
		}
		fs.Crash()
		return fs.Dump()
	}
	if !reflect.DeepEqual(crash(true), crash(false)) {
		t.Fatal("disabled latency consumed randomness")
	}
}

// X1: enabling the new faults keeps the whole disk deterministic, including
// crashes, and a zero config leaves earlier seeds' crash results unchanged.
func TestFaultsDeterministicWithCrash(t *testing.T) {
	run := func(m Mode) (map[string]string, Stats) {
		fs := newFS(m, 99)
		for i := 0; i < 60; i++ {
			f, e := fs.Open(fs.Root(), string(rune('a'+i%5)), create)
			if e != OK {
				continue
			}
			fs.WriteAt(f, bytes.Repeat([]byte{byte('A' + i%26)}, 300), int64(i*50))
			if i%3 == 0 {
				fs.Sync(f)
			}
			if i%7 == 0 {
				fs.Sync(fs.Root())
			}
			fs.SyncBegin(f, 1)
		}
		fs.Crash()
		return fs.Dump(), fs.Stats
	}
	m := Mode{Torn: true, EIOProb: 0.1, ENOSPCProb: 0.1, FsyncLat: time.Millisecond, LostFsyncProb: 0.1}
	a, sa := run(m)
	b, sb := run(m)
	if !reflect.DeepEqual(a, b) || sa != sb {
		t.Fatal("not deterministic with all faults on")
	}
	if sa.EIOs == 0 || sa.ENOSPCs == 0 {
		t.Fatalf("faults did not fire: %+v", sa)
	}
}

// Poke (a store into a shared mapping) is a page-cache write: it is clipped
// at EOF, lost on power loss unless fsynced, and kept after an fsync.
func TestPokeIsAPageCacheWrite(t *testing.T) {
	fs := newFS(Mode{}, 1)
	f := mustOpen(t, fs, "f", OpenFlags{Create: true})
	fs.WriteAt(f, []byte("aaaaaaaa"), 0)
	fs.Fsync(f)
	fs.Fsync(fs.Root())
	if n := fs.Poke(f, []byte("bbbbbbbbbbbb"), 4); n != 4 {
		t.Fatalf("poke stored %d bytes, want 4 (clipped at EOF)", n)
	}
	if got := string(fs.Peek(f)); got != "aaaabbbb" {
		t.Fatalf("page cache %q", got)
	}
	fs.Crash()
	f, _ = fs.Lookup(fs.Root(), "f")
	if got := string(fs.Peek(f)); got != "aaaaaaaa" {
		t.Fatalf("after power loss %q, want the unsynced poke dropped", got)
	}
	fs.Poke(f, []byte("cc"), 0)
	fs.Fsync(f)
	fs.Crash()
	f, _ = fs.Lookup(fs.Root(), "f")
	if got := string(fs.Peek(f)); got != "ccaaaaaa" {
		t.Fatalf("after fsync and power loss %q", got)
	}
}

// Preloaded files are durable, draw no randomness, and their reads never
// fail even when every op would get an injected EIO.
func TestPreload(t *testing.T) {
	fs := newFS(Mode{EIOProb: 1, Torn: true}, 1)
	ref := newFS(Mode{EIOProb: 1, Torn: true}, 1)
	if e := fs.Preload("/a/b/c.txt", []byte("hello"), false); e != OK {
		t.Fatal(e)
	}
	if e := fs.Preload("/tmp", nil, true); e != OK {
		t.Fatal(e)
	}
	if fs.rng.Uint64() != ref.rng.Uint64() {
		t.Fatal("Preload consumed randomness")
	}
	in, e := fs.Lookup(fs.Root(), "a/b/c.txt")
	if e != OK {
		t.Fatalf("lookup: %v", e)
	}
	p := make([]byte, 5)
	if n, e := fs.ReadAt(in, p, 0); e != OK || string(p[:n]) != "hello" {
		t.Fatalf("read %q, %v", p[:n], e)
	}
	fs.Crash()
	if in, e = fs.Lookup(fs.Root(), "a/b/c.txt"); e != OK || string(fs.Peek(in)) != "hello" {
		t.Fatalf("after power loss: %v", e)
	}
	if d, e := fs.Lookup(fs.Root(), "tmp"); e != OK || !d.Dir {
		t.Fatalf("/tmp: %v", e)
	}
}

// A torn crash after an unsynced truncate-down keeps the new size or the old
// one. By default the old size can come back with zeroed sectors in the
// removed range (a file fsynced complete is then damaged); AtomicTruncate
// keeps the durable bytes there, as ext4 and XFS do. The random draws are
// the same in both modes, so the same seeds pick the same sizes.
func TestTornTruncateDown(t *testing.T) {
	const ss = 512
	full := bytes.Repeat([]byte{'j'}, 8*ss)
	var zeroed, oldSize, newSize int
	for seed := uint64(0); seed < 64; seed++ {
		var got [2]string
		for i, atomic := range []bool{false, true} {
			fs := newFS(Mode{Torn: true, SectorSize: ss, AtomicTruncate: atomic}, seed)
			f := mustOpen(t, fs, "journal", create)
			fs.WriteAt(f, full, 0)
			fs.Fsync(f)
			fs.Fsync(fs.Root())
			fs.Truncate(f, 0)
			fs.Crash()
			got[i] = fs.Dump()["journal"]
		}
		if len(got[0]) != len(got[1]) {
			t.Fatalf("seed %d: sizes differ between modes: %d vs %d", seed, len(got[0]), len(got[1]))
		}
		switch len(got[1]) {
		case 0:
			newSize++
		case len(full):
			oldSize++
			if got[1] != string(full) {
				t.Fatalf("seed %d: AtomicTruncate kept the old size but not the old bytes", seed)
			}
			if got[0] != string(full) {
				zeroed++
			}
		default:
			t.Fatalf("seed %d: size %d is neither old nor new", seed, len(got[1]))
		}
	}
	if newSize == 0 || oldSize == 0 || zeroed == 0 {
		t.Fatalf("new size %d, old size %d, default zeroed %d of 64 seeds", newSize, oldSize, zeroed)
	}
	t.Logf("new size %d, old size %d (default mode zeroed sectors in %d)", newSize, oldSize, zeroed)
}

// countFS is newFS on a source that counts its draws.
func countFS(m Mode, seed uint64) (*FS, *countSrc) {
	src := &countSrc{src: rand.NewPCG(seed, 9)}
	return New(m, rand.New(src)), src
}

// D10, name ops under -enospc: a drawn ENOSPC fails a create, mkdir or
// rename exactly where the profile's rule (nameOpRule) says, and is dropped
// to OK, counted nowhere, elsewhere. The coin is tossed on every one of
// them on every profile: where the op succeeds, -enospc 1 draws exactly one
// value more than -enospc 0 does for the same op on the same tree, so the
// stream of a run does not depend on the profile's rule (H1, R11).
func TestENOSPCNameOpsProfile(t *testing.T) {
	for _, p := range []FSProfile{FSPosix, FSExt4, FSXFS} {
		for i, c := range nameOps {
			t.Run(p.String()+"/"+c.name, func(t *testing.T) {
				run := func(prob float64) (*FS, Errno, int) {
					fs, src := countFS(Mode{FS: p}, 3)
					durable(t, fs, "a", "A")
					durable(t, fs, "b", "B")
					fs.mode.ENOSPCProb = prob
					d := src.n
					e := c.op(fs)
					return fs, e, src.n - d
				}
				fs, e, d1 := run(1)
				if nameOpRule[p][i] {
					if e != ENOSPC || fs.Stats.ENOSPCs != 1 {
						t.Fatalf("-fs %v -enospc 1: %s = %v, stats %+v; want ENOSPC", p, c.name, e, fs.Stats)
					}
					return
				}
				if e != OK || !c.ok(fs) || fs.Stats.ENOSPCs != 0 {
					t.Fatalf("-fs %v -enospc 1: %s = %v, stats %+v, tree %v; want ok (D10)", p, c.name, e, fs.Stats, fs.Dump())
				}
				_, e0, d0 := run(0)
				if e0 != OK || d1-d0 != 1 {
					t.Fatalf("-fs %v: %s drew %d values at -enospc 1 and %d at 0 (%v); want the ENOSPC coin tossed once", p, c.name, d1, d0, e0)
				}
			})
		}
	}
}

// D10, the landed prefix of a drawn write ENOSPC per profile: posix and
// ext4 land the draw's block-rounded prefix when it passes the allocated
// bytes (ext4 spc_extend small: 8192 of 16384); xfs lands only the bytes in
// already-allocated blocks, 0 for an append to a 1-block file and 3096 for
// 16384 at offset 1000 of a 1000-byte file (D10 xfs spc_extend,
// spc_unaligned), whatever the draw. Every profile draws the prefix all the
// same (the ENOSPC coin and IntN: 2 values on posix and xfs, where nothing
// else draws), so the stream does not move.
// TestENOSPCPrefixXFSEveryDraw: under -fs xfs a drawn ENOSPC lands
// exactly enospcPrefix(.., 0), whatever k the draw gave (#894 r1 item 4).
// Each case runs 64 seeds, so k covers small and large draws; posix,
// through the same code with its k kept, lands more than that on some
// seed of every case (the control that the seeds draw a k that matters,
// small ones included: at offset 4000 of an empty file any k in [96, 4192)
// lands 96 there).
func TestENOSPCPrefixXFSEveryDraw(t *testing.T) {
	for _, c := range []struct {
		size, off int // the file's durable size, the write's offset
	}{{0, 0}, {0, 4000}, {0, 6000}, {1000, 1000}, {1000, 2000}, {4096, 4096}} {
		more := false
		for _, p := range []FSProfile{FSXFS, FSPosix} {
			for seed := uint64(0); seed < 64; seed++ {
				fs, _ := countFS(Mode{FS: p}, seed)
				f := durable(t, fs, "c", strings.Repeat("y", c.size))
				fs.mode.ENOSPCProb = 1
				buf := bytes.Repeat([]byte{'z'}, 16384)
				want := fs.enospcPrefix(f, int64(c.off), int64(c.off+len(buf)), 0)
				n, e := fs.WriteAt(f, buf, int64(c.off))
				if e != ENOSPC {
					t.Fatalf("-fs %v size %d off %d seed %d: %v, want ENOSPC", p, c.size, c.off, seed, e)
				}
				if p == FSXFS && n != want {
					t.Fatalf("-fs xfs size %d off %d seed %d: landed %d, want enospcPrefix(.., 0) = %d", c.size, c.off, seed, n, want)
				}
				more = more || (p == FSPosix && n > want)
			}
		}
		if !more {
			t.Errorf("size %d off %d: posix never landed past enospcPrefix(.., 0) over 64 seeds: the seeds do not test the draw", c.size, c.off)
		}
	}
}

func TestENOSPCPrefixProfile(t *testing.T) {
	for _, p := range []FSProfile{FSPosix, FSExt4, FSXFS} {
		extend, unaligned := map[int]bool{}, map[int]bool{}
		for seed := uint64(0); seed < 40; seed++ {
			fs, src := countFS(Mode{FS: p}, seed)
			a := durable(t, fs, "a", string(bytes.Repeat([]byte{'x'}, 4096)))
			b := durable(t, fs, "b", string(bytes.Repeat([]byte{'y'}, 1000)))
			fs.mode.ENOSPCProb = 1
			buf := bytes.Repeat([]byte{'z'}, 16384)
			d := src.n
			n, e := fs.WriteAt(a, buf, 4096)
			if dn := src.n - d; (p != FSExt4 && dn != 2) || dn < 2 {
				t.Fatalf("-fs %v seed %d: the append drew %d values, want the coin and the prefix", p, seed, dn)
			}
			if e != ENOSPC || n%4096 != 0 || n >= len(buf) || fs.Size(a) != 4096+int64(n) {
				t.Fatalf("-fs %v seed %d: append landed %d (%v), size %d", p, seed, n, e, fs.Size(a))
			}
			extend[n] = true
			n, e = fs.WriteAt(b, buf, 1000)
			if e != ENOSPC || n < 3096 || (n != 3096 && (1000+n)%4096 != 0) || n >= len(buf) {
				t.Fatalf("-fs %v seed %d: unaligned write landed %d (%v)", p, seed, n, e)
			}
			unaligned[n] = true
		}
		if p == FSXFS {
			if len(extend) != 1 || !extend[0] || len(unaligned) != 1 || !unaligned[3096] {
				t.Errorf("-fs xfs landed %v and %v, want only 0 and 3096 (D10 xfs)", extend, unaligned)
			}
			continue
		}
		if len(extend) < 3 || len(unaligned) < 2 {
			t.Errorf("-fs %v: landed prefixes not drawn: %v and %v", p, extend, unaligned)
		}
	}
}
