package crashtest

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
)

// The write-after-recovery step. After a shape's recovery read-back has
// passed, the kit writes afterWrites new items through the recovered store
// value, Syncs when the store has Sync, closes it, opens it again cleanly,
// and checks that what the read-back recovered is unchanged and the new
// items are there. A store that recovers what it acked but cannot take or
// keep a write after the recovery (a torn tail left in place, a stale next
// position) fails under RuleWritesAfterRecovery.
//
// The step runs only in a run that would otherwise pass (afterDue), so a
// run that fails today fails at the same report, under the same rule, with
// the same trace. It runs after the crash scope has ended, on the calling
// goroutine, with no draw and no clock: the values are pure functions of
// the workload seed (afterValue). Under a fault that can fail a call
// (crash_faulted), a call's error only ends the step, logged, with no
// verdict, as "Close after the check" is; a wrong read after calls that all
// returned nil is judged either way. The step logs nothing when it passes,
// so mangosim shrink -exec, which keys a failure by its log locations, sees
// the lines it saw before.

// afterWrites is how many items the step writes after the recovery.
const afterWrites = 3

// afterClient is the client id in the header of a value the step writes:
// above kvMaxClients, so no workload client wrote a value with it.
const afterClient = kvMaxClients + 1

// afterSize is the size of a value the step writes, before the workload's
// own bounds clamp it (afterValue).
const afterSize = 64

// afterValue is the value of the step's item i (0-based) for a workload of
// seed whose largest value is maxValue: afterSize bytes clamped to
// [kvMinValue, maxValue], a pure function of its arguments.
func afterValue(seed uint64, i, maxValue int) []byte {
	size := min(max(afterSize, kvMinValue), max(maxValue, kvMinValue))
	return encodeValue(valueID{gen: kvGen, seed: seed, client: afterClient, key: uint32(i), version: 1}, size)
}

// afterStore is one shape's side of the step: kvAfter, logAfter and
// queueAfter. The order of the calls and the fault rule live in afterRun
// alone, so no shape can skip a Sync or a reopen (B1).
type afterStore interface {
	write(i int) error                  // put, append or push item i of afterWrites on the recovered store value
	sync() error                        // the store's Sync; nil when the store has none
	reopen() error                      // open the directory again, with the panic guard and the missing check
	verify(cu cut) ([]violation, error) // read after the reopen, compare (cu ends each detail), close the reopened store value
}

// afterErr is the error of one call of the step: the call it names is the
// violation's subject.
type afterErr struct {
	call string // the store func that returned err: "Put", "Append", "Push", "Sync", "Open", "Get", "Records", "Pop", "Close"
	what string // what the call was for, e.g. "record 1 of 3 written after the recovery"
	err  error  // the store's error
}

// Error is the call's error text.
func (e *afterErr) Error() string { return e.call + " " + e.what + ": " + e.err.Error() }

// Unwrap is the store's error, so errors.Is and errors.As see through the
// step's prefix (R20).
func (e *afterErr) Unwrap() error { return e.err }

// afterRefusal is a reopen that returned a store value with a required func
// missing: a refusal, not a rule, as at every other reopen.
type afterRefusal string

// Error is the refusal's text.
func (e afterRefusal) Error() string { return string(e) }

// afterRun is one step between its two halves: writeAfterRecovery leaves it
// with the recovered store value still open, and verify finishes it after
// the recover func closed that value.
type afterRun struct {
	t    TB         // the test the step reports to
	h    kitHost    // crash_faulted decides whether a call's error is judged
	st   afterStore // the shape's side
	cu   cut        // the recovery's cut, named at the end of every detail
	dir  string     // the directory under test, scrubbed out of every message
	seed uint64     // the workload seed every failure repeats
	v    *violation // a no-fault error of the write half, reported by verify
	over bool       // the step ended with no verdict: a call's error under a fault
}

// afterDue reports whether the step runs: the read-back found no violation,
// the run is not vacuous (acked is ackedAny or ackedPush, and the store
// wrote to the directory), and no store call's error that a fault could not
// have caused ended the workload. These are exactly the runs that reach the
// end of the recover func with no failure.
func afterDue(vs []violation, acked bool, cr *Crash, ce *callErr) bool {
	_, bad := failing(vs)
	return !bad && acked && !cr.nothingWritten() && (ce == nil || ce.faulted)
}

// writeAfterRecovery is the step's write half: afterWrites writes on the
// recovered store value, then its Sync. The recover func calls it before
// its one Close of that value, and verify after.
func writeAfterRecovery(t TB, h kitHost, st afterStore, cu cut, dir string, seed uint64) *afterRun {
	a := &afterRun{t: t, h: h, st: st, cu: cu, dir: dir, seed: seed}
	for i := range afterWrites {
		if err := st.write(i); err != nil {
			a.fail(err)
			return a
		}
	}
	if err := st.sync(); err != nil {
		a.fail(err)
	}
	return a
}

// fail records err of one of the step's calls: under a fault it is logged
// and the step ends with no verdict; with none it is a violation of
// RuleWritesAfterRecovery. A refusal fails the test whatever the host
// answers.
func (a *afterRun) fail(err error) {
	var ref afterRefusal
	if errors.As(err, &ref) {
		a.t.Fatalf("crashtest: %s (seed=%d)", string(ref), a.seed)
	}
	call, msg := "store", scrub(err, a.dir)
	var ae *afterErr
	if errors.As(err, &ae) {
		call, msg = ae.call, ae.call+" "+ae.what+" returned an error: "+scrub(ae.err, a.dir)
	}
	if callErrOf(a.h, msg).faulted {
		a.t.Logf("crashtest: after the recovery: %s", msg)
		a.over = true
		return
	}
	a.v = &violation{rule: RuleWritesAfterRecovery, subject: call, detail: msg + "; " + a.cu.String()}
}

// verify is the step's verify half, the last statement of the recover func:
// it reports a no-fault error of the write half, else (when the recovered
// store value closed with no error) opens the directory again and judges
// what it reads. A nil a is a step that did not run.
func (a *afterRun) verify(closed bool) {
	if a == nil {
		return
	}
	a.report()
	if a.over || !closed {
		return
	}
	if err := a.st.reopen(); err != nil {
		a.fail(err)
		a.report()
		return
	}
	vs, err := a.st.verify(a.cu)
	if len(vs) > 0 {
		for _, l := range violationLines(vs) {
			a.t.Logf("crashtest: %s", l)
		}
		v, _ := failing(vs)
		reportViolation(a.t, v, a.seed)
	}
	if err != nil {
		a.fail(err)
		a.report()
	}
}

// report fails the test on the write half's or a call's recorded violation.
func (a *afterRun) report() {
	if a.v != nil {
		reportViolation(a.t, *a.v, a.seed)
	}
}

// compareAfter judges a read after the step's reopen: got must be want
// exactly, where want is the nOld items the read-back recovered followed by
// the items the step wrote. noun names an item in a subject ("log record",
// "message"); each wrong position is one violation.
func compareAfter(cu cut, noun string, got, want [][]byte, nOld int) []violation {
	var vs []violation
	for i := range max(len(got), len(want)) {
		var d string
		role := "the recovered item"
		if i >= nOld {
			role = fmt.Sprintf("item %d of %d written after the recovery", i-nOld+1, len(want)-nOld)
		}
		switch {
		case i >= len(got):
			d = fmt.Sprintf("missing after a clean reopen: %d items read, want %d (%d recovered, %d written after the recovery); want %s", len(got), len(want), nOld, len(want)-nOld, role)
		case i >= len(want):
			d = fmt.Sprintf("extra after a clean reopen: %d items read, want %d (%d recovered, %d written after the recovery); %d bytes no call wrote there", len(got), len(want), nOld, len(want)-nOld, len(got[i]))
		case !bytes.Equal(got[i], want[i]):
			d = fmt.Sprintf("changed after a clean reopen: %d bytes, not %s (%d bytes)", len(got[i]), role, len(want[i]))
		default:
			continue
		}
		vs = append(vs, violation{rule: RuleWritesAfterRecovery, subject: fmt.Sprintf("%s %06d", noun, i+1), detail: d + "; " + cu.String()})
	}
	return vs
}

// logAfter is the log's side of the step.
type logAfter struct {
	open     func(string) (LogStore, error) // the workload's Open, for the reopen
	dir      string                         // the directory under test
	s        LogStore                       // the recovered store value, then the reopened one
	old      [][]byte                       // the records the read-back recovered, cloned
	recs     [][]byte                       // the records the step appended, in order
	seed     uint64                         // the workload seed, for afterValue
	maxValue int                            // the workload's largest record
}

// newLogAfter is the log's side over the recovered store value s, whose
// read-back returned records.
func newLogAfter(open func(string) (LogStore, error), dir string, s LogStore, records [][]byte, c *logConfig) *logAfter {
	old := make([][]byte, len(records))
	for i, r := range records {
		old[i] = slices.Clone(r)
	}
	return &logAfter{open: open, dir: dir, s: s, old: old, seed: c.seed, maxValue: c.maxValue}
}

func (l *logAfter) write(i int) error {
	rec := afterValue(l.seed, i, l.maxValue)
	l.recs = append(l.recs, rec)
	if err := l.s.Append(slices.Clone(rec)); err != nil {
		return &afterErr{call: "Append", what: fmt.Sprintf("of record %d of %d written after the recovery", i+1, afterWrites), err: err}
	}
	return nil
}

func (l *logAfter) sync() error {
	if l.s.Sync == nil {
		return nil
	}
	if err := l.s.Sync(); err != nil {
		return &afterErr{call: "Sync", what: "after the writes after the recovery", err: err}
	}
	return nil
}

func (l *logAfter) reopen() error {
	s, err := openLog(l.open, l.dir)
	if err != nil {
		return &afterErr{call: "Open", what: "after the writes after the recovery", err: err}
	}
	if f := s.missing(); f != "" {
		return afterRefusal("the reopen after the writes after the recovery returned a LogStore with no " + f)
	}
	l.s = s
	return nil
}

func (l *logAfter) verify(cu cut) ([]violation, error) {
	records, err := l.s.Records()
	if err != nil {
		_ = l.s.Close() // the read's error is the verdict; the store is closed either way
		return nil, &afterErr{call: "Records", what: "after the writes after the recovery", err: err}
	}
	vs := compareAfter(cu, "log record", records, append(slices.Clone(l.old), l.recs...), len(l.old))
	if err := l.s.Close(); err != nil {
		return vs, &afterErr{call: "Close", what: "after the read after the recovery", err: err}
	}
	return vs, nil
}

// queueAfter is the queue's side of the step. The recovery drained the
// queue, so after the reopen a drain must return the step's pushes in push
// order, after (without DurablePop only) a re-delivered tail of the
// recovery's drained run: the recovery's pops are durable once the step's
// Sync returned with DurablePop, and may be delivered again without it, as
// the recovery check itself allows. Without DurablePop the workload has no
// clean-reopen judge to copy (Reopens needs DurablePop), so a tail, any
// length from none to all of the drained run, is what is allowed.
type queueAfter struct {
	open       func(string) (QueueStore, error) // the workload's Open, for the reopen
	dir        string                           // the directory under test
	s          QueueStore                       // the recovered store value, then the reopened one
	drained    [][]byte                         // the messages the recovery drained, in order
	msgs       [][]byte                         // the messages the step pushed, in order
	seed       uint64                           // the workload seed, for afterValue
	maxValue   int                              // the workload's largest message
	durablePop bool                             // QueueWorkload.DurablePop: no drained message may come back
}

func (q *queueAfter) write(i int) error {
	msg := afterValue(q.seed, i, q.maxValue)
	q.msgs = append(q.msgs, msg)
	if err := q.s.Push(slices.Clone(msg)); err != nil {
		return &afterErr{call: "Push", what: fmt.Sprintf("of message %d of %d written after the recovery", i+1, afterWrites), err: err}
	}
	return nil
}

func (q *queueAfter) sync() error {
	if q.s.Sync == nil {
		return nil
	}
	if err := q.s.Sync(); err != nil {
		return &afterErr{call: "Sync", what: "after the writes after the recovery", err: err}
	}
	return nil
}

func (q *queueAfter) reopen() error {
	s, err := openQueue(q.open, q.dir)
	if err != nil {
		return &afterErr{call: "Open", what: "after the writes after the recovery", err: err}
	}
	if f := s.missing(); f != "" {
		return afterRefusal("the reopen after the writes after the recovery returned a QueueStore with no " + f)
	}
	q.s = s
	return nil
}

func (q *queueAfter) verify(cu cut) ([]violation, error) {
	var got [][]byte
	for len(got) < len(q.drained)+afterWrites+1 { // a store that never empties cannot hang the test
		msg, ok, err := q.s.Pop()
		if err != nil {
			_ = q.s.Close() // the read's error is the verdict; the store is closed either way
			return nil, &afterErr{call: "Pop", what: "after the writes after the recovery", err: err}
		}
		if !ok {
			break
		}
		got = append(got, slices.Clone(msg))
	}
	// n is how many drained messages came back: none with DurablePop, else
	// as many as the read holds beyond the step's pushes, bounded by the
	// drained run; a read that is not that tail followed by the pushes
	// differs from it, and compareAfter names where.
	n := 0
	if !q.durablePop {
		n = min(max(len(got)-afterWrites, 0), len(q.drained))
	}
	want := append(slices.Clone(q.drained[len(q.drained)-n:]), q.msgs...)
	vs := compareAfter(cu, "message", got, want, n)
	if err := q.s.Close(); err != nil {
		return vs, &afterErr{call: "Close", what: "after the read after the recovery", err: err}
	}
	return vs, nil
}

// kvAfter is the key-value store's side of the step. record wraps the Get
// the recovery check reads with, so every key it read must read the same
// after the reopen; the step's puts go to keys named n%06d, the length and
// alphabet of the workload's k%06d, which no workload key can equal.
type kvAfter struct {
	open     func(string) (KVStore, error) // the workload's Open, for the reopen
	dir      string                        // the directory under test
	s        KVStore                       // the recovered store value, then the reopened one
	keys     []string                      // the keys the recovery check read, in read order, each once
	reads    map[string]kvAfterRead        // what the recovery check read, per key; the last read wins
	vals     [][]byte                      // the values the step put, in order
	seed     uint64                        // the workload seed, for afterValue
	maxValue int                           // the workload's largest value
}

// kvAfterRead is one Get the recovery check made that returned no error.
type kvAfterRead struct {
	v     []byte // the value, cloned
	found bool   // the key was there
}

// afterKey is the key of the step's put i (0-based).
func afterKey(i int) []byte { return fmt.Appendf(nil, "n%06d", i+1) }

// record returns get, recording every read of it that returned no error.
func (k *kvAfter) record(get func(key []byte) ([]byte, bool, error)) func(key []byte) ([]byte, bool, error) {
	return func(key []byte) ([]byte, bool, error) {
		v, found, err := get(key)
		if err == nil {
			if k.reads == nil {
				k.reads = map[string]kvAfterRead{}
			}
			if _, seen := k.reads[string(key)]; !seen {
				k.keys = append(k.keys, string(key))
			}
			k.reads[string(key)] = kvAfterRead{v: slices.Clone(v), found: found}
		}
		return v, found, err
	}
}

func (k *kvAfter) write(i int) error {
	val := afterValue(k.seed, i, k.maxValue)
	k.vals = append(k.vals, val)
	if err := k.s.Put(afterKey(i), slices.Clone(val)); err != nil {
		return &afterErr{call: "Put", what: fmt.Sprintf("of key %s, %d of %d written after the recovery", afterKey(i), i+1, afterWrites), err: err}
	}
	return nil
}

func (k *kvAfter) sync() error {
	if k.s.Sync == nil {
		return nil
	}
	if err := k.s.Sync(); err != nil {
		return &afterErr{call: "Sync", what: "after the writes after the recovery", err: err}
	}
	return nil
}

func (k *kvAfter) reopen() error {
	s, err := openKV(k.open, k.dir)
	if err != nil {
		return &afterErr{call: "Open", what: "after the writes after the recovery", err: err}
	}
	if f := s.missing(); f != "" {
		return afterRefusal("the reopen after the writes after the recovery returned a KVStore with no " + f)
	}
	k.s = s
	return nil
}

func (k *kvAfter) verify(cu cut) ([]violation, error) {
	var vs []violation
	check := func(key string, want kvAfterRead, role string) error {
		v, found, err := k.s.Get([]byte(key))
		if err != nil {
			_ = k.s.Close() // the read's error is the verdict; the store is closed either way
			return &afterErr{call: "Get", what: "of key " + key + " after the writes after the recovery", err: err}
		}
		var d string
		switch {
		case found != want.found && !found:
			d = "absent after a clean reopen, want " + role
		case found != want.found:
			d = fmt.Sprintf("holds %d bytes after a clean reopen, want it absent, as the recovery read it", len(v))
		case found && !bytes.Equal(v, want.v):
			d = fmt.Sprintf("changed after a clean reopen: %d bytes, not %s (%d bytes)", len(v), role, len(want.v))
		default:
			return nil
		}
		vs = append(vs, violation{rule: RuleWritesAfterRecovery, subject: "key " + key, detail: d + "; " + cu.String()})
		return nil
	}
	for _, key := range k.keys {
		if err := check(key, k.reads[key], "what the recovery read"); err != nil {
			return vs, err
		}
	}
	for i, val := range k.vals {
		if err := check(string(afterKey(i)), kvAfterRead{v: val, found: true}, fmt.Sprintf("the value put %d of %d after the recovery", i+1, len(k.vals))); err != nil {
			return vs, err
		}
	}
	if err := k.s.Close(); err != nil {
		return vs, &afterErr{call: "Close", what: "after the read after the recovery", err: err}
	}
	return vs, nil
}
