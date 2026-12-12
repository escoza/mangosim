package check

import (
	"regexp"
	"sort"
	"strconv"
	"strings"

	tr "go.escoza.com/mangosim/trace"
)

// ---- the trace's history events ----

// kill is one host kill of a server process, in trace order.
type kill struct {
	at    int64  // virtual time of the kill, ns
	when  string // the same time as the trace prints it, seconds
	node  int    // server node id
	inc   int    // incarnation that was killed (0: the node's first)
	power bool   // a power loss ("KILL (power loss)", also ", process down" on a dead process), not a plain SIGKILL
	dead  bool   // the ", process down" spelling: the process was already down when the power loss landed (host/sim.go kill's dead path)
}

// The two disk queues of the guest: the topic's, and the channel's that the
// consume phase creates. A metadata error on any other queue name is not
// accepted as a site.
const (
	topicQueue = "t"
	chanQueue  = "t:ch"
)

// metaErr is a "failed to retrieveMetaData" IO error of a server's disk queue.
type metaErr struct {
	at    int64  // virtual time of the error, ns
	when  string // the same time as the trace prints it, seconds
	node  int    // server node id
	queue string // the disk queue's name in "DISKQUEUE(name)"
}

// tornMeta is a retrieveMetaData parse error (metaTornRE) that a failed fsync
// of the queue's metadata temp file and a power loss after it explain
// (tornMetas): go-diskqueue ignores that fsync's error and renames the temp
// file over the metadata, the power loss drops the renamed file's unflushed
// pages, and the restarted nsqd cannot parse it, so the queue starts empty
// and what it held at the power loss is gone.
type tornMeta struct {
	at      int64  // virtual time of the parse-error line, ns
	when    string // the same time as the trace prints it, seconds
	node    int    // server node id
	queue   string // the disk queue's name in "DISKQUEUE(name)"
	power   kill   // the node's last power loss strictly before the line: it dropped the metadata's pages
	restart spawn  // the node's one start after the power loss, at or before the line: the restarted incarnation that logged it
}

// skip is a restart's "writePos W < file size S, skipping to new file".
type skip struct {
	at    int64  // virtual time of the line, ns
	when  string // the same time as the trace prints it, seconds (never "": skipRE requires it)
	node  int    // server node id
	inc   int    // incarnation that logged the line (0: the node's first)
	queue string // the disk queue's name in "DISKQUEUE(name)"
	file  string // the file the metadata names, as logged (the writes skip past it)
	pos   int64  // the metadata's write position W, bytes (0: the file's start)
	size  int64  // the file's size S, bytes (always > pos: newCaveats keeps only W < S)
}

// writeFile is one transition of a node's write file for a disk queue: from
// its time on, the queue's writes go to file. The timeline holds the lines of
// every incarnation (a restart's writeOne() reopened line is a transition
// too, even to the same file: the file on the node's disk is one thing across
// incarnations). file "" is a poison mark: a line that does not name the
// queue's own data file, or a skip line whose successor cannot be named,
// makes the write file unknown from there (fail closed).
//
// A name is not a file: go-diskqueue reuses file numbers. A read error
// renames the file .bad and only marks the metadata for a later sync
// (handleReadError: writeFileNum++, needSync), so a power loss before that
// sync restarts the writer on the old number, and writeOne creates a fresh
// file under the old name. id is the file's identity (timeline assigns it): one id is one file
// on the node's disk, the entries of an id are one contiguous run of the
// timeline, and an id never comes back once the timeline has left it.
type writeFile struct {
	at   int64  // virtual time of the transition, ns
	file string // the data file the queue's writes go to from at on; "" = unknown
	id   int    // the file's identity, from 1 on; 0 with file "" (unknown)
}

// writeMark is one raw line of a queue's write-file timeline, before
// timeline orders the lines and assigns the file identities; caveats.jumps
// keeps the jump marks for fileID.
type writeMark struct {
	at   int64  // virtual time of the line, ns
	kind int    // markJump, markSkip or markOpen: the order of lines of one time
	file string // the jump's abandoned file, the skip's next file, the open's file; "" = none named
}

// The writeMark kinds, in the order timeline places lines of one time: a
// jump first (it ends an identity before an equal-time reopen could extend
// it: fail closed), then the restart skip (retrieveMetaData runs before the
// first writeOne), then the writeOne() opened line.
const (
	markJump = iota // handleReadError's "jump to next file": the file it names is abandoned
	markSkip        // the restart skip line's move to the next file number
	markOpen        // writeOne() opened
)

// timeline orders one queue's raw lines in time and assigns the file
// identities. An open line of the file the previous entry already names,
// with no jump of that file in between, is the same file (a restart's
// reopen). Every other entry starts a new identity (fail closed): a new
// name, a name the timeline left before (a file number reused after stale
// metadata, or reached again after a reset), a name after its own jump, a
// skip's move (the writes restart at byte 0 of the next file), and any
// entry after a poison mark. A jump that names no data file of the queue
// ends the current identity too. Jump marks add no entry.
func timeline(ms []writeMark) []writeFile {
	sort.SliceStable(ms, func(i, j int) bool {
		if ms[i].at != ms[j].at {
			return ms[i].at < ms[j].at
		}
		return ms[i].kind < ms[j].kind
	})
	var out []writeFile
	var cur writeFile
	id, ended := 0, false
	for _, m := range ms {
		switch {
		case m.kind == markJump:
			if m.file == "" || m.file == cur.file {
				ended = true
			}
			continue
		case m.file == "":
			cur = writeFile{at: m.at}
		case m.kind == markOpen && m.file == cur.file && !ended:
			cur.at = m.at
		default:
			id++
			cur = writeFile{at: m.at, file: m.file, id: id}
		}
		ended = false
		out = append(out, cur)
	}
	return out
}

// writeKey identifies one disk queue's write-file timeline on one node.
type writeKey struct {
	node  int    // server node id
	queue string // the disk queue's name in "DISKQUEUE(name)"
}

// clockStep is the host's step of a server node's clocks ("CLOCK STEP").
type clockStep struct {
	at   int64 // virtual time of the step, ns
	node int   // server node id
}

// readErr is one nsqd data-file read error event that an injected EIO caused
// (readErrs collects them): go-diskqueue's ioLoop failed a record read of a
// queue's data file at position pos, and the file — with every record of it
// from pos on that no reader had read — was abandoned (handleReadError renames
// it .bad and jumps to the next file). Its k is the queue depth that the one
// "positive depth at tail (K)" line bound to this error line (tailDepths binds
// them 1:1) logged once the reader reached the writer: an upper bound on the
// messages the read error dropped, never an exact count — it also counts
// records nsqd never acked, and a restart can reset it from stale metadata.
// k == 0: no depth line bound to the event, so it excuses nothing (fail
// closed).
type readErr struct {
	at    int64  // virtual time of the read-error line, ns
	when  string // the same time as the trace prints it, seconds
	node  int    // server node id
	inc   int    // incarnation that logged the lines (0: the node's first)
	queue string // the disk queue's name in "DISKQUEUE(name)"
	file  string // the abandoned data file's path, as the error line logs it
	pos   int64  // the read position the error line names, bytes
	k     int    // upper bound on the messages the error dropped: the K of the one depth line bound to it; 0 = none
	used  int    // losses this event has excused so far (its own budget: at most k)
}

// readAhead is how far past a record's start go-diskqueue's readOne can read:
// nsqd's disk queues take messages of at most MaxMsgSize + minValidMsgLength
// bytes (nsqd v1.3.0 defaults, nsqd/channel.go:114: 1 MiB + 26), readOne reads
// a 4-byte size before the message, and its 4 KiB bufio buffer fills ahead of
// both — so every byte the failing read touched lies within readAhead of the
// read position the error line names.
const readAhead = 4 + (1 << 20) + 26 + 4096

// life is one incarnation's process life on a server node: from its spawn
// line to its first kill line, or to the trace's end (incOf).
type life struct {
	node int   // server node id
	inc  int   // incarnation (0: the node's first)
	from int64 // virtual time of the spawn, ns
	to   int64 // virtual time of the incarnation's first kill at or after the spawn, ns; math.MaxInt64 when none
}

// spawn is the host's start of a server process ("spawn").
type spawn struct {
	at   int64 // virtual time of the start, ns
	node int   // server node id
}

// serverNode parses a trace regex's node group and reports whether it names
// one of the run's servers: n < servers. The client is node servers, and a
// node the run does not have is none of them.
func serverNode(b []byte, servers int) (int, bool) {
	n, _ := strconv.Atoi(string(b))
	return n, n < servers
}

// isDataFile reports whether path is a data file of the disk queue q, as
// go-diskqueue names them (fileName: <dataPath>/<q>.diskqueue.NNNNNN.dat).
func isDataFile(q, path string) bool {
	return strings.HasPrefix(path, "/data/"+q+".diskqueue.") && strings.HasSuffix(path, ".dat")
}

// isMetaTempFile reports whether path is the metadata temp file of the disk
// queue q, as go-diskqueue v1.1.0 names it (syncMetaData: the queue's
// /data/<q>.diskqueue.meta.dat plus .<rand>.tmp). The host traces the path
// relative to the node's root (host/fs.go syncDone: "path=data/..."), the
// guest logs it absolute; both spellings name the file, no other prefix does.
// The middle must be the decimal digits %d prints, with no leading zero, so a
// topic whose own name repeats the pattern does not stand for q, and neither
// does a path that is no temp file at all — a data file, or the queue's own
// meta.dat (fail closed).
func isMetaTempFile(q, path string) bool {
	const suf = ".tmp"
	rel := strings.TrimPrefix(path, "/")
	mid := strings.TrimPrefix(rel, "data/"+q+".diskqueue.meta.dat.")
	if len(mid) == len(rel) || !strings.HasSuffix(mid, suf) {
		return false
	}
	mid = strings.TrimSuffix(mid, suf)
	if mid == "" || (len(mid) > 1 && mid[0] == '0') {
		return false
	}
	for i := 0; i < len(mid); i++ {
		if mid[i] < '0' || mid[i] > '9' {
			return false
		}
	}
	return true
}

// readErrs lists a trace's data-file read-error events (readErr). One error
// counts only with its companions in trace order (byte offsets order the lines
// the trace already orders by time): the host's injected "disk: EIO read" of
// the same node and incarnation before the error line, with its fault offset
// at or past the read position the error names and within one buffered record
// of it (readAhead; the trace does not name the read's inode, so the offset
// span is what ties the fault to this read) — and each such EIO line backs at
// most one read error, the first it can (1:1) — and the same node and
// incarnation's "jump to next file" line of the same queue after it —
// go-diskqueue's own record that it abandoned the file. A read of a file that
// is not the queue's own data file, or either companion missing, drops the
// event: nothing is excused on it (fail closed).
//
// An event's budget k is the K tailDepths bound to its error line (depth,
// keyed by the line's byte offset): 0 when none.
func readErrs(trace []byte, servers int, depth map[int]int) []readErr {
	// companion is one of the three companion lines, placed by its offset.
	type companion struct {
		off   int    // byte offset of the line in the trace: its place in trace order
		node  int    // node id
		inc   int    // incarnation that logged the line
		queue string // disk queue name ("" on the host's EIO line)
		pos   int64  // the EIO line's fault offset, bytes (-1 on every other line)
	}
	// collect walks re (groups 1 time, 2 node, 3 incarnation, then qg, pg and
	// pathg the queue, fault-offset and optional path capture-group numbers,
	// 1-based, 0 for none; group g's span is m[2g]:m[2g+1]) in trace order.
	collect := func(re *regexp.Regexp, qg, pg, pathg int) []companion {
		var out []companion
		for _, m := range re.FindAllSubmatchIndex(trace, -1) {
			if pathg > 0 && m[2*pathg] >= 0 {
				if _, rest, ok := tr.CutPath(string(trace[m[2*pathg]:m[2*pathg+1]])); !ok || rest != "" {
					continue
				}
			}
			node, _ := strconv.Atoi(string(trace[m[4]:m[5]]))
			inc, _ := strconv.Atoi(string(trace[m[6]:m[7]]))
			c := companion{off: m[0], node: node, inc: inc, pos: -1}
			if qg > 0 {
				c.queue = string(trace[m[2*qg]:m[2*qg+1]])
			}
			if pg > 0 {
				c.pos, _ = strconv.ParseInt(string(trace[m[2*pg]:m[2*pg+1]]), 10, 64)
			}
			out = append(out, c)
		}
		return out
	}
	eios, jumps := collect(eioReadRE, 0, 5, 6), collect(readJumpRE, 4, 0, 0)
	// spent marks the EIO lines a read error has already claimed (1:1).
	spent := map[int]bool{}
	// backed reports whether an EIO read line of node.inc sits before offset
	// off with its fault at or past read position pos and within one buffered
	// record of it, and claims the first such line still unspent.
	backed := func(node, inc int, pos, off int) bool {
		for i, c := range eios {
			if !spent[i] && c.node == node && c.inc == inc && c.off < off && c.pos >= int64(pos) && c.pos < int64(pos)+readAhead {
				spent[i] = true
				return true
			}
		}
		return false
	}
	// jumped reports whether a jump line of node.inc's queue q follows
	// offset off.
	jumped := func(node, inc int, q string, off int) bool {
		for _, c := range jumps {
			if c.node == node && c.inc == inc && c.queue == q && c.off > off {
				return true
			}
		}
		return false
	}
	var evs []readErr
	for _, m := range readErrRE.FindAllSubmatchIndex(trace, -1) {
		node, _ := strconv.Atoi(string(trace[m[4]:m[5]]))
		inc, _ := strconv.Atoi(string(trace[m[6]:m[7]]))
		q, file := string(trace[m[8]:m[9]]), string(trace[m[12]:m[13]])
		pos, _ := strconv.ParseInt(string(trace[m[10]:m[11]]), 10, 64)
		if _, ok := serverNode(trace[m[4]:m[5]], servers); ok && isDataFile(q, file) &&
			backed(node, inc, int(pos), m[0]) && jumped(node, inc, q, m[0]) {
			evs = append(evs, readErr{at: secs(trace[m[2]:m[3]]), when: string(trace[m[2]:m[3]]),
				node: node, inc: inc, queue: q, file: file, pos: pos, k: depth[m[0]]})
		}
	}
	return evs
}

// tailDepths binds every "positive depth at tail (K)" line 1:1 to the
// anchor line immediately before it of the same node, incarnation and
// queue, valid or not, and returns each bound anchor's K by the anchor's
// byte offset. The anchors are the reads that make nsqd abandon a file: the
// data-file read errors (readErrRE, readErrs' events) and the zero-size
// reads (readZeroRE, syncLosses' events), in one trace order, so one depth
// line is never the budget of two events. A depth line whose adjacent
// anchor already holds one adds nothing, and it never falls back to an
// earlier anchor (fail closed): the event of an anchor without one has k 0
// and excuses nothing. A depth line whose K does not parse (depthK) still
// binds its anchor, with k 0, so a later depth line cannot take it either.
func tailDepths(trace []byte) map[int]int {
	anchors := append(syncLines(trace, readErrRE, 4, 6, 5, 0), syncLines(trace, readZeroRE, 4, 6, 5, 0)...)
	sort.Slice(anchors, func(i, j int) bool { return anchors[i].off < anchors[j].off })
	depth := map[int]int{}
	for _, m := range readDepthRE.FindAllSubmatchIndex(trace, -1) {
		node, _ := strconv.Atoi(string(trace[m[4]:m[5]]))
		inc, _ := strconv.Atoi(string(trace[m[6]:m[7]]))
		q := string(trace[m[8]:m[9]])
		for i := len(anchors) - 1; i >= 0; i-- {
			a := anchors[i]
			if a.off >= m[0] || a.node != node || a.inc != inc || a.queue != q {
				continue // not this depth line's adjacent anchor
			}
			if _, held := depth[a.off]; !held {
				depth[a.off] = depthK(trace[m[10]:m[11]])
			}
			break // adjacent anchor found: bound, or dropped (fail closed)
		}
	}
	return depth
}

// depthK is the K of a "positive depth at tail (K)" line, as go-diskqueue
// prints it with %d: decimal digits, no sign, no leading zero. Any other K,
// an int overflow included (strconv.Atoi then returns MaxInt with ErrRange),
// is malformed and gives 0, so its anchor excuses nothing (fail closed, R22).
func depthK(b []byte) int {
	for _, c := range b {
		if c < '0' || c > '9' {
			return 0 // a sign or any other non-digit (Atoi takes "+5" and "-5")
		}
	}
	k, err := strconv.Atoi(string(b))
	if err != nil || b[0] == '0' {
		// Empty, past MaxInt (not MaxInt, which would excuse all), or a
		// leading zero, which %d never prints ("0" itself is 0 either way).
		return 0
	}
	return k
}

// syncLoss is one fsync failure of the topic queue's data file that a power
// loss turned into lost records (syncLosses binds it). Under Linux's
// fsync-error model (grounding row D5, disk.FsyncErrLinux; probe
// the research notes) the failed writeback marks the
// dirty pages clean without making them durable, while the page cache keeps
// the bytes and the size. go-diskqueue's sync closes the write file on the
// error (diskqueue.go:433-439 at v1.1.0), the next writeOne reopens it at
// writePos (diskqueue.go:388-395, "writeOne() opened"), and that write's
// fsync returns OK and persists the size with zeros over the dropped pages
// it did not re-dirty. The page cache still serves the bytes until the
// node's next power loss drops it; a restarted nsqd's reader then meets the
// zeros as a message size of zero and abandons the file from there
// (handleReadError).
type syncLoss struct {
	at      int64  // virtual time of nsqd's "failed to sync - sync F" line, ns
	when    string // the same time as the trace prints it, seconds
	node    int    // server node id
	file    string // the topic data file F the failed sync named, as logged
	since   int64  // virtual time of the node's last power loss at or before at, ns; -1 = none. A record acked before it was durable or lost at that power loss, not at the failed fsync
	power   kill   // the node's first power loss after at: it dropped the pages the failed fsync left unwritten
	zeroAt  int64  // virtual time of the first zero-size read of F on the node after power, ns
	pos     int64  // the read position that zero-size read names, bytes
	zeroOff int    // byte offset of that zero-size read line: the key of the budget every event bound to that read shares (syncLost)
	k       int    // upper bound on the records the zero-size read dropped: the K tailDepths bound to its line; 0 = none (excuses nothing)
}

// syncLosses lists a trace's syncLoss events. A "failed to sync - sync F"
// line counts only with its companions: the host's "disk: EIO fsync" line of
// the same node, incarnation and printed time before it, each such line
// backing at most one sync line (1:1, the first unspent one; every sync
// line of any queue claims one, so a line of another queue cannot leave its
// EIO to a topic line); a power loss of the node after it; and, after that
// power loss, a zero-size read of the same file on the node followed by the
// same node and incarnation's "jump to next file" line saving that file as
// .bad. Only the topic queue's own data files count. Any companion missing
// drops the line (fail closed). The event's k is the K tailDepths bound to
// its zero-size read line (depth, keyed by the line's byte offset).
func syncLosses(trace []byte, servers int, kills []kill, depth map[int]int) []syncLoss {
	eios, zeros, jumps := syncLines(trace, eioFsyncRE, 0, 0, 0, 4), syncLines(trace, readZeroRE, 4, 6, 5, 0), syncLines(trace, readJumpRE, 4, 5, 0, 0)
	spent := map[int]bool{}
	backed := func(s syncLine) bool {
		for i, e := range eios {
			if !spent[i] && e.node == s.node && e.inc == s.inc && e.when == s.when && e.off < s.off {
				spent[i] = true
				return true
			}
		}
		return false
	}
	var out []syncLoss
	for _, s := range syncLines(trace, syncErrRE, 4, 5, 0, 0) {
		if !backed(s) || s.node >= servers || s.queue != topicQueue || !isDataFile(s.queue, s.file) {
			continue
		}
		e := syncLoss{at: secs([]byte(s.when)), when: s.when, node: s.node, file: s.file}
		var found bool
		if e.since, e.power, found = powerAround(kills, s.node, e.at); !found {
			continue
		}
		z, ok := zeroRead(zeros, jumps, s.node, s.file, e.power.at)
		if !ok {
			continue
		}
		e.zeroAt, e.pos, e.zeroOff, e.k = secs([]byte(z.when)), z.pos, z.off, depth[z.off]
		out = append(out, e)
	}
	return out
}

// syncLine is one trace line syncLines matched, placed by its offset.
type syncLine struct {
	off         int    // byte offset of the line in the trace: its place in trace order
	when        string // the line's time as printed
	node, inc   int    // node id and incarnation
	queue, file string // queue name and file path ("" when the regex has none)
	pos         int64  // read position (0 when the regex has none)
	path        string // the line's logged path, CutPath-parsed ("" when the regex has none)
}

// syncLines walks re (groups 1 time, 2 node, 3 incarnation, then qg, fg, pg
// and pathg the queue, file, position and optional path groups, 0 for none) in
// trace order.
func syncLines(trace []byte, re *regexp.Regexp, qg, fg, pg, pathg int) []syncLine {
	var out []syncLine
	for _, m := range re.FindAllSubmatchIndex(trace, -1) {
		g := func(i int) string { return string(trace[m[2*i]:m[2*i+1]]) }
		l := syncLine{off: m[0], when: g(1)}
		if pathg > 0 && m[2*pathg] >= 0 {
			p, rest, ok := tr.CutPath(g(pathg))
			if !ok || rest != "" {
				continue
			}
			l.path = p
		}
		l.node, _ = strconv.Atoi(g(2))
		l.inc, _ = strconv.Atoi(g(3))
		if qg > 0 {
			l.queue, l.file = g(qg), g(fg)
		}
		if pg > 0 {
			l.pos, _ = strconv.ParseInt(g(pg), 10, 64)
		}
		out = append(out, l)
	}
	return out
}

// tornMetas lists a trace's tornMeta events. A retrieveMetaData parse error
// (metaTornRE) counts only with its companions, each bound to the line's own
// node: its power loss P, the node's last power loss strictly before the
// line; its restart, the node's one spawn at or after P and at or before the
// line (nsqd logs the error at its spawn instant), so the parse error is the
// first incarnation's after P (a later one's, after a start that read the
// metadata, is not P's tear: two spawns there drop the line, and a spawn at
// P's own instant counts, since times alone cannot place it before or after
// the loss); a spawn of the node before
// P (the server was up when it hit); and a host "disk: EIO fsync" line of the
// node whose path is that queue's metadata temp file (isMetaTempFile),
// strictly between the node's power loss before P (none: since the start) and
// P. A plain kill keeps the page cache, so a failed sync of an earlier
// incarnation in that power epoch can still be the live metadata (as lost's
// form 3 has it); a power loss before P dropped such a file's pages and the
// next start read the durable metadata, so a failed sync before it explains
// nothing. Any companion missing drops the line, and a line of a node that is
// not one of the run's servers never counts (fail closed).
func tornMetas(trace []byte, servers int, kills []kill, spawns []spawn) []tornMeta {
	fs := syncLines(trace, eioFsyncRE, 0, 0, 0, 4)
	var out []tornMeta
	for _, m := range metaTornRE.FindAllSubmatch(trace, -1) {
		node, ok := serverNode(m[2], servers)
		if !ok {
			continue
		}
		e := tornMeta{at: secs(m[1]), when: string(m[1]), node: node, queue: string(m[3])}
		power, bound := lastPower(kills, node, e.at)
		if !bound {
			continue
		}
		e.power = power
		prev, hasPrev := lastPower(kills, node, power.at)
		restarts, started, synced := 0, false, false
		for _, sp := range spawns {
			if sp.node == node && sp.at >= power.at && sp.at <= e.at {
				e.restart, restarts = sp, restarts+1
			}
			started = started || (sp.node == node && sp.at < power.at)
		}
		for _, f := range fs {
			at := secs([]byte(f.when))
			if f.node == node && isMetaTempFile(e.queue, f.path) && (!hasPrev || at > prev.at) && at < power.at {
				synced = true
			}
		}
		if restarts == 1 && started && synced {
			out = append(out, e)
		}
	}
	return out
}

// lastPower is node's last power loss strictly before at (found: one exists),
// whatever the kills' order.
func lastPower(kills []kill, node int, at int64) (k kill, found bool) {
	for _, c := range kills {
		if c.node == node && c.power && c.at < at && (!found || c.at > k.at) {
			k, found = c, true
		}
	}
	return k, found
}

// powerAround is node's power losses around a failed sync at at: since the
// latest at or before it (-1: none), power the earliest after it (found:
// one exists), whatever the kills' order.
func powerAround(kills []kill, node int, at int64) (since int64, power kill, found bool) {
	since = -1
	for _, k := range kills {
		switch {
		case k.node != node || !k.power:
		case k.at <= at:
			since = max(since, k.at)
		case !found || k.at < power.at:
			power, found = k, true
		}
	}
	return since, power, found
}

// zeroRead is the first zero-size read of file f on node after t that its
// incarnation's jump line saves as f.bad.
func zeroRead(zeros, jumps []syncLine, node int, f string, t int64) (syncLine, bool) {
	for _, z := range zeros {
		if z.node != node || z.queue != topicQueue || z.file != f || secs([]byte(z.when)) <= t {
			continue
		}
		for _, j := range jumps {
			if j.node == z.node && j.inc == z.inc && j.queue == topicQueue && j.file == f+".bad" && j.off > z.off {
				return z, true
			}
		}
	}
	return syncLine{}, false
}
