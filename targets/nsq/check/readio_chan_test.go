package check

// Rule 5 on the topic's queue after the channel exists (seed 31519 of the
// sweep nsqsweep2-1203, a real fail trace copied as recorded). go-diskqueue's
// reader of t hands records to the channel one at a time (nsq v1.3.0
// topic.go messagePump, one backend read per channel put), so creating the
// channel does not empty t: in 31519 the channel is created at 12.105810815
// and t's own reader still reads record after record until the injected EIO
// at 12270 of t.diskqueue.000000.dat, 1.08 s later. The 40 messages n0.2
// acked (10.59-11.13 s) were past that position: the jump abandoned them, and
// the tail depth (153) bounds the drop. The other 113 losses are power-lost
// (rule 1) and spend none of K.

import (
	"strings"
	"testing"
)

// The four lines of 31519's read event.
var ev31519 = []string{"disk: EIO read ino=4 off=12288", "reading at 12270 of", "jump to next file", "positive depth at tail (153)"}

// retime31519 moves the read event (its four lines) to time at, after the
// rest of the trace; on the channel's queue when ch is set.
func retime31519(ls []string, at string, ch bool) []string {
	var out, ev []string
	for _, l := range ls {
		hit := false
		for _, s := range ev31519 {
			hit = hit || strings.Contains(l, s)
		}
		if !hit {
			out = append(out, l)
			continue
		}
		f := strings.Fields(l)
		l = at + " " + strings.Join(f[1:], " ")
		if ch && !strings.Contains(l, "disk: EIO") {
			l = strings.ReplaceAll(strings.Replace(l, "DISKQUEUE(t)", "DISKQUEUE(t:ch)", 1), "/data/t.diskqueue.000000.dat", "/data/t:ch.diskqueue.000000.dat")
		}
		ev = append(ev, l)
	}
	return append(out, ev...)
}

func TestReadEIOTopicAfterChannel(t *testing.T) {
	ls := load(t, "read-eio-31519")
	created := field(t, ls, "TOPIC(t): new channel(ch)", "")
	decided := field(t, ls, "CLIENT dump drained", "")
	if created != "12.105810815" || decided != "15.186325345" {
		t.Fatalf("fixture changed: creation %s, decision %s", created, decided)
	}
	r := Check(join(ls), Config{Servers: 1})
	if !r.OK() || len(r.Violations) != 0 || len(r.Excused) != 153 || r.Stats.Acked != 503 || r.Stats.Recv != 350 {
		t.Fatalf("control: want ok with 153 excused (503 acked, 350 recv); got %s / %v / %d excused", r.Summary(), r.Violations, len(r.Excused))
	}
	for _, c := range []struct {
		name          string
		ls            []string
		excused, viol int
	}{
		{"control: the recorded event, t's reader after the channel's creation", ls, 40, 0},
		{"the tail depth below the losses: the excess stays", replace(ls, "positive depth at tail (153)", strings.Replace(lineOf(ls, "positive depth at tail (153)"), "(153)", "(39)", 1)), 39, 1},
		{"no depth line (fail closed)", dropLines(ls, "positive depth at tail (153)"), 0, 40},
		{"no host EIO read line", dropLines(ls, "disk: EIO read ino=4"), 0, 40},
		// t holds a message until its own reader passes it, before the
		// creation or after it: every time inside the window excuses.
		{"the event on t before the channel's creation, 11.5 s", retime31519(ls, "11.500000000", false), 40, 0},
		{"the event on t just after the channel's creation, 12.105810816", retime31519(ls, "12.105810816", false), 40, 0},
		{"the event on t at 14.0 s", retime31519(ls, "14.000000000", false), 40, 0},
		{"the event on t just before the decision, 15.186325344", retime31519(ls, "15.186325344", false), 40, 0},
		// The window's ends and the channel's queue stay bound.
		{"the event on t at the decision (the window's right edge)", retime31519(ls, decided, false), 0, 40},
		// Three losses share the last pub.ok, 11.132152558: an event at that
		// instant is outside their windows (strictly after the pub.ok).
		{"the event on t at the last pub.ok (the window's left edge)", retime31519(ls, lastOK31519(t, ls), false), 37, 3},
		{"the event on t:ch at the recorded time (the losses never reached the channel's file)", retime31519(ls, "13.190810815", true), 0, 40},
		{"the event on t:ch before the channel's creation", retime31519(ls, "12.000000000", true), 0, 40},
		// Another queue's file and reader, write lines included, never held
		// the topic's messages: only t is unbounded.
		{"every t line renamed to a queue u", edit(ls, func(l string) []string {
			return keep(strings.ReplaceAll(strings.ReplaceAll(l, "DISKQUEUE(t)", "DISKQUEUE(u)"), "/data/t.diskqueue.", "/data/u.diskqueue."))
		}), 0, 40},
	} {
		r := Check(join(c.ls), Config{Servers: 1})
		if got := excusedWith(r, " data file (input/output error)"); got != c.excused || violations(r, "ack-without-effect") != c.viol {
			t.Errorf("%s: want %d read-excused and %d violations; got %d and %d (%s)", c.name, c.excused, c.viol, got, violations(r, "ack-without-effect"), r.Summary())
		}
		if n := len(r.Excused); n != 113+c.excused {
			t.Errorf("%s: want 113 other and %d read excuses; got %d excused", c.name, c.excused, n)
		}
	}
}

// lastOK31519 is the time of the last pub.ok of the trace (n0.2's last ack).
func lastOK31519(t *testing.T, ls []string) string {
	t.Helper()
	last := ""
	for _, l := range ls {
		if strings.Contains(l, "| EV pub.ok id=") {
			last = strings.Fields(l)[0]
		}
	}
	if last == "" {
		t.Fatal("no pub.ok")
	}
	return last
}
