package check

// Rule 5's FIFO bound (passed) on seed 31519. A disk queue is read in write
// order, so a delivered record that n0.2 wrote into t's file after a lost
// one proves t's reader had passed the lost one before the jump: the t read
// error did not drop it, whatever K's slack allows (review of #1856, shapes
// (a) and (b)). The fixture's 40 rule-5 losses are all of n0.2's writes; none
// was delivered.

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
)

// writes31519 is n0.2's 40 acked writes into t.diskqueue.000000.dat, in
// pub.ok order (the first three were invoked while n0.2 was not yet up, so
// their own write order is unknown; every later one's first pub.inv is at or
// after c2-159's pub.ok).
var writes31519 = strings.Fields(`c2-159 c1-149 c0-155 c1-150 c2-160 c0-156 c2-161 c1-151 c0-157 c2-162
	c1-152 c0-158 c2-163 c1-153 c2-164 c1-154 c0-159 c1-155 c0-160 c2-165
	c1-156 c2-166 c1-157 c0-161 c2-167 c1-158 c0-162 c2-168 c1-159 c2-169
	c0-163 c1-160 c2-170 c0-164 c1-161 c2-171 c1-162 c0-165 c2-172 c1-163`)

// deliver31519 adds an intact delivery (EV recv and EV effect) of each op id
// in the consume phase, right after c1-0's.
func deliver31519(ls []string, ids ...string) []string {
	var lines []string
	for i, id := range ids {
		lines = append(lines, fmt.Sprintf("13.301870658 n1.0  | EV recv nid=ffff%012d id=%s", i, id), "13.301870658 n1.0  | EV effect scope=nsq id="+id)
	}
	return after(ls, "13.301870658 n1.0  | EV effect scope=nsq id=c1-0", lines...)
}

// others31519 is writes31519 without id.
func others31519(id string) []string {
	var out []string
	for _, w := range writes31519 {
		if w != id {
			out = append(out, w)
		}
	}
	return out
}

// timeRE is a trace line's time field.
var timeRE = regexp.MustCompile(`^\d+\.\d{9}$`)

// splitN02 moves every n0.2 line strictly after killAt to incarnation n0.3,
// and inserts n0.2's plain kill at killAt, n0.3's spawn at spawnAt and its
// reopen of t's file (the same name, no jump: the same file identity) at
// openAt.
func splitN02(t *testing.T, ls []string, killAt, spawnAt, openAt string) []string {
	t.Helper()
	cut := secs([]byte(killAt))
	var out []string
	done := false
	for _, l := range ls {
		if f := strings.Fields(l); len(f) > 0 && timeRE.MatchString(f[0]) && secs([]byte(f[0])) > cut {
			if !done {
				done = true
				out = append(out, killAt+" n0.2  KILL", spawnAt+" n0.3  spawn", openAt+" n0.3  | nsqd INFO: DISKQUEUE(t): writeOne() opened /data/t.diskqueue.000000.dat")
			}
			l = strings.Replace(l, " n0.2 ", " n0.3 ", 1)
		}
		out = append(out, l)
	}
	if !done {
		t.Fatal("nothing after the cut")
	}
	return out
}

// renameAfter31519 splits n0.2 into n0.3 at at (around 10.920 s).
func renameAfter31519(t *testing.T, ls []string, at string) []string {
	t.Helper()
	return splitN02(t, ls, at, "10.920500000", "10.920600000")
}

// withK31519 replaces seed 31519's tail depth (153) with k.
func withK31519(ls []string, k string) []string {
	return replace(ls, "positive depth at tail (153)", strings.Replace(lineOf(ls, "positive depth at tail (153)"), "(153)", "("+k+")", 1))
}

// addDelivered31519 adds a delivered publish c9-0 invoked at invAt and acked
// at okAt, patching the client's puts, acked and recv counts to match.
func addDelivered31519(ls []string, invAt, okAt string) []string {
	ls = edit(ls, func(l string) []string {
		return keep(strings.NewReplacer("puts 503", "puts 504", "acked 503", "acked 504", "acked=503", "acked=504", "recv 350", "recv 351", "recv=350", "recv=351").Replace(l))
	})
	ls = after(ls, "15.186325345 n1.0  | CLIENT dump drained", invAt+" n1.0  | EV pub.inv id=c9-0", okAt+" n1.0  | EV pub.ok id=c9-0")
	ls = after(ls, "15.186325345 n1.0  | EV ack scope=nsq id=c1-163", "15.186325345 n1.0  | EV ack scope=nsq id=c9-0")
	return deliver31519(ls, "c9-0")
}

// readVerdict is id's verdict in r: "read" when rule 5 excused it, "viol"
// when it is an ack-without-effect violation, "other" otherwise.
func readVerdict(r *Report, id string) string {
	pre := `ack-without-effect: "` + id + `" `
	for _, e := range r.Excused {
		if strings.HasPrefix(e, pre) && strings.Contains(e, " data file (input/output error)") {
			return "read"
		}
	}
	for _, v := range checker.Texts(r.Violations) {
		if strings.HasPrefix(v, pre) {
			return "viol"
		}
	}
	return "other"
}

func TestReadEIOReaderPassed(t *testing.T) {
	ls := load(t, "read-eio-31519")
	if got := lastOK31519(t, ls); got != "11.132152558" {
		t.Fatalf("fixture changed: last pub.ok %s", got)
	}
	n03 := renameAfter31519(t, ls, "10.920000000")
	k37 := withK31519(ls, "37")
	for _, c := range []struct {
		name          string
		ls            []string
		excused, viol int
		probe         string // loss id to check; "" defaults to c2-159
		verdict       string // probe's verdict
	}{
		{"control: no n0.2 write delivered", ls, 40, 0, "", "read"},
		// (a) n0.2's last write, c1-163 (first invoked at 10.926, after
		// every loss's pub.ok but c0-165's and c2-172's, which are
		// concurrent with it: unknown order, fail closed), delivered.
		{"(a) only c1-163, n0.2's last write, delivered", deliver31519(ls, "c1-163"), 0, 39, "", "viol"},
		{"(b) every n0.2 write but c2-159 delivered", deliver31519(ls, others31519("c2-159")...), 0, 1, "", "viol"},
		// c2-159 was acked first, but c1-149 and c0-155 were invoked
		// before its pub.ok on other connections: by pub.ok time c2-159
		// is before them, by write order unknown (fail closed). Every
		// other loss was first invoked after c2-159's pub.ok.
		{"c2-159 delivered: write order, not pub.ok time", deliver31519(ls, "c2-159"), 37, 2, "", "other"},
		// A delivery invoked at or after the event went in after the jump.
		{"a publish invoked after the event, delivered", addDelivered31519(ls, "13.500000000", "13.600000000"), 40, 0, "", "read"},
		{"a publish invoked at the event's instant, delivered", addDelivered31519(ls, "13.190810815", "13.600000000"), 40, 0, "", "read"},
		// n0.2 killed at 10.920 and n0.3 reopens the same file: c1-163 and
		// c2-172 are n0.3's, c0-165 (invoked at 10.9189) either's. n0.3's
		// c1-163 delivered proves nothing about n0.2's 37 (a restart
		// writes from its metadata's position); c0-165 (either's) and
		// c2-172 were invoked before c1-163's pub.ok: unknown order, fail
		// closed.
		{"n0.3's c1-163 delivered: another incarnation", deliver31519(n03, "c1-163"), 37, 2, "", "read"},
		// c1-162 is n0.2's (10.9099..10.9192), concurrent with c0-165
		// (10.9189..11.132, unknown writer: incOf leaves inc=3, known=false).
		// Delivered c1-162 must still refuse c0-165 even though 2 != 3.
		{"n0.2's c1-162 delivered: unknown-writer c0-165 still refused", deliver31519(n03, "c1-162"), 2, 37, "c0-165", "viol"},
		// c0-165's writer is unknown (n0.2 or n0.3). The event is after the
		// channel's creation, so the trace cannot show c0-165 is not a later
		// record of each loss's file: every one of the 39 is refused (fail
		// closed; at or before the creation such a delivery proves nothing,
		// TestReadEIO3894NoLaterFileExcuse's positive control).
		{"c0-165 of either incarnation delivered (unknown writer, after the creation: fail closed)", deliver31519(n03, "c0-165"), 0, 39, "", "viol"},
		// A t write-file change at 11.0 puts c0-165 and c2-172 (acked at
		// 11.132) out of the abandoned file and gives c1-163 (10.926 to
		// 11.132) no one file. After the creation that unknown file refuses
		// the 37 before it (fail closed); the other two are not in the file.
		{"c1-163 delivered across a write-file change (unknown file, after the creation: fail closed)", deliver31519(after(ls, "11.132152558 n1.0  | EV pub.ok id=c1-163", "11.000000000 n0.2  | nsqd INFO: DISKQUEUE(t): writeOne() opened /data/t.diskqueue.000001.dat"), "c1-163"), 0, 39, "", "viol"},
		// K = 20: c2-159 has 37 surely-later writes of n0.2 into its file
		// acked before the event, so it was not among the last 20.
		{"K below the later writes: not among the file's last K", withK31519(ls, "20"), 20, 20, "", "viol"},
		// The boundary: c2-159 and c1-149 have exactly 37 each (K or more
		// refuses), the other 38 fewer; the budget takes 37 of those.
		{"K equal to c2-159's later writes, 37", k37, 37, 3, "", "viol"},
		// Life-boundary pins on K=37: a life starting at pub.ok, ending at
		// pub.inv, or killed at its own spawn instant does not widen any
		// writer to unknown, so c2-159 keeps 37 later writes and stays viol.
		{"K=37 with n0.3 spawned at c2-159's pub.ok", after(k37, "10.591574292 n1.0  | EV pub.ok id=c2-159", "10.591574292 n0.3  spawn", "10.592000000 n0.3  KILL"), 37, 3, "", "viol"},
		{"K=37 with n0.3 killed at c1-150's pub.inv", after(k37, "10.591574292 n1.0  | EV pub.ok id=c2-159", "10.592000000 n0.3  spawn", "10.595263841 n0.3  KILL"), 37, 3, "", "viol"},
		{"K=37 with n0.3 killed at its spawn instant", after(k37, "10.591574292 n1.0  | EV pub.ok id=c2-159", "10.592000000 n0.3  spawn", "10.592000000 n0.3  KILL"), 37, 3, "", "viol"},
		// Count-side pin on K=37: an unknown writer for c2-159 (n0.2/n0.3
		// split at 10.585) stops n0.3's later writes from counting, so c2-159
		// stays excused.
		{"K=37 with c2-159 spanning a kill: n0.3 writes do not count", splitN02(t, k37, "10.585000000", "10.586000000", "10.587000000"), 37, 3, "", "read"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := Check(join(c.ls), Config{Servers: 1})
			if got := excusedWith(r, " data file (input/output error)"); got != c.excused || violations(r, "ack-without-effect") != c.viol {
				t.Errorf("want %d read-excused and %d violations; got %d and %d (%s)", c.excused, c.viol, got, violations(r, "ack-without-effect"), r.Summary())
			}
			id := c.probe
			if id == "" {
				id = "c2-159"
			}
			if got := readVerdict(r, id); got != c.verdict {
				t.Errorf("%s %s, want %s", id, got, c.verdict)
			}
		})
	}
}

// Which later write is delivered does not matter: the first, a middle one or
// the last in pub.ok order, or any other alone, c2-159 (no write surely
// before it) is a violation and the rest split between the two verdicts.
func TestReadEIOReaderPassedAnyLater(t *testing.T) {
	ls := load(t, "read-eio-31519")
	later := others31519("c2-159")
	for _, q := range []string{later[0], later[len(later)/2], later[len(later)-1]} {
		if r := Check(join(deliver31519(ls, q)), Config{Servers: 1}); readVerdict(r, "c2-159") != "viol" {
			t.Errorf("%s delivered: c2-159 %s, want viol (%s)", q, readVerdict(r, "c2-159"), r.Summary())
		}
	}
	for _, q := range later {
		r := Check(join(deliver31519(ls, q)), Config{Servers: 1})
		if got := readVerdict(r, "c2-159"); got != "viol" {
			t.Errorf("%s delivered: c2-159 %s, want viol", q, got)
		}
		if n := excusedWith(r, " data file (input/output error)") + violations(r, "ack-without-effect"); n != 39 {
			t.Errorf("%s delivered: %d read-excused plus violations, want 39", q, n)
		}
	}
	// The mirror: c1-163, n0.2's last write, stays excused when a write
	// surely before it (every one acked by its first pub.inv, 10.926) is
	// delivered, and not when one of unknown order (c0-165, c2-172) is.
	for _, q := range others31519("c1-163") {
		want := "read"
		if q == "c0-165" || q == "c2-172" {
			want = "viol"
		}
		if got := readVerdict(Check(join(deliver31519(ls, q)), Config{Servers: 1}), "c1-163"); got != want {
			t.Errorf("%s delivered: c1-163 %s, want %s", q, got, want)
		}
	}
}

// strictlyAfter on spans at one instant (addLostAt's shape: each synthetic
// publish's pub.inv and pub.ok at 7.1055009, n0.1's file 000000 of seed
// 100617, the event at the channel's creation). Neither of two such
// publishes is surely after the other, so a delivered one is an unknown
// order to the lost one, which counts as later (fail closed: the lost one is
// refused), and in the last-K count neither counts the other.
func TestReadEIOPassedOneInstant(t *testing.T) {
	ls := addLostAt(load(t, "read-eio-100617"), 2, "7.105500900")
	r := Check(join(ls), Config{Servers: 1})
	if got := readVerdict(r, "zz-aa"); got != "read" {
		t.Fatalf("control: zz-aa %s, want read (%s)", got, r.Summary())
	}
	del := after(ls, "12.030925407 n1.0  | EV effect scope=nsq id=c0-0",
		"12.030925407 n1.0  | EV recv nid=ffff000000000001 id=zz-ab", "12.030925407 n1.0  | EV effect scope=nsq id=zz-ab")
	r = Check(join(del), Config{Servers: 1})
	if got := readVerdict(r, "zz-aa"); got != "viol" {
		t.Errorf("zz-ab delivered, one instant with zz-aa: zz-aa %s, want viol (%s)", got, r.Summary())
	}
	p := newCaveats(join(ls), 1)
	if p.strictlyAfter("zz-aa", "zz-ab") || p.strictlyAfter("zz-ab", "zz-aa") {
		t.Errorf("one-instant spans: want no order either way")
	}
	if !p.strictlyAfter("c0-94", "zz-aa") || p.strictlyAfter("zz-aa", "c0-94") {
		t.Errorf("zz-aa invoked at c0-94's pub.ok: want zz-aa after c0-94 only")
	}
	if !p.strictlyAfter("c0-21", "c0-22") || p.strictlyAfter("c0-22", "c0-21") {
		t.Errorf("one connection's ops: want c0-22 after c0-21 only")
	}
}

// created31519 is the fixture's channel-creation line (12.106 s, before the
// t read error at 13.191 s).
const created31519 = "12.105810815 n0.2  | nsqd INFO: TOPIC(t): new channel(ch)"

// At or before the channel's creation, and in a trace with no creation line
// (no channel, no pump), a delivered publish whose writer or file the trace
// cannot name proves nothing about the loss (rule 5 as it was before passed):
// a kill and a restart inside its span may have written it twice, and the
// delivery may be of the other copy. c2-159 stays excused. The same two
// shapes after the creation refuse it (TestReadEIOReaderPassed's "unknown
// writer" and "unknown file" rows), so each shape tells the guard apart from
// one that drops it.
func TestReadEIOPassedBeforeCreation(t *testing.T) {
	ls := load(t, "read-eio-31519")
	lineOf(ls, created31519)
	for _, w := range []struct {
		name string
		ls   []string
	}{
		{"no creation line", replace(ls, created31519)},
		{"creation at the event's instant", replace(ls, created31519, strings.Replace(created31519, "12.105810815", "13.190810815", 1))},
	} {
		for _, c := range []struct {
			name string
			ls   []string
		}{
			// n0.2 killed at 10.920, n0.3 reopens the same file: c0-165
			// (10.9189 to 11.132) has either writer, its whole span in the
			// one file identity.
			{"c0-165 of either incarnation delivered (unknown writer)", deliver31519(renameAfter31519(t, w.ls, "10.920000000"), "c0-165")},
			// n0.2's c1-163 (10.926 to 11.132) across a t write-file
			// change at 11.0: a known writer, no one file.
			{"c1-163 delivered across a write-file change (unknown file)", deliver31519(after(w.ls, "11.132152558 n1.0  | EV pub.ok id=c1-163", "11.000000000 n0.2  | nsqd INFO: DISKQUEUE(t): writeOne() opened /data/t.diskqueue.000001.dat"), "c1-163")},
		} {
			r := Check(join(c.ls), Config{Servers: 1})
			if got := readVerdict(r, "c2-159"); got != "read" {
				t.Errorf("%s, %s: c2-159 %s, want read (%s)", w.name, c.name, got, r.Summary())
			}
		}
	}
}

// passed's last-K count counts only writes into the loss's own file
// identity. A t write-file change at 10.690 leaves c2-159 two surely-later
// writes in t.diskqueue.000000.dat (c1-150, c2-160; c0-156, c2-161 and
// c1-151 span the change, the 32 after it are in 000001), so with K = 20 it
// may be among the file's last K: excused. The same K with every write in
// the one file refuses it (TestReadEIOReaderPassed, "K below the later
// writes").
func TestReadEIOPassedCountsOneFile(t *testing.T) {
	ls := load(t, "read-eio-31519")
	ls = replace(ls, "positive depth at tail (153)", strings.Replace(lineOf(ls, "positive depth at tail (153)"), "(153)", "(20)", 1))
	ls = after(ls, "10.679146793 n1.0  | EV pub.ok id=c2-160", "10.690000000 n0.2  | nsqd INFO: DISKQUEUE(t): writeOne() opened /data/t.diskqueue.000001.dat")
	r := Check(join(ls), Config{Servers: 1})
	if got := readVerdict(r, "c2-159"); got != "read" {
		t.Errorf("c2-159 %s, want read: 2 surely-later writes in its file, K 20 (%s)", got, r.Summary())
	}
}

// A life ends at its own incarnation's first kill at or after its spawn, and
// incOf checks overlap with the open span (pub.inv, pub.ok): a life ending at
// pub.inv, starting at pub.ok, or killed at its own spawn instant does not
// overlap; one with no kill runs to the trace's end and overlaps n0.2.
func TestIncOfLifeIsOneIncarnation(t *testing.T) {
	base := []string{
		"0.000000000 n0.0  spawn",
		"0.000000000 n1.0  spawn",
		"1.000000000 n0.1  spawn",
		"2.000000000 n0.1  KILL",
		"3.000000000 n0.2  spawn",
		"4.000000000 n1.0  | EV pub.inv id=c0-1",
		"4.100000000 n1.0  | EV pub.ok id=c0-1",
	}
	clean := after(base, "0.000000000 n1.0  spawn", "0.500000000 n0.0  KILL")
	for _, c := range []struct {
		name      string
		ls        []string
		wantInc   int
		wantKnown bool
	}{
		{"n0.0 never killed: overlaps n0.2", base, 0, false},
		{"n0.0 killed at 0.5: n0.2 alone", clean, 2, true},
		{"n0.3 spawned at pub.ok: does not overlap", append(append([]string(nil), clean...), "4.100000000 n0.3  spawn"), 2, true},
		{"n0.1 killed at pub.inv: does not overlap", replace(clean, "2.000000000 n0.1  KILL", "4.000000000 n0.1  KILL"), 2, true},
		{"n0.1 killed at its spawn instant: empty life", replace(clean, "2.000000000 n0.1  KILL", "1.000000000 n0.1  KILL"), 2, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			inc, known := newCaveats(join(c.ls), 1).incOf(0, "c0-1")
			if known != c.wantKnown || (c.wantKnown && inc != c.wantInc) {
				t.Errorf("c0-1's writer n0.%d known=%v, want n0.%d known=%v", inc, known, c.wantInc, c.wantKnown)
			}
		})
	}
}
