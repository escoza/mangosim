package check

// The two over-excuse probes of reviews r1 and r2, re-read under round 3's
// model (file membership, one K per event): P1 pins where the new bound sits
// — rule 1's 29 plus the event's own K=170 in-file losses — and P2 keeps the
// guard that a depth line never caps two events (the 1:1 binding gives the
// second event no K of its own).

import (
	"strings"
	"testing"
)

// itoa is the decimal spelling of n (n >= 0).
func itoa(n int) string {
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	if s == "" {
		return "0"
	}
	return s
}

// addLost inserts n acked, never-delivered publishes with their pub.ok at
// pubAt, their pub.inv/pub.ok pairs right after the trace's last pub.ok (so
// each synthetic id is one of the queue's newest records: a member of every
// tail whose cutoff — the event's time — is past pubAt), their kit acks after
// the c0-94 one, and the client's acked/missing counts patched to match: each
// synthetic id is a real loss.
func addLostAt(ls []string, n int, pubAt string) []string {
	id := func(k int) string { return "zz-" + string(rune('a'+k/26)) + string(rune('a'+k%26)) }
	var add []string
	for k := 0; k < n; k++ {
		add = append(add, pubAt+" n1.0  | EV pub.inv id="+id(k), pubAt+" n1.0  | EV pub.ok id="+id(k))
	}
	last := 0
	for i, l := range ls {
		if strings.Contains(l, "| EV pub.ok id=") {
			last = i
		}
	}
	out := make([]string, 0, len(ls)+2*n)
	out = append(out, ls[:last+1]...)
	out = append(out, add...)
	ls = append(out, ls[last+1:]...)
	var acks []string
	for k := 0; k < n; k++ {
		acks = append(acks, "13.281810362 n1.0  | EV ack scope=nsq id="+id(k))
	}
	ls = after(ls, "13.281810362 n1.0  | EV ack scope=nsq id=c0-94", acks...)
	return edit(ls, func(l string) []string {
		if strings.Contains(l, "CLIENT DONE puts 407 acked 404") {
			return keep(strings.Replace(l, "puts 407 acked 404", "puts "+itoa(407+n)+" acked "+itoa(404+n), 1))
		}
		if strings.Contains(l, "CLIENT dump start acked 404") {
			return keep(strings.Replace(l, "acked 404", "acked "+itoa(404+n), 1))
		}
		if strings.Contains(l, "CLIENT dump drained recv=234 missing=170 acked=404") {
			return keep(strings.Replace(l, "missing=170 acked=404", "missing="+itoa(170+n)+" acked="+itoa(404+n), 1))
		}
		return keep(l)
	})
}

// probeReport checks ls and logs the counts the probes assert on.
func probeReport(t *testing.T, name string, ls []string) *Report {
	t.Helper()
	r := Check(join(ls), Config{Servers: 1})
	t.Logf("%s: ok=%v viol=%d excused=%d rule5=%d summary=%s", name, r.OK(), violations(r, "ack-without-effect"), len(r.Excused), excusedWith(r, " data file (input/output error)"), r.Summary())
	return r
}

// P1 (r1's B1), under round 3: the synthetic losses are acked in the plain
// window but written into the abandoned file itself (100617's queue never
// rolls), so file membership alone cannot tell them from the real drop; the
// bound is rule 1's 29 plus the event's own K=170 = 199 in-file losses. At
// n=29 the run sits exactly inside it (ok — the depth line's granularity is
// the model's stated approximation), at n=60 thirty-one stay violations.
//
// Which 31, under passed's last-K bound: c0-94 and c1-87 (n0.1's, acked at
// 7.1055009, the instant every synthetic id is invoked) have 176 n0.1 writes
// into 000000 surely after them and acked before the event — the 60
// synthetic ids and 116 real losses first invoked at or after 7.1055009 —
// and 176 >= K=170, so the drop did not reach them: 2 violations by passed.
// Each synthetic id has the 116 real later writes, under K; the other 59
// synthetic ids are no order to it (each one's pub.inv is at the others'
// pub.ok, so strictlyAfter holds neither way), and no write order could put
// 59 of them after each one. The 199 others are candidates for the one
// K=170 budget: 29 violations. 2 + 29 = 31, 170 by rule 5.
func TestReviewProbeSlack(t *testing.T) {
	ls := load(t, "read-eio-100617")
	probeReport(t, "control", ls)
	r := probeReport(t, "slack-inside", addLostAt(ls, 29, "7.105500900"))
	if !r.OK() {
		t.Errorf("UNDEREXCUSE slack-inside: 199 in-file losses = rule 1's 29 + K 170, want ok; got %s", r.Summary())
	}
	if got := violations(r, "ack-without-effect"); got != 0 {
		t.Errorf("slack-inside: want 0 violations; got %d", got)
	}
	r = probeReport(t, "slack-over", addLostAt(ls, 60, "7.105500900"))
	if r.OK() {
		t.Errorf("OVEREXCUSE slack-over: 230 in-file losses > rule 1's 29 + K 170, want violations; got %s", r.Summary())
	}
	if got := violations(r, "ack-without-effect"); got != 31 {
		t.Errorf("slack-over: want 31 violations (230 - 29 - 170); got %d", got)
	}
	if got := excusedWith(r, " data file (input/output error)"); got != 170 {
		t.Errorf("slack-over: want 170 rule-5 excuses (the whole K); got %d", got)
	}
	for _, id := range []string{"c0-94", "c1-87"} {
		if got := readVerdict(r, id); got != "viol" {
			t.Errorf("slack-over: %s (176 surely-later writes >= K) %s, want viol", id, got)
		}
	}
}

// P2 (r1's B2), under round 3: a second read error on the earlier file
// (t.diskqueue.000000.dat) at 11.361, no depth line of its own — exactly
// go-diskqueue's multi-file shape — and the recorded event moved to 000001.
// The one depth line binds 1:1 to the recorded event (the error line
// immediately before it), whose renamed file holds none of the losses, so
// rule 5 excuses nothing: the depth line never doubles as the second event's
// K, and the 60 added losses stay violations.
func TestReviewProbeSharedK(t *testing.T) {
	ls := load(t, "read-eio-100617")
	ls = edit(ls, func(l string) []string {
		if strings.Contains(l, "reading at 8160 of") || strings.Contains(l, "jump to next file") {
			return keep(strings.ReplaceAll(l, "t.diskqueue.000000.dat", "t.diskqueue.000001.dat"))
		}
		return keep(l)
	})
	ls = after(ls, "11.361088984 n0.4  spawn",
		"11.361088984 n0.4  disk: EIO read ino=4 off=0",
		"11.361088984 n0.4  | nsqd ERROR: DISKQUEUE(t) reading at 0 of /data/t.diskqueue.000000.dat - read /data/t.diskqueue.000000.dat: input/output error",
		"11.361088984 n0.4  | nsqd WARNING: DISKQUEUE(t) jump to next file and saving bad file as /data/t.diskqueue.000000.dat.bad")
	probeReport(t, "two-events control", ls)
	n := 60
	r := probeReport(t, "second-event-no-K", addLostAt(ls, n, "7.105500900"))
	if got := excusedWith(r, " data file (input/output error)"); got != 0 {
		t.Errorf("OVEREXCUSE shared K: rule 5 excused %d with no event both holding the losses and owning a depth line (added %d lost)", got, n)
	}
}
