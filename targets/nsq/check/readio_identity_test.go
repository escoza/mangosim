package check

// Round 4 of rule 5 (review r3's R3-1 and R3-2): a data file's name is not
// its identity. go-diskqueue reuses a file number when a power loss lands
// between handleReadError's rename and its metadata sync, so the write-file
// timeline keys files by identity (timeline, fileID), and the channel
// queue's span keeps its upper end.

import (
	"strings"
	"testing"
)

// readWhy is the substring every rule-5 excuse reason carries.
const readWhy = " data file (input/output error)"

// reuse100617 is review r3's S4 on seed 100617 with addLostAt's 60
// synthetic losses acked at 7.1055 into the old 000000: an earlier event A
// on 000000 in incarnation 3 at 10.9 (its own EIO, jump and K=1 depth line),
// then, unless direct, a writeOne() of 000001 at 10.95; after inc 3's power
// loss, inc 4 reopens a fresh 000000 at 11.4 (stale metadata), and the
// recorded event B (K=170) at 12.022634284 is on that fresh file. fresh of
// the synthetic losses (the last ones) are retimed to 11.5: acked into the
// fresh 000000.
func reuse100617(t *testing.T, direct bool, fresh int) []string {
	t.Helper()
	ls := addLostAt(load(t, "read-eio-100617"), 60+fresh, "7.105500900")
	for k := 60; k < 60+fresh; k++ {
		id := "zz-" + string(rune('a'+k/26)) + string(rune('a'+k%26))
		ls = edit(ls, func(l string) []string {
			if strings.HasSuffix(l, " id="+id) && strings.Contains(l, "| EV pub.") {
				return keep("11.500000000" + strings.TrimPrefix(l, "7.105500900"))
			}
			return keep(l)
		})
	}
	evA := []string{
		"10.900000000 n0.3  disk: EIO read ino=4 off=0",
		"10.900000000 n0.3  | nsqd ERROR: DISKQUEUE(t) reading at 0 of /data/t.diskqueue.000000.dat - read /data/t.diskqueue.000000.dat: input/output error",
		"10.900000000 n0.3  | nsqd WARNING: DISKQUEUE(t) jump to next file and saving bad file as /data/t.diskqueue.000000.dat.bad",
		"10.900000000 n0.3  | nsqd ERROR: DISKQUEUE(t) positive depth at tail (1), data loss, resetting 0...",
	}
	if !direct {
		evA = append(evA, "10.950000000 n0.3  | nsqd INFO: DISKQUEUE(t): writeOne() opened /data/t.diskqueue.000001.dat")
	}
	ins := -1
	for i, l := range ls {
		if strings.HasPrefix(l, "11.095939927 n0.3  KILL (power loss)") {
			ins = i
		}
	}
	if ins < 0 {
		t.Fatal("read-eio-100617: no inc 3 power loss line")
	}
	ls = append(append(append([]string{}, ls[:ins]...), evA...), ls[ins:]...)
	return after(ls, "11.361088984 n0.4  spawn", "11.400000000 n0.4  | nsqd INFO: DISKQUEUE(t): writeOne() opened /data/t.diskqueue.000000.dat")
}

// R3-1: event B on the fresh 000000 excuses nothing acked into the old
// 000000 — A's K=1 is all the old file's 201 rule-5 candidates (the 141 of
// the fixture plus the 60 synthetic; rule 1's 29 stay excused) can draw on,
// so 200 stay violations: 201 - 1, less the 2 of inFlight100617's 3 that
// A's K=1 leaves to rule 1's in-flight form (198, and 2 more excused). Messages acked into the fresh file (the
// positive control, 5 retimed to 11.5) are B's to excuse. The direct form
// (no 000001 between: the writer reopens the abandoned name at once) gives
// the same counts; without A the reopen is the same file and B's K=170
// covers the old file (the control: 31 = 201 - 170; the 31 are c0-94 and
// c1-87, which passed refuses, and 29 over the budget, see
// TestReviewProbeSlack).
func TestReadEIOFileNameReuse(t *testing.T) {
	for _, c := range []struct {
		name          string
		ls            []string
		viol, excused int
		rule5         int
	}{
		{"S4: A on the old 000000, 000001, fresh 000000, B", reuse100617(t, false, 0), 198, 32, 1},
		{"S4 + 5 acked into the fresh 000000", reuse100617(t, false, 5), 198, 37, 6},
		{"S4 direct reopen (no 000001)", reuse100617(t, true, 0), 198, 32, 1},
		{"S4 direct reopen + 5 acked into the fresh 000000", reuse100617(t, true, 5), 198, 37, 6},
		{"control: no A, no reopen (the 60 slack losses only)", addLostAt(load(t, "read-eio-100617"), 60, "7.105500900"), 31, 199, 170},
	} {
		r := Check(join(c.ls), Config{Servers: 1})
		if got, ex, r5 := violations(r, "ack-without-effect"), len(r.Excused), excusedWith(r, readWhy); got != c.viol || ex != c.excused || r5 != c.rule5 {
			t.Errorf("%s: want %d violations, %d excused, %d by rule 5; got %d, %d, %d (%s)", c.name, c.viol, c.excused, c.rule5, got, ex, r5, r.Summary())
		}
	}
	// A second read error on the old name, after A abandoned it and before the
	// fresh file exists, reads no file the timeline knows: it excuses nothing
	// (its own K=50 would otherwise cover 50 of the old file's losses).
	e2 := after(reuse100617(t, false, 0), "10.950000000 n0.3  | nsqd INFO: DISKQUEUE(t): writeOne() opened",
		"11.000000000 n0.3  disk: EIO read ino=4 off=0",
		"11.000000000 n0.3  | nsqd ERROR: DISKQUEUE(t) reading at 0 of /data/t.diskqueue.000000.dat - read /data/t.diskqueue.000000.dat: input/output error",
		"11.000000000 n0.3  | nsqd WARNING: DISKQUEUE(t) jump to next file and saving bad file as /data/t.diskqueue.000000.dat.bad",
		"11.000000000 n0.3  | nsqd ERROR: DISKQUEUE(t) positive depth at tail (50), data loss, resetting 0...")
	if n := len(newCaveats(join(e2), 1).reads); n != 3 {
		t.Fatalf("E2: want 3 valid events (A, E2, B); got %d", n)
	}
	r := Check(join(e2), Config{Servers: 1})
	if got, r5 := violations(r, "ack-without-effect"), excusedWith(r, readWhy); got != 198 || r5 != 1 {
		t.Errorf("E2 on the abandoned name: want 198 violations, 1 by rule 5; got %d, %d (%s)", got, r5, r.Summary())
	}
	// No writeOne() line of the topic's queue at all: the timeline names no
	// file, so neither the losses nor the event have an identity, and two
	// unknowns are not one file (fail closed).
	none := dropLines(load(t, "read-eio-100617"), "writeOne() opened /data/t.diskqueue.")
	r = Check(join(none), Config{Servers: 1})
	if got, r5 := violations(r, "ack-without-effect"), excusedWith(r, readWhy); got != 141-inFlight100617 || r5 != 0 {
		t.Errorf("no writeOne lines: want 138 violations, 0 by rule 5; got %d, %d (%s)", got, r5, r.Summary())
	}
}

// R3-2: the channel queue's span runs from max(pub.ok, creation) to the
// event, so a restart skip of t:ch inside it (inc 3's spawn, 12.417937556:
// the re-forwarded backlog went into 000001) leaves the 405 losses of seed
// 3994 unplaced, and the error on t:ch 000000 at 14.085 excuses none.
func TestReadEIO3994ChannelSpanEnd(t *testing.T) {
	ls := after(load(t, "read-eio-3994"), "12.417937556 n0.3  spawn",
		"12.417937556 n0.3  | nsqd WARNING: DISKQUEUE(t:ch) /data/t:ch.diskqueue.000000.dat metadata writePos 100 < file size of 200, skipping to new file")
	r := Check(join(ls), Config{Servers: 1})
	if got, r5 := violations(r, "ack-without-effect"), excusedWith(r, readWhy); got != 405 || r5 != 0 {
		t.Errorf("t:ch skip inside the span: want 405 violations, 0 by rule 5; got %d, %d (%s)", got, r5, r.Summary())
	}
	pl := newCaveats(join(ls), 1)
	created := pl.created
	if w := pl.fileAt(0, chanQueue, created); w.file != "/data/t:ch.diskqueue.000000.dat" {
		t.Fatalf("t:ch at its creation: want 000000; got %+v", w)
	}
	if w := pl.writeFileAt(0, chanQueue, created, secs([]byte("14.085819180"))); w.id != 0 {
		t.Errorf("t:ch span over the skip: want no file; got %+v", w)
	}
}

// The identity rules of timeline and fileID on synthetic timelines of queue
// t on node 0: each row's lines, two times, and whether the file entries at
// them are one identity.
func TestWriteFileIdentity(t *testing.T) {
	// pad9 spells a short time ("1.5") the way the trace does (nine digits).
	pad9 := func(s string) string {
		_, frac, _ := strings.Cut(s, ".")
		return s + strings.Repeat("0", 9-len(frac))
	}
	open := func(at, n string) string {
		return pad9(at) + " n0.0  | nsqd INFO: DISKQUEUE(t): writeOne() opened /data/t.diskqueue." + n + ".dat"
	}
	jump := func(at, bad string) string {
		return pad9(at) + " n0.0  | nsqd WARNING: DISKQUEUE(t) jump to next file and saving bad file as " + bad
	}
	bad0 := "/data/t.diskqueue.000000.dat.bad"
	skip0 := func(at string) string {
		return pad9(at) + " n0.0  | nsqd WARNING: DISKQUEUE(t) /data/t.diskqueue.000000.dat metadata writePos 1 < file size of 2, skipping to new file"
	}
	ns := func(s string) int64 { return secs([]byte(pad9(s))) }
	for _, c := range []struct {
		name string
		ls   []string
		a, b string
		same bool
	}{
		{"a restart's reopen of the same file", []string{open("1.0", "000000"), open("3.0", "000000")}, "2.0", "4.0", true},
		{"the name reopened after its own jump", []string{open("1.0", "000000"), jump("2.0", bad0), open("3.0", "000000")}, "1.5", "3.5", false},
		{"a jump and a reopen of one instant", []string{open("1.0", "000000"), jump("5.0", bad0), open("5.0", "000000")}, "1.5", "5.5", false},
		{"the name reached again after another file", []string{open("1.0", "000000"), open("2.0", "000001"), open("3.0", "000000")}, "1.5", "3.5", false},
		{"a jump that names no .bad file ends the current file", []string{open("1.0", "000000"), jump("2.0", "/data/t.diskqueue.000001.dat"), open("3.0", "000000")}, "1.5", "3.5", false},
		{"a jump naming another queue's file ends the current file", []string{open("1.0", "000000"), jump("2.0", "/data/x.diskqueue.000000.dat.bad"), open("3.0", "000000")}, "1.5", "3.5", false},
		{"a skip into the current file's name", []string{open("1.0", "000000"), open("2.0", "000001"), skip0("3.0")}, "2.5", "3.5", false},
		{"the next file's reopen after a jump", []string{open("1.0", "000000"), jump("2.0", bad0), open("3.0", "000001"), open("5.0", "000001")}, "4.0", "6.0", true},
		{"a jump of an older file leaves the current one", []string{open("1.0", "000000"), open("2.0", "000001"), jump("3.0", bad0), open("4.0", "000001")}, "2.5", "4.5", true},
	} {
		pl := newCaveats(join(c.ls), 1)
		a, b := pl.fileAt(0, "t", ns(c.a)), pl.fileAt(0, "t", ns(c.b))
		if a.id == 0 || b.id == 0 || (a.id == b.id) != c.same {
			t.Errorf("%s: want one identity at %s and %s = %v; got %+v and %+v", c.name, c.a, c.b, c.same, a, b)
		}
	}
	// fileID: the file a read of a name at a time is — the latest entry of
	// the name, unless a jump of it (or one naming no file) came after that
	// entry and before the read.
	f0 := "/data/t.diskqueue.000000.dat"
	twice := []string{open("1.0", "000000"), jump("2.0", bad0), open("3.0", "000000"), jump("4.0", bad0)}
	pl := newCaveats(join(twice), 1)
	id1, id2 := pl.fileAt(0, "t", ns("1.5")).id, pl.fileAt(0, "t", ns("3.5")).id
	for _, c := range []struct {
		name string
		ls   []string
		at   string
		want int
	}{
		{"the first file, before its jump", twice, "1.5", id1},
		{"the first file, after its jump, before the reopen", twice, "2.5", 0},
		{"the fresh file, before its jump", twice, "3.5", id2},
		{"the fresh file, after its own jump", twice, "4.5", 0},
		{"the read at its own jump's instant", twice, "2.0", id1},
		{"a fresh file opened at its predecessor's jump instant", []string{open("1.0", "000000"), jump("5.0", bad0), open("5.0", "000000")}, "6.0", 2},
		{"a jump naming no data file after the entry", []string{open("1.0", "000000"), jump("2.0", "/data/t.diskqueue.000001.dat")}, "3.0", 0},
		{"a jump of another file after the entry", []string{open("1.0", "000000"), jump("2.0", "/data/t.diskqueue.000001.dat.bad")}, "3.0", 1},
		{"a name the timeline never entered", []string{open("1.0", "000001")}, "2.0", 0},
	} {
		pl := newCaveats(join(c.ls), 1)
		if got := pl.fileID(0, "t", f0, ns(c.at)); got != c.want {
			t.Errorf("fileID %s at %s: want %d; got %d", c.name, c.at, c.want, got)
		}
	}
}
