package disk

import (
	"bytes"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

// A torn crash inside a file's own fsync (rule 2 of inFlight alone,
// syncOnly) leaves an append's durable size old or full, or, under ext4
// data=ordered, the size an earlier journal commit carried
// (Inode.commitSize): the durable size rounded up to the page, never a
// later page end, with that page's appended bytes written or zero (the
// page not written back when the commit carried the size; tearSynced).
// Probe basis: build-box QEMU, kernels
// 6.18.60 and 7.2.15, dm-log-writes replay of every flushed state and torn
// window up to the fsync's end; a file durable at S in {57341, 57320,
// 57250} (page 13 ends at 57344), one write() of N in {127, 6000} bytes,
// then (arm self) its fsync: ext4 1188 old and 18 full states per kernel,
// none inside the append; (gself) another file's fsync first: 1188 states
// at 57344, 18 old, 18 full; (wself) the 5 s commit first: 132 at 57344;
// xfs: self 108 old and 18 full, gself 126 old and 18 full, never a size
// inside the append, while its positive control (split: fsync of a
// page-end prefix, then the rest) gave 12 page-end states.

// pageEndCells are the probe's cells: durable size, append length.
var pageEndCells = [][2]int64{{57341, 127}, {57320, 127}, {57250, 127}, {57341, 6000}, {57320, 6000}, {57250, 6000}}

const pageEndSeeds = 400

// pageEndByte is the probe writer's byte at offset i: never zero, so a
// zero byte is one the write never left.
func pageEndByte(i int64) byte { return byte(1 + (i*131+(i/4096)*7)%255) }

func pageEndData(n int64) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = pageEndByte(int64(i))
	}
	return b
}

// pageEndArm is what runs between the append to a and a's fsync.
type pageEndArm int

const (
	armSelf     pageEndArm = iota // nothing: a's own fsync is the first commit
	armOther                      // another file's fsync commits first
	armPeriodic                   // the periodic commit lands first
)

// fsyncOther creates file name (or opens it) and fsyncs it, not a.
func fsyncOther(t *testing.T, fs *FS, name string) {
	t.Helper()
	b := mustOpen(t, fs, name, OpenFlags{Create: true, Write: true})
	fs.WriteAt(b, []byte("b"), 0)
	if _, e := fs.Sync(b); e != OK {
		t.Fatal(e)
	}
}

// pageEndTorn builds a probe cell on a fresh disk: a durable at s bytes, its
// name durable, the append of n bytes at s, the arm, then a's fsync started
// and a power loss at once. It returns a's content after the crash and the
// live content before it, or ok false when the seed's own writeback landed
// before the crash (only armPeriodic, whose clock moves past a's early
// timer).
func pageEndTorn(t *testing.T, fsp FSProfile, seed uint64, s, n int64, arm pageEndArm) (got, live []byte, ok bool) {
	t.Helper()
	fs, now := tornFS(fsp, seed, time.Millisecond)
	*now = 100 * sec
	all := pageEndData(s + n)
	a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
	fs.WriteAt(a, all[:s], 0)
	fs.Fsync(a)
	fs.Fsync(fs.Root())
	fs.WriteAt(a, all[s:], s)
	switch arm {
	case armOther:
		fsyncOther(t, fs, "b")
	case armPeriodic:
		b := mustOpen(t, fs, "b", OpenFlags{Create: true, Write: true}) // its link arms the commit timer
		if fs.commitAt == 0 {
			t.Fatalf("seed %d: setup: no commit timer armed", seed)
		}
		*now += int64(fsProfiles[fsp].commit) + 100*int64(time.Millisecond)
		fs.WriteAt(b, []byte("b"), 0) // ticks: the periodic commit lands
		if len(a.data) == len(a.dur) {
			return nil, nil, false // a's own early writeback landed first
		}
	}
	live = append([]byte(nil), a.data...)
	if fs.SyncBegin(a, 1) == 0 || !fs.syncOnly(a, *now) {
		t.Fatalf("seed %d: setup: a is not in flight by its own fsync alone", seed)
	}
	fs.Crash()
	return []byte(fs.Dump()["a"]), live, true
}

// pageEndOneSector are cells whose append is one sector (tearOrdered's
// n == 2), inside the durable end's page: 1202+127 (the page-0 shape of a
// one-chunk append) and 57341+3 (the probe's durable size).
var pageEndOneSector = [][2]int64{{1202, 127}, {57341, 3}}

// pageEndState names a crash state of a file durable at s whose live
// content was live: "<size>" for a prefix of live (the data written up to
// the size), "<size>z" for the durable s bytes then zeros up to the size
// (an appended page not written back), ok false for anything else (zeros
// that start elsewhere, a partial zero page, other bytes). The writer's
// bytes are never zero (pageEndByte), so the two names never overlap.
func pageEndState(got, live []byte, s int64) (string, bool) {
	if len(got) > len(live) {
		return "", false
	}
	if bytes.Equal(got, live[:len(got)]) {
		return fmt.Sprint(len(got)), true
	}
	if int64(len(got)) > s && bytes.Equal(got[:s], live[:s]) && bytes.Count(got[s:], []byte{0}) == len(got)-int(s) {
		return fmt.Sprintf("%dz", len(got)), true
	}
	return "", false
}

// st and zt are pageEndState's names for a written and a zero state.
func st(size int64) string { return fmt.Sprint(size) }
func zt(size int64) string { return fmt.Sprintf("%dz", size) }

// pageEndStates runs a cell over pageEndSeeds seeds and returns how many
// crashes left each state (pageEndState); a crash in no such state fails.
func pageEndStates(t *testing.T, fsp FSProfile, s, n int64, arm pageEndArm) map[string]int {
	t.Helper()
	seen := map[string]int{}
	runs := 0
	for seed := uint64(0); seed < pageEndSeeds; seed++ {
		got, live, ok := pageEndTorn(t, fsp, seed, s, n, arm)
		if !ok {
			continue
		}
		runs++
		name, ok := pageEndState(got, live, s)
		if !ok {
			t.Fatalf("%v S=%d N=%d seed %d: size %d is neither a prefix of the data nor the durable bytes then zeros", fsp, s, n, seed, len(got))
		}
		seen[name]++
	}
	if runs < pageEndSeeds/2 {
		t.Fatalf("%v S=%d N=%d arm %d: only %d of %d seeds ran the cell", fsp, s, n, arm, runs, pageEndSeeds)
	}
	return seen
}

// wantStates fails unless the states seen are exactly want: none outside
// it, each of it reached.
func wantStates(t *testing.T, what string, seen map[string]int, want ...string) {
	t.Helper()
	for k, c := range seen {
		if !slices.Contains(want, k) {
			t.Errorf("%s: state %s reached (%d crashes), want only %v; seen %v", what, k, c, want, seen)
		}
	}
	for _, w := range want {
		if seen[w] == 0 {
			t.Errorf("%s: state %s never reached; seen %v", what, w, seen)
		}
	}
}

// wantSizes fails unless the sizes seen are exactly want: none outside it,
// each of it reached.
func wantSizes(t *testing.T, what string, seen map[int]int, want ...int64) {
	t.Helper()
	for sz, c := range seen {
		if !slices.Contains(want, int64(sz)) {
			t.Errorf("%s: size %d reached (%d crashes), want only %v; seen %v", what, sz, c, want, seen)
		}
	}
	for _, w := range want {
		if seen[int(w)] == 0 {
			t.Errorf("%s: size %d never reached; seen %v", what, w, seen)
		}
	}
}

// (a) arm self on ext4: no commit since the write, so old or full only,
// never a zero tail, for an append of one sector too.
func TestPageEndSelf(t *testing.T) {
	for _, c := range append(slices.Clone(pageEndCells), pageEndOneSector...) {
		s, n := c[0], c[1]
		wantStates(t, fmt.Sprintf("ext4 self S=%d N=%d", s, n), pageEndStates(t, FSExt4, s, n, armSelf), st(s), st(s+n))
	}
}

// pageEndCommitted is the states of a cell after a commit other than a's
// own fsync carried a's size (arms other and periodic): old, full, and the
// committed size min(s+n, 57344 or the page end of s) with the page's
// appended bytes written or zero (the page not written back). For one
// appended sector inside the page the committed size is the full one, so
// its written state is the full state.
func pageEndCommitted(s, n int64) []string {
	pe := min(s+n, (s+4095)/4096*4096)
	if pe == s+n {
		return []string{st(s), zt(pe), st(s + n)}
	}
	return []string{st(s), st(pe), zt(pe), st(s + n)}
}

// (b) arm gself on ext4: another file's fsync committed a's size at the
// end of the durable end's page (57344), which is reachable with the
// page's appended bytes written or zero; no later page end is (61440 for
// N=6000), and no zero past the page. With one appended sector (n == 2)
// the zero page is reached too.
func TestPageEndOtherFsync(t *testing.T) {
	for _, c := range append(slices.Clone(pageEndCells), pageEndOneSector...) {
		s, n := c[0], c[1]
		wantStates(t, fmt.Sprintf("ext4 gself S=%d N=%d", s, n), pageEndStates(t, FSExt4, s, n, armOther), pageEndCommitted(s, n)...)
	}
}

// (c) arm wself on ext4: the periodic commit does what (b)'s fsync does.
func TestPageEndPeriodic(t *testing.T) {
	for _, c := range append(slices.Clone(pageEndCells), pageEndOneSector...) {
		s, n := c[0], c[1]
		wantStates(t, fmt.Sprintf("ext4 wself S=%d N=%d", s, n), pageEndStates(t, FSExt4, s, n, armPeriodic), pageEndCommitted(s, n)...)
	}
}

// (d) xfs: old or full, after another file's fsync too (no commit carries
// a size ahead of its ioend).
func TestPageEndXFS(t *testing.T) {
	for _, c := range append(slices.Clone(pageEndCells), pageEndOneSector...) {
		s, n := c[0], c[1]
		for _, arm := range []pageEndArm{armSelf, armOther} {
			wantStates(t, fmt.Sprintf("xfs arm %d S=%d N=%d", arm, s, n), pageEndStates(t, FSXFS, s, n, arm), st(s), st(s+n))
		}
	}
}

// (e) two appends: 20 bytes at 57320 end inside the mapped page, so the
// commit between them carries 57340, not the page end; the second append
// (6000 bytes) is uncommitted when a's fsync starts. With a second commit
// after the second append, that commit carries the page end (the second
// write's first page ends in the mapped page), and 57340 is gone.
func TestPageEndTwoAppends(t *testing.T) {
	const s = 57320
	all := pageEndData(s + 20 + 6000)
	for _, second := range []bool{false, true} {
		seen := map[string]int{}
		for seed := uint64(0); seed < pageEndSeeds; seed++ {
			fs, now := tornFS(FSExt4, seed, time.Millisecond)
			*now = 100 * sec
			a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
			fs.WriteAt(a, all[:s], 0)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			fs.WriteAt(a, all[s:s+20], s)
			fsyncOther(t, fs, "b")
			if a.commitSize != s+20 {
				t.Fatalf("seed %d: the first commit carried %d, want the data's end %d (not past it)", seed, a.commitSize, s+20)
			}
			fs.WriteAt(a, all[s+20:], s+20)
			if second {
				fsyncOther(t, fs, "c")
			}
			if fs.SyncBegin(a, 1) == 0 || !fs.syncOnly(a, *now) {
				t.Fatalf("seed %d: setup: a is not in flight by its own fsync alone", seed)
			}
			fs.Crash()
			name, ok := pageEndState([]byte(fs.Dump()["a"]), all, s)
			if !ok {
				t.Fatalf("second=%v seed %d: a is neither a prefix of the data nor the durable bytes then zeros", second, seed)
			}
			seen[name]++
		}
		mid := int64(s + 20)
		if second {
			mid = 57344
		}
		wantStates(t, fmt.Sprintf("two appends, second commit %v", second), seen, st(s), st(mid), zt(mid), st(int64(len(all))))
	}
}

// Two appends inside the durable end's page (56000 to 56600, a commit,
// then to 57300; page 13 ends at 57344): the commit carried 56600, which
// stays reachable inside a's fsync. Every appended sector (109-111) is in
// that one page, so the page-grain extension of any kept prefix reaches
// the last one: tearSynced must read the draw itself (k0), not the
// extended count, or every middle draw maps to full and 56600 is gone
// (mutant M26).
func TestPageEndInPageAppends(t *testing.T) {
	const s, m, e = 56000, 56600, 57300
	all := pageEndData(e)
	seen := map[string]int{}
	for seed := uint64(0); seed < pageEndSeeds; seed++ {
		fs, now := tornFS(FSExt4, seed, time.Millisecond)
		*now = 100 * sec
		a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
		fs.WriteAt(a, all[:s], 0)
		fs.Fsync(a)
		fs.Fsync(fs.Root())
		fs.WriteAt(a, all[s:m], s)
		fsyncOther(t, fs, "b")
		if a.commitSize != m {
			t.Fatalf("seed %d: the commit carried %d, want the data's end %d", seed, a.commitSize, m)
		}
		fs.WriteAt(a, all[m:], m)
		if fs.SyncBegin(a, 1) == 0 || !fs.syncOnly(a, *now) {
			t.Fatalf("seed %d: setup: a is not in flight by its own fsync alone", seed)
		}
		fs.Crash()
		name, ok := pageEndState([]byte(fs.Dump()["a"]), all, s)
		if !ok {
			t.Fatalf("seed %d: a is neither a prefix of the data nor the durable bytes then zeros", seed)
		}
		seen[name]++
	}
	wantStates(t, "two appends inside one page", seen, st(s), st(m), zt(m), st(e))
}

// A bad sector inside the durable end's page caps the committed size and
// the full one at its start (tearLimit): durable 53300 (sector 104), the
// append of 6000, another file's fsync (committing 57344), a bad sector at
// 56320 (sector 110), so the committed page end and the full size both
// stop there and appended sectors 104-109 stay below it (the mid draws
// reach the commit arm).
func TestPageEndBadSectorCap(t *testing.T) {
	const s, n, cut = 53300, 6000, 56320
	all := pageEndData(s + n)
	seen := map[string]int{}
	for seed := uint64(0); seed < pageEndSeeds; seed++ {
		fs, now := tornFS(FSExt4, seed, time.Millisecond)
		*now = 100 * sec
		a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
		fs.WriteAt(a, all[:s], 0)
		fs.Fsync(a)
		fs.Fsync(fs.Root())
		fs.WriteAt(a, all[s:], s)
		fsyncOther(t, fs, "b")
		if a.commitSize != 57344 {
			t.Fatalf("seed %d: setup: commitSize %d, want 57344", seed, a.commitSize)
		}
		fs.AddBadRange(a, cut, cut+512)
		fs.SyncBegin(a, 1)
		fs.Crash()
		name, ok := pageEndState([]byte(fs.Dump()["a"]), all, s)
		if !ok {
			t.Fatalf("seed %d: a is neither a prefix of the data nor the durable bytes then zeros", seed)
		}
		seen[name]++
	}
	wantStates(t, "bad sector at 56320", seen, st(s), st(cut), zt(cut))
}

// commitCell is where TestPageEndSyncCommit's journal commit (an ext4
// commit, an xfs log force) lands relative to a's own I/O.
type commitCell int

const (
	commitNone          commitCell = iota // no commit after the append; a's fsync begins at once
	commitWait                            // another file's fsync while a's fsync waits on the device (a's writeback not in flight)
	commitFlightOp                        // the timer commit, due 2.9 s before a's writeback lands, applied by an op 2 ms before the landing, before a's fsync begins
	commitFlightCrash                     // the same commit, applied by the crash's tick with a's fsync begun
	commitLate                            // the timer commit, due 4.9 s before the landing (outside flight) and before a's fsync begins, applied by the crash's tick
	commitFlightEdge                      // the timer commit, due exactly flight before the landing (the window's first instant, inclusive), applied by an op there, before a's fsync begins
	commitFlightEdgeOut                   // the same, due 1 ns before the window's first instant (outside it)
)

func (c commitCell) String() string {
	return [...]string{"none", "wait", "flight-op", "flight-crash", "late", "flight-edge", "flight-edge-out"}[c]
}

// syncCommitTorn runs one TestPageEndSyncCommit cell's seed under fsp: a
// durable at 57250 bytes, the 6000-byte append, the commit the cell
// places, a's fsync begun (at once after the append, or 1 ms before a's
// writeback lands: rule 1 and rule 2 together), the crash's tick, a power
// loss. The timer commit is the one a new file c's link arms, placed due
// d before a's writeback lands: under ext4 (5.1 s) c is created after the
// append, at the landing minus d minus 5.1 s (its op ticks the 5.1 s commit
// the append armed, sizeRaised); under xfs (30 s, maybe + 2.048 s) c is
// created at 100 s and the append follows, timed so the landing is the
// commit's due time plus d. It runs the crash's first step, tick, before
// Crash (Crash's own tick then has nothing due), so it can return a's
// syncCommit as the crash saw it. name is pageEndState's, or "<z>-<size>z"
// for the data kept up to z then zeros up to the size (tearOrdered's
// prefix and sizeAhead draws). ok is false for a seed whose writeback
// timer drew the early or idle delay (ownMapped's bound would apply).
func syncCommitTorn(t *testing.T, fsp FSProfile, seed uint64, cell commitCell) (name string, committed, ok bool) {
	t.Helper()
	const s, n = 57250, 6000
	all := pageEndData(s + n)
	p := fsProfiles[fsp]
	fs, now := tornFS(fsp, seed, time.Millisecond)
	*now = 100 * sec
	a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
	fs.WriteAt(a, all[:s], 0)
	fs.Fsync(a)
	fs.Fsync(fs.Root())
	timer := cell >= commitFlightOp
	d := int64(2900 * time.Millisecond)
	if cell == commitLate {
		d = int64(4900 * time.Millisecond)
	}
	if cell == commitFlightEdge {
		d = int64(p.flight)
	}
	if cell == commitFlightEdgeOut {
		d = int64(p.flight) + 1
	}
	if timer && fsp == FSXFS {
		mustOpen(t, fs, "c", OpenFlags{Create: true, Write: true}) // arms the log commit
		*now = fs.commitAt + d - int64(p.data)
	}
	fs.WriteAt(a, all[s:], s)
	if a.wbEarly || a.wbIdle {
		return "", false, false
	}
	if timer && fsp == FSExt4 {
		*now = a.wbAt - d - int64(p.commit)
		mustOpen(t, fs, "c", OpenFlags{Create: true, Write: true}) // ticks: the 105.1 s commit lands; arms the next
	}
	due := fs.commitAt
	if timer && due != a.wbAt-d {
		t.Fatalf("%v seed %d cell %v: setup: commit due %d, want %d (a's writeback lands at %d)", fsp, seed, cell, due, a.wbAt-d, a.wbAt)
	}
	if cell == commitFlightOp {
		*now = a.wbAt - 2*int64(time.Millisecond)
		mustOpen(t, fs, "c", OpenFlags{Write: true}) // ticks: c's commit lands, a's fsync not begun
		if fs.commitAt == due || a.syncAt != 0 {
			t.Fatalf("%v seed %d: setup: commit due %d not applied at %d before a's fsync (commitAt %d, syncAt %d)", fsp, seed, due, *now, fs.commitAt, a.syncAt)
		}
	}
	if cell == commitFlightEdge || cell == commitFlightEdgeOut {
		*now = due                                   // the commit closes at its due instant: the flight window's edge
		mustOpen(t, fs, "c", OpenFlags{Write: true}) // ticks: c's commit lands at the edge, a's fsync not begun
		if fs.commitAt == due || a.syncAt != 0 {
			t.Fatalf("%v seed %d: setup: commit due %d not applied at %d before a's fsync (commitAt %d, syncAt %d)", fsp, seed, due, *now, fs.commitAt, a.syncAt)
		}
	}
	if timer {
		*now = a.wbAt - int64(time.Millisecond)
	}
	if fs.SyncBegin(a, 1) == 0 {
		t.Fatalf("%v seed %d: setup: a's fsync drew no device wait", fsp, seed)
	}
	if cell == commitWait {
		fsyncOther(t, fs, "b")
	}
	fs.tick() // Crash's first step: applies the commit still due
	if timer && fs.commitAt == due {
		t.Fatalf("%v seed %d cell %v: setup: commit due %d not applied by %d", fsp, seed, cell, due, *now)
	}
	committed = a.syncCommit
	fs.Crash()
	got := []byte(fs.Dump()["a"])
	if name, ok = pageEndState(got, all, s); ok {
		return name, committed, true
	}
	z := 0
	for z < len(got) && got[z] == all[z] {
		z++
	}
	if z <= s || len(got) > len(all) || !bytes.Equal(got[z:], make([]byte, len(got)-z)) {
		t.Fatalf("%v seed %d cell %v: a (%d bytes) is neither a pageEndState nor a data prefix past the durable size then zeros", fsp, seed, cell, len(got))
	}
	return fmt.Sprintf("%d-%dz", z, len(got)), committed, true
}

// TestPageEndSyncCommit is the cell matrix of the syncCommit disjunction
// (commitAll): a commit marks a file torn inside its own fsync as one
// whose size a commit may have carried past its written data (syncCommit,
// so syncOnly is false and tearOrdered's draws stay) when it closes at or
// after the fsync began (syncAt) or while the file's writeback is in
// flight (wbFlight); a commit that closed before both does not. Profile
// ext4 or xfs; commit none, inside the fsync's wait, in flight and applied
// by an op before the fsync, in flight and applied by the crash's tick,
// due before the fsync outside flight and applied late. Each cell asserts
// syncCommit for every seed and the state set:
//   - syncCommit false (none, late): tearSynced's set, old or full, plus
//     on ext4 the size the 5.1 s commit the append armed carried (57344,
//     written or zero) once it landed; never another size inside the
//     append (the probe's self and wself arms);
//   - syncCommit true: origin/main's state counts, seed for seed, so the
//     draws are tearOrdered's as before syncOnly existed. On ext4 the
//     commit may carry the size the writeback raised over data not yet
//     written (mpage_map_and_submit_extent, row D3); on xfs an ioend logs
//     its end once its I/O completed and before iomap_finish_ioends ends
//     writeback (xfs_end_ioend -> xfs_setfilesize -> xfs_trans_commit,
//     fs/xfs/xfs_aops.c:164, :75, :79, :168 on 6.18.60;
//     xfs_end_ioend_write :176, :76, :80, :180 on 7.2.15), so the log
//     force may make a page end inside the append durable with its data
//     written.
//
// origin/main's counts were measured on ef1d5fb9 with this cell code (job
// dpr5-probe; the head gives the same maps). On origin/main the narrowed
// cells keep the draws too (xfs none: 57250:11 57344:13 61440:113
// 63250:56 of 193 runs).
func TestPageEndSyncCommit(t *testing.T) {
	const s, full = 57250, 57250 + 6000
	old := []string{st(s), st(full)}
	for _, c := range []struct {
		fsp       FSProfile
		cell      commitCell
		committed bool           // syncCommit before the crash
		want      []string       // the state set when committed is false
		main      map[string]int // the state counts when committed is true: origin/main's
	}{
		{fsp: FSExt4, cell: commitNone, want: old},
		{fsp: FSExt4, cell: commitWait, committed: true, main: map[string]int{"57250": 4, "57344": 4, "57344-61440z": 6, "57344z": 2, "61440": 41, "61440-63250z": 30, "61440z": 5, "63250": 48}},
		{fsp: FSExt4, cell: commitFlightOp, committed: true, main: map[string]int{"57250": 4, "57344": 7, "57344-61440z": 2, "57344-63250z": 2, "61440": 41, "61440-63250z": 33, "61440z": 1, "63250": 49, "63250z": 1}},
		{fsp: FSExt4, cell: commitFlightCrash, committed: true, main: map[string]int{"57250": 4, "57344": 7, "57344-61440z": 2, "57344-63250z": 2, "61440": 41, "61440-63250z": 33, "61440z": 1, "63250": 49, "63250z": 1}},
		{fsp: FSExt4, cell: commitLate, want: []string{st(s), st(57344), zt(57344), st(full)}},
		{fsp: FSXFS, cell: commitNone, want: old},
		{fsp: FSXFS, cell: commitWait, committed: true, main: map[string]int{"57250": 18, "57344": 7, "61440": 110, "63250": 58}},
		{fsp: FSXFS, cell: commitFlightOp, committed: true, main: map[string]int{"57250": 14, "57344": 10, "61440": 121, "63250": 43}},
		{fsp: FSXFS, cell: commitFlightCrash, committed: true, main: map[string]int{"57250": 14, "57344": 10, "61440": 121, "63250": 43}},
		{fsp: FSXFS, cell: commitLate, want: old},
	} {
		what := fmt.Sprintf("%v %v", c.fsp, c.cell)
		seen, runs, wrong := map[string]int{}, 0, 0
		for seed := uint64(0); seed < pageEndSeeds; seed++ {
			name, committed, ok := syncCommitTorn(t, c.fsp, seed, c.cell)
			if !ok {
				continue
			}
			runs++
			seen[name]++
			if committed != c.committed {
				wrong++
			}
		}
		if runs < pageEndSeeds/4 {
			t.Fatalf("%s: only %d of %d seeds drew the data delay", what, runs, pageEndSeeds)
		}
		if wrong != 0 {
			t.Errorf("%s: syncCommit %v before the crash in %d of %d runs, want %v", what, !c.committed, wrong, runs, c.committed)
		}
		if !c.committed {
			wantStates(t, what, seen, c.want...)
		} else if !maps.Equal(seen, c.main) {
			t.Errorf("%s: states %v, want origin/main's %v (tearOrdered's draws kept)", what, seen, c.main)
		}
	}
}

// TestPageEndSyncCommitFlightEdge pins the flight window's first instant of
// commitAll's wbFlight leg under xfs, where TestPageEndSyncCommit's cells
// leave it at 2.9 s inside and 4.9 s outside: a commit closing exactly
// flight before a's writeback lands marks the file (the comparison is
// inclusive), one closing 1 ns earlier does not. Without the mark the crash
// keeps tearSynced's old-or-full set only; with it some seed keeps a size
// inside the append, which no commitless crash gives (tearOrdered's draws).
func TestPageEndSyncCommitFlightEdge(t *testing.T) {
	const s, full = 57250, 57250 + 6000
	for _, c := range []struct {
		cell      commitCell
		committed bool     // syncCommit before the crash
		want      []string // the state set
	}{
		{commitFlightEdge, true, []string{st(s), st(57344), st(61440), st(full)}},
		{commitFlightEdgeOut, false, []string{st(s), st(full)}},
	} {
		what := fmt.Sprintf("xfs %v", c.cell)
		seen, runs, wrong := map[string]int{}, 0, 0
		for seed := uint64(0); seed < pageEndSeeds; seed++ {
			name, committed, ok := syncCommitTorn(t, FSXFS, seed, c.cell)
			if !ok {
				continue
			}
			runs++
			seen[name]++
			if committed != c.committed {
				wrong++
			}
		}
		if runs < pageEndSeeds/4 {
			t.Fatalf("%s: only %d of %d seeds drew the data delay", what, runs, pageEndSeeds)
		}
		if wrong != 0 {
			t.Errorf("%s: syncCommit %v before the crash in %d of %d runs, want %v", what, !c.committed, wrong, runs, c.committed)
		}
		wantStates(t, what, seen, c.want...)
	}
}

// An in-block append alone arms the journal commit timer under ext4
// (sizeRaised): a write that raises the size past an old end inside the
// durable end's page starts the 5.1 s timer, as ext4_da_do_write_end's
// handle starts jbd2's running transaction and its j_commit_timer. No
// timer for: an append at a page-aligned durable end (the new block is
// delayed, i_disksize stays), an overwrite that ends at the old end (no
// size raise; the kernel's mtime handle, file_modified then
// ext4_dirty_inode, would arm it, a timer the sim does not model,
// docs/grounding.md), and xfs (no commitEnd).
func TestPageEndAppendArmsCommit(t *testing.T) {
	commit := int64(fsProfiles[FSExt4].commit)
	for _, c := range []struct {
		what     string
		fsp      FSProfile
		s        int64 // durable size
		off, end int64 // the write
		arms     bool
	}{
		{"in-block append", FSExt4, 57341, 57341, 57468, true},
		{"one-chunk append in page 0", FSExt4, 1202, 1202, 1329, true},
		{"append crossing the page", FSExt4, 57341, 57341, 63341, true},
		{"aligned durable end", FSExt4, 57344, 57344, 57471, false},
		{"overwrite to the old end", FSExt4, 57341, 57000, 57341, false},
		{"xfs in-block append", FSXFS, 57341, 57341, 57468, false},
	} {
		fs, now := tornFS(c.fsp, 1, time.Millisecond)
		*now = 100 * sec
		all := pageEndData(c.end)
		a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
		fs.WriteAt(a, all[:c.s], 0)
		fs.Fsync(a)
		fs.Fsync(fs.Root())
		if fs.commitAt != 0 {
			t.Fatalf("%s: setup: commit timer %d armed after the fsyncs", c.what, fs.commitAt)
		}
		*now += sec
		fs.WriteAt(a, all[c.off:c.end], c.off)
		want := int64(0)
		if c.arms {
			want = *now + commit
		}
		if fs.commitAt != want {
			t.Errorf("%s: commitAt %d after the write at %d, want %d", c.what, fs.commitAt, *now, want)
		}
	}
}

// The 5.1 s commit an append armed carries the size over the durable end's
// page while it is not written back, so a crash inside the file's own
// fsync begun after it may leave that size with the page's appended bytes
// zero (tearSynced's heads), with nothing else between the append and the
// fsync. Without the append arming the commit (no commitSize) the state is
// unreachable, and the commit, closed before the fsync began, does not
// count as one inside it (Inode.syncCommit stays false: the state set is
// tearSynced's, old, committed or full). Seeds whose writeback lands before
// the commit are skipped.
func TestPageEndAppendCommitZero(t *testing.T) {
	for _, c := range append(slices.Clone(pageEndCells), pageEndOneSector...) {
		s, n := c[0], c[1]
		pe := min(s+n, (s+4095)/4096*4096)
		all := pageEndData(s + n)
		seen, runs := map[string]int{}, 0
		for seed := uint64(0); seed < pageEndSeeds; seed++ {
			fs, now := tornFS(FSExt4, seed, time.Millisecond)
			*now = 100 * sec
			a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
			fs.WriteAt(a, all[:s], 0)
			fs.Fsync(a)
			fs.Fsync(fs.Root())
			fs.WriteAt(a, all[s:], s)
			if fs.commitAt == 0 {
				t.Fatalf("%d+%d seed %d: the append armed no commit", s, n, seed)
			}
			if a.wbAt <= fs.commitAt {
				continue // a's own writeback lands first
			}
			runs++
			*now = fs.commitAt + 100*int64(time.Millisecond)
			if fs.SyncBegin(a, 1) == 0 {
				t.Fatal("setup: no fsync latency")
			}
			fs.Crash() // ticks: the commit lands before the fsync's start
			name, ok := pageEndState([]byte(fs.Dump()["a"]), all, s)
			if !ok {
				t.Fatalf("%d+%d seed %d: a is neither a prefix of the data nor the durable bytes then zeros", s, n, seed)
			}
			seen[name]++
		}
		if runs == 0 {
			t.Fatalf("%d+%d: every seed's writeback landed before the commit", s, n)
		}
		want := []string{st(s), zt(pe), st(s + n)}
		if pe < s+n {
			want = append(want, st(pe))
		}
		wantStates(t, fmt.Sprintf("%d+%d append then 5.1 s commit", s, n), seen, want...)
	}
}

// A fsync begun at virtual time 0 marks syncAt 1 (0 means none); a commit
// closing at 0 inside it still counts as one inside the fsync, on both
// profiles: the mark's comparison floors the close time at 1 (max(at, 1)),
// so the commit meets the fsync's syncAt 1. fsyncOther's file fsync closes
// that commit under each — ext4's jbd2 journal commit, xfs's log force
// (fileSyncCommits; the trigger TestPageEndSyncCommit's xfs commitWait cell
// uses).
func TestPageEndSyncCommitAtZero(t *testing.T) {
	const s, n = 57250, 6000
	all := pageEndData(s + n)
	for _, fsp := range []FSProfile{FSExt4, FSXFS} {
		fs, _ := tornFS(fsp, 1, time.Millisecond)
		a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
		fs.WriteAt(a, all[:s], 0)
		fs.Fsync(a)
		fs.Fsync(fs.Root())
		fs.WriteAt(a, all[s:], s)
		fs.SyncBegin(a, 1)
		fsyncOther(t, fs, "b")
		if a.syncAt != 1 || !a.syncCommit || fs.syncOnly(a, 0) {
			t.Errorf("%v: syncAt=%d syncCommit=%v syncOnly=%v, want 1 true false", fsp, a.syncAt, a.syncCommit, fs.syncOnly(a, 0))
		}
	}
}

// A commit that lands while a's fsync waits on the device (here another
// file's fsync; in the probe's wself rep 3 the 5 s commit, which left one
// state inside the fsync at full size with page 14 zeros on both kernels)
// may carry the size the fsync's writeback raised over data not yet
// written: the file keeps tearOrdered's prefix and sizeAhead draws (row
// D3), so some seed reaches a zero tail, and none a page end the old rule
// cannot give. Under xfs the log force does the same (xfsCommitInWait):
// the states are origin/main's, seed for seed in count.
func TestPageEndCommitDuringFsync(t *testing.T) {
	const s, n = 57250, 6000
	all := pageEndData(s + n)
	zt := 0
	for seed := uint64(0); seed < pageEndSeeds; seed++ {
		fs, now := tornFS(FSExt4, seed, time.Millisecond)
		*now = 100 * sec
		a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
		fs.WriteAt(a, all[:s], 0)
		fs.Fsync(a)
		fs.Fsync(fs.Root())
		fs.WriteAt(a, all[s:], s)
		fs.SyncBegin(a, 1)
		fsyncOther(t, fs, "b")
		if !a.syncCommit || fs.syncOnly(a, *now) {
			t.Fatalf("seed %d: setup: syncCommit=%v syncOnly=%v, want true false", seed, a.syncCommit, fs.syncOnly(a, *now))
		}
		fs.Crash()
		got := []byte(fs.Dump()["a"])
		z := 0
		for z < len(got) && got[z] == all[z] {
			z++
		}
		if !bytes.Equal(got[z:], make([]byte, len(got)-z)) {
			t.Fatalf("seed %d: bytes %d-%d are neither the data nor zeros", seed, z, len(got))
		}
		if z < len(got) {
			zt++
		}
	}
	if zt == 0 {
		t.Error("no seed committed a's size over dropped data after a commit inside its fsync (row D3)")
	}
	for _, c := range xfsCommitInWait {
		seen := map[string]int{}
		for seed := uint64(0); seed < pageEndSeeds; seed++ {
			got, live := xfsCommitInWaitTorn(t, seed, c.s, c.n)
			name, ok := pageEndState(got, live, c.s)
			if !ok {
				t.Fatalf("xfs S=%d N=%d seed %d: size %d is neither a prefix of the data nor the durable bytes then zeros", c.s, c.n, seed, len(got))
			}
			seen[name]++
		}
		if !maps.Equal(seen, c.main) {
			t.Errorf("xfs S=%d N=%d, another file's fsync inside a's: states %v, want origin/main's %v (tearOrdered's draws kept)", c.s, c.n, seen, c.main)
		}
	}
}

// xfsCommitInWait are TestPageEndCommitDuringFsync's xfs cells: a durable
// at s, an append of n, a's fsync begun, another file's fsync (a log
// force) while a's waits, a power loss. An ioend of a's fsync logs its
// end as the size before the I/O completes (xfs_end_ioend ->
// xfs_setfilesize -> xfs_trans_commit, fs/xfs/xfs_aops.c:164, :75, :79 on
// 6.18.60), so the log force may make a page end inside the append
// durable with its data written: syncCommit keeps tearOrdered's draws, the
// state counts origin/main gave (fb4ee3a9, job dpr4-probe: 245 of 400
// inside the 6000-byte append, 354 of 400 inside the 40000-byte one,
// 113 of 400 at 57344 inside the 127-byte one).
var xfsCommitInWait = []struct {
	s, n int64          // durable size, append length
	main map[string]int // pageEndState counts over pageEndSeeds on origin/main
}{
	{57341, 6000, map[string]int{"57341": 31, "57344": 20, "61440": 225, "63341": 124}},
	{57341, 40000, map[string]int{"57341": 4, "57344": 5, "61440": 40, "65536": 39, "69632": 47, "73728": 27, "77824": 35, "81920": 36, "86016": 44, "90112": 44, "94208": 37, "97341": 42}},
	{57341, 127, map[string]int{"57341": 139, "57344": 113, "57468": 148}},
}

// xfsCommitInWaitTorn runs one xfsCommitInWait cell's seed and returns a's
// content after the crash and its live content before it.
func xfsCommitInWaitTorn(t *testing.T, seed uint64, s, n int64) (got, live []byte) {
	t.Helper()
	fs, now := tornFS(FSXFS, seed, time.Millisecond)
	*now = 100 * sec
	all := pageEndData(s + n)
	a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
	fs.WriteAt(a, all[:s], 0)
	fs.Fsync(a)
	fs.Fsync(fs.Root())
	fs.WriteAt(a, all[s:], s)
	if fs.SyncBegin(a, 1) == 0 {
		t.Fatalf("xfs seed %d: setup: a's fsync drew no device wait", seed)
	}
	fsyncOther(t, fs, "b")
	fs.Crash()
	return []byte(fs.Dump()["a"]), all
}

// A truncate to 0 and a rewrite, torn inside the file's own fsync alone
// (syncOnly) under ext4, keep tearOrdered's truncate-then-append states
// (C45, C52): the old durable data, the empty file, a page-end prefix of
// the rewrite, or all of it, the size maybe ahead of the kept prefix by a
// zero tail (ext4's sizeAhead coin, row D3: the fsync mapped the blocks).
// tearSynced is for a grown file only: the probe it cites appended to a
// durable file and never truncated, so the truncate path stays as it was
// (the plan's decision 2). Mapped through tearSynced instead, every middle
// draw would take commitSize, which the truncate cleared, and the
// prefixes would collapse into the empty file (mutant M24).
func TestPageEndTruncKept(t *testing.T) {
	const s, n = 5000, 3*4096 - 100
	old := bytes.Repeat([]byte{'o'}, s)
	all := pageEndData(n)
	seen := map[int]int{}
	runs := 0
	for seed := uint64(0); seed < pageEndSeeds; seed++ {
		fs, now := tornFS(FSExt4, seed, time.Millisecond)
		*now = 100 * sec
		a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
		fs.WriteAt(a, old, 0)
		fs.Fsync(a)
		fs.Fsync(fs.Root())
		if e := fs.Truncate(a, 0); e != OK {
			t.Fatal(e)
		}
		fs.WriteAt(a, all, 0)
		if fs.SyncBegin(a, 1) == 0 || a.truncSeq == a.truncDur {
			t.Fatalf("seed %d: setup: a is not a pending truncate-rewrite in its fsync", seed)
		}
		if !fs.syncOnly(a, *now) {
			continue
		}
		runs++
		fs.Crash()
		got := []byte(fs.Dump()["a"])
		if bytes.Equal(got, old) {
			seen[-1]++ // the truncate was not kept
			continue
		}
		z := 0
		for z < len(got) && z < n && got[z] == all[z] {
			z++
		}
		if len(got) > n || !bytes.Equal(got[z:], make([]byte, len(got)-z)) {
			t.Fatalf("seed %d: a is %d bytes, neither the old data nor a prefix of the rewrite and a zero tail", seed, len(got))
		}
		seen[len(got)]++
	}
	if runs < pageEndSeeds/2 {
		t.Fatalf("only %d of %d seeds had a in flight by its own fsync alone", runs, pageEndSeeds)
	}
	wantSizes(t, "ext4 own-fsync truncate-rewrite", seen, -1, 0, 4096, 8192, n)
}

// (f) the marks: a commit sets commitSize, and floorSize when it carries
// (b's fsync, syncCarries), for a file with a dirty append only (not a
// clean one, not under xfs); a's own fsync, a crash and a truncate clear
// both; a crash after a completed fsync is full.
func TestPageEndMarksCleared(t *testing.T) {
	var clk *int64
	setup := func(fsp FSProfile) (*FS, *Inode, *Inode) {
		fs, now := tornFS(fsp, 1, time.Millisecond)
		*now, clk = 100*sec, now
		a := mustOpen(t, fs, "a", OpenFlags{Create: true, Write: true})
		c := mustOpen(t, fs, "c", OpenFlags{Create: true, Write: true}) // clean, durable
		fs.WriteAt(a, pageEndData(57341), 0)
		fs.WriteAt(c, []byte("c"), 0)
		fs.Fsync(a)
		fs.Fsync(c)
		fs.Fsync(fs.Root())
		fs.WriteAt(a, pageEndData(57341 + 127)[57341:], 57341)
		fsyncOther(t, fs, "b")
		return fs, a, c
	}
	if _, a, c := setup(FSXFS); a.commitSize != 0 || c.commitSize != 0 || a.floorSize != 0 || c.floorSize != 0 {
		t.Errorf("xfs: commitSize a=%d c=%d, floorSize a=%d c=%d, want 0 0 0 0 (no commitEnd)", a.commitSize, c.commitSize, a.floorSize, c.floorSize)
	}
	fs, a, c := setup(FSExt4)
	if a.commitSize != 57344 || c.commitSize != 0 || a.floorSize != 57344 || c.floorSize != 0 {
		t.Fatalf("ext4: commitSize a=%d c=%d, floorSize a=%d c=%d, want 57344 0 57344 0 (b's fsync carries)", a.commitSize, c.commitSize, a.floorSize, c.floorSize)
	}
	fs.SyncBegin(a, 1)
	fs.Fsync(a)
	if a.commitSize != 0 || a.floorSize != 0 {
		t.Errorf("own fsync left commitSize %d floorSize %d", a.commitSize, a.floorSize)
	}
	fs.Crash()
	if got := len(fs.Dump()["a"]); got != 57341+127 {
		t.Errorf("crash after a's fsync: size %d, want full %d", got, 57341+127)
	}

	fs, a, _ = setup(FSExt4)
	fs.Crash()
	if a.commitSize != 0 || a.floorSize != 0 {
		t.Errorf("crash left commitSize %d floorSize %d", a.commitSize, a.floorSize)
	}

	// syncCommit: set by a commit during a's fsync wait, cleared by the
	// fsync's end (a failed one too), the file's writeback landing in the
	// wait (persistFile) and a crash.
	for _, end := range []string{"fsync", "failed fsync", "writeback", "crash"} {
		fs, a, _ = setup(FSExt4)
		fs.SyncBegin(a, 1)
		if a.syncCommit {
			t.Fatalf("%s: syncCommit set before any commit in the wait", end)
		}
		fsyncOther(t, fs, "c")
		if !a.syncCommit {
			t.Fatalf("%s: a commit during a's fsync wait left syncCommit false", end)
		}
		if _, m := fs.Clone(rand.New(rand.NewPCG(1, 2))); m(a).commitSize != a.commitSize || !m(a).syncCommit {
			t.Fatalf("%s: Clone lost commitSize (%d, want %d) or syncCommit (%v)", end, m(a).commitSize, a.commitSize, m(a).syncCommit)
		}
		switch end {
		case "fsync":
			fs.Fsync(a)
		case "failed fsync":
			fs.Hook = func(Errno, bool, bool) Errno { return EIO }
			fs.Sync(a)
			fs.Hook = nil
		case "writeback":
			if a.wbAt == 0 {
				t.Fatal("writeback: a has no writeback timer")
			}
			*clk = a.wbAt + 1
			fs.WriteAt(c, []byte("c"), 0) // ticks: a's writeback lands
			if a.wbAt != 0 || a.syncAt != 0 {
				t.Fatalf("writeback: a's writeback did not land (wbAt %d syncAt %d)", a.wbAt, a.syncAt)
			}
		case "crash":
			fs.Crash()
		}
		if a.syncCommit {
			t.Errorf("%s left syncCommit set", end)
		}
	}

	fs, a, _ = setup(FSExt4)
	if e := fs.Truncate(a, 57341+100); e != OK {
		t.Fatal(e)
	}
	if a.commitSize != 0 || a.floorSize != 0 {
		t.Errorf("truncate left commitSize %d floorSize %d", a.commitSize, a.floorSize)
	}
}

// commitEnd is ext4's alone (the fsProfiles table).
func TestPageEndProfiles(t *testing.T) {
	for p := range FSProfile(len(fsProfiles)) {
		if got := fsProfiles[p].commitEnd; got != (p == FSExt4) {
			t.Errorf("%v: commitEnd %v, want %v", p, got, p == FSExt4)
		}
		// syncOnly reads rule 2 alone off a writeback window: a profile
		// that remaps own-fsync tears needs one (flight 0 means always in
		// flight, so no rule-2-only state exists).
		if q := fsProfiles[p]; (q.commitEnd || q.ioendCut) && q.flight == 0 {
			t.Errorf("%v: commitEnd or ioendCut with flight 0", p)
		}
		// tearSynced's zero page reads the sizeAhead coin: a profile whose
		// commits carry a size (commitEnd) must draw it.
		if q := fsProfiles[p]; q.commitEnd && !q.sizeAhead {
			t.Errorf("%v: commitEnd without sizeAhead", p)
		}
	}
}
