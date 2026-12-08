package check

// Rule 5 (README promises table, row 2): an nsqd data-file read error on an
// injected EIO loses what the file still held — the host's "disk: EIO read"
// line of the same node and incarnation first, then go-diskqueue's "reading
// at N of <file> ... input/output error", its "jump to next file" and the
// "positive depth at tail (K)" that bounds the loss — an IO subsystem
// failure, inside nsq's documented caveat. The fixtures are three real sweep
// fail runs of sw-nsq-ext4ab-1112 (seeds 100617, 101756, 102848). Every
// negative edits one trace in one place; the unedited run is the control.

import (
	"strings"
	"testing"
)

// At origin/main (without rule 5) each fixture's losses split the same way:
// what rules 1-3 already excused, and the rest as violations. Rule 5 moves
// exactly the rest, capped by the tail depth K, and nothing else changes:
// the run is ok, with every loss listed in Report.Excused.
func TestReadEIOExcuse(t *testing.T) {
	for _, c := range []struct {
		name                 string
		recv, acked, r13, r5 int
	}{
		{"read-eio-100617", 234, 404, 29, 141},
		{"read-eio-101756", 117, 464, 81, 266},
		{"read-eio-102848", 82, 401, 129, 190},
	} {
		r := Check(join(load(t, c.name)), Config{Servers: 1})
		if !r.OK() || len(r.Violations) != 0 || len(r.Excused) != c.r13+c.r5 {
			t.Fatalf("%s: want ok with %d excused; got %s / %v / %d excused", c.name, c.r13+c.r5, r.Summary(), r.Violations, len(r.Excused))
		}
		if n := excusedWith(r, " data file (input/output error)"); n != c.r5 {
			t.Fatalf("%s: want %d losses excused by the read error; got %d", c.name, c.r5, n)
		}
		// The client's own missing count is the run's losses: recv + (r13 + r5) = acked.
		if r.Stats.Recv != c.recv || r.Stats.Acked != c.acked {
			t.Fatalf("%s: fixture changed: %s", c.name, r.Summary())
		}
	}
}

// lineOf is the first line containing sub.
func lineOf(ls []string, sub string) string {
	for _, l := range ls {
		if strings.Contains(l, sub) {
			return l
		}
	}
	panic("no line with " + sub)
}

// The four lines of seed 100617's read event, and one edit of them each. The
// run keeps 29 losses excused by rule 1 (its power losses) whatever the
// edit; the 141 the read error covers are what is at stake.
func TestReadEIOIsBound(t *testing.T) {
	ls := load(t, "read-eio-100617")
	eioL := lineOf(ls, "disk: EIO read ino=4")
	subs := []string{"disk: EIO read ino=4", "reading at 8160 of", "jump to next file", "positive depth at tail"}
	// without drops the whole event; evLines lists its lines in trace order.
	without := func(ls []string) []string {
		return edit(ls, func(l string) []string {
			for _, s := range subs {
				if strings.Contains(l, s) {
					return nil
				}
			}
			return keep(l)
		})
	}
	evLines := func(ls []string) (ev []string) {
		for _, l := range ls {
			for _, s := range subs {
				if strings.Contains(l, s) {
					ev = append(ev, l)
					break
				}
			}
		}
		return ev
	}
	// retime swaps the timestamp of every event line for at.
	retime := func(at string, ev []string) []string {
		var out []string
		for _, l := range ev {
			f := strings.Fields(l)
			out = append(out, at+" "+strings.Join(f[1:], " "))
		}
		return out
	}
	// onChannelQueue renames the event's queue and file to the channel's.
	onChannelQueue := func(ls []string) []string {
		return edit(ls, func(l string) []string {
			if !strings.Contains(l, "reading at 8160 of") && !strings.Contains(l, "jump to next file") && !strings.Contains(l, "positive depth at tail") {
				return keep(l)
			}
			r := strings.Replace(l, "DISKQUEUE(t)", "DISKQUEUE(t:ch)", 1)
			return keep(strings.ReplaceAll(r, "/data/t.diskqueue.000000.dat", "/data/t:ch.diskqueue.000000.dat"))
		})
	}
	decided := field(t, ls, "CLIENT dump drained", "")
	// The rule-5-excused loss with the earliest pub.ok: its ack time is the
	// event's left window edge (every other loss the event could cover was
	// acked strictly after it).
	leftEdge := ""
	for _, e := range Check(join(ls), Config{Servers: 1}).Excused {
		if !strings.Contains(e, " data file (input/output error)") {
			continue
		}
		id := lossIDRE.FindStringSubmatch(e)[1]
		ok := ""
		for _, l := range ls {
			if strings.HasSuffix(l, "EV pub.ok id="+id) {
				ok = strings.Fields(l)[0]
				break
			}
		}
		if ok == "" {
			t.Fatalf("no pub.ok for the excused loss %s", id)
		}
		if leftEdge == "" || secs([]byte(ok)) < secs([]byte(leftEdge)) {
			leftEdge = ok
		}
	}
	if leftEdge == "" {
		t.Fatal("control: no loss excused by the read error")
	}
	depthBefore := after(dropLines(ls, "positive depth at tail"), "11.361088984 n0.4  spawn",
		strings.Replace(lineOf(ls, "positive depth at tail"), "12.022634284", "11.361088984", 1))
	jumpBefore := after(dropLines(ls, "jump to next file"), "11.361088984 n0.4  spawn",
		strings.Replace(lineOf(ls, "jump to next file"), "12.022634284", "11.361088984", 1))
	// The event retimed to at, on the trace (queue t, holds true) or on the
	// channel's queue (holds true past the channel's creation, so the window
	// decides, not the site).
	reTimed := func(at string, ls []string) []string {
		return append(without(ls), retime(at, evLines(ls))...)
	}
	for _, c := range []struct {
		name    string
		ls      []string
		excused int // rule 5's own: 141 stands; 100 under the smaller cap (the K is the event's own, not shared with rule 1); 0 when the event drops (rule 1's in-flight form then takes inFlight100617 of the 141)
		viol    int
	}{
		{"control: the recorded event", ls, 141, 0},
		{"no host EIO read line", dropLines(ls, "disk: EIO read ino=4"), 0, 141 - inFlight100617},
		{"the host EIO read on the node's previous incarnation", replace(ls, "disk: EIO read ino=4", strings.Replace(eioL, "n0.4", "n0.3", 1)), 0, 141 - inFlight100617},
		{"no jump line", dropLines(ls, "jump to next file"), 0, 141 - inFlight100617},
		{"no depth line (fail closed)", dropLines(ls, "positive depth at tail"), 0, 141 - inFlight100617},
		{"the depth line before the read error", depthBefore, 0, 141 - inFlight100617},
		{"the jump line before the read error", jumpBefore, 0, 141 - inFlight100617},
		{"the tail depth below the losses: the excess stays", replace(ls, "positive depth at tail", strings.Replace(lineOf(ls, "positive depth at tail"), "(170)", "(100)", 1)), 100, 41},
		{"the read error on the channel's queue", onChannelQueue(ls), 0, 141 - inFlight100617},
		// The topic does not hand its backlog to the channel at the creation
		// (12.022634284): t's reader moves it one record at a time, so an
		// event of t's own reader after that still drops what was past it
		// (readHolds; seed 31519 in readio_chan_test.go is the real run).
		{"the read error on the topic's queue after the channel's creation", reTimed("12.500000000", ls), 141, 0},
		{"the file is not the queue's own data file", replace(ls, "reading at 8160 of", strings.ReplaceAll(lineOf(ls, "reading at 8160 of"), "/data/t.diskqueue.000000.dat", "/data/x.diskqueue.000000.dat")), 0, 141 - inFlight100617},
		{"the read error at the earliest lost pub.ok (the window's left edge)", reTimed(leftEdge, ls), 0, 141 - inFlight100617},
		{"the read error on the channel's queue at the decision line (the window's right edge)", reTimed(decided, onChannelQueue(ls)), 0, 141 - inFlight100617},
		{"the read error on the channel's queue after the window, 19.95 s", reTimed("19.950000000", onChannelQueue(ls)), 0, 141 - inFlight100617},
	} {
		r := Check(join(c.ls), Config{Servers: 1})
		if got := excusedWith(r, " data file (input/output error)"); got != c.excused || violations(r, "ack-without-effect") != c.viol {
			t.Errorf("%s: want %d read-excused and %d violations; got %d and %d (%s)", c.name, c.excused, c.viol, got, violations(r, "ack-without-effect"), r.Summary())
		}
		if n := len(r.Excused); n != 29+141-c.viol {
			t.Errorf("%s: want 29 rule-1 and %d other excuses; got %d excused", c.name, 141-c.viol, n)
		}
	}
	// The class the old after-the-creation row pinned: a t event after the
	// creation for a loss no longer in t. The last-acked read-excused loss
	// delivered (an intact recv) shows t's reader past every write of its
	// writer into its file surely before it (passed), so the earliest-acked
	// such one is no longer in t: a violation, not rule 5's.
	var excused []string
	last, lastOK := "", int64(0)
	for _, e := range Check(join(ls), Config{Servers: 1}).Excused {
		if !strings.Contains(e, " data file (input/output error)") {
			continue
		}
		id := lossIDRE.FindStringSubmatch(e)[1]
		at := int64(-1)
		for _, l := range ls {
			if strings.HasSuffix(l, "| EV pub.ok id="+id) {
				at = secs([]byte(strings.Fields(l)[0]))
			}
		}
		if at < 0 {
			t.Fatalf("no pub.ok for the excused loss %s", id)
		}
		excused = append(excused, id)
		if last == "" || at > lastOK {
			last, lastOK = id, at
		}
	}
	pl := newCaveats(join(ls), 1)
	li, lk := pl.incOf(0, last)
	first, firstOK := "", int64(0)
	for _, id := range excused {
		if i, k := pl.incOf(0, id); k && lk && i == li && pl.writesAfter(id, last, pl.inv) && pl.spanFile(0, last) == pl.fileAt(0, topicQueue, pl.okAt[id]).id && (first == "" || pl.okAt[id] < firstOK) {
			first, firstOK = id, pl.okAt[id]
		}
	}
	if first == "" {
		t.Fatalf("no read-excused loss of %s's writer and file surely before it", last)
	}
	passedLs := after(reTimed("12.500000000", ls), "CLIENT dump drained", "13.281810362 n1.0  | EV recv nid=ffff000000000000 id="+last, "13.281810362 n1.0  | EV effect scope=nsq id="+last)
	r := Check(join(passedLs), Config{Servers: 1})
	if got := readVerdict(r, first); got != "viol" {
		t.Errorf("the read error on t after the creation, %s delivered: %s %s, want viol (%d read-excused, %s)", last, first, got, excusedWith(r, " data file (input/output error)"), r.Summary())
	}
	t.Logf("%s delivered: %d read-excused, %d violations", last, excusedWith(r, " data file (input/output error)"), violations(r, "ack-without-effect"))
}
