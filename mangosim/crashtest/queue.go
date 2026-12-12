package crashtest

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
)

// The queue workload: a seeded sequence of pushes, pops and Syncs on a store
// the user's Open returns, recorded in the queue model (queue_model.go), cut
// by CrashRecover, and checked against what the reopened store drains. Pushes
// and pops run on one goroutine in the seeded order; a separate pusher and
// popper goroutine, as KV's clients have, come later.

// QueueStore is the FIFO queue under test, as a value of funcs over one
// open store. Push, Pop and Close are required; Sync is optional.
//
// Experimental: may change in any 0.x release.
type QueueStore struct {
	// Push adds one message to the tail of the queue. A nil error acks the
	// call: by the store's contract the message survives a power loss from its
	// return on, or, when Sync is set, from the return of the next Sync that
	// succeeds.
	//
	// Experimental: may change in any 0.x release.
	Push func(msg []byte) error

	// Pop removes and returns the head message of the queue. ok false with a
	// nil error means the queue is empty. With QueueWorkload.DurablePop, a Pop
	// that returned a message removed it durably from its return on, or, when
	// Sync is set, from the return of the next Sync that succeeds.
	//
	// Experimental: may change in any 0.x release.
	Pop func() (msg []byte, ok bool, err error)

	// Close closes the store.
	//
	// Experimental: may change in any 0.x release.
	Close func() error

	// Sync, when set, is where the store's durability is: a Push (and with
	// DurablePop, a Pop that returned a message) that returned nil is durable
	// once a later Sync returns nil. Nil: each call is durable when it returns
	// nil.
	//
	// Experimental: may change in any 0.x release.
	Sync func() error
}

// QueueWorkload is what RunQueue runs: how to open the store, the size of the
// seeded workload, and whether Pop removals are durable. The zero value of
// each number is its default.
//
// Experimental: may change in any 0.x release.
type QueueWorkload struct {
	// Open opens the store kept in dir, which RunQueue made: empty on the
	// first call, and holding what survived the power loss on the second.
	// Required.
	//
	// Experimental: may change in any 0.x release.
	Open func(dir string) (QueueStore, error)

	// Ops is the number of generated operations; 0 means 200. At most
	// 1048576: a larger value fails the test before anything is opened.
	//
	// Experimental: may change in any 0.x release.
	Ops int

	// MaxValue is the largest message in bytes; 0 means 512, and at most
	// 1048576: a larger value fails the test before anything is opened. A
	// message is at least 33 bytes (the model's floor), and a smaller MaxValue
	// is raised to it.
	//
	// Experimental: may change in any 0.x release.
	MaxValue int

	// Seed is the workload seed. 0: under mangosim exec a value drawn from
	// the run's seed, so each seed runs another workload and a replay the
	// same one; under plain go test, 1.
	//
	// Experimental: may change in any 0.x release.
	Seed uint64

	// DurablePop says the store's contract promises a Pop that returned a
	// message removed it durably (at its return, or with Sync at the next Sync
	// that returns nil); then a re-delivered acked pop fails
	// RuleNoResurrection. False: at-least-once delivery after a crash is
	// allowed, so an acked pop's message may appear again on recovery.
	//
	// Experimental: may change in any 0.x release.
	DurablePop bool
}

// RunQueue opens the queue on a new directory, runs a seeded sequence of
// pushes, pops and (when the store has Sync) Syncs on it, closes it, and,
// inside CrashRecover, opens it again on what survived the power loss and
// drains it with Pop. The test fails with a message that starts with the rule
// the store broke (RuleOpensAfterCrash, then RulePrefixConsistency,
// RuleAckedSurvives, and with DurablePop RuleNoResurrection), or with
// "crashtest: vacuous run" when the workload acked no push, or when under
// mangosim exec the store wrote nothing to the directory, so no crash could be
// injected. A store call that returns an error ends the workload; under plain
// go test, where no fault is injected, it fails the test. With Sync, the calls
// the workload's early end left waiting for a Sync are not required, as after
// a failed Sync. The first log line names the shape, the generator version,
// the workload seed and durable-pop; every failure repeats the seed.
//
// Experimental: may change in any 0.x release.
func RunQueue(t TB, w QueueWorkload) {
	t.Helper()
	runQueue(t, w, kitHost{arm: crashArm, mark: crashMark, end: crashEnd, native: native, seed: defaultSeed})
}

// queueClientStream is the PCG stream of queueGenerate: the queue has one
// workload goroutine, so one stream.
const queueClientStream = 0x7175657565776b31 // "queuewk1"

// queueMix is generator version kvGen's op mix: the kinds in the order a
// kind draw indexes them, with their weights. opSync is left out for a store
// with no Sync. A change here is a change of kvGen.
var queueMix = [...]struct {
	kind   opKind // what the drawn operation does
	weight int    // its share of the draws
}{{opPush, 6}, {opPop, 3}, {opSync, 1}}

// queueInput is what the user's QueueWorkload says, as queueConfigOf reads
// it: RunQueue fills it from the exported type.
type queueInput struct {
	open       bool   // the user's Open is set
	ops        int    // generated operations; 0 means 200
	maxValue   int    // the largest message in bytes; 0 means 512, and any value below kvMinValue is raised to kvMinValue
	seed       uint64 // the workload seed; 0 means the seed is drawn
	durablePop bool   // a pop that returns nil is durable when it returns
	sync       bool   // the store has Sync
}

// queueConfig is a queueInput with its defaults resolved and its seed drawn.
type queueConfig struct {
	seed       uint64 // the workload seed
	ops        int    // generated operations
	maxValue   int    // the largest message in bytes, at least kvMinValue
	sync       bool   // the store has Sync: the mix draws Syncs and a final Sync acks the tail
	durablePop bool   // a pop that returns nil is durable when it returns
}

// queueConfigOf checks w and resolves its defaults; it calls seed only when
// w.seed is 0, and only once w is valid.
func queueConfigOf(w queueInput, seed func() uint64) (queueConfig, error) {
	switch {
	case !w.open:
		return queueConfig{}, errors.New("crashtest: QueueWorkload.Open is nil")
	case w.ops < 0 || w.maxValue < 0:
		return queueConfig{}, fmt.Errorf("crashtest: QueueWorkload Ops %d, MaxValue %d: none may be negative", w.ops, w.maxValue)
	case w.ops > kvMaxOps:
		return queueConfig{}, fmt.Errorf("crashtest: QueueWorkload.Ops %d is above %d, the most operations", w.ops, int(kvMaxOps))
	case w.maxValue > kvMaxValue:
		return queueConfig{}, fmt.Errorf("crashtest: QueueWorkload.MaxValue %d is above %d, the largest record", w.maxValue, int(kvMaxValue))
	}
	c := queueConfig{seed: w.seed, ops: w.ops, maxValue: w.maxValue, sync: w.sync, durablePop: w.durablePop}
	c.ops = cmpOr(c.ops, kvDefaultOps)
	c.maxValue = cmpOr(c.maxValue, kvDefaultMaxValue)
	c.maxValue = max(c.maxValue, kvMinValue) // the model's own floor
	if c.seed == 0 {
		c.seed = seed()
	}
	return c, nil
}

// queueGenOp is one generated operation.
type queueGenOp struct {
	kind opKind // opPush, opPop or opSync
	size int    // opPush: the message's length; 0 for opPop and opSync
}

// String names g for the golden file and a message.
func (g queueGenOp) String() string {
	switch g.kind {
	case opPush:
		return fmt.Sprintf("push %d", g.size)
	case opPop:
		return "pop"
	}
	return "sync"
}

// queueGenerate is the operation list for c: per operation a kind draw from
// the client's stream, then, for a push only, a size draw. With Sync a final
// Sync follows, so a correct store acks its tail.
func queueGenerate(c queueConfig) []queueGenOp {
	r := rand.New(rand.NewPCG(c.seed, queueClientStream))
	total := 0
	for _, m := range queueMix {
		if m.kind != opSync || c.sync {
			total += m.weight
		}
	}
	ops := make([]queueGenOp, 0, c.ops+1)
	for range c.ops {
		w := r.IntN(total)
		var g queueGenOp
		for _, m := range queueMix {
			if w < m.weight {
				g.kind = m.kind
				break
			}
			w -= m.weight
		}
		if g.kind == opPush {
			g.size = kvMinValue + r.IntN(c.maxValue-kvMinValue+1)
		}
		ops = append(ops, g)
	}
	if c.sync {
		ops = append(ops, queueGenOp{kind: opSync})
	}
	return ops
}

// runQueue is RunQueue on host h.
func runQueue(t TB, w QueueWorkload, h kitHost) {
	t.Helper()
	c, err := queueConfigOf(queueInput{
		open:       w.Open != nil,
		ops:        w.Ops,
		maxValue:   w.MaxValue,
		seed:       w.Seed,
		durablePop: w.DurablePop,
	}, h.seed)
	if err != nil {
		t.Fatalf("%v", err)
	}
	var m *queueModel
	var ended string // why the workload ended early; "" when it ran to its end
	crashRecover(t, func(cr *Crash) { m, ended = queueWrite(t, w.Open, h, &c, cr.Dir) },
		func(cr *Crash) { queueRecover(t, w.Open, h, c, m, ended, cr) }, h.arm, h.end)
}

// queueWrite opens the queue on dir, runs the workload on it, closes it, and
// returns the model of what it did and, when a store call's error ended it
// early, why. It sets c.sync from the store. With Sync, the calls still
// waiting for a Sync when the workload and Close are done are left unsynced
// (history.unsynced).
func queueWrite(t TB, open func(string) (QueueStore, error), h kitHost, c *queueConfig, dir string) (m *queueModel, ended string) {
	s, err := openQueue(open, dir)
	if err != nil {
		t.Fatalf("crashtest: Open before the workload: %s (seed=%d)", scrub(err, dir), c.seed)
	}
	if f := s.missing(); f != "" {
		t.Fatalf("crashtest: Open returned a QueueStore with no %s (seed=%d)", f, c.seed)
	}
	c.sync = s.Sync != nil
	sync := "call"
	if c.sync {
		sync = "Sync"
	}
	t.Logf("crashtest: queue workload gen=%d seed=%d ops=%d maxvalue=%d sync=%s durable-pop=%v", kvGen, c.seed, c.ops, c.maxValue, sync, c.durablePop)
	m = newQueueModel(c.seed, h.mark, c.sync)
	ops := queueGenerate(*c)
	for i, g := range ops {
		if err := queueDo(m, s, g); err != nil {
			ended = fmt.Sprintf("op %d of %d (%s) returned an error, so the workload ended there: %s", i+1, len(ops), g, scrub(err, dir))
			if h.native {
				t.Fatalf("crashtest: %s (seed=%d)", ended, c.seed)
			}
			t.Logf("crashtest: %s", ended)
			break
		}
	}
	if err := s.Close(); err != nil {
		storeErr(t, h, "Close after the workload: "+scrub(err, dir), c.seed)
	}
	if c.sync {
		// A call still waiting for a Sync is there because the workload
		// ended before the Sync that would have acked it (a store call's
		// error), so the store was never asked to make it durable and a
		// failed Close may have lost it: as after a failed Sync, it is
		// unsynced. A workload that ran to its end has none left.
		m.h.unsynced()
	}
	return m, ended
}

// queueDo makes g's store call, recorded in m.
func queueDo(m *queueModel, s QueueStore, g queueGenOp) error {
	switch g.kind {
	case opPush:
		o, msg := m.push(g.size)
		err := s.Push(msg)
		o.done(err)
		return err
	case opPop:
		p := m.pop()
		msg, ok, err := s.Pop()
		p.done(msg, ok, err)
		return err
	default:
		o := m.h.sync()
		err := s.Sync()
		o.done(err)
		return err
	}
}

// queueRecover opens the queue again on what survived, drains it with Pop (at
// most len(m.pushes)+1 calls so a store that never empties cannot hang the
// test), and fails t on the first broken rule, else on a vacuous run: no push
// acked, or (under mangosim exec) a store that wrote nothing, so no crash could
// be injected; ended is queueWrite's.
func queueRecover(t TB, open func(string) (QueueStore, error), h kitHost, c queueConfig, m *queueModel, ended string, cr *Crash) {
	cu := cutOf(cr)
	s, err := openQueue(open, cr.Dir)
	if err != nil {
		reportViolation(t, violation{rule: RuleOpensAfterCrash, subject: "Open", detail: scrub(err, cr.Dir) + "; " + cu.String()}, c.seed)
	}
	if f := s.missing(); f != "" {
		t.Fatalf("crashtest: the reopen returned a QueueStore with no %s (seed=%d)", f, c.seed)
	}
	var drained [][]byte
	for {
		msg, ok, err := s.Pop()
		if err != nil {
			t.Fatalf("crashtest: Pop after recovery: %s; %s (seed=%d)", scrub(err, cr.Dir), cu, c.seed)
		}
		if !ok {
			break
		}
		drained = append(drained, slices.Clone(msg))
		if len(drained) >= len(m.pushes)+1 {
			break
		}
	}
	vs := m.check(cu, drained, c.durablePop)
	cerr := s.Close()
	for _, l := range violationLines(vs) {
		t.Logf("crashtest: %s", l)
	}
	if v, ok := failing(vs); ok {
		reportViolation(t, v, c.seed)
	}
	if !ackedPush(m) {
		why := "no Push returned nil"
		if c.sync {
			why = "no Sync returned nil after a Push that did"
		}
		if ended != "" {
			why += "; " + ended
		}
		t.Fatalf("crashtest: vacuous run: the workload acked no push, so nothing was checked (%s) (seed=%d)", why, c.seed)
	}
	if cr.nothingWritten() {
		t.Fatalf("crashtest: vacuous run: the store wrote nothing to the directory it was opened on, so the host had no disk operation to crash after and no crash was injected; only the uncrashed store was checked (seed=%d)", c.seed)
	}
	if cerr != nil {
		storeErr(t, h, "Close after the check: "+scrub(cerr, cr.Dir), c.seed)
	}
}

// ackedPush reports whether any Push of m was acked by the store's contract: a
// run that acked no push checked no queue rule, even if empty Pops or a Sync
// returned nil. It ignores the crash cut: a crash before the first ack is a
// real case that the check passes, not a vacuous run.
func ackedPush(m *queueModel) bool {
	m.h.mu.Lock()
	defer m.h.mu.Unlock()
	for _, o := range m.pushes {
		if o.ack != noAck {
			return true
		}
	}
	return false
}

// openQueue calls open on dir, turning a panic into an error.
func openQueue(open func(string) (QueueStore, error), dir string) (s QueueStore, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	return open(dir)
}

// missing names the first required field of s that is nil, or "".
func (s QueueStore) missing() string {
	switch {
	case s.Push == nil:
		return "Push"
	case s.Pop == nil:
		return "Pop"
	case s.Close == nil:
		return "Close"
	}
	return ""
}
