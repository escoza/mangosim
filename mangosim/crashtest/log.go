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
}

// RunLog opens the log on a new directory, runs a seeded sequence of
// appends and (when the store has Sync) Syncs on it, closes it, and, inside
// CrashRecover, opens it again on what survived the power loss and reads
// back every record it appended. The test fails with a message that starts
// with the rule the store broke (RuleOpensAfterCrash, then
// RulePrefixConsistency, RuleAckedSurvives), or with "crashtest: vacuous
// run" when the workload acked no operation, or when under mangosim exec
// the store wrote nothing to the directory, so no crash could be injected.
// A store call that returns an error ends the workload; under plain go
// test, where no fault is injected, it fails the test. With Sync, the
// calls the workload's early end left waiting for a Sync are not required,
// as after a failed Sync. The first log line names the shape, the generator
// version and the workload seed; every failure repeats the seed.
//
// Experimental: may change in any 0.x release.
func RunLog(t TB, w LogWorkload) {
	t.Helper()
	runLog(t, w, kitHost{arm: crashArm, mark: crashMark, end: crashEnd, native: native, seed: defaultSeed})
}

// logClientStream is the PCG stream of logGenerate: the log has one
// appender, so one stream.
const logClientStream = 0x6c6f67776f726b31 // "logwork1"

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
}

// logConfigOf checks w and resolves its defaults; it calls seed only when
// w.Seed is 0, and only once w is valid.
func logConfigOf(w LogWorkload, seed func() uint64) (logConfig, error) {
	switch {
	case w.Open == nil:
		return logConfig{}, errors.New("crashtest: LogWorkload.Open is nil")
	case w.Ops < 0 || w.MaxValue < 0:
		return logConfig{}, fmt.Errorf("crashtest: LogWorkload Ops %d, MaxValue %d: none may be negative", w.Ops, w.MaxValue)
	case w.Ops > kvMaxOps:
		return logConfig{}, fmt.Errorf("crashtest: LogWorkload.Ops %d is above %d, the most operations", w.Ops, int(kvMaxOps))
	case w.MaxValue > kvMaxValue:
		return logConfig{}, fmt.Errorf("crashtest: LogWorkload.MaxValue %d is above %d, the largest record", w.MaxValue, int(kvMaxValue))
	}
	c := logConfig{seed: w.Seed, ops: w.Ops, maxValue: w.MaxValue}
	c.ops = cmpOr(c.ops, kvDefaultOps)
	c.maxValue = cmpOr(c.maxValue, kvDefaultMaxValue)
	c.maxValue = max(c.maxValue, kvMinValue) // the model's own floor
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
	var ended string // why the workload ended early; "" when it ran to its end
	crashRecover(t, func(cr *Crash) { m, ended = logWrite(t, w.Open, h, &c, cr.Dir) },
		func(cr *Crash) { logRecover(t, w.Open, h, c, m, ended, cr) }, h.arm, h.end)
}

// logWrite opens the log on dir, runs the workload on it, closes it, and
// returns the model of what it did and, when a store call's error ended it
// early, why. It sets c.sync from the store. With Sync, the calls still
// waiting for a Sync when the workload and Close are done are left unsynced
// (history.unsynced).
func logWrite(t TB, open func(string) (LogStore, error), h kitHost, c *logConfig, dir string) (m *logModel, ended string) {
	s, err := openLog(open, dir)
	if err != nil {
		t.Fatalf("crashtest: Open before the workload: %s (seed=%d)", scrub(err, dir), c.seed)
	}
	if f := s.missing(); f != "" {
		t.Fatalf("crashtest: Open returned a LogStore with no %s (seed=%d)", f, c.seed)
	}
	c.sync = s.Sync != nil
	sync := "call"
	if c.sync {
		sync = "Sync"
	}
	t.Logf("crashtest: log workload gen=%d seed=%d ops=%d maxvalue=%d sync=%s", kvGen, c.seed, c.ops, c.maxValue, sync)
	m = newLogModel(c.seed, h.mark, c.sync)
	ops := logGenerate(*c)
	for i, g := range ops {
		if err := logDo(m, s, g); err != nil {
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
// could be injected; ended is logWrite's.
func logRecover(t TB, open func(string) (LogStore, error), h kitHost, c logConfig, m *logModel, ended string, cr *Crash) {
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
		t.Fatalf("crashtest: Records after recovery: %s; %s (seed=%d)", scrub(err, cr.Dir), cu, c.seed)
	}
	vs := m.check(cu, records)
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
		if ended != "" {
			why += "; " + ended
		}
		t.Fatalf("crashtest: vacuous run: the workload acked no operation, so nothing was checked (%s) (seed=%d)", why, c.seed)
	}
	if cr.nothingWritten() {
		t.Fatalf("crashtest: vacuous run: the store wrote nothing to the directory it was opened on, so the host had no disk operation to crash after and no crash was injected; only the uncrashed store was checked (seed=%d)", c.seed)
	}
	if cerr != nil {
		storeErr(t, h, "Close after the check: "+scrub(cerr, cr.Dir), c.seed)
	}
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
