package disk

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

// The commit floor (Inode.floorSize, commitFloor; row D16): on ext4 an unsynced append
// that ends in the durable end's already-mapped block has its size raised
// at write time, so a later journal commit that real ext4 performs makes
// the size durable before the data. A crash that does not tear the file
// then leaves the durable bytes followed by zeros up to
// C = min(s+n, s rounded up to the page): the pageend fixture's arm g at
// mark end, 21 of 21 cells on kernels 6.1.190, 6.18.60 and 7.2.15
// (TestFixtureArmGEnd in probes/linux/disk/pageend). xfs never does this,
// and posix commits nothing.

// floorArm is what runs after the append to a, before the crash.
type floorArm int

const (
	floorNone         floorArm = iota // nothing
	floorNewFile                      // a new file created, written and fsynced: carries, pulls a in
	floorCleanFile                    // the fsync of the clean, durable file c: no commit on Linux (D21), pulls a in
	floorRewrite                      // c rewritten in place, then fsynced: the lax side, no carry, pulls a in
	floorCleanRoot                    // the fsync of the clean root: no carry, no pull
	floorRootCreate                   // a new empty file e created, then the root's fsync: carries, no pull
	floorPeriodic                     // nothing; the crash comes after the 5.1 s commit the append armed
	floorBAppendClean                 // b appended in its block, the clean c fsynced, then b's fsync: carries
	floorBTrunc0                      // b truncated to 0 and fsynced: carries (sizePending)
	floorNewEmpty                     // a new empty file e created and fsynced: carries (its opLink)
	floorTruncRewrite                 // b truncated to 0, rewritten to its durable size, fsynced: carries (sizePending)
	floorNewDir                       // a new directory made and fsynced: carries (its opLink)
	floorRenameIn                     // x renamed from the root into the durable directory d, then d's fsync: carries (dir2)
	floorBCarried                     // b appended and carried by a periodic commit before a's append, then b's fsync: no carry
)

var floorArmNames = [...]string{"none", "new file fsync", "clean file fsync", "rewrite fsync", "clean root fsync",
	"root fsync after a create", "periodic commit", "b appended, clean c fsync, b fsync", "b truncated to 0 and fsynced",
	"new empty file fsync", "b truncated and rewritten, fsynced", "new directory fsync", "rename into d, d fsync",
	"b carried by the periodic commit, b fsync"}

func (a floorArm) String() string { return floorArmNames[a] }

// carries is whether the arm's last commit is one real ext4 performs
// and that carries a's size: the plan's carry table.
func (a floorArm) carries() bool {
	switch a {
	case floorNewFile, floorRootCreate, floorPeriodic, floorBAppendClean, floorBTrunc0, floorNewEmpty, floorTruncRewrite, floorNewDir, floorRenameIn:
		return true
	}
	return false
}

// pulls is whether the arm has a file fsync after the append, so a is in
// flight by rule 3 for 4 s on ext4 (pullLoose).
func (a floorArm) pulls() bool {
	switch a {
	case floorNewFile, floorCleanFile, floorRewrite, floorBAppendClean, floorBTrunc0, floorNewEmpty, floorTruncRewrite, floorBCarried:
		return true
	}
	return false
}

// floorCrash is the crash entry point.
type floorCrash int

const (
	crashTorn  floorCrash = iota // FS.Crash on a disk with Mode.Torn
	crashPlain                   // FS.Crash on a disk without it
	crashImage                   // FS.CrashImage of a disk without it, then the copy's Crash
)

var floorCrashNames = [...]string{"torn", "plain", "image"}

func (c floorCrash) String() string { return floorCrashNames[c] }

// periodicAt is when the floorPeriodic crash comes, after the append: past
// ext4's 5.1 s commit, before the 5 s early writeback's flight ends.
const periodicAt = 5200 * time.Millisecond

// floorRun builds a cell on a fresh disk of profile fsp: a durable at s
// bytes, a clean durable c (2 bytes), b (1000 bytes), x and the directory
// d, every name durable; then the append of n bytes to a at s, the arm,
// and a crash of kind ck after (from the append; for floorPeriodic from
// periodicAt). It returns a's state (pageEndState) and ok false when the
// seed is skipped: a's own writeback is in flight by rule 1 at the crash
// (a.wbAt within fsProfile.flight of it) or has landed by then. The skip
// reads a.wbAt, not FS.inFlight, so a wrong inFlight cannot hide a seed.
func floorRun(t *testing.T, fsp FSProfile, ck floorCrash, seed uint64, s, n int64, arm floorArm, after time.Duration) (string, bool) {
	t.Helper()
	now := new(int64)
	fs := newFS(Mode{Torn: ck == crashTorn, FS: fsp, FsyncLat: time.Millisecond}, seed)
	fs.Clock = func() int64 { return *now }
	*now = 100 * sec
	all := pageEndData(s + n)
	a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
	c := mustOpen(t, fs, "c", OpenFlags{Create: true, Write: true})
	b := mustOpen(t, fs, "b", OpenFlags{Create: true, Write: true})
	x := mustOpen(t, fs, "x", OpenFlags{Create: true, Write: true})
	if e := fs.Mkdir(fs.Root(), "d"); e != OK {
		t.Fatal(e)
	}
	d := mustOpen(t, fs, "d", OpenFlags{Directory: true})
	fs.WriteAt(a, all[:s], 0)
	fs.WriteAt(c, []byte("cc"), 0)
	fs.WriteAt(b, pageEndData(1000), 0)
	for _, in := range []*Inode{a, c, b, x, d, fs.Root()} {
		if _, e := fs.Sync(in); e != OK {
			t.Fatal(e)
		}
	}
	if arm == floorBCarried {
		fs.WriteAt(b, pageEndData(1500)[1000:], 1000) // in b's block: arms the periodic commit
		*now += int64(periodicAt)
		fs.tick() // the periodic commit lands and carries b's size
		if len(b.dur) < len(b.data) && b.floorSize != int64(len(b.data)) {
			t.Fatalf("seed %d: setup: the periodic commit left b's floorSize %d, want %d", seed, b.floorSize, len(b.data))
		}
	}
	fs.WriteAt(a, all[s:], s)
	at := *now
	switch arm {
	case floorNewFile:
		fsyncOther(t, fs, "g")
	case floorCleanFile:
		fs.Sync(c)
	case floorRewrite:
		fs.WriteAt(c, []byte("dd"), 0)
		fs.Sync(c)
	case floorCleanRoot:
		fs.Sync(fs.Root())
	case floorRootCreate:
		mustOpen(t, fs, "e", OpenFlags{Create: true, Write: true})
		fs.Sync(fs.Root())
	case floorPeriodic:
		if fsp == FSExt4 && fs.commitAt == 0 {
			t.Fatalf("seed %d: setup: the append armed no periodic commit", seed)
		}
		after += periodicAt
	case floorBAppendClean:
		fs.WriteAt(b, pageEndData(1500)[1000:], 1000)
		fs.Sync(c)
		fs.Sync(b)
	case floorBTrunc0:
		fs.Truncate(b, 0)
		fs.Sync(b)
	case floorNewEmpty:
		fs.Sync(mustOpen(t, fs, "e", OpenFlags{Create: true, Write: true}))
	case floorTruncRewrite:
		fs.Truncate(b, 0)
		fs.WriteAt(b, pageEndData(1000), 0)
		fs.Sync(b)
	case floorNewDir:
		if e := fs.Mkdir(fs.Root(), "nd"); e != OK {
			t.Fatal(e)
		}
		fs.Sync(mustOpen(t, fs, "nd", OpenFlags{Directory: true}))
	case floorRenameIn:
		if e := fs.Rename(fs.Root(), "x", d, "y"); e != OK {
			t.Fatal(e)
		}
		fs.Sync(d)
	case floorBCarried:
		fs.Sync(b)
	}
	crashAt := at + int64(after)
	if a.wbAt != 0 && a.wbAt-crashAt <= int64(fsProfiles[fsp].flight) || len(a.data) == len(a.dur) {
		return "", false
	}
	live := append([]byte(nil), a.data...)
	*now = crashAt
	got := floorCrashOf(fs, ck, seed, crashAt, "a")
	name, ok := pageEndState(got, live, s)
	switch {
	case !ok && fsp == FSPosix && ck != crashPlain:
		name = "other" // a posix tear keeps any sectors (flight 0: always in flight)
	case !ok:
		t.Fatalf("%v %v %s seed %d: size %d is neither a prefix of the data nor the durable bytes then zeros", fsp, ck, arm, seed, len(got))
	}
	return name, true
}

// floorCrashOf crashes fs by kind ck at now and returns file name's content.
func floorCrashOf(fs *FS, ck floorCrash, seed uint64, now int64, name string) []byte {
	if ck == crashImage {
		cp, _ := fs.CrashImage(rand.New(rand.NewPCG(seed, 3)), now)
		cp.Crash()
		return []byte(cp.Dump()[name])
	}
	fs.Crash()
	return []byte(fs.Dump()[name])
}

// floorSeeds is the seeds each cell runs.
const floorSeeds = 200

// floorStates runs a cell over floorSeeds seeds and returns how many
// crashes left each state, failing when fewer than minRuns seeds were judged.
func floorStates(t *testing.T, fsp FSProfile, ck floorCrash, s, n int64, arm floorArm, after time.Duration, minRuns int) map[string]int {
	t.Helper()
	seen := map[string]int{}
	runs := 0
	for seed := uint64(0); seed < floorSeeds; seed++ {
		if name, ok := floorRun(t, fsp, ck, seed, s, n, arm, after); ok {
			seen[name]++
			runs++
		}
	}
	if runs < minRuns {
		t.Fatalf("%v %v %d+%d %s at %v: %d of %d seeds judged, want at least %d", fsp, ck, s, n, arm, after, runs, floorSeeds, minRuns)
	}
	return seen
}

// floorC is the committed size of the cell, min(s+n, s rounded up to the page).
func floorC(s, n int64) int64 { return min(s+n, (s+4095)/4096*4096) }

// wantDraws fails unless every state seen is allowed and old (st(s)) is
// among them: a tear's draws keep old (tearOrdered never reads the floor).
func wantDraws(t *testing.T, what string, seen map[string]int, s int64, allowed func(string) bool) {
	t.Helper()
	if seen[st(s)] == 0 {
		t.Errorf("%s: old (%d) never reached; seen %v", what, s, seen)
	}
	for k := range seen {
		if !allowed(k) {
			t.Errorf("%s: state %s reached, outside the tear's states; seen %v", what, k, seen)
		}
	}
}

// posixTear is a posix tear's state: any (FSPosix has flight 0 and tears
// every unsynced sector by its own draws; 2x does not change it).
func posixTear(string) bool { return true }

const (
	floorInside = time.Second                     // inside rule 3's 4 s flight
	floorAfter  = 4*time.Second + time.Nanosecond // just past it
)

// Acceptance 1: after a new file's fsync and a power loss past the 4 s
// flight, ext4 leaves {Cz} (old where the durable size is page-aligned),
// xfs {old}; posix {old} on a plain crash and its own tear on a torn one.
// The edge: at exactly 4 s the file is out of flight (inFlight's >), so
// {Cz}; 1 ns before it is torn and old is among its draws.
func TestCommitFloorOtherFsync(t *testing.T) {
	cells := append([][2]int64{{3000, 1096}, {57344, 6000}, {53300, 3000}}, pageEndCells...)
	for _, c := range cells {
		s, n := c[0], c[1]
		for _, ck := range []floorCrash{crashTorn, crashPlain} {
			what := fmt.Sprintf("%d+%d %v", s, n, ck)
			want := st(s)
			if floorC(s, n) > s {
				want = zt(floorC(s, n))
			}
			wantStates(t, "ext4 "+what, floorStates(t, FSExt4, ck, s, n, floorNewFile, floorAfter, 100), want)
			wantStates(t, "xfs "+what, floorStates(t, FSXFS, ck, s, n, floorNewFile, floorAfter, 100), st(s))
			if ck == crashPlain {
				wantStates(t, "posix "+what, floorStates(t, FSPosix, ck, s, n, floorNewFile, floorAfter, 100), st(s))
			} else {
				wantDraws(t, "posix "+what, floorStates(t, FSPosix, ck, s, n, floorNewFile, floorAfter, 100), s, posixTear)
			}
		}
	}
	wantStates(t, "ext4 3000+1096 torn at exactly 4 s", floorStates(t, FSExt4, crashTorn, 3000, 1096, floorNewFile, 4*time.Second, 100), zt(4096))
	wantDraws(t, "ext4 3000+1096 torn 1 ns before 4 s", floorStates(t, FSExt4, crashTorn, 3000, 1096, floorNewFile, 4*time.Second-time.Nanosecond, 100),
		3000, func(k string) bool { return k == st(3000) || k == zt(4096) || k == st(4096) })
}

// TestCommitFloorCarries: the floor rides only on a commit real ext4
// performs (syncCarries, the periodic commit). Each arm on 3000+1096 (C is
// 4096) under a plain crash inside the 4 s flight and a torn crash past it:
// {Cz} where the arm carries, {old} where it does not (a clean file's or
// the clean root's fsync, row D21; an in-place rewrite, the lax side; b's
// fsync whose size a periodic commit already carried).
func TestCommitFloorCarries(t *testing.T) {
	for arm := floorNone; arm <= floorBCarried; arm++ {
		want := st(3000)
		if arm.carries() {
			want = zt(4096)
		}
		wantStates(t, fmt.Sprintf("plain %s", arm), floorStates(t, FSExt4, crashPlain, 3000, 1096, arm, floorInside, 60), want)
		wantStates(t, fmt.Sprintf("torn past 4 s %s", arm), floorStates(t, FSExt4, crashTorn, 3000, 1096, arm, floorAfter, 60), want)
	}
}

// TestCommitFloorMatrix: the plan's state matrix over every profile, every
// crash entry point and the arms that differ in carry and pull, inside the
// 4 s flight and past it, on 3000+1096. Fail closed: every cell has a want.
func TestCommitFloorMatrix(t *testing.T) {
	const s, n = 3000, 1096
	arms := []floorArm{floorNone, floorNewFile, floorCleanFile, floorRewrite, floorCleanRoot, floorRootCreate, floorPeriodic}
	for p := range FSProfile(len(fsProfiles)) {
		for _, ck := range []floorCrash{crashTorn, crashPlain, crashImage} {
			for _, arm := range arms {
				for _, after := range []time.Duration{floorInside, floorAfter} {
					if arm == floorPeriodic && after == floorAfter {
						continue // one time: periodicAt
					}
					what := fmt.Sprintf("%v %v %s at %v", p, ck, arm, after)
					seen := floorStates(t, p, ck, s, n, arm, after, 60)
					switch p {
					case FSExt4:
						switch {
						case ck != crashPlain && arm.pulls() && after == floorInside:
							wantDraws(t, what, seen, s, func(k string) bool { return k == st(s) || k == zt(4096) || k == st(4096) })
						case arm.carries():
							wantStates(t, what, seen, zt(4096))
						default:
							wantStates(t, what, seen, st(s))
						}
					case FSXFS:
						wantStates(t, what, seen, st(s))
					case FSPosix:
						if ck == crashPlain {
							wantStates(t, what, seen, st(s))
						} else {
							wantDraws(t, what, seen, s, posixTear)
						}
					default:
						t.Errorf("%s: profile %v has no row in the matrix", what, p)
					}
				}
			}
		}
	}
}

// floorPlain is a plain ext4 disk at 100 s for the guard tests.
func floorPlain(seed uint64) (*FS, *int64) {
	now := new(int64)
	fs := newFS(Mode{FS: FSExt4, FsyncLat: time.Millisecond}, seed)
	fs.Clock = func() int64 { return *now }
	*now = 100 * sec
	return fs, now
}

// Guard 1, holes: a durable end whose block holds no durably written byte
// gets no floor (a sparse block from a growing truncate, also after a power
// loss forgot the hole; an unwritten extent from fallocate), one written
// byte at the block's start is enough; a floor stops at a hole that runs
// to or past it, a hole ending exactly at the floor included. Plain crash
// 1 s after a new file's fsync.
func TestCommitFloorHoles(t *testing.T) {
	data := pageEndData(6000)
	cells := []struct {
		name  string
		prep  func(fs *FS, a *Inode) // before a's fsync
		write [2]int64               // the unsynced write [from, to)
		s     int64                  // a's durable size
		want  string
		crash bool // a power loss after a's fsync, before the append
	}{
		{"truncate-up over an unwritten block", func(fs *FS, a *Inode) { fs.Truncate(a, 3000) }, [2]int64{3000, 4096}, 3000, st(3000), false},
		{"[0,100), truncate to 3000, append", func(fs *FS, a *Inode) { fs.WriteAt(a, data[:100], 0); fs.Truncate(a, 3000) }, [2]int64{3000, 4096}, 3000, zt(4096), false},
		{"[0,3000), write [3500,3600)", func(fs *FS, a *Inode) { fs.WriteAt(a, data[:3000], 0) }, [2]int64{3500, 3600}, 3000, zt(3600), false},
		{"[0,3000), write [5000,6000)", func(fs *FS, a *Inode) { fs.WriteAt(a, data[:3000], 0) }, [2]int64{5000, 6000}, 3000, st(3000), false},
		{"[0,3000), write [4096,5000): the hole ends at the floor", func(fs *FS, a *Inode) { fs.WriteAt(a, data[:3000], 0) }, [2]int64{4096, 5000}, 3000, st(3000), false},
		{"byte 0, truncate to 3000, append", func(fs *FS, a *Inode) { fs.WriteAt(a, data[:1], 0); fs.Truncate(a, 3000) }, [2]int64{3000, 4096}, 3000, zt(4096), false},
		{"truncate-up, power loss, append", func(fs *FS, a *Inode) { fs.Truncate(a, 3000) }, [2]int64{3000, 4096}, 3000, st(3000), true},
		{"[0,100), truncate to 3000, power loss, append", func(fs *FS, a *Inode) { fs.WriteAt(a, data[:100], 0); fs.Truncate(a, 3000) }, [2]int64{3000, 4096}, 3000, zt(4096), true},
		{"fallocate [0,3000), append", func(fs *FS, a *Inode) { fs.Allocate(a, 0, 3000) }, [2]int64{3000, 4096}, 3000, st(3000), false},
		{"fallocate [0,3000), power loss, append", func(fs *FS, a *Inode) { fs.Allocate(a, 0, 3000) }, [2]int64{3000, 4096}, 3000, st(3000), true},
		{"fallocate [0,3000), write [2000,2100), append", func(fs *FS, a *Inode) { fs.Allocate(a, 0, 3000); fs.WriteAt(a, data[2000:2100], 2000) }, [2]int64{3000, 4096}, 3000, zt(4096), false},
	}
	for _, c := range cells {
		seen := map[string]int{}
		for seed := uint64(0); seed < 50; seed++ {
			fs, now := floorPlain(seed)
			a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
			c.prep(fs, a)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			if c.crash {
				*now += int64(time.Second)
				fs.Crash()
				a = mustOpen(t, fs, "a", OpenFlags{Write: true})
			}
			fs.WriteAt(a, data[c.write[0]:c.write[1]], c.write[0])
			fsyncOther(t, fs, "g")
			live := append([]byte(nil), a.data...)
			*now += int64(time.Second)
			fs.Crash()
			name, ok := pageEndState([]byte(fs.Dump()["a"]), live, c.s)
			if !ok {
				t.Fatalf("%s seed %d: size %d is neither a prefix nor the durable bytes then zeros", c.name, seed, len(fs.Dump()["a"]))
			}
			seen[name]++
		}
		wantStates(t, c.name, seen, c.want)
	}
}

// Guard 2, the map window: a crossing append (57341+6000) whose early
// landing waits for its map commit (Inode.wbMap) gets no floor from a
// commit that does not pull it in (the root's fsync after a create), before
// the flusher wakeup (wbSnap nil) and after it; the other seeds get {Cz}.
// Another file's fsync pulls the file in and ends the window: {Cz} on every
// seed. Plain crashes.
func TestCommitFloorMapWindow(t *testing.T) {
	const s, n = 57341, 6000
	all := pageEndData(s + n)
	for _, phase := range []string{"before the wakeup", "after the wakeup", "pulled in"} {
		mapped, other := map[string]int{}, map[string]int{}
		for seed := uint64(0); seed < floorSeeds; seed++ {
			fs, now := floorPlain(seed)
			a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
			fs.WriteAt(a, all[:s], 0)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			fs.WriteAt(a, all[s:], s)
			at := *now
			mustOpen(t, fs, "e", OpenFlags{Create: true, Write: true})
			fs.Sync(fs.Root())
			crash := at + int64(time.Second)
			switch phase {
			case "after the wakeup":
				crash = at + int64(5050*time.Millisecond) // the wakeup at 5 s + 1 ns, before the 5.1 s commit
			case "pulled in":
				fsyncOther(t, fs, "g")
			}
			*now = crash
			fs.tick()
			inWindow := a.wbMap
			if inWindow && phase != "pulled in" && (a.wbSnap == nil) != (phase == "before the wakeup") {
				t.Fatalf("seed %d %s: wbSnap %v", seed, phase, a.wbSnap != nil)
			}
			live := append([]byte(nil), a.data...)
			fs.Crash()
			name, ok := pageEndState([]byte(fs.Dump()["a"]), live, s)
			if !ok {
				t.Fatalf("seed %d %s: size %d is neither a prefix nor the durable bytes then zeros", seed, phase, len(fs.Dump()["a"]))
			}
			if inWindow {
				mapped[name]++
			} else {
				other[name]++
			}
		}
		if len(mapped) == 0 || len(other) == 0 {
			t.Fatalf("%s: seeds in the map window %v, others %v: want both", phase, mapped, other)
		}
		want := st(s)
		if phase == "pulled in" {
			want = zt(57344)
		}
		wantStates(t, phase+", in the map window", mapped, want)
		wantStates(t, phase+", not in it", other, zt(57344))
	}
}

// Nothing is carried without a commit after the write: an append with no
// commit, or with a commit only before it, is {old}; a second append after
// the carrying commit leaves the size that commit carried (3500), not the
// page end, with zeros. Plain crashes 1 s after the last call.
func TestCommitFloorNoCommit(t *testing.T) {
	data := pageEndData(6000)
	for _, before := range []bool{false, true} {
		seen := map[string]int{}
		for seed := uint64(0); seed < 50; seed++ {
			fs, now := floorPlain(seed)
			a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
			fs.WriteAt(a, data[:3000], 0)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			if before {
				fsyncOther(t, fs, "g")
			}
			fs.WriteAt(a, data[3000:4096], 3000)
			live := append([]byte(nil), a.data...)
			*now += int64(time.Second)
			fs.Crash()
			name, _ := pageEndState([]byte(fs.Dump()["a"]), live, 3000)
			seen[name]++
		}
		wantStates(t, fmt.Sprintf("no commit after the append (one before it: %v)", before), seen, st(3000))
	}
}

func TestCommitFloorWriteAfterCommit(t *testing.T) {
	data := pageEndData(6000)
	seen := map[string]int{}
	for seed := uint64(0); seed < 50; seed++ {
		fs, now := floorPlain(seed)
		a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
		fs.WriteAt(a, data[:3000], 0)
		fs.Fsync(a)
		fs.Fsync(fs.Root())
		fs.WriteAt(a, data[3000:3500], 3000)
		fsyncOther(t, fs, "g")
		fs.WriteAt(a, data[3500:6000], 3500)
		live := append([]byte(nil), a.data...)
		*now += int64(time.Second)
		fs.Crash()
		name, _ := pageEndState([]byte(fs.Dump()["a"]), live, 3000)
		seen[name]++
	}
	wantStates(t, "a second append after the carrying commit", seen, zt(3500))
}

// One row per clear site whose missing clear changes the outcome: Crash's
// (a first crash inside the map window floors nothing, a second one with
// no commit since is old) and truncate's (carried at 4096, then a shrink to
// 100 that a commit makes durable: 100). persistFile's clear is
// equivalent by outcome (after an own fsync the durable size is at or past
// the mark); TestPageEndMarksCleared checks the field.
func TestCommitFloorClears(t *testing.T) {
	const s, n = 57341, 6000
	all := pageEndData(s + n)
	judged := 0
	for seed := uint64(0); seed < 50; seed++ {
		fs, now := floorPlain(seed)
		a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
		fs.WriteAt(a, all[:s], 0)
		fs.Fsync(a)
		fs.Fsync(fs.Root())
		fs.WriteAt(a, all[s:], s)
		mustOpen(t, fs, "e", OpenFlags{Create: true, Write: true})
		fs.Sync(fs.Root())
		if !a.wbMap || a.floorSize != 57344 {
			continue // not in the map window, or nothing carried
		}
		judged++
		*now += int64(time.Second)
		fs.Crash()
		if got := len(fs.Dump()["a"]); got != s {
			t.Fatalf("seed %d: first crash, in the map window: size %d, want %d", seed, got, s)
		}
		*now += int64(time.Second)
		fs.Crash()
		if got := len(fs.Dump()["a"]); got != s {
			t.Errorf("seed %d: second crash, no commit since the first: size %d, want %d (Crash clears floorSize)", seed, got, s)
		}
	}
	if judged == 0 {
		t.Fatal("no seed had the crossing append in its map window with a carried size")
	}
	for seed := uint64(0); seed < 20; seed++ {
		fs, now := floorPlain(seed)
		a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
		fs.WriteAt(a, all[:3000], 0)
		fs.Fsync(a)
		fs.Fsync(fs.Root())
		fs.WriteAt(a, all[3000:4096], 3000)
		fsyncOther(t, fs, "g")
		if a.floorSize != 4096 {
			t.Fatalf("seed %d: setup: floorSize %d, want 4096", seed, a.floorSize)
		}
		fs.Truncate(a, 100)
		fsyncOther(t, fs, "h") // commits the shrink: a is durable at 100
		*now += int64(time.Second)
		fs.Crash()
		if got := fs.Dump()["a"]; got != string(all[:100]) {
			t.Errorf("seed %d: after a committed shrink to 100: size %d (zeros from %d), want the 100 written bytes (truncate clears floorSize)",
				seed, len(got), strings.IndexByte(got, 0))
		}
	}
}

// H1: the floor draws nothing. The stream after a crash, and the crash
// report, are the same with the floor and with floorSize cleared just
// before the crash, on every profile; on ext4 the floor did change a's
// state on some seed.
func TestCommitFloorNoDraw(t *testing.T) {
	const s, n = 3000, 1096
	for p := range FSProfile(len(fsProfiles)) {
		changed := 0
		for seed := uint64(0); seed < 50; seed++ {
			var next [2]uint64
			var rep [2]string
			var got [2]string
			for i, clear := range []bool{false, true} {
				fs, now := tornFS(p, seed, time.Millisecond)
				*now = 100 * sec
				all := pageEndData(s + n)
				a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
				fs.WriteAt(a, all[:s], 0)
				fs.Fsync(a)
				fs.Fsync(fs.Root())
				fs.WriteAt(a, all[s:], s)
				fsyncOther(t, fs, "g")
				*now += int64(floorAfter)
				if clear {
					a.floorSize = 0
				}
				rep[i] = fs.Crash().String()
				next[i] = fs.rng.Uint64()
				got[i] = fs.Dump()["a"]
			}
			if next[0] != next[1] || rep[0] != rep[1] {
				t.Errorf("%v seed %d: with the floor next draw %d, report %q; without %d, %q", p, seed, next[0], rep[0], next[1], rep[1])
			}
			if got[0] != got[1] {
				changed++
			}
		}
		if p == FSExt4 && changed == 0 {
			t.Errorf("ext4: the floor changed a's state on no seed (the test is vacuous)")
		}
	}
}

// syncCarries' journal walk finds the carrying op wherever it sits: a
// directory d's fsync carries when one op of a three-op journal names d
// (a create in d, op.dir; a rename into d, op.dir2), at the first, middle
// and last position, the other two ops creates in the root; with no op
// naming d it does not. a is 3000+1096 (C is 4096); plain crash 1 s later.
func TestCommitFloorJournalPositions(t *testing.T) {
	data := pageEndData(4096)
	for _, kind := range []string{"create in d", "rename into d", "none"} {
		for pos := range 3 {
			if kind == "none" && pos > 0 {
				continue
			}
			fs, now := floorPlain(1)
			a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
			mustOpen(t, fs, "x", OpenFlags{Create: true, Write: true})
			if e := fs.Mkdir(fs.Root(), "d"); e != OK {
				t.Fatal(e)
			}
			d := mustOpen(t, fs, "d", OpenFlags{Directory: true})
			fs.WriteAt(a, data[:3000], 0)
			fs.Fsync(a)
			fs.Fsync(d)
			fs.Fsync(fs.Root())
			fs.WriteAt(a, data[3000:], 3000)
			for i := range 3 {
				switch {
				case i != pos || kind == "none":
					mustOpen(t, fs, fmt.Sprintf("r%d", i), OpenFlags{Create: true, Write: true})
				case kind == "create in d":
					mustOpen(t, fs, "d/f", OpenFlags{Create: true, Write: true})
				default:
					if e := fs.Rename(fs.Root(), "x", d, "y"); e != OK {
						t.Fatal(e)
					}
				}
			}
			if len(fs.journal) != 3 {
				t.Fatalf("%s at %d: journal has %d ops, want 3", kind, pos, len(fs.journal))
			}
			fs.Sync(d)
			live := append([]byte(nil), a.data...)
			*now += int64(time.Second)
			fs.Crash()
			got, _ := pageEndState([]byte(fs.Dump()["a"]), live, 3000)
			want := zt(4096)
			if kind == "none" {
				want = st(3000)
			}
			if got != want {
				t.Errorf("%s, the carrying op at position %d of 3: a is %s, want %s", kind, pos, got, want)
			}
		}
	}
}

// Inode.wDur, the durably written end, across a power loss and a shrink:
// an unsynced write lost at a power loss does not count once a later fsync
// persists the file (truncate-up, write [0,100) unsynced, crash, a's fsync,
// append: old); a shrink cuts it, so a growing truncate past the cut leaves
// the new end's block unwritten ([0,5000) fsynced, shrink to 100, grow to
// 4500, fsync, append to 6000: old). Plain crash 1 s after a new file's fsync.
func TestCommitFloorWrittenEnd(t *testing.T) {
	data := pageEndData(6000)
	for _, c := range []struct {
		name string
		prep func(fs *FS, now *int64) *Inode // returns a, durable, with no write pending
		s, e int64                           // a's durable size; the append's end
	}{
		{"unsynced write lost at a power loss", func(fs *FS, now *int64) *Inode {
			a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
			fs.Truncate(a, 3000)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			fs.WriteAt(a, data[:100], 0)
			*now += int64(time.Second)
			fs.Crash()
			a = mustOpen(t, fs, "a", OpenFlags{Write: true})
			fs.Fsync(a)
			return a
		}, 3000, 4096},
		{"shrink, then grow past the cut", func(fs *FS, now *int64) *Inode {
			a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
			fs.WriteAt(a, data[:5000], 0)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			fs.Truncate(a, 100)
			fs.Truncate(a, 4500)
			fs.Fsync(a)
			return a
		}, 4500, 6000},
	} {
		seen := map[string]int{}
		for seed := uint64(0); seed < 20; seed++ {
			fs, now := floorPlain(seed)
			a := c.prep(fs, now)
			if int64(len(a.dur)) != c.s {
				t.Fatalf("%s seed %d: setup: durable size %d, want %d", c.name, seed, len(a.dur), c.s)
			}
			fs.WriteAt(a, data[c.s:c.e], c.s)
			fsyncOther(t, fs, "g")
			live := append([]byte(nil), a.data...)
			*now += int64(time.Second)
			fs.Crash()
			got := []byte(fs.Dump()["a"])
			name, ok := pageEndState(got, live, c.s)
			if !ok {
				name = fmt.Sprintf("other(%d)", len(got))
			}
			seen[name]++
		}
		wantStates(t, c.name, seen, st(c.s))
	}
}
