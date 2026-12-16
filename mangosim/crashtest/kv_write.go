package crashtest

import (
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync/atomic"
)

// The store's own writes (KVStore.Writes): the KVWrite operation, the
// refusals its list must pass, and what the generator and the run add for
// it — the calls the workload draws and forces in, and the one run call
// that holds several writes. The recording and the checks are kv_model.go's,
// shared with Batch.

// KVWrite is one more way the store writes, beyond Put, Delete and Batch: a
// bulk import, a put with an expiry far in the future, a delete of a range.
// The workload draws calls of it as it draws a Batch call, records the call
// as one mark and one ack event, and judges it by the same rules.
//
// The ops of one call touch distinct keys. A nil error acks every write of
// the call as a Put's does: at its return, or, when the store value sets
// Sync, at the next Sync that returns nil; after the call returns nil, Get
// returns what the ops say. With Atomic false, after a power loss each key
// of an unfinished call may or may not hold its write, each on its own. An
// operation whose result depends on what the store held (an increment, an
// append, a put-if-absent) does not fit: the ops are fixed writes, and
// after the call Get must hold them. Do the read inside Do, when the call
// needs what the store held, and write the value the op gives.
//
// Experimental: may change in any 0.x release.
type KVWrite struct {
	// Name is shown in the workload's first log line and in every failure
	// about a call of this write: 1 to 32 of a-z, 0-9 and '-', unique
	// among the Writes, and not "batch".
	//
	// Experimental: may change in any 0.x release.
	Name string
	// Do makes these writes with this operation, in order, and returns
	// their error: nil acks all of them, an error none. Required.
	//
	// Experimental: may change in any 0.x release.
	Do func(ops []KVOp) error
	// Keys is the most keys one call takes; 0 means 1, at most 8.
	//
	// Experimental: may change in any 0.x release.
	Keys int
	// Atomic, when true, promises what Batch does: after a power loss the
	// store holds all of a call's writes or none — also for a call that
	// was not acked or returned an error — and the batch rule judges it.
	// Every call the workload makes of it takes two keys or more. It needs
	// Keys of at least 2, and every client owning two keys, as
	// Batch does. False: each key of an unfinished call is judged on its
	// own, and the batch rule is never applied to the call.
	//
	// Experimental: may change in any 0.x release.
	Atomic bool
	// PutsOnly, when true, says the operation cannot delete: the workload
	// gives its calls puts only.
	//
	// Experimental: may change in any 0.x release.
	PutsOnly bool
	// DeletesOnly, when true, says the operation cannot put: the workload
	// gives its calls deletes only.
	//
	// Experimental: may change in any 0.x release.
	DeletesOnly bool
}

// The writes' stream and maxima.
const (
	// kvWritesStream is the writes stream: client c's write-call decisions
	// and a write call's other writes draw from PCG(seed, kvWritesStream+c).
	kvWritesStream = 0x6b76777269746573 // "kvwrites"
	// kvMaxWrites is the most writes of the store's own a store value may
	// return, and kvMaxWriteKeys the most keys one of their calls takes
	// (KVWrite.Keys, 0 meaning 1).
	kvMaxWrites    = 16
	kvMaxWriteKeys = 8
)

// kvAtomicWrite returns the first atomic write, or nil when there is none.
func kvAtomicWrite(writes []KVWrite) *KVWrite {
	for i := range writes {
		if writes[i].Atomic {
			return &writes[i]
		}
	}
	return nil
}

// kvWriteName reports whether s is a name a write may carry: 1 to 32 of
// a-z, 0-9 and '-'.
func kvWriteName(s string) bool {
	if len(s) < 1 || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '-' && (c < '0' || c > '9') && (c < 'a' || c > 'z') {
			return false
		}
	}
	return true
}

// kvWritesRefused names the first thing wrong with the store's own writes,
// "" when the workload can run them. It runs after Open and before the
// first operation, where the other refusals of the first Open are raised.
func kvWritesRefused(writes []KVWrite) string {
	if len(writes) > kvMaxWrites {
		return fmt.Sprintf("with %d Writes, above %d, the most", len(writes), kvMaxWrites)
	}
	seen := map[string]bool{}
	for i := range writes {
		w := &writes[i]
		switch {
		case w.Do == nil:
			return fmt.Sprintf("whose write %d has a nil Do", i)
		case w.Name == "batch":
			return fmt.Sprintf("whose write %d is named \"batch\", which Batch's calls are", i)
		case !kvWriteName(w.Name):
			return fmt.Sprintf("whose write %d is named %q, want 1 to 32 of a-z, 0-9 and '-', unique, not \"batch\"", i, w.Name)
		case seen[w.Name]:
			return fmt.Sprintf("whose write %d is named %q, like an earlier write", i, w.Name)
		case w.Keys < 0 || w.Keys > kvMaxWriteKeys:
			return fmt.Sprintf("whose write %q takes Keys %d, want 0 to %d, the most keys one call takes", w.Name, w.Keys, kvMaxWriteKeys)
		case w.Atomic && kvWriteKeys(w) < 2:
			return fmt.Sprintf("whose write %q is atomic but takes Keys %d, want at least 2", w.Name, w.Keys)
		case w.PutsOnly && w.DeletesOnly:
			return fmt.Sprintf("whose write %q is both PutsOnly and DeletesOnly", w.Name)
		}
		seen[w.Name] = true
	}
	return ""
}

// kvWritesDiffer names how now's Writes differ from first's, "" when they
// match: the reopen and the recovery refuse a store whose Writes changed in
// number, or in any field but Do, which must only be set.
func kvWritesDiffer(first, now []KVWrite) string {
	if len(now) != len(first) {
		return fmt.Sprintf("whose Writes are %d, the first Open's were %d", len(now), len(first))
	}
	for i := range first {
		a, b := &first[i], &now[i]
		switch {
		case b.Do == nil:
			return fmt.Sprintf("whose write %d has a nil Do", i)
		case a.Name != b.Name:
			return fmt.Sprintf("whose write %d is named %q, the first Open's was %q", i, b.Name, a.Name)
		case a.Keys != b.Keys:
			return fmt.Sprintf("whose write %q takes Keys %d, the first Open's took %d", b.Name, b.Keys, a.Keys)
		case a.Atomic != b.Atomic:
			return fmt.Sprintf("whose write %q is atomic %v, the first Open's was atomic %v", b.Name, b.Atomic, a.Atomic)
		case a.PutsOnly != b.PutsOnly:
			return fmt.Sprintf("whose write %q is PutsOnly %v, the first Open's was PutsOnly %v", b.Name, b.PutsOnly, a.PutsOnly)
		case a.DeletesOnly != b.DeletesOnly:
			return fmt.Sprintf("whose write %q is DeletesOnly %v, the first Open's was DeletesOnly %v", b.Name, b.DeletesOnly, a.DeletesOnly)
		}
	}
	return ""
}

// kvWriteKeys is w's Keys: 0 means 1.
func kvWriteKeys(w *KVWrite) int { return cmpOr(w.Keys, 1) }

// writeAccepts reports whether w's operation can make a write of kind k.
func writeAccepts(w *KVWrite, k opKind) bool {
	if k == opDelete {
		return !w.PutsOnly
	}
	return !w.DeletesOnly
}

// pickWrite draws one of c's writes that accept kind, from r; nil when none
// accepts it.
func pickWrite(writes []KVWrite, kind opKind, r *rand.Rand) *KVWrite {
	acc := make([]int, 0, len(writes))
	for i := range writes {
		if writeAccepts(&writes[i], kind) {
			acc = append(acc, i)
		}
	}
	if len(acc) == 0 {
		return nil
	}
	return &writes[acc[r.IntN(len(acc))]]
}

// drawWrites draws a write call's writes after its first write, on r: 0 to
// Keys-1 more writes, at least 1 for an atomic write, on other distinct
// keys client owns, each of a kind the write accepts (three Puts to one
// Delete when it takes both), each Put of a size its own draw picks, capped
// at the other keys the client owns. It returns an empty list when the call
// takes one key, nil when the client owns one.
func drawWrites(r *rand.Rand, c kvConfig, client uint32, clients, own int, firstKey uint32, w *KVWrite) []kvGenOp {
	if own < 2 {
		return nil
	}
	n := 0
	if w.Atomic {
		// A call of one key cannot be split, so it would say nothing about
		// the promise: every call of an atomic write takes two or more.
		n = 1 + r.IntN(min(kvWriteKeys(w), own)-1)
	} else {
		n = min(r.IntN(kvWriteKeys(w)), own-1)
	}
	taken := map[uint32]bool{firstKey: true}
	ops := make([]kvGenOp, 0, n)
	for range n {
		var key uint32
		for {
			key = client + uint32(clients)*uint32(r.IntN(own))
			if !taken[key] {
				break
			}
		}
		taken[key] = true
		g := kvGenOp{kind: opDelete, key: key}
		if writeAccepts(w, opPut) && (!writeAccepts(w, opDelete) || r.IntN(4) < 3) {
			g.kind = opPut
			g.size = kvMinValue + r.IntN(c.maxValue-kvMinValue+1)
		}
		ops = append(ops, g)
	}
	return ops
}

// kvAssignWrites gives every write of the store's own its calls where the
// draws left it none: client by client, a write that no list holds takes
// the first generated operation it accepts that nobody took — not a Sync,
// not one a batch or another write took — the generated write first, its
// other writes drawn from the client's writes stream, so every write runs
// at least once in a run when an operation it accepts is free. The writes
// that take one kind only choose first (kvForceOrder), so one that takes
// both never uses up their last operation. It returns how many
// calls each write got, in Writes order, and the names of the writes that
// got none, in the same order.
func kvAssignWrites(c kvConfig, lists [][]kvGenOp) (counts []int, never []string) {
	counts = make([]int, len(c.writes))
	n := c.clients
	if n == 0 {
		n = 1
	}
	for _, ops := range lists {
		for i := range ops {
			if w := ops[i].write; w != "" {
				for j := range c.writes {
					if c.writes[j].Name == w {
						counts[j]++
						break
					}
				}
			}
		}
	}
	order := kvForceOrder(c.writes)
	for client := range n {
		var wr *rand.Rand // a fresh writes stream, drawn only by the calls this pass adds
		for _, wi := range order {
			if counts[wi] > 0 {
				continue
			}
			w := &c.writes[wi]
			for i := range lists[client] {
				g := &lists[client][i]
				if g.kind == opSync || g.batch != nil || g.write != "" || !writeAccepts(w, g.kind) {
					continue
				}
				if wr == nil {
					wr = rand.New(rand.NewPCG(c.seed, kvWritesStream+uint64(client)))
				}
				g.write = w.Name
				g.batch = drawWrites(wr, c, uint32(client), n, (c.keys-client+n-1)/n, g.key, w)
				counts[wi]++
				break
			}
		}
	}
	for i := range c.writes {
		if counts[i] == 0 {
			never = append(never, c.writes[i].Name)
		}
	}
	return counts, never
}

// kvForceOrder is the order in which writes left without a call take an
// operation: the PutsOnly and DeletesOnly ones first, then those that take
// both kinds, each group in Writes order.
func kvForceOrder(writes []KVWrite) []int {
	order := make([]int, 0, len(writes))
	for _, oneKind := range []bool{true, false} {
		for i := range writes {
			if (writes[i].PutsOnly || writes[i].DeletesOnly) == oneKind {
				order = append(order, i)
			}
		}
	}
	return order
}

// kvWritesLine is the first log line's writes field: each write's name and
// the calls the run holds for it, in Writes order, and, for a write that
// got none, that no operation it accepts was free.
func kvWritesLine(writes []KVWrite, counts []int, never []string) string {
	parts := make([]string, len(writes))
	for i := range writes {
		parts[i] = writes[i].Name + ":" + strconv.Itoa(counts[i])
	}
	line := strings.Join(parts, ",")
	if len(never) > 0 {
		line += " (" + strings.Join(never, ",") + ": no operation it accepts was free)"
	}
	return line
}

// kvDoCall makes g's call of several writes for client — a Batch call, or a
// call of one of the store's own writes — recorded in m as one op per key
// at the call's one before mark, all acked by one event. stop, mw: as
// kvDo's; the call is one operation for the points goroutine.
func kvDoCall(m *kvModel, s KVStore, client uint32, g kvGenOp, stop *atomic.Bool, mw *kvProgress) error {
	ops := make([]kvBatchOp, 0, len(g.batch)+1)
	ops = append(ops, kvBatchOp{kind: g.kind, key: g.key, size: g.size})
	for _, e := range g.batch {
		ops = append(ops, kvBatchOp{kind: e.kind, key: e.key, size: e.size})
	}
	var b *kvBatch
	var kvs []KVOp
	var err error
	if g.write != "" {
		w := writeOf(s, g.write)
		b, kvs = m.batchCall(client, ops, w.Name, w.Atomic)
		err = w.Do(kvs)
	} else {
		b, kvs = m.batch(client, ops)
		err = s.Batch(kvs)
	}
	if err != nil && stop != nil {
		stop.Store(true)
	}
	m.h.doneBatch(b.ops, err)
	if mw != nil {
		mw.step()
	}
	return err
}

// writeOf returns s's write named name. It panics when none has it: the
// model recorded the call, so the first Open returned the write, and the
// reopen and the recovery refuse an Open whose Writes differ from that
// one's.
func writeOf(s KVStore, name string) *KVWrite {
	for i := range s.Writes {
		if s.Writes[i].Name == name {
			return &s.Writes[i]
		}
	}
	panic("crashtest: the store has no write named " + name)
}
