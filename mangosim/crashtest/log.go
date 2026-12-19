package crashtest

import (
	"errors"
	"fmt"
	"math/rand/v2"
)

// The append-log workload: a seeded sequence of appends and Syncs on a store
// the user's Open returns, recorded in the log model, cut by CrashRecover,
// and checked against what the store returns after it is opened again.

// LogStore is the append-only log under test, as a value of funcs over one
// open store. Append, Records and Close are required; Sync is optional.
//
// Experimental: may change in any 0.x release.
type LogStore struct {
	// Append appends one record. A nil error acks the call: by the store's
	// contract the record survives a power loss from its return on, or,
	// when Sync is set, from the return of the next Sync that succeeds.
	//
	// Experimental: may change in any 0.x release.
	Append func(rec []byte) error

	// Records returns every record the log holds, in append order.
	//
	// Experimental: may change in any 0.x release.
	Records func() ([][]byte, error)

	// Close closes the store.
	//
	// Experimental: may change in any 0.x release.
	Close func() error

	// Sync, when set, is where the store's durability is: an Append that
	// returned nil survives a power loss once a later Sync returns nil.
	// Nil: each call is durable when it returns nil.
	//
	// Experimental: may change in any 0.x release.
	Sync func() error

	// Maintain, when set, runs one maintenance pass: a compaction that
	// rewrites a segment file and renames it. It must not change what
	// Records returns: no pass drops a record the workload appended,
	// whatever its durability — a store whose maintenance drops old records
	// must not wire that here. "Nothing to do" must return a nil error, not
	// a sentinel: a non-nil error ends the workload as an Append's error
	// does. Nil: the workload runs no pass.
	//
	// Experimental: may change in any 0.x release.
	Maintain func() error
}

// LogWorkload is what RunLog runs: how to open the store, and the size of
// the seeded workload. The zero value of each number is its default.
//
// Experimental: may change in any 0.x release.
type LogWorkload struct {
	// Open opens the store kept in dir, which RunLog made: empty on the
	// first call, and holding what survived the power loss on the second.
	// Required.
	//
	// Experimental: may change in any 0.x release.
	Open func(dir string) (LogStore, error)

	// Ops is the number of generated operations; 0 means 200. At most
	// 1048576: a larger value fails the test before anything is opened.
	//
	// Experimental: may change in any 0.x release.
	Ops int

	// MaxValue is the largest record in bytes; 0 means 512, and at most
	// 1048576: a larger value fails the test before anything is opened. A
	// record is at least 33 bytes (the model's floor), and a smaller
	// MaxValue is raised to it.
	//
	// Experimental: may change in any 0.x release.
	MaxValue int

	// Seed is the workload seed. 0: under mangosim exec a value drawn from
	// the run's seed, so each seed runs another workload and a replay the
	// same one; under plain go test, 1.
	//
	// Experimental: may change in any 0.x release.
	Seed uint64

	// Reopens is the number of clean reopens the workload runs between its
	// operations, at seeded points; 0, the default, runs none. At each, the
	// store is Synced (when it has Sync), closed, opened again on the same
	// directory, and Records is read and checked exactly: no crash
	// happened, so the last call that returned nil decides. At most 64, and
	// at most Ops: a value outside fails the test before anything is
	// opened.
	//
	// Experimental: may change in any 0.x release.
	Reopens int
}

// RunLog opens the log on a new directory, runs a seeded sequence of
// appends and (when the store has Sync) Syncs on it, closes it, and, inside
// CrashRecover, opens it again on what survived the power loss and reads
// back every record it appended. The test fails with a message that starts
// with the rule the store broke (RuleOpensAfterCrash, then
// RuleReadableAfterCrash, RulePrefixConsistency, RuleAckedSurvives, and,
// after a read-back that broke none, RuleWritesAfterRecovery: three
// appends on the recovered store, a Sync, Close and a clean reopen must
// keep the recovered records and add the three), or
// with "crashtest: vacuous run" when the workload acked no operation, or
// when under mangosim exec the store wrote nothing to the directory, so no
// crash could be injected. A store call that returns an error ends the
// workload; under plain go test, where no fault is injected, it fails the
// test. RuleReadableAfterCrash needs a crash: with none, a Records that
// errors on the reopen keeps the plain "crashtest: Records after recovery"
// failure. With Sync, the calls the workload's early end left waiting for a
// Sync are not required, as after a failed Sync. The first log line names
// the shape, the generator version and the workload seed; every failure
// repeats the seed.
//
// Experimental: may change in any 0.x release.
func RunLog(t TB, w LogWorkload) {
	t.Helper()
	runLog(t, w, kitHost{arm: crashArm, mark: crashMark, end: crashEnd, faulted: crashFaulted, seed: defaultSeed})
}

// logClientStream is the PCG stream of logGenerate: the log has one
// appender, so one stream.
const logClientStream = 0x6c6f67776f726b31 // "logwork1"

// The streams of the workload's gaps: each draws from a stream of its own,
// so the operation lists do not change when one is on.
const (
	logMaintainStream = 0x6c6f676d61696e74 // "logmaint": the maintain points draw from PCG(seed, logMaintainStream)
	logReopenStream   = 0x6c6f67726f70656e // "logropen": the reopen points draw from PCG(seed, logReopenStream)
)

// logMix is generator version kvGen's op mix: the kinds in the order a kind
// draw indexes them, with their weights. opSync is left out for a store with
// no Sync. A change here is a change of kvGen.
var logMix = [...]struct {
	kind   opKind // what the drawn operation does
	weight int    // its share of the draws
}{{opAppend, 8}, {opSync, 2}}

// logConfig is a LogWorkload with its defaults resolved and its seed drawn.
type logConfig struct {
	seed     uint64 // the workload seed
	ops      int    // generated operations
	maxValue int    // the largest record in bytes, at least kvMinValue
	sync     bool   // the store has Sync: the mix draws Syncs and a final Sync acks the tail

	maintain    bool  // the store has Maintain: a pass runs at maintainPts; set from the first Open
	reopens     int   // clean reopens, at reopenPts
	maintainPts []int // the maintain points: operations completed, increasing; nil with no Maintain
	reopenPts   []int // the reopen points: operations completed, increasing; nil with none
}

// logConfigOf checks w and resolves its defaults; it calls seed only when
// w.Seed is 0, and only once w is valid.
func logConfigOf(w LogWorkload, seed func() uint64) (logConfig, error) {
	switch {
	case w.Open == nil:
		return logConfig{}, errors.New("crashtest: LogWorkload.Open is nil")
	case w.Ops < 0 || w.MaxValue < 0:
		return logConfig{}, fmt.Errorf("crashtest: LogWorkload Ops %d, MaxValue %d: none may be negative", w.Ops, w.MaxValue)
	case w.Reopens < 0:
		return logConfig{}, fmt.Errorf("crashtest: LogWorkload.Reopens %d: none may be negative", w.Reopens)
	case w.Ops > kvMaxOps:
		return logConfig{}, fmt.Errorf("crashtest: LogWorkload.Ops %d is above %d, the most operations", w.Ops, int(kvMaxOps))
	case w.MaxValue > kvMaxValue:
		return logConfig{}, fmt.Errorf("crashtest: LogWorkload.MaxValue %d is above %d, the largest record", w.MaxValue, int(kvMaxValue))
	}
	c := logConfig{seed: w.Seed, ops: w.Ops, maxValue: w.MaxValue, reopens: w.Reopens}
	c.ops = cmpOr(c.ops, kvDefaultOps)
	c.maxValue = cmpOr(c.maxValue, kvDefaultMaxValue)
	c.maxValue = max(c.maxValue, kvMinValue) // the model's own floor
	switch {
	case c.reopens > kvMaxReopens:
		return logConfig{}, fmt.Errorf("crashtest: LogWorkload.Reopens %d is above %d, the most reopens", c.reopens, kvMaxReopens)
	case c.reopens > c.ops:
		return logConfig{}, fmt.Errorf("crashtest: LogWorkload.Reopens %d is above Ops %d, so a reopen would fall outside the workload", c.reopens, c.ops)
	}
	if c.seed == 0 {
		c.seed = seed()
	}
	return c, nil
}

// logGenOp is one generated operation.
type logGenOp struct {
	kind opKind // opAppend or opSync
	size int    // opAppend: the record's length; 0 for opSync
}

// String names g for the golden file and a message.
func (g logGenOp) String() string {
	if g.kind == opAppend {
		return fmt.Sprintf("append %d", g.size)
	}
	return "sync"
}

// logGenerate is the operation list for c: per operation two draws from the
// client's stream, always both and in this order: kind, size. With Sync a
// final Sync follows, so a correct store acks its tail.
func logGenerate(c logConfig) []logGenOp {
	r := rand.New(rand.NewPCG(c.seed, logClientStream))
	total := 0
	for _, m := range logMix {
		if m.kind != opSync || c.sync {
			total += m.weight
		}
	}
	ops := make([]logGenOp, 0, c.ops+1)
	for range c.ops {
		w := r.IntN(total)
		size := kvMinValue + r.IntN(c.maxValue-kvMinValue+1)
		var g logGenOp
		for _, m := range logMix {
			if w < m.weight {
				g.kind = m.kind
				break
			}
			w -= m.weight
		}
		if g.kind == opAppend {
			g.size = size
		}
		ops = append(ops, g)
	}
	if c.sync {
		ops = append(ops, logGenOp{kind: opSync})
	}
	return ops
}

// runLog is RunLog on host h.
func runLog(t TB, w LogWorkload, h kitHost) {
	t.Helper()
	c, err := logConfigOf(w, h.seed)
	if err != nil {
		t.Fatalf("%v", err)
	}
	var m *logModel
	var ce *callErr // the store call's error that ended the workload, nil when it ran to its end
	crashRecover(t, func(cr *Crash) { m, ce = logWrite(t, w.Open, h, &c, cr.Dir) },
		func(cr *Crash) { logRecover(t, w.Open, h, &c, m, ce, cr) }, h.arm, h.end)
}

// logRun is one write phase's state: the store value in use, the model, and
// what the workload's gaps need. The log has one appender, so all of it
// runs on the calling goroutine: no client stops between operations, and no
// points goroutine runs the gaps.
type logRun struct {
	h    kitHost                        // the crash scope's calls, crash_faulted and the seed source
	c    *logConfig                     // the resolved workload, with its sync, maintain and points set
	dir  string                         // the directory under test, scrubbed out of every message
	open func(string) (LogStore, error) // the workload's Open, for every reopen
	m    *logModel                      // the model of the calls recorded so far
	s    LogStore                       // the store value in use, replaced by every clean reopen
	dead bool                           // a reopen's Open failed, or a refusal ended the run: no store value was adopted, the phase is over
	bnds []kvBoundary                   // the maintain and reopen points, increasing
	bi   int                            // the next boundary

	fatal string      // a refusal a reopen recorded; logWrite raises it; "" none
	ce    *callErr    // the first store call's error that ended the workload
	vios  []violation // the wrong reopen checks, in find order
}

// init draws the gap points and builds the boundary list. The points come
// from streams of their own, so the operation list does not change, and are
// drawn only when the feature they serve is on.
func (r *logRun) init() {
	if r.c.maintain {
		r.c.maintainPts = kvPoints(r.c.seed, logMaintainStream, max(2, r.c.ops/kvMaintainEvery), r.c.ops)
	}
	if r.c.reopens > 0 {
		r.c.reopenPts = kvPoints(r.c.seed, logReopenStream, r.c.reopens, r.c.ops)
	}
	r.bnds = kvBoundaries(r.c.maintainPts, r.c.reopenPts)
}

// end records the first store call's error that ends the workload, with
// crash_faulted's answer at it, and returns it: the second error finds the
// first recorded and returns that. It logs nothing: logWrite logs a faulted
// error from the phase, and a no-fault error fails through failCallErr
// after the recovery check.
func (r *logRun) end(msg string) *callErr {
	if r.ce == nil {
		r.ce = callErrOf(r.h, msg)
	}
	return r.ce
}

// refuse records a refusal that fails the test whatever the host answers —
// the reopen returned a LogStore that misses a required func, or whose
// Maintain differs from the first Open's — and marks the phase over: no
// store value was adopted, so nothing closes or reads one. reopen runs on
// the calling goroutine, so logWrite raises the refusal once the workload
// and the close are done, as kvWrite raises its points goroutine's.
func (r *logRun) refuse(msg string) {
	if r.fatal == "" {
		r.fatal = msg
	}
	r.dead = true
}

// bad records the first wrong reopen check: it stops the workload, since
// the store broke a rule and the rest of the run judges nothing new.
// logWrite reports it once nothing runs on the store.
func (r *logRun) bad(v violation) {
	if r.ce == nil && len(r.vios) == 0 {
		r.vios = append(r.vios, v)
	}
}

// stopped reports whether the phase is over: a store call's error was
// recorded, a refusal ended it, or a wrong reopen check was found.
func (r *logRun) stopped() bool { return r.ce != nil || r.dead || len(r.vios) > 0 }

// inline runs the workload's operation list on the calling goroutine, with
// a maintain pass and a clean reopen between operations at their points.
func (r *logRun) inline() {
	ops := logGenerate(*r.c)
	for i, g := range ops {
		if r.stopped() {
			return
		}
		if err := logDo(r.m, r.s, g); err != nil {
			r.end(fmt.Sprintf("op %d of %d (%s) returned an error, so the workload ended there: %s", i+1, len(ops), g, scrub(err, r.dir)))
			return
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
func (r *logRun) maintain(op int) *callErr {
	if r.stopped() {
		return nil
	}
	if err := r.s.Maintain(); err != nil {
		return r.end(fmt.Sprintf("maintain at op %d of %d returned an error, so the workload ended there: %s", op, r.c.ops, scrub(err, r.dir)))
	}
	return nil
}

// reopen runs clean reopen n, after op completed operations: when the store
// has Sync, a recorded Sync; Close; Open on the same directory; and
// Records, checked exactly against the model, no crash having happened. An
// error from this Sync, Close, Open or Records ends the workload for the
// verdict a store call's error gets; a wrong Records is reported under the
// rule it breaks, with the note "after clean reopen n"; a LogStore that
// misses a required func, or whose Maintain differs from the first Open's,
// is a refusal (refuse), raised by logWrite.
func (r *logRun) reopen(n, op int) *callErr {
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
	s, err := openLog(r.open, r.dir)
	if err != nil {
		r.dead = true
		return r.end(fmt.Sprintf("Open after clean reopen %d at op %d of %d: %s", n, op, r.c.ops, scrub(err, r.dir)))
	}
	if f := s.missing(); f != "" {
		r.dead = true
		r.refuse(fmt.Sprintf("the reopen returned a LogStore with no %s", f))
		return nil
	}
	if (s.Maintain != nil) != r.c.maintain {
		r.dead = true
		r.refuse(fmt.Sprintf("the reopen returned a LogStore whose Maintain is %s, the first Open's was %s", maintainName(s.Maintain != nil), maintainName(r.c.maintain)))
		return nil
	}
	r.s = s
	records, err := s.Records()
	if err != nil {
		// A read error after a clean reopen gets the verdict a store call's
		// error gets (end): under a fault that can fail a call it only ends
		// the workload, and with none it fails after the recovery check, as
		// a native run's does at once.
		return r.end(fmt.Sprintf("Records after clean reopen %d at op %d of %d: %s", n, op, r.c.ops, scrub(err, r.dir)))
	}
	if v, ok := failing(r.m.check(cut{note: fmt.Sprintf("after clean reopen %d", n)}, records)); ok {
		r.bad(v)
	}
	return nil
}

// logWrite opens the log on dir, runs the workload on it, closes it, and
// returns the model of what it did and, when a store call's error ended it
// early, the verdict it gets. It sets c.sync and c.maintain from the store.
// With Sync, the calls still waiting for a Sync when the workload and Close
// are done are left unsynced (history.unsynced).
func logWrite(t TB, open func(string) (LogStore, error), h kitHost, c *logConfig, dir string) (m *logModel, ce *callErr) {
	s, err := openLog(open, dir)
	if err != nil {
		t.Fatalf("crashtest: Open before the workload: %s (seed=%d)", scrub(err, dir), c.seed)
	}
	if f := s.missing(); f != "" {
		t.Fatalf("crashtest: Open returned a LogStore with no %s (seed=%d)", f, c.seed)
	}
	c.maintain = s.Maintain != nil
	c.sync = s.Sync != nil
	sync := "call"
	if c.sync {
		sync = "Sync"
	}
	t.Logf("crashtest: log workload gen=%d seed=%d ops=%d maxvalue=%d sync=%s", kvGen, c.seed, c.ops, c.maxValue, sync)
	m = newLogModel(c.seed, h.mark, c.sync)
	r := &logRun{h: h, c: c, dir: dir, open: open, m: m, s: s}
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

// logDo makes g's store call, recorded in m.
func logDo(m *logModel, s LogStore, g logGenOp) error {
	var o *op
	var err error
	switch g.kind {
	case opAppend:
		var rec []byte
		o, rec = m.append(g.size)
		err = s.Append(rec)
	default:
		o = m.h.sync()
		err = s.Sync()
	}
	o.done(err)
	return err
}

// logRecover opens the log again on what survived, reads back its records,
// and fails t on the first broken rule, else on a vacuous run: no operation
// acked, or (under mangosim exec) a store that wrote nothing, so no crash
// could be injected; ce is the store call's error that ended the workload,
// nil when it ran to its end. A no-fault error fails after all of that
// found nothing, as a native run's does. A run that passed all of that
// then takes the write-after-recovery step (after.go): three appends on the
// recovered store value before its Close, and a clean reopen after, judged
// under RuleWritesAfterRecovery.
func logRecover(t TB, open func(string) (LogStore, error), h kitHost, c *logConfig, m *logModel, ce *callErr, cr *Crash) {
	cu := cutOf(cr)
	s, err := openLog(open, cr.Dir)
	if err != nil {
		reportViolation(t, violation{rule: RuleOpensAfterCrash, subject: "Open", detail: scrub(err, cr.Dir) + "; " + cu.String()}, c.seed)
	}
	if f := s.missing(); f != "" {
		t.Fatalf("crashtest: the reopen returned a LogStore with no %s (seed=%d)", f, c.seed)
	}
	records, err := s.Records()
	if err != nil {
		if !cu.crashed {
			t.Fatalf("crashtest: Records after recovery: %s; %s (seed=%d)", scrub(err, cr.Dir), cu, c.seed)
		}
		// Records fails as a whole: one violation of the one read, and the
		// records are not judged at all.
		reportViolation(t, violation{rule: RuleReadableAfterCrash, subject: "Records", detail: scrub(err, cr.Dir) + "; " + cu.String()}, c.seed)
	}
	vs := m.check(cu, records)
	var after *afterRun // the write-after-recovery step, nil when it does not run
	if afterDue(vs, ackedAny(m.h), cr, ce) {
		after = writeAfterRecovery(t, h, newLogAfter(open, cr.Dir, s, records, c), cu, cr.Dir, c.seed)
	}
	cerr := s.Close()
	for _, l := range violationLines(vs) {
		t.Logf("crashtest: %s", l)
	}
	if v, ok := failing(vs); ok {
		reportViolation(t, v, c.seed)
	}
	if !ackedAny(m.h) {
		why := "no operation returned nil"
		if c.sync {
			why = "no Sync returned nil after a call that did"
		}
		if ce != nil {
			why += "; " + ce.msg
		}
		t.Fatalf("crashtest: vacuous run: the workload acked no operation, so nothing was checked (%s) (seed=%d)", why, c.seed)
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

// openLog calls open on dir, turning a panic into an error.
func openLog(open func(string) (LogStore, error), dir string) (s LogStore, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	return open(dir)
}

// missing names the first required field of s that is nil, or "".
func (s LogStore) missing() string {
	switch {
	case s.Append == nil:
		return "Append"
	case s.Records == nil:
		return "Records"
	case s.Close == nil:
		return "Close"
	}
	return ""
}
