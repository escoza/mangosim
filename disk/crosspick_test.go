package disk

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/trace"
)

// recSrc records every value drawn from it, so two crashes can be compared
// draw for draw (H1, R11).
type recSrc struct {
	src  rand.Source
	vals []uint64
}

func (r *recSrc) Uint64() uint64 { v := r.src.Uint64(); r.vals = append(r.vals, v); return v }

// crossCase is one cell of the cross-file state table: what b holds, where
// a carry rename sits in the journal, whether a has anything unsynced and
// whether the crash is torn. The drawn keep is the table's other axis
// (TestCrossPlanTable passes every value).
type crossCase struct {
	b     string // "jop" (a pending create, no data), "data" (only unsynced data), "both", "neither"
	carry string // "" = none; "before" = a carry rename before b's op; "after" = after it
	aSync bool   // a has no unsynced data
	torn  bool
}

func (c crossCase) String() string {
	return fmt.Sprintf("b=%s carry=%s async=%v torn=%v", c.b, c.carry, c.aSync, c.torn)
}

// crossCases is the whole table: b's four states x carry none/before/after
// x a unsynced/synced x torn on/off.
func crossCases() []crossCase {
	var out []crossCase
	for _, b := range []string{"jop", "data", "both", "neither"} {
		for _, carry := range []string{"", "before", "after"} {
			for _, aSync := range []bool{false, true} {
				for _, torn := range []bool{true, false} {
					out = append(out, crossCase{b, carry, aSync, torn})
				}
			}
		}
	}
	return out
}

// crossSetup builds case c on a fresh FS (profile p) and returns it with
// the index of b's latest journal op (-1 = none) and of the carry op (-1 =
// none). The journal is [op0, b's create (jop, both), z's create] for a
// carry before b, and [b's create, carry, z's create] for one after; op0
// is the carry rename y over x or a plain create of pad. c is a third file
// with unsynced data, torn by its own coins.
func crossSetup(t *testing.T, c crossCase, p TornProfileMode, src rand.Source) (fs *FS, j, carry int) {
	t.Helper()
	m := Mode{Torn: c.torn}
	if c.torn {
		m.TornProfile = p
	}
	fs = New(m, rand.New(src))
	durable(t, fs, "x", "X")
	a := durable(t, fs, "a", "A")
	y := durable(t, fs, "y", "Y")
	cf := durable(t, fs, "c", "C")
	var b *Inode
	if c.b == "data" || c.b == "neither" {
		b = durable(t, fs, "b", "B")
	}
	j, carry = -1, -1
	rename := func() {
		fs.WriteAt(y, []byte(strings.Repeat("y", 1500)), 0)
		if e := fs.Rename(fs.Root(), "y", fs.Root(), "x"); e != OK {
			t.Fatal(e)
		}
	}
	createB := func() {
		if c.b == "jop" || c.b == "both" {
			b = mustOpen(t, fs, "b", create)
			j = len(fs.journal) - 1
		}
	}
	if c.carry == "after" {
		createB()
		carry = len(fs.journal)
		rename()
	} else {
		if c.carry == "before" {
			carry = len(fs.journal)
			rename()
		} else {
			mustOpen(t, fs, "pad", create)
		}
		createB()
	}
	mustOpen(t, fs, "z", create)
	if !c.aSync {
		fs.WriteAt(a, []byte(strings.Repeat("a", 2048)), 1)
	}
	if c.b == "data" || c.b == "both" {
		fs.WriteAt(b, []byte(strings.Repeat("b", 1536)), 0)
	}
	fs.WriteAt(cf, []byte(strings.Repeat("c", 2048)), 1)
	if carry >= 0 && !fs.journal[carry].carry {
		if m.TornProfile == TornOrdered {
			t.Fatalf("%v: setup: op %d is not a carry", c, carry)
		}
		carry = -1 // only TornOrdered flushes a replacing rename
	}
	return fs, j, carry
}

// crossWant is the table's oracle, written from the plan's rules and not
// from crossPlan: the refusal reason ("" = applied) and the kept prefix.
func crossWant(c crossCase, j, carry, drawn int) (reason string, keep int) {
	switch {
	case !c.torn:
		return trace.CrossNotTorn, 0
	case c.aSync:
		return trace.CrossANothing, 0
	case c.b == "neither":
		return trace.CrossBNothing, 0
	case j+1 > drawn && carry >= drawn && carry <= j:
		return trace.CrossCarry, 0
	}
	return "", max(drawn, j+1)
}

// TestCrossPlanTable: every cell of the state table, at every drawn keep
// 0..len(journal) (so <, = and > b's op index + 1 where the cell has an
// op), refuses with the oracle's reason or raises keep to the oracle's
// value, and clears the pick.
func TestCrossPlanTable(t *testing.T) {
	cells := map[string]int{}
	for _, c := range crossCases() {
		fs, j, carry := crossSetup(t, c, TornOrdered, rand.NewPCG(1, 9))
		for drawn := 0; drawn <= len(fs.journal); drawn++ {
			fs.SetCrashPick("a", "b")
			run, refused := fs.crossPlan(c.torn, drawn)
			if fs.cross != nil {
				t.Fatalf("%v drawn %d: the pick is not cleared", c, drawn)
			}
			reason, keep := crossWant(c, j, carry, drawn)
			if reason != "" {
				if run != nil || refused != trace.CrossFileRefused("a", "b", reason) {
					t.Fatalf("%v drawn %d: run %+v refused %q, want refused %q", c, drawn, run, refused, reason)
				}
				cells["refused "+reason]++
				continue
			}
			if run == nil || refused != "" || run.keep != keep || run.drawn != drawn {
				t.Fatalf("%v drawn %d (j %d carry %d): run %+v refused %q, want keep %d", c, drawn, j, carry, run, refused, keep)
			}
			rel := map[bool]string{true: "<", false: ">"}[drawn < j+1]
			if drawn == j+1 {
				rel = "="
			}
			cells[fmt.Sprintf("applied b=%s drawn%sj+1 carry=%s", c.b, rel, c.carry)]++
		}
	}
	// Every applied relation each b state can have: "data" has no op, so
	// j+1 = 0 and drawn < j+1 cannot happen.
	for _, k := range []string{"applied b=jop drawn<j+1 carry=", "applied b=jop drawn=j+1 carry=", "applied b=jop drawn>j+1 carry=",
		"applied b=both drawn<j+1 carry=after", "applied b=jop drawn<j+1 carry=before", "applied b=data drawn=j+1 carry=before",
		"applied b=data drawn>j+1 carry=", "refused " + trace.CrossCarry, "refused " + trace.CrossNotTorn,
		"refused " + trace.CrossANothing, "refused " + trace.CrossBNothing} {
		if cells[k] == 0 {
			t.Errorf("no cell %q; have %v", k, cells)
		}
	}
}

// TestCrossPlanUnlinkSame: b's latest op an unlink refuses (never moves to
// b's earlier create), and a and b one file refuses.
func TestCrossPlanUnlinkSame(t *testing.T) {
	for _, tc := range []struct {
		name string
		ops  func(t *testing.T, fs *FS)
		a, b string
		want string
	}{
		{"unlink durable", func(t *testing.T, fs *FS) { durable(t, fs, "b", "B"); fs.Unlink(fs.Root(), "b") }, "a", "b", trace.CrossBUnlink},
		{"create then unlink", func(t *testing.T, fs *FS) { mustOpen(t, fs, "b", create); fs.Unlink(fs.Root(), "b") }, "a", "b", trace.CrossBUnlink},
		{"same file", func(t *testing.T, fs *FS) {}, "a", "a", trace.CrossSame},
	} {
		fs := newFS(Mode{Torn: true}, 1)
		a := durable(t, fs, "a", "A")
		tc.ops(t, fs)
		fs.WriteAt(a, []byte("aaaa"), 1)
		fs.SetCrashPick(tc.a, tc.b)
		run, refused := fs.crossPlan(true, 0)
		if run != nil || refused != trace.CrossFileRefused(tc.a, tc.b, tc.want) {
			t.Errorf("%s: run %+v refused %q, want %q", tc.name, run, refused, tc.want)
		}
	}
}

// crash runs case c to its crash on seed, with or without the pick.
func crossCrash(t *testing.T, c crossCase, p TornProfileMode, seed uint64, pick bool) (*FS, CrashReport, *recSrc, map[string]string) {
	t.Helper()
	src := &recSrc{src: rand.NewPCG(seed, 9)}
	fs, _, _ := crossSetup(t, c, p, src)
	before := map[string]string{}
	for _, n := range []string{"a", "b"} {
		if in, e := fs.Lookup(fs.Root(), n); e == OK {
			before[n+".dur"], before[n+".data"] = string(in.dur), string(in.data)
		}
	}
	if pick {
		fs.SetCrashPick("a", "b")
	}
	return fs, fs.Crash(), src, before
}

// TestCrashPickKeepsDraws: for every cell, refused or applied, under every
// tear profile (TornWriteback: its garbage seed is a draw too), the crash draws the same values with the pick as without
// it (R11), and the other file c tears exactly as without it.
func TestCrashPickKeepsDraws(t *testing.T) {
	for _, p := range []TornProfileMode{TornPosix, TornOrdered, TornWriteback} {
		for _, c := range crossCases() {
			for seed := uint64(1); seed <= 8; seed++ {
				fs0, rep0, src0, _ := crossCrash(t, c, p, seed, false)
				fs1, rep1, src1, _ := crossCrash(t, c, p, seed, true)
				if fmt.Sprint(src0.vals) != fmt.Sprint(src1.vals) {
					t.Fatalf("%v %v seed %d: draws %v with the pick, %v without (%s)", p, c, seed, src1.vals, src0.vals, rep1.CrossFile)
				}
				if fs0.Dump()["c"] != fs1.Dump()["c"] {
					t.Fatalf("%v %v seed %d: c tore differently with the pick", p, c, seed)
				}
				if rep0.CrossFile != "" || rep1.CrossFile == "" {
					t.Fatalf("%v %v seed %d: CrossFile %q without, %q with", p, c, seed, rep0.CrossFile, rep1.CrossFile)
				}
			}
		}
	}
}

// TestCrashPickOutcome: an applied pick loses a's unsynced data (a keeps its
// durable bytes), gives b an outcome a crash of the same state reaches
// without the pick and keeps at least as much of b's page cache as any
// such crash (reachSet; b with no unsynced data keeps its bytes), reports
// the raised keep in KeptOps and its line, and raises the strict tag; a
// refused one changes nothing. The control and the pick crash clones of
// one pre-crash state on the same seed.
func TestCrashPickOutcome(t *testing.T) {
	applied := 0
	for _, p := range []TornProfileMode{TornPosix, TornOrdered, TornWriteback} {
		for _, c := range crossCases() {
			base, _, _ := crossSetup(t, c, p, rand.NewPCG(1, 9))
			before := map[string]string{}
			for _, n := range []string{"a", "b"} {
				if in, e := base.Lookup(base.Root(), n); e == OK {
					before[n+".dur"], before[n+".data"] = string(in.dur), string(in.data)
				}
			}
			var set map[string]map[string]bool // reachSet(base), made at the first applied pick
			for seed := uint64(1); seed <= 12; seed++ {
				fs0 := reachClone(base, seed)
				rep0 := fs0.Crash()
				fs1 := reachClone(base, seed)
				fs1.SetCrashPick("a", "b")
				rep1 := fs1.Crash()
				line, ok := trace.ParseCrossFile(trace.CrossFileWord + " " + rep1.CrossFile)
				if !ok {
					t.Fatalf("%v %v seed %d: line %q does not parse", p, c, seed, rep1.CrossFile)
				}
				if line.Reason != "" {
					if rep1.KeptOps != rep0.KeptOps || fmt.Sprint(fs1.Dump()) != fmt.Sprint(fs0.Dump()) || hasTag(rep1, TagCrossFileTear) {
						t.Fatalf("%v %v seed %d: refused (%s) but the crash differs", p, c, seed, line.Reason)
					}
					continue
				}
				applied++
				if line.Drawn != rep0.KeptOps || rep1.KeptOps != line.Kept || line.Kept < line.Drawn {
					t.Fatalf("%v %v seed %d: drawn %d (control %d), kept %d, KeptOps %d", p, c, seed, line.Drawn, rep0.KeptOps, line.Kept, rep1.KeptOps)
				}
				if got := fs1.Dump()["a"]; got != before["a.dur"] {
					t.Fatalf("%v %v seed %d: a = %q after the crash, want its durable %q", p, c, seed, got, before["a.dur"])
				}
				if set == nil {
					set = reachSet(base, "a", "b")
				}
				got := reachOutcome(fs1, "b")
				if !set["b"][got] || line.BData == trace.CrossBNotInFlight || line.BData == trace.CrossBBadRange {
					t.Fatalf("%v %v seed %d: b = %s (%s), not an outcome without the pick (%d outcomes)", p, c, seed, short(got), line.BData, len(set["b"]))
				}
				if line.BData == trace.CrossBNone && fs1.Dump()["b"] != before["b.data"] {
					t.Fatalf("%v %v seed %d: b with nothing unsynced = %s, want its bytes", p, c, seed, short(got))
				}
				for o := range set["b"] {
					if reachAgree(o, []byte(before["b.data"])) > reachAgree(got, []byte(before["b.data"])) {
						t.Fatalf("%v %v seed %d: b = %s, but %s keeps more of b's page cache", p, c, seed, short(got), short(o))
					}
				}
				if (c.b == "data" || c.b == "both") != (line.BData == trace.CrossBKept) {
					t.Fatalf("%v %v seed %d: b data %s", p, c, seed, line.BData)
				}
				if !hasTag(rep1, TagCrossFileTear) || hasTag(rep0, TagCrossFileTear) {
					t.Fatalf("%v %v seed %d: tags %v with, %v without", p, c, seed, rep1.Strict, rep0.Strict)
				}
				for _, tag := range rep1.Strict {
					if !slices.Contains(Tags, tag) {
						t.Fatalf("%v %v seed %d: tag %s is not in Tags %v", p, c, seed, tag, Tags)
					}
				}
			}
		}
	}
	if applied == 0 {
		t.Fatal("no applied pick")
	}
	t.Logf("%d applied picks", applied)
}

// TestCrashPickStrictSeesRaise: a pick whose raise commits b's create
// (b fsynced, its directory not) keeps the entry, so the crash's strict
// check sees the raised keep: no needs-dir-fsync, which the same seed
// without the pick raises (positive control).
func TestCrashPickStrictSeesRaise(t *testing.T) {
	n := 0
	for seed := uint64(1); seed <= 40; seed++ {
		var reps [2]CrashReport
		for i, pick := range []bool{false, true} {
			fs := newFS(Mode{Torn: true}, seed)
			a := durable(t, fs, "a", "A")
			fsyncNoDir(t, fs, "b", "B")
			fs.WriteAt(a, []byte("aaaa"), 1)
			if pick {
				fs.SetCrashPick("a", "b")
			}
			reps[i] = fs.Crash()
		}
		if reps[0].KeptOps != 0 {
			continue
		}
		n++
		if !hasTag(reps[0], TagNeedsDirFsync) {
			t.Fatalf("seed %d: control lacks %s: %v", seed, TagNeedsDirFsync, reps[0].Strict)
		}
		if reps[1].KeptOps != 1 || hasTag(reps[1], TagNeedsDirFsync) {
			t.Fatalf("seed %d: with the pick KeptOps %d, tags %v", seed, reps[1].KeptOps, reps[1].Strict)
		}
	}
	if n == 0 {
		t.Fatal("no seed drew keep 0")
	}
}

// TestCrashPickNotInFlight: under ext4 and XFS a b whose write was never
// issued keeps nothing (the profile offers no choice): b's data is not
// forced and the line says so; nor is a b whose dirty sector is in a bad
// range (posix: in flight, its coins decide).
func TestCrashPickNotInFlight(t *testing.T) {
	for _, p := range []FSProfile{FSExt4, FSXFS, FSPosix} {
		fs := newFS(Mode{Torn: true, FS: p}, 1)
		a := durable(t, fs, "a", "A")
		b := durable(t, fs, "b", "B")
		fs.WriteAt(a, []byte("aaaa"), 1)
		fs.WriteAt(b, []byte(strings.Repeat("b", 1024)), 1)
		want := trace.CrossBNotInFlight
		if p == FSPosix {
			fs.AddBadRange(b, 512, 1024)
			want = trace.CrossBBadRange
		} else if fs.inFlight(b, fs.now()) {
			t.Fatalf("%v: setup: b in flight", p)
		}
		fs.SetCrashPick("a", "b")
		rep := fs.Crash()
		line, ok := trace.ParseCrossFile(trace.CrossFileWord + " " + rep.CrossFile)
		// Not in flight, b keeps its durable data; over a bad range (posix)
		// its drawn coins decide, and the bad sector never lands, so b is
		// never its page cache.
		bOK := fs.Dump()["b"] == "B"
		if p == FSPosix {
			bOK = fs.Dump()["b"] != "B"+strings.Repeat("b", 1024)
		}
		if !ok || line.BData != want || !bOK || fs.Dump()["a"] != "A" {
			t.Fatalf("%v: line %q, a %q, b %q; want b data %s, a durable, b not forced", p, rep.CrossFile, fs.Dump()["a"], fs.Dump()["b"], want)
		}
	}
}

// TestCrashPickOnceAndClone: the pick is used by one crash, and a clone
// carries its own copy.
func TestCrashPickOnceAndClone(t *testing.T) {
	fs := newFS(Mode{Torn: true}, 1)
	a := durable(t, fs, "a", "A")
	b := durable(t, fs, "b", "B")
	write := func(fs *FS, a, b *Inode) {
		fs.WriteAt(a, []byte("aaaa"), 1)
		fs.WriteAt(b, []byte("bbbb"), 1)
	}
	write(fs, a, b)
	fs.SetCrashPick("a", "b")
	c, m := fs.Clone(rand.New(rand.NewPCG(2, 9)))
	fs.SetCrashPick("b", "a") // replaces the original's pick, not the clone's
	if rep := c.Crash(); rep.CrossFile != trace.CrossFileApplied("a", "b", 0, 0, trace.CrossBKept) {
		t.Fatalf("clone: %q", rep.CrossFile)
	}
	write(c, m(a), m(b))
	if rep := c.Crash(); rep.CrossFile != "" {
		t.Fatalf("clone's second crash: %q, want no pick", rep.CrossFile)
	}
	if rep := fs.Crash(); rep.CrossFile != trace.CrossFileApplied("b", "a", 0, 0, trace.CrossBKept) {
		t.Fatalf("original: %q", rep.CrossFile)
	}
	write(fs, a, b)
	if rep := fs.Crash(); rep.CrossFile != "" {
		t.Fatalf("second crash: %q, want no pick", rep.CrossFile)
	}
}

// TestCrossFileB: an empty b resolves to the latest journal op's file (a
// rename's new name), reports an unlink, and with no pending op to the
// latest-dirtied unsynced file other than a.
func TestCrossFileB(t *testing.T) {
	fs := newFS(Mode{Torn: true}, 1)
	a := durable(t, fs, "a", "A")
	o := durable(t, fs, "o", "O")
	if b, u := fs.CrossFileB("a"); b != "" || u {
		t.Fatalf("nothing pending: %q %v", b, u)
	}
	fs.WriteAt(o, []byte("o"), 1)
	fs.WriteAt(a, []byte("a"), 1)
	if b, u := fs.CrossFileB("a"); b != "o" || u {
		t.Fatalf("data only: %q %v, want o", b, u)
	}
	if e := fs.Mkdir(fs.Root(), "d"); e != OK {
		t.Fatal(e)
	}
	mustOpen(t, fs, "d/m", create)
	if b, u := fs.CrossFileB("a"); b != "d/m" || u {
		t.Fatalf("create: %q %v, want d/m", b, u)
	}
	fs.Rename(fs.Root(), "d/m", fs.Root(), "d/n")
	if b, u := fs.CrossFileB("a"); b != "d/n" || u {
		t.Fatalf("rename: %q %v, want d/n", b, u)
	}
	mustOpen(t, fs, "r", create)
	if b, u := fs.CrossFileB("a"); b != "r" || u {
		t.Fatalf("create in the root: %q %v, want r", b, u)
	}
	fs.Unlink(fs.Root(), "o")
	if b, u := fs.CrossFileB("a"); !u {
		t.Fatalf("unlink: %q %v, want unlink", b, u)
	}
}

// TestCrossFileBLatest: with no pending journal op, b is the unsynced file
// other than a first dirtied latest (ext4, whose writeback stamps
// Inode.dirtyAt), the first in path order among equal times: p before q
// later, before, and at the same time.
func TestCrossFileBLatest(t *testing.T) {
	for _, tc := range []struct {
		name   string
		pAt    int64 // when p is first dirtied; q at 20
		want   string
		wantAt [2]int64
	}{
		{"p later", 30, "p", [2]int64{30, 20}},
		{"p earlier", 10, "q", [2]int64{10, 20}},
		{"same time", 20, "p", [2]int64{20, 20}},
	} {
		now := int64(0)
		fs := newFS(Mode{Torn: true, FS: FSExt4}, 1)
		fs.Clock = func() int64 { return now }
		a := durable(t, fs, "a", "A")
		p := durable(t, fs, "p", "P")
		q := durable(t, fs, "q", "Q")
		if len(fs.journal) != 0 {
			t.Fatalf("%s: setup: %d journal ops pending", tc.name, len(fs.journal))
		}
		// Written in time order; at the same time q first, so the tie is
		// broken by path order, not by write order.
		first, second := struct {
			in *Inode
			at int64
		}{p, tc.pAt}, struct {
			in *Inode
			at int64
		}{q, 20}
		if tc.pAt >= 20 {
			first, second = second, first
		}
		for _, w := range [2]struct {
			in *Inode
			at int64
		}{first, second} {
			now = w.at
			fs.WriteAt(w.in, []byte("x"), 1)
		}
		now = 40
		fs.WriteAt(a, []byte("x"), 1) // a is dirtied last and never b
		if got := [2]int64{p.dirtyAt, q.dirtyAt}; got != tc.wantAt {
			t.Fatalf("%s: setup: dirtyAt p, q = %v, want %v", tc.name, got, tc.wantAt)
		}
		if b, u := fs.CrossFileB("a"); b != tc.want || u {
			t.Errorf("%s: b %q unlink %v, want %q", tc.name, b, u, tc.want)
		}
	}
}

// TestUnsynced: a regular file is unsynced when it has a dirty sector or
// a size change, either one alone; a synced file and a directory are not.
// The size-only file is one whose extending write a failed fsync dropped
// (Linux: the dirty sectors leave the set, the page cache keeps its size).
func TestUnsynced(t *testing.T) {
	fs, fail := failingFS(Mode{Torn: true, FsyncErr: FsyncErrLinux})
	synced := durable(t, fs, "s", "SSSS")
	over := durable(t, fs, "o", "OOOO")
	fs.WriteAt(over, []byte("xx"), 0)
	grown := durable(t, fs, "g", "G")
	fs.WriteAt(grown, []byte(strings.Repeat("g", 1024)), 1)
	*fail = true
	if _, e := fs.Sync(grown); e != EIO {
		t.Fatalf("fsync: %v, want EIO", e)
	}
	if e := fs.Mkdir(fs.Root(), "d"); e != OK {
		t.Fatal(e)
	}
	dir, _ := fs.Lookup(fs.Root(), "d")
	if len(over.dirty) == 0 || len(over.data) != len(over.dur) || len(grown.dirty) != 0 || len(grown.data) == len(grown.dur) {
		t.Fatalf("setup: overwrite dirty %d size %d/%d, failed fsync dirty %d size %d/%d",
			len(over.dirty), len(over.data), len(over.dur), len(grown.dirty), len(grown.data), len(grown.dur))
	}
	for _, tc := range []struct {
		name string
		in   *Inode
		want bool
	}{{"synced", synced, false}, {"overwrite in place (dirty only)", over, true}, {"failed fsync of a grow (size only)", grown, true}, {"directory", dir, false}} {
		if got := fs.Unsynced(tc.in); got != tc.want {
			t.Errorf("%s: Unsynced %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestCrossPlanCarryIsBsOp: b's latest op is itself a carry rename (y
// renamed over b, TornOrdered): a drawn keep at or below that op refuses,
// since the raise would commit the carry (the scan includes b's own op),
// and one past it applies unraised.
func TestCrossPlanCarryIsBsOp(t *testing.T) {
	fs := newFS(Mode{Torn: true, TornProfile: TornOrdered}, 1)
	a := durable(t, fs, "a", "A")
	durable(t, fs, "b", "B")
	y := durable(t, fs, "y", "Y")
	mustOpen(t, fs, "pad", create)
	fs.WriteAt(y, []byte(strings.Repeat("y", 1500)), 0)
	if e := fs.Rename(fs.Root(), "y", fs.Root(), "b"); e != OK {
		t.Fatal(e)
	}
	j := len(fs.journal) - 1
	if j < 1 || !fs.journal[j].carry {
		t.Fatalf("setup: op %d of %d is not a carry", j, len(fs.journal))
	}
	fs.WriteAt(a, []byte("aaaa"), 1)
	for drawn := 0; drawn <= len(fs.journal); drawn++ {
		fs.SetCrashPick("a", "b")
		run, refused := fs.crossPlan(true, drawn)
		if drawn <= j {
			if run != nil || refused != trace.CrossFileRefused("a", "b", trace.CrossCarry) {
				t.Errorf("drawn %d (carry at %d): run %+v refused %q, want refused %s", drawn, j, run, refused, trace.CrossCarry)
			}
			continue
		}
		if run == nil || refused != "" || run.keep != drawn {
			t.Errorf("drawn %d (carry at %d): run %+v refused %q, want applied, keep %d", drawn, j, run, refused, drawn)
		}
	}
}

// TestCrashPickKeptSectors: an applied pick's KeptSectors counts what the
// overrides keep, under both tear profiles: none of a's sectors (b a
// pending create with no data: 0, while the same seed without the pick
// keeps some of a's) and every dirty sector of b (b with data: b's dirty
// count).
func TestCrashPickKeptSectors(t *testing.T) {
	aKept := 0
	for _, p := range []TornProfileMode{TornPosix, TornOrdered} {
		for _, bData := range []bool{false, true} {
			for seed := uint64(1); seed <= 12; seed++ {
				var reps [2]CrashReport
				want := 0
				for i, pick := range []bool{false, true} {
					fs := newFS(Mode{Torn: true, TornProfile: p}, seed)
					a := durable(t, fs, "a", "A")
					var b *Inode
					if bData {
						b = durable(t, fs, "b", "B")
						fs.WriteAt(b, []byte(strings.Repeat("b", 1536)), 0)
						want = len(b.dirty)
					} else {
						mustOpen(t, fs, "b", create)
					}
					fs.WriteAt(a, []byte(strings.Repeat("a", 2048)), 1)
					if pick {
						fs.SetCrashPick("a", "b")
					}
					reps[i] = fs.Crash()
				}
				bdata := map[bool]string{false: trace.CrossBNone, true: trace.CrossBKept}[bData]
				line, ok := trace.ParseCrossFile(trace.CrossFileWord + " " + reps[1].CrossFile)
				if !ok || line.Reason != "" || line.BData != bdata {
					t.Fatalf("%v b data %v seed %d: line %q, want applied with b data %s", p, bData, seed, reps[1].CrossFile, bdata)
				}
				if reps[1].KeptSectors != want {
					t.Fatalf("%v b data %v seed %d: KeptSectors %d, want %d (control %d)", p, bData, seed, reps[1].KeptSectors, want, reps[0].KeptSectors)
				}
				if !bData && reps[0].KeptSectors > 0 {
					aKept++
				}
			}
		}
	}
	if aKept == 0 {
		t.Fatal("no control seed kept a sector of a")
	}
}
