package check

// Round 3 of rule 5 (review r2's R2-2 and R2-3): the excused set is the
// abandoned file, not the queue's newest acks. Seed 3894 is the multi-file
// counter-example the round-2 tail model failed on: its restart skips to file
// 000001 (writePos 17814 < file size 17850 at 10.372992258), the newest acks
// go there and are read fine, while the read error at 16374 of 000000 at
// 12.017134644 drops the old file's end — ack ranks 464-504. The fixtures and
// every edit here hang on that one real trace; the unedited run is the
// control.

import (
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
)

// load3894 is the seed 3894 fixture (a real sweep fail run of
// sweep-nsq-1111).
func load3894(t *testing.T) []string {
	t.Helper()
	return load(t, "read-eio-3894")
}

// lose3894Nth drops the recv and effect lines of the nth-newest pub.ok and
// patches the client's drained counts: that message becomes a real loss.
func lose3894Nth(t *testing.T, ls []string, nth int) []string {
	t.Helper()
	var ids []string
	for _, l := range ls {
		if i := strings.Index(l, "| EV pub.ok id="); i >= 0 {
			ids = append(ids, l[i+len("| EV pub.ok id="):])
		}
	}
	if nth < 1 || nth > len(ids) {
		t.Fatalf("nth %d out of range (%d acks)", nth, len(ids))
	}
	id := ids[len(ids)-nth]
	n := 0
	out := edit(ls, func(l string) []string {
		if (strings.Contains(l, "| EV recv ") || strings.Contains(l, "| EV effect ")) && strings.HasSuffix(l, " id="+id) {
			n++
			return nil
		}
		if strings.Contains(l, "CLIENT dump drained recv=516 missing=41") {
			return keep(strings.Replace(l, "recv=516 missing=41", "recv=515 missing=42", 1))
		}
		return keep(l)
	})
	if n != 2 {
		t.Fatalf("recv/effect lines for %s: %d", id, n)
	}
	return out
}

// hasViolation reports whether a violation line names id.
func hasViolation(r *Report, id string) bool {
	for _, v := range checker.Texts(r.Violations) {
		if strings.Contains(v, `"`+id+`"`) {
			return true
		}
	}
	return false
}

// The unedited 3894 run is ok: the power loss at 9.112344625 accounts for 40
// of the 41 the abandoned file held, and the read error for c1-171, the one
// acked past it (9.194469994) into the same file 000000 — never the newest
// acks, which the restart had already moved to 000001 and which are read
// fine. Q1 (review r2) makes the newest ack (c2-181, in 000001) lost: it
// stays a violation and c1-171 is excused in its place.
func TestReadEIO3894Fixture(t *testing.T) {
	base := load3894(t)
	r := Check(join(base), Config{Servers: 1})
	if !r.OK() || len(r.Violations) != 0 || len(r.Excused) != 41 {
		t.Fatalf("unedited: want ok with 41 excused; got %s / %v / %d excused", r.Summary(), r.Violations, len(r.Excused))
	}
	if got := excusedWith(r, " data file (input/output error)"); got != 1 {
		t.Fatalf("unedited: want the one acked-past-the-power-loss loss excused by the read error; got %d", got)
	}
	// Q1: the newest ack lost — in 000001, the file the restart moved the
	// writes to, not the abandoned one.
	ls := lose3894Nth(t, base, 1)
	r = Check(join(ls), Config{Servers: 1})
	if got := excusedWith(r, " data file (input/output error)"); got != 1 {
		t.Fatalf("Q1: want c1-171, and only it, read-excused; got %d", got)
	}
	if !hasViolation(r, "c2-181") || hasViolation(r, "c1-171") {
		t.Fatalf("Q1: want c2-181 (acked into 000001) the violation, c1-171 excused; got %v (%s)", r.Violations, r.Summary())
	}
	if violations(r, "ack-without-effect") != 1 || len(r.Excused) != 41 {
		t.Fatalf("Q1: want 1 violation and 41 excused; got %d and %d (%s)", violations(r, "ack-without-effect"), len(r.Excused), r.Summary())
	}
}

// Q2, Q3 and Q4 of review r2, ported as negative cases: a depth line belongs
// to the read-error line immediately before it (valid or not), and one host
// EIO line backs one read error. Each edit sits on the Q0 control — c0-170
// (rank 510, acked 10.633077548 into 000001, read fine) made lost, which the
// control flags — and adds one shape that must not excuse it.
func TestReadEIO3894DepthAndEIOBinding(t *testing.T) {
	ctl := lose3894Nth(t, load3894(t), 47)
	if r := Check(join(ctl), Config{Servers: 1}); violations(r, "ack-without-effect") != 1 || !hasViolation(r, "c0-170") {
		t.Fatalf("Q0 control: want c0-170 flagged; got %v (%s)", r.Violations, r.Summary())
	}
	// Q2: a second read error with no EIO of its own (the fault is at 16384,
	// the read at 5000000), with its own jump and depth line of 50.
	q2 := after(ctl, "positive depth at tail (40)",
		"12.017134644 n0.2  | nsqd ERROR: DISKQUEUE(t) reading at 5000000 of /data/t.diskqueue.000001.dat - read /data/t.diskqueue.000001.dat: input/output error",
		"12.017134644 n0.2  | nsqd WARNING: DISKQUEUE(t) jump to next file and saving bad file as /data/t.diskqueue.000001.dat.bad",
		"12.017134644 n0.2  | nsqd ERROR: DISKQUEUE(t) positive depth at tail (50), data loss, resetting 0...")
	// Q3: a lone second depth line of 50, no read error of its own.
	q3 := after(ctl, "positive depth at tail (40)", "12.300000000 n0.2  | nsqd ERROR: DISKQUEUE(t) positive depth at tail (50), data loss, resetting 0...")
	// Q4: a second read error, on the file the restart moved the writes to
	// (000001, where c0-170 went), whose read position (0) the first error's
	// EIO line (off=16384) does span — but that line already backs the first
	// error (1:1), so the second error has nothing of its own and stays
	// invalid whatever its jump and depth line say. (The reviewer's Q4 named
	// 000000; under round 3's file model the kill needs the later file, or a
	// wrongly-validated second event would still hold none of the losses.)
	q4 := after(ctl, "positive depth at tail (40)",
		"12.017134644 n0.2  | nsqd ERROR: DISKQUEUE(t) reading at 0 of /data/t.diskqueue.000001.dat - read /data/t.diskqueue.000001.dat: input/output error",
		"12.017134644 n0.2  | nsqd WARNING: DISKQUEUE(t) jump to next file and saving bad file as /data/t.diskqueue.000001.dat.bad",
		"12.017134644 n0.2  | nsqd ERROR: DISKQUEUE(t) positive depth at tail (50), data loss, resetting 0...")
	for _, c := range []struct {
		name string
		ls   []string
	}{
		{"Q2 an unbacked read error's depth line binds nothing", q2},
		{"Q3 a lone depth line after a bound one binds nothing", q3},
		{"Q4 one host EIO line backs only the first read error", q4},
	} {
		r := Check(join(c.ls), Config{Servers: 1})
		if violations(r, "ack-without-effect") != 1 || !hasViolation(r, "c0-170") {
			t.Errorf("%s: want c0-170 still flagged (1 violation); got %v (%s)", c.name, r.Violations, r.Summary())
		}
		if got := excusedWith(r, " data file (input/output error)"); got != 1 {
			t.Errorf("%s: want the one in-file loss (c1-171) read-excused; got %d", c.name, got)
		}
	}
}

// R2-4: each companion line (the host EIO, the jump, the depth) moved alone —
// to another node (the client's n1, the only other node a one-server trace
// has), another incarnation, another queue, or out of its place in the event
// (the EIO after the error line, the jump or depth before it) — drops the
// event, and the control (nothing moved) keeps it. The EIO line carries no
// queue name, so it has no another-queue case.
func TestReadEIOCompanionPerturbation(t *testing.T) {
	base := load3894(t)
	r := Check(join(base), Config{Servers: 1})
	if got := excusedWith(r, " data file (input/output error)"); got != 1 || !r.OK() {
		t.Fatalf("control: want ok with 1 read excuse; got %d (%s)", got, r.Summary())
	}
	if why := newCaveats(join(base), 1).readLost("c1-171"); why == "" {
		t.Fatal("control: readLost leaves c1-171")
	}
	retag := func(sub, from, to string) []string {
		return edit(base, func(l string) []string {
			if strings.Contains(l, sub) {
				return keep(strings.Replace(l, from, to, 1))
			}
			return keep(l)
		})
	}
	// moveLine drops the one line with sub and inserts it right after (or
	// before) the line with anchor.
	moveLine := func(sub, anchor string, before bool) []string {
		var line []string
		ls := edit(base, func(l string) []string {
			if strings.Contains(l, sub) {
				line = []string{l}
				return nil
			}
			return keep(l)
		})
		if line == nil {
			t.Fatalf("no line with %q", sub)
		}
		return edit(ls, func(l string) []string {
			if strings.Contains(l, anchor) {
				if before {
					return append(line, l)
				}
				return append([]string{l}, line...)
			}
			return keep(l)
		})
	}
	for _, c := range []struct {
		name string
		ls   []string
	}{
		{"the host EIO line on another node (the client's)", retag("disk: EIO read ino=4", "n0.2", "n1.2")},
		{"the host EIO line on another incarnation", retag("disk: EIO read ino=4", "n0.2", "n0.1")},
		{"the host EIO line after the read error line", moveLine("disk: EIO read ino=4", "reading at 16374 of", false)},
		{"the jump line on another node (the client's)", retag("jump to next file", "n0.2", "n1.2")},
		{"the jump line on another incarnation", retag("jump to next file", "n0.2", "n0.1")},
		{"the jump line on another queue", retag("jump to next file", "DISKQUEUE(t)", "DISKQUEUE(t:ch)")},
		{"the jump line before the read error line", moveLine("jump to next file", "disk: EIO read ino=4", true)},
		{"the depth line on another node (the client's)", retag("positive depth at tail", "n0.2", "n1.2")},
		{"the depth line on another incarnation", retag("positive depth at tail", "n0.2", "n0.1")},
		{"the depth line on another queue", retag("positive depth at tail", "DISKQUEUE(t)", "DISKQUEUE(t:ch)")},
		{"the depth line before the read error line", moveLine("positive depth at tail", "disk: EIO read ino=4", true)},
	} {
		r := Check(join(c.ls), Config{Servers: 1})
		if got := excusedWith(r, " data file (input/output error)"); got != 0 {
			t.Errorf("%s: want the event dropped (0 read excuses); got %d (%s)", c.name, got, r.Summary())
		}
		// c1-171's pub.ok (9.194 s) follows n0's power loss (9.112 s) with no
		// start between, so with rule 5 gone rule 1's in-flight form takes
		// it: the probe of rule 5's binding is readLost itself.
		if why := newCaveats(join(c.ls), 1).readLost("c1-171"); why != "" {
			t.Errorf("%s: want rule 5 to leave c1-171; readLost = %q", c.name, why)
		}
		if len(r.Violations) != 0 || excusedWith(r, "power loss of n0 at 9.112344625s, the first server kill since the pub.inv") != 1 {
			t.Errorf("%s: want c1-171 excused by the in-flight form only; got %v (%s)", c.name, r.Violations, r.Summary())
		}
	}
}

// indexOf is the first index of s in ls, or -1.
func indexOf(ls []string, s string) int {
	for i, v := range ls {
		if v == s {
			return i
		}
	}
	return -1
}

// A trace of more than one server names no server on a pub.ok line, so the
// file a message went into cannot be determined: rule 5 excuses nothing (fail
// closed) while rule 1, whose evidence carries its own node, still does.
func TestReadEIOServerCountFailsClosed(t *testing.T) {
	ls := load(t, "read-eio-100617")
	r := Check(join(ls), Config{Servers: 1})
	if got := excusedWith(r, " data file (input/output error)"); got != 141 || !r.OK() {
		t.Fatalf("control (1 server): want ok with 141 read excuses; got %d (%s)", got, r.Summary())
	}
	r = Check(join(ls), Config{Servers: 2})
	if got := excusedWith(r, " data file (input/output error)"); got != 0 {
		t.Errorf("2 servers: want 0 read excuses; got %d (%s)", got, r.Summary())
	}
	if violations(r, "ack-without-effect") != 141 || len(r.Excused) != 29 {
		t.Errorf("2 servers: want the 141 losses back and rule 1's 29 kept; got %d violations, %d excused (%s)", violations(r, "ack-without-effect"), len(r.Excused), r.Summary())
	}
}
