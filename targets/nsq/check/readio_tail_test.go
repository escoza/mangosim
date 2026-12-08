package check

// Round 3 of rule 5 (review r2's R2-3 and R2-4): the depth line binds 1:1 to
// the read-error line immediately before it, the excused set is the abandoned
// file (readio_file_test.go holds the 3894 counter-example fixtures), and the
// anchor and companion sweeps on the four event regexes stay. Every case
// edits the seed 100617 or 3994 fixture in one place; the unedited run is the
// control (TestReadEIOExcuse, TestReadEIOIsBound).

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

// TestReadEIOExcuse gains the channel-queue fixture (3994): the only real
// t:ch event, K=405 with all 405 missing among the queue's last 405 acked.
func TestReadEIO3994ChannelQueue(t *testing.T) {
	r := Check(join(load(t, "read-eio-3994")), Config{Servers: 1})
	if !r.OK() || len(r.Violations) != 0 || len(r.Excused) != 405 {
		t.Fatalf("read-eio-3994: want ok with 405 excused; got %s / %v / %d excused", r.Summary(), r.Violations, len(r.Excused))
	}
	if n := excusedWith(r, " data file (input/output error)"); n != 405 {
		t.Fatalf("read-eio-3994: want 405 losses excused by the read error; got %d", n)
	}
	// Negative, the same one-edit style: without the depth line the run keeps
	// all 405 losses (fail closed), and the event retimed to before the
	// channel's first creation (12.028506611, an earlier server incarnation)
	// is on a queue that held nothing yet: holds refuses, nothing is excused.
	ls := load(t, "read-eio-3994")
	subs := []string{"disk: EIO read ino=483", "reading at 2350 of", "jump to next file", "positive depth at tail"}
	var ev []string
	for _, l := range ls {
		for _, s := range subs {
			if strings.Contains(l, s) {
				f := strings.Fields(l)
				ev = append(ev, "12.000000000 "+strings.Join(f[1:], " "))
				break
			}
		}
	}
	beforeChannel := ls
	for _, s := range subs {
		beforeChannel = dropLines(beforeChannel, s)
	}
	beforeChannel = append(beforeChannel, ev...)
	for _, c := range []struct {
		name    string
		ls      []string
		excused int
		viol    int
	}{
		{"no depth line", dropLines(ls, "positive depth at tail"), 0, 405},
		{"the event before the channel's first creation", beforeChannel, 0, 405},
	} {
		r := Check(join(c.ls), Config{Servers: 1})
		if got := excusedWith(r, " data file (input/output error)"); got != c.excused || violations(r, "ack-without-effect") != c.viol {
			t.Errorf("%s: want %d read-excused and %d violations; got %d and %d (%s)", c.name, c.excused, c.viol, got, violations(r, "ack-without-effect"), r.Summary())
		}
	}
}

// A depth line binds 1:1 to the read-error line immediately before it of the
// same node, incarnation and queue, valid or not: one before any error line
// binds nothing, a depth line after an error line that failed validation (no
// EIO backing it) binds nothing — never falling back to an earlier error —
// and a second depth line after a bound one adds nothing.
func TestReadErrsBindsDepthToAdjacentLine(t *testing.T) {
	evLine := func(at, file string, eio bool) []string {
		var ls []string
		if eio {
			ls = append(ls, at+" n0.0  disk: EIO read ino=1 off=0")
		}
		return append(ls,
			at+" n0.0  | nsqd ERROR: DISKQUEUE(t) reading at 0 of /data/"+file+" - read /data/"+file+": input/output error",
			at+" n0.0  | nsqd WARNING: DISKQUEUE(t) jump to next file and saving bad file as /data/"+file+".bad")
	}
	depthLine := func(at string, k int) string {
		return fmt.Sprintf("%s n0.0  | nsqd ERROR: DISKQUEUE(t) positive depth at tail (%d), data loss, resetting 0...", at, k)
	}
	for _, c := range []struct {
		name   string
		second bool // the second error line has an EIO of its own
		events int  // the valid events: an unbacked error line makes none
		kLast  int  // the last event's k
	}{
		{"a depth line after an unbacked error line binds nothing", false, 1, 0},
		{"the one depth line after the second error binds to it alone", true, 2, 170},
	} {
		ls := append([]string{depthLine("0.500000000", 99)}, evLine("1.000000000", "t.diskqueue.000000.dat", true)...)
		ls = append(ls, evLine("2.000000000", "t.diskqueue.000001.dat", c.second)...)
		ls = append(ls, depthLine("2.500000000", 170), depthLine("2.600000000", 5))
		es := readErrs(join(ls), 1, tailDepths(join(ls)))
		if len(es) != c.events {
			t.Fatalf("%s: want %d events; got %d (%+v)", c.name, c.events, len(es), es)
		}
		if last := es[len(es)-1]; last.k != c.kLast {
			t.Fatalf("%s: want the last event's k %d; got %d (%+v)", c.name, c.kLast, last.k, es)
		}
		if es[0].k != 0 {
			t.Fatalf("%s: the first event has no depth line of its own; got k=%d", c.name, es[0].k)
		}
	}
}

// A depth line's K is read as go-diskqueue prints it (%d): a K that does not
// parse (an overflow, a leading zero, a sign) binds its read error with k 0,
// and the first depth line binds the read whatever its K, so a later line
// never gives it a budget (fail closed, R22; rule 6's rows are in
// TestCaveatsSyncLostBudget).
func TestDepthKMalformed(t *testing.T) {
	const f = "/data/t.diskqueue.000000.dat"
	ev := []string{
		"1.000000000 n0.0  disk: EIO read ino=1 off=0",
		"1.000000000 n0.0  | nsqd ERROR: DISKQUEUE(t) reading at 0 of " + f + " - read " + f + ": input/output error",
		"1.000000000 n0.0  | nsqd WARNING: DISKQUEUE(t) jump to next file and saving bad file as " + f + ".bad",
	}
	depth := func(k string) string {
		return "1.500000000 n0.0  | nsqd ERROR: DISKQUEUE(t) positive depth at tail (" + k + "), data loss, resetting 0..."
	}
	for _, c := range []struct {
		name string
		ks   []string // the depth lines' K, in trace order
		want int      // the read error's k
	}{
		{"control: a depth of 170", []string{"170"}, 170},
		{"max int64 exactly", []string{"9223372036854775807"}, math.MaxInt64},
		{"max int64 + 1", []string{"9223372036854775808"}, 0},
		{"the overflow depth 99999999999999999999", []string{"99999999999999999999"}, 0},
		{"a leading zero", []string{"05"}, 0},
		{"a negative depth", []string{"-5"}, 0},
		{"a plus sign", []string{"+5"}, 0},
		{"a depth of 0", []string{"0"}, 0},
		{"depth 0, then depth 5", []string{"0", "5"}, 0},
		{"an overflowing depth, then depth 5", []string{"99999999999999999999", "5"}, 0},
		{"a leading-zero depth, then depth 5", []string{"05", "5"}, 0},
		{"control: depth 1, then depth 5", []string{"1", "5"}, 1},
	} {
		ls := append([]string{}, ev...)
		for _, k := range c.ks {
			ls = append(ls, depth(k))
		}
		es := readErrs(join(ls), 1, tailDepths(join(ls)))
		if len(es) != 1 || es[0].k != c.want {
			t.Errorf("%s: want one event with k=%d; got %+v", c.name, c.want, es)
		}
	}
	// depthK on its own, for the forms readDepthRE's digits keep out of it.
	for _, c := range []struct {
		in   string
		want int
	}{{"+5", 0}, {"-5", 0}, {" 5", 0}, {"5 ", 0}, {"", 0}, {"0", 0}, {"00", 0}, {"5", 5}, {"50", 50}} {
		if got := depthK([]byte(c.in)); got != c.want {
			t.Errorf("depthK(%q) = %d, want %d", c.in, got, c.want)
		}
	}
}

// The R2-2 property on the 100617 family, where the queue never rolls (every
// ack went into the abandoned file 000000, so file membership alone cannot
// cap): every loss rule 5 excuses went into the abandoned file, and no event
// excuses more than its own K — the synthetic losses acked early (P1's
// shape) and the ones acked just before the event both stay past K.
func TestReadEIOExcusedFromAbandonedFile(t *testing.T) {
	base := load(t, "read-eio-100617")
	for _, c := range []struct {
		name  string
		ls    []string
		rule5 int // rule 5's own excused count: min(K, the file's missing), rule 1's 29 first
		viol  int
	}{
		{"control", base, 141, 0},
		{"29 synthetic losses acked early (P1: 199 in the file, K=170)", addLostAt(base, 29, "7.105500900"), 170, 0},
		{"40 synthetic acked last, just before the event", addLostAt(base, 40, "12.010000000"), 170, 11},
	} {
		trace := join(c.ls)
		r := Check(trace, Config{Servers: 1})
		if got := excusedWith(r, " data file (input/output error)"); got != c.rule5 || violations(r, "ack-without-effect") != c.viol {
			t.Errorf("%s: want %d read-excused and %d violations; got %d and %d (%s)", c.name, c.rule5, c.viol, got, violations(r, "ack-without-effect"), r.Summary())
			continue
		}
		// The property itself: every read-excused loss went into an event's
		// abandoned file, and each event covers at most its own K of them.
		pl := newCaveats(trace, 1)
		n := map[int]int{}
		for _, x := range r.Excused {
			if !strings.Contains(x, " data file (input/output error)") {
				continue
			}
			id := lossIDRE.FindStringSubmatch(x)[1]
			ok, found := pl.okAt[id]
			if !found {
				t.Fatalf("%s: excused %s with no pub.ok", c.name, id)
			}
			into := -1
			for i, e := range pl.reads {
				if pl.wentIntoFile(id, ok, e.node, e.queue, e.file, e.at) {
					into = i
				}
			}
			if into < 0 {
				t.Errorf("%s: %s excused without going into any abandoned file", c.name, id)
				continue
			}
			n[into]++
		}
		for i, e := range pl.reads {
			if n[i] > e.k {
				t.Errorf("%s: event on %s excused %d > its K %d", c.name, e.file, n[i], e.k)
			}
			t.Logf("%s: event on %s (K=%d) excused %d in-file losses", c.name, e.file, e.k, n[i])
		}
	}
}

// The companion lines of one event only count in their place: a host EIO line
// after the read error or naming a fault offset the read cannot have touched
// (below the read position, or past one buffered record's span), a jump or
// depth line of another incarnation or queue, a file name without the .dat
// suffix, and a read error past the server count (the event's node is the
// run's client node) each drop the event. The fault exactly at the read
// position is the first byte the read touched: the event stands.
func TestReadEIOCompanions(t *testing.T) {
	ls := load(t, "read-eio-100617")
	eioL := lineOf(ls, "disk: EIO read ino=4")
	errL := lineOf(ls, "reading at 8160 of")
	afterErr := after(dropLines(ls, "disk: EIO read ino=4"), "reading at 8160 of", eioL)
	bumpInc := func(l string) string { return strings.Replace(l, "n0.4", "n0.5", 1) }
	otherInc := edit(ls, func(l string) []string {
		if strings.Contains(l, "jump to next file") || strings.Contains(l, "positive depth at tail") {
			return keep(bumpInc(l))
		}
		return keep(l)
	})
	otherQueue := edit(ls, func(l string) []string {
		if strings.Contains(l, "jump to next file") || strings.Contains(l, "positive depth at tail") {
			return keep(strings.Replace(l, "DISKQUEUE(t)", "DISKQUEUE(x)", 1))
		}
		return keep(l)
	})
	// The event's own jump line dropped, and only a jump of another queue left
	// after the error: the queue match, not just any jump, must carry the event.
	jumpOtherQueueOnly := after(dropLines(ls, "jump to next file"), "reading at 8160 of",
		strings.Replace(lineOf(ls, "jump to next file"), "DISKQUEUE(t)", "DISKQUEUE(x)", 1))
	// All four event lines on the client node (n1, with one server): the event
	// is the client's, not a server's, so it drops whatever its companions.
	onClient := edit(ls, func(l string) []string {
		for _, s := range []string{"disk: EIO read ino=4", "reading at 8160 of", "jump to next file", "positive depth at tail"} {
			if strings.Contains(l, s) {
				return keep(strings.Replace(l, "n0.4", "n1.4", 1))
			}
		}
		return keep(l)
	})
	for _, c := range []struct {
		name    string
		ls      []string
		excused int
		viol    int
	}{
		{"the host EIO read line after the read error (O1)", afterErr, 0, 141 - inFlight100617},
		{"the host EIO read's fault below the read position", replace(ls, "disk: EIO read ino=4", strings.Replace(eioL, "off=8192", "off=100", 1)), 0, 141 - inFlight100617},
		{"the host EIO read's fault exactly at the read position", replace(ls, "disk: EIO read ino=4", strings.Replace(eioL, "off=8192", "off=8160", 1)), 141, 0},
		// readAhead pinned as the literal (4 + 1<<20 + 26 + 4096 = 1052702
		// bytes, one buffered record's span) so a change to the constant
		// itself cannot quietly move this boundary: 8160 + 1052702 = 1060862
		// is the first offset one past the span.
		{"the host EIO read's fault exactly one readAhead past the read position", replace(ls, "disk: EIO read ino=4", strings.Replace(eioL, "off=8192", "off=1060862", 1)), 0, 141 - inFlight100617},
		{"the jump and depth lines of another incarnation (O2)", otherInc, 0, 141 - inFlight100617},
		{"the jump and depth lines of another queue (O3)", otherQueue, 0, 141 - inFlight100617},
		{"a jump line of another queue as the only jump after the error", jumpOtherQueueOnly, 0, 141 - inFlight100617},
		{"the file name without the .dat suffix (O4)", replace(ls, "reading at 8160 of", strings.ReplaceAll(errL, ".dat", ".data")), 0, 141 - inFlight100617},
		{"all four event lines on the run's client node (node >= servers)", onClient, 0, 141 - inFlight100617},
	} {
		r := Check(join(c.ls), Config{Servers: 1})
		if got := excusedWith(r, " data file (input/output error)"); got != c.excused || violations(r, "ack-without-effect") != c.viol {
			t.Errorf("%s: want %d read-excused and %d violations; got %d and %d (%s)", c.name, c.excused, c.viol, got, violations(r, "ack-without-effect"), r.Summary())
		}
	}
}

// The four event regexes are anchored: their shape matches only a whole line,
// never a copy embedded in a longer one (the ^ drop) and never a line the
// shape only prefixes (the $ drop).
func TestReadEIOAnchors(t *testing.T) {
	ls := load(t, "read-eio-100617")
	eioL := lineOf(ls, "disk: EIO read ino=4")
	errL := lineOf(ls, "reading at 8160 of")
	jumpL := lineOf(ls, "jump to next file")
	depthL := lineOf(ls, "positive depth at tail")
	// midLine rebuilds l as a guest INFO line that embeds the original after
	// its own text: the shape is all there, but not at the line's start.
	midLine := func(l string) string {
		f := strings.Fields(l)
		return f[0] + " " + f[1] + "  | nsqd INFO: something " + l
	}
	noEio := dropLines(ls, "disk: EIO read ino=4")
	for _, c := range []struct {
		name string
		ls   []string
	}{
		{"eioReadRE without its ^: the EIO line embedded in a guest line", after(noEio, "11.361088984 n0.4  spawn", midLine(eioL))},
		{"eioReadRE without its $: trailing text after the offset", replace(ls, "disk: EIO read ino=4", eioL+" while reading")},
		{"readErrRE without its ^: the error line embedded in a guest line", replace(ls, "reading at 8160 of", midLine(errL))},
		{"readErrRE without its $: trailing text after the error", replace(ls, "reading at 8160 of", errL+" twice")},
		{"readJumpRE without its ^: the jump line embedded in a guest line", replace(ls, "jump to next file", midLine(jumpL))},
		{"readJumpRE without its $: trailing text after the jump", replace(ls, "jump to next file", jumpL+" again")},
		{"readDepthRE without its ^: the depth line embedded in a guest line", replace(ls, "positive depth at tail", midLine(depthL))},
		{"readDepthRE without its $: trailing text after the depth", replace(ls, "positive depth at tail", depthL+" now")},
	} {
		r := Check(join(c.ls), Config{Servers: 1})
		if got := excusedWith(r, " data file (input/output error)"); got != 0 || violations(r, "ack-without-effect") != 141-inFlight100617 {
			t.Errorf("%s: want 0 read-excused and %d violations; got %d and %d (%s)", c.name, 141-inFlight100617, got, violations(r, "ack-without-effect"), r.Summary())
		}
	}
}
