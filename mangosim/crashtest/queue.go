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
	// succeeds. With Maintain or Reopens on, Pop must return a pushed message
	// before that Sync too: a queue that shows its messages only at a commit
	// commits inside Push.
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

	// Maintain, when set, runs one maintenance pass: a compaction that
	// rewrites the queue's file and renames it, a cleanup of messages a
	// delivered Pop removed. It must not change which messages the queue
	// holds or their order. "Nothing to do" must return a nil error, not a
	// sentinel: a non-nil error ends the workload as a Push's error does.
	// Nil: the workload runs no pass.
	//
	// Experimental: may change in any 0.x release.
	Maintain func() error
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

	// Reopens is the number of clean reopens the workload runs between its
	// operations, at seeded points; 0, the default, runs none. At each, the
	// store is Synced (when it has Sync), closed and opened again on the
	// same directory; nothing is read there, because a queue's only read
	// removes what it reads. Instead every Pop the workload makes while
	// Reopens or Maintain is on is judged at once against the model, no
	// crash having happened: it returns the next message in push order, or
	// "empty" exactly when every pushed message was popped — "empty" with a
	// message left is acked-survives, a message an earlier Pop took is
	// no-resurrection, and a later message or foreign bytes are
	// prefix-consistency, each with the note "after clean reopen n" once n
	// has run. A reopen the Pops cannot see — the operation list may hold
	// none after the last point — the recovery check covers: it drains the
	// store and judges the drained run against the same model. At most 64,
	// and at most Ops: a value outside fails the test before anything is
	// opened. Above 0 it needs DurablePop: without it the store may deliver
	// a popped message again after a reopen, and the pops' order check
	// could not tell that from a bug.
	//
	// Experimental: may change in any 0.x release.
	Reopens int
}

// RunQueue opens the queue on a new directory, runs a seeded sequence of
// pushes, pops and (when the store has Sync) Syncs on it, closes it, and,
// inside CrashRecover, opens it again on what survived the power loss and
// drains it with Pop. The test fails with a message that starts with the rule
// the store broke (RuleOpensAfterCrash, then RuleReadableAfterCrash,
// RulePrefixConsistency, RuleAckedSurvives, and with DurablePop
// RuleNoResurrection), or with "crashtest: vacuous run" when the workload
// acked no push, or when under mangosim exec the store wrote nothing to the
// directory, so no crash could be injected. Reopens above 0 is refused
// without DurablePop, before anything is opened: without it the store may
// deliver a popped message again after a reopen, and the pops' order check
// could not tell that from a bug. A store call that returns an
// error ends the workload; under plain go test, where no fault is injected,
// it fails the test. RuleReadableAfterCrash needs a crash: with none, a Pop
// that errors on the reopen keeps the plain "crashtest: Pop after recovery"
// failure. With Sync, the calls the workload's early end left waiting for a
// Sync are not required, as after a failed Sync. The first log line names the
// shape, the generator version, the workload seed and durable-pop; every
// failure repeats the seed. A run that broke no rule and is not vacuous
// then writes after the recovery: three pushes through the recovered store
// value, its Sync, Close and a clean reopen, after which a drain must
// return the three in push order, after (without DurablePop) a re-delivered
// tail of the recovery's drained run, else the test fails with
// RuleWritesAfterRecovery (a call's error under a fault is only logged).
//
// Experimental: may change in any 0.x release.
func RunQueue(t TB, w QueueWorkload) {
	t.Helper()
	runQueue(t, w, kitHost{arm: crashArm, mark: crashMark, end: crashEnd, faulted: crashFaulted, seed: defaultSeed})
}

// queueClientStream is the PCG stream of queueGenerate: the queue has one
// workload goroutine, so one stream.
const queueClientStream = 0x7175657565776b31 // "queuewk1"

// The streams of the workload's gaps: each draws from a stream of its own,
// so the operation lists do not change when one is on.
const (
	queueMaintainStream = 0x7175656d61696e74 // "quemaint": the maintain points draw from PCG(seed, queueMaintainStream)
	queueReopenStream   = 0x717565726f70656e // "queropen": the reopen points draw from PCG(seed, queueReopenStream)
)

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
	reopens    int    // clean reopens between operations; 0 none
	sync       bool   // the store has Sync
}

// queueConfig is a queueInput with its defaults resolved and its seed drawn.
type queueConfig struct {
	seed       uint64 // the workload seed
	ops        int    // generated operations
	maxValue   int    // the largest message in bytes, at least kvMinValue
	sync       bool   // the store has Sync: the mix draws Syncs and a final Sync acks the tail
	durablePop bool   // a pop that returns nil is durable when it returns

	maintain    bool  // the store has Maintain: a pass runs at maintainPts; set from the first Open
	reopens     int   // clean reopens, at reopenPts
	maintainPts []int // the maintain points: operations completed, increasing; nil with no Maintain
	reopenPts   []int // the reopen points: operations completed, increasing; nil with none
}

// queueConfigOf checks w and resolves its defaults; it calls seed only when
// w.seed is 0, and only once w is valid.
func queueConfigOf(w queueInput, seed func() uint64) (queueConfig, error) {
	switch {
	case !w.open:
		return queueConfig{}, errors.New("crashtest: QueueWorkload.Open is nil")
	case w.ops < 0 || w.maxValue < 0:
		return queueConfig{}, fmt.Errorf("crashtest: QueueWorkload Ops %d, MaxValue %d: none may be negative", w.ops, w.maxValue)
	case w.reopens < 0:
		return queueConfig{}, fmt.Errorf("crashtest: QueueWorkload.Reopens %d: none may be negative", w.reopens)
	case w.ops > kvMaxOps:
		return queueConfig{}, fmt.Errorf("crashtest: QueueWorkload.Ops %d is above %d, the most operations", w.ops, int(kvMaxOps))
	case w.maxValue > kvMaxValue:
		return queueConfig{}, fmt.Errorf("crashtest: QueueWorkload.MaxValue %d is above %d, the largest record", w.maxValue, int(kvMaxValue))
	case !w.durablePop && w.reopens > 0:
		return queueConfig{}, errors.New("crashtest: QueueWorkload.Reopens above 0 needs DurablePop: without it the store may deliver a popped message again after a reopen, and the pops' order check could not tell that from a bug")
	}
	c := queueConfig{seed: w.seed, ops: w.ops, maxValue: w.maxValue, sync: w.sync, durablePop: w.durablePop, reopens: w.reopens}
	c.ops = cmpOr(c.ops, kvDefaultOps)
	c.maxValue = cmpOr(c.maxValue, kvDefaultMaxValue)
	c.maxValue = max(c.maxValue, kvMinValue) // the model's own floor
	switch {
	case c.reopens > kvMaxReopens:
		return queueConfig{}, fmt.Errorf("crashtest: QueueWorkload.Reopens %d is above %d, the most reopens", c.reopens, kvMaxReopens)
	case c.reopens > c.ops:
		return queueConfig{}, fmt.Errorf("crashtest: QueueWorkload.Reopens %d is above Ops %d, so a reopen would fall outside the workload", c.reopens, c.ops)
	}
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
		reopens:    w.Reopens,
	}, h.seed)
	if err != nil {
		t.Fatalf("%v", err)
	}
	var m *queueModel
	var ce *callErr // the store call's error that ended the workload, nil when it ran to its end
	crashRecover(t, func(cr *Crash) { m, ce = queueWrite(t, w.Open, h, &c, cr.Dir) },
		func(cr *Crash) { queueRecover(t, w.Open, h, &c, m, ce, cr) }, h.arm, h.end)
}

// queueRun is one write phase's state: the store value in use, the model,
// and what the workload's gaps need. The queue has one pusher and one
// popper on one goroutine, so all of it runs on the calling goroutine: no
// client stops between operations, and no points goroutine runs the gaps.
type queueRun struct {
	h        kitHost                          // the crash scope's calls, crash_faulted and the seed source
	c        *queueConfig                     // the resolved workload, with its sync, maintain and points set
	dir      string                           // the directory under test, scrubbed out of every message
	open     func(string) (QueueStore, error) // the workload's Open, for every reopen
	m        *queueModel                      // the model of the calls recorded so far
	s        QueueStore                       // the store value in use, replaced by every clean reopen
	judge    bool                             // every Pop is judged as it returns: Reopens or Maintain is on
	judged   int                              // the pops livePops has judged
	took     int                              // the judged pops that took a message
	reopened int                              // the last clean reopen's number, for a judged pop's note; 0 none
	dead     bool                             // a reopen's Open failed, or a refusal ended the run: no store value was adopted, the phase is over
	bnds     []kvBoundary                     // the maintain and reopen points, increasing
	bi       int                              // the next boundary

	fatal string      // a refusal a reopen recorded; queueWrite raises it; "" none
	ce    *callErr    // the first store call's error that ended the workload
	vios  []violation // the wrong reopen checks and the wrong pops, in find order
}

// init draws the gap points and builds the boundary list. The points come
// from streams of their own, so the operation list does not change, and are
// drawn only when the feature they serve is on.
func (r *queueRun) init() {
	if r.c.maintain {
		r.c.maintainPts = kvPoints(r.c.seed, queueMaintainStream, max(2, r.c.ops/kvMaintainEvery), r.c.ops)
	}
	if r.c.reopens > 0 {
		r.c.reopenPts = kvPoints(r.c.seed, queueReopenStream, r.c.reopens, r.c.ops)
	}
	r.bnds = kvBoundaries(r.c.maintainPts, r.c.reopenPts)
	r.judge = r.c.maintain || r.c.reopens > 0
}

// end records the first store call's error that ends the workload, with
// crash_faulted's answer at it, and returns it: the second error finds the
// first recorded and returns that. It logs nothing: queueWrite logs a
// faulted error from the phase, and a no-fault error fails through
// failCallErr after the recovery check.
func (r *queueRun) end(msg string) *callErr {
	if r.ce == nil {
		r.ce = callErrOf(r.h, msg)
	}
	return r.ce
}

// refuse records a refusal that fails the test whatever the host answers —
// the reopen returned a QueueStore that misses a required func, or whose
// Maintain differs from the first Open's — and marks the phase over: no
// store value was adopted, so nothing closes or reads one. reopen runs on
// the calling goroutine, so queueWrite raises the refusal once the workload
// and the close are done.
func (r *queueRun) refuse(msg string) {
	if r.fatal == "" {
		r.fatal = msg
	}
	r.dead = true
}

// bad records the first wrong pop or wrong reopen check: it stops the
// workload, since the store broke a rule and the rest of the run judges
// nothing new. queueWrite reports it once nothing runs on the store.
func (r *queueRun) bad(v violation) {
	if r.ce == nil && len(r.vios) == 0 {
		r.vios = append(r.vios, v)
	}
}

// stopped reports whether the phase is over: a store call's error was
// recorded, a refusal ended it, or a wrong pop or reopen check was found.
func (r *queueRun) stopped() bool { return r.ce != nil || r.dead || len(r.vios) > 0 }

// reopenNote names the check a judged pop rides on: the last clean reopen
// rebuilt the store the pop reads, so the pops since judge that rebuild;
// before the first reopen the judgment is the plain no-crash one.
func (r *queueRun) reopenNote() string {
	if r.reopened == 0 {
		return ""
	}
	return fmt.Sprintf("after clean reopen %d", r.reopened)
}

// inline runs the workload's operation list on the calling goroutine, with
// a maintain pass and a clean reopen between operations at their points,
// and every Pop judged as it returns while the judging is on.
func (r *queueRun) inline() {
	ops := queueGenerate(*r.c)
	for i, g := range ops {
		if r.stopped() {
			return
		}
		if err := queueDo(r.m, r.s, g); err != nil {
			r.end(fmt.Sprintf("op %d of %d (%s) returned an error, so the workload ended there: %s", i+1, len(ops), g, scrub(err, r.dir)))
			return
		}
		if g.kind == opPop && r.judge {
			if v, ok := r.m.livePops(&r.judged, &r.took, cut{note: r.reopenNote()}); ok {
				r.bad(v)
			}
		}
		for r.bi < len(r.bnds) && r.bnds[r.bi].op <= i+1 {
			b := r.bnds[r.bi]
			r.bi++
			if b.maintain {
				if e := r.maintain(b.op); e != nil || r.stopped() {
					return
				}
			}
			if b.reopen > 0 {
				if e := r.reopen(b.reopen, b.op); e != nil || r.stopped() {
					return
				}
			}
		}
	}
}

// maintain runs one maintenance pass on the store. Its error ends the
// workload for the verdict a store call's error gets.
func (r *queueRun) maintain(op int) *callErr {
	if r.stopped() {
		return nil
	}
	if err := r.s.Maintain(); err != nil {
		return r.end(fmt.Sprintf("maintain at op %d of %d returned an error, so the workload ended there: %s", op, r.c.ops, scrub(err, r.dir)))
	}
	return nil
}

// reopen runs clean reopen n, after op completed operations: when the store
// has Sync, a recorded Sync; Close; Open on the same directory; and the
// refusals. Nothing is read: a queue's only read removes what it reads, so
// the check rides on the pops that follow (inline). An error from this
// Sync, Close or Open ends the workload for the verdict a store call's
// error gets; a QueueStore that misses a required func, or whose Maintain
// differs from the first Open's, is a refusal (refuse), raised by
// queueWrite.
func (r *queueRun) reopen(n, op int) *callErr {
	if r.stopped() {
		return nil
	}
	if r.c.sync {
		o := r.m.h.sync()
		err := r.s.Sync()
		o.done(err)
		if err != nil {
			return r.end(fmt.Sprintf("Sync before clean reopen %d at op %d of %d: %s", n, op, r.c.ops, scrub(err, r.dir)))
		}
	}
	if err := r.s.Close(); err != nil {
		return r.end(fmt.Sprintf("Close before clean reopen %d at op %d of %d: %s", n, op, r.c.ops, scrub(err, r.dir)))
	}
	s, err := openQueue(r.open, r.dir)
	if err != nil {
		r.dead = true
		return r.end(fmt.Sprintf("Open after clean reopen %d at op %d of %d: %s", n, op, r.c.ops, scrub(err, r.dir)))
	}
	if f := s.missing(); f != "" {
		r.dead = true
		r.refuse(fmt.Sprintf("the reopen returned a QueueStore with no %s", f))
		return nil
	}
	if (s.Maintain != nil) != r.c.maintain {
		r.dead = true
		r.refuse(fmt.Sprintf("the reopen returned a QueueStore whose Maintain is %s, the first Open's was %s", maintainName(s.Maintain != nil), maintainName(r.c.maintain)))
		return nil
	}
	r.s = s
	r.reopened = n
	return nil
}

// queueWrite opens the queue on dir, runs the workload on it, closes it, and
// returns the model of what it did and, when a store call's error ended it
// early, the verdict it gets. It sets c.sync and c.maintain from the store.
// With Sync, the calls still waiting for a Sync when the workload and Close
// are done are left unsynced (history.unsynced).
func queueWrite(t TB, open func(string) (QueueStore, error), h kitHost, c *queueConfig, dir string) (m *queueModel, ce *callErr) {
	s, err := openQueue(open, dir)
	if err != nil {
		t.Fatalf("crashtest: Open before the workload: %s (seed=%d)", scrub(err, dir), c.seed)
	}
	if f := s.missing(); f != "" {
		t.Fatalf("crashtest: Open returned a QueueStore with no %s (seed=%d)", f, c.seed)
	}
	c.maintain = s.Maintain != nil
	c.sync = s.Sync != nil
	sync := "call"
	if c.sync {
		sync = "Sync"
	}
	t.Logf("crashtest: queue workload gen=%d seed=%d ops=%d maxvalue=%d sync=%s durable-pop=%v", kvGen, c.seed, c.ops, c.maxValue, sync, c.durablePop)
	m = newQueueModel(c.seed, h.mark, c.sync)
	r := &queueRun{h: h, c: c, dir: dir, open: open, m: m, s: s}
	r.init()
	r.inline()
	if r.fatal != "" {
		// A refusal a reopen recorded: it is raised here, once the workload
		// is over and nothing runs on the store.
		t.Fatalf("crashtest: %s (seed=%d)", r.fatal, c.seed)
	}
	if !r.dead {
		if err := r.s.Close(); err != nil {
			msg := "Close after the workload: " + scrub(err, dir)
			if r.ce == nil {
				r.end(msg)
			} else if r.ce.faulted {
				t.Logf("crashtest: %s", msg)
			}
		}
	}
	if r.ce != nil && r.ce.faulted {
		// Under a fault that can fail a call, the error only ends the
		// workload; an injected disk error may have caused it.
		t.Logf("crashtest: %s", r.ce.msg)
	}
	if len(r.vios) > 0 {
		for _, l := range violationLines(r.vios) {
			t.Logf("crashtest: %s", l)
		}
		if v, ok := failing(r.vios); ok {
			reportViolation(t, v, c.seed)
		}
	}
	if c.sync {
		// A call still waiting for a Sync is there because the workload
		// ended before the Sync that would have acked it (a store call's
		// error), so the store was never asked to make it durable and a
		// failed Close may have lost it: as after a failed Sync, it is
		// unsynced. A workload that ran to its end has none left.
		m.h.unsynced()
	}
	return m, r.ce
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
// be injected; ce is the store call's error that ended the workload, nil when
// it ran to its end. A no-fault error fails after all of that found nothing, as
// a native run's does. A run that passed all of that, and whose drain
// reached the empty queue, then takes the write-after-recovery step
// (after.go): three pushes before the Close, and a clean reopen after it,
// judged under RuleWritesAfterRecovery.
func queueRecover(t TB, open func(string) (QueueStore, error), h kitHost, c *queueConfig, m *queueModel, ce *callErr, cr *Crash) {
	cu := cutOf(cr)
	s, err := openQueue(open, cr.Dir)
	if err != nil {
		reportViolation(t, violation{rule: RuleOpensAfterCrash, subject: "Open", detail: scrub(err, cr.Dir) + "; " + cu.String()}, c.seed)
	}
	if f := s.missing(); f != "" {
		t.Fatalf("crashtest: the reopen returned a QueueStore with no %s (seed=%d)", f, c.seed)
	}
	var drained [][]byte
	emptied := false // the drain reached the empty queue, not the bound
	for {
		msg, ok, err := s.Pop()
		if err != nil {
			if !cu.crashed {
				t.Fatalf("crashtest: Pop after recovery: %s; %s (seed=%d)", scrub(err, cr.Dir), cu, c.seed)
			}
			// Pop fails as a whole: one violation of the one read, and the
			// partly drained messages are not judged — an undrained message
			// is not a lost one.
			reportViolation(t, violation{rule: RuleReadableAfterCrash, subject: "Pop", detail: scrub(err, cr.Dir) + "; " + cu.String()}, c.seed)
		}
		if !ok {
			emptied = true
			break
		}
		drained = append(drained, slices.Clone(msg))
		if len(drained) >= len(m.pushes)+1 {
			break
		}
	}
	vs := m.check(cu, drained, c.durablePop)
	var after *afterRun // the write-after-recovery step, nil when it does not run; a drain cut by its bound left messages it cannot account for
	if afterDue(vs, ackedPush(m) && emptied, cr, ce) {
		after = writeAfterRecovery(t, h, &queueAfter{open: open, dir: cr.Dir, s: s, drained: drained, seed: c.seed, maxValue: c.maxValue, durablePop: c.durablePop}, cu, cr.Dir, c.seed)
	}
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
		if ce != nil {
			why += "; " + ce.msg
		}
		t.Fatalf("crashtest: vacuous run: the workload acked no push, so nothing was checked (%s) (seed=%d)", why, c.seed)
	}
	if cr.nothingWritten() {
		t.Fatalf("crashtest: vacuous run: the store wrote nothing to the directory it was opened on, so the host had no disk operation to crash after and no crash was injected; only the uncrashed store was checked (seed=%d)", c.seed)
	}
	if ce != nil && !ce.faulted {
		failCallErr(t, *ce, c.seed)
	}
	if cerr != nil {
		if h.faulted() {
			t.Logf("crashtest: Close after the check: %s", scrub(cerr, cr.Dir))
		} else {
			failCallErr(t, callErr{msg: "Close after the check: " + scrub(cerr, cr.Dir), faulted: false}, c.seed)
		}
	}
	after.verify(cerr == nil)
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
