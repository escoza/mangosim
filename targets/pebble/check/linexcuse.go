package check

// The read-before-WAL-sync excuse (pebble v2.1.7 commit.go:174-178: "waiting
// for the WAL sync after ratcheting the visible sequence number allows another
// goroutine to read committed data before the WAL has synced. [...] Application
// code needs to protect against this if necessary."). A Sync batch is readable
// once published, before its WAL fsync returns, and a power loss inside that
// window drops the record (on ext4 an unsynced append written tens of
// milliseconds before the cut is not written back; grounding D2, D4). The
// kit's kv-linearizable models a Sync put as visible only once durable, which
// is stricter than that contract, so a history that read such a put and then
// lost it is flagged although pebble allows it. This file recognizes exactly
// that shape, and nothing else:
//
//   - a power loss ("KILL (power loss)", or "KILL (power loss, process down)"
//     on a process that was already down: both crash the disk, host/sim.go's
//     kill paths) of a server incarnation's machine;
//   - a put was invoked inside that incarnation's serve window: at or after
//     its first listen line (isListenLine: the host's "listen <addr> fd=<n>",
//     host/wasi.go, or the guest's "SERVER up", which it prints once its
//     listen returned and which traces from before the host wrote its line
//     have alone; before it the incarnation refused every request, and one
//     with neither line served nothing), before its end, the first of its end lines (any
//     kill line, or its exit; a power loss of the process already down comes
//     after that end, review #901 r6 B6; a write invoked at the end's
//     instant reached the server only after it, every segment taking at
//     least MinLat, host/tcp.go:81), and never acked (a kv.info, or no
//     completion: pending, so the kit lets it take effect at any later time);
//   - the dump found no effect for it (the record is gone), and
//   - some get read it inside its window: on the put's key, returning after
//     the put's invoke and before the next incarnation's first listen line
//     (powerLoss.next: from then on that incarnation may have served the
//     get), invoked before that incarnation's end (the read is
//     "before WAL sync", so it cannot come from after the cut or from the
//     downtime after the end, and it cannot be another key's or a value that predates
//     the put), and no other put wrote that value. A delete (a put
//     of the empty value, which every delete writes) is the one exception to
//     that last rule: it is eligible when some get returned the key absent
//     inside its window, and such a get is dropped when it is inside the
//     window of any dropped delete of its key. The guest writes the delete's
//     journal entry w/<id> in the delete's own batch (adapters/pebble/guest
//     main.go, server.write), so "no effect" shows the delete itself was
//     lost, and a get that returned absent while it was pending read a value
//     pebble's contract allows, whichever delete it read;
//   - no write acked at or before that next listen line was invoked at or
//     after such a get returned (syncedAfterRead): the put's WAL record was
//     written before it was published (commit.go:317-336, prepare's WAL
//     write under p.mu at 455-468, then publish), so before the get read
//     it, and that later acked Sync write's WAL sync covers every record
//     written before it (record/log_writer.go:962-968), so the put was
//     durable at the power loss and losing it is no read-before-sync loss;
//   - the history before the cut is linearizable with the lost writes in it
//     (preKillHistory): for each power loss that excused a write, its keys'
//     history up to the kill line, with every write it excused kept and
//     completing at the kill line, and every get that read one of them
//     kept, is re-checked; a get that returned from the next incarnation's
//     listen line on is left out of it (answeredBefore: that incarnation
//     answered it, so the history after the cut alone judges it). Pebble
//     publishes a batch once, so before the cut each lost write took
//     effect exactly once (a get read it), like any
//     other write: a get that went back to a state older than it (a value
//     it replaced, or the key absent again with no second delete to explain
//     it) is a visibility anomaly no crash explains, and porcupine finds it
//     there. The only other writes in that history are the ones acked at or
//     before the kill line, which took effect before the cut in both
//     re-checks, and the recovered ones (recoveredBefore: never acked, its
//     effect in the dump, invoked before the killed incarnation's first
//     line), which an earlier incarnation served and the killed one replayed
//     from its WAL before it listened, so they too took effect before the
//     cut. Any other write that is not lost and was not acked by the kill line
//     (pending or kv.info with its effect in the dump, invoked inside the
//     killed incarnation, or acked after the
//     restart) is left out of it: the history after the cut may apply it
//     after the restart, so placing it before the cut here as well could
//     apply it twice in one history (review #901 r3 B1'). Leaving it out
//     only refuses more: kept, the kit could place it after every other op
//     of that history (it has no completion there before the kill line), so
//     it never made a non-linearizable history linearizable, and a get that
//     needed it before the cut now stays unexplained, which keeps the
//     violation.
//
// Those puts and the gets that read them inside that window are dropped from
// the kv history, which is then re-checked too: the lost writes are gone
// after the cut, every recovered write that a pre-kill re-check places at
// p.first is completed before p.first in the kept history too (so it cannot
// float past a post-recovery read and apply on both sides of the cut), and
// every get that read a lost write was checked before it. That history after
// the cut also leaves out every other lost write (lostWrites: never acked, no
// effect in the dump, and not invoked inside the final, still-live
// incarnation's serve window — at or after its first listen line, when it
// listened and neither a kill nor a self-exit ended it: invoked in an
// incarnation a power loss, a kill -9, or a self-exit ended, or one no
// incarnation served, before a listen line, in the downtime between a kill and
// the restart, or before the first incarnation's first line), so no lost
// write takes effect after the restart there, as none does in the pre-kill
// history (review #901 r4 B3, r5 B4: left in, the kit applied a lost delete
// after the restart to explain a final read of the key absent that the dump
// contradicts). Leaving such a write out only refuses more,
// by the argument above: pending or kv.info, the kit could place it after
// every other op, so it never made a non-linearizable history
// linearizable. Any
// number of pending puts and deletes may be dropped at once, on any keys and
// across several power losses, each inside the window of its own
// incarnation's power loss. Both re-checks linearizable: the kit's violation
// is replaced by a warning naming the cause. Anything else — either history
// non-linearizable, porcupine cannot decide one, or no put fits the shape —
// keeps the violation unchanged. One server only (the guest's own contract:
// it fatals on -servers != 1): with more servers a put's events do not say
// which server incarnation served it, so the excuse never applies.

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/checker"
)

// readBeforeSyncReason is the cause the excuse's warning names; the
// artifactreg rows for the pinned seeds pin it as their reason.
const readBeforeSyncReason = "read before WAL sync, lost at power loss"

// isPowerKill reports whether rest (a node line's text) is a host kill line
// that crashed the disk: a power loss of a live process or of one already
// down. A bare "KILL" (kill -9) keeps the page cache, so a put pending at it
// is never excused.
func isPowerKill(rest string) bool {
	return rest == "KILL (power loss)" || rest == "KILL (power loss, process down)"
}

// powerLoss is one power loss of a server incarnation's machine: of the live
// process, or of one already down ("KILL (power loss, process down)", which
// host/sim.go writes under the dead incarnation's own name).
type powerLoss struct {
	who    string // the incarnation the kill line names, "n<node>.<inc>"
	first  int64  // ns of that incarnation's first trace line; a put invoked before it was not served by it
	listen int64  // ns of its first listen line (isListenLine), math.MaxInt64 when none came before the kill line: it served nothing
	end    int64  // ns of that incarnation's first end line (any kill line, or its exit): nothing served after it
	at     int64  // ns of the power loss's own kill line (the cut: the disk crashes there); end <= at
	next   int64  // ns of the first listen line of an incarnation started after this one, math.MaxInt64 when none: a response from then on may be that incarnation's
}

// isEndLine reports whether rest (a node line's text) ends the incarnation
// that writes it: a host kill line ("KILL", with or without a cause) or the
// host's exit line ("exit <code>", host/sim.go). A guest's own output starts
// with "| ", so it never matches.
func isEndLine(rest string) bool {
	return strings.HasPrefix(rest, "KILL") || strings.HasPrefix(rest, "exit ")
}

// isListenLine reports whether rest (a node line's text) marks the
// incarnation's listen: the host's line ("listen <addr> fd=<n>",
// host/wasi.go), or the guest's "SERVER up nosync <bool>", which it prints
// once its listen returned (adapters/pebble/guest main.go, after s.open's
// WAL replay) at the host line's instant, and which traces recorded before
// the host wrote its line carry alone (testdata seeds 173 and 329). Before
// it the incarnation's address refused every request, so it served none.
func isListenLine(rest string) bool {
	return strings.HasPrefix(rest, "listen ") || strings.HasPrefix(rest, "| SERVER up nosync ")
}

// powerLosses reads the trace in order and returns every power loss of a
// server incarnation's machine, each with that incarnation's first line's
// time, its first listen line's (the start of its serve window) and its end: its first end line (isEndLine), which a power loss of the
// process already down follows later (review #901 r6 B6: no write invoked
// and no get invoked after that end was served by the incarnation, so
// neither may be bounded by the later power loss). It also returns live: the
// first listen line's time (isListenLine) of the final incarnation (the last
// to start) when it listened and neither a kill line ("KILL", with or without
// a cause) nor a self-exit ("exit <code>" other than the host's "exit 137" at
// sim stop) ended it, else math.MaxInt64 (the final incarnation never
// listened, was killed, or self-exited: none is live). A write invoked before
// live was refused before the final incarnation listened (adapters/pebble/guest
// main.go:328-337 runs pebble.Open WAL replay and flush, pebble v2.1.7
// open.go:494-537, before Listen) or predates it, so only writes invoked at or
// after live were invoked inside that final, still-live incarnation. Each power
// loss's next is the earliest listen line of the incarnations that started
// after its own (powerLoss.next).
func powerLosses(trace []byte, servers int) (out []powerLoss, live int64) {
	first, end, listen := map[string]int64{}, map[string]int64{}, map[string]int64{}
	final, ended := "", map[string]bool{}
	var incs []string // the incarnations, in the order of their first lines
	for _, line := range strings.Split(string(trace), "\n") {
		m := lineRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		if node, _ := strconv.Atoi(m[2]); node >= servers {
			continue
		}
		who, at := "n"+m[2]+"."+m[3], nsAt(m[1])
		if _, ok := first[who]; !ok {
			first[who] = at
			final = who
			incs = append(incs, who)
		}
		if strings.HasPrefix(m[4], "KILL") || (strings.HasPrefix(m[4], "exit ") && strings.TrimSpace(m[4]) != "exit 137") {
			ended[who] = true
		}
		if _, ok := end[who]; !ok && isEndLine(m[4]) {
			end[who] = at
		}
		if _, ok := listen[who]; !ok && isListenLine(m[4]) {
			listen[who] = at
		}
		if isPowerKill(m[4]) {
			l, ok := listen[who]
			if !ok {
				l = math.MaxInt64
			}
			out = append(out, powerLoss{who: who, first: first[who], listen: l, end: end[who], at: at})
		}
	}
	for i := range out {
		out[i].next = math.MaxInt64
		for _, w := range incs {
			if l, ok := listen[w]; ok && first[w] > out[i].first && l < out[i].next {
				out[i].next = l
			}
		}
	}
	if final == "" || ended[final] {
		return out, math.MaxInt64
	}
	l, ok := listen[final]
	if !ok {
		return out, math.MaxInt64
	}
	return out, l
}

// kvOp is one put or get of the kv history, as the trace completed it.
type kvOp struct {
	put    bool   // op=put (a delete included: a put of the empty value)
	key    string // the key field
	val    string // the put's written value; "" for a get or a delete
	call   int64  // ns of the kv.inv event
	status string // "" = never completed, "ok" = acked, "info" = outcome unknown, "fail" = did not happen
	out    string // the value the get's kv.ok returned; "" = absent or a failed completion
	okAt   int64  // ns of the completion event; 0 = never completed
}

// inWindow reports whether get read put inside its read-before-sync window:
// on the put's key, its kv.ok after the put's kv.inv and before next (the
// next incarnation's first listen line, powerLoss.next), and its own kv.inv
// before kill: the end of the put's incarnation (powerLoss.end) for the
// excuse and the drops. A get outside that window is a real anomaly —
// another key's read of the value, a read that completed before the put was
// even invoked, or a read the power loss already cut off (after the end, in
// the downtime or a later incarnation: the record was lost after recovery) —
// and is never dropped (review r1 item 1, r6 B6). This one predicate, with
// that end, decides which puts are excused (readInWindow: some get of the
// value is in the window) and which of their gets are dropped.
// preKillHistory calls it with the power loss's own kill line (at or after
// that end) to keep the gets that observed a lost write in the history
// before the cut; a get it keeps that the drops did not drop stays in the
// history after the cut too, so the wider bound there only refuses more.
//
// Both ends are open, so a tie (two lines at one instant, which the sim
// writes often) never widens the excuse: a get that returned at the put's
// kv.inv instant was served before the put's request reached the server, and
// a get invoked at the kill line's instant reached the server only after the
// cut (every segment takes at least MinLat, 1 ms by default, host/tcp.go:81;
// with a zero MinLat a tie is still left out, which keeps the violation).
//
// The kv.ok's upper end is next, open too (answeredBefore): a get that
// returned from next on was answered after the cut, so its read is no read
// before the cut's WAL sync.
func inWindow(get, put *kvOp, kill, next int64) bool {
	return get.key == put.key && get.okAt > put.call && answeredBefore(get, next) && get.call < kill
}

// answeredBefore reports whether get's completion came before next, the
// first listen line of an incarnation started after the killed one
// (powerLoss.next): only such a get may have been answered by the killed
// incarnation, and both re-checks place a get by it, so they agree on
// which side of the cut answered it. inWindow lets only such a get read a
// lost write (the excuse and the drops); preKillHistory keeps only such a
// get in the history before the cut, so a get that returned from next on
// is judged by the history after the cut alone, invoked there no earlier
// than next (answeredFrom; review #1906 r1 B1: kept in both, a get a
// replayed request had the next incarnation answer had to fit the state
// before the cut too).
//
// A get invoked before the cut and returning from next on was answered by
// that next incarnation (net/http resends a GET on a fresh connection,
// adapters/pebble/guest main.go /get), which lost no power before the dump.
// One the killed incarnation answered arrives before next under the pebble
// target's net and faults: a power loss cancels that incarnation's pending
// retransmits (host/node.go kill, dropPendingRetransmits), so its response
// arrives within MaxLat plus SlowLat (10 ms + 80 ms, host/config.go
// DefaultNet), and the restart comes at least 100 ms after the kill
// (host/faultkinds.go FKill, FPowerLoss); a kill -9 ends the incarnation
// the same way. A response at next's instant is the next incarnation's too
// (next is at least 100 ms after the end, past the 90 ms bound), so the tie
// is out: it reads no lost write (fail closed for the excuse), and it is
// judged once, after the cut.
func answeredBefore(get *kvOp, next int64) bool {
	return get.okAt < next
}

// answeredFrom returns the earliest instant the incarnation that answered o
// can have read for it: o's invoke, or for a get that completed ok from some
// power loss's next on (answeredBefore false) the latest such next, the
// answering incarnation's listen line at the earliest. The history after
// the cut invokes the get there, so it reads the state after that cut
// (review #1906 r1 B1, seed 12117 of TestReadBeforeSyncPreKillProperty: a
// get invoked before a power loss and answered by the next incarnation
// read c8-1 after an acked delete of it; at its own invoke the kit placed
// it before that delete, while preKillHistory left it out). A write is
// never moved: it is one POST, never replayed.
func answeredFrom(o *kvOp, kills []powerLoss) int64 {
	from := o.call
	if o.put || o.status != "ok" {
		return from
	}
	for i := range kills {
		if !answeredBefore(o, kills[i].next) && kills[i].next > from {
			from = kills[i].next
		}
	}
	return from
}

// observes reports whether g is a completed get that read put's value (the
// key absent for a delete) inside put's read-before-sync window (inWindow).
func observes(g, put *kvOp, kill, next int64) bool {
	return !g.put && g.status == "ok" && g.out == put.val && inWindow(g, put, kill, next)
}

// readInWindow reports whether some get observes the put (observes).
func readInWindow(ops map[string]*kvOp, order []string, put *kvOp, kill, next int64) bool {
	for _, id := range order {
		if observes(ops[id], put, kill, next) {
			return true
		}
	}
	return false
}

// syncedAfterRead reports whether put, lost at power loss p, was durable
// there all the same: some write acked by p's incarnation (its kv.ok at or
// before p.next: no later incarnation answered before it) was invoked at or
// after the return of a get that observes put. Pebble writes a batch's WAL
// record before it publishes it (pebble v2.1.7 commit.go:317-336, Commit:
// prepare, whose WAL write is under p.mu at 455-468, then publish), so put's record
// was in the WAL before that get read it; the later write reached the
// server after that read (every segment takes at least MinLat,
// host/tcp.go:81), and its Sync commit returned only once "any record
// written to the LogWriter to this point" was synced
// (record/log_writer.go:962-968; a WAL rotation in between closes and
// syncs put's WAL first, db.go:2818). The guest commits every write
// with pebble.Sync (adapters/pebble/guest main.go runServer; -bug nosync is
// the canary, whose losses stay violations). An ack at next's instant is
// the killed incarnation's (the next one cannot answer at its listen's
// instant), and a write invoked at the get's return instant comes after
// the read: both ties count, which keeps the violation.
func syncedAfterRead(ops map[string]*kvOp, order []string, put *kvOp, p *powerLoss) bool {
	read := int64(math.MaxInt64) // the earliest return of a get that observes put
	for _, id := range order {
		if g := ops[id]; observes(g, put, p.end, p.next) && g.okAt < read {
			read = g.okAt
		}
	}
	for _, id := range order {
		if a := ops[id]; a.put && a.status == "ok" && a.call >= read && a.okAt <= p.next {
			return true
		}
	}
	return false
}

// preKillHistory returns the kv events of the history before the power loss
// at kill, on the keys of the writes it excused (lost: their ids), for the
// pre-kill re-check (see the package comment). drop holds every op the
// excuse drops from the history after the cut; effects the dump's puts.
//
//   - A lost write is kept, its completion (kv.info, or none) replaced by a
//     kv.ok at the kill line: it took effect once, before the cut.
//   - A get that observes a lost write (observes) is kept whatever its
//     return time before next: the excuse claims it read the state before
//     the cut.
//   - Any other get on those keys invoked at or before the kill line is
//     kept with its value, unless drop holds it (it read a write an earlier
//     power loss lost: that state ended at that loss) or it completed ok
//     from next on (answeredBefore: the next incarnation answered it, so the
//     history after the cut alone judges it, as inWindow places it). A get
//     that returned after the kill line and before next must fit the state
//     before the cut too: a straddle or a tie refuses the excuse, never
//     grants it.
//   - Any other write on those keys is kept only if it was acked at or
//     before the kill line: it took effect before the cut, here and in the
//     history after the cut; or if it was recovered (recoveredBefore), kept
//     with its completion replaced by a kv.ok at the killed incarnation's
//     first line: it took effect before that incarnation served anything,
//     and no request is served between that line and the listen line
//     (seed 844682: c2-102, kv.info at n0.1's kill -9 and in the dump, read
//     in n0.2 before n0.2's power loss). Every other write is left out (fail closed,
//     review #901 r3 B1'): one an earlier power loss lost (it cannot explain
//     a read in a later incarnation), a kv.fail (it did not happen), and one
//     that straddles the cut (pending or kv.info with its effect in the
//     dump, or acked after the kill line), which the history after the cut
//     may apply after the restart, so it must not also explain a read
//     before the cut here.
//   - Ops invoked after the kill line are out.
//
// Ties are ordered: an event at time t is put at 2t for a completion and at
// 2t+1 for an invocation, so a return and a call at one instant keep their
// real-time order (every network segment takes at least MinLat,
// host/tcp.go:81), where the kit would take them as concurrent. An op
// invoked and completed at one instant keeps a zero-length interval. The kit
// reads only the events' times, so the out-of-order times are fine.
func preKillHistory(evs []checker.KitEvent, ops map[string]*kvOp, effects map[string]bool, lost []string, drop map[string]bool, p *powerLoss) []checker.KitEvent {
	kill := p.at
	keys := map[string]bool{}
	isLost := map[string]bool{}
	for _, id := range lost {
		keys[ops[id].key] = true
		isLost[id] = true
	}
	keep := func(id string) bool {
		o := ops[id]
		if o == nil || !keys[o.key] {
			return false
		}
		if isLost[id] {
			return true
		}
		if o.put {
			// Acked by the kill line, or recovered: before the cut in both re-checks.
			return o.status == "ok" && o.okAt <= kill || recoveredBefore(o, effects[id], p)
		}
		for _, w := range lost {
			if observes(o, ops[w], kill, p.next) {
				return true
			}
		}
		// A completed get answered from next on is the next incarnation's
		// read (answeredBefore): the history after the cut judges it.
		return !drop[id] && o.call <= kill && (o.status != "ok" || answeredBefore(o, p.next))
	}
	call := func(o *kvOp) int64 { return 2*o.call + 1 }
	var out []checker.KitEvent
	var recovered []string // the kept recovered writes' ids, in order
	for _, e := range evs {
		id := e.Get("id")
		if !strings.HasPrefix(e.Kind, "kv.") || !keep(id) {
			continue
		}
		o, at := ops[id], 2*int64(e.At)+1
		rec := !isLost[id] && recoveredBefore(o, effects[id], p)
		if e.Kind == "kv.inv" && rec {
			recovered = append(recovered, id)
		}
		if e.Kind != "kv.inv" {
			if isLost[id] || rec {
				continue // replaced at the first line, or at the kill line, below
			}
			at = max(2*int64(e.At), call(o))
		}
		e.At = time.Duration(at)
		out = append(out, e)
	}
	for _, id := range recovered {
		out = append(out, checker.KitEvent{At: time.Duration(max(2*p.first, call(ops[id]))), Kind: "kv.ok", Fields: map[string]string{"id": id}})
	}
	for _, id := range lost {
		out = append(out, checker.KitEvent{At: time.Duration(max(2*kill, call(ops[id]))), Kind: "kv.ok", Fields: map[string]string{"id": id}})
	}
	return out
}

// recoveredBefore reports whether put o, never acked (pending or kv.info),
// with its effect in the dump (durable), was invoked before p's
// incarnation's first line. An earlier incarnation served it (none serves
// in the downtime, and p's refused every request before its listen line),
// and its record survived, so p's incarnation replayed it from the WAL when
// it opened, before its listen line: it took effect before p's incarnation
// served any request, and before p's cut, so the pre-kill history completes
// it at p's first line (call < first, so after its own invoke; no request
// is served between the first line and the listen line, so no read can
// tell the two instants apart, and the earlier one refuses more: a get
// invoked before the listen line must see it too). A write invoked at or after that
// first line may straddle the cut (made durable, published only after the
// restart), so it is not recovered (review #901 r3 B1'). A kv.fail did not
// happen; an acked write is judged by its ack.
func recoveredBefore(o *kvOp, durable bool, p *powerLoss) bool {
	return o.put && durable && (o.status == "" || o.status == "info") && o.call < p.first
}

// lostWrites returns every write the final incarnation cannot apply: a put or
// delete never acked (pending or kv.info; not kv.fail, which did not happen),
// whose effect the dump does not find, and not invoked inside the final,
// never-killed incarnation (before live, powerLosses). Each maps to a power
// loss of the incarnation that served it (invoked at or after that
// incarnation's first listen line, powerLoss.listen, before its end,
// powerLoss.end: a write invoked at the end's instant reached the server
// only after it, MinLat later, host/tcp.go:81), or to nil when there is none: a write invoked before an
// incarnation listened (it was refused: seed 844682's deletes, refused
// between n0.2's spawn and its listen, were charged to n0.2's power loss
// before), one invoked in an incarnation that never listened, a write
// invoked in the downtime between an end (a
// kill, an exit) and the next incarnation's first line, even when a power
// loss of the process already down follows (review #901 r6 B6), or before
// the first incarnation's, which no incarnation served (powerLoss.first),
// or inside one a kill -9 ended and no power loss followed (review #901 r5
// B4). Such a write is gone after the cut, so it can take
// effect before it only. The excuse draws the writes it excuses from this set
// alone (those with a power loss), and the history after the cut leaves every
// write of it out, so neither re-check applies one after the cut. Leaving one
// out only refuses more: it has no ack, so the kit could place it after every
// other op.
func lostWrites(ops map[string]*kvOp, order []string, effects map[string]bool, kills []powerLoss, live int64) map[string]*powerLoss {
	lost := map[string]*powerLoss{}
	for _, id := range order {
		o := ops[id]
		if !o.put || o.status == "ok" || o.status == "fail" || effects[id] || o.call >= live {
			continue // a get, acked, failed, survived the dump, or invoked inside the final incarnation
		}
		lost[id] = nil
		for i := range kills {
			if o.call >= kills[i].listen && o.call < kills[i].end {
				lost[id] = &kills[i]
				break
			}
		}
	}
	return lost
}

// recoveredAt maps each durable, unacked write that some pre-kill re-check
// keeps as recovered (recoveredBefore, on a key that power loss excused) to
// the earliest first-line instant among those power losses. Pebble replays the
// WAL and flushes it during pebble.Open before Listen (pebble v2.1.7
// open.go:494-550, adapters/pebble/guest/main.go:328-337), so a write treated
// as recovered before p.first is durable and visible for every read and write
// from p.first onward.
func recoveredAt(ops map[string]*kvOp, order []string, effects map[string]bool, losses []*powerLoss, excused map[*powerLoss][]string) map[string]int64 {
	recAt := map[string]int64{}
	for _, p := range losses {
		keys := map[string]bool{}
		for _, id := range excused[p] {
			keys[ops[id].key] = true
		}
		for _, id := range order {
			o := ops[id]
			if !keys[o.key] || !recoveredBefore(o, effects[id], p) {
				continue
			}
			if prev, ok := recAt[id]; !ok || p.first < prev {
				recAt[id] = p.first
			}
		}
	}
	return recAt
}

// keptHistory builds the kv history after the cut: it leaves out the dropped
// ops and every other lost write (none can take effect after the restart,
// review #901 r4 B3, r5 B4), and completes every recovered write (recAt) with
// a kv.ok at recAt[id]-1 (matching preKillHistory's 2*p.first < 2*p.first+1
// ordering against ops invoked at p.first, since checker.KVLinearizable treats
// equal timestamps as concurrent). That prevents a recovered kv.info/pending
// write from floating to pendingRet in kept and applying after a post-recovery
// read while preKillHistory placed it before the cut. A get a later
// incarnation answered is invoked there no earlier than that incarnation's
// listen (answeredFrom), so it reads the state after the cut, as
// preKillHistory, which leaves it out, assumes.
//
// The two moves agree with preKillHistory on both sides of the cut and touch
// disjoint ops: recAt holds writes only, and answeredFrom moves gets only (a
// write is one POST, never replayed). For one power loss p, a write recovered
// there completes at p.first-1 at the latest and a get moved to p.next (a
// listen line after p.first) is invoked after that, so it reads the recovered
// write as preKillHistory has it before the cut.
func keptHistory(evs []checker.KitEvent, ops map[string]*kvOp, drop map[string]bool, lost map[string]*powerLoss, recAt map[string]int64, kills []powerLoss) []checker.KitEvent {
	var kept []checker.KitEvent
	seenInv := map[string]bool{}
	seenEnd := map[string]bool{}
	for _, e := range evs {
		id := e.Get("id")
		if strings.HasPrefix(e.Kind, "kv.") {
			if _, isLost := lost[id]; drop[id] || isLost {
				continue
			}
			if at, rec := recAt[id]; rec {
				if e.Kind == "kv.inv" {
					seenInv[id] = true
					kept = append(kept, e, checker.KitEvent{
						At:     time.Duration(at - 1),
						Kind:   "kv.ok",
						Fields: map[string]string{"id": id},
					})
					continue
				}
				if e.Kind == "kv.info" && seenInv[id] && !seenEnd[id] {
					seenEnd[id] = true
					continue // replaced by the kv.ok emitted with kv.inv above
				}
			}
			if o := ops[id]; e.Kind == "kv.inv" && o != nil {
				e.At = time.Duration(answeredFrom(o, kills))
			}
		}
		kept = append(kept, e)
	}
	return kept
}

// readBeforeSyncExcuse returns the warning that replaces the kit's
// kv-linearizability violations when the only non-linearizable part of the
// history is a read of a Sync put pebble's contract allows to lose (see the
// package comment), or "" when it is not: the violations then stand unchanged.
func readBeforeSyncExcuse(trace []byte, cfg Config) string {
	if cfg.Servers != 1 {
		return "" // a put's events do not say which server served it
	}
	kills, live := powerLosses(trace, cfg.Servers)
	if len(kills) == 0 {
		return ""
	}
	evs, _ := checker.ParseEvents(trace)
	effects := map[string]bool{} // the dump's journal entries: puts that survived
	for _, e := range evs {
		if e.Kind == "effect" && e.Get("scope") == "pebble" {
			effects[e.Get("id")] = true
		}
	}
	var order []string
	ops := map[string]*kvOp{}
	for _, e := range evs {
		if !strings.HasPrefix(e.Kind, "kv.") {
			continue
		}
		id := e.Get("id")
		if id == "" {
			continue
		}
		switch e.Kind {
		case "kv.inv":
			if ops[id] != nil {
				continue
			}
			op := e.Get("op")
			if op != "put" && op != "get" {
				continue
			}
			ops[id] = &kvOp{put: op == "put", key: e.Get("key"), val: e.Get("val"), call: int64(e.At)}
			order = append(order, id)
		case "kv.ok", "kv.info", "kv.fail":
			if o := ops[id]; o != nil && o.status == "" {
				o.status = strings.TrimPrefix(e.Kind, "kv.")
				o.out = e.Get("val")
				o.okAt = int64(e.At)
			}
		}
	}
	byVal := map[string]string{} // a value exactly one put writes -> that put's id
	for _, id := range order {
		if o := ops[id]; o.put && o.val != "" {
			if _, dup := byVal[o.val]; dup {
				byVal[o.val] = "" // two puts write it: no get's value names one put
			} else {
				byVal[o.val] = id
			}
		}
	}
	lost := lostWrites(ops, order, effects, kills, live)
	drop := map[string]bool{}          // the put and get op ids to drop from the history
	putEnd := map[string]int64{}       // a dropped put id -> its incarnation's end: the bound of its gets' window
	putKill := map[string]*powerLoss{} // a dropped put id -> the power loss that excused it
	var dels []string                  // the dropped deletes' ids, in order
	nputs, ngets := 0, 0               // nputs counts the deletes too (puts of the empty value)
	for _, id := range order {
		o, kill := ops[id], lost[id] // kill: the power loss of the write's server incarnation
		if kill == nil {
			continue // not lost
		}
		// The gets' window ends at the incarnation's end, not at a later power
		// loss of the process already down: a get invoked after the end was
		// not served before the cut (review #901 r6 B6).
		cut := kill.end
		if (o.val != "" && byVal[o.val] != id) || !readInWindow(ops, order, o, cut, kill.next) {
			continue // an ambiguous value (a delete never is: see the package comment), or never read
		}
		if syncedAfterRead(ops, order, o, kill) {
			continue // durable at the power loss: a later acked Sync write synced its record
		}
		drop[id] = true
		putEnd[id] = cut
		putKill[id] = kill
		nputs++
		if o.val == "" {
			dels = append(dels, id)
		}
	}
	if nputs == 0 {
		return ""
	}
	for _, id := range order {
		o := ops[id]
		if o.put || o.status != "ok" {
			continue
		}
		if o.out == "" {
			// A get that returned the key absent: dropped inside the window of
			// some dropped delete of its key.
			for _, did := range dels {
				if inWindow(o, ops[did], putEnd[did], putKill[did].next) {
					drop[id] = true
					ngets++
					break
				}
			}
			continue
		}
		pid := byVal[o.out] // the one put that wrote the get's value, "" = none or ambiguous
		if pid == "" || !drop[pid] {
			continue
		}
		p := ops[pid]
		if !inWindow(o, p, putEnd[pid], putKill[pid].next) {
			continue // another key's get, a return from before the put was invoked, or an invoke from after the cut
		}
		drop[id] = true // a get that read a dropped put's value inside its window, and no other put's
		ngets++
	}
	excused := map[*powerLoss][]string{} // a power loss -> the writes it excused, in order
	var losses []*powerLoss
	for _, id := range order {
		if p, ok := putKill[id]; ok {
			if excused[p] == nil {
				losses = append(losses, p)
			}
			excused[p] = append(excused[p], id)
		}
	}
	recAt := recoveredAt(ops, order, effects, losses, excused)
	// The history after the cut leaves out the dropped ops and every other
	// lost write (none can take effect after the restart, review #901 r4 B3,
	// r5 B4) and pins every recovered write (recAt) before p.first so kept and
	// preKillHistory agree on when it took effect.
	kept := keptHistory(evs, ops, drop, lost, recAt, kills)
	// Fail closed: only histories the re-checks prove linearizable (and decide,
	// no porcupine warning) excuse anything; otherwise the original violations
	// stand as the kit wrote them. The kept history is the one after the cut;
	// the history before each power loss keeps the writes it lost.
	if v, w, _, _ := checker.KVLinearizable(kept); len(v) > 0 || len(w) > 0 {
		return ""
	}
	for _, p := range losses {
		if v, w, _, _ := checker.KVLinearizable(preKillHistory(evs, ops, effects, excused[p], drop, p)); len(v) > 0 || len(w) > 0 {
			return ""
		}
	}
	return fmt.Sprintf("%s: %d pending put(s) and the %d get(s) that read them dropped from the kv history, which is then linearizable (pebble v2.1.7 commit.go:174-178: a Sync batch is readable once published, before its WAL sync returns)",
		readBeforeSyncReason, nputs, ngets)
}
