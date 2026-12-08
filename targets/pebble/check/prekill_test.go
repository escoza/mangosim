package check

// The pre-kill re-check of the read-before-sync excuse (linexcuse.go,
// preKillHistory; review #901 r2 B1, r3 B1'): before the cut every lost write took
// effect exactly once, and a write that straddles the cut is applied once in
// the whole history, so every excused history must fit one register over it
// that applies each write at most once (registerOK).

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
)

// The review's probes (PA, PA2, PB, PC: non-monotonic reads before the kill,
// each excused by the round 1 rule) must stand, each next to a control that
// differs only in what makes it legal; then one row per branch of
// preKillHistory: the lost writes of an earlier power loss and the gets that
// read them, a get that straddles the kill line or is invoked at its
// instant, another key's straddle, and a write that failed after the kill.
func TestReadBeforeSyncPreKillProbes(t *testing.T) {
	ns := time.Nanosecond
	fresh := func() *rvB { return newRV().put("c9-1", "k9", false).read("g1", "k9", "c9-1") }
	base := func() *rvB { return newRV().ack("c8-1", "k9", false).put("c9-1", "k9", false) }
	runRV(t, map[string]rvRow{
		// PA: c9-1 read, then absent; the only delete is invoked after the cut.
		"PA fresh key: c9-1, then absent, a delete only after the restart": {tr: fresh().read("h", "k9", "").kill().restart().
			put("d9", "k9", true).end("d9", "info").done()},
		// PA2: the delete is invoked after h returned, before the kill.
		"PA2 fresh key: c9-1, then absent, a pending delete after h": {tr: fresh().read("h", "k9", "").put("d9", "k9", true).kill().done()},
		"PA2 control: the pending delete invoked before h": {tr: base().read("g1", "k9", "c9-1").put("d9", "k9", true).read("h", "k9", "").kill().done(),
			excused: true, counts: "2 pending put(s) and the 2 get(s)"},
		// PB: absent, c9-1, absent with one pending delete: it would apply twice.
		"PB absent, c9-1, absent with one pending delete": {tr: newRV().ack("c8-1", "k9", false).put("d9", "k9", true).read("g", "k9", "").
			put("c9-1", "k9", false).read("h1", "k9", "c9-1").read("h2", "k9", "").kill().done()},
		"PB control: a second pending delete after h1": {tr: newRV().ack("c8-1", "k9", false).put("d9", "k9", true).read("g", "k9", "").
			put("c9-1", "k9", false).read("h1", "k9", "c9-1").put("d10", "k9", true).read("h2", "k9", "").kill().done(),
			excused: true, counts: "3 pending put(s) and the 3 get(s)"},
		// PC: c9-1, c9-2, c9-1 with two pending puts: c9-1 would apply twice.
		"PC c9-1, c9-2, then c9-1 again": {tr: base().read("g1", "k9", "c9-1").put("c9-2", "k9", false).read("g2", "k9", "c9-2").
			read("g3", "k9", "c9-1").kill().done()},
		"PC control: c9-1 read twice, then c9-2": {tr: base().read("g1", "k9", "c9-1").put("c9-2", "k9", false).read("g3", "k9", "c9-1").
			read("g2", "k9", "c9-2").kill().done(), excused: true, counts: "2 pending put(s) and the 3 get(s)"},
		// Two power losses, each losing a write read in its own incarnation:
		// excused (a get of the first loss's write kept in the second's
		// history would read a value nothing wrote there).
		"two power losses, one lost write read in each": {tr: newRV().put("c9-1", "k9", false).read("g1", "k9", "c9-1").kill().restart().
			put("c9-2", "k9", false).read("g2", "k9", "c9-2").kill().done(), excused: true, counts: "2 pending put(s) and the 2 get(s)"},
		// A delete lost at the first power loss cannot explain an absent read
		// after the second incarnation read c9-2: k9 went back before the cut.
		// (The history after the cut is linearizable: k9 was never acked.)
		"a delete lost at the first power loss explains no revert at the second": {tr: fresh().put("d9", "k9", true).read("g0", "k9", "").
			kill().restart().put("c9-2", "k9", false).read("g2", "k9", "c9-2").read("h", "k9", "").kill().done()},
		// A get invoked before the kill line that returns before n0.1's
		// listen must fit the state before the cut (a straddle refuses).
		// One that returns from that listen on was answered by n0.1
		// (answeredBefore: net/http replays a GET on a fresh connection,
		// and n0.0's responses arrive within 90 ms of its end, the restart
		// at least 100 ms after it), so the history after the cut alone
		// judges it: there c9-1 is lost and c8-1 is the right answer. Until
		// review #1906 r1 B1 the after-listen row was pinned as refused;
		// it is the same legal shape as TestReadBeforeSyncNextListenElig's
		// first row. Its tie (h at the listen's instant) is n0.1's too.
		"a straddling get reads the old value before n0.1's listen": {tr: base().read("g1", "k9", "c9-1").inv("h", "k9").kill().
			after(500*time.Millisecond).ok("h", "c8-1").after(ns).restart().done(), only: true},
		"a straddling get reads the old value at n0.1's listen instant: excused": {tr: base().read("g1", "k9", "c9-1").inv("h", "k9").kill().
			after(500*time.Millisecond).restart().after(0).ok("h", "c8-1").done(), excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		"a straddling get reads the old value after n0.1's listen: excused": {tr: base().read("g1", "k9", "c9-1").inv("h", "k9").kill().
			restart().ok("h", "c8-1").done(), excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		// The lost write completes at the kill line: a get invoked at that
		// instant follows it, even when the only observer returns later. The
		// observer g returns before the restart: one returning after the next
		// incarnation's listen is no read before the cut (inWindow's next,
		// 2026-12-05 item 4), and these rows pin h's tie, not g's return.
		// Verdict change (review #1906 r1 B1): h, invoked at the kill line's
		// instant, reached no server before n0.0's end (MinLat, host/tcp.go:81)
		// and returned after n0.1 listened, so n0.1 answered it
		// (answeredBefore). n0.1 lost the unsynced c9-1, so c8-1 is the
		// right answer: excused, as at 1 ns after the kill line.
		"a get at the kill line's instant, the observer still open": {tr: base().inv("g", "k9").kill().after(0).inv("h", "k9").
			ok("g", "c9-1").restart().ok("h", "c8-1").done(), excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		"a get 1 ns after the kill line, the observer still open": {tr: base().inv("g", "k9").kill().after(ns).inv("h", "k9").
			ok("g", "c9-1").restart().ok("h", "c8-1").done(), excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		// The call tie itself (preKillHistory keeps a get invoked at or
		// before the kill line): h answered before n0.1's listen stays in
		// the history before the cut at the instant, and not 1 ns after.
		"a get at the kill line's instant answered before the restart": {tr: base().inv("g", "k9").kill().after(0).inv("h", "k9").
			ok("g", "c9-1").ok("h", "c8-1").restart().done()},
		"a get 1 ns after the kill line answered before the restart": {tr: base().inv("g", "k9").kill().after(ns).inv("h", "k9").
			ok("g", "c9-1").ok("h", "c8-1").restart().done(), excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		// Only the lost writes' keys are re-checked: another key's get that
		// straddles the kill and reads a write acked after the restart is
		// judged by the history after the cut alone. c5-1 is acked before g1
		// reads c9-1: acked after it, it would have synced c9-1
		// (syncedAfterRead, 2026-12-05 item 1).
		"another key's straddling get": {tr: base().ack("c5-1", "k5", false).read("g1", "k9", "c9-1").inv("h5", "k5").kill().restart().
			ack("c5-2", "k5", false).ok("h5", "c5-2").done(), excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		// A write that failed after the kill line did not happen, so it
		// explains no read before the cut (PA2 control is the same shape with
		// the delete pending, on an acked c8-1).
		"a delete that failed after the kill": {tr: fresh().put("d9", "k9", true).read("h", "k9", "").kill().end("d9", "fail").done()},
		// Every power loss is re-checked, the last one too and the first one
		// too ("a delete lost at the first power loss" fails at the second).
		"PA at the first power loss, a lost write read cleanly at the second": {tr: fresh().read("h", "k9", "").kill().restart().
			put("c9-2", "k9", false).read("g2", "k9", "c9-2").kill().done()},
		// A write invoked at the kill line's instant is not n0.0's: it
		// reached the server only after n0.0's end (every segment takes at
		// least MinLat, host/tcp.go:81; a write is one POST, never replayed,
		// adapters/pebble/guest main.go callWithin), and g returned after n0.1
		// listened. If any incarnation served c9-1 and g, it was n0.1, which
		// lost no power before the dump, so losing c9-1 after g read it is a
		// real anomaly (2026-12-05 items 4 and 7: lostWrites' end and
		// inWindow's next are open; until then this row was excused).
		"a write invoked at the kill line's instant, read by a straddling get": {tr: newRV().ack("c8-1", "k9", false).inv("g", "k9").
			kill().after(0).put("c9-1", "k9", false).restart().ok("g", "c9-1").done(), only: true},
		// The ops an earlier power loss excused are left out of a later one's
		// history: kept, c9-1 and g1 would come before h0's read of the
		// reverted c8-1.
		"a read of the reverted state between two power losses": {tr: newRV().ack("c8-1", "k9", false).put("c9-1", "k9", false).
			read("g1", "k9", "c9-1").kill().restart().read("h0", "k9", "c8-1").put("c9-2", "k9", false).read("g2", "k9", "c9-2").kill().done(),
			excused: true, counts: "2 pending put(s) and the 2 get(s)"},
		// A malformed history before the cut (g1 completed twice: the kit
		// warns) refuses the excuse, as a violation does.
		"an observer completed twice": {tr: base().read("g1", "k9", "c9-1").ok("g1", "c9-1").kill().done()},
		// Review #901 r3 B2: PC with the last c9-1 read invoked before the
		// kill line and returning after it. The observer is kept in the
		// history before the cut whatever its return time. It returns before
		// the restart: one returning after the next incarnation's listen is
		// no read before the cut (inWindow's next, 2026-12-05 item 4).
		"PC, the last c9-1 read straddles the kill": {tr: base().read("g1", "k9", "c9-1").put("c9-2", "k9", false).read("g2", "k9", "c9-2").
			inv("g3", "k9").kill().ok("g3", "c9-1").restart().done(), only: true},
		"PC straddle control: the straddling read returns c9-2": {tr: base().read("g1", "k9", "c9-1").put("c9-2", "k9", false).read("g2", "k9", "c9-2").
			inv("g3", "k9").kill().ok("g3", "c9-2").restart().done(), excused: true, counts: "2 pending put(s) and the 3 get(s)"},
		// A write acked at the kill line's instant took effect before the
		// cut: it is kept and explains g2's read before c9-1 (the kit flags
		// the final read of a9 after g1 read c9-1).
		"a write acked at the kill line's instant, read before it": {tr: newRV().put("a9", "k9", false).read("g2", "k9", "a9").
			put("c9-1", "k9", false).read("g1", "k9", "c9-1").end("a9", "ok").after(0).kill().done(),
			excused: true, counts: "1 pending put(s) and the 1 get(s)"},
	})
}

// Review #901 r3 B1': a write that is not lost and straddles the cut (d2:
// pending or kv.info with its effect in the dump, or acked after the
// restart) is left out of the history before the cut, so it cannot explain
// a read there while the history after the cut applies it after the
// restart. PD: c8-1 acked; d1 pending and lost, read absent by g1; c9-1
// pending and lost, read by h; d2 invoked, g2 reads k9 absent after h
// returned (d1 cannot explain it: g1's absent read put d1 before c9-1's
// invoke); the power loss; g3 reads c8-1 after the restart. g2 needs d2
// before the cut and g3 needs d2 not applied there, so no history applying
// d2 once gives both. Each control loses d2 too (no effect): every write
// after c8-1 is lost and g3's c8-1 is legal.
func TestReadBeforeSyncStraddlingWrite(t *testing.T) {
	pd := func(info bool) *rvB {
		r := newRV().ack("c8-1", "k9", false).put("d1", "k9", true).read("g1", "k9", "").
			put("c9-1", "k9", false).read("h", "k9", "c9-1").put("d2", "k9", true).read("g2", "k9", "")
		if info {
			r.end("d2", "info")
		}
		return r.kill().restart().read("g3", "k9", "c8-1")
	}
	runRV(t, map[string]rvRow{
		"PD d2 pending, its effect in the dump": {tr: pd(false).survive("d2").done(), only: true},
		"PD d2 kv.info, its effect in the dump": {tr: pd(true).survive("d2").done(), only: true},
		"PD d2 acked after the restart":         {tr: pd(false).end("d2", "ok").done(), only: true},
		"PD control: d2 pending and lost":       {tr: pd(false).done(), excused: true, counts: "3 pending put(s) and the 3 get(s)"},
		"PD control: d2 kv.info and lost":       {tr: pd(true).done(), excused: true, counts: "3 pending put(s) and the 3 get(s)"},
		"PD control: d2 kv.info after the restart, lost": {tr: pd(false).end("d2", "info").done(), excused: true,
			counts: "3 pending put(s) and the 3 get(s)"},
	})
}

// Review #901 r4 B3: a lost write the excuse did not excuse (never acked, no
// effect in the dump, invoked before the power loss) is left out of the
// history after the cut, so it cannot apply after the restart there (property
// seed 3661: the lost delete d9 explained the final read of k9 absent, which
// the dump of a9 contradicts); d9 in the dump may apply then. And the
// boundaries of the pre-kill check's write filter (review r4 X1, X4): a
// write acked 1 ns after the kill line, and a put whose effect is in the
// dump, explain no read before the cut. Both are fail closed: the register
// oracle has a placement for each (d2 durable before the cut; c9-2 applied
// after the restart, the straddling g served then), but the pre-kill check
// places only the writes acked by the kill line there.
func TestReadBeforeSyncLostAfterCut(t *testing.T) {
	ns := time.Nanosecond
	b3 := func() *rvB {
		return newRV().ack("c8-1", "k9", false).ack("a9", "k9", false).put("c9-3", "k9", false).read("g", "k9", "c9-3").
			put("d9", "k9", true).kill().restart().read("h", "k9", "a9")
	}
	lostD9 := b3()
	lostD9.last["k9"] = "" // the final read returns k9 absent: only the lost d9 explains it
	x1 := func(late time.Duration) *rvB {
		// h returns after d2's invoke: d2 acked by n0.0 and invoked after a
		// read of c9-1 returned would have synced c9-1 (syncedAfterRead,
		// 2026-12-05 item 1), which no longer leaves X1's control excused.
		r := newRV().ack("c8-1", "k9", false).put("c9-1", "k9", false).inv("h", "k9").put("d2", "k9", true).ok("h", "c9-1").
			read("g2", "k9", "").put("c9-2", "k9", false).read("g4", "k9", "c9-2")
		if late == 0 {
			r.end("d2", "ok").after(0).kill()
		} else {
			r.kill().after(late).end("d2", "ok")
		}
		return r.restart().read("g3", "k9", "")
	}
	// g straddles the kill line and returns before the restart: one
	// returning after the next incarnation's listen is no read before the
	// cut (inWindow's next, 2026-12-05 item 4), which X4 is not about.
	x4 := func() *rvB {
		return newRV().ack("c8-1", "k9", false).put("c9-1", "k9", false).read("h", "k9", "c9-1").put("c9-2", "k9", false).
			inv("g", "k9").kill().ok("g", "c9-2").restart().read("g3", "k9", "c8-1")
	}
	runRV(t, map[string]rvRow{
		"seed 3661: a lost delete explains a final read after the restart": {tr: lostD9.done()},
		"seed 3661 control: the delete in the dump":                        {tr: b3().survive("d9").done(), excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		"X1: a delete acked 1 ns after the kill line":                      {tr: x1(ns).done(), only: true},
		"X1 control: the delete acked at the kill line's instant":          {tr: x1(0).done(), excused: true, counts: "2 pending put(s) and the 2 get(s)"},
		"X4: a straddling get reads a put whose effect is in the dump":     {tr: x4().survive("c9-2").done(), only: true},
		"X4 control: the put lost too":                                     {tr: x4().done(), excused: true, counts: "2 pending put(s) and the 2 get(s)"},
	})
}

// Review #901 r5 B4: a write never acked and not in the dump that was not
// invoked inside the final, never-killed incarnation is left out of the
// history after the cut too, wherever it was invoked: in the downtime between
// the kill line and the restart's first line (served by no incarnation), or
// inside a final incarnation a kill line ended. Seed 3661's shape with d9
// moved into the downtime (review rows TestZZR5Downtime*): the final read of
// k9 absent is explained only by d9 applied after the restart, which the dump
// contradicts. Both ends of each incarnation bound (review mutant L5): a write
// at the final incarnation's first-line instant is inside it (kept, it
// explains the final read), 1 ns before is in the downtime; a write at a
// killed incarnation's first-line instant is that power loss's (excused),
// 1 ns before is no incarnation's (refused). A delete invoked before the
// first incarnation's first line (review #901 r6) is no incarnation's too.
func TestReadBeforeSyncUnservedWrite(t *testing.T) {
	ms, ns := time.Millisecond, time.Nanosecond
	// d0, a pending delete of k9 invoked before n0.0's first line, then the
	// shape of pre (c9-1 read and lost), the final read of k9 c8-1.
	preFirst := func() *rvB {
		r := &rvB{tb: &tb{}, puts: 3, ackIDs: slices.Clone(ids), last: map[string]string{}, w: map[string][2]string{}}
		r.put("d0", "k9", true)
		r.say("n0.0", `SERVER errtext eio="input/output error" enospc="no space left on device"`)
		r.say("n0.0", "SERVER up nosync false")
		r.ev(cl, "ack", "scope", "harness", "id", "dump-undecided")
		r.write("c0-0", "k0", false).write("c1-0.0", "k1", false).write("c1-0.1", "k2", false)
		return r.ack("c8-1", "k9", false).put("c9-1", "k9", false).read("g", "k9", "c9-1").kill().restart().read("h", "k9", "c8-1")
	}
	pre := func() *rvB {
		return newRV().ack("c8-1", "k9", false).ack("a9", "k9", false).put("c9-3", "k9", false).read("g", "k9", "c9-3").kill()
	}
	absent := func(r *rvB) *rvB { r.last["k9"] = ""; return r } // the final read returns k9 absent
	downtime := func(gap time.Duration) *rvB { return pre().after(ms).put("d9", "k9", true).after(gap).restart() }
	twoLoss := func() *rvB { return newRV().put("c9-1", "k9", false).read("g1", "k9", "c9-1").kill() }
	// c9-1 read and lost at n0.0's power loss (h reads c8-1 again after it: the
	// kit flags that), then c9-2 read in n0.1, the final incarnation, ended by
	// kill ("" = never), and the final read of k9 returns c9-2 (c8-1 after
	// a power loss).
	finalEnd := func(kill string) []byte {
		r := newRV().ack("c8-1", "k9", false).put("c9-1", "k9", false).read("g1", "k9", "c9-1").kill().restart().
			read("h", "k9", "c8-1").put("c9-2", "k9", false).read("g2", "k9", "c9-2")
		r.last["k9"] = "c9-2"
		switch kill {
		case "":
		case "KILL":
			r.killed("n0.1", "KILL")
			r.restarted = true // no restart after it: n0.1 stays the final incarnation
		default:
			r.kill().restarted = true
			r.last["k9"] = "c8-1" // c9-2 lost too
		}
		return r.done()
	}
	runRV(t, map[string]rvRow{
		"a downtime delete, pending, explains the final absent read": {tr: absent(downtime(ms).read("h", "k9", "a9")).done(), only: true},
		"a downtime delete, kv.info, explains the final absent read": {tr: absent(downtime(ms).end("d9", "info").read("h", "k9", "a9")).done(), only: true},
		"control: a downtime delete, the final read a9":              {tr: downtime(ms).read("h", "k9", "a9").done(), excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		"control: a downtime delete in the dump":                     {tr: downtime(ms).read("h", "k9", "a9").survive("d9").done(), excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		"a delete 1 ns before the final incarnation's first line":    {tr: absent(downtime(ns).read("h", "k9", "a9")).done(), only: true},
		"control: a delete at the final incarnation's first instant": {tr: absent(pre().restart().after(0).put("d9", "k9", true).read("h", "k9", "a9")).done(), excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		"a write at a killed incarnation's first-line instant": {tr: twoLoss().restart().after(0).put("c9-2", "k9", false).read("g2", "k9", "c9-2").kill().done(),
			excused: true, counts: "2 pending put(s) and the 2 get(s)"},
		"a write 1 ns before a killed incarnation's first line": {tr: twoLoss().after(ms).put("c9-2", "k9", false).after(ns).restart().read("g2", "k9", "c9-2").kill().done(), only: true},
		"the final incarnation killed -9, no restart after it":  {tr: finalEnd("KILL")},
		"the final incarnation lost power, no restart after it": {tr: finalEnd("power"), excused: true, counts: "2 pending put(s) and the 2 get(s)"},
		"control: the final incarnation never killed":           {tr: finalEnd(""), excused: true, counts: "1 pending put(s) and the 1 get(s)"},

		// Review #901 r6: a delete no incarnation served, before the first one.
		"a delete before the first incarnation's first line explains the final absent read": {tr: absent(preFirst()).done()},
		"control: a delete before the first incarnation's first line, the final read c8-1":  {tr: preFirst().done(), excused: true, counts: "1 pending put(s) and the 1 get(s)"},
	})
}

// downTr is review #901 r6 B6's shape: a pending write w9 of k9 (c9-1, or
// with del a delete) and a get gb of k9, around n0.0's end and a later power
// loss of n0.0 already down ("KILL (power loss, process down)", which
// host/sim.go writes under the dead incarnation's name). gb returns w9's
// value (absent for a delete). n0.1 is never killed, the dump has c8-1 and
// not w9, and the final read of k9 is c8-1. Shapes:
//   - ctl: w9 invoked (pending: no completion line) and gb served, both by
//     n0.0 before its kill -9 (legal: gb read w9 before its WAL sync, and
//     the power loss lost the still-pending w9);
//   - down9: kill -9, then w9 and gb invoked in the downtime, gb returning
//     after the restart;
//   - down9-readdown: as down9, gb returning in the downtime;
//   - downpl: a live power loss ends n0.0, then down9's w9 and gb, then the
//     power loss of the process down;
//   - down9-straddle: gb invoked before the kill -9, w9 after it, gb
//     returning after the restart;
//   - downget: ctl, plus a get g2 invoked in the downtime that returns w9's
//     value after the restart;
//   - downexit: n0.0 exits on its own (no kill line), then down9's w9 and gb;
//   - deferred-ctl: ctl, with a kill -9 deferred past an fsync in place of
//     the kill -9: "KILL (deferred: fsync in progress)" (host/sim.go:1637),
//     then "KILL (after fsync)" (host/sim.go:1668) and its "exit 137", then
//     the power loss of the process down (host/sim.go:1620) and SERVER up
//     (legal: w9 invoked and gb served before the deferred line);
//   - deferred-window: as deferred-ctl, w9 and gb invoked between the
//     deferred line and "KILL (after fsync)": the guest is blocked in fsync
//     from the deferred line on, so n0.0 served neither (review #901 r7 B7);
//   - deferred-get: as deferred-ctl, w9 invoked before the deferred line and
//     gb invoked after it;
//   - kill-exit-apart: a bare "KILL", then w9 and gb, then its "exit 137" at
//     a later instant (killedApart), so the kill line alone ends n0.0;
//   - ctl-d8: ctl, plus a pending delete d8 of k8 (never written) invoked
//     before the kill -9 and a get g8 of k8 invoked in the downtime that
//     returns absent after the restart: legal, but g8 is outside d8's window,
//     so d8 is not excused (lost, left out) and the warning counts w9 alone;
//   - straddle-ctl: gb and w9 invoked before the kill -9, gb returning in
//     the downtime (legal: n0.0 served both, the response in flight);
//   - straddle-readdown: gb invoked before the kill -9, w9 after it, gb
//     returning w9's value in the downtime, then the power loss of the
//     process down (review #1906 r1 B2: lostWrites matches a write by the
//     incarnation's end, not by the later power loss's own line, so w9 is
//     no incarnation's and gb's read of it is no read before WAL sync);
//   - straddle-readpl: as straddle-readdown, gb returning after the power
//     loss of the process down, before the restart.
//
// Every shape but ctl, ctl-d8, deferred-ctl and straddle-ctl reads w9 after
// the incarnation that could have served it ended, so no "read before WAL
// sync" explains it.
func downTr(del bool, shape string) []byte {
	tr := started(0)
	tr.write("c8-1", "k9", false)
	val := "c9-1"
	inv := func() {
		if del {
			val = ""
			tr.ev(cl, "kv.inv", "id", "w9", "op", "put", "key", "k9", "del", "1")
		} else {
			tr.ev(cl, "kv.inv", "id", "w9", "op", "put", "key", "k9", "val", "c9-1")
		}
	}
	puts, gets := 5, 5
	ginv := func(id string) { tr.ev(cl, "kv.inv", "id", id, "op", "get", "key", "k9") }
	gok := func(id string) {
		if val == "" {
			tr.ev(cl, "kv.ok", "id", id)
		} else {
			tr.ev(cl, "kv.ok", "id", id, "val", val)
		}
	}
	crash := func() {
		tr.raw("n0.0", "disk crash: sectors kept 0/0, journal ops kept 0/0, files 6 profile=ordered fs=ext4")
	}
	down := func() { tr.raw("n0.0", "KILL (power loss, process down)"); crash() }
	up := func() { tr.say("n0.1", "SERVER up nosync false") }
	switch shape {
	case "ctl":
		inv()
		ginv("gb")
		gok("gb")
		tr.killed("n0.0", "KILL")
		down()
		up()
	case "down9":
		tr.killed("n0.0", "KILL")
		inv()
		ginv("gb")
		down()
		up()
		gok("gb")
	case "down9-readdown":
		tr.killed("n0.0", "KILL")
		inv()
		ginv("gb")
		gok("gb")
		down()
		up()
	case "downpl":
		tr.killed("n0.0", "KILL (power loss)")
		crash()
		inv()
		ginv("gb")
		down()
		up()
		gok("gb")
	case "down9-straddle":
		ginv("gb")
		tr.killed("n0.0", "KILL")
		inv()
		down()
		up()
		gok("gb")
	case "straddle-ctl":
		ginv("gb")
		inv()
		tr.killed("n0.0", "KILL")
		gok("gb")
		down()
		up()
	case "straddle-readdown":
		ginv("gb")
		tr.killed("n0.0", "KILL")
		inv()
		gok("gb")
		down()
		up()
	case "straddle-readpl":
		ginv("gb")
		tr.killed("n0.0", "KILL")
		inv()
		down()
		gok("gb")
		up()
	case "downget":
		inv()
		ginv("gb")
		gok("gb")
		tr.killed("n0.0", "KILL")
		ginv("g2")
		down()
		up()
		gok("g2")
		gets++
	case "ctl-d8":
		inv()
		ginv("gb")
		gok("gb")
		tr.ev(cl, "kv.inv", "id", "d8", "op", "put", "key", "k8", "del", "1")
		tr.killed("n0.0", "KILL")
		tr.ev(cl, "kv.inv", "id", "g8", "op", "get", "key", "k8")
		down()
		up()
		tr.ev(cl, "kv.ok", "id", "g8")
		puts++
		gets++
	case "deferred-ctl":
		inv()
		ginv("gb")
		gok("gb")
		tr.raw("n0.0", "KILL (deferred: fsync in progress)")
		tr.killed("n0.0", "KILL (after fsync)")
		down()
		up()
	case "deferred-window":
		tr.raw("n0.0", "KILL (deferred: fsync in progress)")
		inv()
		ginv("gb")
		tr.killed("n0.0", "KILL (after fsync)")
		down()
		up()
		gok("gb")
	case "deferred-get":
		inv()
		tr.raw("n0.0", "KILL (deferred: fsync in progress)")
		ginv("gb")
		tr.killed("n0.0", "KILL (after fsync)")
		down()
		up()
		gok("gb")
	case "kill-exit-apart":
		tr.killedApart("n0.0", "KILL", func() {
			inv()
			ginv("gb")
		})
		down()
		up()
		gok("gb")
	case "downexit":
		tr.raw("n0.0", "exit 2")
		inv()
		ginv("gb")
		down()
		up()
		gok("gb")
	default:
		panic("downTr: unknown shape " + shape)
	}
	for _, id := range []string{"c0-0", "c1-0.0", "c1-0.1", "c8-1"} {
		tr.ev("n0.1", "effect", "scope", "pebble", "id", id)
	}
	tr.ev("n0.1", "effect", "scope", "harness", "id", "restart-failed-eio")
	tr.ev("n0.1", "effect", "scope", "harness", "id", "restart-failed-enospc")
	tr.say(cl, "CLIENT dump journal=4")
	for _, id := range []string{"c0-0", "c1-0.0", "c1-0.1", "c8-1"} {
		tr.ev(cl, "ack", "scope", "pebble", "id", id)
	}
	tr.ev(cl, "effect", "scope", "harness", "id", "dump-undecided")
	tr.get("f-0", "k0", "c0-0").get("f-1", "k1", "c1-0.0").get("f-2", "k2", "c1-0.1").get("f-3", "k9", "c8-1")
	tr.say(cl, fmt.Sprintf("CLIENT DONE puts %d acked 4 gets %d flushes 0", puts, gets))
	tr.raw(cl, "exit 0")
	return tr.raw("n0.1", "exit 137").bytes()
}

// Review #901 r6 B6: an incarnation ends at its first end line (any kill
// line, or its exit), not at a later power loss of the process already down.
// A write invoked after that end is no incarnation's (lost, never excused),
// and a get invoked after it is outside every window, for puts and deletes
// alike; ctl, served before the kill -9, stays excused. Review #901 r7 B7:
// each arm of isEndLine alone ends it, the kill line (deferred-window,
// deferred-get: a deferred kill's own line; kill-exit-apart: a bare KILL
// whose exit comes later) and the exit (downexit); deferred-ctl, served
// before the deferred line, stays excused.
func TestReadBeforeSyncProcessDown(t *testing.T) {
	rows := map[string]rvRow{}
	for _, del := range []bool{false, true} {
		for _, shape := range []string{"ctl", "down9", "down9-readdown", "downpl", "down9-straddle", "downget", "downexit", "ctl-d8",
			"deferred-ctl", "deferred-window", "deferred-get", "kill-exit-apart", "straddle-ctl", "straddle-readdown", "straddle-readpl"} {
			c := rvRow{tr: downTr(del, shape)}
			if shape == "ctl" || shape == "ctl-d8" || shape == "deferred-ctl" || shape == "straddle-ctl" {
				c = rvRow{tr: c.tr, excused: true, counts: "1 pending put(s) and the 1 get(s)"}
			}
			rows[fmt.Sprintf("del=%v %s", del, shape)] = c
		}
	}
	runRV(t, rows)
}

// The drop sites' own conditions, shown by the counts of an excused history
// (each extra op is legal before the cut, so only what is dropped differs):
// an absent read that returned at a pending delete's invoke instant is
// outside its window (open end), a get that did not complete ok is never
// dropped, and a get of another value does not make a pending put eligible.
func TestReadBeforeSyncDropSiteCounts(t *testing.T) {
	runRV(t, map[string]rvRow{
		"an absent read returned at the delete's invoke instant": {tr: newRV().inv("gb", "k9").put("d9", "k9", true).after(0).ok("gb", "").
			ack("c8-1", "k9", false).read("g", "k9", "").kill().done(), excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		"an info get in a pending delete's window": {tr: newRV().ack("c8-1", "k9", false).put("d9", "k9", true).read("g", "k9", "").
			inv("gx", "k9").end("gx", "info").kill().done(), excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		"a pending put read only as another value": {tr: newRV().ack("c8-1", "k9", false).put("c9-1", "k9", false).read("g1", "k9", "c9-1").
			put("c9-2", "k9", false).read("g2", "k9", "c9-1").kill().done(), excused: true, counts: "1 pending put(s) and the 2 get(s)"},
	})
}

// pop is one op of the property test's history on k9, in the generator's
// own terms (no trace parsing): times are generation steps.
type pop struct {
	write    bool   // a put or a delete
	val      string // the value written ("" = a delete) or read ("" = absent)
	call     int    // the step of its invocation
	ret      int    // the step of its completion; a write never acked: noRet
	optional bool   // a write never acked: applied at most once
	lost     bool   // a write the dump does not find: reverted at the kill if applied before it
}

const noRet = 1 << 30

// registerOK is the oracle: one register over the whole history, from k9
// absent, and the power loss at step kill. It searches for an order of the
// ops and of the kill that respects real time (an op that returned before
// another was invoked comes first; the kill is a point at its step), applies
// every acked write exactly once and every other write at most once, and
// gives every get the value it read. The kill reverts the register to the
// last write applied before it that was not lost (absent if none), the
// state the restart recovers: a lost write applied before the kill is
// reverted there. Every write that straddles the kill (pending or kv.info,
// or acked after the restart) applies on either side of it, once at most,
// like the reads that straddle it. A lost write never applies after the
// restart: the dump shows it gone (review #901 r4 B3).
func registerOK(ops []pop, kill int) bool {
	type state struct {
		done     uint32
		cur, dur string // the register, and what the restart recovers
		after    bool   // past the kill
	}
	// blocked: some op not yet applied (but skip) returned before step t.
	blocked := func(done uint32, skip, t int) bool {
		for j, p := range ops {
			if done&(1<<j) == 0 && j != skip && !p.optional && p.ret < t {
				return true
			}
		}
		return false
	}
	seen := map[state]bool{}
	var try func(s state) bool
	try = func(s state) bool {
		if seen[s] {
			return false
		}
		seen[s] = true
		if s.after && !blocked(s.done, -1, noRet+1) {
			return true
		}
		if !s.after && !blocked(s.done, -1, kill) && try(state{s.done, s.dur, s.dur, true}) {
			return true
		}
		for i, o := range ops {
			if s.done&(1<<i) != 0 || (!s.after && o.call > kill) || (s.after && o.lost) || blocked(s.done, i, o.call) {
				continue
			}
			n := s
			n.done |= 1 << i
			switch {
			case o.write:
				n.cur = o.val
				if !o.lost {
					n.dur = o.val
				}
			case o.val != s.cur:
				continue
			}
			if try(n) {
				return true
			}
		}
		return false
	}
	return try(state{})
}

// propHist generates one single-key history from seed: k9 fresh or with an
// acked c8-1, then 3-8 steps that invoke a pending put or delete, an acked
// put or delete (one at a time), or a get, or complete an open get (with a
// value written so far, or absent) or the open acked write. At the power
// loss an open get or the open acked write completes before it, or (one in
// three, one in two) after the restart; each pending write is lost (never
// completed, or kv.info), survives in the dump (never completed, or
// kv.info), or is acked after the restart. After the restart 0-2 more gets,
// and the builder's final read of k9 with a value written so far. It returns
// the trace, the oracle's ops, the kill's step and whether a write that is
// not lost or a get straddles the kill or a get follows the restart (the
// histories the post-cut check judges as well).
func propHist(seed uint64) ([]byte, []pop, int, bool) {
	rng := rand.New(rand.NewPCG(seed, 901))
	r := newRV()
	step := 0
	var ops []pop
	at := map[string]int{} // op id -> its index in ops
	vals := []string{""}
	var open []string // open gets
	ack := ""         // the open acked write
	write := func(id string, del, acked bool) {
		step++
		val := id
		if del {
			val = ""
		}
		r.put(id, "k9", del)
		ops = append(ops, pop{write: true, val: val, call: step, ret: noRet, optional: !acked})
		vals = append(vals, val)
		at[id] = len(ops) - 1
		if acked {
			ops[len(ops)-1].ret = noRet - 1 // acked: applied exactly once, by its completion's step
			ack = id
		}
	}
	endAck := func(id string) {
		step++
		r.end(id, "ok")
		ops[at[id]].ret = step
	}
	pick := func() string {
		if rng.IntN(2) == 0 {
			return vals[len(vals)-1] // the newest invoked write: bias towards excusable histories
		}
		return vals[rng.IntN(len(vals))]
	}
	endGet := func(id string) {
		step++
		v := pick()
		r.ok(id, v)
		ops[at[id]].val, ops[at[id]].ret = v, step
	}
	invGet := func(id string) {
		step++
		r.inv(id, "k9")
		ops = append(ops, pop{call: step, ret: noRet - 1})
		at[id] = len(ops) - 1
	}
	if rng.IntN(2) == 0 {
		write("c8-1", false, true)
		endAck("c8-1")
		ack = ""
	}
	var pending []string
	for n, i := 3+rng.IntN(6), 0; i < n; i++ {
		switch c := rng.IntN(6); {
		case c == 0 || c == 1:
			id := fmt.Sprintf("c9-%d", i)
			del := c == 1
			if del {
				id = fmt.Sprintf("d9-%d", i)
			}
			write(id, del, false)
			pending = append(pending, id)
		case c == 2 && ack == "":
			write(fmt.Sprintf("a9-%d", i), rng.IntN(3) == 0, true)
		case c == 2:
			endAck(ack)
			ack = ""
		case c == 3 || len(open) == 0:
			id := fmt.Sprintf("g-%d", i)
			invGet(id)
			open = append(open, id)
		default:
			j := rng.IntN(len(open))
			endGet(open[j])
			open = append(open[:j], open[j+1:]...)
		}
	}
	var late []func() // completions after the restart
	cross := false
	for _, id := range open {
		if rng.IntN(3) == 0 {
			late = append(late, func() { endGet(id) })
			cross = true
		} else {
			endGet(id)
		}
	}
	if id := ack; id != "" {
		if rng.IntN(2) == 0 {
			late = append(late, func() { endAck(id) })
			cross = true
		} else {
			endAck(id)
		}
	}
	var info []string
	for _, id := range pending {
		f := rng.IntN(5)
		if f == 1 || f == 3 {
			info = append(info, id)
		}
		switch f {
		case 0, 1:
			ops[at[id]].lost = true
		case 2, 3:
			r.survive(id)
			cross = true
		default:
			ops[at[id]].optional, ops[at[id]].ret = false, noRet-1
			late = append(late, func() { endAck(id) })
			cross = true
		}
	}
	r.kill()
	step++
	kill := step
	// The likely states after the restart: the newest invoked write that is
	// not lost, and the newest acked by the kill (the straddling writes not
	// applied before the cut, the shape of review #901 r3 PD).
	recovered, acked := "", ""
	for _, o := range ops {
		if o.write && !o.lost {
			recovered = o.val
		}
		if o.write && o.ret < kill {
			acked = o.val
		}
	}
	pickAfter := func() string {
		switch rng.IntN(3) {
		case 0:
			return recovered // bias towards excusable histories
		case 1:
			return acked
		}
		return pick()
	}
	for _, id := range info {
		step++
		r.end(id, "info")
	}
	r.restart()
	step++
	for i := rng.IntN(3); i > 0; i-- {
		id := fmt.Sprintf("h-%d", i)
		late = append(late, func() { invGet(id); step++; v := pickAfter(); r.ok(id, v); ops[at[id]].val, ops[at[id]].ret = v, step })
		cross = true
	}
	rng.Shuffle(len(late), func(i, j int) { late[i], late[j] = late[j], late[i] })
	for _, f := range late {
		f()
	}
	if slices.Contains(r.keys, "k9") {
		v := pickAfter()
		r.last["k9"] = v
		ops = append(ops, pop{val: v, call: step + 1, ret: step + 2})
	}
	return r.done(), ops, kill, cross
}

// The property: the excuse never covers a single-key history that no
// register over the whole history (registerOK: each write applied at most
// once, each acked write exactly once, the lost writes before the kill and
// reverted at it, the reads after the restart in the recovered state) can
// produce. It is one-sided: an excused history must have such a placement;
// a refused one may have one too. Only the histories the kit flags are
// judged, as Check consults the excuse only on a kit violation: the kit's
// model ignores the dump, so it lets a write the dump does not find (lost)
// take effect after the restart, which the oracle does not, and such a
// history the kit passes needs no excuse. Seeds 1..40000 are fixed, so a
// failure names its seed and reproduces. Both outcomes must occur, and some
// excused histories must cross the cut (a straddling write or get, or a get
// after the restart), so the property is not vacuous.
func TestReadBeforeSyncPreKillProperty(t *testing.T) {
	excused, refusedBad, excusedCross := 0, 0, 0
	for seed := uint64(1); seed <= 40000; seed++ {
		tr, ops, kill, cross := propHist(seed)
		evs, _ := checker.ParseEvents(tr)
		if v, _, _, _ := checker.KVLinearizable(evs); len(v) == 0 {
			continue // the kit passes it: no violation for the excuse to replace
		}
		w := readBeforeSyncExcuse(tr, Config{Servers: 1})
		ok := registerOK(ops, kill)
		switch {
		case w != "" && !ok:
			t.Fatalf("seed %d: excused (%q), but no register over the whole history applying each write once gives its reads (kill at step %d, ops %+v):\n%s", seed, w, kill, ops, tr)
		case w != "":
			excused++
			if cross {
				excusedCross++
			}
		case !ok:
			refusedBad++
		}
		if w != "" && !strings.Contains(w, readBeforeSyncReason) {
			t.Fatalf("seed %d: warning %q does not name %q", seed, w, readBeforeSyncReason)
		}
	}
	t.Logf("40000 histories: %d excused (%d across the cut), %d with no register placement and refused", excused, excusedCross, refusedBad)
	// 1349, 14376 and 1087 at the fix (the seeds are fixed); 969, 14426 and
	// 709 since the 2026-12-05 time bounds (items 1 and 4: a write acked
	// after a read of a lost write, and a read returning after the next
	// incarnation's listen, now refuse), so the floors moved with them.
	if excused < 700 || refusedBad < 10000 || excusedCross < 500 {
		t.Fatalf("vacuous: %d excused, %d of them across the cut, %d refused with no placement; want at least 700, 500 and 10000", excused, excusedCross, refusedBad)
	}
}
