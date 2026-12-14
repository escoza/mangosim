package disk

import (
	"bytes"
	"fmt"
	"maps"
	"testing"
	"time"
)

// The torn rule-state table: one test walking every profile and tear outcome through tornRuleState.

// tornRuleState is one side of the property table of TestTornEachFileJudgedAlone:
// how a file stands at a torn crash, named by inFlight's rules.
type tornRuleState int

const (
	tornRuleIdle tornRuleState = iota // no rule: never issued to the device
	tornRuleWb                        // its own writeback due within flight
	tornRuleSync                      // its own fsync waiting on the device
	tornRulePull                      // another file's fsync commit pulled it in
)

func (s tornRuleState) String() string {
	return [...]string{"idle", "rule 1", "rule 2", "rule 3"}[s]
}

// tornStand leaves file in in state st at the crash time T: the writeback
// timer the write armed (dirtied) is set due within flight for rule 1 and far
// past it for every other state, the pull mark the trigger fsync's commit set
// on every loose file (pullLoose) is kept only for rule 3, and the device-wait
// mark SyncBegin set only for rule 2. tornAssert checks the result off the
// fields, so a mark the API path did not set fails the test there instead of
// passing vacuously.
func tornStand(in *Inode, st tornRuleState, T int64) {
	fl := int64(fsProfiles[FSExt4].flight)
	in.wbAt = T + 10*fl // armed at the write, far from due at the crash
	if st == tornRuleWb {
		in.wbAt = T + fl/2
	}
	if st != tornRulePull {
		in.pullAt = 0
	}
	if st != tornRuleSync {
		in.syncAt = 0
	}
}

// tornAssert fails unless in, read off its fields alone (never through
// ownFlight or inFlight, the predicates under test: a mutant of theirs must
// not be able to make the setup pass), is a written loose file standing
// exactly in state st at the crash time T.
func tornAssert(t *testing.T, who string, in *Inode, st tornRuleState, T int64, seed uint64) {
	t.Helper()
	fl := int64(fsProfiles[FSExt4].flight)
	if !in.sizeLoose() || len(in.data) == 0 {
		t.Fatalf("seed %d: setup: %s is not a written loose file (data=%d dur=%d)", seed, who, len(in.data), len(in.dur))
	}
	marks := fmt.Sprintf("wbAt-T=%d syncAt=%d pullAt-T=%d", in.wbAt-T, in.syncAt, in.pullAt-T)
	switch st {
	case tornRuleIdle:
		if in.syncAt != 0 || in.pullAt != 0 || in.wbAt-T <= fl {
			t.Fatalf("seed %d: setup: %s should be idle, has %s", seed, who, marks)
		}
	case tornRuleWb:
		if in.syncAt != 0 || in.pullAt != 0 || in.wbAt == 0 || in.wbAt-T > fl {
			t.Fatalf("seed %d: setup: %s should be rule 1 alone, has %s", seed, who, marks)
		}
	case tornRuleSync:
		if in.syncAt != T || in.pullAt != 0 || in.wbAt-T <= fl {
			t.Fatalf("seed %d: setup: %s should be rule 2 alone, has %s", seed, who, marks)
		}
	case tornRulePull:
		if in.syncAt != 0 || in.pullAt != T || in.wbAt-T <= fl {
			t.Fatalf("seed %d: setup: %s should be rule 3 alone, has %s", seed, who, marks)
		}
	}
}

// tornTableSize is one durable-size shape of TestTornEachFileJudgedAlone's
// files: dur durable bytes, then app appended loose bytes. The ahead bound's
// value (tearOrdered, disk.go) is the subject's dur rounded up to the page,
// and the wrong-subject mutants of it read another file's dur, so the table
// varies dur on both sides (review r3, blocking 1): none at all (a 43-byte
// never-fsynced file, litmus B5's bucket.Meta), and shapes whose bound binds
// at a non-zero page — the subject is TestTearOrderedAheadBound case e's
// (3584 durable bytes, a 1024-byte append crossing into a new block: the
// last allocated page ends at 4096), the sibling one page plus 100 bytes
// (4196) with a 43-byte append, whose rounded end 8192 lies past every limit
// in the table, so a bound value read off it never binds.
type tornTableSize struct {
	name     string
	dur, app int
}

var (
	tornSzNone  = tornTableSize{"none", 0, 43}       // no durable data
	tornSzCross = tornTableSize{"cross", 3584, 1024} // the bound binds at 4096, a non-zero page
	tornSzPaged = tornTableSize{"paged", 4196, 43}   // past a page: rounds to 8192
)

// tornTableCell is one cell of TestTornEachFileJudgedAlone: the subject in state
// subj with durable shape subjSize, beside a sibling in state sib with shape
// sibSize when withSib (without one is the alone reference), the subject
// sorting before (subjFirst) or after the sibling in Crash's inode order.
type tornTableCell struct {
	subj, sib         tornRuleState
	subjSize, sibSize tornTableSize
	subjFirst         bool
	withSib           bool
}

// tornTableRun builds one crash of the table: the subject s, standing in
// state subj with the durable shape subjSize (its durable prefix written and
// fsynced, then its loose append), beside a sibling b in state sib with
// shape sibSize when withSib, the subject sorting before or after the
// sibling in Crash's inode order, and returns s's crash state (tornSig). The
// trigger file's fsync is rule 3's real source (its commit pulls every loose
// file in), and everything runs at one instant T, so the crash sees exactly
// the marks tornStand leaves.
func tornTableRun(t *testing.T, seed uint64, c tornTableCell) string {
	t.Helper()
	const T = 100 * sec
	fs, now := tornFS(FSExt4, seed, time.Millisecond)
	*now = T
	var s, b *Inode
	if c.withSib && c.subjFirst {
		s, b = mustOpen(t, fs, "s", create), mustOpen(t, fs, "b", create)
	} else if c.withSib {
		b, s = mustOpen(t, fs, "b", create), mustOpen(t, fs, "s", create)
	} else {
		s = mustOpen(t, fs, "s", create)
	}
	trig := mustOpen(t, fs, "t", create)
	prefix := func(in *Inode, sz tornTableSize, fill byte) {
		if sz.dur > 0 {
			fs.WriteAt(in, bytes.Repeat([]byte{fill}, sz.dur), 0)
			fs.Fsync(in) // the durable prefix: the bytes the bound rounds up
		}
	}
	prefix(s, c.subjSize, 'S')
	if c.withSib {
		prefix(b, c.sibSize, 'B')
	}
	fs.Fsync(fs.Root()) // the names are durable; the journal empties
	data := bytes.Repeat([]byte{'S'}, c.subjSize.dur+c.subjSize.app)
	fs.WriteAt(s, data[c.subjSize.dur:], int64(c.subjSize.dur))
	if c.withSib {
		fs.WriteAt(b, bytes.Repeat([]byte{'B'}, c.sibSize.app), int64(c.sibSize.dur))
	}
	fs.WriteAt(trig, []byte("t"), 0)
	fs.Fsync(trig) // its commit pulls every loose file in (rule 3's source)
	if c.subj == tornRuleSync && fs.SyncBegin(s, 1) == 0 {
		t.Fatalf("seed %d: setup: SyncBegin(s) gave no device wait", seed)
	}
	if c.withSib && c.sib == tornRuleSync && fs.SyncBegin(b, 1) == 0 {
		t.Fatalf("seed %d: setup: SyncBegin(b) gave no device wait", seed)
	}
	tornStand(s, c.subj, T)
	tornAssert(t, "the subject s", s, c.subj, T, seed)
	if c.withSib {
		tornStand(b, c.sib, T)
		tornAssert(t, "the sibling b", b, c.sib, T, seed)
		if c.subjFirst != (s.Ino < b.Ino) {
			t.Fatalf("seed %d: setup: s.Ino=%d b.Ino=%d, want the subject %s", seed, s.Ino, b.Ino, map[bool]string{true: "first", false: "last"}[c.subjFirst])
		}
	}
	fl := int64(fsProfiles[FSExt4].flight)
	// persistFile cleared the trigger's own timer (wbAt 0 = none), so the
	// trigger stands idle: no mark a scan over the files could misread.
	if len(trig.dur) != 1 || trig.sizeLoose() || trig.syncAt != 0 || trig.pullAt != 0 || (trig.wbAt != 0 && trig.wbAt-T <= fl) {
		t.Fatalf("seed %d: setup: the trigger is not durable and idle (dur=%d loose=%v wbAt-T=%d syncAt=%d pullAt=%d)",
			seed, len(trig.dur), trig.sizeLoose(), trig.wbAt-T, trig.syncAt, trig.pullAt)
	}
	fs.Crash()
	return tornSig([]byte(fs.Dump()["s"]), data)
}

// tornTableWant is the set of crash states the subject in state subj with
// size sz reaches, pinned from the bound's semantics — the numbers below are
// the shapes' arithmetic (the page is the ext4 profile's 4 KiB, the sector
// 512 B), not any run's output, and code that disagrees fails here: an idle
// file is never torn and keeps its durable prefix, or that prefix with zeros
// up to the size the trigger's fsync's commit carried (commitFloor: the
// durable size rounded up to the page, 4096 for the crossed file; the prefix
// alone on the seeds still in their map window, mapWait); a file pulled in by
// rule 3 with no durable data keeps nothing at all (pulledUnmapped: no
// allocated block, so the commit carries its size only); any other file in
// flight keeps whole prefixes of its append too, the full file included; the
// sizeAhead coin may additionally commit the size over dropped appended
// sectors that end within ahead — ahead is the durable size rounded up to
// the page for a file pulled in by rule 3 (for the crossed file the
// in-block tail ending at its page's end 4096) and the whole append for the
// file's own writeback in flight (rule 1), which reaches the new block's
// end 4608 over dropped data too. A file torn inside its own fsync alone
// (rule 2, syncOnly; the trigger's commit landed before the fsync began)
// keeps old, the size the trigger's commit carried (Inode.commitSize: the
// durable size rounded up to the page, 0 with no durable data) with that
// page's appended bytes written or zero, or full (tearSynced).
func tornTableWant(subj tornRuleState, sz tornTableSize) map[string]bool {
	m := func(pairs ...[2]int) map[string]bool {
		w := map[string]bool{}
		for _, p := range pairs {
			w[fmt.Sprintf("%d/%d", p[0], p[1])] = true
		}
		return w
	}
	full := sz.dur + sz.app
	if sz.dur == 0 {
		switch subj {
		case tornRuleIdle:
			return m([2]int{0, 0})
		case tornRulePull:
			return m([2]int{0, 0})
		case tornRuleSync:
			return m([2]int{0, 0}, [2]int{full, full})
		}
		return m([2]int{0, 0}, [2]int{full, full}, [2]int{full, 0})
	}
	pg := (sz.dur + 4095) / 4096 * 4096 // the crossed shape's last allocated page end: 4096
	switch subj {
	case tornRuleIdle:
		return m([2]int{sz.dur, sz.dur}, [2]int{min(full, pg), sz.dur})
	case tornRulePull:
		return m([2]int{sz.dur, sz.dur}, [2]int{pg, sz.dur}, [2]int{pg, pg}, [2]int{full, full})
	case tornRuleSync:
		return m([2]int{sz.dur, sz.dur}, [2]int{pg, sz.dur}, [2]int{pg, pg}, [2]int{full, full})
	}
	return m([2]int{sz.dur, sz.dur}, [2]int{pg, sz.dur}, [2]int{pg, pg},
		[2]int{full, full}, [2]int{full, sz.dur}, [2]int{full, pg})
}

// tornTableStates runs the table's seeds for one cell and returns the
// subject's set of crash states, failing on any state the subject's own
// state and size cannot reach (tornTableWant): whole prefixes only, and a
// size committed over dropped sectors ending within ahead — the whole append
// for the file's own writeback (rule 1), the committed page's end for its
// own fsync alone after another commit (rule 2, tearSynced), the last
// allocated page's end for
// a rule-3 pull, nothing at all for an idle file and for a rule-3 pull with
// no durable data (pulledUnmapped). The seed count must keep
// every state of the alone pins present in every cell (the rarest, the
// crossed own-I/O file's 4608/3584, falls on about 27 of 512 seeds; 64
// missed it), so the set equality is a property of the code, not of the
// sample.
func tornTableStates(t *testing.T, c tornTableCell) map[string]bool {
	t.Helper()
	allowed := tornTableWant(c.subj, c.subjSize)
	const n = 512
	states := map[string]bool{}
	for seed := uint64(0); seed < n; seed++ {
		sig := tornTableRun(t, seed, c)
		if !allowed[sig] {
			where := "with no sibling"
			if c.withSib {
				where = fmt.Sprintf("sibling %s %s, subject %s", c.sib, c.sibSize.name, map[bool]string{true: "first", false: "last"}[c.subjFirst])
			}
			t.Fatalf("seed %d: a torn crash left the %s subject (%s, %s) in state %s, outside the states its own marks and size reach %v",
				seed, c.subj, c.subjSize.name, where, sig, allowed)
		}
		states[sig] = true
	}
	return states
}

// TestTornEachFileJudgedAlone is the property table of the wrong-subject or
// any/all class at ownFlight, inFlight and the ahead bound (reviews r2 and
// r3, blocking 1), which one-case fixes let survive three times (X4 in round
// 1; M14c, X4r1, M17r3 and M18r1 in round 2; Bds, a bound value read off
// another file's durable size, in round 3): a torn crash judges each file on
// its own marks and its own durable size alone. Axes: the subject's state
// (idle, rule 1, rule 2, rule 3) x the subject's durable size (none; the
// crossed shape whose bound binds at the non-zero page 4096) x the sibling's
// state (a loose idle file, or one in flight by each rule) x the sibling's
// durable size (none; one page plus 100 bytes, whose rounded end lies past
// every limit in the table) x both crash sort orders. For each cell the
// subject's set of crash states over the seeds equals the set the subject
// alone reaches at its own size (computed by that alone run, not
// hard-coded), and each alone set is pinned per state and size from the
// bound's semantics (tornTableWant). So any predicate or bound value that
// reads another file's marks or durable size — the always-idle trigger is
// one of the inodes such a scan ranges over, so it moves the alone set off
// its pin — fails here, as does any bound that reads the subject when its
// own I/O is in flight or tears it when idle. Crash clears each file's
// marks and rebuilds its data from its durable bytes as it reaches it
// (disk.go), so only the subject-first cells are the live probe for reads
// of another file's state: a subject sorted last is judged after its
// sibling has already been torn down to its durable bytes.
func TestTornEachFileJudgedAlone(t *testing.T) {
	for _, subjSz := range []tornTableSize{tornSzNone, tornSzCross} {
		for _, subj := range []tornRuleState{tornRuleIdle, tornRuleWb, tornRuleSync, tornRulePull} {
			alone := tornTableStates(t, tornTableCell{subj: subj, subjSize: subjSz})
			if want := tornTableWant(subj, subjSz); !maps.Equal(alone, want) {
				t.Fatalf("subject %s (%s) with no sibling: crash states %v, want %v", subj, subjSz.name, alone, want)
			}
			for _, sibSz := range []tornTableSize{tornSzNone, tornSzPaged} {
				for _, sib := range []tornRuleState{tornRuleIdle, tornRuleWb, tornRuleSync, tornRulePull} {
					for _, subjFirst := range []bool{true, false} {
						order := map[bool]string{true: "first", false: "last"}[subjFirst]
						t.Run(fmt.Sprintf("subject %s %s, sibling %s %s, subject %s", subj, subjSz.name, sib, sibSz.name, order), func(t *testing.T) {
							got := tornTableStates(t, tornTableCell{subj: subj, subjSize: subjSz, sib: sib, sibSize: sibSz, subjFirst: subjFirst, withSib: true})
							if !maps.Equal(got, alone) {
								t.Errorf("crash states %v, want the alone set %v: the crash judged the subject on another file's marks or durable size", got, alone)
							}
						})
					}
				}
			}
		}
	}
}
