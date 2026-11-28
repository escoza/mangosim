package check

// The write-file timeline the round-3 model rests on (review r2's R2-2):
// which data file each of a node's queues writes to, from the trace's own
// writeOne() opened and restart skip lines, and the per-message file
// membership it decides. These tests reach into newCaveats directly; the
// end-to-end cases live in readio_file_test.go.

import (
	"strings"
	"testing"
)

// The R2-2 property: no id acked into a file later than the abandoned one is
// ever excused by rule 5 — the 52 acks the restart moved to 000001 (every
// pub.ok at or past the skip line's move at 10.372992258), each made lost on
// its own, stay violations; an ack into the abandoned file itself (the last
// one 000000 held) is excused when lost.
func TestReadEIO3894NoLaterFileExcuse(t *testing.T) {
	base := load3894(t)
	pl := newCaveats(join(base), 1)
	ev := pl.reads[0]
	if len(pl.reads) != 1 || ev.file != "/data/t.diskqueue.000000.dat" {
		t.Fatalf("want the one event on 000000; got %+v", pl.reads)
	}
	// laterFile: the id's pub.ok placed it past the write file transition to
	// 000001 (10.414530178), by the checker's own timeline.
	laterFile := func(id string) bool {
		ok, found := pl.okAt[id]
		return found && pl.writeFileAt(0, "t", ok, ok).file == "/data/t.diskqueue.000001.dat"
	}
	var ids []string
	for _, l := range base {
		if i := strings.Index(l, "| EV pub.ok id="); i >= 0 {
			ids = append(ids, l[i+len("| EV pub.ok id="):])
		}
	}
	n := 0
	for _, id := range ids {
		if !laterFile(id) {
			continue
		}
		n++
		ls := lose3894Nth(t, base, len(ids)-indexOf(ids, id))
		r := Check(join(ls), Config{Servers: 1})
		if got := excusedWith(r, " data file (input/output error)"); got != 1 || !hasViolation(r, id) {
			t.Errorf("%s (acked into 000001): want it flagged, only c1-171 read-excused; got %d excuses, violations %v (%s)", id, got, r.Violations, r.Summary())
		}
	}
	if n != 52 {
		t.Fatalf("want 52 acks into 000001 (the pub.oks past the skip at 10.372992258); got %d", n)
	}
	// The positive control: the newest delivered id acked into 000000 — the
	// last message the file held that the run did receive — is excused when
	// lost (an already-missing id like c1-171 has no recv line to drop).
	delivered := map[string]bool{}
	for _, l := range base {
		if strings.Contains(l, "| EV recv ") || strings.Contains(l, "| EV effect ") {
			if i := strings.Index(l, " id="); i >= 0 {
				delivered[l[i+len(" id="):]] = true
			}
		}
	}
	inFile := ""
	for _, id := range ids {
		if ok, found := pl.okAt[id]; found && delivered[id] && pl.writeFileAt(0, "t", ok, ok).file == ev.file {
			inFile = id
		}
	}
	ls := lose3894Nth(t, base, len(ids)-indexOf(ids, inFile))
	r := Check(join(ls), Config{Servers: 1})
	if !r.OK() || len(r.Excused) != 42 {
		t.Fatalf("positive control %s (acked into 000000): want ok with 42 excused; got %s / %v / %d", inFile, r.Summary(), r.Violations, len(r.Excused))
	}
}

// The write-file timeline itself: the file a queue starts in, the restart
// skip line's move, the span rule (both ends must agree), the boundary at the
// transition's own time, and the poison marks.
func TestWriteFileTimeline(t *testing.T) {
	open := func(at, file string) string {
		return at + " n0.0  | nsqd INFO: DISKQUEUE(t): writeOne() opened /data/t.diskqueue." + file + ".dat"
	}
	skip := func(at string) string {
		return at + " n0.0  | nsqd WARNING: DISKQUEUE(t) /data/t.diskqueue.000000.dat metadata writePos 17814 < file size of 17850, skipping to new file"
	}
	ns := func(s string) int64 { return secs([]byte(s)) }
	pl := newCaveats(join([]string{
		"0.000000000 n0.0  spawn",
		open("2.000000000", "000000"),
		"9.000000000 n0.0  KILL (power loss)",
		"10.000000000 n0.2  spawn",
		skip("10.000000000"),
		open("11.000000000", "000001"),
	}), 1)
	for _, c := range []struct {
		lo, hi string
		want   string
	}{
		{"1.000000000", "1.000000000", ""},                               // before the queue's first file
		{"2.500000000", "2.500000000", "/data/t.diskqueue.000000.dat"},   // the file the queue starts in
		{"9.500000000", "10.500000000", ""},                              // the span straddles the skip: ambiguous
		{"10.500000000", "10.500000000", "/data/t.diskqueue.000001.dat"}, // the skip line alone moves the writes
		{"10.500000000", "11.500000000", "/data/t.diskqueue.000001.dat"}, // skip and reopen agree
		{"11.000000000", "11.000000000", "/data/t.diskqueue.000001.dat"}, // a transition at the boundary counts
	} {
		if got := pl.writeFileAt(0, "t", ns(c.lo), ns(c.hi)).file; got != c.want {
			t.Errorf("writeFileAt(%s..%s): want %q; got %q", c.lo, c.hi, c.want, got)
		}
	}
	// A writeOne line that is not the queue's own data file poisons the
	// timeline from its time on; so does a skip line whose file has no number.
	poison := newCaveats(join([]string{
		open("2.000000000", "000000"),
		open("3.000000000", "000000"), // same file: no poison
		"4.000000000 n0.0  | nsqd INFO: DISKQUEUE(t): writeOne() opened /data/x.diskqueue.000000.dat",
	}), 1)
	if got := poison.writeFileAt(0, "t", ns("3.500000000"), ns("3.500000000")).file; got != "/data/t.diskqueue.000000.dat" {
		t.Errorf("same-file reopen at 3.0: want 000000; got %q", got)
	}
	if got := poison.writeFileAt(0, "t", ns("4.500000000"), ns("4.500000000")).file; got != "" {
		t.Errorf("a file of another queue: want the poison mark; got %q", got)
	}
	// A writeOne line of the queue's own name without the .dat suffix is not
	// a data file either: go-diskqueue names its data files .dat, so anything
	// else names a file the queue never wrote.
	noDat := newCaveats(join([]string{
		open("2.000000000", "000000"),
		"4.000000000 n0.0  | nsqd INFO: DISKQUEUE(t): writeOne() opened /data/t.diskqueue.000000.data",
	}), 1)
	if got := noDat.writeFileAt(0, "t", ns("4.500000000"), ns("4.500000000")).file; got != "" {
		t.Errorf("a file without the .dat suffix: want the poison mark; got %q", got)
	}
	badSkip := newCaveats(join([]string{
		open("2.000000000", "000000"),
		"3.000000000 n0.2  | nsqd WARNING: DISKQUEUE(t) /data/t.diskqueue.abc.dat metadata writePos 17814 < file size of 17850, skipping to new file",
	}), 1)
	if got := badSkip.writeFileAt(0, "t", ns("3.500000000"), ns("3.500000000")).file; got != "" {
		t.Errorf("a skip line with no file number: want the poison mark; got %q", got)
	}
}
