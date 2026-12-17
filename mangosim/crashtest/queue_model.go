package crashtest

import (
	"fmt"
	"slices"
)

// The queue model: a FIFO queue with one pusher and one popper, and the
// check of what the reopened store holds against it. Messages are numbered
// 1, 2, 3, ... in push order; before the crash the pops that return a
// message return them in that order.
//
// For a cut the check allows the image to hold the messages x+1 .. y, for
// some x and y with A <= y <= S and 0 <= x <= T, where A is the last acked
// push, S the last started push and T the pops that may have removed a
// message; with durablePop also x >= Pa, the pops that certainly removed
// one. It accepts a drained run exactly when such an x and y exist.

// opPush and opPop are a queue Push and Pop. Their values are set apart
// from model.go's iota block, so this file adds kinds without editing it.
const (
	opPush opKind = 32
	opPop  opKind = 33
)

const (
	queueClient uint32 = 0 // the client in every message's header: one pusher
	queueKey    uint32 = 0 // the key index in every message's header: one queue
)

// queuePop is one recorded Pop: the call, with its marks, and what it
// returned.
type queuePop struct {
	o   *op    // the call, with its marks
	msg []byte // what the pop returned; nil when it returned no message or an error
	got bool   // the pop returned nil with a message
}

// queueModel is the queue reference model of one workload.
type queueModel struct {
	h      *history    // every call, with the marks; h.mu guards pushes, pops and every queuePop's msg and got
	seed   uint64      // the workload seed, in every message's header
	pushes []*op       // in call order: pushes[i] pushed message i+1 (its op.version)
	pops   []*queuePop // in call order
}

// newQueueModel returns an empty model of a workload with seed whose store
// calls read marks from mark; atSync: durability is at Sync.
func newQueueModel(seed uint64, mark func() int64, atSync bool) *queueModel {
	return &queueModel{h: newHistory(mark, atSync), seed: seed}
}

// push records a Push that is about to be made, and returns it with the
// message to push (size bytes, at least kvMinValue). A push after one that
// did not return nil is a workload bug: the workload stops at the first
// store error.
func (m *queueModel) push(size int) (*op, []byte) {
	m.h.mu.Lock()
	defer m.h.mu.Unlock()
	if n := len(m.pushes); n > 0 && m.pushes[n-1].state != opOK {
		panic("crashtest: push after a push that did not return nil")
	}
	o := m.h.beginLocked(opPush)
	o.version = uint32(len(m.pushes) + 1)
	m.pushes = append(m.pushes, o)
	return o, encodeValue(valueID{gen: kvGen, seed: m.seed, client: queueClient, key: queueKey, version: o.version}, size)
}

// pop records a Pop that is about to be made. A pop after one that did not
// return nil is a workload bug, as for push.
func (m *queueModel) pop() *queuePop {
	m.h.mu.Lock()
	defer m.h.mu.Unlock()
	if n := len(m.pops); n > 0 && m.pops[n-1].o.state != opOK {
		panic("crashtest: pop after a pop that did not return nil")
	}
	p := &queuePop{o: m.h.beginLocked(opPop)}
	m.pops = append(m.pops, p)
	return p
}

// done records that p's call returned msg, ok and err: ok says it returned
// nil with a message. It stores what the pop returned under h.mu, then ends
// the call outside it, because (*op).done takes the mutex itself.
func (p *queuePop) done(msg []byte, ok bool, err error) {
	h := p.o.h
	h.mu.Lock()
	p.msg = slices.Clone(msg)
	p.got = err == nil && ok
	h.mu.Unlock()
	p.o.done(err)
}

// check returns the violations of what the reopened store holds against the
// model at cut c, with drained the messages it holds in queue order. It
// checks in rule order and stops after the first stage that finds
// something: the pops' own results, then the drained run's prefix, then
// lost and resurrected messages.
func (m *queueModel) check(c cut, drained [][]byte, durablePop bool) []violation {
	m.h.mu.Lock()
	defer m.h.mu.Unlock()
	if v, ok := m.checkPopsLocked(c); ok {
		return []violation{v}
	}
	a, s, t, pa := m.boundsLocked(c)
	v, ok, first, last := m.checkDrainedLocked(c, drained, a, s, t)
	if ok {
		return []violation{v}
	}
	return m.checkLossLocked(c, len(drained) == 0, durablePop, a, t, pa, first, last)
}

// boundsLocked returns the numbers the check allows the image to hold: a,
// the last acked push; s, the last started push; t, the pops that are
// started and may have removed a message; pa, the pops that certainly
// removed one. 0 means none. An acked pop that returned a message counts in t
// also when it made no disk operation: the workload had that message before the
// power went, so the image may hold it or not, and its absence is no loss.
// h.mu is held.
func (m *queueModel) boundsLocked(c cut) (a, s, t, pa int) {
	for i, o := range m.pushes {
		if c.acked(o) {
			a = i + 1
		}
		if c.started(o) {
			s = i + 1
		}
	}
	for _, p := range m.pops {
		if p.got && c.acked(p.o) {
			pa++
		}
		if c.started(p.o) && (p.got || p.o.state != opOK) {
			t++
		}
	}
	return a, s, t, pa
}

// checkPopsLocked is the check's first stage: the pops that took a message
// must have taken 1, 2, 3, ... in order. It returns the first pop that
// breaks that and true, or false when every pop is consistent. h.mu is
// held.
func (m *queueModel) checkPopsLocked(c cut) (violation, bool) {
	took := 0 // the pops that took a message, so far
	for i, p := range m.pops {
		if !p.got {
			continue
		}
		took++
		subject := fmt.Sprintf("pop %06d", i+1)
		id, err := decodeValue(p.msg)
		if err != nil || id.gen != kvGen || id.seed != m.seed || id.client != queueClient || id.key != queueKey {
			return queueViolation(c, RulePrefixConsistency, subject, "returned bytes no push wrote"), true
		}
		if int(id.version) != took {
			return queueViolation(c, RulePrefixConsistency, subject, "returned message %d, want message %d", id.version, took), true
		}
	}
	return violation{}, false
}

// checkDrainedLocked is the check's second stage: the drained run must be a
// whole, prefix-consistent run of the pushes the cut allows. It returns the
// first message that breaks that and true, or false with the run's first
// and last message numbers (0 for an empty run). h.mu is held.
func (m *queueModel) checkDrainedLocked(c cut, drained [][]byte, a, s, t int) (violation, bool, int, int) {
	first, last, prev := 0, 0, 0
	for i, b := range drained {
		pos := i + 1
		subject := fmt.Sprintf("drained message %06d", pos)
		id, err := decodeValue(b)
		switch {
		case err != nil:
			return queueViolation(c, RulePrefixConsistency, subject, "holds bytes no push wrote (%v)", err), true, 0, 0
		case id.gen != kvGen || id.seed != m.seed || id.client != queueClient || id.key != queueKey:
			return queueViolation(c, RulePrefixConsistency, subject, "holds a message of another queue or run (gen %d, seed %d, client %d, key %d)", id.gen, id.seed, id.client, id.key), true, 0, 0
		case id.version == 0 || int(id.version) > len(m.pushes):
			return queueViolation(c, RulePrefixConsistency, subject, "holds message number %d, which the workload never pushed", id.version), true, 0, 0
		case pos > 1 && int(id.version) > prev+1:
			return queueViolation(c, RulePrefixConsistency, subject, "holds message %d after message %d (a hole)", id.version, prev), true, 0, 0
		case pos > 1 && int(id.version) < prev+1:
			return queueViolation(c, RulePrefixConsistency, subject, "holds message %d after message %d (a duplicate or a reorder)", id.version, prev), true, 0, 0
		case int(id.version) > s:
			return queueViolation(c, RulePrefixConsistency, subject, "holds message %d, whose push had not started", id.version), true, 0, 0
		}
		if pos == 1 {
			first = int(id.version)
		}
		last = int(id.version)
		prev = last
	}
	if first > 0 && first-1 > t && t+1 > a {
		return queueViolation(c, RulePrefixConsistency, "queue", "skips to message %d: message %d is missing and no started pop could have taken it (a hole at the head)", first, t+1), true, 0, 0
	}
	return violation{}, false, first, last
}

// checkLossLocked is the check's third stage: an acked push that is missing
// breaks acked-survives, and with durablePop an acked pop's message that is
// still there breaks no-resurrection. It returns every violation, sorted.
// h.mu is held.
func (m *queueModel) checkLossLocked(c cut, empty, durablePop bool, a, t, pa, first, last int) []violation {
	var vs []violation
	if empty {
		if a > t {
			vs = append(vs, queueViolation(c, RuleAckedSurvives, "queue", "is empty, want message %d: its push is acked and no started pop could have taken it", t+1))
		}
		return vs
	}
	if first-1 > t && t+1 <= a {
		vs = append(vs, queueViolation(c, RuleAckedSurvives, "queue", "starts at message %d, want message %d: its push is acked and no started pop could have taken it", first, t+1))
	}
	if last < a {
		vs = append(vs, queueViolation(c, RuleAckedSurvives, "queue", "ends at message %d, want at least message %d: its push is acked", last, a))
	}
	if durablePop && first-1 < pa {
		vs = append(vs, queueViolation(c, RuleNoResurrection, "queue", "delivers message %d again: its pop is acked", first))
	}
	sortViolations(vs)
	return vs
}

// livePops is the workload's own check of its Pops, on while Reopens or
// Maintain is: nothing can be read without removing it, so every Pop the
// workload makes between operations is judged at once, no crash having
// happened. The queue holds exactly the messages pushes delivered and pops
// have not taken, so a Pop that takes one takes message took+1, and an
// empty one leaves the queue empty exactly when every pushed message was
// taken: "empty" with a message left is acked-survives, a message an
// earlier Pop took is no-resurrection, and a later message or foreign bytes
// are prefix-consistency. The acked-survives rule applies with no crash as
// it does in cut.acked: nothing was lost to a power loss, so a call that
// returned nil is there — the message the model wants is one the store's
// own contract put in the queue, whether or not a Sync has covered it. It
// judges the pops recorded since *judged, stops
// at the first that breaks the order, and advances *judged and *took over
// the ones it judged, so a run judges each pop once. c names the check in
// the violation's detail: the last clean reopen's, once one has run, else
// the plain no-crash one.
func (m *queueModel) livePops(judged, took *int, c cut) (violation, bool) {
	m.h.mu.Lock()
	defer m.h.mu.Unlock()
	for i := *judged; i < len(m.pops); i++ {
		p := m.pops[i]
		*judged = i + 1
		if !p.got {
			if len(m.pushes) > *took {
				return queueViolation(c, RuleAckedSurvives, "queue", "is empty, want message %d: its push returned nil and no earlier pop took it", *took+1), true
			}
			continue
		}
		*took++
		subject := fmt.Sprintf("pop %06d", i+1)
		id, err := decodeValue(p.msg)
		switch {
		case err != nil || id.gen != kvGen || id.seed != m.seed || id.client != queueClient || id.key != queueKey:
			return queueViolation(c, RulePrefixConsistency, subject, "returned bytes no push wrote"), true
		case int(id.version) < *took:
			return queueViolation(c, RuleNoResurrection, subject, "returned message %d again, want message %d", id.version, *took), true
		case int(id.version) > *took:
			return queueViolation(c, RulePrefixConsistency, subject, "returned message %d, want message %d", id.version, *took), true
		}
	}
	return violation{}, false
}

// queueViolation builds one violation of rule on subject at cut c: format
// says what was read and what the model allowed, with no path and no
// address.
func queueViolation(c cut, rule, subject, format string, args ...any) violation {
	return violation{rule: rule, subject: subject, detail: fmt.Sprintf(format, args...) + "; " + c.String()}
}
