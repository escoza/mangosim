package crashtest

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
)

// afterCalls is how many store calls the write-after-recovery step makes
// before its reopen: afterWrites writes, and a Sync when the store has one.
func afterCalls(sync bool) int {
	if sync {
		return afterWrites + 1
	}
	return afterWrites
}

// scriptAfter is an afterStore whose calls fail as a case says, for the
// driver's state matrix.
type scriptAfter struct {
	fail     string   // the call that fails: "write", "sync", "reopen", "read", "close"; "" none
	refuse   bool     // reopen returns a refusal
	mismatch bool     // verify's read differs from what the step wrote
	calls    []string // the calls made, in order
}

func (s *scriptAfter) write(i int) error {
	s.calls = append(s.calls, fmt.Sprintf("write %d", i))
	if s.fail == "write" && i == 1 {
		return &afterErr{call: "Append", what: "of record 2 of 3 written after the recovery", err: errFake}
	}
	return nil
}

func (s *scriptAfter) sync() error {
	s.calls = append(s.calls, "sync")
	if s.fail == "sync" {
		return &afterErr{call: "Sync", what: "after the writes after the recovery", err: errFake}
	}
	return nil
}

func (s *scriptAfter) reopen() error {
	s.calls = append(s.calls, "reopen")
	if s.refuse {
		return afterRefusal("the reopen after the writes after the recovery returned a LogStore with no Records")
	}
	if s.fail == "reopen" {
		return &afterErr{call: "Open", what: "after the writes after the recovery", err: errFake}
	}
	return nil
}

func (s *scriptAfter) verify(cu cut) ([]violation, error) {
	s.calls = append(s.calls, "verify")
	if s.fail == "read" {
		return nil, &afterErr{call: "Records", what: "after the writes after the recovery", err: errFake}
	}
	want := [][]byte{[]byte("old"), []byte("n1"), []byte("n2"), []byte("n3")}
	got := slices.Clone(want)
	if s.mismatch {
		got = got[:3]
	}
	vs := compareAfter(cu, "log record", got, want, 1)
	if s.fail == "close" {
		return vs, &afterErr{call: "Close", what: "after the read after the recovery", err: errFake}
	}
	return vs, nil
}

// runAfter runs the step's two halves on st with a recorder, the way a
// recover func does, and returns the recorder.
func runAfter(st afterStore, cu cut, faulted, closed bool) *recorder {
	r := &recorder{dir: "/tmp/d"}
	done := make(chan struct{})
	go func() {
		defer close(done)
		h := kitHost{faulted: func() bool { return faulted }}
		a := writeAfterRecovery(r, h, st, cu, r.dir, 7)
		a.verify(closed)
	}()
	<-done
	return r
}

// TestAfterStepMatrix is the step's state matrix: {crashed, not} x
// {crash_faulted, not} x {an error from the write, the Sync, the reopen,
// the read, the Close; a wrong read; a wrong read and a Close error}. A
// call's error under a fault is logged and judges nothing; with none it
// fails under the rule, naming the call. A wrong read is judged either way.
// No call follows the one that failed.
func TestAfterStepMatrix(t *testing.T) {
	for _, cu := range []cut{{}, {crashed: true, k: 9}} {
		for _, faulted := range []bool{false, true} {
			for _, tc := range []struct {
				fail     string
				mismatch bool
				subject  string // the failure's subject with no fault; "" a pass
				calls    string // the calls made
			}{
				{"", false, "", "write 0,write 1,write 2,sync,reopen,verify"},
				{"write", false, "Append", "write 0,write 1"},
				{"sync", false, "Sync", "write 0,write 1,write 2,sync"},
				{"reopen", false, "Open", "write 0,write 1,write 2,sync,reopen"},
				{"read", false, "Records", "write 0,write 1,write 2,sync,reopen,verify"},
				{"close", false, "Close", "write 0,write 1,write 2,sync,reopen,verify"},
				{"", true, "log record 000004", "write 0,write 1,write 2,sync,reopen,verify"},
				{"close", true, "log record 000004", "write 0,write 1,write 2,sync,reopen,verify"},
			} {
				name := fmt.Sprintf("%s/faulted=%v/fail=%q/mismatch=%v", cu, faulted, tc.fail, tc.mismatch)
				st := &scriptAfter{fail: tc.fail, mismatch: tc.mismatch}
				r := runAfter(st, cu, faulted, true)
				if got := strings.Join(st.calls, ","); got != tc.calls {
					t.Errorf("%s: calls %q, want %q", name, got, tc.calls)
				}
				judged := tc.subject != "" && (!faulted || tc.mismatch)
				switch {
				case !judged && len(r.fatal) != 0:
					t.Errorf("%s: fatal %q, want none", name, r.fatal)
				case judged && len(r.fatal) != 1:
					t.Errorf("%s: fatal %q, want one", name, r.fatal)
				case judged:
					if pre := RuleWritesAfterRecovery + ": " + tc.subject + ": "; !strings.HasPrefix(r.fatal[0], pre) {
						t.Errorf("%s: fatal %q, want the prefix %q", name, r.fatal[0], pre)
					}
					if suf := "; " + cu.String() + " (seed=7)"; !strings.HasSuffix(r.fatal[0], suf) {
						t.Errorf("%s: fatal %q, want the suffix %q", name, r.fatal[0], suf)
					}
					if strings.Contains(r.fatal[0], "/tmp/d") {
						t.Errorf("%s: fatal %q names the directory", name, r.fatal[0])
					}
				}
				faultLog := tc.fail != "" && faulted && !tc.mismatch
				if n := countPrefix(r.logs, "crashtest: after the recovery: "); faultLog && n != 1 || !faultLog && n != 0 {
					t.Errorf("%s: logs %q, want %v fault lines", name, r.logs, faultLog)
				}
				if tc.subject == "" && len(r.logs) != 0 {
					t.Errorf("%s: a pass logged %q, want nothing", name, r.logs)
				}
			}
		}
	}
}

// countPrefix counts the lines of logs that start with p.
func countPrefix(logs []string, p string) int {
	n := 0
	for _, l := range logs {
		if strings.HasPrefix(l, p) {
			n++
		}
	}
	return n
}

// TestAfterStepNotClosed: when the recovered store value's Close returned
// an error (a fault: with none the recover func failed already), the step
// does not reopen, so it judges nothing; a write half's no-fault error is
// still reported.
func TestAfterStepNotClosed(t *testing.T) {
	st := &scriptAfter{}
	if r := runAfter(st, cut{}, true, false); len(r.fatal) != 0 || slices.Contains(st.calls, "reopen") {
		t.Errorf("fatal %q, calls %q; want no failure and no reopen", r.fatal, st.calls)
	}
	st = &scriptAfter{fail: "write"}
	if r := runAfter(st, cut{}, false, false); len(r.fatal) != 1 || !strings.HasPrefix(r.fatal[0], RuleWritesAfterRecovery+": Append: ") {
		t.Errorf("fatal %q, want the write's error under the rule", r.fatal)
	}
	var a *afterRun
	a.verify(true) // a step that did not run: no panic, nothing to report
}

// TestAfterStepRefusal: a reopen that returns a store value with a required
// func missing is a refusal whatever crash_faulted answers.
func TestAfterStepRefusal(t *testing.T) {
	for _, faulted := range []bool{false, true} {
		r := runAfter(&scriptAfter{refuse: true}, cut{}, faulted, true)
		if want := "crashtest: the reopen after the writes after the recovery returned a LogStore with no Records (seed=7)"; len(r.fatal) != 1 || r.fatal[0] != want {
			t.Errorf("faulted=%v: fatal %q, want %q", faulted, r.fatal, want)
		}
	}
}

// TestAfterDue: the step runs exactly when the recover func would reach its
// end with no failure.
func TestAfterDue(t *testing.T) {
	vio := []violation{{rule: RuleAckedSurvives, subject: "key k000001"}}
	wrote, empty := &Crash{}, &Crash{wroteNothing: true}
	for _, tc := range []struct {
		name  string
		vs    []violation
		acked bool
		cr    *Crash
		ce    *callErr
		want  bool
	}{
		{"pass", nil, true, wrote, nil, true},
		{"faulted call error", nil, true, wrote, &callErr{faulted: true}, true},
		{"read-back violation", vio, true, wrote, nil, false},
		{"nothing acked", nil, false, wrote, nil, false},
		{"nothing written", nil, true, empty, nil, false},
		{"no-fault call error", nil, true, wrote, &callErr{faulted: false}, false},
	} {
		if got := afterDue(tc.vs, tc.acked, tc.cr, tc.ce); got != tc.want {
			t.Errorf("%s: afterDue = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestCompareAfter: the read after the step's reopen must be the recovered
// items followed by the new ones, exactly; each wrong position is one
// violation naming it.
func TestCompareAfter(t *testing.T) {
	b := func(s ...string) [][]byte {
		var out [][]byte
		for _, x := range s {
			out = append(out, []byte(x))
		}
		return out
	}
	want := b("a", "b", "n1", "n2", "n3")
	for _, tc := range []struct {
		name string
		got  [][]byte
		subj []string // the violations' subjects, in order
		word string   // a word every violation's detail holds
	}{
		{"equal", b("a", "b", "n1", "n2", "n3"), nil, ""},
		{"last new missing", b("a", "b", "n1", "n2"), []string{"m 000005"}, "missing"},
		{"all new missing", b("a", "b"), []string{"m 000003", "m 000004", "m 000005"}, "missing"},
		{"old changed", b("a", "B", "n1", "n2", "n3"), []string{"m 000002"}, "the recovered item"},
		{"old gone", b("a", "n1", "n2", "n3"), []string{"m 000002", "m 000003", "m 000004", "m 000005"}, "after a clean reopen"},
		{"extra", b("a", "b", "n1", "n2", "n3", "x"), []string{"m 000006"}, "no call wrote"},
		{"new swapped", b("a", "b", "n2", "n1", "n3"), []string{"m 000003", "m 000004"}, "written after the recovery"},
		{"new duplicated", b("a", "b", "n1", "n1", "n2", "n3"), []string{"m 000004", "m 000005", "m 000006"}, "after a clean reopen"},
	} {
		vs := compareAfter(cut{crashed: true, k: 3}, "m", tc.got, want, 2)
		var subj []string
		for _, v := range vs {
			subj = append(subj, v.subject)
			if v.rule != RuleWritesAfterRecovery || !strings.Contains(v.detail, tc.word) || !strings.HasSuffix(v.detail, "; crash after candidate 3") {
				t.Errorf("%s: violation %q, want the rule, %q and the cut", tc.name, v, tc.word)
			}
		}
		if !slices.Equal(subj, tc.subj) {
			t.Errorf("%s: subjects %q, want %q", tc.name, subj, tc.subj)
		}
	}
}

// TestRunLogAfterRecovery drives the log's side of the step through RunLog's
// fake: a correct log passes with and without a crash and with and without
// Sync, and makes the step's calls and its reopen; each broken reopen or
// call fails under the rule with its subject (with no fault) or is only
// logged (under one), and a wrong read is judged either way.
func TestRunLogAfterRecovery(t *testing.T) {
	for _, sync := range []bool{false, true} {
		for _, k := range []int64{-1, 30} {
			f := &fakeLog{sync: sync, k: k, seed: 7}
			r := f.run(t, smallLog(f), true)
			if v := verdict(r); v != "" {
				t.Fatalf("sync=%v k=%d: verdict %q (%q), want a pass", sync, k, v, r.fatal)
			}
			if len(f.opens) != 3 {
				t.Errorf("sync=%v k=%d: %d opens, want 3: the step reopens", sync, k, len(f.opens))
			}
			if n := countPrefix(r.logs, "crashtest: after the recovery"); n != 0 {
				t.Errorf("sync=%v k=%d: a pass logged %q", sync, k, r.logs)
			}
		}
	}
	// A store whose durability is at Sync alone (Close keeps nothing
	// unsynced) is correct: the step Syncs before its Close.
	for _, k := range []int64{-1, 30} {
		f := &fakeLog{sync: true, bug: "close-drops-buf", k: k, seed: 7}
		if r := f.run(t, smallLog(f), true); verdict(r) != "" {
			t.Errorf("close-drops-buf k=%d: verdict %q (%q), want a pass: the step must Sync", k, verdict(r), r.fatal)
		}
	}
	for _, tc := range []struct {
		bug     string
		subject string // the failure's subject; the prefix is the rule
		judged  bool   // judged under a fault too: a wrong read after calls that returned nil
	}{
		{"after-drops-last", "log record ", true},
		{"after-changes-first", "log record 000001", true},
		{"after-extra", "log record ", true},
		{"after-swaps-new", "log record ", true},
		{"after-open-error", "Open", false},
		{"after-open-panic", "Open", false},
		{"after-append-error", "Append", false},
		{"after-sync-error", "Sync", false},
		{"after-records-error", "Records", false},
		{"after-close-error", "Close", false},
	} {
		for _, native := range []bool{true, false} {
			for _, k := range []int64{-1, 30} {
				f := &fakeLog{sync: true, bug: tc.bug, k: k, seed: 7}
				r := f.run(t, smallLog(f), native)
				name := fmt.Sprintf("%s native=%v k=%d", tc.bug, native, k)
				if !native && !tc.judged {
					if len(r.fatal) != 0 || countPrefix(r.logs, "crashtest: after the recovery: "+tc.subject) != 1 {
						t.Errorf("%s: fatal %q logs %q, want one fault line and a pass", name, r.fatal, r.logs)
					}
					continue
				}
				if pre := RuleWritesAfterRecovery + ": " + tc.subject; len(r.fatal) != 1 || !strings.HasPrefix(r.fatal[0], pre) {
					t.Errorf("%s: fatal %q, want the prefix %q", name, r.fatal, pre)
				}
			}
		}
	}
	f := &fakeLog{sync: true, bug: "after-no-records", k: -1, seed: 7}
	if r := f.run(t, smallLog(f), true); len(r.fatal) != 1 || !strings.Contains(r.fatal[0], "returned a LogStore with no Records") {
		t.Errorf("after-no-records: fatal %q, want the refusal", r.fatal)
	}
}

// TestRunLogAfterNotRun: the step does not run when the read-back broke a
// rule, when the run is vacuous, or after a no-fault store call's error:
// those runs fail as they did, at the recovery's open and no later one.
func TestRunLogAfterNotRun(t *testing.T) {
	for _, tc := range []struct {
		name   string
		f      *fakeLog
		native bool
		want   string // the verdict
	}{
		{"read-back violation", &fakeLog{bug: "hole after-drops-last", k: -1, seed: 7}, true, RulePrefixConsistency},
		{"vacuous", &fakeLog{sync: true, bug: "sync-fails after-drops-last", k: -1, seed: 7}, false, "vacuous"},
		{"no-fault call error", &fakeLog{failAt: 5, bug: "after-drops-last", k: -1, seed: 7}, true, "other: crashtest: op 5 of 80"},
		// The recovered store value's Close failed under a fault: the
		// step's writes may be lost, so it does not reopen to judge them.
		{"faulted Close error", &fakeLog{sync: true, bug: "close-error-reopen after-drops-last", k: -1, seed: 7}, false, ""},
	} {
		r := tc.f.run(t, smallLog(tc.f), tc.native)
		if v := verdict(r); !strings.HasPrefix(v, tc.want) {
			t.Errorf("%s: verdict %q (%q), want %q", tc.name, v, r.fatal, tc.want)
		}
		if len(tc.f.opens) != 2 {
			t.Errorf("%s: %d opens, want 2: the step must not run", tc.name, len(tc.f.opens))
		}
	}
}

// afterKV is a kv fake's side of the write-after-recovery step: the step's
// puts on the recovered store value land here, not on the fake's disk, its
// call count or its trace, so the counts the older tests pin stay the
// workload's; the step's reopen is served from the fake's crash image with
// these puts on top, and is not one of the fake's opens.
type afterKV struct {
	puts      []fakeWrite // the step's puts, in order
	opened    bool        // the recovery's store value was opened
	reopens   int         // the step's reopens
	dropLast  bool        // the reopen loses the step's last put (a store that keeps a torn tail)
	changeOld bool        // the reopen changes the lowest workload key it holds
}

// wrap returns s, the store value an open returned; when it is the
// recovery's (crashed, first after the crash) its Put and Sync record the
// step's calls instead.
func (a *afterKV) wrap(s KVStore, crashed bool) KVStore {
	if !crashed || a.opened {
		return s
	}
	a.opened = true
	s.Put = func(k, v []byte) error { a.puts = append(a.puts, fakeWrite{string(k), slices.Clone(v)}); return nil }
	if s.Sync != nil {
		s.Sync = func() error { return nil }
	}
	return s
}

// reopen serves the step's reopen once the recovery's store value was
// opened: ok false for every other open.
func (a *afterKV) reopen(crashed bool, image func() map[string][]byte) (KVStore, bool) {
	if !crashed || !a.opened {
		return KVStore{}, false
	}
	a.reopens++
	img := image()
	for i, w := range a.puts {
		if a.dropLast && i == len(a.puts)-1 {
			continue
		}
		img[w.key] = w.val
	}
	if a.changeOld {
		var low string
		for k := range img {
			if k[0] == 'k' && (low == "" || k < low) {
				low = k
			}
		}
		if low != "" {
			img[low] = append(slices.Clone(img[low]), 'x')
		}
	}
	nop := func() error { return nil }
	return KVStore{
		Put:    func(k, v []byte) error { return nil },
		Delete: func(k []byte) error { return nil },
		Get: func(k []byte) ([]byte, bool, error) {
			v, ok := img[string(k)]
			return slices.Clone(v), ok, nil
		},
		Close: nop,
	}, true
}

// afterQueue is afterKV for a queue fake: the step's pushes land here, and
// the step's reopen serves them, as a queue whose pops were durable would.
type afterQueue struct {
	msgs     [][]byte // the step's pushes, in order
	opened   bool     // the recovery's store value was opened
	reopens  int      // the step's reopens
	dropLast bool     // the reopen loses the step's last push
	resend   [][]byte // a tail of the recovery's drain the reopen delivers again first
}

func (a *afterQueue) wrap(s QueueStore, crashed bool) QueueStore {
	if !crashed || a.opened {
		return s
	}
	a.opened = true
	s.Push = func(msg []byte) error { a.msgs = append(a.msgs, slices.Clone(msg)); return nil }
	if s.Sync != nil {
		s.Sync = func() error { return nil }
	}
	return s
}

func (a *afterQueue) reopen(crashed bool) (QueueStore, bool) {
	if !crashed || !a.opened {
		return QueueStore{}, false
	}
	a.reopens++
	q := slices.Clone(a.resend)
	for i, m := range a.msgs {
		if a.dropLast && i == len(a.msgs)-1 {
			continue
		}
		q = append(q, m)
	}
	return QueueStore{
		Push: func([]byte) error { return nil },
		Pop: func() ([]byte, bool, error) {
			if len(q) == 0 {
				return nil, false, nil
			}
			m := q[0]
			q = q[1:]
			return m, true, nil
		},
		Close: func() error { return nil },
	}, true
}

// TestAfterRecoveryEveryShape: one fake per Run* entry point whose reopen
// after the step loses the step's last write fails with the rule, and its
// correct twin passes having made the step's reopen. A shape that does not
// call the step fails here.
func TestAfterRecoveryEveryShape(t *testing.T) {
	for _, k := range []int64{-1, 9} {
		for _, drop := range []bool{false, true} {
			want := ""
			if drop {
				want = RuleWritesAfterRecovery
			}
			fk := &fakeKV{k: k, seed: 7, after: afterKV{dropLast: drop}}
			if v := verdict(fk.run(t, smallKV(fk), true)); v != want || fk.after.reopens != 1 || len(fk.after.puts) != afterWrites {
				t.Errorf("kv k=%d drop=%v: verdict %q, %d reopens, %d puts; want %q, 1 and %d", k, drop, v, fk.after.reopens, len(fk.after.puts), want, afterWrites)
			}
			fc := &fakeKV{k: k, seed: 7, after: afterKV{changeOld: true}}
			if v := verdict(fc.run(t, smallKV(fc), true)); v != RuleWritesAfterRecovery {
				t.Errorf("kv k=%d: a reopen that changes a recovered key: verdict %q, want %q", k, v, RuleWritesAfterRecovery)
			}
			bug := ""
			if drop {
				bug = "after-drops-last"
			}
			fl := &fakeLog{k: k, seed: 7, bug: bug}
			if v := verdict(fl.run(t, smallLog(fl), true)); v != want || len(fl.opens) != 3 {
				t.Errorf("log k=%d drop=%v: verdict %q, %d opens; want %q and 3", k, drop, v, len(fl.opens), want)
			}
			for _, durable := range []bool{false, true} {
				fq := &fakeQueue{k: k, seed: 7, durablePop: durable, after: afterQueue{dropLast: drop}}
				if v := verdict(fq.run(t, smallQueue(fq), true)); v != want || fq.after.reopens != 1 || len(fq.after.msgs) != afterWrites {
					t.Errorf("queue k=%d drop=%v durable=%v: verdict %q, %d reopens, %d pushes; want %q, 1 and %d", k, drop, durable, v, fq.after.reopens, len(fq.after.msgs), want, afterWrites)
				}
			}
		}
	}
}

// TestAfterNotReopenedAfterFaultedClose: in the kv and queue shapes, when
// the recovered store value's Close fails under a fault the step does not
// reopen to judge its writes, which the failed Close may have lost (the log
// shape's case is in TestRunLogAfterNotRun).
func TestAfterNotReopenedAfterFaultedClose(t *testing.T) {
	fk := &fakeKV{bug: "close-error-reopen", k: -1, seed: 7}
	if r := fk.run(t, smallKV(fk), false); verdict(r) != "" || fk.after.reopens != 0 || len(fk.after.puts) != afterWrites {
		t.Errorf("kv: verdict %q, %d reopens, %d puts; want a pass, no reopen and the %d puts", verdict(r), fk.after.reopens, len(fk.after.puts), afterWrites)
	}
	fq := &fakeQueue{bug: "close-error-reopen", k: -1, seed: 7}
	if r := fq.run(t, smallQueue(fq), false); verdict(r) != "" || fq.after.reopens != 0 || len(fq.after.msgs) != afterWrites {
		t.Errorf("queue: verdict %q, %d reopens, %d pushes; want a pass, no reopen and the %d pushes", verdict(r), fq.after.reopens, len(fq.after.msgs), afterWrites)
	}
}

// scriptQueue is a queue whose recovered value records pushes and whose
// reopen delivers resend, then the pushes, then trail (dropping the last with drop,
// swapping the first two with swap).
func scriptQueue(resend, trail [][]byte, drop, swap bool) (*queueAfter, *[][]byte) {
	var pushed [][]byte
	rec := QueueStore{Push: func(m []byte) error { pushed = append(pushed, slices.Clone(m)); return nil }, Pop: func() ([]byte, bool, error) { return nil, false, nil }, Close: func() error { return nil }}
	open := func(string) (QueueStore, error) {
		q := append(append(slices.Clone(resend), pushed...), trail...)
		if drop {
			q = q[:len(q)-1]
		}
		if swap && len(q) > 1 {
			q[0], q[1] = q[1], q[0]
		}
		return QueueStore{Push: rec.Push, Pop: func() ([]byte, bool, error) {
			if len(q) == 0 {
				return nil, false, nil
			}
			m := q[0]
			q = q[1:]
			return m, true, nil
		}, Close: rec.Close}, nil
	}
	return &queueAfter{open: open, dir: "/tmp/d", s: rec, seed: 7, maxValue: 512}, &pushed
}

// TestQueueAfterDelivery: what the queue's reopen may deliver. With
// DurablePop nothing the recovery drained may come back; without it a tail
// of the drained run, of any length, may come first, but not a run that is
// not a tail; the new messages must follow in push order, none missing,
// and nothing may follow them: a message after the pushes past the longest
// allowed read (the whole drained run and the pushes) still fails.
func TestQueueAfterDelivery(t *testing.T) {
	a, b, c := []byte("a"), []byte("b"), []byte("c")
	drained := [][]byte{a, b, c}
	for _, tc := range []struct {
		name    string
		durable bool
		resend  [][]byte
		drop    bool
		swap    bool
		pass    bool
		trail   [][]byte // delivered after the pushes
	}{
		{"durable, none back", true, nil, false, false, true, nil},
		{"durable, one back", true, [][]byte{c}, false, false, false, nil},
		{"undurable, none back", false, nil, false, false, true, nil},
		{"undurable, tail of one", false, [][]byte{c}, false, false, true, nil},
		{"undurable, all back", false, [][]byte{a, b, c}, false, false, true, nil},
		{"undurable, not a tail", false, [][]byte{a}, false, false, false, nil},
		{"undurable, tail out of order", false, [][]byte{c, b}, false, false, false, nil},
		{"undurable, more than drained", false, [][]byte{a, a, b, c}, false, false, false, nil},
		{"new message lost", false, nil, true, false, false, nil},
		{"new messages out of order", true, nil, false, true, false, nil},
		{"tail and new swapped", false, [][]byte{c}, false, true, false, nil},
		{"undurable, all back, then one more", false, [][]byte{a, b, c}, false, false, false, [][]byte{c}},
		{"durable, none back, then one more", true, nil, false, false, false, [][]byte{c}},
	} {
		q, _ := scriptQueue(tc.resend, tc.trail, tc.drop, tc.swap)
		q.drained, q.durablePop = drained, tc.durable
		r := runAfter(q, cut{}, false, true)
		if pass := len(r.fatal) == 0; pass != tc.pass {
			t.Errorf("%s: fatal %q, want pass %v", tc.name, r.fatal, tc.pass)
		} else if !pass && !strings.HasPrefix(r.fatal[0], RuleWritesAfterRecovery+": message ") {
			t.Errorf("%s: fatal %q, want the rule on a message", tc.name, r.fatal)
		}
	}
}

// TestKVAfterChecks: the kv side compares every key the recovery check read
// (found and bytes) and each new key, after the reopen.
func TestKVAfterChecks(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(img map[string][]byte) // what the reopen changes
		subj string                      // the failure's subject; "" a pass
	}{
		{"equal", func(map[string][]byte) {}, ""},
		{"old changed", func(img map[string][]byte) { img["k000001"] = []byte("x") }, "key k000001"},
		{"old gone", func(img map[string][]byte) { delete(img, "k000001") }, "key k000001"},
		{"absent key appears", func(img map[string][]byte) { img["k000002"] = []byte("x") }, "key k000002"},
		{"absent key appears empty", func(img map[string][]byte) { img["k000002"] = []byte{} }, "key k000002"},
		{"new key gone", func(img map[string][]byte) { delete(img, "n000002") }, "key n000002"},
		{"new key changed", func(img map[string][]byte) { img["n000003"] = []byte("x") }, "key n000003"},
		// Same length, other bytes: every value the step puts is afterSize
		// bytes, so a length compare would miss a store that mixes up keys.
		{"old changed, same length", func(img map[string][]byte) { img["k000001"] = []byte("v2") }, "key k000001"},
		{"new keys swapped", func(img map[string][]byte) { img["n000001"], img["n000002"] = img["n000002"], img["n000001"] }, "key n000001"},
	} {
		img := map[string][]byte{"k000001": []byte("v1")}
		put := func(k, v []byte) error { img[string(k)] = slices.Clone(v); return nil }
		get := func(k []byte) ([]byte, bool, error) { v, ok := img[string(k)]; return slices.Clone(v), ok, nil }
		nop := func() error { return nil }
		st := KVStore{Put: put, Delete: func([]byte) error { return nil }, Get: get, Close: nop}
		ka := &kvAfter{open: func(string) (KVStore, error) { tc.edit(img); return st, nil }, dir: "/tmp/d", s: st, seed: 7, maxValue: 512}
		g := ka.record(get)
		for _, k := range []string{"k000001", "k000002", "k000001"} {
			g([]byte(k))
		}
		r := runAfter(ka, cut{}, false, true)
		switch {
		case tc.subj == "" && len(r.fatal) != 0:
			t.Errorf("%s: fatal %q, want a pass", tc.name, r.fatal)
		case tc.subj != "" && (len(r.fatal) != 1 || !strings.HasPrefix(r.fatal[0], RuleWritesAfterRecovery+": "+tc.subj+": ")):
			t.Errorf("%s: fatal %q, want the rule on %s", tc.name, r.fatal, tc.subj)
		}
		if !slices.Equal(ka.keys, []string{"k000001", "k000002"}) {
			t.Errorf("%s: recorded keys %q, want each read key once in read order", tc.name, ka.keys)
		}
	}
}

// TestAfterErrUnwraps: the step's error keeps the store's error reachable.
func TestAfterErrUnwraps(t *testing.T) {
	err := error(&afterErr{call: "Put", what: "of key n000001", err: io.ErrShortWrite})
	if !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("errors.Is(%v, io.ErrShortWrite) = false, want true", err)
	}
}

// scribble overwrites b, as a store may overwrite a buffer it was given once
// the call returned, or one it returned once it reuses it.
func scribble(b []byte) {
	for i := range b {
		b[i] = 0xee
	}
}

// runAfterClosing is runAfter with no fault on a correct recover func: the
// step's write half, then closeRecovered, the recover func's one Close of the
// recovered store value, then the verify half.
func runAfterClosing(st afterStore, closeRecovered func() error) *recorder {
	r := &recorder{dir: "/tmp/d"}
	done := make(chan struct{})
	go func() {
		defer close(done)
		h := kitHost{faulted: func() bool { return false }}
		a := writeAfterRecovery(r, h, st, cut{crashed: true, k: 9}, r.dir, 7)
		a.verify(closeRecovered() == nil)
	}()
	<-done
	return r
}

// TestAfterBufferReuse: a correct store per shape that reuses every buffer
// it returns (Get, Records, Pop: one read buffer per store value, the log's
// records dying at Close as an mmap's would) and scribbles over every buffer
// it is given once the call returned (Put, Append, Push) passes the step:
// the step keeps nothing it did not copy.
func TestAfterBufferReuse(t *testing.T) {
	t.Run("kv", func(t *testing.T) {
		img := map[string][]byte{"k000001": []byte("v1"), "k000003": []byte("w3")}
		open := func(string) (KVStore, error) {
			buf := make([]byte, 0, 1024) // the store value's one read buffer
			return KVStore{
				Put:    func(k, v []byte) error { img[string(k)] = slices.Clone(v); scribble(v); return nil },
				Delete: func([]byte) error { return nil },
				Get: func(k []byte) ([]byte, bool, error) {
					v, ok := img[string(k)]
					if !ok {
						return nil, false, nil
					}
					buf = append(buf[:0], v...)
					return buf, true, nil
				},
				Close: func() error { return nil },
			}, nil
		}
		st, _ := open("/tmp/d")
		ka := &kvAfter{open: open, dir: "/tmp/d", s: st, seed: 7, maxValue: 512}
		g := ka.record(st.Get)
		for _, k := range []string{"k000001", "k000002", "k000003"} {
			g([]byte(k))
		}
		if r := runAfterClosing(ka, st.Close); len(r.fatal) != 0 {
			t.Errorf("fatal %q, want a pass", r.fatal)
		}
	})
	t.Run("log", func(t *testing.T) {
		disk := [][]byte{[]byte("r1"), []byte("r2")}
		open := func(string) (LogStore, error) {
			arena := make([]byte, 0, 1024) // the store value's one read buffer, dead at Close
			return LogStore{
				Append: func(rec []byte) error { disk = append(disk, slices.Clone(rec)); scribble(rec); return nil },
				Records: func() ([][]byte, error) {
					arena = arena[:0]
					var out [][]byte
					for _, r := range disk {
						arena = append(arena, r...)
						out = append(out, arena[len(arena)-len(r):])
					}
					return out, nil
				},
				Close: func() error { scribble(arena); return nil },
			}, nil
		}
		st, _ := open("/tmp/d")
		records, _ := st.Records()
		la := newLogAfter(open, "/tmp/d", st, records, &logConfig{seed: 7, maxValue: 512})
		if r := runAfterClosing(la, st.Close); len(r.fatal) != 0 {
			t.Errorf("fatal %q, want a pass", r.fatal)
		}
	})
	t.Run("queue", func(t *testing.T) {
		drained := [][]byte{[]byte("a"), []byte("b"), []byte("c")}
		q := [][]byte{[]byte("c")} // without DurablePop the reopen delivers a drained tail again
		open := func(string) (QueueStore, error) {
			buf := make([]byte, 0, 1024) // the store value's one read buffer
			return QueueStore{
				Push: func(m []byte) error { q = append(q, slices.Clone(m)); scribble(m); return nil },
				Pop: func() ([]byte, bool, error) {
					if len(q) == 0 {
						return nil, false, nil
					}
					buf = append(buf[:0], q[0]...)
					q = q[1:]
					return buf, true, nil
				},
				Close: func() error { return nil },
			}, nil
		}
		st, _ := open("/tmp/d")
		qa := &queueAfter{open: open, dir: "/tmp/d", s: st, drained: drained, seed: 7, maxValue: 512}
		if r := runAfterClosing(qa, st.Close); len(r.fatal) != 0 {
			t.Errorf("fatal %q, want a pass", r.fatal)
		}
	})
}
