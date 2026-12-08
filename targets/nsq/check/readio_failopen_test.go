package check

// Two read-EIO excuses that were lenient against go-diskqueue (v1.1.0) on
// seed 31519 (review of #1895, items 1 and 2):
//
//   - a topic record goes into the file current at its write, which the
//     trace places only inside the publish's span (first pub.inv to pub.ok):
//     the writeOne() opened line is logged by the first write into the new
//     file (diskqueue.go writeOne 388-395), so a roll between id's write and
//     its pub.ok leaves id's record in the earlier file (wentIntoFile);
//   - a later write acked at the read error's own instant, or after it, was
//     written before it when the write-file lines keep it in the abandoned
//     file (Put waits on writeResponseChan before nsqd sends OK, and the OK
//     takes the latency floor), so it counts toward the file's last K
//     (passed).

import (
	"strings"
	"testing"
)

// rollWriter31519 rolls n0.2's t writes into t.diskqueue.000001.dat at at
// and leaves the reader where the fixture has it, on 000000.dat: the read
// error at 13.191 s, its jump and the failed sync stay on 000000.dat, the
// earlier file, the one abandoned.
func rollWriter31519(ls []string, at string) []string {
	return after(ls, "10.583563740 n0.2  | nsqd INFO: DISKQUEUE(t): writeOne() opened /data/t.diskqueue.000000.dat",
		at+" n0.2  | nsqd INFO: DISKQUEUE(t): writeOne() opened /data/t.diskqueue.000001.dat")
}

// roll31519 is rollWriter31519 with the reader moved past the roll: the read
// error, its jump and the failed sync after it go to 000001.dat (the reader
// opened 000001.dat at 13.0 s, after reading all of 000000.dat), the later
// file abandoned. The losses stay unread: a loss whose record went into
// 000000.dat is not under the abandon of 000001.dat.
func roll31519(ls []string, at string) []string {
	ls = rollWriter31519(ls, at)
	ls = after(ls, "13.108961655 net   conn=4 deliver 4B b010d73c to n0.2",
		"13.000000000 n0.2  | nsqd INFO: DISKQUEUE(t): readOne() opened /data/t.diskqueue.000001.dat")
	return edit(ls, func(l string) []string {
		if strings.HasPrefix(l, "12.251810815 n0.2  | nsqd ERROR") || strings.HasPrefix(l, "13.190810815 n0.2  | nsqd ") {
			l = strings.ReplaceAll(l, "/data/t.diskqueue.000000.dat", "/data/t.diskqueue.000001.dat")
		}
		return keep(l)
	})
}

// A roll inside a publish's span: the trace cannot place its record after
// the roll, so the abandon of the later file does not excuse it (fail
// closed). c2-159, c1-149 and c0-155 were first invoked at 9.37 s, before
// n0.2 was up; the roll at 10.590 s (between n0.2's first write, 10.5836 s,
// and c2-159's pub.ok) is inside each one's span. Every other loss was first
// invoked after the roll.
//
// The sweep over c1-163 (last publish of n0.2, first pub.inv 10.926287685,
// while n0.2 is up and writing to 000000.dat) pins the whole span, on both
// its recorded 206 ms span (pub.ok 11.132152558) and a 1.06 s span (pub.ok
// 11.990, before CLIENT dump start at 12.000): a roll at pub.inv puts the
// whole span in 000001.dat (read), while rolls just after pub.inv, early in
// the long span, at the midpoint and just before pub.ok all cross files and
// refuse (viol).
//
// The earlier file abandoned (rollWriter31519): the writer rolls, the reader
// stays on 000000.dat, which its read error abandons. The span's first half
// then lies in the abandoned file, so a placement that read the span only to
// its midpoint, or stopped 1 ns short of pub.ok, excuses c1-163 (read). The
// span counts to pub.ok itself, so the second-half roll and one at pub.ok
// cross it: viol, the first-half roll being the control.
func TestReadEIOWentIntoFileSpan(t *testing.T) {
	ls := load(t, "read-eio-31519")
	const ok163 = "11.132152558 n1.0  | EV pub.ok id=c1-163"
	lineOf(ls, ok163)
	long163 := replace(ls, ok163, "11.990000000 n1.0  | EV pub.ok id=c1-163")
	for _, c := range []struct {
		name          string
		ls            []string
		excused, viol int
		verdicts      map[string]string // op id -> readVerdict
	}{
		{"control: no roll", ls, 40, 0, map[string]string{"c2-159": "read", "c1-149": "read", "c0-155": "read", "c1-150": "read"}},
		{"roll at 10.590 inside three spans", roll31519(ls, "10.590000000"), 37, 3,
			map[string]string{"c2-159": "viol", "c1-149": "viol", "c0-155": "viol", "c1-150": "read", "c2-160": "read"}},
		// The roll at c1-150's first pub.inv, which is c1-149's pub.ok:
		// c1-150 (whole span at or after the roll) is in 000001; c1-149's
		// record went in at least the latency floor before its pub.ok, so
		// in 000000; c2-159 (acked before the roll) is in 000000 by any
		// rule.
		{"roll at c1-150's pub.inv and c1-149's pub.ok", roll31519(ls, "10.595263841"), 37, 3,
			map[string]string{"c2-159": "viol", "c1-149": "viol", "c0-155": "viol", "c1-150": "read"}},
		// Sweep across c1-163's recorded 206 ms span (10.926287685..11.132152558).
		{"c1-163 (206 ms span): roll at pub.inv", roll31519(ls, "10.926287685"), 1, 39,
			map[string]string{"c1-163": "read", "c2-172": "viol"}},
		{"c1-163 (206 ms span): roll at pub.inv + 1 ms", roll31519(ls, "10.927287685"), 0, 40,
			map[string]string{"c1-163": "viol"}},
		{"c1-163 (206 ms span): roll at midpoint", roll31519(ls, "11.029220121"), 0, 40,
			map[string]string{"c1-163": "viol"}},
		{"c1-163 (206 ms span): roll at pub.ok - 1 ms", roll31519(ls, "11.131152558"), 0, 40,
			map[string]string{"c1-163": "viol"}},
		// Sweep across c1-163's 1.06 s span (10.926287685..11.990000000).
		{"c1-163 (1.06 s span): roll at pub.inv", roll31519(long163, "10.926287685"), 1, 39,
			map[string]string{"c1-163": "read", "c2-172": "viol"}},
		{"c1-163 (1.06 s span): roll at pub.inv + 1 ms", roll31519(long163, "10.927287685"), 0, 40,
			map[string]string{"c1-163": "viol"}},
		{"c1-163 (1.06 s span): roll at pub.inv + 100 ms", roll31519(long163, "11.026287685"), 0, 40,
			map[string]string{"c1-163": "viol"}},
		{"c1-163 (1.06 s span): roll at midpoint", roll31519(long163, "11.458143842"), 0, 40,
			map[string]string{"c1-163": "viol"}},
		{"c1-163 (1.06 s span): roll at pub.ok - 1 ms", roll31519(long163, "11.989000000"), 0, 40,
			map[string]string{"c1-163": "viol"}},
		// The earlier file abandoned: the writer rolls into 000001.dat
		// (rollWriter31519) while the reader stays on 000000.dat, where the
		// fixture's read error at 13.191 s abandons it. Rule 5 (adapters/nsq
		// README, the read-error row): "the write-file lines place the message
		// in the abandoned file over its whole span, first pub.inv to pub.ok (a
		// write-file change inside the span places it nowhere: go-diskqueue
		// logs `writeOne() opened` from the first write into a file)". The
		// span's first half (to 11.458143842, the midpoint of the 1.06 s span)
		// lies in 000000.dat, the abandoned file, so a placement that read the
		// span only to its midpoint would excuse c1-163; the span counts to
		// pub.ok itself, so the rolls 1 ms before pub.ok and at pub.ok cross it
		// and excuse nothing (viol). The roll in the first half, after every
		// other loss's pub.ok (the latest 11.132152558), refuses by the same
		// rule: the control. The other 39 losses were acked before each roll
		// and stay in 000000.dat.
		{"c1-163 (1.06 s span), 000000 abandoned: roll at 11.300 (first half, control)", rollWriter31519(long163, "11.300000000"), 39, 1,
			map[string]string{"c1-163": "viol"}},
		{"c1-163 (1.06 s span), 000000 abandoned: roll at pub.ok - 1 ms (second half)", rollWriter31519(long163, "11.989000000"), 39, 1,
			map[string]string{"c1-163": "viol"}},
		{"c1-163 (1.06 s span), 000000 abandoned: roll at pub.ok", rollWriter31519(long163, "11.990000000"), 39, 1,
			map[string]string{"c1-163": "viol"}},
		// The recorded 206 ms span, whose pub.ok c0-165 and c2-172 share: the
		// roll 1 ms before it is in the second half of all three spans (their
		// midpoints are 11.0255, 11.0268 and 11.0292 s); the other 37 losses
		// were acked before the roll.
		{"c1-163, c0-165, c2-172 (206 ms span), 000000 abandoned: roll at pub.ok - 1 ms (second half)", rollWriter31519(ls, "11.131152558"), 37, 3,
			map[string]string{"c1-163": "viol", "c0-165": "viol", "c2-172": "viol"}},
	} {
		r := Check(join(c.ls), Config{Servers: 1})
		if got := excusedWith(r, " data file (input/output error)"); got != c.excused || violations(r, "ack-without-effect") != c.viol {
			t.Errorf("%s: want %d read-excused and %d violations; got %d and %d (%s)", c.name, c.excused, c.viol, got, violations(r, "ack-without-effect"), r.Summary())
		}
		for id, want := range c.verdicts {
			if got := readVerdict(r, id); got != want {
				t.Errorf("%s: %s %s, want %s", c.name, id, got, want)
			}
		}
	}
}

// passed's last-K count does not depend on when a later write was acked.
// With K = 37, c2-159 and c1-149 have exactly 37 surely-later n0.2 writes
// into their file (TestReadEIOReaderPassed, "K equal to c2-159's later
// writes"). Moving c1-163's pub.ok to the read error's instant, 4 ms after
// it (in flight within DefaultNet's MaxLat 10 ms), or well past MaxLat
// (+50 ms, +1 s: e.g. response queued or delayed on the network) keeps it
// one of them: nsqd wrote it before the OK left, and no write-file line puts
// it after the jump. When n0.2 logs writeOne() opened for the next file
// after the jump and before c1-163's pub.ok, the trace cannot place c1-163
// before the error: it does not count, and 36 leave c2-159 excused (the
// excuse kept for a true drop). Acked at or after the event, c1-163 itself
// is outside its own window.
func TestReadEIOPassedAckAfterEvent(t *testing.T) {
	ls := load(t, "read-eio-31519")
	k37 := replace(ls, "positive depth at tail (153)", strings.Replace(lineOf(ls, "positive depth at tail (153)"), "(153)", "(37)", 1))
	const okLine = "11.132152558 n1.0  | EV pub.ok id=c1-163"
	lineOf(k37, okLine)
	moved := func(lines ...string) []string {
		return after(replace(k37, okLine), "positive depth at tail (37)", lines...)
	}
	for _, c := range []struct {
		name          string
		ls            []string
		excused, viol int
		verdicts      map[string]string // op id -> readVerdict
	}{
		{"control: K=37", k37, 37, 3, map[string]string{"c2-159": "viol", "c1-149": "viol"}},
		{"c1-163 acked at the event's instant", moved("13.190810815 n1.0  | EV pub.ok id=c1-163"), 37, 3,
			map[string]string{"c2-159": "viol", "c1-149": "viol", "c1-163": "viol"}},
		{"c1-163 acked 4 ms after the event", moved("13.194810815 n1.0  | EV pub.ok id=c1-163"), 37, 3,
			map[string]string{"c2-159": "viol", "c1-149": "viol", "c1-163": "viol"}},
		{"c1-163 acked 50 ms after the event", moved("13.240810815 n1.0  | EV pub.ok id=c1-163"), 37, 3,
			map[string]string{"c2-159": "viol", "c1-149": "viol", "c1-163": "viol"}},
		{"c1-163 acked 1 s after the event", moved("14.190810815 n1.0  | EV pub.ok id=c1-163"), 37, 3,
			map[string]string{"c2-159": "viol", "c1-149": "viol", "c1-163": "viol"}},
		{"c1-163 written into the next file after the jump", moved(
			"13.192810815 n0.2  | nsqd INFO: DISKQUEUE(t): writeOne() opened /data/t.diskqueue.000001.dat",
			"13.194810815 n1.0  | EV pub.ok id=c1-163"), 37, 3,
			map[string]string{"c2-159": "read", "c1-149": "read", "c1-163": "viol"}},
	} {
		r := Check(join(c.ls), Config{Servers: 1})
		if got := excusedWith(r, " data file (input/output error)"); got != c.excused || violations(r, "ack-without-effect") != c.viol {
			t.Errorf("%s: want %d read-excused and %d violations; got %d and %d (%s)", c.name, c.excused, c.viol, got, violations(r, "ack-without-effect"), r.Summary())
		}
		for id, want := range c.verdicts {
			if got := readVerdict(r, id); got != want {
				t.Errorf("%s: %s %s, want %s", c.name, id, got, want)
			}
		}
	}
}
