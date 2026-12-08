package check

// The phantom-delivery excuse: a power loss cut the topic queue's last record,
// the ext4 crash profile kept the file's size over zeros past the cut, and the
// restart (whose skip line the checker already reads for the loss chain)
// delivered the torn record. go-diskqueue has no record checksum, so this is
// the target's design (nsq's README bounds the durability promise to the OS
// and IO subsystem), not a bug. The fixture is a real sweep-row run recorded
// by TestRecordFixtures in ../main_test.go on the page-grain torn crash:
// torn-phantom (seed 10808: the body "c0" plus 3 zeros, the cut at the page
// boundary 8192 of a file whose size is 8195). Every negative edits that
// trace and keeps a phantom-delivery violation; each has a positive control
// that still excuses.

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
)

// The lines of seed 10808's torn chain, verbatim from the fixture: the power
// loss of n0.1, the restart n0.2's skip line on the topic queue, the phantom
// recv, the client's end line (one unpublished delivery) and the consume
// decision. power10808b is the run's second power loss (n0.2), whose restart
// n0.3 logged no skip line.
const (
	power10808  = "7.438734774 n0.1  KILL (power loss)"
	power10808b = "10.817762136 n0.2  KILL (power loss)"
	skip10808   = "8.228346738 n0.2  | nsqd WARNING: DISKQUEUE(t) /data/t.diskqueue.000000.dat metadata writePos 8125 < file size of 8195, skipping to new file"
	recv10808   = `12.447346112 n1.0  | EV recv nid=1714a60e09001000 id="c0\x00\x00\x00"`
	done10808   = "13.163931073 n1.0  | CLIENT DONE puts 375 acked 372 recv 373 dups 0 other 1"
	decide10808 = "13.163931073 n1.0  | CLIENT dump drained recv=373 missing=0 acked=372 restarts=0"
	// A skip line of n0.3 on the topic queue: with it the second power loss is
	// a chain of its own.
	skip10808b = "11.500000000 n0.3  | nsqd WARNING: DISKQUEUE(t) /data/t.diskqueue.000001.dat metadata writePos 10 < file size of 46, skipping to new file"
)

// recvLine is a recv event at time at with the nsqd id and body as the guest
// prints them (quoted when they hold a zero byte).
func recvLine(at, nid, body string) string {
	q := func(v string) string {
		if strings.IndexByte(v, 0) >= 0 {
			return strconv.Quote(v)
		}
		return v
	}
	return at + " n1.0  | EV recv nid=" + q(nid) + " id=" + q(body)
}

// withOther sets the client's end-line count of unpublished deliveries.
func withOther(ls []string, n int) []string {
	return replace(ls, "| CLIENT DONE ", strings.Replace(done10808, "other 1", "other "+strconv.Itoa(n), 1))
}

// phantomCount is the kept phantom-delivery violations and the excused ones.
func phantomCount(r *Report) (kept, excused int) {
	for _, v := range checker.Texts(r.Violations) {
		if strings.HasPrefix(v, "phantom-delivery") {
			kept++
		}
	}
	for _, e := range r.Excused {
		if strings.HasPrefix(e, "phantom-delivery") {
			excused++
		}
	}
	return kept, excused
}

// Seed 10808's phantom is excused with its chain, a power loss of the node's
// second incarnation (n0.1) and the skip line of its third (n0.2).
func TestTornPhantomIsExcused(t *testing.T) {
	r := Check(join(load(t, "torn-phantom")), Config{Servers: 1, Net: host.DefaultNet()})
	kept, excused := phantomCount(r)
	if !r.OK() || kept != 0 || excused != 1 || r.Stats.Phantom != 1 {
		t.Fatalf("seed 10808: want ok with the phantom excused; got %s / %v / %v", r.Summary(), r.Violations, r.Excused)
	}
	var e string
	for _, x := range r.Excused {
		if strings.HasPrefix(x, "phantom-delivery") {
			e = x
		}
	}
	if e == "" || !strings.Contains(e, "n0's power loss at 7.438734774s") ||
		!strings.Contains(e, "restart n0.2 skipped to a new file at 8.228346738s") ||
		!strings.Contains(e, "delivered at 12.447346112s, before the consume decision") {
		t.Fatalf("the excuse names the wrong chain: %s", e)
	}
}

// Checklist items 10, 16 and 17: the excuse is bound to the record's shape
// (tornRecord), the power loss (place), the restart's own skip line on the
// topic queue strictly between the loss and the recv (time and site), the
// recv before the decision, the client's count of unpublished deliveries,
// every phantom (not any one) and one phantom per power loss. Every edit
// keeps a phantom-delivery violation to keep.
func TestTornPhantomIsBound(t *testing.T) {
	ls := load(t, "torn-phantom")
	const nid = "1714a60e09001000"
	recvAs := func(nidv, body string) []string { return replace(ls, recv10808, recvLine("12.447346112", nidv, body)) }
	recvAt := func(at string) []string {
		return replace(ls, recv10808, strings.Replace(recv10808, "12.447346112", at, 1))
	}
	skipAt := func(at string) []string {
		return replace(ls, skip10808, strings.Replace(skip10808, "8.228346738", at, 1))
	}
	skipOn := func(node, queue string) []string {
		return replace(ls, skip10808, "8.228346738 "+node+"  | nsqd WARNING: DISKQUEUE("+queue+") /data/t.diskqueue.000000.dat metadata writePos 8125 < file size of 8195, skipping to new file")
	}
	// retried gives the publish id what c0-74 has on the record: a pub.ok
	// after the restart (8.4s, before T, c0-74's pub.ok at 8.492556319s) and
	// an intact delivery whose guid ms is above m, so id is a member of B and
	// oldID's (d) has nothing in flight to ask about.
	retried := func(ls []string, id string) []string {
		return after(after(ls, skip10808, "8.400000000 n1.0  | EV pub.ok id="+id),
			"EV recv nid=1714a60f10001001 id=c2-78", recvLine("12.610000000", "1714a61135401011", id))
	}
	// retriedEarly is retried as a retry acked at 8.4s really is (review
	// 1117 NB 1): its intact id's guid ms (0x5c52983b80, about 8.37s) lies
	// between n0.2's start and c0-74's, so it becomes m and pulls T back to
	// 8.4s.
	retriedEarly := func(ls []string, id string) []string {
		return after(after(ls, skip10808, "8.400000000 n1.0  | EV pub.ok id="+id),
			"EV recv nid=1714a60f10001001 id=c2-78", recvLine("12.610000000", "1714a60ee0001011", id))
	}
	// A second phantom recv, before or after the recorded one, with the
	// client's count raised to match.
	second := func(ls []string, line string, first bool) []string {
		if first {
			return withOther(replace(ls, recv10808, line, recv10808), 2)
		}
		return withOther(after(ls, recv10808, line), 2)
	}
	garbage := recvLine("12.500000000", "1714a60e09001001", "no-such-id")
	garbageFirst := recvLine("12.400000000", "1714a60e09001001", "no-such-id")
	// The time bound: a 7-byte body of zeros continues only the inserted id
	// zz-9999 (no other invoked id has 7 bytes), whose pub.inv lines are at
	// the given times.
	inv7 := func(at ...string) []string {
		var l []string
		for _, a := range at {
			l = append(l, a+" n1.0  | EV pub.inv id=zz-9999")
		}
		return replace(after(ls, power10808, l...), recv10808, recvLine("12.447346112", nid, strings.Repeat("\x00", 7)))
	}
	// The offset bound: the 35-byte record against the tail S - W of the
	// skip's file (S 8195).
	skipPos := func(w string) []string {
		return replace(ls, skip10808, strings.Replace(skip10808, "writePos 8125", "writePos "+w, 1))
	}
	invMid := replace(after(ls, power10808, "7.000000000 n0.1  | nsqd INFO: echo 7.000000000 n1.0  | EV pub.inv id=zz-9999"),
		recv10808, recvLine("12.447346112", nid, strings.Repeat("\x00", 7)))
	// A second torn record under the later loss (10.817762136s): c1-130,
	// invoked at 10.726684951s and acked only after that loss, a 36-byte
	// record in skip10808b's 36-byte tail.
	torn2 := recvLine("12.500000000", "1714a60e09001001", "c1-13\x00")
	torn2First := recvLine("12.400000000", "1714a60e09001001", "c1-13\x00")
	// twoChainsNoNew is the run before round 4's c3-0 was added: kept as the
	// control's twin. twoChains adds c3-0, invoked at 10.9s and delivered
	// under an id past the run's last (never acked, so no member of B; it is
	// invoked after T, c1-130's pub.ok at 10.818354381s).
	twoChainsNoNew := after(ls, power10808b, skip10808b)
	twoChains := after(after(ls, power10808b, "10.900000000 n1.0  | EV pub.inv id=c3-0", skip10808b),
		"EV recv nid=1714a60f10001001 id=c2-78", recvLine("12.600000000", "1714a61135401009", "c3-0"))
	// The decade: c15-19 acked before the loss, then its successor c15-20
	// invoked at the very instant of that ok, with ok20 its pub.ok line.
	// c15-1 plus a zero continues only c15-19 (36 bytes), which then has
	// c15-20's 36 bytes behind it if c15-20 was acked before the loss.
	decade := func(ok20 ...string) []string {
		l := []string{"7.430000000 n1.0  | EV pub.inv id=c15-19", "7.435000000 n1.0  | EV pub.ok id=c15-19", "7.435000000 n1.0  | EV pub.inv id=c15-20"}
		return replace(after(ls, "7.412074435 n1.0  | EV pub.inv id=c1-83", append(l, ok20...)...),
			recv10808, recvLine("12.447346112", nid, "c15-1\x00"))
	}
	// Only c1-82 continues c1-8 plus a zero in the tail: c1-83's pub.inv
	// moved after the loss, and the tail one byte shorter (69), so c1-81, with
	// c1-82 behind it (70 bytes), lies before W.
	onlyC182 := replace(replace(after(ls, power10808, "7.500000000 n1.0  | EV pub.inv id=c1-83"),
		"7.412074435 n1.0  | EV pub.inv id=c1-83"), skip10808, strings.Replace(skip10808, "writePos 8125", "writePos 8126", 1))
	onlyC182 = replace(onlyC182, recv10808, recvLine("12.447346112", nid, "c1-8\x00"))
	cases := []struct {
		name string
		ls   []string
	}{
		// The record's shape (TestTornRecordShapes has the full table).
		{"a non-zero byte after the zero fill", recvAs(nid, "c0\x00x\x00")},
		{"a non-zero head that is no id prefix", recvAs(nid, "x\x00\x00\x00\x00")},
		{"a body with no zero byte", recvAs(nid, "no-such-id")},
		{"40 zero bytes, longer than every id", recvAs(nid, strings.Repeat("\x00", 40))},
		{"an id prefix then 30 zeros", recvAs(nid, "c0-0"+strings.Repeat("\x00", 30))},
		{"a whole id plus a zero, longer than every id", recvAs(nid, "c0-100\x00")},
		{"a zero inside the id", recvAs("1714a6\x00e09001000", "\x00\x00\x00\x00\x00")},
		{"a torn id under a non-zero body", recvAs("1714a60e"+strings.Repeat("\x00", 8), "c0\x00\x00\x00")},
		// The publish the record replaced was in flight at the loss: its
		// first pub.inv is strictly before it. The first 6-byte id (c1-100)
		// is invoked at 9.625763179s, after the loss at 7.438734774s (the
		// later loss at 10.817762136s has no skip line, so no chain).
		{"a 6-byte id's prefix, every such id invoked after the loss", recvAs(nid, "c1-10\x00")},
		{"all zeros of a 6-byte id's length, every such id invoked after the loss", recvAs(nid, strings.Repeat("\x00", 6))},
		{"the only id of the body's length first invoked at the loss", inv7("7.438734774")},
		{"the only id of the body's length first invoked after the loss", inv7("8.000000000")},
		// The record lies past the skip's write position: 35 bytes in a
		// 34-byte tail did not fit.
		{"the record longer than the tail past the write position", skipPos("8161")},
		{"no tail past the write position but one byte", skipPos("8194")},
		// The record lies in the tail only if the publishes acked before the
		// loss and invoked after its own pub.ok fit behind it (inTail): every
		// 5-byte id c1-10..c1-19 or c0-10..c0-19, and every 4-byte id, got
		// its pub.ok seconds before the loss, and the acked records written
		// after it fill far more than the 70-byte tail, so it lay before W.
		{"another invoked id's prefix, zero-filled to its length, every such id acked long before the loss", recvAs(nid, "c1-1\x00")},
		{"the prefix of c0-10..c0-19, all acked long before the loss", recvAs(nid, "c0-1\x00")},
		{"all zeros of a 4-byte id's length, every such id acked long before the loss", recvAs(nid, "\x00\x00\x00\x00")},
		// pub.inv text inside another line sets no time (pubInvAtRE is
		// anchored), so zz-9999 has no first pub.inv and nothing continues.
		{"the only id of the body's length invoked only inside another line", invMid},
		// The power loss: none, plain, of another node, or of an incarnation
		// whose restart logged no skip.
		{"no power loss at all", replace(replace(ls, power10808, "7.438734774 n0.1  KILL"), power10808b, "10.817762136 n0.2  KILL")},
		{"the chain's loss a plain kill (the later loss's restart logged no skip)", replace(ls, power10808, "7.438734774 n0.1  KILL")},
		{"the power loss of the client node", replace(ls, power10808, "7.438734774 n1.0  KILL (power loss)")},
		// The skip line: none, another queue, node or incarnation, outside the
		// span between the loss and the recv, at either end of it, or timed
		// before the loss it follows (a malformed order).
		{"no skip line", dropLines(ls, "skipping to new file")},
		{"the skip line of the channel's queue", skipOn("n0.2", "t:ch")},
		{"the skip line of another node", skipOn("n1.2", "t")},
		{"the skip line of a later incarnation", skipOn("n0.3", "t")},
		{"the skip line of the lost incarnation itself", skipOn("n0.1", "t")},
		{"the skip line after the recv", skipAt("12.900000000")},
		{"the skip line at the recv's time", skipAt("12.447346112")},
		{"the skip line at the power loss's time", skipAt("7.438734774")},
		{"the skip line timed before the power loss", skipAt("7.000000000")},
		// Just inside the span the skip precedes its own spawn (8.228346738s):
		// quietWindow refuses, and TestTornByIsLossBound keeps the span edge.
		{"the skip line just after the loss, before its own spawn", skipAt("7.438734775")},
		// The window: the recv at or after the decision, or no decision.
		{"the recv at the decision", recvAt("13.163931073")},
		{"the recv after the decision", recvAt("19.900000000")},
		{"no decision line", dropLines(ls, decide10808)},
		// The count: the client counted a delivery the recv events do not show.
		{"other 2 with one phantom recv", withOther(ls, 2)},
		{"other 1 with two torn phantom recvs on two chains (malformed)", withOther(second(twoChains, torn2, false), 1)},
		// Every phantom, not any: a real phantom next to the torn one, in both
		// orders, and a second torn one with no power loss of its own.
		{"a garbage phantom after the torn one", second(ls, garbage, false)},
		{"a garbage phantom before the torn one", second(ls, garbageFirst, true)},
		{"a garbage phantom after the torn one, two chains", second(twoChains, garbage, false)},
		{"a garbage phantom before the torn one, two chains", second(twoChains, garbageFirst, true)},
		{"a second torn phantom after, one chain", second(ls, torn2, false)},
		{"a second torn phantom before, one chain", second(ls, torn2First, true)},
		// The same connection's successor counts by program order (inTail):
		// c15-20, invoked at c15-19's pub.ok and acked before the loss, lies
		// behind c15-19, and 36 + 36 bytes do not fit the 70-byte tail.
		{"the last of a decade, its successor acked before the loss", decade("7.436000000 n1.0  | EV pub.ok id=c15-20")},
		// nsqd's id was assigned by the lost incarnation (oldID): not an
		// intact delivery's id, and below the guid ms of c0-74 (1714a60efbc01000),
		// the least of every delivery acked after the loss. c0-74, c1-83 and
		// c2-77 were invoked before the loss and written by n0.2 (the review's
		// probes: their ids with the next seq, under bodies of c0 and of c1-8).
		{"the nsqd id of the intact c0-74, which the restart wrote", recvAs("1714a60efbc01000", "c0\x00\x00\x00")},
		{"c0-74's intact id in upper case", recvAs("1714A60EFBC01000", "c0\x00\x00\x00")},
		{"an id after those of c1-84 and c2-78, first invoked after the loss", recvAs("1714a60f10001002", "c0\x00\x00\x00")},
		{"that id in upper case", recvAs("1714A60F10001002", "c0\x00\x00\x00")},
		{"an id past the run's last delivered id", recvAs("1714a61135401003", "c0\x00\x00\x00")},
		{"the largest id", recvAs("ffffffffffffffff", "c0\x00\x00\x00")},
		{"an id at c0-75's guid ms", recvAs("1714a60f0cc00000", "c0\x00\x00\x00")},
		{"c0-74's guid ms, the next seq", recvAs("1714a60efbc01001", "c0\x00\x00\x00")},
		{"c0-74's guid ms, the next seq, under c1-8", recvAs("1714a60efbc01001", "c1-8\x00")},
		{"c1-83's guid ms, the next seq", recvAs("1714a60f0c001002", "c0\x00\x00\x00")},
		{"c1-83's guid ms, the next seq, under c1-8 (which n0.2 wrote)", recvAs("1714a60f0c001002", "c1-8\x00")},
		{"an id one guid ms below c0-75's, above c1-83's and c2-77's", recvAs("1714a60f0c800000", "c0\x00\x00\x00")},
		{"an id at c0-74's guid ms, seq 0", recvAs("1714a60efbc00000", "c0\x00\x00\x00")},
		// (d): c1-83 was in flight across the loss; with its intact delivery
		// gone, n0.2's write of it before T is not accounted for.
		{"c1-83's intact delivery not in the trace", dropLines(ls, "EV recv nid=1714a60f0c001000 id=c1-83")},
		// (d) asks about P too: the torn publish, never acked after the loss,
		// may have had its record written by n0.2 too (the controls' retried
		// twins pass). And about P's successor in flight across the loss.
		{"the torn publish in flight across the loss, never acked", inv7("7.438734773")},
		{"the torn publish in flight across the loss, acked after it, not delivered", after(inv7("7.438734773"), skip10808, "8.400000000 n1.0  | EV pub.ok id=zz-9999")},
		{"the last of a decade, its successor never acked", decade()},
		{"the last of a decade, its successor acked after the loss, not delivered", after(decade(), power10808, "7.500000000 n1.0  | EV pub.ok id=c15-20")},
		// The ms bound needs one clock offset from the loss on (steppedSince).
		{"n0's clock stepped after the loss", after(ls, skip10808, "8.300000000 n0.2  CLOCK STEP mono+1s real-10m0s")},
		{"n0's clock stepped at the loss", after(ls, power10808, "7.438734774 n0.1  CLOCK STEP mono+1s real+0s")},
		{"an id of 15 hex digits", recvAs("1714a60e0900100", "c0\x00\x00\x00")},
		{"an id that is not hex", recvAs("1714a60e0900100g", "c0\x00\x00\x00")},
		{"a torn id over an all-zero body (its time is not known)", recvAs("1714a60e"+strings.Repeat("\x00", 8), "\x00\x00\x00\x00\x00")},
		{"an intact delivery's id that does not parse", replace(ls, "EV recv nid=1714a60f0cc01000 id=c0-75", "12.523367169 n1.0  | EV recv nid=zz id=c0-75")},
	}
	for _, c := range cases {
		// The edit must keep the line parseable where the case means to keep
		// it: an edited line that no longer matches skipRE would pass the
		// check below vacuously (no skip to excuse with, ever).
		wantSkips := strings.Count(string(join(c.ls)), "skipping to new file")
		if got := len(skipRE.FindAllSubmatch(join(c.ls), -1)); got != wantSkips || (c.name != "no skip line" && got == 0) {
			t.Errorf("%s: %d skip lines parsed, want %d (the edit broke the line's shape)", c.name, got, wantSkips)
		}
		r := Check(join(c.ls), Config{Servers: 1, Net: host.DefaultNet()})
		if kept, excused := phantomCount(r); kept != 1 || excused != 0 {
			t.Errorf("%s: want the phantom kept; got %d kept, %d excused: %v / %v", c.name, kept, excused, r.Violations, r.Excused)
		}
	}
	controls := []struct {
		name string
		ls   []string
	}{
		{"as recorded", ls},
		// c1-82 got its pub.ok at 7.412074435s and no publish acked before
		// the loss was invoked after it; c1-83 was in flight at the loss;
		// c1-81 has c1-82 behind it and fills the tail exactly (70 bytes).
		{"the prefix of the last ids written before the loss", recvAs(nid, "c1-8\x00")},
		{"the prefix, with c1-82, the last acked record, the only match", onlyC182},
		{"the last of a decade, its successor retried and delivered", retried(decade(), "c15-20")},
		{"the last of a decade, its successor retried and delivered under an id below c0-74's", retriedEarly(decade(), "c15-20")},
		{"the only id of the body's length invoked just before the loss, retried under an id below c0-74's", retriedEarly(inv7("7.438734773"), "zz-9999")},

		{"an id one guid ms below c0-74's", recvAs("1714a60efb800000", "c0\x00\x00\x00")},
		{"n0's clock stepped just before the loss", replace(ls, power10808, "7.438734773 n0.1  CLOCK STEP mono+1s real-10m0s", power10808)},
		{"the client's clock stepped after the loss", after(ls, skip10808, "8.300000000 n1.0  CLOCK STEP mono+1s real-10m0s")},
		{"the same line as invMid at a line's start", retried(replace(after(ls, power10808, "7.000000000 n1.0  | EV pub.inv id=zz-9999"),
			recv10808, recvLine("12.447346112", nid, strings.Repeat("\x00", 7))), "zz-9999")},
		{"the only id of the body's length invoked just before the loss", retried(inv7("7.438734773"), "zz-9999")},
		{"that id invoked before the loss and again after it (the first counts)", retried(inv7("7.000000000", "9.000000000"), "zz-9999")},
		{"the record exactly as long as the tail past the write position", skipPos("8160")},
		{"a later skip of the same chain", after(ls, skip10808, "8.300000000 n0.2  | nsqd WARNING: DISKQUEUE(t) /data/t.diskqueue.000001.dat metadata writePos 1 < file size of 2, skipping to new file")},
		{"the power loss of another node too", after(ls, power10808, "7.500000000 n1.0  KILL (power loss)")},
		{"a second torn phantom after, two chains", second(twoChains, torn2, false)},
		{"a second torn phantom before, two chains", second(twoChains, torn2First, true)},
		// B for the later loss is c1-130 and c0-116, acked at 10.818354381s,
		// 0.59 ms after it (their oks left n0.2 before it); every publish
		// invoked before then and not acked before the loss is one of them.
		{"a second torn phantom after, two chains, B the lost incarnation's late oks", second(twoChainsNoNew, torn2, false)},
		{"a second torn phantom before, two chains, B the lost incarnation's late oks", second(twoChainsNoNew, torn2First, true)},
	}
	for _, c := range controls {
		r := Check(join(c.ls), Config{Servers: 1, Net: host.DefaultNet()})
		if kept, excused := phantomCount(r); kept != 0 || excused != 1 {
			t.Errorf("control %s: want the phantom excused; got %d kept, %d excused: %v / %v", c.name, kept, excused, r.Violations, r.Excused)
		}
	}
}

// anywhere is the position predicate that places every record in the tail,
// for the tests of tornRecord's shape alone.
func anywhere(string) bool { return true }

// tornRecord over record shapes, one rule per pair of rows: an accepted shape
// and its near-miss twin (checklist item 17: a property over the shapes). The
// ids are three of 4, 5 and 6 bytes invoked before the loss, and three of 5
// bytes invoked before it, at it and after it.
func TestTornRecordShapes(t *testing.T) {
	// First pub.inv times against the loss at 2: c2-66 before it, c2-77 at
	// it and c2-88 after it.
	const loss = 2
	inv := map[string]int64{"c0-0": 1, "c0-35": 1, "c1-173": 1, "c2-66": 1, "c2-77": 2, "c2-88": 3}
	const nid = "1714a60e09001000"
	tornNID := "1714a60e" + strings.Repeat("\x00", 8)
	for _, c := range []struct {
		rule, nid, body string
		want            bool
	}{
		{"zeros end the record", nid, "c0-3\x00", true},
		{"zeros end the record", nid, "c0-3\x00x", false},
		{"zeros end the record", nid, "\x00x\x00\x00\x00", false},
		{"one or more zeros", nid, "c0-3\x00", true},
		{"one or more zeros", nid, "c0-35", false},
		{"one or more zeros", nid, "c0-0", false},
		{"no zero inside the kept bytes", nid, "\x00\x00\x00\x00\x00", true},
		{"no zero inside the kept bytes", "1714\x00a60e0900100", "\x00\x00\x00\x00\x00", false},
		{"a torn id needs an all-zero body", tornNID, "\x00\x00\x00\x00\x00", true},
		{"a torn id needs an all-zero body", tornNID, "c0-3\x00", false},
		{"the body's length is an invoked id's", nid, "\x00\x00\x00\x00", true},
		{"the body's length is an invoked id's", nid, "\x00", false},
		{"the body's length is an invoked id's", nid, strings.Repeat("\x00", 7), false},
		{"the body's length is an invoked id's", nid, strings.Repeat("\x00", 40), false},
		{"the kept body continues that same id", nid, "c1-1\x00\x00", true},
		{"the kept body continues that same id", nid, "c0-3\x00\x00", false},
		{"the kept body continues that same id", nid, "c0-0\x00", false},
		{"the kept body continues that same id", nid, "c0-0" + strings.Repeat("\x00", 30), false},
		{"the kept body continues that same id", nid, "c9-9\x00", false},
		{"the kept body continues that same id", nid, "c0-3x\x00", false},
		{"a body", nid, "c\x00\x00\x00", true},
		{"a body", nid + "\x00", "", false},
		{"the id was invoked strictly before the loss", nid, "c2-6\x00", true},
		{"the id was invoked strictly before the loss", nid, "c2-7\x00", false},
		{"the id was invoked strictly before the loss", nid, "c2-8\x00", false},
	} {
		if got := tornRecord(phantom{nid: c.nid, body: c.body}, inv, loss, anywhere); got != c.want {
			t.Errorf("%s: tornRecord(%q, %q) = %v, want %v", c.rule, c.nid, c.body, got, c.want)
		}
	}
}

// The recv line does not name the delivering nsqd, so with two servers a
// phantom of one could borrow the other's loss: the excuse needs one server
// (tornExcuse), whatever the chain.
func TestTornPhantomNeedsOneServer(t *testing.T) {
	ls := load(t, "torn-phantom")
	for _, c := range []struct {
		name string
		ls   []string
	}{
		{"as recorded", ls},
		{"n1's power loss", replace(ls, power10808, "7.438734774 n1.1  KILL (power loss)")},
	} {
		r := Check(join(c.ls), Config{Servers: 2, Net: host.DefaultNet()})
		if kept, excused := phantomCount(r); kept != 1 || excused != 0 {
			t.Errorf("two servers, %s: want the phantom kept; got %d kept, %d excused, %v", c.name, kept, excused, r.Excused)
		}
	}
	r := Check(join(ls), Config{Net: host.DefaultNet()})
	if kept, excused := phantomCount(r); kept != 0 || excused != 1 {
		t.Errorf("control, Servers 0 (one server): want excused; got %d kept, %d excused", kept, excused)
	}
}

// hexID is the 16 hex digits of an nsqd guid with the given ms field and low
// bits (node<<12 | seq).
func hexID(ms, low uint64) string { return fmt.Sprintf("%016x", ms<<22|low) }

// The caveats-level tests' run: the loss is at 200. The intact delivery new1
// (4 bytes, so no phantom body of theirs continues it), invoked at 300 and
// acked at 350, and zz's retry (P, invoked at 100, acked at 360 unless a row
// moves it) have the guid ms 5; yyy's delivery (ms 6) counts only when a row
// invokes and acks it. Their phantom's id has the ms 4.
var (
	boundNID = hexID(4, 0)
	boundGot = []delivery{{nid: hexID(5, 0x1000), body: "new1"}, {nid: hexID(5, 0x1001), body: "zz"}, {nid: hexID(6, 0x1000), body: "yyy"}}
)

// boundInv is a pub.inv map with new1 at 300 and the given ids at 100.
func boundInv(ids ...string) map[string]int64 {
	inv := map[string]int64{"new1": 300}
	for _, id := range ids {
		inv[id] = 100
	}
	return inv
}

// tornBy binds the publish, the skip's node and the record's offset to the
// one loss it names. With one server Check never sees a kill and a skip of
// two nodes, so the node leg is pinned here on the caveats directly. The
// loss at 200 is node 0's, its restart's skip at 300 has W 0 and S 32, and
// the phantom's 2-byte body makes a 32-byte record.
func TestTornByIsLossBound(t *testing.T) {
	chain := func() *caveats {
		return &caveats{
			kills:     []kill{{at: 200, when: "w", node: 0, inc: 0, power: true}},
			skips:     []skip{{at: 300, when: "w", node: 0, inc: 1, queue: topicQueue, pos: 0, size: 32}},
			spawns:    []spawn{{at: 250, node: 0}},
			okAt:      map[string]int64{"new1": 350, "zz": 360},
			decide:    1000,
			hasDecide: true,
			bound:     10,
			bounded:   true,
		}
	}
	ph := phantom{at: 500, when: "w", nid: boundNID, body: "\x00\x00"}
	if i, why := chain().tornBy(ph, boundInv("zz"), boundGot, map[int]bool{}); why == "" || i != 0 {
		t.Fatalf("control: the chain should excuse; got %d %q", i, why)
	}
	// The id is bound to the same loss (oldID): an id whose ms is not below
	// new1's, and an id when no delivery was acked after the loss.
	for _, c := range []struct {
		name string
		ph   phantom
		got  []delivery
	}{
		{"the phantom's id at new1's ms", phantom{at: 500, when: "w", nid: hexID(5, 0), body: "\x00\x00"}, boundGot},
		{"no delivery acked after the loss", ph, []delivery{{nid: hexID(5, 0x1000), body: "old"}}},
		{"no delivery at all", ph, nil},
	} {
		if _, why := chain().tornBy(c.ph, boundInv("zz"), c.got, map[int]bool{}); why != "" {
			t.Errorf("%s: excused: %s", c.name, why)
		}
	}
	for _, c := range []struct {
		name string
		edit func(p *caveats, inv map[string]int64)
	}{
		{"the skip of another node", func(p *caveats, _ map[string]int64) { p.skips[0].node = 1 }},
		{"the publish invoked at the loss", func(_ *caveats, inv map[string]int64) { inv["zz"] = 200 }},
		{"the publish invoked between the loss and the skip", func(_ *caveats, inv map[string]int64) { inv["zz"] = 250 }},
		{"the record one byte longer than the tail", func(p *caveats, _ map[string]int64) { p.skips[0].size = 31 }},
		{"a write position one byte past the record's start", func(p *caveats, _ map[string]int64) { p.skips[0].pos = 1 }},
		{"a publish acked before the loss, invoked after P's pub.ok", ackedAfter(150, 160, 180)},
		{"the server's clock stepped at the loss", func(p *caveats, _ map[string]int64) { p.steps = []clockStep{{at: 200, node: 0}} }},
		{"the server's clock stepped after the recv", func(p *caveats, _ map[string]int64) { p.steps = []clockStep{{at: 600, node: 0}} }},
		{"P's retry never acked, so not in B (d)", func(p *caveats, _ map[string]int64) { delete(p.okAt, "zz") }},
		{"another publish in flight across the loss, never acked (d)", func(_ *caveats, inv map[string]int64) { inv["qqq"] = 150 }},
		// quietWindow: W = (the restart's spawn 250, T 360 + bound 10].
		{"no network bound", func(p *caveats, _ map[string]int64) { p.bounded = false }},
		{"no spawn", func(p *caveats, _ map[string]int64) { p.spawns = nil }},
		{"only another node's spawn", func(p *caveats, _ map[string]int64) { p.spawns[0].node = 1 }},
		{"only a spawn before the loss", func(p *caveats, _ map[string]int64) { p.spawns[0].at = 199 }},
		{"the spawn after the skip line", func(p *caveats, _ map[string]int64) { p.spawns[0].at = 301 }},
		{"a loud line just after the spawn", func(p *caveats, _ map[string]int64) { p.loud = []int64{251} }},
		{"a loud line at T plus the bound", func(p *caveats, _ map[string]int64) { p.loud = []int64{370} }},
		{"a loud line at T plus the bound, behind one before the loss", func(p *caveats, _ map[string]int64) { p.loud = []int64{100, 370} }},
		{"a loud line at T plus the bound, before one after the window", func(p *caveats, _ map[string]int64) { p.loud = []int64{370, 900} }},
		{"the restart's spawn, a loud line, a second spawn", func(p *caveats, _ map[string]int64) {
			p.spawns, p.loud = []spawn{{at: 250, node: 0}, {at: 280, node: 0}}, []int64{260}
		}},
		{"a spawn before the loss, then the restart's, then a loud line", func(p *caveats, _ map[string]int64) {

			p.spawns, p.loud = []spawn{{at: 100, node: 0}, {at: 250, node: 0}}, []int64{260}
		}},
		{"another publish invoked before T, acked after the loss, not delivered (d)", func(p *caveats, inv map[string]int64) { inv["qqq"], p.okAt["qqq"] = 340, 400 }},
	} {
		p, inv := chain(), boundInv("zz")
		c.edit(p, inv)
		if _, why := p.tornBy(ph, inv, boundGot, map[int]bool{}); why != "" {
			t.Errorf("%s: excused: %s", c.name, why)
		}
	}
	// inTail is asked about this loss (200), not the recv or the decision.
	for _, c := range []struct {
		name string
		edit func(p *caveats, inv map[string]int64)
	}{
		{"that publish acked after the loss, before the recv", ackedAfter(150, 160, 250)},
		{"P acked only after the loss", ackedAfter(250, 160, 180)},
		{"the server's clock stepped just before the loss", func(p *caveats, _ map[string]int64) { p.steps = []clockStep{{at: 199, node: 0}} }},
		{"another node's clock stepped after the loss", func(p *caveats, _ map[string]int64) { p.steps = []clockStep{{at: 250, node: 1}} }},
		{"another publish invoked at T (d)", func(p *caveats, inv map[string]int64) { inv["qqq"] = 360 }},
		{"a loud line at the spawn", func(p *caveats, _ map[string]int64) { p.loud = []int64{250} }},
		{"a loud line between the loss and the spawn", func(p *caveats, _ map[string]int64) { p.loud = []int64{200, 249} }},
		{"a loud line just after T plus the bound", func(p *caveats, _ map[string]int64) { p.loud = []int64{371} }},
		{"the spawn at the loss's instant", func(p *caveats, _ map[string]int64) { p.spawns[0].at = 200 }},
		{"the spawn at the skip line's instant", func(p *caveats, _ map[string]int64) { p.spawns[0].at = 300 }},
		{"the spawn and the skip line just after the loss", func(p *caveats, _ map[string]int64) { p.spawns[0].at, p.skips[0].at = 201, 201 }},
		{"another node's spawn and loud line, then the restart's spawn", func(p *caveats, _ map[string]int64) {
			p.spawns, p.loud = []spawn{{at: 220, node: 1}, {at: 250, node: 0}}, []int64{230}
		}},
		// No later incarnation ran before T plus the bound: W is empty.
		{"the restart after T plus the bound, a loud line after it", func(p *caveats, _ map[string]int64) {
			p.spawns, p.skips[0].at, p.loud = []spawn{{at: 380, node: 0}}, 390, []int64{385}
		}},
	} {
		p, inv := chain(), boundInv("zz")
		c.edit(p, inv)
		if i, why := p.tornBy(ph, inv, boundGot, map[int]bool{}); why == "" || i != 0 {
			t.Errorf("control %s: not excused", c.name)
		}
	}
}

// ackedAfter gives TestTornByIsLossBound's publish zz its pub.ok at pOK and
// adds the publish yyy, invoked at qInv and acked at qOK (3 bytes, so the
// phantom's 2-byte body cannot continue it).
func ackedAfter(pOK, qInv, qOK int64) func(p *caveats, inv map[string]int64) {
	return func(p *caveats, inv map[string]int64) {
		p.okAt["zz"], inv["yyy"], p.okAt["yyy"] = pOK, qInv, qOK
	}
}

// inTail over the publishes that follow P, one rule per row group, each at
// its boundary (checklist items 16 and 17): the loss is at 1000, P (a row's
// first publish: "pp", a 32-byte record, or "c0-5", 34 bytes) got its pub.ok
// at 100, and tail is S - W. A Q counts when it was acked strictly before the
// loss and is a later op of P's connection or was invoked at or after P's
// pub.ok, with its own record length.
func TestInTail(t *testing.T) {
	type pub struct {
		id      string
		inv, ok int64 // ok 0: no pub.ok
	}
	const loss = 1000
	P, P0 := pub{"pp", 50, 100}, pub{"c0-5", 50, 100}
	q := func(id string, inv, ok int64) pub { return pub{id, inv, ok} }
	for _, c := range []struct {
		rule string
		pubs []pub
		tail int64
		want bool
	}{
		{"P alone: its own record", []pub{P}, 32, true},
		{"P alone: its own record", []pub{P}, 31, false},
		{"P not acked: after(P) is empty", []pub{{"pp", 50, 0}, q("qa", 150, 200)}, 32, true},
		{"P acked at the loss or after it: after(P) is empty", []pub{{"pp", 50, loss}, q("qa", 150, 200)}, 32, true},
		{"P not acked: no same-connection successor is counted either", []pub{{"c0-5", 50, 0}, q("c0-6", 60, 100)}, 34, true},
		{"P acked at the loss: no same-connection successor is counted either", []pub{{"c0-5", 50, loss}, q("c0-6", 60, 100)}, 34, true},
		{"one Q", []pub{P, q("qa", 150, 200)}, 64, true},
		{"one Q", []pub{P, q("qa", 150, 200)}, 63, false},
		{"three Qs, every one counted", []pub{P, q("qa", 150, 200), q("qb", 300, 400), q("qc", 500, 900)}, 128, true},
		{"three Qs, every one counted", []pub{P, q("qa", 150, 200), q("qb", 300, 400), q("qc", 500, 900)}, 127, false},
		{"three Qs, every one counted", []pub{P, q("qa", 150, 200), q("qb", 300, 400), q("qc", 500, 900)}, 96, false},
		{"each Q at its own length", []pub{P, q("qaaa", 150, 200)}, 66, true},
		{"each Q at its own length", []pub{P, q("qaaa", 150, 200)}, 65, false},
		{"a Q acked after the loss is not counted", []pub{P, q("qa", 150, 1100)}, 32, true},
		{"a Q acked at the loss is not counted", []pub{P, q("qa", 150, loss)}, 32, true},
		{"a Q acked just before the loss is counted", []pub{P, q("qa", 150, loss-1)}, 32, false},
		{"a Q never acked is not counted", []pub{P, q("qa", 150, 0)}, 32, true},
		{"a Q invoked before P's pub.ok is not counted", []pub{P, q("qa", 99, 200)}, 32, true},
		{"a Q of no connection invoked at P's pub.ok is counted", []pub{P, q("qa", 100, 200)}, 63, false},
		{"a Q of no connection invoked at P's pub.ok is counted", []pub{P, q("qa", 100, 200)}, 64, true},
		// The same connection orders by program order (laterOnConn): P0 is
		// c0-5, a 34-byte record acked at 100.
		{"a later op of P's connection invoked at P's pub.ok is counted", []pub{P0, q("c0-6", 100, 200)}, 67, false},
		{"a later op of P's connection invoked at P's pub.ok is counted", []pub{P0, q("c0-6", 100, 200)}, 68, true},
		{"a later op of P's connection counts whatever its pub.inv time", []pub{P0, q("c0-6", 99, 200)}, 67, false},
		{"a later op of P's connection counts whatever its pub.inv time", []pub{P0, q("c0-17", 10, 200)}, 68, false},
		{"a later op of P's connection acked just before the loss is counted", []pub{P0, q("c0-6", 99, loss-1)}, 34, false},
		{"a later op of P's connection acked at the loss is not counted", []pub{P0, q("c0-6", 99, loss)}, 34, true},
		{"a later op of P's connection acked after the loss is not counted", []pub{P0, q("c0-6", 99, 1100)}, 34, true},
		{"a later op of P's connection never acked is not counted", []pub{P0, q("c0-6", 99, 0)}, 34, true},
		{"an earlier op of P's connection is not counted", []pub{P0, q("c0-4", 99, 200)}, 34, true},
		{"the same seq spelled otherwise is not a later op", []pub{P0, q("c0-05", 99, 200)}, 34, true},
		{"the seq compares as a number: c0-10 is later than c0-5", []pub{P0, q("c0-10", 99, 200)}, 34, false},
		{"another connection's op invoked at P's pub.ok is counted (MinLat)", []pub{P0, q("c1-6", 100, 200)}, 67, false},
		{"another connection's op invoked at P's pub.ok is counted (MinLat)", []pub{P0, q("c1-6", 100, 200)}, 68, true},
		{"another connection's op invoked just before P's pub.ok is not counted", []pub{P0, q("c1-6", 99, 200)}, 34, true},
		{"another connection's op invoked just after P's pub.ok is counted", []pub{P0, q("c1-6", 101, 200)}, 34, false},
		{"another connection's higher seq invoked before P's pub.ok is not counted", []pub{P0, q("c1-9", 99, 200)}, 34, true},
		{"a connection's text is matched whole", []pub{P0, q("c00-6", 99, 200)}, 34, true},
		{"a connection's text is matched whole", []pub{P0, q("c0-6x", 99, 200)}, 34, true},
		{"a connection's text is matched whole", []pub{P0, q("xc0-6", 99, 200)}, 34, true},
		{"a seq that does not parse is not a later op", []pub{P0, q("c0-99999999999999999999", 99, 200)}, 34, true},
		{"P with a seq that does not parse has no later op", []pub{{"c0-99999999999999999999", 50, 100}, q("c0-6", 99, 200)}, 53, true},
		{"a Q invoked just after P's pub.ok is counted", []pub{P, q("qa", 101, 200)}, 32, false},
		{"P is not its own Q (malformed: its pub.inv after its pub.ok)", []pub{{"pp", 150, 100}}, 32, true},
		{"only the Qs that qualify, among others", []pub{P, q("qa", 99, 200), q("qb", 150, 1100), q("qc", 300, 400), q("qd", 400, 0)}, 64, true},
		{"only the Qs that qualify, among others", []pub{P, q("qa", 99, 200), q("qb", 150, 1100), q("qc", 300, 400), q("qd", 400, 0)}, 63, false},
	} {
		p, inv := &caveats{okAt: map[string]int64{}}, map[string]int64{}
		for _, x := range c.pubs {
			inv[x.id] = x.inv
			if x.ok != 0 {
				p.okAt[x.id] = x.ok
			}
		}
		id := c.pubs[0].id
		if got := p.inTail(id, inv, loss, c.tail); got != c.want {
			t.Errorf("%s: inTail(%s, tail %d) = %v, want %v (%+v)", c.rule, id, c.tail, got, c.want, c.pubs)
		}
	}
}

// inTail on seed 10808's own publishes, the loss at 7.438734774s and the
// skip's 70-byte tail (W 8125, S 8195). c2-76 was invoked at the very instant
// of c2-75's pub.ok (6.981439425s) and acked before the loss, so it counts by
// program order: with c1-82 (invoked at 7.115293398s, after that ok) c2-75
// has 105 bytes after W's side, and lies before W. c1-81 has c1-82 behind it
// (the same tie, 7.115293398s) and fills the tail exactly. c0-72, c1-80 and
// c2-74 were acked at one instant, 6.849919392s, when c0-73, c1-81 and c2-75
// were invoked: each counts the other connections' two ops invoked at its
// pub.ok (inTail's MinLat premise), 210 bytes, where a strict compare counts
// 140.
func TestInTailOnTheRecord(t *testing.T) {
	trace := join(load(t, "torn-phantom"))
	p, inv, loss := newCaveats(trace, 1), pubInvAt(trace), secs([]byte("7.438734774"))
	for _, c := range []struct {
		id   string
		tail int64
		want bool
	}{
		{"c2-75", 70, false},
		{"c2-75", 105, true},
		{"c2-75", 104, false},
		{"c1-81", 70, true},
		{"c1-81", 69, false},
		{"c1-82", 70, true},
		{"c2-76", 70, true},
		{"c0-74", 70, true},
		{"c0-73", 70, true},
		{"c0-72", 210, true},
		{"c0-72", 209, false},
		{"c1-80", 209, false},
		{"c2-74", 209, false},
	} {
		if got := p.inTail(c.id, inv, loss, c.tail); got != c.want {
			t.Errorf("inTail(%s, tail %d) = %v, want %v", c.id, c.tail, got, c.want)
		}
	}
}

// oldID over the ids a lost incarnation can have assigned (checklist items
// 10, 16 and 17), with the loss at 200. A row lists its publishes: first
// pub.inv, pub.ok (0: none) and the nsqd id of its intact delivery ("": not
// delivered). In base, old1 was acked at 150, before the loss, and new1 and
// new2 at 300 and 400, after it, so B is new1 (ms 0xabc) and new2 (ms 0xb00),
// m is 0xabc and T is 300; old1 has the ms 0xa0a. Each rule is a row group at
// its boundary; the upper-case rows hold hex letters, so a text compare
// differs.
func TestOldID(t *testing.T) {
	const loss = 200
	type pub struct {
		body    string
		inv, ok int64
		nid     string
	}
	old1 := pub{"old1", 100, 150, hexID(0xa0a, 0xabc)}
	new1 := pub{"new1", 250, 300, hexID(0xabc, 0x1001)}
	new2 := pub{"new2", 350, 400, hexID(0xb00, 0)}
	base := []pub{old1, new1, new2}
	with := func(ps ...pub) []pub { return append(append([]pub{}, base...), ps...) }
	for _, c := range []struct {
		rule string
		nid  string
		pubs []pub
		want bool
	}{
		{"ms below m", hexID(0xabb, 0x3fffff), base, true},
		{"ms below m", hexID(0xabc, 0), base, false},
		{"ms below m", hexID(0xabd, 0), base, false},
		{"ms below m", hexID(0xb01, 0), base, false},
		{"only B bounds it, not a delivery acked before the loss", hexID(0xa80, 0), base, true},
		{"every member of B bounds it, whatever the delivery order", hexID(0xabd, 0), []pub{old1, new2, new1}, false},
		{"every member of B bounds it, whatever the delivery order", hexID(0xabb, 0), []pub{old1, new2, new1}, true},
		{"not an intact delivery's id", old1.nid, base, false},
		{"not an intact delivery's id", hexID(0xa0a, 0xabd), base, true},
		{"compared as numbers: upper-case hex is the same id", strings.ToUpper(old1.nid), base, false},
		{"compared as numbers: upper-case hex is the same ms", strings.ToUpper(hexID(0xabd, 0)), base, false},
		{"compared as numbers: upper-case hex is the same ms", strings.ToUpper(hexID(0xabb, 0)), base, true},
		{"16 hex digits", hexID(0xabb, 0)[1:], base, false},
		{"16 hex digits", hexID(0xabb, 0) + "0", base, false},
		{"16 hex digits", hexID(0xabb, 0)[:15] + "g", base, false},
		{"16 hex digits", "+" + hexID(0xabb, 0)[1:], base, false},
		{"16 hex digits", hexID(0xabb, 0)[:8] + "\x00\x00\x00\x00\x00\x00\x00\x00", base, false},
		{"B not empty", hexID(0x900, 0), []pub{old1}, false},
		{"B not empty", hexID(0x900, 0), nil, false},
		{"B not empty: a delivery never acked is no member", hexID(0x900, 0), []pub{old1, {"nak1", 250, 0, hexID(0xabc, 0)}}, false},
		// B is by pub.ok, not pub.inv: ret1, invoked before the loss and acked
		// after it (seed 10808's c0-74), bounds the id.
		{"B is the deliveries acked after the loss, whenever invoked", hexID(0xab5, 0), with(pub{"ret1", 150, 260, hexID(0xab0, 0x1000)}), false},
		{"B is the deliveries acked after the loss, whenever invoked", hexID(0xaaf, 0), with(pub{"ret1", 150, 260, hexID(0xab0, 0x1000)}), true},
		// atl1 (ms 0xac0, above m) was acked at the loss's instant: no member
		// of B, so (d) asks about it.
		{"B is acked strictly after the loss", hexID(0xabb, 0), with(pub{"atl1", 150, loss, hexID(0xac0, 0)}), false},
		{"B is acked strictly after the loss", hexID(0xabb, 0), with(pub{"atl1", 150, loss + 1, hexID(0xac0, 0)}), true},
		{"(d) skips a publish acked before the loss", hexID(0xabb, 0), with(pub{"atl1", 150, loss - 1, ""}), true},
		{"every delivery's id parses (fail closed)", hexID(0xabb, 0), []pub{old1, {"bad1", 100, 150, "zz"}, new1}, false},
		{"every delivery's id parses (fail closed)", hexID(0xabb, 0), []pub{{"bad1", 260, 300, "zz"}, new1}, false},
		// (d): every publish invoked strictly before T (300) and not acked
		// before the loss is a member of B.
		{"(d) a publish in flight before T, never acked, not delivered", hexID(0xabb, 0), with(pub{"pend", 299, 0, ""}), false},
		{"(d) a publish in flight before T, never acked, delivered", hexID(0xabb, 0), with(pub{"pend", 299, 0, hexID(0xb10, 0)}), false},
		{"(d) a publish in flight before T, acked after the loss, not delivered", hexID(0xabb, 0), with(pub{"pend", 299, 500, ""}), false},
		{"(d) a publish in flight before T, acked after the loss, delivered", hexID(0xabb, 0), with(pub{"pend", 299, 500, hexID(0xb10, 0)}), true},
		{"(d) a publish in flight since before the loss, never acked", hexID(0xabb, 0), with(pub{"pend", 100, 0, ""}), false},
		{"(d) a publish invoked at T is not asked about", hexID(0xabb, 0), with(pub{"pend", 300, 0, ""}), true},
		// T is the latest pub.ok of the members of field m: tie1 shares new1's
		// ms and was acked at 330, so pend, invoked at 320, counts.
		{"T is the latest ok at m", hexID(0xabb, 0), with(pub{"tie1", 260, 330, hexID(0xabc, 0x1002)}, pub{"pend", 320, 0, ""}), false},
		{"T is the latest ok at m", hexID(0xabb, 0), []pub{old1, {"tie1", 260, 330, hexID(0xabc, 0x1002)}, new1, new2, {"pend", 320, 0, ""}}, false},
		{"T is the latest ok at m", hexID(0xabb, 0), with(pub{"tie1", 260, 330, hexID(0xabc, 0x1002)}, pub{"pend", 330, 0, ""}), true},
		{"T is the ok of a member at m, not above it", hexID(0xabb, 0), with(pub{"pend", 320, 0, ""}), true},
	} {
		inv, okAt := map[string]int64{}, map[string]int64{}
		var got []delivery
		for _, p := range c.pubs {
			inv[p.body] = p.inv
			if p.ok != 0 {
				okAt[p.body] = p.ok
			}
			if p.nid != "" {
				got = append(got, delivery{nid: p.nid, body: p.body})
			}
		}
		if _, got := oldID(c.nid, got, inv, okAt, loss); got != c.want {
			t.Errorf("%s: oldID(%q) = %v, want %v (%+v)", c.rule, c.nid, got, c.want, c.pubs)
		}
	}
}

// oldID on seed 10808's own deliveries, the loss at 7.438734774s, as a
// property over B (every intact delivery acked after the loss; the review's
// request): for each member y, an id at ms(y) with y's low bits plus one, and
// an id at ms(y) - 1 with low bits 0, are old only when their ms is below m,
// the least ms in B (c0-74's 0x5c52983bef, which n0.2 wrote). The recorded
// phantom's id (ms 0x5c52983824) is old.
func TestOldIDOnTheRecord(t *testing.T) {
	trace := join(load(t, "torn-phantom"))
	p, inv, got, loss := newCaveats(trace, 1), pubInvAt(trace), intact(trace), secs([]byte("7.438734774"))
	m, n := ^uint64(0), 0
	for _, d := range got {
		if at, ok := p.okAt[d.body]; ok && at > loss {
			_, yms, _ := guid(d.nid)
			m, n = min(m, yms), n+1
		}
	}
	if n != 138 || m != 0x5c52983bef {
		t.Fatalf("B on the record: %d members, m %#x; want 138 and 0x5c52983bef", n, m)
	}
	if last, old := oldID("1714a60e09001000", got, inv, p.okAt, loss); !old || last != secs([]byte("8.492556319")) {
		t.Errorf("the recorded phantom's id: old %v, T %d; want old, T c0-74's pub.ok at 8.492556319s", old, last)
	}
	for _, d := range got {
		at, ok := p.okAt[d.body]
		if !ok || at <= loss {
			continue
		}
		y, yms, _ := guid(d.nid)
		for _, x := range []uint64{y + 1, (yms - 1) << 22} {
			if _, old := oldID(fmt.Sprintf("%016x", x), got, inv, p.okAt, loss); old != (x>>22 < m) {
				want := x>>22 < m
				t.Errorf("%s (%s, ms %#x): id %016x (ms %#x) old = %v, want %v", d.body, d.nid, yms, x, x>>22, old, want)
			}
		}
	}
}

// tornRecord asks the position predicate about the id it matched, and any
// one matching id that is in the tail is enough (the ids are those of
// TestTornRecordShapes, all invoked before the loss).
func TestTornRecordAsksInTailOfTheMatch(t *testing.T) {
	inv := map[string]int64{"c0-0": 1, "c0-35": 1, "c0-36": 1}
	ph := phantom{nid: "1714a60e09001000", body: "c0-3\x00"}
	for _, c := range []struct {
		name string
		in   map[string]bool
		want bool
	}{
		{"no id in the tail", map[string]bool{}, false},
		{"only an id of another shape in the tail", map[string]bool{"c0-0": true}, false},
		{"one matching id in the tail", map[string]bool{"c0-36": true}, true},
		{"the other matching id in the tail", map[string]bool{"c0-35": true}, true},
	} {
		if got := tornRecord(ph, inv, 2, func(id string) bool { return c.in[id] }); got != c.want {
			t.Errorf("%s: tornRecord = %v, want %v", c.name, got, c.want)
		}
	}
}

// pubInvAt reads a pub.inv only at a line's start: the same text inside
// another line (a log line that echoes it) sets no time, and an id's first
// time is its minimum.
func TestPubInvAtIsAnchored(t *testing.T) {
	got := pubInvAt(lines(
		"1.000000000 n0.1  | nsqd INFO: echo 1.000000000 n1.0  | EV pub.inv id=zz",
		"2.000000000 n1.0  | EV pub.inv id=c0-0",
		"3.000000000 n1.0  | EV pub.inv id=c0-0",
		"4.000000000 n0.1  | nsqd INFO: echo 0.500000000 n1.0  | EV pub.inv id=c0-0",
	))
	if len(got) != 1 || got["c0-0"] != 2e9 {
		t.Errorf("pubInvAt = %v, want only c0-0 at 2s", got)
	}
}

// excusePhantom moves the phantom-delivery violation and nothing else: an
// unrelated violation next to an excused torn phantom stays in Violations
// (seed 10808 with n0.0's kill exit edited to 3, a restart failure; and with
// the effect of c1-130, acked after the last power loss, dropped, an
// ack-without-effect that no caveat covers: c1-130's pub.ok follows the power
// loss at 10.818 s, so the edit also starts a process between the two, the
// start rule 1's in-flight form needs absent).
func TestTornExcuseMovesOnlyThePhantom(t *testing.T) {
	ls := load(t, "torn-phantom")
	for _, c := range []struct {
		name string
		ls   []string
		keep string
	}{
		{"a restart failure", replace(ls, "5.335873016 n0.0  exit 137", "5.335873016 n0.0  exit 3"), "restart failure: n0.0 exited with status 3"},
		{"an unexcused ack-without-effect", after(dropLines(ls, "EV effect scope=nsq id=c1-130"), "10.817762136 n0.2  disk crash:", "10.818000000 n0.3  spawn"), `ack-without-effect: "c1-130"`},
	} {
		r := Check(join(c.ls), Config{Servers: 1, Net: host.DefaultNet()})
		kept, excused := phantomCount(r)
		if kept != 0 || excused != 1 || len(r.Excused) != 1 {
			t.Errorf("%s: want only the phantom excused; got %d kept, %d excused: %v", c.name, kept, excused, r.Excused)
		}
		if len(r.Violations) != 1 || !strings.HasPrefix(r.Violations[0].Text(), c.keep) {
			t.Errorf("%s: want the one violation %q kept; got %v", c.name, c.keep, r.Violations)
		}
	}
}

// tornBy needs the decision flag on its own: a decision time set but no flag
// (a trace without the decision line parsed) excuses nothing (the same shape
// as TestWindowNeedsTheDecisionFlag). A loss already used covers nothing.
func TestTornByNeedsTheDecisionFlag(t *testing.T) {
	p := &caveats{
		okAt:      map[string]int64{"new1": 350, "z": 360},
		kills:     []kill{{at: 200, when: "w", node: 0, inc: 0, power: true}},
		skips:     []skip{{at: 300, when: "w", node: 0, inc: 1, queue: topicQueue, pos: 0, size: 100}},
		spawns:    []spawn{{at: 250, node: 0}},
		decide:    1000,
		hasDecide: true,
		bound:     10,
		bounded:   true,
	}

	ph := phantom{at: 500, when: "w", nid: boundNID, body: "\x00"}
	inv := boundInv("z")
	boundGot := append(slices.Clone(boundGot), delivery{nid: hexID(6, 0x1001), body: "z"})
	if i, why := p.tornBy(ph, inv, boundGot, map[int]bool{}); why == "" || i != 0 {
		t.Fatalf("control: with the flag the chain should excuse; got %d %q", i, why)
	}
	if _, why := p.tornBy(ph, inv, boundGot, map[int]bool{0: true}); why != "" {
		t.Errorf("tornBy with the loss already used: %s", why)
	}
	p.hasDecide = false
	if _, why := p.tornBy(ph, inv, boundGot, map[int]bool{}); why != "" {
		t.Errorf("tornBy without a decision flag: %s", why)
	}
}

// phantoms lists every recv whose body no publish invoked, unquotes the ones
// the trace quotes (the body and the nsqd id), and keeps a malformed quote as
// its raw text (which then matches no torn shape, so it is never excused:
// fail closed).
func TestPhantomsListsUnpublishedBodies(t *testing.T) {
	tr := lines(
		"1.000000000 n1.0  | EV pub.inv id=c0-0",
		"2.000000000 n1.0  | EV recv nid=a id=c0-0",
		"3.000000000 n1.0  | EV recv nid=b id="+strconv.Quote("c1-1\x00\x00"),
		"4.000000000 n1.0  | EV recv nid="+strconv.Quote("c\x00")+" id="+strconv.Quote("\x00\x00"),
		`5.000000000 n1.0  | EV recv nid=d id="\xZZ"`,
	)
	got := phantoms(tr)
	if len(got) != 3 {
		t.Fatalf("want 3 phantoms; got %d: %+v", len(got), got)
	}
	for i, want := range []phantom{
		{at: 3e9, when: "3.000000000", nid: "b", body: "c1-1\x00\x00"},
		{at: 4e9, when: "4.000000000", nid: "c\x00", body: "\x00\x00"},
		{at: 5e9, when: "5.000000000", nid: "d", body: "\"\\xZZ\""},
	} {
		if got[i] != want {
			t.Errorf("phantom %d = %+v, want %+v", i, got[i], want)
		}
	}
	if tornRecord(got[2], map[string]int64{"c0-0": 0, "\"\\xZZ\"": 0}, 1, anywhere) {
		t.Error("a malformed quote matched a torn shape")
	}
}

// Seed 10808's window (quietWindow): the restart n0.2 spawned at S
// 8.228346738s, T is c0-74's pub.ok at 8.492556319s, and the default
// network's bound is 290 ms (netBound: 10 + 80 + 200), so W is (S,
// 8.782556319s]. On the record W holds a dial, a SYN, an accept and one
// dropped segment (8.604590223s), and L's own teardown (conn=2's RST at
// 7.439734774s and FIN at 7.546626546s) lies before S. Each line that can
// fail a publish attempt, inserted after the skip line, refuses inside W and
// excuses outside it (review 1117's probes and their controls).
func TestTornPhantomQuietWindow(t *testing.T) {
	ls := load(t, "torn-phantom")
	in := func(lines ...string) []string { return after(ls, skip10808, lines...) }
	kill := func(at string) []string { return in(at+" n0.2  KILL", at+" n0.2  exit 137") }
	// The faithful retry the review asks for (NB 1): c9-0, invoked before
	// the loss, acked by n0.2 at 8.4s and delivered under an id whose guid
	// ms (0x5c52983b80, about 8.37s) lies between n0.2's start and c0-74's.
	// It becomes m, so T is 8.4s and W ends at 8.69s.
	early := func(ls []string) []string {
		return after(after(after(ls, power10808, "7.400000000 n1.0  | EV pub.inv id=c9-0"), skip10808, "8.400000000 n1.0  | EV pub.ok id=c9-0"),
			"EV recv nid=1714a60f10001001 id=c2-78", recvLine("12.610000000", "1714a60ee0001011", "c9-0"))
	}
	cases := []struct {
		name string
		ls   []string
	}{
		{"a plain kill of n0.2 at 8.3s", kill("8.300000000")},
		{"a plain kill of n0.2 at 8.49s", kill("8.490000000")},
		{"a plain kill of n0.2 just after S", kill("8.228346739")},
		{"a plain kill of n0.2 at T plus the bound", kill("8.782556319")},
		{"a second power loss of n0.2 at 8.3s", in("8.300000000 n0.2  KILL (power loss)", "8.300000000 n0.2  exit 137")},
		{"the client killed at 8.3s", in("8.300000000 n1.0  KILL")},
		{"an exit of n0.2 alone at 8.3s", in("8.300000000 n0.2  exit 2")},
		{"a second spawn of n0 at 8.3s", in("8.300000000 n0.3  spawn")},
		{"an RST to the client at 8.3s", in("8.300000000 net   conn=3 RST to n1.0")},
		{"an RST to the client at T plus the bound", in("8.782556319 net   conn=3 RST to n1.0")},
		{"a FIN to the server at 8.3s", in("8.300000000 net   conn=3 FIN to n0.2")},
		{"L's connection's RST moved to just after S", replace(ls, "7.439734774 net   conn=2 RST to n1.0", "8.228346739 net   conn=2 RST to n1.0")},
		{"L's connection's FIN moved to just after S", replace(ls, "7.546626546 net   conn=2 FIN to n0.1", "8.228346739 net   conn=2 FIN to n0.1")},
		{"a lost segment at 8.3s", in("8.300000000 net   conn=3 LOST 35B n0->n1 (reset after 200ms)")},
		{"a reset fault at 8.3s", in("8.300000000 net   conn=3 RESET fault")},
		{"data after close at 8.3s", in("8.300000000 net   conn=3 data after close: RST to n1.0")},
		{"a segment held by a partition at 8.3s", in("8.300000000 net   held seg n0->n1 by partition until 9s")},
		{"a diskqueue write EIO at 8.3s", in("8.300000000 n0.2  disk: EIO write ino=12 off=0 len=35 landed=0")},
		{"a diskqueue write EIO at T plus the bound", in("8.782556319 n0.2  disk: EIO write ino=12 off=0 len=35 landed=0")},
		{"an ENOSPC at 8.3s", in("8.300000000 n0.2  disk: ENOSPC write ino=12 off=0 len=35")},
		{"a lost fsync at 8.3s", in("8.300000000 n0.2  disk: fsync ino=12 LOST")},
		{"a disk crash line at 8.3s", in("8.300000000 n0.2  disk crash: sectors kept 1/2, journal ops kept 0/0, files 1 profile=ordered fs=ext4")},
		{"a sim line at 8.3s", in("8.300000000 sim   stop")},
		{"a host line of a form the quiet list does not name", in("8.300000000 n0.2  dial n0:4150 conn=9 fd=6")},
		{"a net line of a form the quiet list does not name", in("8.300000000 net   conn=3 deliver 35B xyz to n1.0")},
		{"a net line that only starts like a delivery", in("8.300000000 net   conn=3 deliver 35B 00ff to n1.0 RST")},
		{"a host line that only starts like an accept", in("8.300000000 n0.2  accept conn=4 fd=7 KILL")},

		{"no spawn of n0 after the loss", dropLines(ls, "8.228346738 n0.2  spawn")},
		{"the restart's spawn after its skip line", replace(ls, "8.228346738 n0.2  spawn", "8.228346739 n0.2  spawn")},
		{"the faithful retry, a plain kill at 8.6s", early(kill("8.600000000"))},
		{"the faithful retry, a plain kill at 8.69s", early(kill("8.690000000"))},
	}
	for _, c := range cases {
		r := Check(join(c.ls), Config{Servers: 1, Net: host.DefaultNet()})
		if kept, excused := phantomCount(r); kept != 1 || excused != 0 {
			t.Errorf("%s: want the phantom kept; got %d kept, %d excused: %v", c.name, kept, excused, r.Excused)
		}
	}
	controls := []struct {
		name string
		ls   []string
	}{
		{"as recorded", ls},
		{"a plain kill of n0.2 at S", kill("8.228346738")},
		{"a plain kill of n0.2 just after T plus the bound", kill("8.782556320")},
		{"a second power loss of n0.2 just after T plus the bound", in("8.782556320 n0.2  KILL (power loss)", "8.782556320 n0.2  exit 137")},
		// Quiet, not loud (round 1 of #580): the client's process was killed
		// at 8.1 s, before S, and the 8.3 s power loss hit the dead process
		// ("KILL (power loss, process down)", host/sim.go kill's dead path).
		// The machine fault crashes the disk but fails no publish attempt
		// (nothing runs on the node), so the phantom stays excused; the live
		// spelling of the same loss at 8.3 s refuses, above.
		{"a power loss of the dead client process at 8.3s", after(after(ls, power10808,
			"8.100000000 n1.0  KILL", "8.100000000 n1.0  exit 137"),
			skip10808, "8.300000000 n1.0  KILL (power loss, process down)")},
		{"an RST to the client at S", in("8.228346738 net   conn=3 RST to n1.0")},
		{"an RST to the client just after T plus the bound", in("8.782556320 net   conn=3 RST to n1.0")},
		{"a diskqueue write EIO just after T plus the bound", in("8.782556320 n0.2  disk: EIO write ino=12 off=0 len=35 landed=0")},
		{"an EIO between the loss and S", in("8.000000000 n0.2  disk: EIO write ino=12 off=0 len=35 landed=0")},
		{"the quiet forms in W", in("8.300000000 net   drop SYN n1->n0 (retransmit after 200ms)", "8.300000000 n1.0  dial n0:4150 refused",
			"8.300000000 n0.2  listen n0:4151 fd=6", "8.300000000 n0.2  SLOW DISK x44 until 9.0s", "8.300000000 n1.0  CLOCK STEP mono+1s real+0s")},
		{"the faithful retry", early(ls)},
		{"the faithful retry, a plain kill just after 8.69s", early(kill("8.690000001"))},
		{"the faithful retry, a plain kill at 8.75s", early(kill("8.750000000"))},
	}
	for _, c := range controls {
		r := Check(join(c.ls), Config{Servers: 1, Net: host.DefaultNet()})
		if kept, excused := phantomCount(r); kept != 0 || excused != 1 {
			t.Errorf("control %s: want the phantom excused; got %d kept, %d excused: %v", c.name, kept, excused, r.Violations)
		}
	}
	// The kill at 8.75s refuses on the record (T 8.492556319s): the faithful
	// retry's control above passes only because it moved T.
	if kept, _ := phantomCount(Check(join(kill("8.750000000")), Config{Servers: 1, Net: host.DefaultNet()})); kept != 1 {
		t.Errorf("a plain kill at 8.75s on the record: want the phantom kept")
	}
}

// netBound reads every latency term of the run's network config, and the
// excuse refuses a network with no floor or no finite bound.
func TestNetBound(t *testing.T) {
	ms := func(n int64) int64 { return n * 1e6 }
	def := host.DefaultNet()
	with := func(f func(c *host.NetConfig)) host.NetConfig { c := def; f(&c); return c }
	for _, c := range []struct {
		name string
		net  host.NetConfig
		want int64
		ok   bool
	}{
		{"the default network", def, ms(290), true},
		{"no slow segments", with(func(c *host.NetConfig) { c.SlowProb = 0 }), ms(210), true},
		{"no drops", with(func(c *host.NetConfig) { c.DropProb = 0 }), ms(90), true},
		{"neither", with(func(c *host.NetConfig) { c.SlowProb, c.DropProb = 0, 0 }), ms(10), true},
		{"MaxLat below MinLat", with(func(c *host.NetConfig) { c.MaxLat = 0 }), ms(281), true},
		{"a longer MaxLat", with(func(c *host.NetConfig) { c.MaxLat = 50 * 1e6 }), ms(330), true},
		{"the zero config", host.NetConfig{}, 0, false},
		{"no latency floor", with(func(c *host.NetConfig) { c.MinLat = 0 }), 0, false},
		{"a negative RTO", with(func(c *host.NetConfig) { c.RTO = -1 }), 0, false},
		{"a negative SlowLat", with(func(c *host.NetConfig) { c.SlowLat = -1 }), 0, false},
		{"a negative MaxLat", with(func(c *host.NetConfig) { c.MaxLat = -1 }), 0, false},
		{"an explicit partition", with(func(c *host.NetConfig) { c.Partitions = []host.Partition{{}} }), 0, false},
		{"random partitions", with(func(c *host.NetConfig) { c.RandPartitions = 1 }), 0, false},
		{"partitions that drop", with(func(c *host.NetConfig) { c.PartitionDrops = true }), 0, false},
	} {
		if got, ok := netBound(c.net); got != c.want || ok != c.ok {
			t.Errorf("%s: netBound = %d, %v; want %d, %v", c.name, got, ok, c.want, c.ok)
		}
	}
	ls := load(t, "torn-phantom")
	for _, c := range []struct {
		name string
		net  host.NetConfig
	}{
		{"the zero config", host.NetConfig{}},
		{"random partitions", with(func(c *host.NetConfig) { c.RandPartitions = 1 })},
	} {
		if kept, _ := phantomCount(Check(join(ls), Config{Servers: 1, Net: c.net})); kept != 1 {
			t.Errorf("seed 10808 under %s: want the phantom kept", c.name)
		}
	}
	// Without the resend term W ends at 8.582556319s, so a kill at 8.6s
	// passes: the bound is read from the config, term by term.
	kill := after(ls, skip10808, "8.600000000 n0.2  KILL")
	for _, c := range []struct {
		name string
		net  host.NetConfig
		kept int
	}{
		{"the default network", def, 1},
		{"no drops (bound 90 ms)", with(func(c *host.NetConfig) { c.DropProb = 0 }), 0},
	} {
		if kept, _ := phantomCount(Check(join(kill), Config{Servers: 1, Net: c.net})); kept != c.kept {
			t.Errorf("a kill at 8.6s under %s: kept %d, want %d", c.name, kept, c.kept)
		}
	}
}
