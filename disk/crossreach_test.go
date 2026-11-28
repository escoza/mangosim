package disk

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/trace"
)

// reachSeeds is how many crashes without a pick make each state's set of
// reachable outcomes. Every state below tears each file with at most 5
// binary coins (or one k draw over at most 5 values, plus the sizeAhead
// coin) over a journal of at most 2 ops, so every outcome of a file has a
// probability of at least 2^-6 per crash, and one of them is missed in
// reachSeeds crashes with a probability under (1-2^-6)^1000 < 2e-7. The
// seeds are fixed, so a miss would fail every run, never intermittently.
const reachSeeds = 1000

// reachClone is base cloned onto a stream of seed's own, on base's clock.
func reachClone(base *FS, seed uint64) *FS {
	c, _ := base.Clone(rand.New(rand.NewPCG(seed, 7)))
	c.Clock = base.Clock
	return c
}

// reachOutcome is file name's state after a crash: absent, or its bytes.
func reachOutcome(fs *FS, name string) string {
	if v, ok := fs.Dump()[name]; ok {
		return strconv.Quote(v)
	}
	return "absent"
}

// reachAgree counts the offsets at which outcome out (reachOutcome) holds
// the byte of want; -1 for an absent file.
func reachAgree(out string, want []byte) int {
	v, err := strconv.Unquote(out)
	if err != nil {
		return -1
	}
	n := 0
	for i := 0; i < len(v) && i < len(want); i++ {
		if v[i] == want[i] {
			n++
		}
	}
	return n
}

// reachSet is every outcome of each named file over reachSeeds crashes of
// clones of base, without a pick.
func reachSet(base *FS, names ...string) map[string]map[string]bool {
	set := map[string]map[string]bool{}
	for _, n := range names {
		set[n] = map[string]bool{}
	}
	for seed := uint64(0); seed < reachSeeds; seed++ {
		c := reachClone(base, seed)
		c.Crash()
		for _, n := range names {
			set[n][reachOutcome(c, n)] = true
		}
	}
	return set
}

// reachBounds lists the tear bounds file in holds at now: the states the
// forced tear must still honour.
func reachBounds(fs *FS, in *Inode, now int64) []string {
	var out []string
	for _, b := range []struct {
		name string
		on   bool
	}{
		{"dropped", in.dropped},
		{"pulled", in.pullAt != 0 && len(in.dur) > 0},
		{"pulled-unmapped", fs.pulledUnmapped(in, now)},
		{"mapWait", fs.mapWait(in)},
		{"own writeback", in.wbAt != 0 && in.syncAt == 0 && in.pullAt == 0 && !fs.mapWait(in) && fs.ownMapped(in, now)},
		{"syncOnly", fs.syncOnly(in, now)},
		{"trunc", in.truncSeq != in.truncDur},
		{"bad range", len(fs.bad) > 0},
	} {
		if b.on {
			out = append(out, b.name)
		}
	}
	return out
}

// reachState is one generated pre-crash state: setup builds it on fs (its
// clock reads *now) and returns the two files the picks name; need is
// the bound y should hold ("" = none), for which the driver tries setup
// seeds until one draws it (mapWait depends on the writeback delay drawn).
type reachState struct {
	name  string
	linux bool   // Mode.FsyncErr = FsyncErrLinux
	need  string // a reachBounds name y should hold; "" = none
	setup func(t *testing.T, fs *FS, now *int64) (x, y string)
}

// reachFail is a failed fsync of in under FsyncErrLinux: its dirty pages
// are dropped.
func reachFail(t *testing.T, fs *FS, in *Inode) {
	t.Helper()
	fs.Hook = func(Errno, bool, bool) Errno { return EIO }
	_, e := fs.Sync(in)
	fs.Hook = nil
	if e != EIO || !in.dropped {
		t.Fatalf("setup: failed fsync %v, dropped %v", e, in.dropped)
	}
}

func reachStates() []reachState {
	rep := func(c byte, n int) []byte { return bytes.Repeat([]byte{c}, n) }
	unsyncedA := func(t *testing.T, fs *FS) {
		a := durable(t, fs, "a", "AAAA")
		fs.WriteAt(a, []byte("aa"), 1)
	}
	return []reachState{
		{name: "plain", setup: func(t *testing.T, fs *FS, now *int64) (string, string) {
			unsyncedA(t, fs)
			b := durable(t, fs, "b", string(rep('B', 1024)))
			fs.WriteAt(b, rep('b', 512), 0)
			fs.WriteAt(b, rep('b', 512), 1024)
			fs.SyncBegin(b, 1) // in flight on ext4 and xfs (rule 2)
			return "a", "b"
		}},
		// A grown file in flight by its own writeback timer, mapped (no map
		// wait, no fsync): the sizeAhead coin may run past the prefix.
		{name: "own writeback", need: "own writeback", setup: func(t *testing.T, fs *FS, now *int64) (string, string) {
			*now = 0
			a := durable(t, fs, "a", "AAAA")
			b := durable(t, fs, "b", string(rep('d', 100)))
			*now = 2 * sec
			fs.WriteAt(b, rep('w', 1000), 100)
			*now = 9 * sec
			if b.wbAt > *now+sec {
				*now = b.wbAt - sec // inside the flight window before b's own timer lands
			}
			fs.WriteAt(a, []byte("aa"), 1)
			return "a", "b"
		}},
		// a grown by its own writeback timer and b in its fsync: the
		// sizeAhead coin may raise a's size, which a's forced drop never does.
		{name: "grown a", setup: func(t *testing.T, fs *FS, now *int64) (string, string) {
			*now = 0
			a := durable(t, fs, "a", "AAAA")
			b := durable(t, fs, "b", "BB")
			*now = 2 * sec
			fs.WriteAt(a, rep('a', 1000), 4)
			*now = 9 * sec
			if a.wbAt > *now+sec {
				*now = a.wbAt - sec
			}
			fs.WriteAt(b, []byte("bb"), 2)
			fs.SyncBegin(b, 1)
			return "a", "b"
		}},
		// Review r1 probe (a): b durable BB, xx at 0 dropped by a failed
		// fsync, then yy at 1024 left unsynced: no crash makes xx durable.
		{name: "probe r1 dropped pages", linux: true, need: "dropped", setup: func(t *testing.T, fs *FS, now *int64) (string, string) {
			unsyncedA(t, fs)
			b := durable(t, fs, "b", "BB")
			fs.WriteAt(b, []byte("xx"), 0)
			reachFail(t, fs, b)
			fs.WriteAt(b, []byte("yy"), 1024)
			return "a", "b"
		}},
		{name: "dropped append in fsync", linux: true, need: "dropped", setup: func(t *testing.T, fs *FS, now *int64) (string, string) {
			unsyncedA(t, fs)
			b := durable(t, fs, "b", string(rep('B', 1024)))
			fs.WriteAt(b, []byte("xx"), 0)
			reachFail(t, fs, b)
			fs.WriteAt(b, rep('y', 1024), 1536)
			fs.SyncBegin(b, 1)
			return "a", "b"
		}},
		{name: "pulled with durable data", need: "pulled", setup: func(t *testing.T, fs *FS, now *int64) (string, string) {
			unsyncedA(t, fs)
			b := durable(t, fs, "b", string(rep('B', 4096)))
			fs.WriteAt(b, rep('C', 43), 4096)
			c := mustOpen(t, fs, "c", create)
			fs.WriteAt(c, []byte("c"), 0)
			fs.Fsync(c) // its commit pulls a and b in (rule 3)
			return "a", "b"
		}},
		// Review r1 probe (b): TestTearOrderedPulledUnmapped's setup, with
		// the pick d, a: a, new and pulled with no allocated block, keeps
		// none of its 43 bytes on ext4.
		{name: "probe r1 pulled-unmapped", need: "pulled-unmapped", setup: func(t *testing.T, fs *FS, now *int64) (string, string) {
			a := mustOpen(t, fs, "a", create)
			d := mustOpen(t, fs, "d", create)
			fs.WriteAt(d, rep('D', 4096), 0)
			fs.Fsync(d)
			fs.Fsync(fs.Root())
			fs.WriteAt(a, rep('A', 43), 0)
			fs.WriteAt(d, rep('E', 1024), 4096)
			b := mustOpen(t, fs, "b", create)
			fs.WriteAt(b, []byte("b"), 0)
			fs.Fsync(b) // its commit pulls a and d in (rule 3)
			return "d", "a"
		}},
		// TestMapWaitPullKeepsSizePastDurable's control: a flusher wakeup
		// mapped b, its map commit not yet made, in flight by rule 1.
		{name: "mapWait", need: "mapWait", setup: func(t *testing.T, fs *FS, now *int64) (string, string) {
			*now = 0
			a := durable(t, fs, "a", "AAAA")
			b := mustOpen(t, fs, "b", create)
			fs.WriteAt(b, rep('d', 100), 0)
			fs.Fsync(b)
			fs.Fsync(fs.Root())
			*now = 2 * sec
			n := 1000 // posix tears per sector: few enough coins for reachSeeds
			if fs.mode.FS != FSPosix {
				n = 8192 // the map wait needs the flusher to map a page past the first (one k draw over 18 values)
			}
			fs.WriteAt(b, rep('w', n), 100)
			*now = 9 * sec
			fs.WriteAt(a, []byte("aa"), 1) // late: a's own writeback has not landed by the crash
			return "a", "b"
		}},
		{name: "syncOnly", need: "syncOnly", setup: func(t *testing.T, fs *FS, now *int64) (string, string) {
			unsyncedA(t, fs)
			b := durable(t, fs, "b", string(rep('S', 4096)))
			fs.WriteAt(b, rep('s', 600), 4096)
			fs.SyncBegin(b, 1)
			return "a", "b"
		}},
		{name: "truncate then rewrite", need: "trunc", setup: func(t *testing.T, fs *FS, now *int64) (string, string) {
			unsyncedA(t, fs)
			b := durable(t, fs, "b", string(rep('T', 2048)))
			fs.Truncate(b, 0)
			fs.WriteAt(b, rep('t', 1024), 0)
			fs.SyncBegin(b, 1)
			return "a", "b"
		}},
		{name: "bad range", need: "bad range", setup: func(t *testing.T, fs *FS, now *int64) (string, string) {
			unsyncedA(t, fs)
			b := durable(t, fs, "b", string(rep('B', 1024)))
			fs.WriteAt(b, rep('b', 1536), 0)
			fs.AddBadRange(b, 512, 1024)
			fs.SyncBegin(b, 1)
			return "a", "b"
		}},
	}
}

// reachProfiles are the tear profiles the states run under.
var reachProfiles = []struct {
	name string
	mode Mode
}{
	{"posix", Mode{TornProfile: TornPosix}},
	{"ext4", Mode{FS: FSExt4}},
	{"xfs", Mode{FS: FSXFS}},
}

// reachBase builds state st under profile mode (torn or not) on the first
// setup seed whose y holds st.need and is in flight, so the crash tears it
// (the last seed tried if none), and returns
// it with the picked files and y's bounds.
func reachBase(t *testing.T, st reachState, mode Mode, torn bool) (fs *FS, x, y string, bounds []string) {
	t.Helper()
	mode.Torn = torn
	if !torn {
		mode.TornProfile = 0
	}
	mode.FsyncLat = time.Millisecond
	if st.linux {
		mode.FsyncErr = FsyncErrLinux
	}
	for seed := uint64(0); seed < 40; seed++ {
		now := new(int64)
		*now = 100 * sec
		fs = newFS(mode, seed)
		fs.Clock = func() int64 { return *now }
		x, y = st.setup(t, fs, now)
		in, e := fs.Lookup(fs.Root(), y)
		if e != OK {
			t.Fatalf("%s: setup: no %s", st.name, y)
		}
		if bounds = reachBounds(fs, in, *now); st.need == "" || slices.Contains(bounds, st.need) && fs.inFlight(in, *now) {
			break
		}
	}
	return fs, x, y, bounds
}

// TestCrossPickReachable is the property a pick must keep: over every
// generated state (posix, ordered ext4 and xfs, x plain, dropped pages,
// pulled, pulled-unmapped, mapWait, own writeback, syncOnly,
// truncate-then-rewrite and a bad range, x torn on and off, x both pick directions), the outcome the
// pick gives a and the one it gives b each lie in the set of outcomes
// crashes of the same state reach without a pick (reachSet). The forced
// outcomes are also the extremes of that set: no outcome agrees with a's
// durable data at more offsets than a's, none with b's page cache at more
// than b's, and a's is exactly a's durable data (the size alone agrees
// with it everywhere, so only this sees a size the sizeAhead coin raised
// over zeros). Both review r1 probes are rows; each bound named in
// reachBounds is held by some row's y under ext4 (positive control: the
// rows do reach the states they name), the probes apply with b data kept,
// and some ext4 applied pick has an a that is grown and in flight by its
// own mapped writeback (reachBounds on it), the sizeAhead coin's path.
func TestCrossPickReachable(t *testing.T) {
	held := map[string]bool{}
	forced := map[string]int{}
	grownA := map[string]int{} // applied picks whose a is grown, in flight by its own writeback
	for _, p := range reachProfiles {
		for _, st := range reachStates() {
			for _, torn := range []bool{true, false} {
				base, x, y, bounds := reachBase(t, st, p.mode, torn)
				if torn {
					for _, b := range bounds {
						held[p.name+" "+b] = true
					}
				}
				set := reachSet(base, x, y)
				for _, pk := range [][2]string{{x, y}, {y, x}} {
					a, b := pk[0], pk[1]
					ain, _ := base.Lookup(base.Root(), a)
					bin, _ := base.Lookup(base.Root(), b)
					aDur, bData := append([]byte(nil), ain.dur...), append([]byte(nil), bin.data...)
					for seed := uint64(0); seed < 4; seed++ {
						c := reachClone(base, seed)
						c.SetCrashPick(a, b)
						rep := c.Crash()
						line, ok := trace.ParseCrossFile(trace.CrossFileWord + " " + rep.CrossFile)
						where := fmt.Sprintf("%s %s torn=%v pick %s,%s seed %d (%s; y bounds %v)", p.name, st.name, torn, a, b, seed, rep.CrossFile, bounds)
						if !ok {
							t.Fatalf("%s: the line does not parse", where)
						}
						ga, gb := reachOutcome(c, a), reachOutcome(c, b)
						if !set[a][ga] {
							t.Errorf("%s: a = %s, an outcome no crash without the pick reaches (%d outcomes)", where, short(ga), len(set[a]))
						}
						if !set[b][gb] {
							t.Errorf("%s: b = %s, an outcome no crash without the pick reaches (%d outcomes)", where, short(gb), len(set[b]))
						}
						if line.Reason != "" {
							continue
						}
						if ga != "absent" && ga != strconv.Quote(string(aDur)) {
							t.Errorf("%s: a = %s, not its durable data %s", where, short(ga), short(strconv.Quote(string(aDur))))
						}
						if len(ain.data) > len(ain.dur) && base.inFlight(ain, base.Clock()) && slices.Contains(reachBounds(base, ain, base.Clock()), "own writeback") {
							grownA[p.name]++
						}
						for o := range set[a] {
							if reachAgree(o, aDur) > reachAgree(ga, aDur) {
								t.Errorf("%s: a = %s, but %s keeps more of a's durable data", where, short(ga), short(o))
							}
						}
						for o := range set[b] {
							if line.BData == trace.CrossBKept && reachAgree(o, bData) > reachAgree(gb, bData) {
								t.Errorf("%s: b = %s, but %s keeps more of b's page cache", where, short(gb), short(o))
							}
						}
						if line.BData == trace.CrossBKept {
							forced[p.name+" "+st.name]++
						}
					}
				}
			}
		}
	}
	for _, k := range []string{"ext4 own writeback", "ext4 dropped", "ext4 pulled", "ext4 pulled-unmapped", "ext4 mapWait", "ext4 syncOnly", "ext4 trunc", "ext4 bad range",
		"xfs dropped", "xfs syncOnly", "posix dropped"} {
		if !held[k] {
			t.Errorf("no row's y holds %q: the rows miss a state they name (held %v)", k, held)
		}
	}
	if grownA["ext4"] == 0 {
		t.Errorf("no applied ext4 pick whose a is grown and in flight by its own writeback (picks %v)", grownA)
	}
	for _, k := range []string{"posix probe r1 dropped pages", "ext4 probe r1 pulled-unmapped", "ext4 mapWait", "ext4 syncOnly", "ext4 own writeback", "ext4 plain", "xfs dropped append in fsync"} {
		if forced[k] == 0 {
			t.Errorf("no applied pick with b data kept in %q (forced %v)", k, forced)
		}
	}
}

// short is an outcome cut for a message.
func short(o string) string {
	if len(o) > 60 {
		return fmt.Sprintf("%s...(%d bytes)", o[:60], len(o))
	}
	return o
}

// TestCrossPlanScanConjuncts: b = d1/wal; a journal op is b's only when
// every conjunct of its side of the scan holds (dir and name of the
// source; rename, dir2 and name2 of the destination). Each row holds all
// but one, on one side, or all of one side: an op naming wal in d2, or
// another name in d1, as a source or a rename destination, is not b's.
// The op is journal[1], between two pads, so b's op raises a drawn 0 to 2
// and a stranger's leaves it at 0.
func TestCrossPlanScanConjuncts(t *testing.T) {
	rename := func(o, n string) func(*testing.T, *FS) {
		return func(t *testing.T, fs *FS) {
			if e := fs.Rename(fs.Root(), o, fs.Root(), n); e != OK {
				t.Fatalf("rename %s %s: %v", o, n, e)
			}
		}
	}
	for _, tc := range []struct {
		name   string
		op     func(*testing.T, *FS)
		mine   bool   // the op is b's
		reason string // the refusal; "" = applied
	}{
		{"unlink d2/wal (source dir differs)", func(t *testing.T, fs *FS) { fs.Unlink(fs.Root(), "d2/wal") }, false, ""},
		{"create d1/new (source name differs)", func(t *testing.T, fs *FS) { mustOpen(t, fs, "d1/new", create) }, false, ""},
		{"unlink d1/wal (source holds)", func(t *testing.T, fs *FS) { fs.Unlink(fs.Root(), "d1/wal") }, true, trace.CrossBUnlink},
		{"rename d2/wal to d2/y (source dir differs)", rename("d2/wal", "d2/y"), false, ""},
		{"rename d1/x to d1/y (source name differs)", rename("d1/x", "d1/y"), false, ""},
		{"rename d1/wal to d1/y (source holds)", rename("d1/wal", "d1/y"), true, ""},
		{"rename d2/x to d2/wal (destination dir differs)", rename("d2/x", "d2/wal"), false, ""},
		{"rename d2/x to d1/y (destination name differs)", rename("d2/x", "d1/y"), false, ""},
		{"rename d2/x to d1/wal (destination holds)", rename("d2/x", "d1/wal"), true, ""},
		// No op but a rename sets dir2 and name2 (jop: 0 and "" otherwise),
		// so the rename conjunct is checked on a link that carries them.
		{"link carrying d1/wal as dir2/name2 (not a rename)", func(t *testing.T, fs *FS) {
			d1, _ := fs.Lookup(fs.Root(), "d1")
			d2, _ := fs.Lookup(fs.Root(), "d2")
			fs.journal = append(fs.journal, jop{kind: opLink, dir: d2.Ino, name: "pad2", dir2: d1.Ino, name2: "wal", ino: d2.Ino})
		}, false, ""},
	} {
		fs := newFS(Mode{Torn: true, TornProfile: TornPosix}, 1)
		a := durable(t, fs, "a", "A")
		for _, d := range []string{"d1", "d2"} {
			if e := fs.Mkdir(fs.Root(), d); e != OK {
				t.Fatal(e)
			}
		}
		for _, f := range []string{"d1/wal", "d2/wal", "d1/x", "d2/x"} {
			durable(t, fs, f, strings.ToUpper(f))
		}
		b, _ := fs.Lookup(fs.Root(), "d1/wal")
		fs.WriteAt(a, []byte("aaaa"), 1)
		fs.WriteAt(b, []byte("wwww"), 1)
		if len(fs.journal) != 0 {
			t.Fatalf("%s: setup: journal holds %d ops, want 0", tc.name, len(fs.journal))
		}
		mustOpen(t, fs, "pad0", create)
		tc.op(t, fs)
		mustOpen(t, fs, "pad1", create)
		if len(fs.journal) != 3 {
			t.Fatalf("%s: setup: journal holds %d ops, want 3", tc.name, len(fs.journal))
		}
		fs.SetCrashPick("a", "d1/wal")
		run, refused := fs.crossPlan(true, 0)
		if tc.reason != "" {
			if run != nil || refused != trace.CrossFileRefused("a", "d1/wal", tc.reason) {
				t.Errorf("%s: run %+v refused %q, want refused %q", tc.name, run, refused, tc.reason)
			}
			continue
		}
		keep := map[bool]int{true: 2, false: 0}[tc.mine]
		if run == nil || refused != "" || run.keep != keep {
			t.Errorf("%s: run %+v refused %q, want applied with keep %d", tc.name, run, refused, keep)
		}
	}
}

// TestCrashPickTagsFollowForced: the strict tags of a forced file are its
// forced tear's, not its dropped draws': a grown a whose drawn posix tear
// drops an appended sector inside the new size raises
// torn-append-nonprefix without the pick on some seed (positive control),
// and never with it, where a keeps its old size.
func TestCrashPickTagsFollowForced(t *testing.T) {
	ctl := 0
	for seed := uint64(1); seed <= 40; seed++ {
		var reps [2]CrashReport
		for i, pick := range []bool{false, true} {
			fs := newFS(Mode{Torn: true, TornProfile: TornPosix}, seed)
			a := durable(t, fs, "a", "A")
			b := durable(t, fs, "b", "B")
			fs.WriteAt(a, []byte(strings.Repeat("a", 2048)), 1)
			fs.WriteAt(b, []byte("bb"), 0)
			if pick {
				fs.SetCrashPick("a", "b")
			}
			reps[i] = fs.Crash()
		}
		if hasTag(reps[0], TagTornAppendNonprefix) {
			ctl++
		}
		if hasTag(reps[1], TagTornAppendNonprefix) || !hasTag(reps[1], TagCrossFileTear) {
			t.Fatalf("seed %d: tags %v with the pick (%s), want %s and no %s", seed, reps[1].Strict, reps[1].CrossFile, TagCrossFileTear, TagTornAppendNonprefix)
		}
	}
	if ctl == 0 {
		t.Fatal("no seed raised torn-append-nonprefix without the pick")
	}
}
