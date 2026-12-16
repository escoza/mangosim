package crashtest

import "sync"

// The op recorder: what the kit's models know about each store call, and
// the mark arithmetic that decides, for a crash after candidate k, which
// calls may have reached the disk image (started) and which must have
// (acked). The checkers are pure functions of this record, k and what the
// reopened store returns.

// opKind is what a recorded store call did.
type opKind uint8

const (
	opPut    opKind = iota + 1 // KV Put of one key
	opDelete                   // KV Delete of one key
	opSync                     // the store's Sync: acks every call that returned nil before it began
)

// noAck is op.ack of a call that is not acked (yet).
const noAck int64 = -1

// opState is how a recorded call ended.
type opState uint8

const (
	opPending opState = iota // the call has not returned (or panicked): its outcome is unknown
	opOK                     // the call returned nil
	opFailed                 // the call returned an error: its outcome is unknown, it is never acked
)

// op is one store call: its marks, how it ended and when it became acked.
// The marks are crash_mark() values: the host's candidate count (disk
// operations a crash may follow) at that moment.
type op struct {
	h        *history // the history that recorded it; done locks its mutex
	kind     opKind   // what the call did
	key      uint32   // KV key index; 0 for opSync
	version  uint32   // opPut: 1 + the puts on key recorded before it; 0 for every other kind
	write    string   // the write of KVStore.Writes whose call made it, named in every failure about it; "" a Put, a Delete or a Batch's op
	before   int64    // crash mark just before the call: the call's disk operations are candidates above it
	after    int64    // crash mark when the call returned; 0 while opPending
	state    opState  // how the call ended; opPending until done
	ack      int64    // crash mark at which the call became durable by the store's contract (at Sync: the earliest covering Sync's return); noAck = not acked
	unsynced bool     // atSync only: a Sync failed while the call waited for one, or the workload ended before the Sync that would have acked it; with no crash it is then acked only by a later Sync
	covers   []*op    // opSync: the calls that had returned nil, unacked, when it began; nil for every other kind
}

// history records the store calls of one workload, in call order. Its
// methods are safe from several goroutines.
type history struct {
	mu      sync.Mutex   // guards ops, pending and every op's after, state, ack and unsynced
	mark    func() int64 // the crash mark source: crashMark, or a test's fake
	atSync  bool         // durability is at Sync: a call that returns nil is acked by the next successful Sync, not by its return
	ops     []*op        // every recorded call, in the order it began
	pending []*op        // atSync only: calls that returned nil and no successful Sync has acked yet, in return order
}

// newHistory returns an empty history that reads marks from mark. atSync
// says the store's calls are durable only at a later successful Sync.
func newHistory(mark func() int64, atSync bool) *history {
	return &history{mark: mark, atSync: atSync}
}

// beginLocked records a call of kind that is about to be made; h.mu is held.
func (h *history) beginLocked(kind opKind) *op {
	o := &op{h: h, kind: kind, before: h.mark(), ack: noAck}
	if kind == opSync {
		o.covers = append([]*op(nil), h.pending...)
	}
	h.ops = append(h.ops, o)
	return o
}

// sync records a Sync call that is about to be made; done ends it.
func (h *history) sync() *op {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.beginLocked(opSync)
}

// beginAtLocked records a call of kind that is about to be made at before,
// a mark read once for several calls (a batch's); h.mu is held. A batch
// holds no Sync, so covers stays nil.
func (h *history) beginAtLocked(kind opKind, before int64) *op {
	o := &op{h: h, kind: kind, before: before, ack: noAck}
	h.ops = append(h.ops, o)
	return o
}

// done records that o's call returned err. A nil error acks the call at the
// return mark, or, with durability at Sync, leaves it for the next Sync; a
// successful Sync acks the calls it covers at its own return mark, keeping
// an earlier one (overlapping Syncs may lock here out of return order). An
// error leaves the call's outcome unknown and acks nothing; a failed Sync
// marks every call still waiting for a Sync unsynced. done panics on a call
// whose outcome is already recorded: one store call has one outcome.
func (o *op) done(err error) {
	h := o.h
	after := h.mark()
	h.mu.Lock()
	defer h.mu.Unlock()
	if o.state != opPending {
		panic("crashtest: Op.Done called twice")
	}
	o.after = after
	if err != nil {
		o.state = opFailed
		if o.kind == opSync {
			for _, c := range h.pending {
				c.unsynced = true
			}
		}
		return
	}
	o.state = opOK
	switch {
	case o.kind == opSync:
		for _, c := range o.covers {
			if c.ack == noAck || after < c.ack {
				c.ack = after
			}
		}
		h.pending = removeAcked(h.pending)
	case h.atSync:
		h.pending = append(h.pending, o)
	default:
		o.ack = after
	}
}

// removeAcked returns ops without the acked ones, in order.
func removeAcked(ops []*op) []*op {
	out := ops[:0]
	for _, o := range ops {
		if o.ack == noAck {
			out = append(out, o)
		}
	}
	return out
}

// doneBatch records that a Batch call's ops returned err, all at one mark:
// done per op would read a mark per op, and with several clients the mark
// can move between the calls, so the ops of one batch would ack apart. One
// mark before the mutex is taken, as done does; every op of the batch gets
// it as after. A nil error acks the whole batch as a Put's does: at after,
// or, with durability at Sync, at the next Sync that returns nil. An error
// leaves every op's outcome unknown and acks nothing. It panics on an op
// whose outcome is already recorded: one store call has one outcome.
func (h *history) doneBatch(ops []*op, err error) {
	after := h.mark()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, o := range ops {
		if o.state != opPending {
			panic("crashtest: Op.Done called twice")
		}
		o.after = after
		if err != nil {
			o.state = opFailed
		} else {
			o.state = opOK
		}
	}
	if err != nil {
		return
	}
	if h.atSync {
		h.pending = append(h.pending, ops...)
		return
	}
	for _, o := range ops {
		o.ack = after
	}
}

// unsynced marks every call still waiting for a Sync unsynced, as a failed
// Sync does (done): the workload ended before the Sync that would have
// acked the waiting calls, or the store's Close failed, so the store was
// never asked to make them durable and, with no crash, the check does not
// require them.
func (h *history) unsynced() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, c := range h.pending {
		c.unsynced = true
	}
}

// cut is where the power went: after candidate k, or nowhere. note, when
// set with no crash, names a check that ran at no crash of its own, in
// place of "no crash" in a message: a clean reopen's ("after clean reopen
// 2") or one of the reads that run while the store closes
// (kvWhileClosing).
type cut struct {
	crashed bool   // a crash was injected; false: the image is the disk as the workload left it
	k       int64  // the candidate the crash followed (>= 1); meaningful when crashed
	note    string // no crash: what the check that ran instead is called; "" the plain no-crash check
}

// cutOf reads the cut of a CrashRecover handle: the zero cut when no
// crash was injected.
func cutOf(c *Crash) cut {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.crashed {
		return cut{}
	}
	return cut{crashed: true, k: c.k}
}

// acked reports whether o must be in the image. After a crash: o was acked
// at a mark of at most k, so every disk operation its durability rests on
// is in the image. With no crash: o returned nil (nothing was lost, so a
// call the store took is there, whether or not a Sync followed it), unless
// it is unsynced: a Sync failed while o waited for one, or the workload
// ended before the Sync that would have acked it, and no later Sync acked
// it.
func (c cut) acked(o *op) bool {
	if !c.crashed {
		return o.state == opOK && (o.ack != noAck || !o.unsynced)
	}
	return o.ack != noAck && o.ack <= c.k
}

// started reports whether o may be in the image. After a crash: o began
// below k, so its first disk operation, candidate before+1, can be in it;
// or o is acked, which covers the call that began and was acked at k with no
// disk operation of its own (a delete of an absent key): it returned before
// the power went. With no crash: every recorded call.
func (c cut) started(o *op) bool {
	return !c.crashed || o.before < c.k || c.acked(o)
}
