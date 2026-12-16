package crashtest

import (
	"slices"
	"strings"
	"sync"
	"testing"
)

// queueScript builds a hand-made queue history with fake crash marks: each
// call reads the mark, makes its disk operations (the mark advances by
// disk), and returns (the mark is read again).
type queueScript struct {
	m    *queueModel // the model under test
	mark int64       // the fake crash mark: candidates so far
	msgs [][]byte    // the bytes of message n, by n-1
}

// newQueueScript returns an empty script; atSync: durability is at Sync.
func newQueueScript(atSync bool) *queueScript {
	s := &queueScript{}
	s.m = newQueueModel(7, func() int64 { return s.mark }, atSync)
	return s
}

// push records a push that makes disk candidates and returns err.
func (s *queueScript) push(disk int64, err error) *queueScript {
	o, v := s.m.push(64)
	s.msgs = append(s.msgs, v)
	s.mark += disk
	o.done(err)
	return s
}

// pop records a pop that makes disk candidates and returns message want (0:
// empty) and err.
func (s *queueScript) pop(disk int64, want int, err error) *queueScript {
	p := s.m.pop()
	s.mark += disk
	switch {
	case err != nil:
		p.done(nil, false, err)
	case want == 0:
		p.done(nil, false, nil)
	default:
		p.done(s.msgs[want-1], true, nil)
	}
	return s
}

// pushPending records a push that makes disk candidates and has not
// returned: a crash may hit it while it is in flight.
func (s *queueScript) pushPending(disk int64) *queueScript {
	_, v := s.m.push(64)
	s.msgs = append(s.msgs, v)
	s.mark += disk
	return s
}

// popPending records a pop that makes disk candidates and has not returned:
// a crash may hit it while it is in flight.
func (s *queueScript) popPending(disk int64) *queueScript {
	s.m.pop()
	s.mark += disk
	return s
}

// popBytes records a pop that makes disk candidates and returns b.
func (s *queueScript) popBytes(disk int64, b []byte) *queueScript {
	p := s.m.pop()
	s.mark += disk
	p.done(b, true, nil)
	return s
}

// sync records a Sync that makes disk candidates and returns err.
func (s *queueScript) sync(disk int64, err error) *queueScript {
	o := s.m.h.sync()
	s.mark += disk
	o.done(err)
	return s
}

// verdict checks the store holding drained at cut c and returns the failing
// rule and its detail, "" when the check passes.
func (s *queueScript) verdict(t *testing.T, c cut, durablePop bool, drained [][]byte) (rule, detail string) {
	t.Helper()
	vs := s.m.check(c, drained, durablePop)
	if len(vs) > 1 {
		t.Errorf("%d violations, want at most one failing line: %v", len(vs), vs)
	}
	v, ok := failing(vs)
	if !ok {
		return "", ""
	}
	if parts := strings.SplitN(v.String(), ": ", 3); len(parts) != 3 || parts[0] != v.rule {
		t.Errorf("violation line %q does not start with its rule and subject", v)
	}
	return v.rule, v.detail
}

// queueQ1 builds history Q1, without Sync: three pushes, a pop of message 1,
// a push, a pop of message 2, a push. Marks are before-after: push 0-2,
// push 2-4, push 4-6, pop 6-8, push 8-10, pop 10-12, push 12-14.
func queueQ1() *queueScript {
	return newQueueScript(false).
		push(2, nil).push(2, nil).push(2, nil).
		pop(2, 1, nil).
		push(2, nil).
		pop(2, 2, nil).
		push(2, nil)
}

// queueWant is the failing rule and detail fragment one row expects.
type queueWant struct {
	rule   string // the failing rule; "" means the check passes
	needle string // a fragment of the detail; "" when the check passes
}

// queueRow is one row of the state matrix: a cut, the numbers it works out
// to and the verdict for each durablePop setting.
type queueRow struct {
	name    string    // the row's name
	crashed bool      // whether a crash was injected
	k       int64     // the crash candidate; meaningful when crashed
	a       int       // the expected last acked push
	s       int       // the expected last started push
	t       int       // the expected messages the pops may have removed
	pa      int       // the expected messages the pops certainly removed
	drained [][]byte  // what the reopened store holds, in queue order
	loose   queueWant // the verdict without durablePop
	durable queueWant // the verdict with durablePop
}

// TestQueueStateMatrix checks history Q1 against the cut matrix.
func TestQueueStateMatrix(t *testing.T) {
	s := queueQ1()
	m1, m2, m3, m4, m5 := s.msgs[0], s.msgs[1], s.msgs[2], s.msgs[3], s.msgs[4]
	torn := slices.Clone(m3)
	torn[kvHeaderLen+3] ^= 0x40
	otherRun := encodeValue(valueID{gen: kvGen, seed: 8, client: queueClient, key: queueKey, version: 3}, 64)
	unwritten := encodeValue(valueID{gen: kvGen, seed: 7, client: queueClient, key: queueKey, version: 99}, 64)
	pass := queueWant{}
	prefix := RulePrefixConsistency
	acked := RuleAckedSurvives
	rows := []queueRow{
		{
			name: "the whole queue", crashed: true, k: 9, a: 3, s: 4, t: 1, pa: 1,
			drained: [][]byte{m1, m2, m3},
			loose:   pass, durable: queueWant{RuleNoResurrection, "delivers message"},
		},
		{
			name: "head gone", crashed: true, k: 9, a: 3, s: 4, t: 1, pa: 1,
			drained: [][]byte{m2, m3},
			loose:   pass, durable: pass,
		},
		{
			name: "head gone, started tail kept", crashed: true, k: 9, a: 3, s: 4, t: 1, pa: 1,
			drained: [][]byte{m2, m3, m4},
			loose:   pass, durable: pass,
		},
		{
			name: "everything kept", crashed: true, k: 9, a: 3, s: 4, t: 1, pa: 1,
			drained: [][]byte{m1, m2, m3, m4},
			loose:   pass, durable: queueWant{RuleNoResurrection, "delivers message"},
		},
		{
			name: "acked message after the head gone", crashed: true, k: 9, a: 3, s: 4, t: 1, pa: 1,
			drained: [][]byte{m3},
			loose:   queueWant{acked, "starts at message"}, durable: queueWant{acked, "starts at message"},
		},
		{
			name: "acked tail gone", crashed: true, k: 9, a: 3, s: 4, t: 1, pa: 1,
			drained: [][]byte{m2},
			loose:   queueWant{acked, "ends at message"}, durable: queueWant{acked, "ends at message"},
		},
		{
			name: "the whole queue gone", crashed: true, k: 9, a: 3, s: 4, t: 1, pa: 1,
			drained: nil,
			loose:   queueWant{acked, "is empty, want message"}, durable: queueWant{acked, "is empty, want message"},
		},
		{
			name: "message whose push had not started", crashed: true, k: 9, a: 3, s: 4, t: 1, pa: 1,
			drained: [][]byte{m2, m3, m4, m5},
			loose:   queueWant{prefix, "whose push had not started"}, durable: queueWant{prefix, "whose push had not started"},
		},
		{
			name: "hole in the middle", crashed: true, k: 9, a: 3, s: 4, t: 1, pa: 1,
			drained: [][]byte{m2, m4},
			loose:   queueWant{prefix, "(a hole)"}, durable: queueWant{prefix, "(a hole)"},
		},
		{
			name: "duplicate in the middle", crashed: true, k: 9, a: 3, s: 4, t: 1, pa: 1,
			drained: [][]byte{m2, m2, m3},
			loose:   queueWant{prefix, "a duplicate or a reorder"}, durable: queueWant{prefix, "a duplicate or a reorder"},
		},
		{
			name: "reorder", crashed: true, k: 9, a: 3, s: 4, t: 1, pa: 1,
			drained: [][]byte{m3, m2},
			loose:   queueWant{prefix, "a duplicate or a reorder"}, durable: queueWant{prefix, "a duplicate or a reorder"},
		},
		{
			name: "torn body", crashed: true, k: 9, a: 3, s: 4, t: 1, pa: 1,
			drained: [][]byte{m2, torn},
			loose:   queueWant{prefix, "holds bytes no push wrote"}, durable: queueWant{prefix, "holds bytes no push wrote"},
		},
		{
			name: "another run's message", crashed: true, k: 9, a: 3, s: 4, t: 1, pa: 1,
			drained: [][]byte{m2, otherRun},
			loose:   queueWant{prefix, "another queue or run"}, durable: queueWant{prefix, "another queue or run"},
		},
		{
			name: "a version no push wrote", crashed: true, k: 9, a: 3, s: 4, t: 1, pa: 1,
			drained: [][]byte{m2, unwritten},
			loose:   queueWant{prefix, "never pushed"}, durable: queueWant{prefix, "never pushed"},
		},
		{
			name: "version 0", crashed: true, k: 9, a: 3, s: 4, t: 1, pa: 1,
			drained: [][]byte{m2, encodeValue(valueID{gen: kvGen, seed: 7, client: queueClient, key: queueKey, version: 0}, 64)},
			loose:   queueWant{prefix, "never pushed"}, durable: queueWant{prefix, "never pushed"},
		},
		{
			name: "another generator's message", crashed: true, k: 9, a: 3, s: 4, t: 1, pa: 1,
			drained: [][]byte{m2, encodeValue(valueID{gen: kvGen + 1, seed: 7, client: queueClient, key: queueKey, version: 3}, 64)},
			loose:   queueWant{prefix, "another queue or run"}, durable: queueWant{prefix, "another queue or run"},
		},
		{
			name: "another client's message", crashed: true, k: 9, a: 3, s: 4, t: 1, pa: 1,
			drained: [][]byte{m2, encodeValue(valueID{gen: kvGen, seed: 7, client: queueClient + 1, key: queueKey, version: 3}, 64)},
			loose:   queueWant{prefix, "another queue or run"}, durable: queueWant{prefix, "another queue or run"},
		},
		{
			name: "another key's message", crashed: true, k: 9, a: 3, s: 4, t: 1, pa: 1,
			drained: [][]byte{m2, encodeValue(valueID{gen: kvGen, seed: 7, client: queueClient, key: queueKey + 1, version: 3}, 64)},
			loose:   queueWant{prefix, "another queue or run"}, durable: queueWant{prefix, "another queue or run"},
		},
		{
			name: "pop started, not acked", crashed: true, k: 7, a: 3, s: 3, t: 1, pa: 0,
			drained: [][]byte{m1, m2, m3},
			loose:   pass, durable: pass,
		},
		{
			name: "pop started, not acked, head gone", crashed: true, k: 7, a: 3, s: 3, t: 1, pa: 0,
			drained: [][]byte{m2, m3},
			loose:   pass, durable: pass,
		},
		{
			name: "pop started, not acked, started tail kept", crashed: true, k: 7, a: 3, s: 3, t: 1, pa: 0,
			drained: [][]byte{m2, m3, m4},
			loose:   queueWant{prefix, "whose push had not started"}, durable: queueWant{prefix, "whose push had not started"},
		},
		{
			name: "pop acked exactly at the crash", crashed: true, k: 8, a: 3, s: 3, t: 1, pa: 1,
			drained: [][]byte{m1, m2, m3},
			loose:   pass, durable: queueWant{RuleNoResurrection, "delivers message"},
		},
		{
			name: "pop began at the crash", crashed: true, k: 6, a: 3, s: 3, t: 0, pa: 0,
			drained: [][]byte{m2, m3},
			loose:   queueWant{acked, "starts at message"}, durable: queueWant{acked, "starts at message"},
		},
		{
			name: "pop began at the crash, head kept", crashed: true, k: 6, a: 3, s: 3, t: 0, pa: 0,
			drained: [][]byte{m1, m2, m3},
			loose:   pass, durable: pass,
		},
		{
			name: "push not acked, head kept", crashed: true, k: 5, a: 2, s: 3, t: 0, pa: 0,
			drained: [][]byte{m1, m2},
			loose:   pass, durable: pass,
		},
		{
			name: "push not acked, head gone", crashed: true, k: 5, a: 2, s: 3, t: 0, pa: 0,
			drained: [][]byte{m2, m3},
			loose:   queueWant{acked, "starts at message"}, durable: queueWant{acked, "starts at message"},
		},
		{
			name: "no crash, head gone", a: 5, s: 5, t: 2, pa: 2,
			drained: [][]byte{m3, m4, m5},
			loose:   pass, durable: pass,
		},
		{
			name: "no crash, everything kept", a: 5, s: 5, t: 2, pa: 2,
			drained: [][]byte{m1, m2, m3, m4, m5},
			loose:   pass, durable: queueWant{RuleNoResurrection, "delivers message"},
		},
		{
			name: "no crash, acked tail gone", a: 5, s: 5, t: 2, pa: 2,
			drained: [][]byte{m3, m4},
			loose:   queueWant{acked, "ends at message"}, durable: queueWant{acked, "ends at message"},
		},
	}
	for _, r := range rows {
		for _, durablePop := range []bool{false, true} {
			want := r.loose
			if durablePop {
				want = r.durable
			}
			c := cut{crashed: r.crashed, k: r.k}
			rule, detail := s.verdict(t, c, durablePop, r.drained)
			if rule != want.rule || !strings.Contains(detail, want.needle) {
				t.Errorf("%s (A=%d S=%d T=%d Pa=%d, durablePop=%v): got rule %q detail %q, want rule %q with %q",
					r.name, r.a, r.s, r.t, r.pa, durablePop, rule, detail, want.rule, want.needle)
			}
		}
	}
}

// queueDetail is one scenario and the whole detail the check must report
// for it.
type queueDetail struct {
	name    string       // the scenario's name
	s       *queueScript // the history to check
	c       cut          // the cut to check it at
	durable bool         // the durablePop setting
	drained [][]byte     // what the reopened store holds, in queue order
	rule    string       // the rule the scenario breaks
	want    string       // the whole detail, including the cut
}

// TestQueueDetailText pins the whole detail of every form the check can
// report, one scenario per form: a wrong number in a detail cannot pass on
// a needle alone.
func TestQueueDetailText(t *testing.T) {
	q1 := queueQ1()
	m1, m2, m3, m4, m5 := q1.msgs[0], q1.msgs[1], q1.msgs[2], q1.msgs[3], q1.msgs[4]
	torn := slices.Clone(m3)
	torn[kvHeaderLen+3] ^= 0x40
	otherRun := encodeValue(valueID{gen: kvGen, seed: 8, client: queueClient, key: queueKey, version: 3}, 64)
	// The first version above every push the workload made: a number it
	// never wrote, not merely one whose push had not started.
	unwritten := encodeValue(valueID{gen: kvGen, seed: 7, client: queueClient, key: queueKey, version: uint32(len(q1.m.pushes) + 1)}, 64)
	k9 := cut{crashed: true, k: 9}

	foreign := newQueueScript(false)
	foreign.push(2, nil)
	foreign.popBytes(2, []byte("x"))
	outOfOrder := newQueueScript(false)
	outOfOrder.push(2, nil).push(2, nil)
	outOfOrder.pop(2, 2, nil)
	headHole := newQueueScript(true)
	headHole.push(2, nil).push(2, nil).push(2, nil)

	rows := []queueDetail{
		{name: "pop returned foreign bytes", s: foreign, c: cut{}, rule: RulePrefixConsistency,
			want: "returned bytes no push wrote; no crash"},
		{name: "pop returned the wrong message", s: outOfOrder, c: cut{}, rule: RulePrefixConsistency,
			want: "returned message 2, want message 1; no crash"},
		{name: "drained bytes are torn", s: q1, c: k9, drained: [][]byte{m2, torn}, rule: RulePrefixConsistency,
			want: "holds bytes no push wrote (checksum mismatch); crash after candidate 9"},
		{name: "drained message of another run", s: q1, c: k9, drained: [][]byte{m2, otherRun}, rule: RulePrefixConsistency,
			want: "holds a message of another queue or run (gen 1, seed 8, client 0, key 0); crash after candidate 9"},
		{name: "drained message never pushed", s: q1, c: k9, drained: [][]byte{m2, unwritten}, rule: RulePrefixConsistency,
			want: "holds message number 6, which the workload never pushed; crash after candidate 9"},
		{name: "drained hole", s: q1, c: k9, drained: [][]byte{m2, m4}, rule: RulePrefixConsistency,
			want: "holds message 4 after message 2 (a hole); crash after candidate 9"},
		{name: "drained duplicate", s: q1, c: k9, drained: [][]byte{m2, m2, m3}, rule: RulePrefixConsistency,
			want: "holds message 2 after message 2 (a duplicate or a reorder); crash after candidate 9"},
		{name: "drained message not started", s: q1, c: k9, drained: [][]byte{m2, m3, m4, m5}, rule: RulePrefixConsistency,
			want: "holds message 5, whose push had not started; crash after candidate 9"},
		{name: "hole at the head", s: headHole, c: cut{crashed: true, k: 5}, drained: [][]byte{headHole.msgs[1], headHole.msgs[2]}, rule: RulePrefixConsistency,
			want: "skips to message 2: message 1 is missing and no started pop could have taken it (a hole at the head); crash after candidate 5"},
		{name: "empty queue with an acked message", s: q1, c: k9, rule: RuleAckedSurvives,
			want: "is empty, want message 2: its push is acked and no started pop could have taken it; crash after candidate 9"},
		{name: "run starts above an acked message", s: q1, c: k9, drained: [][]byte{m3}, rule: RuleAckedSurvives,
			want: "starts at message 3, want message 2: its push is acked and no started pop could have taken it; crash after candidate 9"},
		{name: "run ends below an acked message", s: q1, c: k9, drained: [][]byte{m2}, rule: RuleAckedSurvives,
			want: "ends at message 2, want at least message 3: its push is acked; crash after candidate 9"},
		{name: "acked pop delivered again", s: q1, c: k9, durable: true, drained: [][]byte{m1, m2, m3}, rule: RuleNoResurrection,
			want: "delivers message 1 again: its pop is acked; crash after candidate 9"},
	}
	for _, r := range rows {
		rule, detail := r.s.verdict(t, r.c, r.durable, r.drained)
		if rule != r.rule || detail != r.want {
			t.Errorf("%s: got %q %q, want %q %q", r.name, rule, detail, r.rule, r.want)
		}
	}
}

// TestQueuePendingPush: a push that has not returned is started but not
// acked. It may be in the image and may be the first message there, but it
// cannot excuse a missing acked message below it.
func TestQueuePendingPush(t *testing.T) {
	s := newQueueScript(false)
	s.push(2, nil)
	s.pushPending(2)
	c := cut{crashed: true, k: 4} // A=1, S=2, T=0, Pa=0
	if rule, detail := s.verdict(t, c, false, [][]byte{s.msgs[0], s.msgs[1]}); rule != "" {
		t.Errorf("m1 m2, pending push: got %q %q, want a pass", rule, detail)
	}
	want := "starts at message 2, want message 1: its push is acked and no started pop could have taken it; crash after candidate 4"
	for _, durablePop := range []bool{false, true} {
		if rule, detail := s.verdict(t, c, durablePop, [][]byte{s.msgs[1]}); rule != RuleAckedSurvives || detail != want {
			t.Errorf("m2, pending push (durablePop=%v): got %q %q, want %q %q", durablePop, rule, detail, RuleAckedSurvives, want)
		}
	}
}

// TestQueuePendingPop: a pop that has not returned may have removed a
// message, so it widens what the image may hold, with durability at the
// call's return and at Sync alike.
func TestQueuePendingPop(t *testing.T) {
	s := newQueueScript(false)
	s.push(2, nil).push(2, nil)
	s.popPending(2)
	c := cut{crashed: true, k: 6} // A=2, S=2, T=1, Pa=0
	for _, durablePop := range []bool{false, true} {
		for _, drained := range [][][]byte{{s.msgs[1]}, {s.msgs[0], s.msgs[1]}} {
			if rule, detail := s.verdict(t, c, durablePop, drained); rule != "" {
				t.Errorf("pending pop, drained %d (durablePop=%v): got %q %q, want a pass", len(drained), durablePop, rule, detail)
			}
		}
	}

	// The same with durability at Sync: the Sync acks the pushes, and the
	// pop that starts after it is still unacked when the crash hits.
	atSync := newQueueScript(true)
	atSync.push(2, nil).push(2, nil)
	atSync.sync(1, nil)
	atSync.popPending(2)
	c = cut{crashed: true, k: 7} // A=2, S=2, T=1, Pa=0
	for _, durablePop := range []bool{false, true} {
		if rule, detail := atSync.verdict(t, c, durablePop, [][]byte{atSync.msgs[1]}); rule != "" {
			t.Errorf("pending pop at Sync, m2 (durablePop=%v): got %q %q, want a pass", durablePop, rule, detail)
		}
	}
}

// TestQueueAckBoundary: the acked-survives head check is inclusive at
// A = T+1. A run that starts above T+1 while T+1 is acked is a lost acked
// message, not a hole at the head, even with T >= 1.
func TestQueueAckBoundary(t *testing.T) {
	s := newQueueScript(false)
	s.push(2, nil).push(2, nil).push(2, nil)
	s.pop(2, 1, nil).pop(2, 2, nil)
	s.push(2, nil)
	c := cut{crashed: true, k: 11} // A=3, S=4, T=2, Pa=2
	want := "starts at message 4, want message 3: its push is acked and no started pop could have taken it; crash after candidate 11"
	for _, durablePop := range []bool{false, true} {
		if rule, detail := s.verdict(t, c, durablePop, [][]byte{s.msgs[3]}); rule != RuleAckedSurvives || detail != want {
			t.Errorf("m4 (durablePop=%v): got %q %q, want %q %q", durablePop, rule, detail, RuleAckedSurvives, want)
		}
	}
}

// TestQueueHeadHole: a run that starts above message 1, with no acked push
// that must survive, is a hole at the head of the queue.
func TestQueueHeadHole(t *testing.T) {
	s := newQueueScript(true)
	s.push(2, nil).push(2, nil).push(2, nil)
	c := cut{crashed: true, k: 5}
	if rule, detail := s.verdict(t, c, false, [][]byte{s.msgs[1], s.msgs[2]}); rule != RulePrefixConsistency || !strings.Contains(detail, "a hole at the head") {
		t.Errorf("drained m2 m3: got %q %q, want prefix-consistency with the head hole", rule, detail)
	}
	for _, drained := range [][][]byte{{s.msgs[0], s.msgs[1], s.msgs[2]}, {s.msgs[0]}, nil} {
		if rule, detail := s.verdict(t, c, false, drained); rule != "" {
			t.Errorf("drained %d messages: got %q %q, want a pass", len(drained), rule, detail)
		}
	}
}

// TestQueueAllPopped: with every message popped and the pop acked, an empty
// queue passes; with durablePop the popped message's return is a
// resurrection.
func TestQueueAllPopped(t *testing.T) {
	s := newQueueScript(false)
	s.push(2, nil)
	s.pop(2, 1, nil)
	c := cut{crashed: true, k: 5}
	for _, durablePop := range []bool{false, true} {
		if rule, detail := s.verdict(t, c, durablePop, nil); rule != "" {
			t.Errorf("none (durablePop=%v): got %q %q, want a pass", durablePop, rule, detail)
		}
	}
	if rule, detail := s.verdict(t, c, false, [][]byte{s.msgs[0]}); rule != "" {
		t.Errorf("m1 without durablePop: got %q %q, want a pass", rule, detail)
	}
	if rule, detail := s.verdict(t, c, true, [][]byte{s.msgs[0]}); rule != RuleNoResurrection || !strings.Contains(detail, "delivers message") {
		t.Errorf("m1 with durablePop: got %q %q, want no-resurrection", rule, detail)
	}
}

// TestQueueAckedAtCrashWithoutDisk: a push or a pop that made no disk
// operation and returned at k began and is acked. The message such a push
// made may be there, and must be; the message such a pop took may be gone,
// because the workload had it before the power went, but no other may.
func TestQueueAckedAtCrashWithoutDisk(t *testing.T) {
	crash := cut{crashed: true, k: 2}
	s := newQueueScript(false).push(2, nil).push(0, nil) // pushes 0-2, 2-2
	if rule, detail := s.verdict(t, crash, false, s.msgs); rule != "" {
		t.Errorf("push, m1 m2: got %q %q, want a pass", rule, detail)
	}
	if rule, _ := s.verdict(t, crash, false, s.msgs[:1]); rule != RuleAckedSurvives {
		t.Errorf("push, m1: verdict %q, want %q", rule, RuleAckedSurvives)
	}
	p := newQueueScript(false).push(2, nil).pop(0, 1, nil) // push 0-2, pop 2-2
	for _, durablePop := range []bool{false, true} {
		if rule, detail := p.verdict(t, crash, durablePop, nil); rule != "" {
			t.Errorf("pop, none (durablePop=%v): got %q %q, want a pass", durablePop, rule, detail)
		}
	}
	if rule, _ := p.verdict(t, crash, true, p.msgs); rule != RuleNoResurrection {
		t.Errorf("pop, m1 with durablePop: verdict %q, want %q", rule, RuleNoResurrection)
	}
	q := newQueueScript(false).push(1, nil).push(1, nil).pop(0, 1, nil) // pushes 0-1, 1-2, pop 2-2
	if rule, _ := q.verdict(t, crash, false, nil); rule != RuleAckedSurvives {
		t.Errorf("pop of m1, none: verdict %q, want %q: no pop took m2", rule, RuleAckedSurvives)
	}
}

// TestQueueEmptyPopTakesNothing: a pop that returned "empty" removed no
// message, so it does not widen what the image may hold.
func TestQueueEmptyPopTakesNothing(t *testing.T) {
	s := newQueueScript(false)
	s.push(2, nil)
	s.pop(2, 1, nil)
	s.pop(0, 0, nil)
	s.push(2, nil)
	c := cut{}
	if rule, detail := s.verdict(t, c, false, nil); rule != RuleAckedSurvives || !strings.Contains(detail, "is empty, want message") {
		t.Errorf("none: got %q %q, want acked-survives on an empty queue", rule, detail)
	}
	for _, durablePop := range []bool{false, true} {
		if rule, detail := s.verdict(t, c, durablePop, [][]byte{s.msgs[1]}); rule != "" {
			t.Errorf("m2 (durablePop=%v): got %q %q, want a pass", durablePop, rule, detail)
		}
	}
}

// TestQueueUnknownPop: a pop that returned an error may have removed a
// message, so it widens what the image may hold; a later pop or push after
// it is a workload bug.
func TestQueueUnknownPop(t *testing.T) {
	s := newQueueScript(false)
	s.push(2, nil)
	s.push(2, nil)
	s.pop(0, 0, errStore)
	c := cut{}
	for _, durablePop := range []bool{false, true} {
		if rule, detail := s.verdict(t, c, durablePop, [][]byte{s.msgs[0], s.msgs[1]}); rule != "" {
			t.Errorf("m1 m2 (durablePop=%v): got %q %q, want a pass", durablePop, rule, detail)
		}
		if rule, detail := s.verdict(t, c, durablePop, [][]byte{s.msgs[1]}); rule != "" {
			t.Errorf("m2 (durablePop=%v): got %q %q, want a pass", durablePop, rule, detail)
		}
		if rule, detail := s.verdict(t, c, durablePop, nil); rule != RuleAckedSurvives {
			t.Errorf("none (durablePop=%v): got %q %q, want acked-survives", durablePop, rule, detail)
		}
	}
	func() {
		defer func() {
			if r := recover(); r != "crashtest: pop after a pop that did not return nil" {
				t.Errorf("pop after a failed pop: recover() = %v, want the failed-pop panic", r)
			}
		}()
		s.m.pop()
	}()
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("push after a failed pop panicked: %v", r)
			}
		}()
		o, _ := s.m.push(64)
		o.done(nil)
	}()
}

// TestQueuePushAfterFailedPushPanics: a push after one that returned an
// error is a workload bug.
func TestQueuePushAfterFailedPushPanics(t *testing.T) {
	s := newQueueScript(false)
	s.push(2, errStore)
	defer func() {
		if r := recover(); r != "crashtest: push after a push that did not return nil" {
			t.Errorf("push after a failed push: recover() = %v, want the failed-push panic", r)
		}
	}()
	s.push(2, nil)
}

// TestQueuePopOutOfOrder: a pop that returns a message out of order, or
// bytes no push wrote, breaks prefix-consistency on the pop itself.
func TestQueuePopOutOfOrder(t *testing.T) {
	s := newQueueScript(false)
	s.push(2, nil)
	s.push(2, nil)
	s.pop(2, 2, nil)
	for _, drained := range [][][]byte{nil, {s.msgs[0], s.msgs[1]}} {
		if rule, detail := s.verdict(t, cut{}, false, drained); rule != RulePrefixConsistency || !strings.Contains(detail, "returned message") {
			t.Errorf("pop returns m2 (drained %d): got %q %q, want prefix-consistency on the pop", len(drained), rule, detail)
		}
	}
	other := newQueueScript(false)
	other.push(2, nil)
	other.push(2, nil)
	other.popBytes(2, []byte("x"))
	if rule, detail := other.verdict(t, cut{}, false, nil); rule != RulePrefixConsistency || !strings.Contains(detail, "returned bytes no push wrote") {
		t.Errorf("pop returns foreign bytes: got %q %q, want prefix-consistency on the pop", rule, detail)
	}
	for _, foreign := range []valueID{
		{gen: kvGen + 1, seed: 7, client: queueClient, key: queueKey, version: 1},
		{gen: kvGen, seed: 8, client: queueClient, key: queueKey, version: 1},
		{gen: kvGen, seed: 7, client: queueClient + 1, key: queueKey, version: 1},
		{gen: kvGen, seed: 7, client: queueClient, key: queueKey + 1, version: 1},
	} {
		fs := newQueueScript(false)
		fs.push(2, nil)
		fs.popBytes(2, encodeValue(foreign, 64))
		if rule, detail := fs.verdict(t, cut{}, false, nil); rule != RulePrefixConsistency || !strings.Contains(detail, "returned bytes no push wrote") {
			t.Errorf("pop returns %+v: got %q %q, want prefix-consistency on the pop", foreign, rule, detail)
		}
	}
}

// TestQueuePopDuplicate: a pop that returns a message below the one it must
// hold is a duplicate or a reorder before the crash, not only a message
// above it.
func TestQueuePopDuplicate(t *testing.T) {
	// Two pops both return m1: the second must have returned m2.
	s := newQueueScript(false)
	s.push(2, nil).push(2, nil)
	s.pop(2, 1, nil).pop(2, 1, nil)
	want := "returned message 1, want message 2; no crash"
	for _, durablePop := range []bool{false, true} {
		if rule, detail := s.verdict(t, cut{}, durablePop, [][]byte{s.msgs[1]}); rule != RulePrefixConsistency || detail != want {
			t.Errorf("two pops return m1 (durablePop=%v): got %q %q, want %q %q", durablePop, rule, detail, RulePrefixConsistency, want)
		}
	}

	// Pops return m2 then m1: the first must have returned m1.
	s = newQueueScript(false)
	s.push(2, nil).push(2, nil)
	s.pop(2, 2, nil).pop(2, 1, nil)
	want = "returned message 2, want message 1; no crash"
	if rule, detail := s.verdict(t, cut{}, false, nil); rule != RulePrefixConsistency || detail != want {
		t.Errorf("pops return m2 then m1: got %q %q, want %q %q", rule, detail, RulePrefixConsistency, want)
	}
}

// TestQueueSyncAcks: with durability at Sync, a pop is acked only when the
// Sync that covers it returned, so a crash before that leaves it a started
// pop that may have removed a message.
func TestQueueSyncAcks(t *testing.T) {
	s := newQueueScript(true)
	s.push(2, nil).push(2, nil)
	s.pop(2, 1, nil)
	s.sync(1, nil)
	s.push(2, nil)
	c := cut{crashed: true, k: 8}
	if rule, detail := s.verdict(t, c, false, [][]byte{s.msgs[1]}); rule != "" {
		t.Errorf("k=8 m2: got %q %q, want a pass", rule, detail)
	}
	if rule, detail := s.verdict(t, c, true, [][]byte{s.msgs[0], s.msgs[1]}); rule != RuleNoResurrection || !strings.Contains(detail, "delivers message") {
		t.Errorf("k=8 m1 m2 with durablePop: got %q %q, want no-resurrection", rule, detail)
	}
	before := cut{crashed: true, k: 6}
	for _, durablePop := range []bool{false, true} {
		for _, drained := range [][][]byte{nil, {s.msgs[1]}, {s.msgs[0], s.msgs[1]}} {
			if rule, detail := s.verdict(t, before, durablePop, drained); rule != "" {
				t.Errorf("k=6 drained %d (durablePop=%v): got %q %q, want a pass", len(drained), durablePop, rule, detail)
			}
		}
	}
}

// TestQueueModelConcurrent: the pusher and the popper record calls from
// their own goroutines; the model sees every call (run it with -race).
func TestQueueModelConcurrent(t *testing.T) {
	var mu sync.Mutex
	var mark int64
	m := newQueueModel(5, func() int64 { mu.Lock(); defer mu.Unlock(); mark++; return mark }, false)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 200 {
			o, _ := m.push(50)
			o.done(nil)
		}
	}()
	go func() {
		defer wg.Done()
		for range 200 {
			p := m.pop()
			p.done(nil, false, nil)
		}
	}()
	wg.Wait()
	if len(m.pushes) != 200 || len(m.pops) != 200 {
		t.Fatalf("recorded %d pushes and %d pops, want 200 and 200", len(m.pushes), len(m.pops))
	}
}
