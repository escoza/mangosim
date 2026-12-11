package checker

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/trace"
)

// Node amnesia: a server incarnation that boots with an empty store although
// an earlier incarnation of the same node had persisted state, after a lost
// fsync on that node and a crash that dropped its files. raft's storage
// contract is that Entries and HardState are durable before a message is sent
// (etcd/raft README.md "Write Entries, HardState and Snapshot to persistent
// storage", doc.go; hashicorp/raft stores logs and term through
// LogStore/StableStore before it answers). A lost fsync (-lostfsync,
// disk.TagLostFsync) reports success and persists nothing, which no real
// filesystem does short of a lying device: it is beyond the contract. A node
// that forgets its vote or log that way can vote twice in a term or let a
// stale leader overwrite committed entries, and no raft is safe under that.
//
// An honest disk error (EIO, ENOSPC, EROFS, a pending-errseq fsync EIO) is
// never the cause: it is legal on Linux, so data lost after it was never
// durable, and the target or its store must handle it (seed 36690: an EIO on
// a directory fsync and a store that did not re-sync it, fixed by PR #342).
// Such an empty boot is not tagged.
//
// A violation is tagged only when its evidence names the amnesiac node from
// its amnesiac boot on: a line the node printed at or after that boot (an
// APPLY, APPEND, CHAIN, LEADER or DUMP of n0.1 when n0.1 booted empty), or a
// client ack it returned after the boot. A violation between other nodes, one
// whose evidence on that node predates the boot, and one that names no node
// (linearizability, acked write never applied) is never tagged: when in
// doubt, it stays a possible target bug. A tagged violation ends with
// "[node-amnesia: n0.1 at 9.731s]" (only the boots it involves) and stays a
// violation; Report.Amnesia says what was lost. The summary counts
// amnesia_tagged=N untagged=M, so a reader (sweep12h.sh --report) counts a
// seed apart only when every violation is tagged.
//
// The trace lines it reads (both raft guests print them):
//   - "booted empty": the first APPEND at index 1 of an incarnation 1 or
//     later, with no RECOVER line before it in that incarnation (etcdraft
//     prints RECOVER when its store had state and StartNode's bootstrap
//     appends index 1 otherwise; raftguest's BootstrapCluster appends index
//     1 and only runs on an empty store).
//   - "persisted state": an APPLY or a RECOVER line of an earlier
//     incarnation. Both guests apply only entries their store reported
//     durable (etcdraft persists a Ready before it applies; hashicorp/raft
//     applies only stored logs), and RECOVER read state from the disk.
//   - "a lost fsync, then a crash that dropped files": a host line
//     "disk: fsync ino=N LOST" (disk.TraceFsyncLost) of the node, then its
//     next host "disk crash: ..." line showing loss (files 0, or fewer
//     journal ops kept than there were), both before the empty boot. Each
//     crash starts over: a lost fsync before an earlier crash does not count,
//     and the crash's cause is cleared once the node recovers (RECOVER, or a
//     raftguest STORE with last>0), applies, or appends (including consuming
//     it on index 1), so a later empty boot after a clean recovery and a plain
//     kill (no disk crash) is not tagged.
const amnesiaTag = "node-amnesia"

// amnesiaEvent is one amnesiac boot.
type amnesiaEvent struct {
	node  int    // server id
	t     int64  // virtual ns of the boot's first APPEND at index 1
	short string // "n0.1 at 9.731s", for the violation tag
}

// ref is one piece of a violation's evidence: node printed it, or acked a
// client op, at virtual ns t. node -1 names no node.
type ref struct {
	node int   // server id; -1 = names no node
	t    int64 // virtual ns of the evidence line or ack
}

// whoRef is the ref of a line printed by who ("n<N>.<inc>") at t.
func whoRef(who string, t int64) ref {
	m := reWho.FindStringSubmatch(who)
	if m == nil {
		return ref{-1, t}
	}
	n, _ := strconv.Atoi(m[1])
	return ref{n, t}
}

// nodeRef is the ref of a client op acked by server s ("n<N>") at t.
func nodeRef(s string, t int64) ref {
	if n, ok := nodeNum(s); ok {
		return ref{n, t}
	}
	return ref{-1, t}
}

// amnesia tracks the trace, in order, for amnesiac boots of the servers.
type amnesia struct {
	servers   int            // raft servers; nodes 0..servers-1 are tracked
	inc       map[int]int    // node -> incarnation of its latest guest line; missing = none yet
	lost      map[int]string // node -> its first lost fsync since its last crash ("n0 disk: fsync ino=3 LOST at 0s"); missing = none
	cause     map[int]string // node -> its last crash, if it followed a lost fsync and dropped state; "" = not such a crash
	latest    map[int]string // node -> latest evidence of persisted state ("n0.0 applied index 78"); missing = none
	before    map[int]string // node -> latest evidence from an incarnation before the current one; "" = none
	recovered map[int]bool   // node -> its current incarnation printed RECOVER
	judged    map[int]bool   // node -> its current incarnation's first index-1 APPEND was seen
	events    []string       // one full description per amnesiac boot, in trace order; nil = none
	boots     []amnesiaEvent // the same boots, for tagFor; nil = none
}

func newAmnesia(servers int) *amnesia {
	return &amnesia{servers: servers, inc: map[int]int{}, lost: map[int]string{}, cause: map[int]string{},
		latest: map[int]string{}, before: map[int]string{}, recovered: map[int]bool{}, judged: map[int]bool{}}
}

// hostLine reads a host line (no " | "): a lost fsync, or a disk crash.
func (a *amnesia) hostLine(line string) {
	f := strings.Fields(line)
	if len(f) < 4 {
		return
	}
	node, _, ok := trace.ParseWho(f[1])
	if !ok {
		return
	}
	// Preserve internal spaces in text (e.g. quoted paths with double spaces).
	afterTime := strings.TrimLeft(strings.TrimPrefix(strings.TrimLeft(line, " \t"), f[0]), " \t")
	text := strings.TrimRight(strings.TrimLeft(strings.TrimPrefix(afterTime, f[1]), " \t"), " \t\r\n")
	// The time is only the tag's text: one that does not parse is quoted
	// raw, so the evidence is kept and no time is guessed.
	at := f[0]
	if t, ok := trace.ParseTime(f[0]); ok {
		at = time.Duration(t).Round(time.Millisecond).String()
	}
	switch {
	case len(f) >= 6 && f[2] == "disk:" && f[3] == "fsync" && f[5] == "LOST" && disk.IsFaultTrace(text):
		if a.lost[node] == "" {
			a.lost[node] = fmt.Sprintf("n%d %s at %v", node, text, at)
		}
	case f[2] == "disk" && f[3] == "crash:":
		a.cause[node] = ""
		if a.lost[node] != "" && crashDropped(text) {
			a.cause[node] = fmt.Sprintf("%s, then %s at %v", a.lost[node], text, at)
		}
		delete(a.lost, node)
	}
}

// crashDropped reports whether a "disk crash: sectors kept a/b, journal ops
// kept c/d, files e" text (disk.CrashReport.String) shows lost state: no
// file left, or fewer journal ops kept than there were. A malformed text
// shows no loss (no tag).
func crashDropped(text string) bool {
	var ks, ds, ko, do, files int
	rest := strings.TrimPrefix(text, "disk crash: ")
	if n, _ := fmt.Sscanf(rest, "sectors kept %d/%d, journal ops kept %d/%d, files %d", &ks, &ds, &ko, &do, &files); n != 5 {
		return false
	}
	return files == 0 || ko < do
}

// guestLine reads one guest line of server incarnation who (node.inc) at
// virtual time t, f being its fields after " | ".
func (a *amnesia) guestLine(node, inc int, who string, t int64, f []string) {
	if node >= a.servers {
		return
	}
	if cur, ok := a.inc[node]; !ok || inc > cur {
		a.inc[node] = inc
		a.before[node] = a.latest[node]
		a.recovered[node], a.judged[node] = false, false
	} else if inc < cur {
		return // a dead incarnation cannot print; ignore a malformed trace's line
	}
	switch f[0] {
	case "RECOVER":
		a.recovered[node] = true
		a.latest[node] = who + " recovered " + strings.Join(f[1:], " ")
		a.cause[node] = ""
	case "STORE":
		// raftguest prints "STORE ... last=N" (raftguest/server.go:222);
		// hashicorp/raft's HasExistingState returns true whenever
		// LastIndex() > 0 (api.go:484-490), so the store recovered state
		// and the earlier crash did not wipe it.
		if last, ok := uparse(kv(f, "last")); ok && last > 0 {
			a.cause[node] = ""
		}
	case "APPLY":
		if len(f) > 1 {
			a.latest[node] = who + " applied index " + f[1]
			a.cause[node] = ""
		}
	case "APPEND":
		if len(f) < 2 {
			return
		}
		if f[1] != "1" {
			a.cause[node] = ""
			return
		}
		if a.recovered[node] || a.judged[node] {
			return
		}
		a.judged[node] = true
		cause := a.cause[node]
		a.cause[node] = ""
		if a.before[node] == "" || cause == "" {
			return
		}
		when := time.Duration(t).Round(time.Millisecond)
		a.boots = append(a.boots, amnesiaEvent{node, t, fmt.Sprintf("%s at %v", who, when)})
		a.events = append(a.events, fmt.Sprintf("%s booted empty at %v after %s (persisted state lost; injected fault %s)",
			who, when, a.before[node], cause))
	}
}

// tagFor is the suffix of a violation whose evidence is refs: "" unless a
// ref names a node at or after that node's amnesiac boot, else
// " [node-amnesia: n0.1 at 9.731s; ...]" listing the boots involved. A
// violation with no refs is never tagged.
func (a *amnesia) tagFor(refs ...ref) string {
	var hit []string
	for _, b := range a.boots {
		for _, r := range refs {
			if r.node == b.node && r.t >= b.t {
				hit = append(hit, b.short)
				break
			}
		}
	}
	if len(hit) == 0 {
		return ""
	}
	return " [" + amnesiaTag + ": " + strings.Join(hit, "; ") + "]"
}

// peerAmnesiaPanics are the panic texts (the line's text after "panic: ")
// that another node's amnesia can raise in a peer's first incarnation, one row
// per guest library panic site. On incarnation 0 the guest's raft log lives in
// memory (etcdraft's raft.MemoryStorage) and no restart has read anything back
// from the store, so a store bug cannot shorten it; these invariant panics need
// a peer that breaks raft's protocol: a leader whose log conflicts with an
// entry this node already committed, or two leaders in one term (one acked
// entries a second one then truncated, and its commit index runs past this
// node's last index). Raft rules both out unless a node forgot its log or vote
// (amnesia), or raft itself has a bug.
//
// Only these texts, matched in full, are tagged. Every other panic stays
// untagged, a possible target bug (fail closed): etcd/raft's "need non-empty
// snapshot" (raft.go maybeSendSnapshot) is a leader whose storage has neither
// the entries nor a snapshot, which on incarnation 0 is a guest bug (seed
// 83807 printed it on n2.1, a restart storeRules judges); hashicorp/raft
// (raftguest) has no such site: a follower deletes a conflicting suffix
// without a committed-index check, and its panics (GetLog in processLogs,
// "failed to save current term") are its own store failing.
var peerAmnesiaPanics = []*regexp.Regexp{
	// etcdraft: go.etcd.io/raft/v3 log.go raftLog.maybeAppend (v3.6.0, v3.7.0).
	regexp.MustCompile(`^entry \d+ conflict with committed entry \[committed\(\d+\)\]$`),
	// etcdraft: go.etcd.io/raft/v3 log.go raftLog.commitTo (v3.6.0, v3.7.0).
	regexp.MustCompile(`^tocommit\(\d+\) is out of range \[lastIndex\(\d+\)\]\. Was the raft log corrupted, truncated, or lost\?$`),
}

// peerAmnesiaPanic reports whether text (a panic line's text after "panic: ",
// fields joined by one blank) is one of peerAmnesiaPanics.
func peerAmnesiaPanic(text string) bool {
	for _, re := range peerAmnesiaPanics {
		if re.MatchString(text) {
			return true
		}
	}
	return false
}

// tagAnyAfter is the suffix of a violation at virtual ns t preceded by any
// server's amnesiac boot (t >= b.t): "" when no amnesiac boot preceded t, else
// " [node-amnesia: n0.1 at 9.731s; ...]" listing every boot before t. Used
// only for a peer's first-incarnation panic whose text is one of
// peerAmnesiaPanics: the trace does not show which node a message came from,
// so the panic's evidence cannot name the amnesiac node and the panic text
// stands in for it.
func (a *amnesia) tagAnyAfter(t int64) string {
	var hit []string
	for _, b := range a.boots {
		if t >= b.t {
			hit = append(hit, b.short)
		}
	}
	if len(hit) == 0 {
		return ""
	}
	return " [" + amnesiaTag + ": " + strings.Join(hit, "; ") + "]"
}
