package check

import (
	"fmt"
	"strconv"
	"strings"

	"go.escoza.com/mangosim/host"
)

// ---- phantom deliveries and torn tails ----

// phantom is one received message body that no publish invoked.
type phantom struct {
	at   int64  // virtual time of the recv event, ns (0: at the run's start)
	when string // the same time as the trace prints it, seconds (never "": recvRE requires it)
	nid  string // nsqd's 16-byte message id, unquoted; its raw text when it does not parse (never "": recvRE requires a non-space field)
	body string // the received body, unquoted; its raw text when it does not parse ("": an empty body)
}

// pubIDs is the set of publish op ids the trace records as invoked (pub.inv).
func pubIDs(trace []byte) map[string]bool {
	ids := map[string]bool{}
	for _, m := range pubInvRE.FindAllSubmatch(trace, -1) {
		ids[string(m[1])] = true
	}
	return ids
}

// pubInvAt is each publish op id's first pub.inv time, ns. An id whose pub.inv
// line has no time prefix is absent, so no torn record continues it (fail
// closed).
func pubInvAt(trace []byte) map[string]int64 {
	inv := map[string]int64{}
	for _, m := range pubInvAtRE.FindAllSubmatch(trace, -1) {
		id, at := string(m[2]), secs(m[1])
		if first, ok := inv[id]; !ok || at < first {
			inv[id] = at
		}
	}
	return inv
}

// unquoted is a recv field as the guest meant it: mangosim.Event quotes a value
// that holds non-printable bytes (a torn record's zero fill), so a quoted one
// is unquoted, and one that does not parse keeps its raw text (which then
// holds no zero byte and matches no torn shape: fail closed).
func unquoted(v string) string {
	if s, err := strconv.Unquote(v); err == nil {
		return s
	}
	return v
}

// phantoms lists the recv events whose body no publish invoked, in trace
// order. The guest prints one recv event per distinct nsqd message id, while
// its end line's "other" counts every delivery of an unpublished body,
// redeliveries included; tornExcuse holds the two counts equal.
func phantoms(trace []byte) []phantom {
	pubd := pubIDs(trace)
	var out []phantom
	for _, m := range recvRE.FindAllSubmatch(trace, -1) {
		if v := unquoted(string(m[3])); !pubd[v] {
			out = append(out, phantom{at: secs(m[1]), when: string(m[1]), nid: unquoted(string(m[2])), body: v})
		}
	}
	return out
}

// recordLen is the bytes a go-diskqueue record of body takes in its file: the
// 4-byte size header, then nsq's message (timestamp 8, attempts 2, id 16) and
// the body.
func recordLen(body string) int64 { return int64(4 + 8 + 2 + 16 + len(body)) }

// tornRecord reports whether phantom ph is the delivery of a torn record that
// a power loss at time loss cut: the one record that a torn crash of the ext4
// profile cuts. That crash keeps whole pages of a queue file's in-flight
// appends and lets the file's size run past them over chunks that read as
// zeros (disk FS.tearGrain and fsProfile.sizeAhead; docs/grounding.md D3,
// "never data after a zero hole"). go-diskqueue reads a record as a 4-byte
// size and that many bytes, with no checksum, and nsq decodes those bytes as
// timestamp (8), attempts (2), id (16) and body. A record whose size header
// lies past the cut reads size 0, which go-diskqueue refuses ("invalid message
// read size"), so no delivery comes of it; the one record that straddles the
// cut keeps its size header, so its body keeps the length of the publish it
// replaced. The accepted shape, as a grammar over the delivery's id and body:
//
//	id body = K Z          K: the bytes before the cut, with no zero byte in them
//	                       Z: one or more zero bytes, and nothing after them
//	len(body) = len(P)     for a publish id P whose first pub.inv is strictly
//	                       before loss (the record was in flight at the loss)
//	body = B Z'            B: a prefix of that same P (empty when the cut is in
//	                       the id or before it)
//	inTail(P)              P's record can lie in the file's unsynced tail
//	                       (caveats.inTail, which tornBy passes in)
//
// Seed 10808: the body "c0" plus 3 zeros under the intact id
// 1714a60e09001000, where c0-74 has 5 bytes, was invoked at 7.233253312s,
// before the loss at 7.438734774s, and had no pub.ok before it. Anything else
// (a byte after the zeros, zeros inside the kept bytes, a body longer or
// shorter than every id invoked before the loss that it continues, or only
// such ids whose record lies before the tail) is not. tornRecord judges the
// shape and the position only: tornBy also bounds nsqd's id K in time
// (oldID), which a torn id, with zeros in it, does not pass.
func tornRecord(ph phantom, inv map[string]int64, loss int64, inTail func(id string) bool) bool {
	rec := ph.nid + ph.body
	k := strings.TrimRight(rec, "\x00")
	if len(k) == len(rec) || strings.IndexByte(k, 0) >= 0 {
		return false // no zero fill, or zeros before the kept bytes end: not one cut
	}
	b := strings.TrimRight(ph.body, "\x00")
	for id, at := range inv {
		if at < loss && len(id) == len(ph.body) && strings.HasPrefix(id, b) && inTail(id) {
			return true
		}
	}
	return false
}

// inTail reports whether publish id's record can lie in the unsynced tail of
// a topic queue file that the power loss at loss cut, where tail is that
// tail's length S - W: the file's size S past the write position W that the
// restart's metadata recorded. A record can be torn only if it lies in
// [W, S]: go-diskqueue syncs the file before its metadata records W, so
// nothing before W was torn.
//
// Records are appended in write order. A publish Q's record lies after id's
// record in two cases. On id's own connection, Q is a later op (a higher
// seq, laterOnConn): the guest invokes seq+1 only after seq's Publish
// returned, so by program order alone Q's record was written after id's,
// whatever the times say (the guest often invokes seq+1 at the very instant
// of seq's pub.ok). On another connection, Q's pub.inv is at or after id's
// pub.ok. That order rests on the network's latency floor: targets/nsq runs with
// the host's default MinLat of 1 ms (host.DefaultNet; adapters/nsq sets no
// Net config, and TestNetFloorUnderTheChecker in targets/nsq pins it). nsqd
// writes id's record before it sends id's ok, which reaches the client at
// least MinLat later, and Q's request reaches nsqd at least MinLat after Q's
// pub.inv, so pub.inv(Q) >= pub.ok(id) puts Q's write 2 MinLat after id's.
// Only acked Qs are known to have been written before the loss. after(id) is
// the publishes Q, Q != id, with a pub.ok strictly before the loss, that are
// later ops of id's connection or were invoked at or after id's pub.ok. If
// id has no pub.ok before the loss,
// after(id) is empty (its record may be the last one written). Then
//
//	inTail(id)  iff  recordLen(id) + sum(recordLen(Q) for Q in after(id)) <= S - W
//
// Every Q counted was surely written after id and before the loss, so this is
// a lower bound on the bytes after id: it can only refuse a record that is
// surely before W. It never needs the file's real layout. Two cases refuse a
// record that may have been torn, which fails closed: a crash that kept the
// file's size short of an acked Q's record, and a Q that went to a later file
// (go-diskqueue syncs a file when it moves to the next, so id was not torn
// then either). What the bound leaves out errs toward excusing: a Q acked
// at or after the loss's instant, and a Q whose pub.inv line has no time prefix
// (absent from inv; real traces always carry the prefix). The times are first
// pub.inv (inv, pubInvAt) and last pub.ok (okAt).
func (p *caveats) inTail(id string, inv map[string]int64, loss, tail int64) bool {
	n := recordLen(id)
	if ok, acked := p.okAt[id]; acked && ok < loss {
		for _, q := range p.writtenAfter(id, inv, loss) {
			n += recordLen(q)
		}
	}
	return n <= tail
}

// writtenAfter is inTail's after(id) up to t: the publishes Q, Q != id, with
// a pub.ok strictly before t, whose records were surely written after id's
// because Q is a later op of id's connection (laterOnConn) or its first
// pub.inv (inv) is at or after id's pub.ok (the network's latency floor, see
// inTail). It is empty when id has no pub.ok. The order is unspecified.
func (p *caveats) writtenAfter(id string, inv map[string]int64, t int64) []string {
	if _, acked := p.okAt[id]; !acked {
		return nil
	}
	var qs []string
	for q := range inv {
		if qok, qacked := p.okAt[q]; qacked && qok < t && p.writesAfter(id, q, inv) {
			qs = append(qs, q)
		}
	}
	return qs
}

// writesAfter reports whether publish q's record was surely written after
// publish id's (inTail's order): q != id, id has a pub.ok, and q is a later
// op of id's connection (laterOnConn) or its first pub.inv (inv) is at or
// after id's pub.ok. False when either is unknown.
func (p *caveats) writesAfter(id, q string, inv map[string]int64) bool {
	ok, acked := p.okAt[id]
	if q == id || !acked {
		return false
	}
	at, invoked := inv[q]
	return (invoked && at >= ok) || laterOnConn(id, q)
}

// laterOnConn reports whether publish q is a later op than id on id's own
// connection: both are guest op ids (opRE) with the same connection text, and
// q's seq is greater. Any other pair (an id of another shape, or a seq that
// does not parse) is not, so after() does not count it by this rule.
func laterOnConn(id, q string) bool {
	a, b := opRE.FindStringSubmatch(id), opRE.FindStringSubmatch(q)
	if a == nil || b == nil || a[1] != b[1] {
		return false
	}
	x, errA := strconv.Atoi(a[2])
	y, errB := strconv.Atoi(b[2])
	return errA == nil && errB == nil && y > x
}

// delivery is one recv event whose body a publish invoked: an intact message.
type delivery struct {
	nid  string // nsqd's message id, unquoted; its raw text when it does not parse (never "": recvRE requires a non-space field)
	body string // the guest's op id (never "": pubInvRE requires a non-space id)
}

// intact lists the recv events whose body a publish invoked, in trace order.
func intact(trace []byte) []delivery {
	pubd := pubIDs(trace)
	var out []delivery
	for _, m := range recvRE.FindAllSubmatch(trace, -1) {
		if v := unquoted(string(m[3])); pubd[v] {
			out = append(out, delivery{nid: unquoted(string(m[2])), body: v})
		}
	}
	return out
}

// guid parses nsqd id nid, which nsqd's guid factory writes as the 16 hex
// digits of ms<<22 | node<<12 | seq: the id's value and its ms field, or
// ok false when nid is not 16 hex digits.
func guid(nid string) (v, ms uint64, ok bool) {
	if len(nid) != 16 {
		return 0, 0, false
	}
	v, err := strconv.ParseUint(nid, 16, 64)
	if err != nil {
		return 0, 0, false
	}
	return v, v >> 22, true
}

// oldID reports whether nsqd id nid can have been assigned by the incarnation
// that the power loss at loss killed, and by no later one. nsqd's guid
// factory (nsqd/guid.go) takes the ms field from the realtime clock,
// UnixNano >> 20 (units of 2^20 ns, about 1.05 ms, not milliseconds), and
// refuses to go back (ErrTimeBackwards), so within one incarnation the field
// never goes back. Across a restart it can: the sweep's mix steps the clock
// (clock=1). tornBy refuses when the server's clock was stepped at or after
// the loss (steppedSince; the host keeps a step's offset per node, across
// restarts), so every later incarnation shares one offset and its ms field
// follows virtual time; a step before the loss shifts the lost incarnation
// and the later ones alike.
//
// The bound set B is the intact deliveries in got whose body's last pub.ok
// (okAt) is strictly after loss. With one server the lost incarnation is dead
// after loss and acked none of them, so later incarnations wrote them all (an
// ok that the lost one sent before loss and that arrives after it only adds a
// member, which can only lower the bound: fail closed). m is the least ms
// field in B, and T the latest pub.ok among the members of field m. The id is
// old only if all four hold:
//
//	(a) nid is 16 hex digits (guid), and so is every id in got
//	(b) nid's value differs from every id in got (an equal id is the intact
//	    record itself, which a later incarnation may have written)
//	(c) B is not empty, and ms(nid) < m
//	(d) every publish whose first pub.inv (inv) is strictly before T and that
//	    has no pub.ok strictly before loss is the body of a member of B
//
// (c): with no clock step since the loss, the ms field of every incarnation
// from the loss on follows virtual time, so a later incarnation that wrote
// nid's record wrote it before the member of field m that was acked at T,
// which was written before its ok left nsqd. (d): that record's op then
// reached nsqd before T; by inTail's latency premise (MinLat > 0) it was
// invoked strictly before T, and it was not acked before the loss (the guest
// never sends an acked publish again). (d) asks that every such op was
// written intact by a later incarnation and acked. That includes P, the
// publish whose record the loss tore (tornRecord): a later incarnation may
// have written its retry too, so a P never acked and delivered intact after
// the loss refuses (fail closed; exempting P would let a second loss's cut
// of that retry pass as this loss's). What (d) leaves open: an
// op that a later incarnation wrote twice before T (its first ok lost, then
// retried and acked), one copy torn. The guest logs one pub.inv per op and
// none per attempt (guest/main.go loop), but a retry needs a failed attempt,
// and quietWindow refuses when the trace shows anything that can fail one
// between the restart and T plus the network's bound (tornBy asks it with
// the T that oldID returns). A publish whose pub.inv line has no time prefix is absent from inv and
// not asked about, which errs toward excusing; real traces always carry the
// prefix. Ids are parsed and compared as numbers, never as text; an id in got
// that does not parse refuses, and so does an empty B: fail closed. A torn id
// (zeros among its 16 digits) refuses at (a), even when every value its kept
// digits allow lies below m.
//
// oldID returns T, and ok true when the id is old (0 and false when not).
func oldID(nid string, got []delivery, inv, okAt map[string]int64, loss int64) (int64, bool) {
	x, ms, ok := guid(nid)
	if !ok {
		return 0, false
	}
	bounded, m, last := false, uint64(0), int64(0)
	inB := map[string]bool{}
	for _, d := range got {
		y, yms, ok := guid(d.nid)
		if !ok || y == x {
			return 0, false
		}
		at, acked := okAt[d.body]
		if !acked || at <= loss {
			continue
		}
		inB[d.body] = true
		switch {
		case !bounded || yms < m:
			bounded, m, last = true, yms, at
		case yms == m && at > last:
			last = at
		}
	}
	if !bounded || ms >= m {
		return 0, false
	}
	for q, at := range inv {
		if qok, acked := okAt[q]; at < last && !(acked && qok < loss) && !inB[q] {
			return 0, false
		}
	}
	return last, true
}

// steppedSince reports whether the host stepped server node's clocks at or
// after time at: oldID's ms bound then no longer holds across the restart.
func (p *caveats) steppedSince(node int, at int64) bool {
	for _, s := range p.steps {
		if s.node == node && s.at >= at {
			return true
		}
	}
	return false
}

// netBound is the latest a TCP segment of a run on network c arrives after it
// was sent, ns, with ok false when c gives it no finite bound or no latency
// floor (then quietWindow, and so the torn-phantom excuse, refuses). In
// host/sim.go a data segment's latency is drawn once (latencyOp: MinLat plus
// U[0, MaxLat-MinLat), plus SlowLat when the SlowProb draw hits, plus one RTO
// when the DropProb draw hits), with no second drop of the same segment; send
// and sendFIN keep TCP's order by delaying a segment to the one before it
// (lastAt), which was itself sent earlier and arrives within the same bound;
// sendRST arrives after MinLat or with the segment before it. So
//
//	bound = max(MinLat, MaxLat) + SlowLat (if SlowProb > 0) + RTO (if DropProb > 0)
//
// A partition holds a segment until it heals (latencyOp's cut, or
// PartitionDrops' resend chain), which the excuse does not bound: any
// partition in c refuses. MinLat > 0 is inTail's and oldID's own premise
// (the zero NetConfig refuses). A lost segment (LossProb) or a reset fault
// (ResetProb) is traced (LOST, RESET fault) and refused by quietWindow, not
// here.
func netBound(c host.NetConfig) (int64, bool) {
	if c.MinLat <= 0 || c.MaxLat < 0 || c.SlowLat < 0 || c.RTO < 0 ||
		len(c.Partitions) > 0 || c.RandPartitions > 0 || c.PartitionDrops {
		return 0, false
	}
	b := int64(max(c.MinLat, c.MaxLat))
	if c.SlowProb > 0 {
		b += int64(c.SlowLat)
	}
	if c.DropProb > 0 {
		b += int64(c.RTO)
	}
	return b, true
}

// quietWindow reports whether the trace shows nothing that can have failed a
// publish attempt taken by a later incarnation of k's node before last (the
// T that oldID returned for k), so that no publish whose id is below m was
// written twice by a later incarnation with one copy torn (oldID's residual).
// It asks about the window W = (S, last + bound]:
//
//	S             the first spawn of k's node at or after k: the restart,
//	              incarnation i+1, which logged skip line s, so S is at or
//	              before s (no such spawn refuses: fail closed). With one
//	              server nothing writes the server's files between k and S
//	              (L's own teardown, the RST and FIN of its connections, is
//	              before S), and an attempt reaches i+1 only after it
//	              listens, at least MinLat after S, so a line at S fails
//	              none: W is open on the left.
//	last + bound  an attempt whose id is below m was assigned before the
//	              member of field m acked at last; its ok left nsqd no later
//	              than that member's write (go-diskqueue's ioLoop answers
//	              each write before it takes the next) and arrived within
//	              bound (netBound), so whatever stopped it is logged at or
//	              before last + bound: W is closed on the right.
//
// When S is after last + bound, W is empty: no later incarnation ran before
// last, so none assigned an id below m (its ms field follows virtual time
// from S on, steppedSince), and nothing is asked. In W every host line
// (hostLineRE) refuses but the quiet forms (quietNetRE, quietNodeRE): a
// KILL of any node, plain or power loss ("n0.2  KILL", "n0.2  KILL (power
// loss)") — a power loss of an already-down process ("KILL (power loss,
// process down)") is quiet, see quietNodeRE — an exit or a spawn
// ("n0.2  exit 137", "n0.3  spawn"), every disk
// fault or crash line ("n0.2  disk: EIO write ...", "disk: ENOSPC ...",
// "disk: fsync ino=N LOST", "disk crash: ..."), every net line of a
// connection but a delivery or a SYN arrival ("conn=3 RST to n1.0",
// "conn=3 FIN to n0.2", "conn=3 LOST ...", "conn=3 RESET fault",
// "conn=3 data after close: RST to ..."), a segment held by a partition,
// every sim line, and a line of any form the quiet list does not name. What
// is still assumed: every failure of a publish attempt leaves a host line
// (host/sim.go traces each kill, exit, RST, FIN, LOST and RESET fault; disk
// traces each injected fault, disk.FaultTraceFormats), and the client's read
// timeout (3 s) is longer than bound, so it does not fire on a live
// connection whose ok is on its way.
func (p *caveats) quietWindow(k kill, s skip, last int64) bool {
	if !p.bounded {
		return false
	}
	from := int64(-1)
	for _, sp := range p.spawns {
		if sp.node == k.node && sp.at >= k.at {
			from = sp.at
			break
		}
	}
	if from < 0 || from > s.at {
		return false
	}
	for _, at := range p.loud {
		if at > from && at <= last+p.bound {
			return false
		}
	}
	return true
}

// tornBy names the power loss behind the phantom recv ph, or "", and returns
// that loss's index in p.kills. Every quantity the excuse matches is bound to
// that one loss L (node n, incarnation i, time t):
//
//	L       a power loss, not a plain kill, of a server node, not yet used
//	        (one cut per crash: a loss that covers one phantom covers no other)
//	P       the publish the record replaced: first invoked strictly before t
//	        (tornRecord)
//	skip    n's restart: node n, incarnation i+1, the topic queue, strictly
//	        after t and strictly before the recv
//	offset  P's record can lie past the skip's write position W in the file
//	        of size S: inTail(P), with the publishes acked before t that were
//	        written after P counted in front of the file's end
//	recv    strictly before the consume decision (and after the skip, so
//	        after t)
//	K       nsqd's id of the record: one the lost incarnation can have
//	        assigned (oldID over got, the run's intact deliveries), so not
//	        an intact delivery's id, below the ms field of every delivery
//	        acked after t, with every publish that a later incarnation may
//	        have written first acked and delivered intact, and no step of
//	        n's clock at or after t (steppedSince)
//	quiet   nothing that can fail a publish attempt between n's restart
//	        and oldID's T plus the network's bound (quietWindow)
//
// The torn record that power loss left in the topic queue's file is what the
// restarted queue then delivered, so every leg is bound: a plain kill or
// another node's loss tore nothing, a publish first invoked after the loss
// was not in its file, a skip line of another queue, node or incarnation
// observed another file, a record with more bytes written after it than the
// unsynced tail holds lay before W, an id that a restarted incarnation
// assigned is not the lost one's record, and a recv at or after the decision
// is outside the window the run's verdict rests on.
func (p *caveats) tornBy(ph phantom, inv map[string]int64, got []delivery, used map[int]bool) (int, string) {
	if !p.hasDecide || ph.at >= p.decide {
		return -1, ""
	}
	for i, k := range p.kills {
		if !k.power || used[i] || p.steppedSince(k.node, k.at) {
			continue
		}
		last, old := oldID(ph.nid, got, inv, p.okAt, k.at)
		if !old {
			continue
		}
		for _, s := range p.skips {
			if s.node != k.node || s.inc != k.inc+1 || s.queue != topicQueue || s.at <= k.at || s.at >= ph.at || !p.quietWindow(k, s, last) {
				continue
			}
			fits := func(id string) bool { return p.inTail(id, inv, k.at, s.size-s.pos) }
			if tornRecord(ph, inv, k.at, fits) {
				return i, fmt.Sprintf("n%d's power loss at %ss cut the topic queue's last record (the ext4 crash profile kept its size over zeros); its restart n%d.%d skipped to a new file at %ss, and the torn record was delivered at %ss, before the consume decision", k.node, k.when, k.node, s.inc, s.when, ph.when)
			}
		}
	}
	return -1, ""
}
