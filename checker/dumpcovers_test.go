package checker

import (
	"fmt"
	"strconv"
	"testing"
)

// rng is the index range a..b, inclusive (empty when b < a).
func rng(a, b uint64) []uint64 {
	var out []uint64
	for i := a; i <= b; i++ {
		out = append(out, i)
	}
	return out
}

// all concatenates index ranges.
func all(parts ...[]uint64) []uint64 {
	var out []uint64
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// held is a finished dump block of n0 announcing first..last with snap and
// holding one entry per index in idxs, nothing else.
func held(first, last, snap uint64, idxs ...uint64) *Dump {
	d := &Dump{First: first, Last: last, Commit: last, Applied: last, Snap: snap, Log: map[uint64]logEnt{}, FSM: "{}"}
	for _, i := range idxs {
		d.Log[i] = logEnt{2, "0", fmt.Sprintf("%08x", i)}
	}
	return d
}

// appliedTo is d announcing applied = a. held sets applied = last, as the
// guests write it (both keep snap <= applied), so a row on that bound sets
// its own.
func appliedTo(d *Dump, a uint64) *Dump {
	d.Applied = a
	return d
}

// dumpCovers's rule (SPEC.md invariant 22): every index above snap must be
// held, an index in first..snap may be missing (the snapshot covers it, and
// only when snap <= applied: both guests keep that order, so a snap above
// applied covers nothing), no index outside first..last, snap=0 is no
// snapshot, and an empty log announcing a nonzero range is refused whatever
// snap says. The numbers are the triaged shape: first=133 last=344 snap=193,
// the node's old suffix 133..148, a gap 149..193, then 194..344.
func TestDumpCovers(t *testing.T) {
	const first, last, snap = uint64(133), uint64(344), uint64(193)
	shape := all(rng(first, 148), rng(snap+1, last))
	full := rng(first, last)
	except := func(skip uint64) []uint64 {
		var out []uint64
		for _, i := range full {
			if i != skip {
				out = append(out, i)
			}
		}
		return out
	}
	for _, tc := range []struct {
		name string // the row's name
		d    *Dump
		want bool   // dumpCovers's verdict
		why  string // the rule the row pins
	}{
		// A hole at or below snap is covered by the snapshot.
		{"hole ends at snap", held(first, last, snap, shape...), true, "idx <= snap: at the boundary"},
		{"hole ends at snap-1", held(first, last, snap, all(rng(first, 148), rng(snap, last))...), true, "idx <= snap: one below"},
		{"hole starts at first", held(first, last, snap, rng(snap+1, last)...), true, "first..snap may all be missing"},
		{"two holes, both at or below snap", held(first, last, snap, all(rng(first, 140), rng(145, 148), rng(snap+1, last))...), true, "each hole judged on its own"},
		{"hole of one index below snap", held(first, last, snap, except(170)...), true, "a single missing index is a hole"},
		{"snap = first, hole at first", held(first, last, first, rng(first+1, last)...), true, "snap = first: the hole is first alone"},
		{"snap = last, everything above 148 missing", held(first, last, last, rng(first, 148)...), true, "snap >= last: every index may be missing"},
		{"snap > last, only the ends held", appliedTo(held(first, 148, snap, first, 148), snap), true, "snap > last: every index may be missing, applied = snap as a restored node writes it"},
		{"snap = 1, hole at 1", held(1, 3, 1, 2, 3), true, "Snap > 0: the smallest snapshot allows its own index"},
		// A snapshot covers a hole only up to applied: both guests keep
		// snap <= applied, so snap > applied is a block the guest does not
		// write, and no index is covered. applied at snap-1, snap and snap+1,
		// each with a hole ending at snap-1 and at snap.
		{"applied = snap, hole ends at snap-1", appliedTo(held(first, last, snap, all(rng(first, 148), rng(snap, last))...), snap), true, "snap <= applied: at the boundary"},
		{"applied = snap, hole ends at snap", appliedTo(held(first, last, snap, shape...), snap), true, "snap <= applied: at the boundary"},
		{"applied = snap+1, hole ends at snap-1", appliedTo(held(first, last, snap, all(rng(first, 148), rng(snap, last))...), snap+1), true, "snap <= applied: one below"},
		{"applied = snap+1, hole ends at snap", appliedTo(held(first, last, snap, shape...), snap+1), true, "snap <= applied: one below"},
		{"applied = snap-1, hole ends at snap-1", appliedTo(held(first, last, snap, all(rng(first, 148), rng(snap, last))...), snap-1), false, "snap <= applied: one above"},
		{"applied = snap-1, hole ends at snap", appliedTo(held(first, last, snap, shape...), snap-1), false, "snap <= applied: one above"},
		{"snap = last, applied below snap", appliedTo(held(first, last, last, rng(first, 148)...), 150), false, "snap >= last covers nothing above applied"},
		{"applied = snap-1, full range", appliedTo(held(first, last, snap, full...), snap-1), true, "the bound is on holes: a full log needs no cover"},
		// A full log is clean whatever snap says.
		{"full range, snap = 0", held(first, last, 0, full...), true, "control"},
		{"full range, snap below first", held(first, last, first-1, full...), true, "control"},
		{"full range, snap in the middle", held(first, last, snap, full...), true, "control"},
		{"full range, snap = last", held(first, last, last, full...), true, "control"},
		{"full range, snap > last", appliedTo(held(first, 148, snap, rng(first, 148)...), snap), true, "control"},
		{"empty log", held(0, 0, 0), true, "first=0 last=0 with no LOG line"},
		// A hole above snap is not covered.
		{"hole ends at snap+1", held(first, last, snap, all(rng(first, 148), rng(snap+2, last))...), false, "idx <= snap: one above"},
		{"hole at snap+1 alone", held(first, last, snap, except(snap+1)...), false, "the first index above snap is required"},
		{"last index missing above snap", held(first, last, snap, all(rng(first, 148), rng(snap+1, last-1))...), false, "idx <= last: the last index is required"},
		{"one hole at or below snap plus one above", held(first, last, snap, all(rng(first, 148), rng(snap+1, 200), rng(202, last))...), false, "a covered hole does not cover another"},
		{"snap = first, hole above snap", held(first, last, first, all(rng(first+1, 200), rng(202, last))...), false, "the rule is the same with snap = first"},
		{"snap = 0 with a hole", held(first, last, 0, shape...), false, "Snap > 0: no snapshot, today's rule"},
		{"snap = 0, hole at 1", held(1, 3, 0, 2, 3), false, "no snapshot: index 1 required"},
		{"snap = 0, index 0 missing", held(0, 5, 0, rng(1, 5)...), false, "no snapshot: today's rule exactly, index 0 included"},
		{"snap = 0, index 0 held", held(0, 5, 0, rng(0, 5)...), true, "no snapshot: today's rule exactly"},
		// An index outside first..last is a format disagreement.
		{"extra index above last", held(first, last, snap, all(shape, []uint64{last + 1})...), false, "idx > last: at the boundary"},
		{"extra index below first", held(first, last, snap, all([]uint64{first - 1}, shape)...), false, "idx < first: at the boundary"},
		{"extra index above last, full log", held(first, last, snap, all(full, []uint64{last + 1})...), false, "an extra index with no hole"},
		{"extra index below first, snap above it", held(first, last, snap, all([]uint64{first - 1}, full)...), false, "an extra index under the snapshot's range is still outside"},
		// An impossible range, and an empty log announcing a nonzero range.
		{"empty log announcing a nonzero range", held(5, 7, 0), false, "no LOG line at all"},
		{"empty log announcing a nonzero range, snap above last", held(5, 7, 7), false, "an empty log is refused whatever snap says"},
		{"last before first", held(7, 5, 0), false, "impossible range"},
		{"first=0 last=0 with a LOG line", held(0, 0, 0, 5), false, "entries with first=0 last=0"},
	} {
		if got := dumpCovers(tc.d); got != tc.want {
			t.Errorf("%s (%s): dumpCovers = %v, want %v", tc.name, tc.why, got, tc.want)
		}
	}
}

// The triaged shape through the report: n0's latest dump announces
// first=133 last=344 snap=193 and holds 133..148 and 194..344, the gap is
// under its snapshot; n1 and n2 hold the full range. The report is clean:
// no violation, nothing unreadable or inconclusive, and the same summary as
// for the same log with n0's hole filled.
func TestSnapshotHoleDumpIsClean(t *testing.T) {
	const first, last, snap = 133, 344, 193
	block := func(who string, idxs []int) []string {
		logs := make([][4]string, len(idxs))
		for i, idx := range idxs {
			logs[i] = [4]string{strconv.Itoa(idx), "2", "0", fmt.Sprintf("%08x", idx)}
		}
		return dlines(19, who, first, last, last, snap, logs...)
	}
	var full, holed []int
	for i := first; i <= last; i++ {
		full = append(full, i)
		if i <= 148 || i > snap {
			holed = append(holed, i)
		}
	}
	ctl := check(t, cat(base(), block("n0.0", full), block("n1.0", full), block("n2.0", full))...)
	r := check(t, cat(base(), block("n0.0", holed), block("n1.0", full), block("n2.0", full))...)
	for _, x := range []struct {
		name string
		r    *Report
	}{{"hole filled", ctl}, {"hole under the snapshot", r}} {
		if !x.r.OK() || len(x.r.Unreadable) != 0 || len(x.r.Inconclusive()) != 0 || x.r.Dumps != 3 {
			t.Errorf("%s: violations %v, unreadable %q, inconclusive %q, dumps %d", x.name, Texts(x.r.Violations), x.r.Unreadable, x.r.Inconclusive(), x.r.Dumps)
		}
	}
	if r.Summary() != ctl.Summary() {
		t.Errorf("summary with the hole:\n%s\nwant the summary with the hole filled:\n%s", r.Summary(), ctl.Summary())
	}
}

// A snapshot above applied covers nothing: both guests keep snap <= applied,
// so the block is one the guest does not write. n0 announces first=133
// last=344 commit=150 applied=150 snap=344 and holds only LOG 133 and 344
// (the review's probe): "incomplete dump", inconclusive, never clean. The
// same LOG lines with applied = snap, and the same applied with every index
// held, stay clean; n1 and n2 hold the full range throughout, under a
// snapshot at 344: their log starts at 133, so without the snapshot the
// acked write of base() at index 5 would be truncated away on every node but
// n0, and "acked write lost everywhere" would flag it whenever n0 does not
// cover it either (checkAckedEverywhere).
func TestSnapAboveAppliedDumpIsInconclusive(t *testing.T) {
	const first, last, snap = 133, 344, 344
	logs := func(idxs ...int) [][4]string {
		out := make([][4]string, len(idxs))
		for i, idx := range idxs {
			out[i] = [4]string{strconv.Itoa(idx), "2", "0", fmt.Sprintf("%08x", idx)}
		}
		return out
	}
	var full []int
	for i := first; i <= last; i++ {
		full = append(full, i)
	}
	others := cat(
		dlines(19, "n1.0", first, last, last, snap, logs(full...)...),
		dlines(19, "n2.0", first, last, last, snap, logs(full...)...),
	)
	ends := logs(first, last)
	r := check(t, cat(base(), dlines(19, "n0.0", first, last, 150, snap, ends...), others)...)
	wantInconclusive(t, "snap above applied", r, "incomplete dump: n0 announced first=133 last=344 snap=344, its LOG lines hold 2 indices (every index in first..last must be held: snap=344 is above applied=150, a block the guest does not write)")
	for _, tc := range []struct {
		name string   // the row's name
		d    []string // n0's block
	}{
		{"applied = snap", dlines(19, "n0.0", first, last, last, snap, ends...)},
		{"applied below snap, hole filled", dlines(19, "n0.0", first, last, 150, snap, logs(full...)...)},
	} {
		r := check(t, cat(base(), tc.d, others)...)
		if !r.OK() || len(r.Unreadable) != 0 || len(r.Inconclusive()) != 0 {
			t.Errorf("%s: violations %v, unreadable %q, inconclusive %q", tc.name, Texts(r.Violations), r.Unreadable, r.Inconclusive())
		}
	}
}

// The reason text at the boundary of checkLatestDumps's `snap > applied`:
// the probe shape above with applied fixed at 150 and snap moved across it.
// n0 holds only LOG 133 and 344, so every row is an incomplete dump and the
// verdict is the same; only the rule in brackets changes, at equality
// already. With snap <= applied the snapshot covers 133..snap and the hole
// is above it; with snap = applied + 1 nothing is covered. Each row pins
// the whole reason: a mutant that moves the comparison (`snap > applied+1`
// or `snap >= applied`) keeps the verdict at the boundary and only swaps
// the text. n1 and n2 hold the full range throughout, under a snapshot at
// 344.
func TestSnapAboveAppliedReasonAtBoundary(t *testing.T) {
	const first, last, applied = 133, 344, 150
	logs := func(idxs ...int) [][4]string {
		out := make([][4]string, len(idxs))
		for i, idx := range idxs {
			out[i] = [4]string{strconv.Itoa(idx), "2", "0", fmt.Sprintf("%08x", idx)}
		}
		return out
	}
	var full []int
	for i := first; i <= last; i++ {
		full = append(full, i)
	}
	// The snapshot is the sibling test's reason: n1 and n2 start at 133, so
	// without it the acked write of base() at index 5 is truncated away on
	// every node but n0, and "acked write lost everywhere" flags it whenever
	// n0 does not cover it either (checkAckedEverywhere). Only n0's block
	// changes across the rows; the assertion is n0's reason.
	others := cat(
		dlines(19, "n1.0", first, last, last, last, logs(full...)...),
		dlines(19, "n2.0", first, last, last, last, logs(full...)...),
	)
	ends := logs(first, last)
	for _, tc := range []struct {
		name string // the row's name
		snap int    // n0's snapshot index
		want string // the whole reason, as Unreadable holds it
	}{
		{"snap = applied - 1", applied - 1, "incomplete dump: n0 announced first=133 last=344 snap=149, its LOG lines hold 2 indices (every index above snap=149 must be held, and none outside the range)"},
		{"snap = applied", applied, "incomplete dump: n0 announced first=133 last=344 snap=150, its LOG lines hold 2 indices (every index above snap=150 must be held, and none outside the range)"},
		{"snap = applied + 1", applied + 1, "incomplete dump: n0 announced first=133 last=344 snap=151, its LOG lines hold 2 indices (every index in first..last must be held: snap=151 is above applied=150, a block the guest does not write)"},
	} {
		r := check(t, cat(base(), dlines(19, "n0.0", first, last, applied, tc.snap, ends...), others)...)
		wantInconclusive(t, tc.name, r, tc.want)
		if inc := r.Inconclusive(); len(inc) == 0 || inc[0] != tc.want {
			t.Errorf("%s: reason = %q, want exactly %q", tc.name, inc, tc.want)
		}
	}
}
