package check

// The time bounds of the read-before-sync excuse (linexcuse.go), from the
// 2026-12-05 fail-open hunt: a later acked Sync write closes a put's window
// (syncedAfterRead), a get's response from the next incarnation's listen on
// is not a read before the cut (inWindow's next), and a write invoked at the
// end's instant was not served by the ended incarnation (lostWrites). Every
// bug row has a control that differs only in the bound it tests.

import (
	"fmt"
	"math"
	"slices"
	"testing"
	"time"
)

// syncRow is one row of the acked-Sync-after-read table: c8-1 acked, c9-1
// pending and read by g1, then the row's own lines, then n0.0's power loss.
func syncRow(f func(r *rvB)) []byte {
	r := newRV().ack("c8-1", "k9", false).put("c9-1", "k9", false)
	f(r)
	if !r.restarted && r.inc == 0 {
		r.kill()
	}
	return r.done()
}

// A write acked by the killed incarnation and invoked at or after a get of
// c9-1 returned synced c9-1's WAL record (pebble v2.1.7 commit.go:317-336,
// 455-468; record/log_writer.go:962-968): its loss is no read-before-sync
// loss. Each bound of syncedAfterRead has a row on each side.
func TestReadBeforeSyncAckedSyncAfterRead(t *testing.T) {
	ns := time.Nanosecond
	read := func(r *rvB) { r.read("g1", "k9", "c9-1") }
	runRV(t, map[string]rvRow{
		// The positive control: nothing synced c9-1 after its read.
		"no later write: excused":                       {tr: syncRow(read), excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		"bug: another key's write acked after the read": {tr: syncRow(func(r *rvB) { read(r); r.ack("a5-1", "k5", false) }), only: true},
		"a later acked delete of another key":           {tr: syncRow(func(r *rvB) { read(r); r.ack("a5-1", "k5", true) }), only: true},
		// a.call >= read: the tie counts, 1 ns before does not.
		"the write invoked at the read's return instant": {tr: syncRow(func(r *rvB) {
			r.inv("g1", "k9").ok("g1", "c9-1").after(0).put("a5-1", "k5", false).end("a5-1", "ok")
		}), only: true},
		"the write invoked 1 ns before the read returned: excused": {tr: syncRow(func(r *rvB) {
			r.inv("g1", "k9").put("a5-1", "k5", false).after(ns).ok("g1", "c9-1").end("a5-1", "ok")
		}), excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		// The earliest observer bounds it: a write between two reads counts.
		"the write between two reads of c9-1": {tr: syncRow(func(r *rvB) {
			read(r)
			r.put("a5-1", "k5", false).read("g2", "k9", "c9-1").end("a5-1", "ok")
		}), only: true},
		// The earliest return, not the first invoke: g2 is invoked after g1
		// and returns before it, and the write follows g2's return.
		"the write after the later-invoked, earlier-returning read": {tr: syncRow(func(r *rvB) {
			r.inv("g1", "k9").read("g2", "k9", "c9-1").put("a5-1", "k5", false).ok("g1", "c9-1").end("a5-1", "ok")
		}), only: true},
		// Only an ack proves the sync.
		"the later write kv.info: excused": {tr: syncRow(func(r *rvB) { read(r); r.put("a5-1", "k5", false).end("a5-1", "info") }),
			excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		"the later write kv.fail: excused": {tr: syncRow(func(r *rvB) { read(r); r.put("a5-1", "k5", false).end("a5-1", "fail") }),
			excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		"the later write pending: excused": {tr: syncRow(func(r *rvB) { read(r); r.put("a5-1", "k5", false) }),
			excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		// A later get syncs nothing.
		"a later get: excused": {tr: syncRow(func(r *rvB) { read(r); r.read("h0", "k0", "c0-0") }),
			excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		// a.okAt <= next: an ack in flight after the kill is the killed
		// incarnation's, one at the next listen's instant too; 1 ns after it
		// the next incarnation may have served the write.
		"the ack in flight after the kill": {tr: syncRow(func(r *rvB) {
			read(r)
			r.put("a5-1", "k5", false).kill().end("a5-1", "ok").restart()
		}), only: true},
		"the ack at the next listen's instant": {tr: syncRow(func(r *rvB) {
			read(r)
			r.put("a5-1", "k5", false).kill().restart().after(0).end("a5-1", "ok")
		}), only: true},
		"the ack 1 ns after the next listen: excused": {tr: syncRow(func(r *rvB) {
			read(r)
			r.put("a5-1", "k5", false).kill().restart().after(ns).end("a5-1", "ok")
		}), excused: true, counts: "1 pending put(s) and the 1 get(s)"},
	})
	// The same trace with a kill -9 instead of the power loss: no excuse
	// applies, so the bug row's verdict is the kit's own.
	ctl := newRV().ack("c8-1", "k9", false).put("c9-1", "k9", false).read("g1", "k9", "c9-1").ack("a5-1", "k5", false)
	ctl.killed("n0.0", "KILL")
	wantNotExcused(t, "kill -9 control", check(t, ctl.restart().done()))
}

// nextTr is the next-listen walk's trace: c8-1 acked, a pending write W
// (c9-1, or with del a delete of k9), with second a get g1 that reads W
// well inside its window, and a get gb of W's value invoked before n0.0's
// power loss that returns at where: "flight" before the restart, "next-1"
// 1 ns before n0.1's listen line, "next" at its instant, "next+1" 1 ns
// after it.
func nextTr(del, second bool, where string) []byte {
	val := "c9-1"
	if del {
		val = ""
	}
	ns := time.Nanosecond
	r := newRV().ack("c8-1", "k9", false).put("c9-1", "k9", del)
	if second {
		r.read("g1", "k9", val)
	}
	r.inv("gb", "k9").kill()
	switch where {
	case "flight":
		r.ok("gb", val).after(500 * time.Millisecond).restart()
	case "next-1":
		r.after(500*time.Millisecond).ok("gb", val).after(ns).restart()
	case "next":
		r.after(500*time.Millisecond).restart().after(0).ok("gb", val)
	case "next+1":
		r.after(500*time.Millisecond).restart().after(ns).ok("gb", val)
	}
	return r.done()
}

// inWindow's upper end, next (powerLoss.next), at both of its uses, for a
// put and a delete: a get returning before the next incarnation's listen is
// the killed incarnation's read (excused), one at or after it may be the
// next incarnation's (the violation stands).
func TestReadBeforeSyncNextListen(t *testing.T) {
	for _, del := range []bool{false, true} {
		for _, second := range []bool{false, true} {
			for _, where := range []string{"flight", "next-1", "next", "next+1"} {
				what := fmt.Sprintf("delete %v, second %v, gb returns at %s", del, second, where)
				r := check(t, nextTr(del, second, where))
				if where == "flight" || where == "next-1" {
					wantExcused(t, what, r)
				} else {
					wantNotExcused(t, what, r)
				}
			}
		}
	}
	ms := time.Millisecond
	base := func() *rvB { return newRV().ack("c8-1", "k9", false).put("c9-1", "k9", false) }
	// The next incarnation's first line is not its listen: before the
	// listen it refused every request, so it served no get.
	beforeListen := base().inv("g", "k9").kill().after(300 * ms)
	beforeListen.raw("n0.1", `| SERVER errtext eio="input/output error" enospc="no space left on device"`)
	beforeListen.ok("g", "c9-1").restart()
	// The earliest later listen bounds it, not a later incarnation's.
	twoLater := base().inv("g", "k9").kill().after(500*ms).restart().after(10*ms).ok("g", "c9-1")
	twoLater.killed("n0.1", "KILL")
	twoLater.restart()
	runRV(t, map[string]rvRow{
		"bug: g returns c9-1 510 ms after the power loss, after n0.1 listened": {tr: base().inv("g", "k9").kill().
			after(500*ms).restart().after(10*ms).ok("g", "c9-1").done(), only: true},
		"control: the same, g invoked 1 ns after the power loss": {tr: base().kill().after(time.Nanosecond).inv("g", "k9").
			after(500*ms).restart().after(10*ms).ok("g", "c9-1").done(), only: true},
		"g returns after n0.1's first line, before its listen: excused": {tr: beforeListen.done(), excused: true,
			counts: "1 pending put(s) and the 1 get(s)"},
		"g returns after n0.1 listened, n0.2 listens later": {tr: twoLater.done(), only: true},
	})
}

// Eligibility bound (readInWindow's next at linexcuse.go's eligibility loop)
// and preKillHistory's placement of a get answered from n0.1's listen on
// (answeredBefore, review #1906 r1 B1). A pending delete whose only absent
// read returns after n0.1 listened is not eligible: n0.1 answered that read
// (net/http replays a GET on a fresh connection), so it is no read before
// the cut. The history after the cut alone judges that get, so both
// re-checks place it in n0.1. In row 1, c9-1 and d9-2 are unsynced and lost
// at the power loss, and g2, replayed, is answered by n0.1 after
// d9-after's acked delete: absent is the correct answer and the history is
// legal (round 1 kept g2 in preKillHistory too, and refused it). Without
// kill.next at readInWindow (mutant M4-elig) d9-2 is excused as well, which
// the warning's count shows, on k9 (row 1) and on another key.
func TestReadBeforeSyncNextListenElig(t *testing.T) {
	base := func() *rvB { return newRV().ack("c8-1", "k9", false).put("c9-1", "k9", false) }
	runRV(t, map[string]rvRow{
		"a straddling delete read after n0.1 listened: legal, the delete not counted": {
			tr: base().read("g1", "k9", "c9-1").put("d9-2", "k9", true).inv("g2", "k9").kill().
				restart().read("g3", "k9", "c8-1").ack("d9-after", "k9", true).ok("g2", "").done(),
			excused: true, counts: "1 pending put(s) and the 1 get(s)",
		},
		// g2 returns absent after n0.1 listened, after g3 read c8-1, with no
		// delete after the restart: the history after the cut refuses it.
		"bug: the same, no delete after the restart": {
			tr: base().read("g1", "k9", "c9-1").put("d9-2", "k9", true).inv("g2", "k9").kill().
				restart().read("g3", "k9", "c8-1").ok("g2", "").done(),
			only: true,
		},
		"control: the same, g2 returns before n0.1 listened": {
			tr: base().read("g1", "k9", "c9-1").put("d9-2", "k9", true).inv("g2", "k9").kill().
				ok("g2", "").restart().read("g3", "k9", "c8-1").ack("d9-after", "k9", true).done(),
			excused: true, counts: "2 pending put(s) and the 2 get(s)",
		},
		// Another key's pending delete whose absent read returns after n0.1
		// listened is not eligible, so the warning counts c9-1 alone (like
		// prekill_test.go's ctl-d8, here for inWindow's next bound).
		"another key's delete read absent after n0.1 listened: not counted": {
			tr:      base().read("g1", "k9", "c9-1").put("d8", "k8", true).inv("g8", "k8").kill().restart().ok("g8", "").done(),
			excused: true, counts: "1 pending put(s) and the 1 get(s)",
		},
		// With an earlier lost delete d9-1 already excused (read by g0), g2
		// returns absent from n0.1 after d9-after's acked delete. Legal in
		// real pebble: preKillHistory must pass p.next to observes so g2 is
		// not pulled into the pre-kill check (mutant O4-prekillnext).
		"a straddling absent read after n0.1 listened with an earlier lost delete: excused": {
			tr: newRV().ack("c8-1", "k9", false).put("d9-1", "k9", true).read("g0", "k9", "").
				put("c9-1", "k9", false).read("g1", "k9", "c9-1").inv("g2", "k9").kill().
				restart().read("g3", "k9", "c8-1").ack("d9-after", "k9", true).ok("g2", "").done(),
			excused: true, counts: "2 pending put(s) and the 2 get(s)",
		},
	})
}

// answeredFrom: a get that n0.1 answered (returned from its listen on) is
// left out of preKillHistory, so the history after the cut must invoke it
// no earlier than that listen, or the kit places it before the cut there
// and nothing judges it in the state before the cut (seed 12117 of
// TestReadBeforeSyncPreKillProperty). c8-1 acked; g0 invoked; d9-1 pending
// and lost; a9-2, a delete, invoked; g0 returns absent (it read d9-1, or
// a9-2); a9-2 acked before the power loss; g5 invoked before it and
// answered by n0.1 with c8-1, which a9-2's acked delete removed for good.
func TestReadBeforeSyncAnsweredFrom(t *testing.T) {
	ns := time.Nanosecond
	tr := func(val string, ret func(r *rvB) *rvB) []byte {
		r := newRV().ack("c8-1", "k9", false).inv("g0", "k9").put("d9-1", "k9", true).put("a9-2", "k9", true).ok("g0", "").
			inv("g5", "k9").end("a9-2", "ok").kill().after(500 * time.Millisecond)
		return ret(r).ok("g5", val).done()
	}
	runRV(t, map[string]rvRow{
		"bug: g5 answered by n0.1 with c8-1 after the acked delete":  {tr: tr("c8-1", func(r *rvB) *rvB { return r.restart().after(ns) }), only: true},
		"bug: the same, g5 at n0.1's listen instant":                 {tr: tr("c8-1", func(r *rvB) *rvB { return r.restart().after(0) }), only: true},
		"g5 answered with c8-1 before n0.1's listen: before the cut": {tr: tr("c8-1", func(r *rvB) *rvB { return r }), only: true},
		// Another key, two power losses: c7-1 is excused at the first; g5
		// is invoked before it and answered by n0.2 after a9-2's delete,
		// acked in n0.1. The latest next bounds g5, not the first one (at
		// n0.1's listen g5 could still read c8-1). preKillHistory re-checks
		// k7 only, so until answeredFrom this was excused (origin/main too).
		"bug: another key's get spanning two power losses reads c8-1 after an acked delete": {tr: newRV().ack("c8-1", "k9", false).
			put("c7-1", "k7", false).read("g7", "k7", "c7-1").inv("g5", "k9").kill().restart().ack("a9-2", "k9", true).kill().
			restart().after(ns).ok("g5", "c8-1").done(), only: true},
		// answeredFrom only ever moves an invoke later: g6, invoked in n0.1
		// after a9-2's acked delete, keeps its invoke (moved back to n0.1's
		// listen, it could read c8-1 before a9-2).
		"bug: a get invoked after the acked delete in n0.1 reads c8-1": {tr: newRV().ack("c8-1", "k9", false).
			put("c7-1", "k7", false).read("g7", "k7", "c7-1").kill().restart().ack("a9-2", "k9", true).
			read("g6", "k9", "c8-1").done(), only: true},
		// answeredFrom never moves a write: a POST is never replayed, so an
		// acked write of another key invoked and read before the power loss
		// whose ack lands after n0.1 listened keeps its invoke (mutant C-put).
		"control: another key's write read before the kill and acked after n0.1 listened: excused": {tr: newRV().ack("c8-1", "k9", false).
			put("a5-1", "k5", false).read("g5", "k5", "a5-1").put("c9-1", "k9", false).read("g1", "k9", "c9-1").kill().
			restart().after(ns).end("a5-1", "ok").done(), excused: true, counts: "1 pending put(s) and the 1 get(s)"},
	})
	// The legal control, g5 answered by n0.1 with k9 absent: the kit itself
	// passes it, so no excuse is needed.
	wantOK(t, "control: g5 answered by n0.1 with k9 absent", check(t, tr("", func(r *rvB) *rvB { return r.restart().after(ns) })))
}

// powerLosses' next: the earliest listen line of an incarnation that
// started after the killed one, none (math.MaxInt64) when no later one
// listened; never the killed incarnation's own.
func TestPowerLossesNext(t *testing.T) {
	tr := []byte("1.000000000 n0.0  spawn\n2.000000000 n0.0  listen n0:8080 fd=20\n" +
		"4.000000000 n0.0  KILL (power loss)\n5.000000000 n0.1  spawn\n5.500000000 n0.1  listen n0:8080 fd=20\n" +
		"6.000000000 n0.1  KILL (power loss)\n7.000000000 n0.2  spawn\n8.000000000 n0.2  KILL (power loss)\n" +
		"9.000000000 n0.3  spawn\n9.500000000 n0.3  listen n0:8080 fd=20\n10.000000000 n0.4  spawn\n10.100000000 n0.4  listen n0:8080 fd=20\n")
	got, _ := powerLosses(tr, 1)
	want := []string{"n0.0 next=5500000000", "n0.1 next=9500000000", "n0.2 next=9500000000"}
	var s []string
	for _, p := range got {
		s = append(s, fmt.Sprintf("%s next=%d", p.who, p.next))
	}
	if !slices.Equal(s, want) {
		t.Fatalf("got %v, want %v", s, want)
	}
	last, _ := powerLosses([]byte("1.000000000 n0.0  spawn\n2.000000000 n0.0  listen n0:8080 fd=20\n3.000000000 n0.0  KILL (power loss)\n"+
		"4.000000000 n0.1  spawn\n"), 1)
	if len(last) != 1 || last[0].next != math.MaxInt64 {
		t.Fatalf("no later listen: got %+v, want next=MaxInt64", last)
	}
}

// lostWrites' end is open: a write invoked at the ended incarnation's last
// instant reached the server only after it (every segment takes at least
// MinLat, host/tcp.go:81), so it is not that incarnation's to lose.
func TestReadBeforeSyncWriteAtKillInstant(t *testing.T) {
	ns := time.Nanosecond
	del := func(d time.Duration) []byte {
		return newRV().ack("c8-1", "k9", false).inv("g", "k9").kill().after(d).put("d9", "k9", true).ok("g", "").done()
	}
	put := func(d time.Duration) []byte {
		return newRV().ack("c8-1", "k9", false).inv("g", "k9").after(d).put("c9-1", "k9", false).after(ns).kill().
			ok("g", "c9-1").done()
	}
	runRV(t, map[string]rvRow{
		"bug: a delete invoked at the kill instant explains g's absent read": {tr: del(0), only: true},
		"control: the delete invoked 1 ns after the kill":                    {tr: del(ns), only: true},
		// The other side of the bound: invoked 1 ns before the kill line, the
		// write may have been served and read, then lost.
		"a write invoked 1 ns before the kill, read in flight: excused": {tr: put(time.Millisecond), excused: true,
			counts: "1 pending put(s) and the 1 get(s)"},
	})
}
