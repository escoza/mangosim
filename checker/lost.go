package checker

// The dump-loss helpers of checker.go: lostIn judges one dump block's lost
// committed entries, dumpCovers whether a block's LOG lines are a log the
// checks can read, and accounts, anyAccounts and finalDumps answer whether a
// dump accounts for an acked write. checkCommittedLost, checkLatestDumps and
// checkAckedEverywhere in checker.go call them.

import (
	"sort"
)

// lostAt is one committed entry of a block that differs from what was
// applied at its index: the dedupe key of checkCommittedLost, so one node
// reports each (index, entry) pair once.
type lostAt struct {
	idx uint64 // the committed index
	e   logEnt // the entry the block holds there
}

// lostIn is the judgment of one dump block (SPEC.md invariant 23): the
// entries at an index up to the block's own commit that differ from the
// first APPLY there, in index order. An APPLY is printed for a command
// entry only (hashicorp/raft calls FSM.Apply for LogCommand alone,
// fsm.go:104-107 at 4c8f61a; the etcdraft adapter prints it for a
// non-empty EntryNormal, type 0), so an entry of another type (a noop, a
// configuration) at an applied index differs from what was applied
// whatever its term and hash (verify-raft 2026-12-05 item 2). It reads d and the apply
// table only, so no value of another block (its commit, its entries) can
// enter it (#513 review rounds 5 and 6 B3: the latest, the largest and the
// oldest block's commit each hid or invented a loss).
func lostIn(d *Dump, applies map[uint64]apply) []lostAt {
	idxs := make([]uint64, 0, len(d.Log))
	for idx := range d.Log {
		idxs = append(idxs, idx)
	}
	sort.Slice(idxs, func(x, y int) bool { return idxs[x] < idxs[y] })
	var out []lostAt
	for _, idx := range idxs {
		e := d.Log[idx]
		ap, ok := applies[idx]
		if !ok || idx > d.Commit || (e.typ == "0" && e.term == ap.term && e.hash == ap.hash) {
			continue
		}
		out = append(out, lostAt{idx, e})
	}
	return out
}

// dumpCovers reports whether d.Log is a log the checks can read: exactly
// one entry per index the snapshot does not cover, and no index outside
// the first..last range the DUMP line announces.
//
// The guest derives first and last from the entry slice its /dump walks
// (the first and last entry's index; raftguest/server.go, etcdraft
// main.go) and snap from the store's last snapshot index (0 = none). The
// rule, each part fail closed:
//
//   - every index in max(first, snap+1)..last must be held. A missing one
//     there is a real store state, not a cut (store.Entries skips nil
//     slots, x2store.Entries skips indices whose GetLog errors on an
//     injected EIO), and the checks must not read the rest as the log.
//   - an index in first..snap may be missing. hashicorp/raft on a
//     non-monotonic log store (the guests' stores) leaves that hole after
//     InstallSnapshot: compactLogs deletes only up to
//     min(snap, last-TrailingLogs), so the node's old suffix first..k
//     stays, raft appends from snap+1, and the store holds first..k, a
//     gap k+1..snap, then snap+1..last. The snapshot covers the gap, so
//     it is not a lost entry.
//   - snap >= last: every index in first..last may be missing, the same
//     rule with an empty required range. A node that restored a snapshot
//     and got nothing after it holds only its old suffix (first..k with
//     k <= snap), all under the snapshot; raft produces that shape, so it
//     is not refused as impossible.
//   - snap > applied: no index is covered. Both guests keep
//     snap <= applied (hashicorp/raft snapshots at the applied index, so
//     last_snapshot_index <= applied_index; etcdraft sets applied = snap
//     on restore and snapIdx = idx at an applied idx, adapters/etcdraft
//     main.go), so snap > applied is a block the guest does not write,
//     and its snap is not trusted to cover a hole: every index in
//     first..last must be held, as with snap = 0. A full log needs no
//     cover, so it stays readable.
//   - snap = 0 is no snapshot: every index in first..last must be held.
//   - an index outside first..last is a format disagreement, as are an
//     impossible range (last < first, or entries with first=0 last=0) and
//     an empty log announcing a nonzero range, whatever snap says (the
//     guest derives first and last from a nonempty entry slice). An empty
//     log announces first=0 last=0 and prints no LOG line (log indexes
//     start at 1, so index 0 is not part of any range).
func dumpCovers(d *Dump) bool {
	if d.Last == 0 || d.Last < d.First {
		return d.First == 0 && len(d.Log) == 0
	}
	if len(d.Log) == 0 {
		return false // an empty log announcing a nonzero range, whatever snap says
	}
	// outside: an index the DUMP line did not announce.
	for idx := range d.Log {
		if idx < d.First || idx > d.Last {
			return false
		}
	}
	for idx := d.First; idx <= d.Last; idx++ {
		if d.Snap > 0 && d.Snap <= d.Applied && idx <= d.Snap {
			continue // at or below a snapshot the node applied to: covered, may be missing
		}
		if _, ok := d.Log[idx]; !ok {
			return false
		}
	}
	return true
}

// accounts reports whether the dump block d accounts for the acked command
// want at log index idx: it holds an entry there that is not a stale entry
// checkAckedDumps excuses (staleExcused: what any other entry is, is
// checkAckedDumps's job, which flags it), or the node's snapshot covers idx,
// by dumpCovers's cover rule: a snapshot the node applied to (snap > 0 and
// snap <= applied) at or above idx. An excused stale entry is no account:
// it is legal because it is not the write, so it cannot hold the write
// (verify-raft 2026-12-05 item 1: a stale (5,t1) on the one node that kept
// index 5 hid an acked write lost on every node). A trailing-log truncation
// alone (first > idx with snap < idx) is no account. It reads d, idx and the
// ack (want, ackTerm, haveTerm) only, like lostIn.
func accounts(d *Dump, idx uint64, want string, ackTerm uint64, haveTerm bool) bool {
	if _, ok := d.Log[idx]; ok && !staleExcused(d, idx, want, ackTerm, haveTerm) {
		return true
	}
	return d.Snap > 0 && d.Snap <= d.Applied && idx <= d.Snap
}

// anyAccounts reports whether any of the dumps accounts for the ack at idx.
func anyAccounts(ds []*Dump, idx uint64, want string, ackTerm uint64, haveTerm bool) bool {
	for _, d := range ds {
		if accounts(d, idx, want, ackTerm, haveTerm) {
			return true
		}
	}
	return false
}

// finalDumps returns, in nodes order, the latest block per node that is final
// evidence for the acked op o (readable: finished, an FSM line ended it;
// whole, dumpCovers; and later than the ack, d.T > o.Ret: a dump older than
// the ack states the store from before it), and held, the count of finished,
// whole blocks whatever their time. A block older than the ack is held and
// not readable. A latest block that is bad is not in latest (latestDumps).
func finalDumps(o *Op, latest map[int]*Dump, nodes []int) (readable []*Dump, held int) {
	for _, n := range nodes {
		d := latest[n]
		if d.FSM == "" || !dumpCovers(d) {
			continue
		}
		held++
		if d.T > o.Ret {
			readable = append(readable, d)
		}
	}
	return readable, held
}
