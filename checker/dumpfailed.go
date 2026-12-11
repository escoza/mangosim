package checker

import (
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/trace"
)

// noAckedPutID is the id of the harness ack a client emits when it ends with
// no acked write (the guests' "acked == 0"), so that such a run never passes.
const noAckedPutID = "no-acked-put"

// ackedWrites counts the events that confirm a client write: an ack outside
// HarnessScope, a kv.ok whose kv.inv was not a get (a put, an op the kit does
// not know, or no kv.inv at all), and any other "<kind>.ok" (nsq's pub.ok). It
// allowlists what is not a write (a get's kv.ok, kinds without the .ok
// suffix), so an acked kind it does not know counts as a write.
func ackedWrites(evs []KitEvent) int {
	op := map[string]string{} // kv.inv id -> its op, the first invocation's
	n := 0
	for _, e := range evs {
		switch {
		case e.Kind == "kv.inv":
			if _, ok := op[e.Get("id")]; !ok {
				op[e.Get("id")] = e.Get("op")
			}
		case e.Kind == "kv.ok":
			if o, ok := op[e.Get("id")]; !ok || o != "get" {
				n++
			}
		case strings.HasSuffix(e.Kind, ".ok"):
			n++
		case e.Kind == "ack" && e.Get("scope") != HarnessScope:
			n++
		}
	}
	return n
}

// dumpNeverRanUnacked reports whether the run's final dump never ran (a
// HarnessScope "dump-failed" ack) while no write was acked (ackedWrites is 0).
// With no acked write no acked write can be missing, so the run is
// inconclusive, not ack-without-effect. first is the first "dump-failed" ack,
// for the warning.
func dumpNeverRanUnacked(evs []KitEvent) (first KitEvent, ok bool) {
	first, failed := dumpFailedAck(evs)
	acked := ackedWrites(evs)
	return first, failed && acked == 0
}

// dumpFailedAck is the first HarnessScope "dump-failed" ack of the events.
func dumpFailedAck(evs []KitEvent) (KitEvent, bool) {
	for _, e := range evs {
		if e.Kind == "ack" && e.Get("scope") == HarnessScope && e.Get("id") == dumpFailedID {
			return e, true
		}
	}
	return KitEvent{}, false
}

// dumpExcuseBlocker is why the trace does not show the dump-failed excuse's
// premise, that every server was down when the dump failed, or "" when it
// does: the first exit line unbackedExit rejects, else the first server
// serverNotDown rejects. With no dump-failed ack there is no client to
// place, and the excuse does not apply.
func dumpExcuseBlocker(trace []byte, evs []KitEvent) string {
	if line := unbackedExit(trace); line != "" {
		return line
	}
	dump, ok := dumpFailedAck(evs)
	if !ok {
		return "no dump-failed ack"
	}
	return serverNotDown(trace, dump)
}

// hostKill reports whether text is a host node-kill line that ends the
// incarnation with an `exit 137` at the same instant (host/sim.go kill and
// dieKilled). A deferred kill (a trace.KillDeferred line) ends it later, at
// its trace.KillAfter line, and a power loss of a node that is down ("KILL
// (power loss, process down)") ends nothing. The 137 a guest exits with on
// its own, and the one the host writes for a node still up at the run's
// stop, have none of these lines.
func hostKill(text string) bool {
	return text == "KILL" || text == "KILL (power loss)" || trace.IsKillAfter(text)
}

// serverUpLine is the ready-to-serve line prefix of the kit guests that
// print one once their store is open and they listen: nutsdb's and rosedb's
// "| SERVER up sync true seg 65536", badger's "| SERVER up sync true
// memtable ...", pebble's and bbolt's "| SERVER up nosync false"
// (adapters/*/guest/main.go). Not every guest prints it: nsq's prints
// none, since its "| SERVER stopped ..." line comes only after nsqd.Main
// returns, with the listeners closed, so an nsq trace has no ready line
// (serverNotDown falls back for a node with none). Pebble's "| SERVER
// errtext ...", "| SERVER open begin" and "| SERVER open done" come before
// its ready line, while the store is still opening: not up.
const serverUpLine = "| SERVER up "

// serverNotDown is the first server ("n0.1", or "n0" for a server with no
// incarnation that counts by then) that the trace does not show down at the
// dump failure's instant, or "" when it shows every one down then. dump is
// the dump-failed ack. Its node is the scenario's one client, whose node id
// is the number of servers (Check), so the servers are nodes 0 to client-1
// and, failing closed, every other node on a trace line (lastIncarnations).
//
// A server node with a serverUpLine on some line of the trace is judged at
// the ack: its state is that of its latest incarnation that was up or had
// exited by then (the shape of #1904's pebble rule), up from its
// serverUpLine at or before the ack's instant, stopped from its last exit
// line strictly before it. A later incarnation that was only spawned (no
// ready line yet) does not replace an earlier one's exit, and nothing an
// incarnation does after the ack (a restart, a stop, a ready line) counts.
//
// A server node with no serverUpLine on any line (a guest that prints none
// while it serves, as nsq's) cannot be told spawned from up, so it fails
// closed to the last-incarnation reading: its state is its highest
// incarnation on any trace line, at any time, which is down only when that
// incarnation's last exit line comes strictly before the ack. A restart
// that serves, before or after the ack, keeps the violation.
//
// Ties keep the violation (fail closed): an exit at the ack's own instant is
// not down, since the client had not seen it when its dump failed, and a
// ready line at that instant is up. Down is an `exit 1`, which is backed
// because dumpExcuseBlocker runs unbackedExit first (legs.backedAt at its
// instant: restartBacked's FATAL and injected disk error), or an `exit 137`
// with a hostKill line of the same incarnation at its instant. No state by
// the ack (no line, a first incarnation still starting or hung in its
// open), up at the ack (a hang), an `exit 0`, a 137 with no host kill and
// any other status keep the server up.
func serverNotDown(trace []byte, dump KitEvent) string {
	client := dump.Node
	last := lastIncarnations(trace)
	type state struct {
		inc    int    // the incarnation whose line set this state
		at     string // the exit line's instant (trace time text); "" when up
		status string // the text after "exit "; "" when up
	}
	now := map[int]state{}               // node -> its state at the ack; absent = never up or exited by then
	exit := map[string]state{}           // node.incarnation -> its last exit line, at any time
	ready := map[int]bool{}              // nodes with a serverUpLine on any line
	kill := map[string]map[string]bool{} // node.incarnation -> instants of a hostKill line
	for _, m := range lineRE.FindAllStringSubmatch(string(trace), -1) {
		who, at, text := "n"+m[2]+"."+m[3], m[1], m[4]
		node, _ := strconv.Atoi(m[2])
		if hostKill(text) {
			if kill[who] == nil {
				kill[who] = map[string]bool{}
			}
			kill[who][at] = true
		}
		up := strings.HasPrefix(text, serverUpLine)
		if up {
			ready[node] = true
		}
		status, exited := strings.CutPrefix(text, "exit ")
		if exited {
			exit[who] = state{at: at, status: status}
		}
		t, ok := traceTime(at)
		var s state
		switch {
		case !ok: // past time.Duration's range: after every ack
			continue
		case exited && t < dump.At: // strictly: an exit at the ack's instant is not down
			s = state{at: at, status: status}
		case up && t <= dump.At: // a ready line at the ack's instant is up
		default:
			continue
		}
		s.inc, _ = strconv.Atoi(m[3])
		if cur, seen := now[node]; !seen || s.inc >= cur.inc {
			now[node] = s
		}
	}
	servers := map[int]bool{}
	for n := 0; n < client; n++ {
		servers[n] = true
	}
	for n := range last {
		if n != client {
			servers[n] = true
		}
	}
	for _, n := range slices.Sorted(maps.Keys(servers)) {
		s, ok := now[n]
		if !ready[n] { // no ready line: the last incarnation, down by an exit strictly before the ack
			var inc int
			inc, ok = last[n]
			s = state{inc: inc}
			e := exit["n"+strconv.Itoa(n)+"."+strconv.Itoa(inc)]
			if t, in := traceTime(e.at); in && t < dump.At {
				s.at, s.status = e.at, e.status
			}
		}
		if !ok {
			return "n" + strconv.Itoa(n)
		}
		who := "n" + strconv.Itoa(n) + "." + strconv.Itoa(s.inc)
		switch {
		case s.status == "1": // backed: unbackedExit holds it to legs.backedAt
			continue
		case s.status == "137" && kill[who][s.at]:
			continue
		}
		return who
	}
	return ""
}

// traceTime is a trace line's time text ("19.900000000", lineRE's
// seconds.nanoseconds) as a virtual time, read as ParseEvents reads an
// event's. ok is false for text of another form ("" for an incarnation
// with no exit line) and for a time past time.Duration's range.
func traceTime(s string) (at time.Duration, ok bool) {
	sec, ns, found := strings.Cut(s, ".")
	if !found || len(ns) != 9 {
		return 0, false
	}
	n, err1 := strconv.ParseInt(sec, 10, 64)
	f, err2 := strconv.ParseInt(ns, 10, 64)
	if err1 != nil || err2 != nil || n > (math.MaxInt64-f)/int64(time.Second) {
		return 0, false
	}
	return time.Duration(n)*time.Second + time.Duration(f), true
}

// exitLineRE is a host exit line the host writes ("exit %d"): time,
// node.incarnation, status.
var exitLineRE = regexp.MustCompile(`^(\d+\.\d{9})\s+n(\d+)\.(\d+)\s+exit (\d+)$`)

// unbackedExit is the first exit line of the trace that the dump-failed
// excuse cannot stand next to, or "" when there is none. Status 0 (a clean
// end) and 137 (the host's kill) pass. Any other status passes only when
// restartBacked's legs back that exit: an `exit 1` and a FATAL or FAILSTOP line
// of the same incarnation at the exit's instant, and an injected disk error of
// that incarnation at that instant or within restartDiskWindow before it, the
// earlier one only when the FATAL names an injected errno or is a FAILSTOP
// (legs.backedAt), the nutsdb startup-EIO shape. An unbacked exit (badger's
// half-created file, an exit with no FATAL) is a server that stopped on its
// own, so the dump it stopped is the adapter's restart failure, not a run
// with nothing to check. An exit line exitLineRE does not take (a host line
// whose first word starts with "exit", within the first three fields and
// before any "|") counts as unbacked, so the excuse fails closed.
func unbackedExit(trace []byte) string {
	var by map[string]*legs // startupLegs, built at the first non-zero exit
	for _, line := range strings.Split(string(trace), "\n") {
		if !isExitLine(line) {
			continue
		}
		m := exitLineRE.FindStringSubmatch(line)
		if m == nil {
			return line
		}
		if m[4] == "0" || m[4] == "137" {
			continue
		}
		if by == nil {
			by = startupLegs(trace)
		}
		if m[4] != "1" || !by["n"+m[2]+"."+m[3]].backedAt(m[1]) {
			return line
		}
	}
	return ""
}

// isExitLine reports whether a host field among the line's first three,
// before any "|" (the guest's text), starts with "exit": trace.IsExitLine,
// the one definition the adapters' exit readers share.
func isExitLine(line string) bool { return trace.IsExitLine(line) }
