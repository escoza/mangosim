package disk

import (
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestMain arms looseCheck and commitCheck for every test of the package, so
// each op of the conformance, property and unit tests checks FS.loose
// against the walk over fs.inodes that pullLoose replaced (looseErr), and
// each commitAll checks commitEnds' marks against the walk over fs.inodes it
// replaced (commitWalk). A violation panics: the hooks have no *testing.T.
func TestMain(m *testing.M) {
	looseCheck = func(fs *FS, _ bool) {
		if err := looseErr(fs); err != nil {
			panic(fmt.Sprintf("FS.loose invariant: %v", err))
		}
	}
	commitCheck = func(fs *FS, at int64, carries bool) func(int) {
		check := commitWalk(fs, at, carries)
		return func(int) {
			if err := check(); err != nil {
				panic(fmt.Sprintf("commitEnds: %v", err))
			}
		}
	}
	os.Exit(m.Run())
}

// looseCheckOwner is the test whose useLooseCheck call is in effect, nil
// while TestMain's hook is set; commitCheckOwner is useCommitCheck's.
var looseCheckOwner, commitCheckOwner testing.TB

// useCommitCheck sets commitCheck to f for the rest of the test and restores
// the previous hook after it (R7: the one helper that owns the hook). A call
// made while commitCheck is not TestMain's hook, a second call in the same
// test or a nested one, fails the call instead.
func useCommitCheck(t testing.TB, f func(fs *FS, at int64, carries bool) func(int)) {
	t.Helper()
	if commitCheckOwner != nil {
		t.Fatalf("useCommitCheck: commitCheck is already %s's (a second or nested call)", commitCheckOwner.Name())
	}
	commitCheckOwner = t
	old := commitCheck
	commitCheck = f
	t.Cleanup(func() { commitCheck, commitCheckOwner = old, nil })
}

// commitMark is the marks commitEnds sets on a file.
type commitMark struct {
	size  int64
	floor int64
	sync  bool
}

// commitWalk records, before commitEnds, the marks of every inode in
// fs.inodes and on FS.loose, and returns a check that, after commitEnds,
// compares each one's marks with the ones the walk over fs.inodes that
// commitEnds replaced would have set from the recorded ones: every regular
// file in fs.inodes with data past its durable data gets commitSize
// (commitEnd only; floorSize = sizeUp too when carries) and syncCommit; every other inode (a directory, a file
// whose data is not past its durable data, a file on FS.loose that left
// fs.inodes, every inode under a profile with neither commitEnd nor
// ioendCut) keeps its marks.
func commitWalk(fs *FS, at int64, carries bool) func() error {
	before := map[*Inode]commitMark{}
	for _, in := range fs.inodes {
		before[in] = commitMark{in.commitSize, in.floorSize, in.syncCommit}
	}
	for _, in := range fs.loose {
		before[in] = commitMark{in.commitSize, in.floorSize, in.syncCommit}
	}
	return func() error {
		p := fs.prof()
		pg := fs.pageSize()
		for in, m := range before {
			want := m
			if (p.commitEnd || p.ioendCut) && fs.inodes[in.Ino] == in && !in.Dir && len(in.data) > len(in.dur) {
				if p.commitEnd {
					want.size = min(int64(len(in.data)), (int64(len(in.dur))+pg-1)/pg*pg)
					if carries {
						want.floor = in.sizeUp
					}
				}
				want.sync = m.sync || (in.syncAt != 0 && in.syncAt <= max(at, 1)) || fs.wbFlight(in, at)
			}
			if got := (commitMark{in.commitSize, in.floorSize, in.syncCommit}); got != want {
				return fmt.Errorf("%s: inode %d (in fs.inodes %v, data %d, dur %d, carries %v): commitSize %d floorSize %d syncCommit %v, the walk over fs.inodes gives %d %d %v",
					p.name, in.Ino, fs.inodes[in.Ino] == in, len(in.data), len(in.dur), carries, got.size, got.floor, got.sync, want.size, want.floor, want.sync)
			}
		}
		return nil
	}
}

// useLooseCheck sets looseCheck to f for the rest of the test and restores
// the previous hook after it (R7: the one helper that owns the hook). A call
// made while looseCheck is not TestMain's hook, a second call in the same
// test or a nested one, fails the call instead.
func useLooseCheck(t testing.TB, f func(fs *FS, pull bool)) {
	t.Helper()
	if looseCheckOwner != nil {
		t.Fatalf("useLooseCheck: looseCheck is already %s's (a second or nested call)", looseCheckOwner.Name())
	}
	looseCheckOwner = t
	old := looseCheck
	looseCheck = f
	t.Cleanup(func() { looseCheck, looseCheckOwner = old, nil })
}

// looseErr returns nil when FS.loose lists each member once with
// looseListed set, every inode in fs.inodes with looseListed is a member,
// every file the walk would mark (walkLoose) is a member, and no directory
// is size-loose (listLoose and pruneLoose do not test Dir).
func looseErr(fs *FS) error {
	seen := make(map[*Inode]bool, len(fs.loose))
	for _, in := range fs.loose {
		if seen[in] {
			return fmt.Errorf("inode %d listed twice", in.Ino)
		}
		if !in.looseListed {
			return fmt.Errorf("inode %d listed without looseListed", in.Ino)
		}
		seen[in] = true
	}
	for _, in := range fs.inodes {
		if in.Dir && in.sizeLoose() {
			return fmt.Errorf("directory %d is size-loose: listLoose and pruneLoose rely on it never being", in.Ino)
		}
		if in.looseListed && !seen[in] {
			return fmt.Errorf("inode %d has looseListed but is not listed", in.Ino)
		}
		if !in.Dir && in.sizeLoose() && !seen[in] {
			return fmt.Errorf("inode %d: size not durable (data %d, dur %d, truncSeq %d, truncDur %d) but not listed",
				in.Ino, len(in.data), len(in.dur), in.truncSeq, in.truncDur)
		}
	}
	return nil
}

// walkLoose is the walk pullLoose replaced: every regular file in fs.inodes
// whose size is not durable.
func walkLoose(fs *FS) map[*Inode]bool {
	w := map[*Inode]bool{}
	for _, in := range fs.inodes {
		if !in.Dir && in.sizeLoose() {
			w[in] = true
		}
	}
	return w
}

// linked reports whether file in has a name in the live namespace.
func linked(fs *FS, in *Inode) bool {
	for _, d := range fs.inodes {
		for _, c := range d.ents {
			if c == in.Ino {
				return true
			}
		}
	}
	return false
}

// pullCover counts the pulls TestPullLooseMarksWalk checked, by the kind of
// file the walk marked, so the property cannot pass vacuously.
type pullCover struct {
	pulls    int // file fsyncs that ran pullLoose
	other    int // pulls that marked a file other than the fsynced one
	unlinked int // pulls that marked a file with no live name
	crashed  int // pulls after a crash
	cloned   int // pulls on a clone
}

// TestPullLooseMarksWalk: a seeded random op sequence (create, write,
// truncate, file and directory fsync, unlink, rename over a name, time
// passing past the commit and writeback timers, torn crash, clone) under
// every profile. At each pullLoose the walk over fs.inodes is taken
// (walkLoose); after the fsync every file it holds, other than the fsynced
// one, carries the pull's time, and every other inode its pullAt from before
// the pull, so pullLoose marks exactly what the walk marked. The hook here
// replaces TestMain's and also runs looseErr at every op.
func TestPullLooseMarksWalk(t *testing.T) {
	var cur struct {
		pulled bool
		want   map[*Inode]bool
		before map[*Inode]int64
	}
	where := ""
	useLooseCheck(t, func(fs *FS, pull bool) {
		if err := looseErr(fs); err != nil {
			t.Fatalf("%s: %v", where, err)
		}
		if pull {
			cur.pulled, cur.want, cur.before = true, walkLoose(fs), map[*Inode]int64{}
			for _, in := range fs.inodes {
				cur.before[in] = in.pullAt
			}
		}
	})
	var cov pullCover
	for p := range fsProfiles {
		for seed := uint64(1); seed <= 60; seed++ {
			fs, now := tornFS(FSProfile(p), seed, 0)
			r := rand.New(rand.NewPCG(seed, 77))
			names := []string{"a", "b", "c", "d"}
			var open []*Inode // handles, unlinked files included
			crashed, cloned := false, false
			pick := func() *Inode { return open[r.IntN(len(open))] }
			for step := range 400 {
				where = fmt.Sprintf("%s seed %d step %d", fsProfiles[p].name, seed, step)
				switch op := r.IntN(12); {
				case op == 0 || len(open) == 0:
					if in, e := fs.Open(fs.Root(), names[r.IntN(len(names))], create); e == OK {
						open = append(open, in)
					}
				case op <= 2:
					fs.WriteAt(pick(), make([]byte, 1+r.IntN(6000)), int64(r.IntN(3*4096)))
				case op == 3:
					size := int64(0)
					if r.IntN(2) == 0 {
						size = int64(r.IntN(3 * 4096))
					}
					fs.Truncate(pick(), size)
				case op <= 5:
					*now++ // a fresh pull time, so a missed mark shows
					h := pick()
					cur.pulled = false
					fs.Fsync(h)
					if !cur.pulled {
						continue
					}
					cov.pulls++
					if crashed {
						cov.crashed++
					}
					if cloned {
						cov.cloned++
					}
					tp := max(*now, 1)
					other, unl := false, false
					for _, in := range fs.inodes {
						if in == h {
							continue // persistFile cleared its mark
						}
						if cur.want[in] {
							other = true
							unl = unl || !linked(fs, in)
							if in.pullAt != tp {
								t.Fatalf("%s: inode %d is loose for the walk, pullAt %d, want %d", where, in.Ino, in.pullAt, tp)
							}
						} else if in.pullAt != cur.before[in] {
							t.Fatalf("%s: inode %d is not loose for the walk, pullAt %d, was %d", where, in.Ino, in.pullAt, cur.before[in])
						}
					}
					if other {
						cov.other++
					}
					if unl {
						cov.unlinked++
					}
				case op == 6:
					fs.Fsync(fs.Root())
				case op == 7:
					fs.Unlink(fs.Root(), names[r.IntN(len(names))])
				case op == 8:
					fs.Rename(fs.Root(), names[r.IntN(len(names))], fs.Root(), names[r.IntN(len(names))])
				case op == 9:
					*now += r.Int64N(int64(40 * time.Second))
				case op == 10:
					if r.IntN(4) != 0 {
						continue
					}
					fs.Crash()
					crashed = true
					kept := open[:0]
					for _, in := range open {
						if fs.inodes[in.Ino] == in {
							kept = append(kept, in)
						}
					}
					open = kept
				default:
					c, cp := fs.Clone(rand.New(rand.NewPCG(seed, uint64(step))))
					c.Clock = func() int64 { return *now }
					for i, in := range open {
						open[i] = cp(in)
					}
					fs, cloned = c, true
				}
			}
		}
	}
	t.Logf("pulls %d: marking another file %d, an unlinked file %d, after a crash %d, on a clone %d", cov.pulls, cov.other, cov.unlinked, cov.crashed, cov.cloned)
	if cov.other == 0 || cov.unlinked == 0 || cov.crashed == 0 || cov.cloned == 0 {
		t.Errorf("vacuous: %+v, want every kind of pull covered", cov)
	}
}

// TestPullLooseCost: 10,000 rounds of create, write, fsync and unlink leave
// 10,000 inodes in fs.inodes (they leave it only at a crash), which the walks
// pullLoose and commitEnds replaced visited at every file fsync. Each commit
// (commitEnds) visits FS.loose, at most 2 inodes. A pull visits FS.loose:
// the fsynced file, loose at the pull, and the previous round's, durable
// since its own fsync and dropped at this pull (pruneLoose). A pull after
// the rounds visits only the last round's file. The cost is counted in
// inodes visited, not wall time (R25). The commit hook counts, and also
// runs commitWalk's check on a sample of the commits (sampledCommit), so
// the marks commitEnds sets are checked here without a walk per commit;
// the visits it counts are commitEnds' own.
func TestPullLooseCost(t *testing.T) {
	const rounds = 10000
	pulls, maxListed := 0, 0
	useLooseCheck(t, func(fs *FS, pull bool) { // looseErr would walk every inode at every op
		if pull {
			pulls++
			maxListed = max(maxListed, len(fs.loose))
		}
	})
	var c costCounts
	useCommitCheck(t, costHook(t, rounds, &c))
	fs, now := tornFS(FSExt4, 1, 0)
	*now = int64(time.Second)
	for i := range rounds {
		name := fmt.Sprintf("f%d", i)
		f := mustOpen(t, fs, name, create)
		fs.WriteAt(f, []byte("x"), 0)
		fs.Fsync(f)
		if e := fs.Unlink(fs.Root(), name); e != OK {
			t.Fatalf("unlink %s: %v", name, e)
		}
	}
	if len(fs.inodes) <= rounds || pulls != rounds {
		t.Fatalf("setup: %d inodes, %d pulls, want > %d inodes and %d pulls", len(fs.inodes), pulls, rounds, rounds)
	}
	if maxListed > 2 {
		t.Errorf("a pull visited up to %d inodes, want at most 2 (this round's file and the last one's)", maxListed)
	}
	if c.commits != rounds {
		t.Fatalf("setup: %d commits, want %d (one per file fsync under ext4)", c.commits, rounds)
	}
	if c.maxVisits > 2 {
		t.Errorf("a commit's commitEnds visited up to %d inodes (fs.inodes holds %d), want at most 2 (this round's file and the last one's)", c.maxVisits, len(fs.inodes))
	}
	if want := rounds/sampleEvery + 1; c.sampled != want { // the last round is a multiple too
		t.Errorf("%d commits had their marks checked, want %d: the first and every %dth of %d", c.sampled, want, sampleEvery, rounds)
	}
	if n := fs.pullLoose(); n > 1 {
		t.Errorf("pullLoose after %d rounds visited %d inodes (fs.inodes holds %d), want at most 1", rounds, n, len(fs.inodes))
	}
	if len(fs.loose) != 0 {
		t.Errorf("FS.loose holds %d files after the rounds, want 0: every file is durable", len(fs.loose))
	}
}

// costCounts is what costHook counts.
type costCounts struct {
	commits   int // commitAll's that ran
	sampled   int // of them whose marks commitWalk checked
	maxVisits int // the most inodes one commitEnds visited
}

// costHook is TestPullLooseCost's commitCheck (commitWalk would walk every
// inode at every commit): it counts the commits and commitEnds' visits, and
// on a sampled commit (sampledCommit) runs commitWalk's check, failing t
// on a wrong mark.
func costHook(t testing.TB, rounds int, c *costCounts) func(fs *FS, at int64, carries bool) func(int) {
	return func(fs *FS, at int64, carries bool) func(int) {
		c.commits++
		var check func() error
		if sampledCommit(c.commits, rounds) {
			c.sampled++
			check = commitWalk(fs, at, carries)
		}
		return func(n int) {
			c.maxVisits = max(c.maxVisits, n)
			if check != nil {
				if err := check(); err != nil {
					t.Fatalf("commit %d: %v", c.commits, err)
				}
			}
		}
	}
}

// TestCostHookSeesBadMark: costHook's sampled check fails its testing.TB
// on a mark commitEnds got wrong. A refusing T stands in for the test, so
// the failure is seen here rather than had.
func TestCostHookSeesBadMark(t *testing.T) {
	fs, now := tornFS(FSExt4, 1, 0)
	*now = int64(time.Second)
	f := mustOpen(t, fs, "f", create)
	fs.WriteAt(f, []byte("x"), 0)
	var c costCounts
	r := new(refusing)
	// The one commit, the first and the last, so sampled.
	done := costHook(r, 1, &c)(fs, *now, true)
	// A wrong mark: the walk gives 0 under ext4 (data past no page).
	f.commitSize++
	refused(r, func() { done(1) })
	if !strings.Contains(r.msg, "commit 1:") || !strings.Contains(r.msg, "commitSize 1 floorSize 0 syncCommit") {
		t.Errorf("costHook did not fail on the wrong mark (message %q)", r.msg)
	}
	if c != (costCounts{1, 1, 1}) {
		t.Errorf("counts %+v, want one commit, one sampled, one visit", c)
	}
}

// TestListLooseOnlyLoose: listLoose lists a file only while its size is not
// durable, so a truncate that keeps a durable file's size leaves it off
// FS.loose, and a growing write puts it on.
func TestListLooseOnlyLoose(t *testing.T) {
	fs, _ := tornFS(FSExt4, 1, 0)
	f := mustOpen(t, fs, "f", create)
	fs.WriteAt(f, []byte("data"), 0)
	fs.Fsync(f)
	g := mustOpen(t, fs, "g", create)
	fs.Fsync(g) // its pull drops f, durable since its own fsync
	if f.looseListed || f.sizeLoose() {
		t.Fatalf("setup: f listed %v, loose %v after the pull, want neither", f.looseListed, f.sizeLoose())
	}
	fs.Truncate(f, 4) // the size it has
	if f.looseListed {
		t.Error("a truncate to the durable size listed f")
	}
	fs.WriteAt(f, []byte("more"), 4)
	if !f.looseListed {
		t.Error("a growing write left f off FS.loose")
	}
}

// TestPullLooseDropsGone:a file a crash dropped from fs.inodes (unreachable
// in the durable tree) is not marked even when a stale handle writes to it
// after the crash, and it leaves FS.loose at the next pull (g, fsynced
// there, stays listed until the pull after): the walk over fs.inodes never
// saw it.
func TestPullLooseDropsGone(t *testing.T) {
	fs, now := tornFS(FSExt4, 1, 0)
	*now = int64(time.Second)
	gone := mustOpen(t, fs, "gone", create) // never durable by name: a crash drops it
	fs.Crash()
	if fs.inodes[gone.Ino] == gone {
		t.Fatal("setup: the crash kept the unsynced file")
	}
	fs.WriteAt(gone, []byte("stale"), 0)
	g := mustOpen(t, fs, "g", create)
	fs.WriteAt(g, []byte("g"), 0)
	*now++
	fs.Fsync(g)
	if gone.pullAt != 0 {
		t.Errorf("a file gone from fs.inodes was marked: pullAt %d", gone.pullAt)
	}
	if slices.Contains(fs.loose, gone) || gone.looseListed {
		t.Errorf("the gone file is still on FS.loose after the pull (looseListed %v)", gone.looseListed)
	}
}

// TestCommitEndsMembers: commitEnds, which reads FS.loose, marks a file
// truncated to 0 and rewritten (truncSeq past truncDur, its committed size
// 0) whose fsync waits on the device, as the walk over fs.inodes did, and
// leaves alone a file a crash dropped from fs.inodes that a stale handle
// wrote to, also with an fsync waiting: the walk never saw it. Another
// file's fsync closes the commit.
func TestCommitEndsMembers(t *testing.T) {
	fs, now := tornFS(FSExt4, 1, time.Millisecond)
	*now = int64(time.Second)
	gone := mustOpen(t, fs, "gone", create) // never durable by name: a crash drops it
	fs.Crash()
	if fs.inodes[gone.Ino] == gone {
		t.Fatal("setup: the crash kept the unsynced file")
	}
	h := mustOpen(t, fs, "h", create)
	fs.WriteAt(h, []byte("data"), 0)
	fs.Fsync(h) // its commit and pull drop nothing yet: gone is written after it
	fs.Truncate(h, 0)
	fs.WriteAt(h, make([]byte, 5000), 0)
	fs.WriteAt(gone, []byte("stale"), 0)
	g := mustOpen(t, fs, "g", create)
	fs.WriteAt(g, []byte("g"), 0)
	*now++
	if fs.SyncBegin(h, 1) == 0 || fs.SyncBegin(gone, 1) == 0 {
		t.Fatal("setup: SyncBegin set no device wait")
	}
	if !slices.Contains(fs.loose, gone) {
		t.Fatal("setup: the stale write left the gone file off FS.loose")
	}
	fs.Fsync(g)
	if h.truncSeq == h.truncDur || len(h.data) <= len(h.dur) {
		t.Fatalf("setup: h truncSeq %d truncDur %d, data %d dur %d; want a pending truncate mark and data past the durable data",
			h.truncSeq, h.truncDur, len(h.data), len(h.dur))
	}
	if !h.syncCommit {
		t.Error("the commit left h's syncCommit unset: its fsync began before the commit")
	}
	if gone.syncCommit || gone.commitSize != 0 {
		t.Errorf("a file gone from fs.inodes was marked: syncCommit %v, commitSize %d", gone.syncCommit, gone.commitSize)
	}
}

// TestCommitEndsGuard: commitEnds' guard, on members of FS.loose built by
// hand, so the shapes the API may never leave at a commit are pinned too.
// Under ext4, with an fsync waiting on each, only the regular file in
// fs.inodes with data past its durable data gets commitSize (its data or
// its durable size rounded up to the page, whichever is less) and
// syncCommit; a file with data short of its durable data, one with the
// durable size and a truncate mark not yet durable, a directory and a file
// gone from fs.inodes keep their marks. Every member is visited.
func TestCommitEndsGuard(t *testing.T) {
	fs, now := tornFS(FSExt4, 1, 0)
	*now = int64(time.Second)
	pg := fs.pageSize()
	mk := func(dir bool, data, dur int) *Inode {
		in := fs.newInode(dir)
		in.data, in.dur = make([]byte, data), make([]byte, dur)
		in.syncAt, in.commitSize, in.sizeUp = 1, 7, 300
		in.looseListed = true
		fs.loose = append(fs.loose, in)
		return in
	}
	match := mk(false, int(pg)+500, 100)
	short := mk(false, 100, 5000)
	trunc := mk(false, 50, 50)
	trunc.truncSeq = 1
	dir := mk(true, 5000, 0)
	gone := mk(false, 5000, 0)
	delete(fs.inodes, gone.Ino)
	if n := fs.commitEnds(*now, true); n != 5 {
		t.Errorf("commitEnds visited %d inodes, want the 5 members", n)
	}
	if !match.syncCommit || match.commitSize != pg || match.floorSize != 300 {
		t.Errorf("the matching file: syncCommit %v, commitSize %d, floorSize %d; want true, %d, 300 (its sizeUp)", match.syncCommit, match.commitSize, match.floorSize, pg)
	}
	for name, in := range map[string]*Inode{"short": short, "trunc": trunc, "dir": dir, "gone": gone} {
		if in.syncCommit || in.commitSize != 7 || in.floorSize != 0 {
			t.Errorf("%s: syncCommit %v, commitSize %d, floorSize %d; want its marks kept (false, 7, 0)", name, in.syncCommit, in.commitSize, in.floorSize)
		}
	}
}

// sampleEvery is how often TestPullLooseCost's commit hook runs commitWalk.
const sampleEvery = 500

// sampledCommit reports whether commit k of n has its marks checked by
// TestPullLooseCost's hook: the first, the last and every sampleEvery-th.
func sampledCommit(k, n int) bool {
	return k == 1 || k == n || k%sampleEvery == 0
}

// TestSampledCommitRows pins sampledCommit's three conjuncts, each at
// equality and on both sides.
func TestSampledCommitRows(t *testing.T) {
	for _, r := range []struct {
		k, n int
		want bool
	}{
		// the first
		{1, 7, true}, {2, 7, false},
		// the last
		{6, 7, false}, {7, 7, true}, {8, 7, false},
		// every 500th
		{499, 7, false}, {500, 7, true}, {501, 7, false},
		// the last, a multiple too
		{499, 500, false}, {500, 500, true}, {501, 500, false},
		// the first is the last
		{1, 1, true},
	} {
		if got := sampledCommit(r.k, r.n); got != r.want {
			t.Errorf("sampledCommit(%d, %d) = %v, want %v", r.k, r.n, got, r.want)
		}
	}
}

// refusing is a testing.TB for a call a hook helper must refuse: Fatalf
// records the message and panics, where FailNow would stop the helper, so
// the hook stays as it was. Name is what a refusal that names the owner
// prints for it. Cleanup keeps its function for the row to run, innermost
// first: a second call a guard lets through leaves one.
type refusing struct {
	// testing.TB is never called: a testing.TB needs its private method.
	testing.TB
	msg      string
	cleanups []func() // what Cleanup was given, in order
}

func (r *refusing) Helper() {}

func (r *refusing) Name() string { return "refusing" }

func (r *refusing) Fatalf(format string, a ...any) {
	r.msg = fmt.Sprintf(format, a...)
	panic(r)
}

func (r *refusing) Cleanup(f func()) { r.cleanups = append(r.cleanups, f) }

// refused runs fn, which must fail f by panicking with it, and reports
// whether it did.
func refused(f *refusing, fn func()) (got bool) {
	defer func() {
		if p := recover(); p != nil {
			got = p == f
		}
	}()
	fn()
	return false
}

// TestUseCheckRefusesConflict: a useCommitCheck or useLooseCheck call made
// while the hook is not TestMain's, a second call in the same test or a
// nested one, fails the call naming the helper and leaves the hook the
// first call's (R7). Each setter has its refusals by caller: by the owner
// itself (a refusing T that made the first call; the row runs the restores
// its Cleanup kept) and, the real T owning the hook, by a fresh refusing T
// in the same test and in a nested one. A guard that refuses only callers
// other than the owner passes the last two and drops the first hook in the
// first.
func TestUseCheckRefusesConflict(t *testing.T) {
	t.Run("useCommitCheck", func(t *testing.T) {
		conflictRows(t, "useCommitCheck",
			func(tb testing.TB) *int {
				hits := new(int)
				useCommitCheck(tb, func(*FS, int64, bool) func(int) { *hits++; return func(int) {} })
				return hits
			},
			func() { commitCheck(nil, 0, false) })
	})
	t.Run("useLooseCheck", func(t *testing.T) {
		conflictRows(t, "useLooseCheck",
			func(tb testing.TB) *int {
				hits := new(int)
				useLooseCheck(tb, func(*FS, bool) { *hits++ })
				return hits
			},
			func() { looseCheck(nil, false) })
	})
}

// conflictRows runs the refusal rows of one setter for t: name is the
// setter as its refusal names it, use makes the setter's call with tb and
// returns the count of the hook it set, hit calls the hook in effect. Each
// row leaves TestMain's hook and no owner.
func conflictRows(t *testing.T, name string, use func(testing.TB) *int, hit func()) {
	// The owner again: one refusing T made the first call and makes the
	// second itself.
	t.Run("owner again", func(t *testing.T) {
		owner := new(refusing)
		hits := use(owner)
		t.Cleanup(func() { // what the owner's Cleanup kept, innermost first
			for i := len(owner.cleanups) - 1; i >= 0; i-- {
				owner.cleanups[i]()
			}
		})
		if !refused(owner, func() { use(owner) }) {
			t.Fatalf("%s accepted a second call from its owner (message %q)", name, owner.msg)
		}
		if !strings.Contains(owner.msg, name) || !strings.Contains(owner.msg, owner.Name()) {
			t.Errorf("the refusal %q does not name %s and the owner %s", owner.msg, name, owner.Name())
		}
		hit()
		if *hits != 1 {
			t.Errorf("after the refusal the hook is a refused call's: the first hook was hit %d times, want 1", *hits)
		}
	})
	// The same test again, then a nested one: the real T owns the hook and
	// a fresh refusing T makes the refused call.
	second := func(t *testing.T) {
		r := new(refusing)
		if !refused(r, func() { use(r) }) {
			t.Fatalf("%s accepted the call (message %q)", name, r.msg)
		}
		if !strings.Contains(r.msg, name) {
			t.Errorf("the refusal %q does not name %s", r.msg, name)
		}
	}
	t.Run("same test", func(t *testing.T) {
		hits := use(t)
		second(t)
		t.Run("nested", second)
		hit()
		if *hits != 1 {
			t.Errorf("after the refusals the hook is a refused call's: the first hook was hit %d times, want 1", *hits)
		}
	})
}
