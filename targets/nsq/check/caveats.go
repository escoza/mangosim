package check

import (
	"fmt"
	"strconv"
	"strings"
)

// ---- the documented caveats ----

// caveats judges losses against the server kills, metadata read errors,
// data-file read errors and restart skip lines of one trace, all within one
// window: after the lost message's pub.ok and before the client's consume
// decision. Whatever happens after the decision cannot have caused a loss
// that the consume saw, and a trace without a decision line has no window
// and excuses nothing.
type caveats struct {
	okAt       map[string]int64         // op id -> virtual time of its pub.ok, ns
	inv        map[string]int64         // op id -> virtual time of its first pub.inv, ns (pubInvAt)
	kills      []kill                   // server kills in trace order
	meta       []metaErr                // server metadata IO errors in trace order
	reads      []readErr                // server data-file read errors in trace order (readErrs)
	syncs      []syncLoss               // topic data-file fsync failures a power loss and a zero-size read followed, in trace order (syncLosses)
	syncUsed   map[int]int              // zero-size read line offset (syncLoss.zeroOff) -> losses syncLost has excused on it: the budget its events share (at most their k)
	skips      []skip                   // server restart skip lines in trace order
	writes     map[writeKey][]writeFile // each queue's write-file timeline per node, in time order (timeline, writeFileAt)
	jumps      map[writeKey][]writeMark // each queue's jump lines per node, in trace order (fileID)
	servers    int                      // number of server nodes the config names (wentIntoFile needs the one server)
	steps      []clockStep              // server clock steps in trace order
	spawns     []spawn                  // server process starts in trace order
	loud       []int64                  // times of the host lines quietWindow does not allow (any node, the network), in trace order
	bound      int64                    // netBound of the run's network, ns (tornExcuse sets it)
	bounded    bool                     // the run's network has a finite bound (tornExcuse sets it)
	decide     int64                    // time of the consume decision line, ns
	hasDecide  bool                     // the trace has a decision line
	created    int64                    // time the server created the channel, ns
	hasCreated bool                     // the trace has a channel-creation line
}

func newCaveats(trace []byte, servers int) *caveats {
	p := &caveats{okAt: map[string]int64{}, inv: pubInvAt(trace), syncUsed: map[int]int{}, writes: map[writeKey][]writeFile{}, jumps: map[writeKey][]writeMark{}, servers: servers}
	depth := tailDepths(trace)
	p.reads = readErrs(trace, servers, depth)
	server := func(b []byte) (int, bool) { return serverNode(b, servers) }
	for _, m := range pubOKAtRE.FindAllSubmatch(trace, -1) {
		p.okAt[string(m[2])] = secs(m[1])
	}
	if m := dumpDecideRE.FindSubmatch(trace); m != nil {
		p.decide, p.hasDecide = secs(m[1]), true
	}
	for _, m := range newChanRE.FindAllSubmatch(trace, -1) {
		if _, ok := server(m[2]); ok {
			p.created, p.hasCreated = secs(m[1]), true
			break
		}
	}
	for _, m := range killRE.FindAllSubmatch(trace, -1) {
		if node, ok := server(m[2]); ok {
			inc, _ := strconv.Atoi(string(m[3]))
			p.kills = append(p.kills, kill{secs(m[1]), string(m[1]), node, inc, strings.HasPrefix(string(m[4]), " (power loss"), strings.HasSuffix(string(m[4]), ", process down)")})
		}
	}
	p.syncs = syncLosses(trace, servers, p.kills, depth)
	for _, m := range metaEIORE.FindAllSubmatch(trace, -1) {
		if node, ok := server(m[2]); ok {
			p.meta = append(p.meta, metaErr{secs(m[1]), string(m[1]), node, string(m[3])})
		}
	}
	for _, m := range clockStepRE.FindAllSubmatch(trace, -1) {
		if node, ok := server(m[2]); ok {
			p.steps = append(p.steps, clockStep{secs(m[1]), node})
		}
	}
	for _, m := range spawnRE.FindAllSubmatch(trace, -1) {
		if node, ok := server(m[2]); ok {
			p.spawns = append(p.spawns, spawn{secs(m[1]), node})
		}
	}
	for _, m := range hostLineRE.FindAllSubmatch(trace, -1) {
		quiet := quietNodeRE
		if string(m[2]) == "net" {
			quiet = quietNetRE
		}
		if string(m[2]) == "sim" || !quiet.Match(m[3]) {
			p.loud = append(p.loud, secs(m[1]))
		}
	}
	// The write-file timelines' raw lines per (node, queue); timeline orders
	// them and assigns the file identities.
	marks := map[writeKey][]writeMark{}
	for _, m := range skipRE.FindAllSubmatch(trace, -1) {
		w, _ := strconv.ParseInt(string(m[6]), 10, 64)
		z, _ := strconv.ParseInt(string(m[7]), 10, 64)
		if node, ok := server(m[2]); ok && w < z {
			inc, _ := strconv.Atoi(string(m[3]))
			q, file := string(m[4]), string(m[5])
			p.skips = append(p.skips, skip{secs(m[1]), string(m[1]), node, inc, q, file, w, z})
			// The skip moves the writes past the file it names, before the
			// writeOne() reopened line of the next one arrives (diskqueue.go
			// retrieveMetaData: writeFileNum += 1).
			marks[writeKey{node, q}] = append(marks[writeKey{node, q}], writeMark{secs(m[1]), markSkip, nextDataFile(q, file)})
		}
	}
	for _, m := range writeOpenRE.FindAllSubmatch(trace, -1) {
		if node, ok := server(m[2]); ok {
			q, file := string(m[4]), string(m[5])
			f := ""
			if isDataFile(q, file) {
				f = file
			}
			marks[writeKey{node, q}] = append(marks[writeKey{node, q}], writeMark{secs(m[1]), markOpen, f})
		}
	}
	// Every jump line of a server's queue, of any incarnation (the file is
	// the node's, not the process's), ends the identity of the file it names.
	for _, m := range readJumpRE.FindAllSubmatch(trace, -1) {
		if node, ok := server(m[2]); ok {
			q, bad := string(m[4]), string(m[5])
			f := strings.TrimSuffix(bad, ".bad")
			if f == bad || !isDataFile(q, f) {
				f = "" // names no data file of q: ends the current one
			}
			j := writeMark{secs(m[1]), markJump, f}
			marks[writeKey{node, q}] = append(marks[writeKey{node, q}], j)
			p.jumps[writeKey{node, q}] = append(p.jumps[writeKey{node, q}], j)
		}
	}
	for k, ms := range marks {
		p.writes[k] = timeline(ms)
	}
	return p
}

// inWindow reports whether t is after the pub.ok of a message and before the
// consume decision.
func (p *caveats) inWindow(ok, t int64) bool { return p.hasDecide && t > ok && t < p.decide }

// holds reports whether the disk queue q can have held a message that was
// acked before the event at time at: the topic's queue until the channel was
// created (the topic hands messages on only after that), the channel's queue
// only after. Any other name never holds one.
func (p *caveats) holds(q string, at int64) bool {
	switch q {
	case topicQueue:
		return !p.hasCreated || at <= p.created
	case chanQueue:
		return p.hasCreated && at > p.created
	}
	return false
}

// metaLost names the metadata read error that the loss of op id is under, or
// "": a server nsqd logged "failed to retrieveMetaData" with an input/output
// error on the disk queue that held the message at the time (holds), after the
// id's pub.ok and before the consume decision. go-diskqueue then starts that
// queue at position zero, so what it held before is gone: an IO subsystem
// failure, the documented caveat. A message acked after the error went into the
// new queue and is not covered; an error on the channel's queue does not cover
// a message still in the topic's.
func (p *caveats) metaLost(id string) string {
	ok, found := p.okAt[id]
	if !found {
		return ""
	}
	for _, e := range p.meta {
		if p.inWindow(ok, e.at) && p.holds(e.queue, e.at) {
			return fmt.Sprintf("n%d could not read its disk queue %s metadata (input/output error) at %ss, between the pub.ok and the consume decision", e.node, e.queue, e.when)
		}
	}
	return ""
}

// nextDataFile names the data file after path in queue q's own naming
// (fileName: the six-digit file number, +1), or "" when path is not one of
// q's data files with a number in it.
func nextDataFile(q, path string) string {
	pre := "/data/" + q + ".diskqueue."
	if !strings.HasPrefix(path, pre) || !strings.HasSuffix(path, ".dat") {
		return ""
	}
	n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(path, pre), ".dat"))
	if err != nil || n < 0 {
		return ""
	}
	return pre + fmt.Sprintf("%06d", n+1) + ".dat"
}

// fileAt is the timeline entry of queue q's writes on node at time at: the
// latest transition at or before it; the zero entry (id 0, file "") when none
// names a file (the timeline's start, or a poisoned stretch).
func (p *caveats) fileAt(node int, q string, at int64) writeFile {
	var file writeFile
	for _, w := range p.writes[writeKey{node, q}] {
		if w.at <= at {
			file = w
		}
	}
	return file
}

// writeFileAt is the file queue q's writes went to on node over the whole
// span (lo, hi]: the entries at lo and at hi are of one file identity — an
// identity's entries are one contiguous run of the timeline (timeline), so
// agreement means every write of the span went to that one file — or the
// zero entry when they are not, or cannot be named (fail closed).
func (p *caveats) writeFileAt(node int, q string, lo, hi int64) writeFile {
	a, b := p.fileAt(node, q, lo), p.fileAt(node, q, hi)
	if a.id == 0 || a.id != b.id {
		return writeFile{}
	}
	return a
}

// fileID is the identity of the data file named file that queue q's reader
// on node read at time at: the latest file of that name the timeline entered
// at or before it (a name's earlier files were renamed .bad, or deleted, by
// then). 0 when the timeline never entered the name by then, or when a jump
// line abandoned that file strictly before at (a read at at cannot be of it:
// fail closed).
func (p *caveats) fileID(node int, q, file string, at int64) int {
	k := writeKey{node, q}
	var f writeFile
	for _, w := range p.writes[k] {
		if w.at <= at && w.file == file {
			f = w
		}
	}
	for _, j := range p.jumps[k] {
		if (j.file == "" || j.file == file) && j.at > f.at && j.at < at {
			return 0
		}
	}
	return f.id
}

// wentIntoFile reports whether the message of op id, acked (pub.ok) at ok,
// went into data file file of node's queue q before the read error at time
// at, as the trace's own write-file lines place it (writes): at ok for the
// topic's queue (nsqd writes a put before its pub.ok, and the write's
// writeOne() opened line is at or before it), and between max(ok, created)
// and the error for the channel's queue (the topic hands a message on only
// once the channel exists, so one acked before that went into the channel's
// file at the forwarding, at or after its pub.ok and the creation, and
// before the error abandoned the file). The file is compared by identity,
// not name: the span's file must be the one the error read (fileID), so a
// file reopened under an abandoned file's name holds none of the old one's
// messages. A file the timeline cannot name, or two it cannot tell apart,
// excuses nothing; so does a run of more than one
// server, whose pub.ok line does not name the server that wrote it (fail
// closed).
func (p *caveats) wentIntoFile(id string, ok int64, node int, q, file string, at int64) bool {
	if p.servers != 1 || node != 0 {
		return false
	}
	lo, hi := ok, ok
	if q == chanQueue {
		if !p.hasCreated {
			return false
		}
		lo, hi = max(ok, p.created), at
	}
	w := p.writeFileAt(node, q, lo, hi)
	return w.id != 0 && w.id == p.fileID(node, q, file, at)
}

// readLost names the data-file read error that the loss of op id is under,
// or "": a server nsqd failed to read a record of the disk queue that held
// the message (holds) on an injected EIO (readErrs bound the event), after
// the id's pub.ok and before the consume decision, and the message went into
// the file the error abandoned (wentIntoFile: the trace's write-file lines
// place it there; a message acked into a later file was never in the one
// dropped). go-diskqueue then abandoned the file — an IO subsystem failure,
// the documented caveat (handleReadError, diskqueue.go 600-636). At most e.k
// of them: the tail depth of the one depth line bound to the event bounds
// the drop from above, never exactly (it also counts records nsqd never
// acked, and a restart resets it from stale metadata), and the trace carries
// no per-message write offset, so the bound starts at the file's start, not
// the error's read position. A loss outside the file, a spent budget, and
// every loss when the event has no depth line of its own (k == 0), stay
// (fail closed). A loss no read error covers gets syncLost's fsync form.
func (p *caveats) readLost(id string) string {
	ok, found := p.okAt[id]
	if !found {
		return ""
	}
	for i := range p.reads {
		e := &p.reads[i]
		if e.k == 0 || e.used >= e.k || !p.inWindow(ok, e.at) || !p.holds(e.queue, e.at) || !p.wentIntoFile(id, ok, e.node, e.queue, e.file, e.at) {
			continue
		}
		e.used++
		return fmt.Sprintf("n%d could not read its disk queue %s data file (input/output error) at %ss, between the pub.ok and the consume decision; nsqd abandoned the file from byte %d on, and the loss is one of the file's last %d messages (nsqd's logged tail depth bounds the drop from above)", e.node, e.queue, e.when, e.pos, e.k)
	}
	return p.syncLost(id, ok)
}

// syncLost is readLost's fsync form (B1/B2 of the 10x-EIO sweep): a syncLoss
// event of the topic's data file F, a message acked (pub.ok at ok) strictly
// after the node's last power loss at or before the failed fsync and
// strictly before the power loss that followed it, whose record the trace
// does not show fsynced before the failed fsync, the zero-size read inside
// the message's window, the topic's queue holding it at the power loss
// (holds at power.at: the power loss cut the record from t's file, so the
// message was still in t then; the zero-size read comes later, by t's own
// reader, which runs only once the channel exists and first pumps the
// records before the hole into the channel, and that pump takes time), the failed
// sync of the same file identity the zero-size read read (fileAt, fileID),
// and the message in that file (wentIntoFile).
//
// The lower bound: the guest runs sync-every 1, and go-diskqueue's ioLoop
// fsyncs after every write before it takes the next one (diskqueue.go:656-664
// and 694-696 at v1.1.0: the write sets count to syncEvery, so the loop's
// top runs sync before the next select on writeChan), while nsqd answers a
// PUB only after the write returned (protocol_v2.go:805-812, topic.go:232
// and message.go:99 at v1.3.0, with mem-queue-size 0). So when a publish Q
// acked strictly before the failed sync's time was written after this
// record (writtenAfter), this record's own fsync ran and returned before the
// failed one: it succeeded, and the record is durable and read before the
// hole (D5: a failed fsync drops only the pages dirty at it), or it failed
// and logged its own failed-sync line. A message acked after the power loss
// went through a fresh writeOne of a restarted nsqd and is not covered, nor
// is one acked at or before an earlier power loss (since).
//
// At most s.k losses per zero-size read: the tail depth of the one depth
// line bound to that read (tailDepths) bounds what it dropped from above,
// as rule 5's does, and every event bound to the same read shares that one
// budget (syncUsed). The bound limits, and does not close, the window the
// power-loss clause opens: a record t's pump moved into the channel before
// the zero read and that was lost there later still passes every other
// conjunct when no publish shows it fsynced before the failed sync, and it
// is excused while the zero read's budget has room. The budget only caps
// how many such records one zero read excuses: the depth counts what t's
// queue still held when its reader reached the writer. A read with no depth
// line of its own, or one whose K does not parse (k == 0), excuses nothing
// (fail closed).
func (p *caveats) syncLost(id string, ok int64) string {
	for _, s := range p.syncs {
		if p.syncUsed[s.zeroOff] >= s.k || ok <= s.since || ok >= s.power.at || len(p.writtenAfter(id, p.inv, s.at)) > 0 || !p.inWindow(ok, s.zeroAt) || !p.holds(topicQueue, s.power.at) {
			continue
		}
		f := p.fileAt(s.node, topicQueue, s.at)
		if f.file != s.file || f.id != p.fileID(s.node, topicQueue, s.file, s.zeroAt) || !p.wentIntoFile(id, ok, s.node, topicQueue, s.file, s.zeroAt) {
			continue
		}
		p.syncUsed[s.zeroOff]++
		return fmt.Sprintf("n%d's fsync of %s failed at %ss (EIO), the power loss at %ss dropped its unflushed pages, and the restarted nsqd read a zero size at %d of that file", s.node, s.file, s.when, s.power.when, s.pos)
	}
	return ""
}

// lost names the power loss that the loss of op id is under, or "". nsq bounds
// the --mem-queue-size 0 promise to "a reduced failure surface (i.e. did the OS
// or underlying IO subsystem fail)" (README promises table), and go-diskqueue
// acknowledges a write before its fsync, so a message acked and then cut by a
// power loss (an OS failure) is outside the promise. Only the server kills
// between the id's pub.ok and the consume decision count, in three forms:
//
//  1. the first of them is a power loss. Rule 1 never looks past the first
//     kill: after a plain kill, the trace does not show
//     what the kill lost, so a later power loss cannot be told from a loss the plain
//     kill alone caused;
//  2. the first is a plain kill (an nsqd crash, which the promise covers, and
//     which loses nothing by itself), the first power loss after it is one of
//     the same node while the topic's queue still held the message, only plain
//     kills of that node lie between the two, and a restart skip line of that
//     queue ("writePos W < file size S") of that node falls strictly between
//     the first kill and the node's next kill, so the first restart after the
//     first kill logged it (salvagedTail). That restart's reader salvages the
//     old file up to its size, but only the write file is fsynced afterwards,
//     so the old file's unsynced tail is dropped by the power loss (seed
//     1104); a plain kill does not fsync it either, so later plain kills of
//     the node keep the chain. A skip line that only a later restart logged
//     counts for nothing: the first restart then reopened the message's file
//     as its write file, and go-diskqueue's writeOne fsyncs that file,
//     message included.
//  3. the first is a plain kill and the second the dead-process power loss of
//     the same node ("KILL (power loss, process down)", the host's own record
//     that the process was still down when it landed) with no spawn of that
//     node between the two: the page cache the kill kept — the acked message's
//     unsynced tail included — is what the power loss dropped. A live power
//     loss after a plain kill, and a spawn between the two kills (the power
//     loss then met the restarted process), are not covered: only form 2's
//     chain can excuse those.
//
// An intervening power loss (the restart after it may have written a new file
// over the salvaged one), another node's kill before the power loss, and a
// power loss after the decision excuse nothing.
func (p *caveats) lost(id string) string {
	ok, found := p.okAt[id]
	if !found {
		return ""
	}
	var ks []kill
	for _, k := range p.kills {
		if p.inWindow(ok, k.at) {
			ks = append(ks, k)
		}
	}
	if len(ks) == 0 {
		return ""
	}
	if ks[0].power {
		return fmt.Sprintf("power loss of n%d at %ss, the first server kill between the pub.ok and the consume decision", ks[0].node, ks[0].when)
	}
	if len(ks) < 2 {
		return ""
	}
	if why := p.salvagedTail(ks); why != "" {
		return why
	}
	if !ks[1].power || ks[1].node != ks[0].node || !p.holds(topicQueue, ks[1].at) || !ks[1].dead {
		return ""
	}
	for _, sp := range p.spawns {
		if sp.node == ks[0].node && sp.at > ks[0].at && sp.at < ks[1].at {
			return ""
		}
	}
	return fmt.Sprintf("n%d was killed at %ss and the power loss at %ss, while its process was still down, dropped the page cache the kill had kept", ks[0].node, ks[0].when, ks[1].when)
}

// salvagedTail is lost's form 2 over its window kills ks in trace order, ks[0]
// a plain kill: it walks past plain kills of ks[0]'s node to the first other
// kill, which must be a power loss of that node while the topic's queue held
// the message, with a topic skip line of that node strictly between ks[0] and
// ks[1], the node's next kill (the first restart's salvage: a later restart
// that skips found a file the first restart had fsynced as its write file);
// "" otherwise. ks[1] is the node's next kill whenever the skip test runs,
// because the walk has ended at any other node's kill before it. Any other
// kill ends the walk with no excuse: another node's kill, or an intervening
// power loss (the chain then belongs to it, and the restart after it is a new
// salvage; seed 1023: plain kill at 7.000 s, power loss at 7.850 s, skip at
// 9.853 s, power loss at 12.018 s is no chain).
func (p *caveats) salvagedTail(ks []kill) string {
	for _, pl := range ks[1:] {
		if pl.node != ks[0].node {
			return ""
		}
		if !pl.power {
			continue
		}
		if !p.holds(topicQueue, pl.at) {
			return ""
		}
		for _, s := range p.skips {
			if s.node == ks[0].node && s.queue == topicQueue && s.at > ks[0].at && s.at < ks[1].at {
				return fmt.Sprintf("n%d was killed at %ss, its restart salvaged the old file past the metadata, and the power loss at %ss dropped the file's unsynced tail", ks[0].node, ks[0].when, pl.when)
			}
		}
		return ""
	}
	return ""
}
