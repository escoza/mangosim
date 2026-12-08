package check

// The read-before-WAL-sync excuse (linexcuse.go), one row per condition of
// its state matrix: the excused shape (seed 173's, on k9), each hard limit
// broken in turn (a row that must stay a violation), and each leg of the
// excuse's own conditions. The mutants these rows kill are in the PR body's
// table: A1 acked puts too, A2 a kill without power loss, A3 a put whose value
// is in the dump, A4 every get of the key, A5 no re-check, O1 a put that
// predates the excusing incarnation, O4 a kept history the re-check warns on,
// and the get's window legs G1-G3 (key, return-at, invoke-at), walked by
// TestReadBeforeSyncGetWindow for a put and for a delete; D1 deletes kept
// ineligible and D2 an absent get dropped in a put's window, in
// TestReadBeforeSyncDelete and TestReadBeforeSyncDeleteControls. Review #901
// r1: TestReadBeforeSyncRevertedRead and TestReadBeforeSyncRevertedBranches
// (B1, a read that goes back before the cut), TestReadBeforeSyncTies (B2,
// both ends of the window at each use) and TestReadBeforeSyncTwoKeyDeletes
// (B3). Review #901 r2 (B1 restructured as the pre-kill re-check,
// preKillHistory): TestReadBeforeSyncPreKillProbes (the review's probes PA,
// PA2, PB and PC, and one row per branch of preKillHistory) and
// TestReadBeforeSyncPreKillProperty (random single-key histories against a
// brute-force register model).

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// lin is one variant of the read-before-sync shape on key k9: an acked put
// c8-1, a put c9-1 invoked while n0.0 is up and completed per the knobs, a get
// g9-1 that returns c9-1's value before the kill, the kill, the restart n0.1,
// then the dump. Zero values are the excused base.
type lin struct {
	kill     string // n0.0's kill line; "" = "KILL (power loss)"; "KILL" = a kill -9
	downKill bool   // a bare KILL and its exit first, then "KILL (power loss, process down)" on the dead n0.0 (seed 2478's shape)
	failEnd  bool   // c9-1 ends kv.fail (did not happen), not pending
	acked    bool   // c9-1 is acked (kv.ok): an acked write lost
	noEnd    bool   // c9-1 never completes (no line after kv.inv)
	inDump   bool   // the dump finds w/c9-1: the put survived the power loss
	dupVal   bool   // a second pending put c9-2 writes the same value c9-1
	laterPut bool   // after the restart an acked put c9-9 of k9 lands and survives; a get g9-2 then returns c8-1 (a stale read, a real anomaly)
	lostAck  bool   // the acked c8-1 is missing from the dump (an acked write lost)
	ghostOk  bool   // a stray kv.ok with no invocation (zz-ghost): the kept history re-check warns (mutant O4 ignores it)
	finalK9  string // the final read of k9 returns this; "" = the dump's newest survivor (absent if none)
	del      bool   // c9-1 is a delete of k9 (a put of the empty value) and g9-1 returns k9 absent
	extraGet string // a second get g9-3 of k9 inside the window, after g9-1, returns this; "" = no such get, "absent" = k9 absent
	staleGet bool   // an acked put c8-0 of k9 precedes c8-1 (a synced overwrite) and a get g9-3 in the window returns c8-0
}

// linTrace builds c's trace. The CLIENT DONE counters, the dump's journal
// count and the released acks always agree with the trace, so no class other
// than the one the row means can fire.
func linTrace(c lin) []byte {
	kill := cmp.Or(c.kill, "KILL (power loss)")
	tr := started(0)
	puts := 5 // the three of started, c8-1, c9-1
	gets := 5 // g9-1, the three final reads of started, and f-3 below
	if c.staleGet {
		tr.write("c8-0", "k9", false) // acked, synced, then overwritten by c8-1
		puts++
	}
	tr.write("c8-1", "k9", false) // acked, in the dump unless lostAck
	read := "c9-1"
	if c.del {
		tr.ev(cl, "kv.inv", "id", "c9-1", "op", "put", "key", "k9", "del", "1")
		read = ""
	} else {
		tr.ev(cl, "kv.inv", "id", "c9-1", "op", "put", "key", "k9", "val", "c9-1")
	}
	if c.dupVal {
		tr.ev(cl, "kv.inv", "id", "c9-2", "op", "put", "key", "k9", "val", "c9-1")
	}
	tr.get("g9-1", "k9", read) // reads the un-fsynced put or delete
	switch {
	case c.extraGet == "absent":
		tr.get("g9-3", "k9", "")
		gets++
	case c.extraGet != "":
		tr.get("g9-3", "k9", c.extraGet)
		gets++
	case c.staleGet:
		tr.get("g9-3", "k9", "c8-0")
		gets++
	}
	if c.downKill {
		tr.killed("n0.0", "KILL")
		kill = "KILL (power loss, process down)"
	}
	if kill == "KILL (power loss, process down)" {
		tr.raw("n0.0", kill) // the host writes no exit for a node already down
	} else {
		tr.killed("n0.0", kill)
	}
	if strings.HasPrefix(kill, "KILL (power loss") {
		tr.raw("n0.0", "disk crash: sectors kept 0/0, journal ops kept 0/0, files 6 profile=ordered fs=ext4")
	}
	switch {
	case c.acked:
		tr.ev(cl, "kv.ok", "id", "c9-1")
		if c.dupVal {
			tr.ev(cl, "kv.ok", "id", "c9-2")
		}
	case c.failEnd:
		tr.ev(cl, "kv.fail", "id", "c9-1")
	case !c.noEnd:
		tr.ev(cl, "kv.info", "id", "c9-1")
		if c.dupVal {
			tr.ev(cl, "kv.info", "id", "c9-2")
		}
	}
	tr.say("n0.1", "SERVER up nosync false")
	if c.ghostOk { // a completion no invocation backs: the re-check must warn on it
		tr.ev(cl, "kv.ok", "id", "zz-ghost")
	}
	if c.laterPut {
		tr.write("c9-9", "k9", false)
		tr.get("g9-2", "k9", "c8-1") // stale after an acked, surviving put
		puts++
		gets++
	}
	if c.dupVal {
		puts++
	}
	effects, acks := []string{"c0-0", "c1-0.0", "c1-0.1"}, []string{"c0-0", "c1-0.0", "c1-0.1"}
	if c.staleGet {
		effects, acks = append(effects, "c8-0"), append(acks, "c8-0")
	}
	if !c.lostAck {
		effects = append(effects, "c8-1")
	}
	acks = append(acks, "c8-1")
	if c.inDump {
		effects = append(effects, "c9-1")
	}
	if c.acked {
		acks = append(acks, "c9-1")
	}
	if c.laterPut {
		effects = append(effects, "c9-9")
		acks = append(acks, "c9-9")
	}
	acked := len(acks)
	for _, id := range effects {
		tr.ev("n0.1", "effect", "scope", "pebble", "id", id)
	}
	tr.ev("n0.1", "effect", "scope", "harness", "id", "restart-failed-eio")
	tr.ev("n0.1", "effect", "scope", "harness", "id", "restart-failed-enospc")
	tr.say(cl, fmt.Sprintf("CLIENT dump journal=%d", len(effects)))
	for _, id := range acks {
		tr.ev(cl, "ack", "scope", "pebble", "id", id)
	}
	tr.ev(cl, "effect", "scope", "harness", "id", "dump-undecided")
	final := c.finalK9
	if final == "" {
		switch { // k9's newest survivor in the dump
		case c.laterPut:
			final = "c9-9"
		case c.inDump && c.del:
			final = "" // the delete survived: k9 absent
		case c.inDump:
			final = "c9-1"
		case !c.lostAck:
			final = "c8-1"
		}
	}
	tr.get("f-0", "k0", "c0-0").get("f-1", "k1", "c1-0.0").get("f-2", "k2", "c1-0.1").get("f-3", "k9", final)
	tr.say(cl, fmt.Sprintf("CLIENT DONE puts %d acked %d gets %d flushes 0", puts, acked, gets))
	tr.raw(cl, "exit 0")
	return tr.raw("n0.1", "exit 137").bytes()
}

// wantExcused asserts the run is clean with exactly the excuse's warning.
func wantExcused(t *testing.T, what string, r *Report) {
	t.Helper()
	if !r.OK() {
		t.Fatalf("%s: want the excuse, got %s %v", what, r.Summary(), r.Violations)
	}
	if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], readBeforeSyncReason) {
		t.Fatalf("%s: want one warning naming %q, got %v", what, readBeforeSyncReason, r.Warnings)
	}
}

// wantNotExcused asserts the kv violation stands, with no excuse warning; the
// also classes must stand too.
func wantNotExcused(t *testing.T, what string, r *Report, also ...string) {
	t.Helper()
	if !hasClass(r, "kv linearizability") {
		t.Fatalf("%s: want the kv violation to stand, got %s %v", what, r.Summary(), r.Violations)
	}
	for _, w := range r.Warnings {
		if strings.Contains(w, readBeforeSyncReason) {
			t.Fatalf("%s: excused (%q), want the violation: %s", what, w, r.Summary())
		}
	}
	for _, c := range also {
		wantClass(t, what, r, c)
	}
}

func TestReadBeforeSyncExcused(t *testing.T) {
	for name, c := range map[string]lin{
		"the shape (seed 173's)":    {},
		"no completion at all":      {noEnd: true},
		"power loss of a down node": {downKill: true},
	} {
		wantExcused(t, name, check(t, linTrace(c)))
	}
}

// Each hard limit of the excuse, broken in turn: the violation stands.
func TestReadBeforeSyncNotExcused(t *testing.T) {
	for name, c := range map[string]lin{
		"an acked put lost (A1)":                      {acked: true},
		"a failed put (did not happen)":               {failEnd: true},
		"a kill without power loss (A2)":              {kill: "KILL"},
		"the put's value is in the dump (A3)":         {inDump: true, finalK9: "c8-1"}, // c9-1 survived, so the stale final read is a real anomaly
		"two puts wrote the value":                    {dupVal: true},
		"a stale read of another put (A4)":            {laterPut: true},
		"an acked write lost too (A5)":                {lostAck: true},
		"the re-check warns on the kept history (O4)": {ghostOk: true},
	} {
		wantNotExcused(t, name, check(t, linTrace(c)))
	}
	// The put predates the power loss's whole incarnation (invoked in n0.0,
	// which a kill -9 ended; the get and the power loss are in n0.1): a put
	// pending before an incarnation began was not served by it, so its power
	// loss did not lose the put (O1 drops the first-line lower bound).
	wantNotExcused(t, "the put predates the excusing incarnation (O1)", check(t, linEarlyPutTr()))
	// An acked put lost is an ack-without-effect too, whichever row shows it.
	wantNotExcused(t, "acked put lost, ack-without-effect", check(t, linTrace(lin{acked: true})), "ack-without-effect")
	wantNotExcused(t, "acked write lost, ack-without-effect", check(t, linTrace(lin{lostAck: true})), "ack-without-effect")
	// Two servers: a put's events do not say which server served it, so the
	// excuse never applies (fail closed).
	wantNotExcused(t, "two servers", Check(linTrace(lin{}), Config{Servers: 2}))
}

// The warning names what was dropped, so the surviving history is auditable:
// one put and one get in the base shape.
func TestReadBeforeSyncWarningCounts(t *testing.T) {
	r := check(t, linTrace(lin{}))
	if got := r.Warnings[0]; !strings.Contains(got, "1 pending put(s) and the 1 get(s)") {
		t.Fatalf("warning does not name what was dropped: %q", got)
	}
}

// linGetTr is the base shape (lin{}) with the reading get's invoke and return
// at anchor positions instead of one in-window get: 0 before the put's kv.inv,
// 1 after it and before the kill, 2 after the kill and disk-crash lines, 3
// after the restart. invPos <= okPos (a return cannot precede its invoke).
// key is the get's key (k9 = the put's, k0 = another key's).
func linGetTr(key string, invPos, okPos int) []byte { return linGetTrOf(false, key, invPos, okPos) }

// linGetTrOf is linGetTr, or with del the same shape for a delete: c9-1
// deletes k9 and the get returns k9 absent.
func linGetTrOf(del bool, key string, invPos, okPos int) []byte {
	tr := started(0)
	tr.write("c8-1", "k9", false)
	inv := func(pos int) {
		if invPos == pos {
			tr.ev(cl, "kv.inv", "id", "g9-1", "op", "get", "key", key)
		}
	}
	ok := func(pos int) {
		switch {
		case okPos != pos:
		case del:
			tr.ev(cl, "kv.ok", "id", "g9-1")
		default:
			tr.ev(cl, "kv.ok", "id", "g9-1", "val", "c9-1")
		}
	}
	inv(0)
	ok(0)
	if del {
		tr.ev(cl, "kv.inv", "id", "c9-1", "op", "put", "key", "k9", "del", "1")
	} else {
		tr.ev(cl, "kv.inv", "id", "c9-1", "op", "put", "key", "k9", "val", "c9-1")
	}
	inv(1)
	ok(1)
	tr.killed("n0.0", "KILL (power loss)")
	tr.raw("n0.0", "disk crash: sectors kept 0/0, journal ops kept 0/0, files 6 profile=ordered fs=ext4")
	inv(2)
	ok(2)
	tr.ev(cl, "kv.info", "id", "c9-1")
	tr.say("n0.1", "SERVER up nosync false")
	inv(3)
	ok(3)
	effects, acks := []string{"c0-0", "c1-0.0", "c1-0.1", "c8-1"}, []string{"c0-0", "c1-0.0", "c1-0.1", "c8-1"}
	for _, id := range effects {
		tr.ev("n0.1", "effect", "scope", "pebble", "id", id)
	}
	tr.ev("n0.1", "effect", "scope", "harness", "id", "restart-failed-eio")
	tr.ev("n0.1", "effect", "scope", "harness", "id", "restart-failed-enospc")
	tr.say(cl, "CLIENT dump journal=4")
	for _, id := range acks {
		tr.ev(cl, "ack", "scope", "pebble", "id", id)
	}
	tr.ev(cl, "effect", "scope", "harness", "id", "dump-undecided")
	tr.get("f-0", "k0", "c0-0").get("f-1", "k1", "c1-0.0").get("f-2", "k2", "c1-0.1").get("f-3", "k9", "c8-1")
	tr.say(cl, "CLIENT DONE puts 5 acked 4 gets 5 flushes 0")
	tr.raw(cl, "exit 0")
	return tr.raw("n0.1", "exit 137").bytes()
}

// linEarlyPutTr: the pending put was invoked in n0.0, which a kill -9 ended
// (no power loss, so the record may well survive it); the get that returns its
// value and the power loss are both in n0.1, the next incarnation. The put
// predates n0.1's first line, so n0.1's power loss cannot have lost it (O1
// drops the o.call >= k.first lower bound).
func linEarlyPutTr() []byte {
	tr := started(0)
	tr.write("c8-1", "k9", false)
	tr.ev(cl, "kv.inv", "id", "c9-1", "op", "put", "key", "k9", "val", "c9-1")
	tr.killed("n0.0", "KILL")
	tr.ev(cl, "kv.info", "id", "c9-1")
	tr.say("n0.1", "SERVER up nosync false")
	tr.get("g9-1", "k9", "c9-1")
	tr.killed("n0.1", "KILL (power loss)")
	tr.raw("n0.1", "disk crash: sectors kept 0/0, journal ops kept 0/0, files 6 profile=ordered fs=ext4")
	tr.say("n0.2", "SERVER up nosync false")
	for _, id := range []string{"c0-0", "c1-0.0", "c1-0.1", "c8-1"} {
		tr.ev("n0.2", "effect", "scope", "pebble", "id", id)
	}
	tr.ev("n0.2", "effect", "scope", "harness", "id", "restart-failed-eio")
	tr.ev("n0.2", "effect", "scope", "harness", "id", "restart-failed-enospc")
	tr.say(cl, "CLIENT dump journal=4")
	for _, id := range []string{"c0-0", "c1-0.0", "c1-0.1", "c8-1"} {
		tr.ev(cl, "ack", "scope", "pebble", "id", id)
	}
	tr.ev(cl, "effect", "scope", "harness", "id", "dump-undecided")
	tr.get("f-0", "k0", "c0-0").get("f-1", "k1", "c1-0.0").get("f-2", "k2", "c1-0.1").get("f-3", "k9", "c8-1")
	tr.say(cl, "CLIENT DONE puts 5 acked 4 gets 5 flushes 0")
	tr.raw(cl, "exit 0")
	return tr.raw("n0.2", "exit 137").bytes()
}

// The reviewer's probes (review r1 item 1): a get is dropped only inside the
// put's read-before-sync window. P0 is the positive control; P1 (a read after
// the restart: the record survived the power loss and was lost later), P2 (a
// read on another key) and P3 (a read that completed before the put was even
// invoked) are real anomalies and must keep the violation.
func TestReadBeforeSyncGetBound(t *testing.T) {
	wantExcused(t, "P0 the get inside the window", check(t, linGetTr("k9", 1, 1)))
	for name, c := range map[string]struct {
		key           string
		invPos, okPos int
	}{
		"P1 a get after the restart reads the put":   {"k9", 3, 3},
		"P2 a get on another key returns the value":  {"k0", 1, 1},
		"P3 a get completed before the put's invoke": {"k9", 0, 0},
	} {
		wantNotExcused(t, name, check(t, linGetTr(c.key, c.invPos, c.okPos)))
	}
}

// The property behind TestReadBeforeSyncGetBound: the get's invoke and return
// walk every anchor pair around the put's invoke, the kill and the restart, on
// the put's key and another's. The excuse holds exactly on the put's key, with
// the return at or after the put's invoke and the invoke at or before the kill
// line (review r1 item 1), and the return before the restart's listen line
// (anchor 3 is after it: the next incarnation may have served the get,
// inWindow's next, 2026-12-05 item 4); every other cell keeps the violation.
func TestReadBeforeSyncGetWindow(t *testing.T) {
	for _, del := range []bool{false, true} {
		for _, key := range []string{"k9", "k0"} {
			for invPos := 0; invPos <= 3; invPos++ {
				for okPos := invPos; okPos <= 3; okPos++ {
					r := check(t, linGetTrOf(del, key, invPos, okPos))
					what := fmt.Sprintf("get of %s (delete %v), invoke at anchor %d, return at anchor %d", key, del, invPos, okPos)
					if key == "k9" && okPos >= 1 && okPos <= 2 && invPos <= 1 {
						wantExcused(t, what, r)
					} else {
						wantNotExcused(t, what, r)
					}
				}
			}
		}
	}
}

// linTwoGetTr is linGetTr with a first get g9-1 pinned inside the window
// (invoked and returned at anchor 1 on k9, so the put is always dropped) and a
// second get g9-2 of the same value walked over the same anchors and keys:
// 0 before the put's kv.inv, 1 after it and before the kill, 2 after the kill
// and disk-crash lines, 3 after the restart. invPos <= okPos.
func linTwoGetTr(key string, invPos, okPos int) []byte {
	return linTwoGetTrOf(false, key, invPos, okPos)
}

// linTwoGetTrOf is linTwoGetTr, or with del the same shape for a delete: c9-1
// deletes k9 and both gets return their key absent.
func linTwoGetTrOf(del bool, key string, invPos, okPos int) []byte {
	read := "c9-1"
	if del {
		read = ""
	}
	tr := started(0)
	tr.write("c8-1", "k9", false)
	inv := func(pos int) {
		if invPos == pos {
			tr.ev(cl, "kv.inv", "id", "g9-2", "op", "get", "key", key)
		}
	}
	ok := func(pos int) {
		switch {
		case okPos != pos:
		case del:
			tr.ev(cl, "kv.ok", "id", "g9-2")
		default:
			tr.ev(cl, "kv.ok", "id", "g9-2", "val", "c9-1")
		}
	}
	inv(0)
	ok(0)
	if del {
		tr.ev(cl, "kv.inv", "id", "c9-1", "op", "put", "key", "k9", "del", "1")
	} else {
		tr.ev(cl, "kv.inv", "id", "c9-1", "op", "put", "key", "k9", "val", "c9-1")
	}
	inv(1)
	tr.get("g9-1", "k9", read) // fixed inside the window: the put or delete is always excused
	ok(1)
	tr.killed("n0.0", "KILL (power loss)")
	tr.raw("n0.0", "disk crash: sectors kept 0/0, journal ops kept 0/0, files 6 profile=ordered fs=ext4")
	inv(2)
	ok(2)
	tr.ev(cl, "kv.info", "id", "c9-1")
	tr.say("n0.1", "SERVER up nosync false")
	inv(3)
	ok(3)
	effects, acks := []string{"c0-0", "c1-0.0", "c1-0.1", "c8-1"}, []string{"c0-0", "c1-0.0", "c1-0.1", "c8-1"}
	for _, id := range effects {
		tr.ev("n0.1", "effect", "scope", "pebble", "id", id)
	}
	tr.ev("n0.1", "effect", "scope", "harness", "id", "restart-failed-eio")
	tr.ev("n0.1", "effect", "scope", "harness", "id", "restart-failed-enospc")
	tr.say(cl, "CLIENT dump journal=4")
	for _, id := range acks {
		tr.ev(cl, "ack", "scope", "pebble", "id", id)
	}
	tr.ev(cl, "effect", "scope", "harness", "id", "dump-undecided")
	tr.get("f-0", "k0", "c0-0").get("f-1", "k1", "c1-0.0").get("f-2", "k2", "c1-0.1").get("f-3", "k9", "c8-1")
	tr.say(cl, "CLIENT DONE puts 5 acked 4 gets 6 flushes 0")
	tr.raw(cl, "exit 0")
	return tr.raw("n0.1", "exit 137").bytes()
}

// The two-get property behind the get drop loop (review r2 item 1): with one
// get of the put fixed inside the window, so the put is always dropped, a
// second get of the same value walks the same anchors and keys as
// TestReadBeforeSyncGetWindow. The excuse holds exactly when both gets are in
// the window; any out-of-window second get is kept, the re-check fails closed,
// and the violation stands. Q0 is the positive control; Q1-Q4 are the
// reviewer's shapes (after the restart, another key, before the put's invoke,
// after the kill).
func TestReadBeforeSyncTwoGetWindow(t *testing.T) {
	for name, c := range map[string]struct {
		key           string
		invPos, okPos int
		excused       bool
	}{
		"Q0 both gets in the window":                     {"k9", 1, 1, true},
		"Q1 second get after the restart":                {"k9", 3, 3, false},
		"Q2 second get on another key":                   {"k0", 1, 1, false},
		"Q3 second get returned before the put's invoke": {"k9", 0, 0, false},
		"Q4 second get invoked after the kill":           {"k9", 2, 2, false},
	} {
		r := check(t, linTwoGetTr(c.key, c.invPos, c.okPos))
		what := fmt.Sprintf("%s (key %s, invoke anchor %d, return anchor %d)", name, c.key, c.invPos, c.okPos)
		if c.excused {
			wantExcused(t, what, r)
		} else {
			wantNotExcused(t, what, r)
		}
	}
	// The same walk for a delete (D3: an absent get dropped on its key alone,
	// outside the delete's window).
	for _, del := range []bool{false, true} {
		for _, key := range []string{"k9", "k0"} {
			for invPos := 0; invPos <= 3; invPos++ {
				for okPos := invPos; okPos <= 3; okPos++ {
					r := check(t, linTwoGetTrOf(del, key, invPos, okPos))
					what := fmt.Sprintf("second get of %s (delete %v), invoke at anchor %d, return at anchor %d", key, del, invPos, okPos)
					if key == "k9" && okPos >= 1 && okPos <= 2 && invPos <= 1 { // anchor 3: after the next listen (item 4)
						wantExcused(t, what, r)
					} else {
						wantNotExcused(t, what, r)
					}
				}
			}
		}
	}
}

// A pending delete read before its WAL sync and lost at the power loss: a get
// returned the key absent while the delete was pending, the power loss lost
// the delete (its journal entry is not in the dump), and a later get returned
// the acked value it had deleted. The delete is excused like a put, and every
// hard limit of the put rows holds for it too. D1 is the mutant that keeps
// deletes ineligible (the old o.val == "" guard).
func TestReadBeforeSyncDelete(t *testing.T) {
	for name, c := range map[string]lin{
		"D1 a pending delete read as absent, then lost": {del: true},
		"no completion at all":                          {del: true, noEnd: true},
		"power loss of a down node":                     {del: true, downKill: true},
	} {
		wantExcused(t, name, check(t, linTrace(c)))
	}
	for name, c := range map[string]lin{
		"an acked delete lost (A1)":                   {del: true, acked: true},
		"a failed delete (did not happen)":            {del: true, failEnd: true},
		"a kill without power loss (A2)":              {del: true, kill: "KILL"},
		"the delete is in the dump (A3)":              {del: true, inDump: true, finalK9: "c8-1"},
		"a stale read after the restart (A4)":         {del: true, laterPut: true},
		"the re-check warns on the kept history (O4)": {del: true, ghostOk: true},
	} {
		wantNotExcused(t, name, check(t, linTrace(c)))
	}
	if got := check(t, linTrace(lin{del: true})).Warnings[0]; !strings.Contains(got, "1 pending put(s) and the 1 get(s)") {
		t.Fatalf("warning does not name what was dropped: %q", got)
	}
}

// The positive controls for the widened excuse: a read the read-before-sync
// contract does not allow stays a violation inside a pending write's window.
// C1 (mutant D2: an absent get dropped in any dropped put's window, not only
// a delete's): k9 read absent while only a put is pending. C2: a value no op
// wrote. C3: a value that an acked, synced put overwrote before the window.
// C4 is the excused multi-write shape: two pending deletes and a pending put,
// all read and all lost at one power loss.
func TestReadBeforeSyncDeleteControls(t *testing.T) {
	for name, c := range map[string]lin{
		"C1 absent read, only a put pending (D2)":  {extraGet: "absent"},
		"C2 a never-written value, delete pending": {del: true, extraGet: "zz-never"},
		"C2 a never-written value, put pending":    {extraGet: "zz-never"},
		"C3 an overwritten value, delete pending":  {del: true, staleGet: true},
		"C3 an overwritten value, put pending":     {staleGet: true},
	} {
		wantNotExcused(t, name, check(t, linTrace(c)))
	}
	r := check(t, linMultiTr())
	wantExcused(t, "C4 two pending deletes and a pending put, all read and lost", r)
	if got := r.Warnings[0]; !strings.Contains(got, "3 pending put(s) and the 3 get(s)") {
		t.Fatalf("C4: warning does not name what was dropped: %q", got)
	}
}

// linMultiTr: an acked put c8-1 of k9, then three pending writes in one
// incarnation, each read before the power loss: a delete c9-1 (read absent by
// g9-1), a put c9-2 (read by g9-2) and a delete c9-3 (read absent by g9-3).
// The power loss loses all three; the final read returns c8-1.
func linMultiTr() []byte {
	tr := started(0)
	tr.write("c8-1", "k9", false)
	tr.ev(cl, "kv.inv", "id", "c9-1", "op", "put", "key", "k9", "del", "1")
	tr.get("g9-1", "k9", "")
	tr.ev(cl, "kv.inv", "id", "c9-2", "op", "put", "key", "k9", "val", "c9-2")
	tr.get("g9-2", "k9", "c9-2")
	tr.ev(cl, "kv.inv", "id", "c9-3", "op", "put", "key", "k9", "del", "1")
	tr.get("g9-3", "k9", "")
	tr.killed("n0.0", "KILL (power loss)")
	tr.raw("n0.0", "disk crash: sectors kept 0/0, journal ops kept 0/0, files 6 profile=ordered fs=ext4")
	tr.ev(cl, "kv.info", "id", "c9-1").ev(cl, "kv.info", "id", "c9-2").ev(cl, "kv.info", "id", "c9-3")
	tr.say("n0.1", "SERVER up nosync false")
	ids := []string{"c0-0", "c1-0.0", "c1-0.1", "c8-1"}
	for _, id := range ids {
		tr.ev("n0.1", "effect", "scope", "pebble", "id", id)
	}
	tr.ev("n0.1", "effect", "scope", "harness", "id", "restart-failed-eio")
	tr.ev("n0.1", "effect", "scope", "harness", "id", "restart-failed-enospc")
	tr.say(cl, "CLIENT dump journal=4")
	for _, id := range ids {
		tr.ev(cl, "ack", "scope", "pebble", "id", id)
	}
	tr.ev(cl, "effect", "scope", "harness", "id", "dump-undecided")
	tr.get("f-0", "k0", "c0-0").get("f-1", "k1", "c1-0.0").get("f-2", "k2", "c1-0.1").get("f-3", "k9", "c8-1")
	tr.say(cl, "CLIENT DONE puts 7 acked 4 gets 7 flushes 0")
	tr.raw(cl, "exit 0")
	return tr.raw("n0.1", "exit 137").bytes()
}

// The reviewer's flip-flop probes (review #901 r1 B1): once a get inside the
// window observed the pending write, a later get before the kill that returns
// the value it replaced is a non-monotonic read no crash explains, on the
// delete path and on the put path. Both rows were excused before the fix.
// A second read of the pending write's own value is no such read.
func TestReadBeforeSyncRevertedRead(t *testing.T) {
	for name, c := range map[string]lin{
		"B1 delete: k9 read absent, then c8-1 again, before the kill": {del: true, extraGet: "c8-1"},
		"B1 put: c9-1 read, then c8-1 again, before the kill":         {extraGet: "c8-1"},
	} {
		wantNotExcused(t, name, check(t, linTrace(c)))
	}
	for name, c := range map[string]lin{
		"a second read of the put's own value":    {extraGet: "c9-1"},
		"a second absent read of the delete":      {del: true, extraGet: "absent"},
		"a second absent read, no completion":     {del: true, extraGet: "absent", noEnd: true},
		"a second read of the put, no completion": {extraGet: "c9-1", noEnd: true},
	} {
		wantExcused(t, name, check(t, linTrace(c)))
	}
}

// rvB builds the reverted-read, tie and two-key rows (review #901 r1 B1-B3):
// started, the row's own lines, each power loss (of n0.<inc>: its kill line,
// exit and disk crash at one instant, as the host writes them) and restart
// (n0.<inc+1>; done restarts after the last power loss if the row did not),
// the dump of the acked writes and a final read of every key the row wrote.
// It counts puts, acks and gets, so the CLIENT DONE line and the dump agree
// with the trace and no class but the row's own can fire.
type rvB struct {
	*tb
	puts, gets int
	ackIDs     []string             // acked write ids, in order; each survives the dump
	survived   []string             // never-acked write ids whose effect the dump finds (survive): no client ack line
	last       map[string]string    // key -> its newest acked value ("" = deleted)
	keys       []string             // the keys the row wrote, in order
	w          map[string][2]string // write id -> its key and value
	inc        int                  // the server's current incarnation: n0.<inc>
	restarted  bool                 // the last power loss was followed by a restart
}

func newRV() *rvB {
	return &rvB{tb: started(0), puts: 3, ackIDs: slices.Clone(ids), last: map[string]string{}, w: map[string][2]string{}}
}

// put invokes a write (val = id, or with del a delete) and leaves it pending.
func (r *rvB) put(id, key string, del bool) *rvB {
	val := id
	if del {
		val = ""
		r.ev(cl, "kv.inv", "id", id, "op", "put", "key", key, "del", "1")
	} else {
		r.ev(cl, "kv.inv", "id", id, "op", "put", "key", key, "val", id)
	}
	if !slices.Contains(r.keys, key) {
		r.keys = append(r.keys, key)
	}
	r.w[id] = [2]string{key, val}
	r.puts++
	return r
}

// end completes write id with kind: "ok" (acked: it survives the dump),
// "info" or "fail".
func (r *rvB) end(id, kind string) *rvB {
	r.ev(cl, "kv."+kind, "id", id)
	if kind == "ok" {
		r.ackIDs = append(r.ackIDs, id)
		r.last[r.w[id][0]] = r.w[id][1]
	}
	return r
}

// survive makes the dump find never-acked write id (pending or kv.info): its
// effect line and no client ack line, and the final read sees its value.
func (r *rvB) survive(id string) *rvB {
	r.survived = append(r.survived, id)
	r.last[r.w[id][0]] = r.w[id][1]
	return r
}

// ack is an acked write.
func (r *rvB) ack(id, key string, del bool) *rvB { return r.put(id, key, del).end(id, "ok") }

func (r *rvB) inv(id, key string) *rvB {
	r.gets++
	r.ev(cl, "kv.inv", "id", id, "op", "get", "key", key)
	return r
}

// ok completes get id with val ("" = the key absent).
func (r *rvB) ok(id, val string) *rvB {
	if val == "" {
		r.ev(cl, "kv.ok", "id", id)
	} else {
		r.ev(cl, "kv.ok", "id", id, "val", val)
	}
	return r
}

func (r *rvB) read(id, key, val string) *rvB { return r.inv(id, key).ok(id, val) }

// after is tb.after for the builder's chain.
func (r *rvB) after(d time.Duration) *rvB {
	r.tb.after(d)
	return r
}

// kill is the power loss of n0.0.
func (r *rvB) kill() *rvB {
	sv := fmt.Sprintf("n0.%d", r.inc)
	r.restarted = false
	r.killed(sv, "KILL (power loss)")
	r.tb.after(0).raw(sv, "disk crash: sectors kept 0/0, journal ops kept 0/0, files 6 profile=ordered fs=ext4")
	return r
}

func (r *rvB) restart() *rvB {
	r.restarted = true
	r.inc++
	r.say(fmt.Sprintf("n0.%d", r.inc), "SERVER up nosync false")
	return r
}

func (r *rvB) done() []byte {
	if !r.restarted {
		r.restart()
	}
	sv := fmt.Sprintf("n0.%d", r.inc)
	for _, id := range append(slices.Clone(r.ackIDs), r.survived...) {
		r.ev(sv, "effect", "scope", "pebble", "id", id)
	}
	r.ev(sv, "effect", "scope", "harness", "id", "restart-failed-eio")
	r.ev(sv, "effect", "scope", "harness", "id", "restart-failed-enospc")
	r.say(cl, fmt.Sprintf("CLIENT dump journal=%d", len(r.ackIDs)+len(r.survived)))
	for _, id := range r.ackIDs {
		r.ev(cl, "ack", "scope", "pebble", "id", id)
	}
	r.ev(cl, "effect", "scope", "harness", "id", "dump-undecided")
	r.get("f-0", "k0", "c0-0").get("f-1", "k1", "c1-0.0").get("f-2", "k2", "c1-0.1")
	for i, k := range r.keys {
		r.get(fmt.Sprintf("f-%d", 3+i), k, r.last[k])
	}
	r.say(cl, fmt.Sprintf("CLIENT DONE puts %d acked %d gets %d flushes 0", r.puts, len(r.ackIDs), r.gets+3+len(r.keys)))
	r.raw(cl, "exit 0")
	return r.raw(sv, "exit 137").bytes()
}

// rvRow is one row of a builder table: the trace, whether it is excused, and
// with excused the counts the warning names ("" = not checked).
type rvRow struct {
	tr      []byte
	excused bool
	counts  string
	only    bool // not excused: the kv violation is the run's only class
}

// runRV runs each row in sorted-name order, not the map's order, so the row
// a failure names first is the same on every run (a map's iteration order
// is not).
func runRV(t *testing.T, rows map[string]rvRow) {
	t.Helper()
	names := slices.Sorted(maps.Keys(rows))
	for _, name := range names {
		c := rows[name]
		r := check(t, c.tr)
		if !c.excused {
			wantNotExcused(t, name, r)
			if c.only && !slices.Equal(r.Classes(), []string{"kv linearizability"}) {
				t.Fatalf("%s: want the kv violation alone, got classes %v: %s", name, r.Classes(), r.Summary())
			}
			continue
		}
		wantExcused(t, name, r)
		if c.counts != "" && !strings.Contains(r.Warnings[0], c.counts) {
			t.Fatalf("%s: warning does not name %q: %q", name, c.counts, r.Warnings[0])
		}
	}
}

// Reads that go back before the cut, and what may and may not explain them
// in the pre-kill re-check (W = the pending c9-1 of k9, g = a get that
// observed it, h = the later get): the reverted state on a fresh key (absent,
// never written), the writes that may follow W (pending ones) and those that
// may not (acked before W, failed, another key's), h's own conditions and
// both ends of its range (ties are ordered), and two observers where only
// one of them precedes h. Rows of round 1 (review #901 r1 B1), kept as they
// were: the round 2 restructure decides every one of them the same way.
func TestReadBeforeSyncRevertedBranches(t *testing.T) {
	ns := time.Nanosecond
	fresh := func() *rvB { return newRV().put("c9-1", "k9", false).read("g1", "k9", "c9-1") }
	base := func() *rvB { return newRV().ack("c8-1", "k9", false).put("c9-1", "k9", false) }
	runRV(t, map[string]rvRow{
		// The put path's absent sibling of B1 (the initial absent state is
		// older than W).
		"fresh key: c9-1 read, then absent, before the kill": {tr: fresh().read("h", "k9", "").kill().done()},
		// Another key's pending delete explains nothing on k9.
		"fresh key, a pending delete of another key": {tr: fresh().put("d7", "k7", true).read("h", "k9", "").kill().done()},
		// A failed write never happened.
		"fresh key, a failed delete of the key": {tr: fresh().put("d9", "k9", true).end("d9", "fail").read("h", "k9", "").kill().done()},
		// An acked write before W's invoke does not follow W, so h's absent
		// read is the state W replaced.
		"an acked delete before W does not explain the absent read": {tr: newRV().ack("c8-1", "k9", false).ack("d8", "k9", true).
			put("c9-1", "k9", false).read("g1", "k9", "c9-1").read("h", "k9", "").kill().done()},
		// A write that never completes may follow W.
		"a pending put read after W": {tr: base().read("g1", "k9", "c9-1").put("c9-2", "k9", false).read("h", "k9", "c9-2").kill().done(),
			excused: true, counts: "2 pending put(s) and the 2 get(s)"},
		// Reads of the old value before W is observed are no revert.
		"the old value read twice, then W": {tr: base().read("g0", "k9", "c8-1").read("h0", "k9", "c8-1").read("g1", "k9", "c9-1").kill().done(),
			excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		// A get that did not complete returned nothing.
		"a get after g that ends kv.info": {tr: base().read("g1", "k9", "c9-1").inv("h", "k9").end("h", "info").kill().done(), excused: true},
		// Another key's read.
		"a read of another key after g": {tr: base().read("g1", "k9", "c9-1").read("h", "k0", "c0-0").kill().done(), excused: true},
		// h invoked at g's kv.ok instant is after g (ties are ordered); 1 ns
		// before it, h is concurrent with g.
		"h invoked at g's kv.ok instant": {tr: base().inv("g1", "k9").ok("g1", "c9-1").after(0).read("h", "k9", "c8-1").kill().done()},
		"h invoked 1 ns before g's kv.ok": {tr: base().inv("g1", "k9").inv("h", "k9").after(ns).ok("g1", "c9-1").ok("h", "c8-1").kill().done(),
			excused: true},
		// Verdict change (review #1906 r1 B1): h, invoked at the kill line's
		// instant and returning after n0.1 listened, was answered by n0.1
		// (answeredBefore; MinLat, host/tcp.go:81), which lost the unsynced
		// c9-1: c8-1 is right, excused as at 1 ns past the kill line.
		"h invoked at the kill line's instant": {tr: base().read("g1", "k9", "c9-1").kill().after(0).inv("h", "k9").restart().ok("h", "c8-1").done(),
			excused: true},
		// The tie itself: answered before the restart, h invoked at the kill
		// line's instant is in the pre-kill history (a tie refuses).
		"h invoked at the kill line's instant, answered before the restart": {tr: base().read("g1", "k9", "c9-1").kill().after(0).inv("h", "k9").
			ok("h", "c8-1").restart().done()},
		"h invoked 1 ns after the kill line, answered before the restart": {tr: base().read("g1", "k9", "c9-1").kill().after(ns).inv("h", "k9").
			ok("h", "c8-1").restart().done(), excused: true},
		"h invoked 1 ns after the kill line": {tr: base().read("g1", "k9", "c9-1").kill().after(ns).inv("h", "k9").restart().ok("h", "c8-1").done(),
			excused: true},
		// Two observers: only the second returned before h (a walk over the
		// first observer alone misses it), then only the first.
		"two observers, only the second before h": {tr: base().inv("ga", "k9").read("gb", "k9", "c9-1").read("h", "k9", "c8-1").ok("ga", "c9-1").kill().done()},
		"two observers, only the first before h":  {tr: base().read("ga", "k9", "c9-1").inv("h", "k9").inv("gb", "k9").ok("h", "c8-1").ok("gb", "c9-1").kill().done()},
		// Two later gets: only the second reverts, then only the first (c9-1,
		// c8-1, c9-1 is still a read that went back).
		"a second read of W, then the old value": {tr: base().read("g1", "k9", "c9-1").read("h1", "k9", "c9-1").read("h2", "k9", "c8-1").kill().done()},
		"the old value, then W again":            {tr: base().read("g1", "k9", "c9-1").read("h1", "k9", "c8-1").read("h2", "k9", "c9-1").kill().done()},
		// The first later get reads a newer pending write (no revert, and not
		// an observer of W); the second, concurrent with it, reverts.
		"a newer write read, then a concurrent revert": {tr: base().read("g1", "k9", "c9-1").put("c9-2", "k9", false).
			inv("h1", "k9").inv("h2", "k9").ok("h1", "c9-2").ok("h2", "c8-1").kill().done()},
		// A get that never completed wrote nothing.
		"fresh key, a get that ended kv.info": {tr: fresh().inv("gx", "k9").end("gx", "info").read("h", "k9", "").kill().done()},
		// observes: only a completed get observes (mutants O1, O3). A pending
		// delete d5 whose window holds only a kv.info get, or only an acked
		// put, is not read and stays in the history, so the counts name c9-1
		// and g1 alone. g1 reads c9-1 last: a write acked after it would
		// have synced c9-1 (syncedAfterRead, 2026-12-05 item 1).
		"an info get does not observe a delete": {tr: base().ack("c5-1", "k5", false).put("d5", "k5", true).
			inv("gx", "k5").end("gx", "info").read("g1", "k9", "c9-1").kill().done(), excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		"an acked put does not observe a delete": {tr: base().ack("c5-1", "k5", false).put("d5", "k5", true).
			ack("c5-2", "k5", false).read("g1", "k9", "c9-1").kill().done(), excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		// Two writes of h's value: only the second may follow W, then only the
		// first (a pending delete, then a failed one).
		// (The acked c8-2, read by the final get, makes the kit flag the lost
		// writes, so the excuse is what decides these rows.)
		"an acked delete before W, a pending one after": {tr: newRV().ack("c8-1", "k9", false).ack("d8", "k9", true).ack("c8-2", "k9", false).
			put("c9-1", "k9", false).read("g1", "k9", "c9-1").put("d9", "k9", true).read("h", "k9", "").kill().done(),
			excused: true, counts: "2 pending put(s) and the 2 get(s)"},
		"a pending delete after W, then a failed one": {tr: base().read("g1", "k9", "c9-1").put("d9", "k9", true).put("d10", "k9", true).end("d10", "fail").
			read("h", "k9", "").kill().done(), excused: true, counts: "2 pending put(s) and the 2 get(s)"},
		// C1 before W is observed (mutant D2, an absent get dropped in a put's
		// window): k9 read absent while only a put is pending, so no revert
		// check is needed for the violation to stand.
		"C1b an absent read before the put is observed": {tr: base().read("h0", "k9", "").read("g1", "k9", "c9-1").kill().done()},
	})
}

// tieTr is the tie walk's trace (review #901 r1 B2): an acked c8-1 of k9, a
// pending write W (c9-1, or with del a delete of k9) and a get gb of W's
// value (the key absent for a delete) at one end of W's window: "open" ties
// gb's kv.ok with W's kv.inv, "open+1" puts it 1 ns after; "close" ties gb's
// kv.inv (and kv.ok) with the kill line, "close-1" puts them 1 ns before it.
// With second, a get g1 well inside the window observes W first, so W is
// always eligible and gb tests the drop sites; without it gb is W's only
// reader and tests eligibility.
func tieTr(del, second bool, end string) []byte {
	val := "c9-1"
	if del {
		val = ""
	}
	ns := time.Nanosecond
	r := newRV().ack("c8-1", "k9", false)
	if strings.HasPrefix(end, "open") {
		r.inv("gb", "k9").put("c9-1", "k9", del)
		if end == "open" {
			r.after(0)
		} else {
			r.after(ns)
		}
		r.ok("gb", val)
	} else {
		r.put("c9-1", "k9", del)
	}
	if second {
		r.read("g1", "k9", val)
	}
	switch end {
	case "close":
		r.kill().after(0).inv("gb", "k9").after(0).ok("gb", val)
	case "close-1":
		r.inv("gb", "k9").after(0).ok("gb", val).after(ns).kill()
	default:
		r.kill()
	}
	return r.done()
}

// Both ends of inWindow, at both of its uses (eligibility: gb is W's only
// reader; the drop sites: g1 makes W eligible and gb is dropped or kept), for
// a put and for a delete. Ties are out of the window at both ends, 1 ns
// inside is in: an in-window gb is excused, an out-of-window one keeps the
// violation (the read has no other explanation).
func TestReadBeforeSyncTies(t *testing.T) {
	for _, del := range []bool{false, true} {
		for _, second := range []bool{false, true} {
			for end, in := range map[string]bool{"open": false, "open+1": true, "close": false, "close-1": true} {
				what := fmt.Sprintf("delete %v, second %v, gb at the %s end", del, second, end)
				r := check(t, tieTr(del, second, end))
				if in {
					wantExcused(t, what, r)
				} else {
					wantNotExcused(t, what, r)
				}
			}
		}
	}
	// A lost write read only after the cut: c5-1 is read only at the kill
	// line's instant, so it is not excused, and the history after the cut,
	// which leaves every lost write out (review #901 r4 B3), cannot explain
	// gb's read: refused.
	r := newRV().ack("c8-1", "k9", false).put("c9-1", "k9", false).read("g1", "k9", "c9-1").put("c5-1", "k5", false).
		kill().after(0).inv("gb", "k5").after(0).ok("gb", "c5-1").restart().ack("c5-2", "k5", false)
	// The same end for a delete (review #901 r5 B5, mutant E1: the window
	// taken to end 1 ns past the kill line at the eligibility site). Any
	// delete explains an absent read, so a lost delete d2 read only by a get
	// gb invoked at the kill line's instant must not be excused: excused, d2
	// would complete at the kill line in the pre-kill check and explain gb
	// there. In the first row an acked delete a9 after the restart explains
	// gb in the history after the cut, so only the pre-kill check refuses
	// it; in the second nothing deletes k9 but d2 and the downtime d9, which
	// no incarnation served: a real anomaly.
	e1 := newRV().ack("c8-1", "k9", false).put("c9-1", "k9", false).read("g1", "k9", "c9-1").put("d2", "k9", true).
		kill().after(0).inv("gb", "k9").after(time.Millisecond).restart().read("h", "k9", "c8-1").ack("a9", "k9", true).ok("gb", "")
	anomaly := newRV().ack("c8-1", "k9", false).put("c9-1", "k9", false).read("g1", "k9", "c9-1").put("d2", "k9", true).
		kill().after(0).inv("gb", "k9").after(time.Millisecond).put("d9", "k9", true).after(time.Millisecond).restart().
		read("h", "k9", "c8-1").ok("gb", "")
	anomaly.last["k9"] = ""
	// Verdict change (review #1906 r1 B1): in e1, gb returns after n0.1
	// listened and after a9's acked delete, so n0.1 answered it
	// (answeredBefore) and absent is right there; c9-1 and d2 were lost
	// unsynced. gb is in no window, so d2 is not excused and c9-1 alone is
	// counted. e1b keeps E1's subject: gb answered before the restart is in
	// the history before the cut, where only an excused d2 could explain it.
	e1b := newRV().ack("c8-1", "k9", false).put("c9-1", "k9", false).read("g1", "k9", "c9-1").put("d2", "k9", true).
		kill().after(0).inv("gb", "k9").after(time.Millisecond).ok("gb", "").restart().read("h", "k9", "c8-1").ack("a9", "k9", true)
	runRV(t, map[string]rvRow{
		"a write read only at the kill instant is not excused": {tr: r.done(), only: true},
		"a lost delete read only at the kill instant, the read explained after it": {tr: e1.done(), excused: true,
			counts: "1 pending put(s) and the 1 get(s)"},
		"a lost delete read only at the kill instant, answered before the restart":  {tr: e1b.done(), only: true},
		"a lost delete read only at the kill instant, no served delete explains it": {tr: anomaly.done(), only: true},
	})
}

// Pending deletes on two keys (review #901 r1 B3): k7's delete first, then
// k9's, each read absent and lost at the power loss. Each absent get is
// dropped in its own key's delete window, so a walk over the first or the
// last delete alone keeps one of them and the violation stands.
func TestReadBeforeSyncTwoKeyDeletes(t *testing.T) {
	r := newRV().ack("c7-1", "k7", false).ack("c8-1", "k9", false).
		put("d7", "k7", true).read("g7", "k7", "").put("d9", "k9", true).read("g9", "k9", "").kill()
	runRV(t, map[string]rvRow{
		"two pending deletes on two keys": {tr: r.done(), excused: true, counts: "2 pending put(s) and the 2 get(s)"},
	})
}
