package crashtest

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// The batch rule's tests: the check's table over one classification each
// (TestKVBatchCheckTable), the ack and error events of a batch's ops
// (TestKVDoneBatch), the workload with Batch end to end over a fake store
// cut at every candidate (TestKVBatchAtomic, TestKVBatchSplit,
// TestKVBatchErrorNotAcked), and the wiring the other fields already have
// (TestKVBatchWiring, TestKVBatchGenerator, TestRunKVNoBatchCalls).

// marksSrc is a mark source a test sets: a recorded call reads the value it
// holds when it begins and when it is done, so a test lays a history out at
// the marks it names.
type marksSrc struct {
	v int64 // the mark the next begin or done reads
}

func (m *marksSrc) mark() int64 { return m.v }

// batchModel is a hand-built model for the batch check's table: calls
// recorded at the marks the test sets, and what the store holds for each
// key. begin and end are crash-mark values, the same numbers a cut's k is
// compared with.
type batchModel struct {
	m     *kvModel          // the model under the check
	ms    *marksSrc         // the mark source
	holds map[uint32]heldAt // what the store holds, by key index
}

// heldAt is one key's read at the check.
type heldAt struct {
	v     []byte // the value; nil with found false
	found bool   // the key holds a value
	err   error  // the read's error; nil reads v and found
}

// newBatchModel returns an empty model whose store holds nothing.
func newBatchModel(atSync bool) *batchModel {
	ms := &marksSrc{}
	return &batchModel{m: newKVModel(1, ms.mark, atSync), ms: ms, holds: map[uint32]heldAt{}}
}

// put records a Put of key by client that begins at begin and returns nil
// at end, and returns the value it wrote.
func (b *batchModel) put(client, key uint32, size int, begin, end int64) []byte {
	b.ms.v = begin
	o, v := b.m.put(client, key, size)
	b.ms.v = end
	o.done(nil)
	return v
}

// del records a Delete of key by client that begins at begin and returns
// nil at end.
func (b *batchModel) del(client, key uint32, begin, end int64) *op {
	b.ms.v = begin
	o := b.m.del(client, key)
	b.ms.v = end
	o.done(nil)
	return o
}

// sync records a Sync that begins at begin and returns nil at end.
func (b *batchModel) sync(begin, end int64) *op {
	b.ms.v = begin
	o := b.m.h.sync()
	b.ms.v = end
	o.done(nil)
	return o
}

// batch records one Batch call of client that begins at begin and returns
// err at end: the writes in order, a put of size or a delete. It returns
// the values the store was handed, in the writes' order.
func (b *batchModel) batch(client uint32, begin, end int64, err error, ops ...kvBatchOp) []KVOp {
	b.ms.v = begin
	bt, kvs := b.m.batch(client, ops)
	b.ms.v = end
	b.m.h.doneBatch(bt.ops, err)
	return kvs
}

// hold makes the store hold v for key; holdAbsent makes it hold nothing;
// holdErr makes the read of key return err.
func (b *batchModel) hold(key uint32, v []byte)   { b.holds[key] = heldAt{v: v, found: true} }
func (b *batchModel) holdAbsent(key uint32)       { b.holds[key] = heldAt{} }
func (b *batchModel) holdErr(key uint32, e error) { b.holds[key] = heldAt{err: e} }

// check runs the model's check at c over what the store holds. Every read
// returns the same buffer, overwritten by the next one, as a store's Get
// may: a check that keeps a value without copying it fails the table.
func (b *batchModel) check(c cut) []violation {
	var buf []byte // the one read buffer
	vs, err := b.m.check(c, func(key []byte) ([]byte, bool, error) {
		i, e := strconv.ParseUint(strings.TrimPrefix(string(key), "k"), 10, 32)
		if e != nil {
			panic("batchModel.check: key " + string(key))
		}
		h := b.holds[uint32(i)]
		if h.err != nil {
			return nil, false, h.err
		}
		if !h.found {
			return nil, false, nil
		}
		for i := range buf {
			buf[i] = 0
		}
		buf = append(buf[:0], h.v...)
		return buf, true, nil
	})
	if err != nil {
		panic("batchModel.check: " + err.Error())
	}
	return vs
}

// rulesOf names the rules vs breaks, one per violation, in vs' order.
func rulesOf(vs []violation) []string {
	out := make([]string, 0, len(vs))
	for _, v := range vs {
		out = append(out, v.rule)
	}
	return out
}

// batchPuts is the base scenario: an acked put on each of keys 1 and 2,
// then a two-key batch of puts with the marks and the error the caller
// gives. It returns the values the store was handed and the pre-batch
// values of keys 1 and 2.
func batchPuts(b *batchModel, begin, end int64, err error) (kvs []KVOp, pre1, pre2 []byte) {
	pre1 = b.put(0, 1, 40, 1, 2)
	pre2 = b.put(0, 2, 40, 3, 4)
	kvs = b.batch(0, begin, end, err,
		kvBatchOp{kind: opPut, key: 1, size: 40}, kvBatchOp{kind: opPut, key: 2, size: 40})
	return kvs, pre1, pre2
}

// TestKVBatchCheckTable is the batch check's table: one row per
// classification of one key of a batch — in, out, or neither — for a put
// and for a delete entry, with the batch acked and not, the crash before,
// inside and after the batch, with no crash, after a clean reopen, and with
// a key that broke another rule or could not be read. Each row records a
// history, says what the store holds, and names the rules the check must
// break, in the order the check reports them. The first row also pins the
// violation's text. A row whose comment names a mutant is the one that
// kills it.
func TestKVBatchCheckTable(t *testing.T) {
	errRead := errors.New("read k000002/data: bad block")
	// coveredDelete records key 2 with an acked put and an acked delete,
	// then a batch of a put on key 1 and a delete of key 2 at the marks
	// given: two delete positions in key 2's window, one of them the
	// batch's. It returns the values the store was handed.
	coveredDelete := func(b *batchModel, begin, end int64) []KVOp {
		b.put(0, 1, 40, 1, 2)
		b.put(0, 2, 40, 3, 4)
		b.del(0, 2, 5, 6) // the last acked call on key 2
		return b.batch(0, begin, end, nil,
			kvBatchOp{kind: opPut, key: 1, size: 40}, kvBatchOp{kind: opDelete, key: 2})
	}
	type row struct {
		name   string
		atSync bool
		rec    func(b *batchModel) // the history and what the store holds
		cut    cut
		want   []string // the rules the check must break, in check order
	}
	rows := []row{
		{
			name: "put in, older value out, unacked inside the batch",
			rec: func(b *batchModel) {
				kvs, _, pre2 := batchPuts(b, 5, 9, nil)
				b.hold(1, kvs[0].Value) // the batch's write is there
				b.hold(2, pre2)         // an older value stands in its place
			},
			cut:  cut{crashed: true, k: 6},
			want: []string{RuleAtomicBatch},
		},
		{
			name: "delete in, older value out",
			rec: func(b *batchModel) {
				b.put(0, 1, 40, 1, 2)
				pre2 := b.put(0, 2, 40, 3, 4)
				b.batch(0, 5, 9, nil,
					kvBatchOp{kind: opDelete, key: 1}, kvBatchOp{kind: opPut, key: 2, size: 40})
				b.holdAbsent(1) // the batch's delete is there
				b.hold(2, pre2) // an older value stands in the put's place
			},
			cut:  cut{crashed: true, k: 6},
			want: []string{RuleAtomicBatch},
		},
		{
			name: "a later put covers the batch's write", // kills covered-key-counted-out
			rec: func(b *batchModel) {
				kvs, _, _ := batchPuts(b, 5, 9, nil)
				late := b.put(0, 2, 40, 6, 10) // began before the crash, unacked
				b.hold(1, kvs[0].Value)
				b.hold(2, late) // the later put's value is what the store holds
			},
			cut:  cut{crashed: true, k: 7},
			want: nil,
		},
		{
			// kills acked-call-not-started: the store writes nothing for the
			// second delete, so it begins and is acked at the crash candidate.
			name: "a later delete of the absent key, acked at the crash with no disk operation",
			rec: func(b *batchModel) {
				kvs := coveredDelete(b, 7, 9)
				b.del(0, 2, 9, 9)
				b.hold(1, kvs[0].Value)
				b.holdAbsent(2)
			},
			cut:  cut{crashed: true, k: 9},
			want: nil,
		},
		{
			name: "a later delete covers the batch's write", // kills covered-key-counted-out
			rec: func(b *batchModel) {
				b.put(0, 2, 40, 1, 2)
				kvs := b.batch(0, 5, 9, nil, kvBatchOp{kind: opPut, key: 1, size: 40}, kvBatchOp{kind: opPut, key: 2, size: 40})
				b.del(0, 2, 6, 10) // began before the crash, unacked
				b.hold(1, kvs[0].Value)
				b.holdAbsent(2)
			},
			cut:  cut{crashed: true, k: 7},
			want: nil,
		},
		{
			name: "two window deletes say nothing, older value out", // kills in without exactly
			rec: func(b *batchModel) {
				pre1 := b.put(0, 1, 40, 1, 2)
				b.put(0, 2, 40, 3, 4)
				b.del(0, 2, 5, 6) // an acked delete, the last acked call on key 2
				b.batch(0, 7, 11, nil, kvBatchOp{kind: opPut, key: 1, size: 40}, kvBatchOp{kind: opDelete, key: 2})
				b.hold(1, pre1) // the batch's put was lost
				b.holdAbsent(2) // the acked delete and the batch's explain it alike
			},
			cut:  cut{crashed: true, k: 8},
			want: nil,
		},
		{
			name: "two window deletes say nothing, batch write in", // kills out with <=
			rec: func(b *batchModel) {
				kvs := coveredDelete(b, 7, 11)
				b.hold(1, kvs[0].Value) // the batch's put is there
				b.holdAbsent(2)         // the acked delete and the batch's explain it alike
			},
			cut:  cut{crashed: true, k: 8},
			want: nil,
		},
		{
			name: "a delete that had not started stays out of P", // kills not-started-in-P
			rec: func(b *batchModel) {
				pre1 := b.put(0, 1, 40, 1, 2)
				b.put(0, 2, 40, 3, 4)
				b.batch(0, 5, 9, nil, kvBatchOp{kind: opPut, key: 1, size: 40}, kvBatchOp{kind: opDelete, key: 2})
				b.del(0, 2, 12, 13) // began after the crash: not started, not in P
				b.hold(1, pre1)     // the batch's put was lost
				b.holdAbsent(2)     // exactly the batch's delete explains it
			},
			cut:  cut{crashed: true, k: 6},
			want: []string{RuleAtomicBatch},
		},
		{
			name: "a delete before the last acked call stays out of P", // kills the window's last-bound sibling
			rec: func(b *batchModel) {
				b.del(0, 1, 1, 2) // an acked delete, before the acked put
				b.put(0, 1, 40, 3, 4)
				pre2 := b.put(0, 2, 40, 3, 4)
				b.batch(0, 5, 9, nil, kvBatchOp{kind: opPut, key: 2, size: 40}, kvBatchOp{kind: opDelete, key: 1})
				b.hold(2, pre2) // the batch's put was lost
				b.holdAbsent(1) // exactly the batch's delete explains it
			},
			cut:  cut{crashed: true, k: 6},
			want: []string{RuleAtomicBatch},
		},
		{
			name: "a delete with nothing acked says nothing", // kills in without exactly (before the first call)
			rec: func(b *batchModel) {
				pre1 := b.put(0, 1, 40, 1, 2)
				b.batch(0, 5, 9, nil, kvBatchOp{kind: opPut, key: 1, size: 40}, kvBatchOp{kind: opDelete, key: 2})
				b.hold(1, pre1) // the batch's put was lost
				b.holdAbsent(2) // nothing on key 2 is acked: absence is also the state before the batch
			},
			cut:  cut{crashed: true, k: 6},
			want: nil,
		},
		{
			name: "an errored batch, partially applied, is judged",
			rec: func(b *batchModel) {
				first, _, _ := batchPuts(b, 1, 2, nil) // an earlier acked batch: the run is not vacuous
				b.hold(1, first[0].Value)
				b.hold(2, first[1].Value)
				failed := b.batch(0, 5, 6, errFake, kvBatchOp{kind: opPut, key: 3, size: 40}, kvBatchOp{kind: opPut, key: 4, size: 40})
				b.hold(3, failed[0].Value) // the store wrote the first op before the error
				b.holdAbsent(4)            // and not the second
			},
			cut:  cut{crashed: true, k: 7},
			want: []string{RuleAtomicBatch},
		},
		{
			name: "an acked batch's lost write is acked-survives, not the batch rule",
			rec: func(b *batchModel) {
				kvs, _, pre2 := batchPuts(b, 5, 9, nil)
				b.hold(1, kvs[0].Value)
				b.hold(2, pre2)
			},
			cut:  cut{crashed: true, k: 10}, // past the batch's ack: every write of it is demanded
			want: []string{RuleAckedSurvives},
		},
		{
			name: "no crash, an errored batch's partial writes are judged",
			rec: func(b *batchModel) {
				first, _, _ := batchPuts(b, 1, 2, nil) // an earlier acked batch: the run is not vacuous
				b.hold(1, first[0].Value)
				b.hold(2, first[1].Value)
				failed := b.batch(0, 5, 6, errFake, kvBatchOp{kind: opPut, key: 3, size: 40}, kvBatchOp{kind: opPut, key: 4, size: 40})
				b.hold(3, failed[0].Value) // the store wrote the first op before the error
				b.holdAbsent(4)            // and not the second
			},
			cut:  cut{},
			want: []string{RuleAtomicBatch},
		},
		{
			name:   "no crash, an unsynced batch split is judged",
			atSync: true,
			rec: func(b *batchModel) {
				b.put(0, 1, 40, 1, 2)
				pre2 := b.put(0, 2, 40, 3, 4)
				b.sync(5, 6) // acks the two puts
				kvs := b.batch(0, 7, 8, nil, kvBatchOp{kind: opPut, key: 1, size: 40}, kvBatchOp{kind: opPut, key: 2, size: 40})
				b.m.h.unsynced() // the workload ended before the Sync that would have acked the batch
				b.hold(1, kvs[0].Value)
				b.hold(2, pre2)
			},
			cut:  cut{},
			want: []string{RuleAtomicBatch},
		},
		{
			name:   "a clean reopen, an unsynced batch split is judged", // kills the reopen-skip mutant
			atSync: true,
			rec: func(b *batchModel) {
				b.put(0, 1, 40, 1, 2)
				pre2 := b.put(0, 2, 40, 3, 4)
				b.sync(5, 6)
				kvs := b.batch(0, 7, 8, nil, kvBatchOp{kind: opPut, key: 1, size: 40}, kvBatchOp{kind: opPut, key: 2, size: 40})
				b.m.h.unsynced()
				b.hold(1, kvs[0].Value)
				b.hold(2, pre2)
			},
			cut:  cut{note: "after clean reopen 1"},
			want: []string{RuleAtomicBatch},
		},
		{
			name:   "a clean reopen, everything acked, says nothing",
			atSync: true,
			rec: func(b *batchModel) {
				b.put(0, 1, 40, 1, 2)
				pre2 := b.put(0, 2, 40, 3, 4)
				b.sync(5, 6)
				kvs := b.batch(0, 7, 8, nil, kvBatchOp{kind: opPut, key: 1, size: 40}, kvBatchOp{kind: opPut, key: 2, size: 40})
				b.sync(9, 10) // the reopen's Sync acks the batch
				b.hold(1, kvs[0].Value)
				b.hold(2, pre2)
			},
			cut:  cut{note: "after clean reopen 1"},
			want: []string{RuleAckedSurvives},
		},
		{
			name: "a torn key is not judged",
			rec: func(b *batchModel) {
				kvs, _, _ := batchPuts(b, 5, 9, nil)
				b.hold(1, kvs[0].Value)
				b.holds[2] = heldAt{v: []byte("junk"), found: true} // bytes no put wrote
			},
			cut:  cut{crashed: true, k: 6},
			want: []string{RulePrefixConsistency},
		},
		{
			name: "an unreadable key is not judged",
			rec: func(b *batchModel) {
				kvs, _, _ := batchPuts(b, 5, 9, nil)
				b.hold(1, kvs[0].Value)
				b.holdErr(2, errRead)
			},
			cut:  cut{crashed: true, k: 6},
			want: []string{RuleReadableAfterCrash},
		},
		{
			name: "the crash before the batch holds none of it",
			rec: func(b *batchModel) {
				_, pre1, pre2 := batchPuts(b, 8, 9, nil)
				b.hold(1, pre1)
				b.hold(2, pre2)
			},
			cut:  cut{crashed: true, k: 6},
			want: nil,
		},
		{
			name: "the crash after the batch holds all of it",
			rec: func(b *batchModel) {
				kvs, _, _ := batchPuts(b, 5, 9, nil)
				b.hold(1, kvs[0].Value)
				b.hold(2, kvs[1].Value)
			},
			cut:  cut{crashed: true, k: 20},
			want: nil,
		},
		{
			name: "the first in key and the first out key are named",
			rec: func(b *batchModel) {
				pre2 := b.put(0, 2, 40, 1, 2)
				kvs := b.batch(0, 5, 9, nil,
					kvBatchOp{kind: opPut, key: 1, size: 40}, kvBatchOp{kind: opPut, key: 2, size: 40}, kvBatchOp{kind: opPut, key: 3, size: 40})
				b.hold(1, kvs[0].Value)
				b.hold(2, pre2)
				b.hold(3, kvs[2].Value)
			},
			cut:  cut{crashed: true, k: 6},
			want: []string{RuleAtomicBatch},
		},
		{
			name: "the batch is numbered in its client's order",
			rec: func(b *batchModel) {
				first := b.batch(0, 1, 2, nil, kvBatchOp{kind: opPut, key: 1, size: 40}, kvBatchOp{kind: opPut, key: 2, size: 40})
				b.hold(1, first[0].Value)
				b.hold(2, first[1].Value)
				pre3 := b.put(0, 3, 40, 3, 4)
				second := b.batch(0, 5, 9, nil, kvBatchOp{kind: opPut, key: 3, size: 40}, kvBatchOp{kind: opPut, key: 4, size: 40})
				b.hold(3, pre3)
				b.hold(4, second[1].Value)
			},
			cut:  cut{crashed: true, k: 6},
			want: []string{RuleAtomicBatch},
		},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			b := newBatchModel(r.atSync)
			r.rec(b)
			vs := b.check(r.cut)
			if got := rulesOf(vs); !slices.Equal(got, r.want) {
				t.Fatalf("rules = %q, want %q", got, r.want)
			}
			for _, v := range vs {
				if v.rule == RuleAtomicBatch && (strings.Contains(v.detail, "/") || strings.Contains(v.detail, "0x")) {
					t.Errorf("violation %q names a path or an address", v.String())
				}
			}
			switch r.name {
			case "put in, older value out, unacked inside the batch":
				want := RuleAtomicBatch + ": batch 1 of client 0: key k000001 holds the batch's write, key k000002 holds what it held before the batch; crash after candidate 6"
				if vs[0].String() != want {
					t.Errorf("violation = %q, want %q", vs[0].String(), want)
				}
			case "the batch is numbered in its client's order":
				if !strings.Contains(vs[0].subject, "batch 2 of client 0") {
					t.Errorf("violation subject = %q, want the second batch of the client", vs[0].subject)
				}
			}
		})
	}
}

// TestKVDoneBatch pins the two events a batch's ops share: one ack mark for
// the whole batch (done per op would read one mark per op, and with several
// clients the mark can move between the calls), and no ack at all for a
// batch that returned an error. The mark source counts its calls, so done
// per op would give the ops the marks 2, 3, 4 where the batch gives them
// all 2.
func TestKVDoneBatch(t *testing.T) {
	for _, atSync := range []bool{false, true} {
		t.Run(fmt.Sprintf("one ack mark, atSync=%v", atSync), func(t *testing.T) {
			calls := 0
			m := newKVModel(1, func() int64 { calls++; return int64(calls) }, atSync)
			bt, _ := m.batch(0, []kvBatchOp{
				{kind: opPut, key: 1, size: 40}, {kind: opPut, key: 2, size: 40}, {kind: opDelete, key: 3},
			})
			if calls != 1 {
				t.Fatalf("%d marks read recording the batch, want 1: the batch begins at one mark", calls)
			}
			m.h.doneBatch(bt.ops, nil)
			if calls != 2 {
				t.Fatalf("%d marks read ending the batch, want 2: one mark for all the ops", calls)
			}
			for i, o := range bt.ops {
				if o.after != 2 || o.state != opOK {
					t.Errorf("op %d: after %d state %v, want 2 and opOK", i, o.after, o.state)
				}
				want := int64(noAck)
				if !atSync {
					want = 2
				}
				if o.ack != want {
					t.Errorf("op %d: ack %d, want %d: the ops of one batch ack at one mark", i, o.ack, want)
				}
			}
		})
		t.Run(fmt.Sprintf("a Sync acks the batch at one mark, atSync=%v", atSync), func(t *testing.T) {
			calls := 0
			m := newKVModel(1, func() int64 { calls++; return int64(calls) }, atSync)
			bt, _ := m.batch(0, []kvBatchOp{{kind: opPut, key: 1, size: 40}, {kind: opPut, key: 2, size: 40}})
			m.h.doneBatch(bt.ops, nil)
			s := m.h.sync()
			s.done(nil) // the Sync's done acks the calls it covers, at its own return mark
			for i, o := range bt.ops {
				if !atSync {
					if o.ack != 2 {
						t.Errorf("op %d: ack %d, want 2: without Sync the batch acked at its return", i, o.ack)
					}
					continue
				}
				if o.ack != 4 {
					t.Errorf("op %d: ack %d, want 4: the Sync acks the batch at its own return mark", i, o.ack)
				}
			}
		})
	}
	t.Run("an errored batch acks nothing", func(t *testing.T) {
		calls := 0
		m := newKVModel(1, func() int64 { calls++; return int64(calls) }, false)
		bt, _ := m.batch(0, []kvBatchOp{{kind: opPut, key: 1, size: 40}, {kind: opDelete, key: 2}})
		m.h.doneBatch(bt.ops, errFake)
		for i, o := range bt.ops {
			if o.state != opFailed || o.ack != noAck {
				t.Errorf("op %d: state %v ack %d, want opFailed and noAck: an error never acks", i, o.state, o.ack)
			}
		}
	})
	t.Run("a failed Sync leaves the batch waiting, unsynced", func(t *testing.T) {
		calls := 0
		m := newKVModel(1, func() int64 { calls++; return int64(calls) }, true)
		bt, _ := m.batch(0, []kvBatchOp{{kind: opPut, key: 1, size: 40}})
		m.h.doneBatch(bt.ops, nil)
		s := m.h.sync()
		s.done(errFake) // a failed Sync marks what waited for it unsynced
		if !bt.ops[0].unsynced || bt.ops[0].ack != noAck {
			t.Errorf("op: unsynced %v ack %d, want true and noAck", bt.ops[0].unsynced, bt.ops[0].ack)
		}
	})
}

// batchFake is a store over a fake disk for the batch and write tests: one
// disk candidate per call's writes, so a Batch or an atomic write call is
// one candidate (all its writes or none at every cut) or one per write
// (split: a cut between two of its writes holds a prefix). Each write that
// reaches the disk is one crash candidate, the mark is their count, and a
// reopen after a crash after candidate k sees the first k. batchOn, when
// set, says which Open returns a store with Batch, for the mismatch
// refusals' tests.
type batchFake struct {
	after   afterKV            // the write-after-recovery step's puts and reopen, kept out of disk and trace
	mu      sync.Mutex         // guards the rest
	disk    [][]fakeWrite      // the candidates, in order; one candidate per call
	split   bool               // a Batch lands one write per candidate
	failAt  int                // the 1-based Batch call that returns errFake; 0 none
	seed    uint64             // the fake seed source's answer; 0: defaultSeed's
	k       int64              // crash_end's answer: -1 no crash, >= 1 a crash after candidate k
	batchOn func(nth int) bool // which Open returns a store with Batch; nil: every one
	opens   int                // Open calls made
	batches int                // Batch calls that returned
	crashed bool               // the run's crash_end has run: the next open is the recovery's

	writes     []KVWrite      // the store value's own writes, their Do wired to writeDo; nil none
	writeRaw   []KVWrite      // returned as the store's Writes as they are, for the refusals' tests
	writeLater *KVWrite       // later Opens return this write's fields instead, for the mismatch refusals' tests
	writeDrop  bool           // later Opens return no Writes at all, for the count mismatch's test
	wsplit     bool           // a write call lands one of its writes per candidate
	wlate      bool           // a write call's writes land at the next store call or at Close: the call acks before it is durable
	wfailAt    int            // the 1-based write call that returns errFake; 0 none
	held       []fakeWrite    // wlate's writes, put on the disk at the next store call or at Close
	writeCalls int            // write calls that returned
	wcounts    map[string]int // write calls that returned, by write name
	trace      []string       // every store call, for the call-sequence test
}

// withWrite returns f with one write of the store's own, named, declared as
// given, whose Do is the fake's writeCall.
func (f *batchFake) withWrite(name string, keys int, atomic, putsOnly, deletesOnly bool) *batchFake {
	f.writes = append(f.writes, KVWrite{Name: name, Keys: keys, Atomic: atomic, PutsOnly: putsOnly, DeletesOnly: deletesOnly, Do: f.writeDo(name)})
	return f
}

// writeDo is the Do of the fake's write named name: it counts its calls
// under that name.
func (f *batchFake) writeDo(name string) func([]KVOp) error {
	return func(ops []KVOp) error { return f.writeCall(name, ops) }
}

// host is a kitHost over f, with crash_faulted's answer set to faulted.
func (f *batchFake) host(faulted bool) kitHost {
	return kitHost{
		arm:     func(string) uint32 { return 0 },
		mark:    func() int64 { f.mu.Lock(); defer f.mu.Unlock(); return int64(len(f.disk)) },
		end:     func() int64 { f.mu.Lock(); f.crashed = true; f.mu.Unlock(); return f.k },
		faulted: func() bool { return faulted },
		seed: func() uint64 {
			if f.seed == 0 {
				return defaultSeed()
			}
			return f.seed
		},
	}
}

// open is KVWorkload.Open: the first call is write's, later ones reopen.
func (f *batchFake) open(dir string) (KVStore, error) {
	f.mu.Lock()
	crashed := f.crashed
	f.mu.Unlock()
	img := func() map[string][]byte { f.mu.Lock(); defer f.mu.Unlock(); return f.imageLocked(false) }
	if s, ok := f.after.reopen(crashed, img); ok {
		return s, nil
	}
	s, err := f.openStore(dir)
	return f.after.wrap(s, crashed), err
}

// openStore is open's store value, before the step's wrap.
func (f *batchFake) openStore(string) (KVStore, error) {
	f.mu.Lock()
	f.opens++
	first := f.opens == 1
	batch := f.batchOn == nil || f.batchOn(f.opens)
	s := KVStore{
		Put: func(k, v []byte) error {
			f.mu.Lock()
			f.trace = append(f.trace, fmt.Sprintf("put %s %d", k, len(v)))
			f.flushHeld()
			f.disk = append(f.disk, []fakeWrite{{string(k), slices.Clone(v)}})
			f.mu.Unlock()
			return nil
		},
		Delete: func(k []byte) error {
			f.mu.Lock()
			f.trace = append(f.trace, "delete "+string(k))
			f.flushHeld()
			f.disk = append(f.disk, []fakeWrite{{key: string(k)}})
			f.mu.Unlock()
			return nil
		},
		Get: func(k []byte) ([]byte, bool, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			img := f.imageLocked(first)
			v, ok := img[string(k)]
			return v, ok, nil
		},
		Close: func() error {
			f.mu.Lock()
			f.flushHeld()
			f.mu.Unlock()
			return nil
		},
	}
	if batch {
		s.Batch = f.batchCall
	}
	if f.writeRaw != nil {
		s.Writes = f.writeRaw
	} else if len(f.writes) > 0 {
		s.Writes = f.writes
		if !first && (f.writeLater != nil || f.writeDrop) {
			s.Writes = nil
			if !f.writeDrop {
				s.Writes = []KVWrite{{Name: f.writeLater.Name, Keys: f.writeLater.Keys, Atomic: f.writeLater.Atomic, PutsOnly: f.writeLater.PutsOnly, DeletesOnly: f.writeLater.DeletesOnly, Do: f.writeDo(f.writeLater.Name)}}
			}
		}
	}
	f.mu.Unlock()
	return s, nil
}

// flushHeld puts the held writes on the disk; f.mu is held.
func (f *batchFake) flushHeld() {
	if len(f.held) > 0 {
		f.disk = append(f.disk, f.held)
		f.held = nil
	}
}

// batchCall is the store's Batch: one candidate (atomic) or one per write
// (split), or errFake without writing for the call failAt names.
func (f *batchFake) batchCall(ops []KVOp) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.batches++
	f.flushHeld()
	f.trace = append(f.trace, callTrace("batch", ops))
	if f.failAt != 0 && f.batches == f.failAt {
		return errFake
	}
	writes := make([]fakeWrite, 0, len(ops))
	for _, o := range ops {
		if o.Delete {
			writes = append(writes, fakeWrite{key: string(o.Key)})
		} else {
			writes = append(writes, fakeWrite{string(o.Key), slices.Clone(o.Value)})
		}
	}
	if f.split {
		for _, w := range writes {
			f.disk = append(f.disk, []fakeWrite{w})
		}
		return nil
	}
	f.disk = append(f.disk, writes)
	return nil
}

// writeCall is the fake's write named name: one candidate holding all the
// ops (all or none at every cut), one per write when wsplit is set, at the
// next store call or at Close when wlate is set, or errFake without
// writing for the call wfailAt names.
func (f *batchFake) writeCall(name string, ops []KVOp) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writeCalls++
	if f.wcounts == nil {
		f.wcounts = map[string]int{}
	}
	f.wcounts[name]++
	f.flushHeld()
	f.trace = append(f.trace, callTrace("write "+name, ops))
	if f.wfailAt != 0 && f.writeCalls == f.wfailAt {
		return errFake
	}
	writes := make([]fakeWrite, 0, len(ops))
	for _, o := range ops {
		if o.Delete {
			writes = append(writes, fakeWrite{key: string(o.Key)})
		} else {
			writes = append(writes, fakeWrite{string(o.Key), slices.Clone(o.Value)})
		}
	}
	switch {
	case f.wlate:
		f.held = append(f.held, writes...)
	case f.wsplit:
		for _, w := range writes {
			f.disk = append(f.disk, []fakeWrite{w})
		}
	default:
		f.disk = append(f.disk, writes)
	}
	return nil
}

// callTrace is a multi-write call's trace line: the call, then its writes
// in order, as the generated list's String names them.
func callTrace(kind string, ops []KVOp) string {
	parts := make([]string, len(ops))
	for i, o := range ops {
		if o.Delete {
			parts[i] = "delete " + string(o.Key)
			continue
		}
		parts[i] = fmt.Sprintf("put %s %d", o.Key, len(o.Value))
	}
	return kind + "[" + strings.Join(parts, ", ") + "]"
}

// imageLocked is what a Get reads: write's store serves the whole disk, a
// reopen serves what survived the crash cut. f.mu is held.
func (f *batchFake) imageLocked(writeSide bool) map[string][]byte {
	img := map[string][]byte{}
	d := f.disk
	if !writeSide && f.k >= 1 {
		d = d[:min(int(f.k), len(d))]
	}
	for _, e := range d {
		for _, w := range e {
			if w.val == nil {
				delete(img, w.key)
			} else {
				img[w.key] = w.val
			}
		}
	}
	return img
}

// run runs runKV on its own goroutine, since r's Fatalf ends the goroutine,
// and returns r.
func (f *batchFake) run(t *testing.T, w KVWorkload, faulted bool) *recorder {
	t.Helper()
	r := &recorder{dir: t.TempDir()}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runKV(r, w, f.host(faulted))
	}()
	<-done
	if len(r.fatal) > 1 {
		t.Fatalf("%d failures, want at most 1: %q", len(r.fatal), r.fatal)
	}
	return r
}

// batchWorkload is the workload the batch fakes run: small, so the cuts
// sweep fast, with the seed the caller gives.
func batchWorkload(f *batchFake, clients int, seed uint64) KVWorkload {
	return KVWorkload{Open: f.open, Ops: 50, Keys: 8, MaxValue: 64, Clients: clients, Seed: seed}
}

// TestKVBatchAtomic is the batch rule's property test, one side: a store
// that applies every batch atomically (one disk candidate) never breaks
// atomic-batch, at every crash cut, with no crash, with one client and with
// four.
func TestKVBatchAtomic(t *testing.T) {
	for _, clients := range []int{1, 4} {
		t.Run(fmt.Sprintf("clients=%d", clients), func(t *testing.T) {
			for seed := uint64(1); seed <= 2; seed++ {
				base := &batchFake{seed: seed}
				base.run(t, batchWorkload(base, clients, seed), false)
				batchesRan(t, base, clients)
				n := int64(len(base.disk))
				for k := int64(-1); k <= n; k++ {
					f := &batchFake{seed: seed, k: k}
					r := f.run(t, batchWorkload(f, clients, seed), false)
					if v := verdict(r); v != "" {
						t.Errorf("seed %d k=%d: verdict %q (%q), want a pass: an atomic batch is all or none at every cut", seed, k, v, r.fatal)
					}
				}
			}
		})
	}
}

// batchesRan fails the test when the base run did not exercise batches: at
// least one per client, so the property is about batches, not about a
// workload that drew none.
func batchesRan(t *testing.T, f *batchFake, clients int) {
	t.Helper()
	if f.batches < clients {
		t.Fatalf("%d batches ran, want at least one per client", f.batches)
	}
}

// TestKVBatchSplit is the property test's other side: the same store
// applying a batch key by key (one candidate per write) breaks atomic-batch
// at some cut, and every failing cut fails on atomic-batch and no other
// rule: inside a batch the whole batch is unacked, so no earlier rule can
// name the loss.
func TestKVBatchSplit(t *testing.T) {
	for _, clients := range []int{1, 4} {
		t.Run(fmt.Sprintf("clients=%d", clients), func(t *testing.T) {
			for seed := uint64(1); seed <= 2; seed++ {
				base := &batchFake{seed: seed, split: true}
				base.run(t, batchWorkload(base, clients, seed), false)
				n := int64(len(base.disk))
				saw := 0
				for k := int64(-1); k <= n; k++ {
					f := &batchFake{seed: seed, k: k, split: true}
					r := f.run(t, batchWorkload(f, clients, seed), false)
					if v := verdict(r); v != "" {
						if v != RuleAtomicBatch {
							t.Errorf("seed %d k=%d: verdict %q (%q), want only %s", seed, k, v, r.fatal, RuleAtomicBatch)
						}
						saw++
					}
				}
				if saw == 0 {
					t.Errorf("seed %d: no cut of %d split a batch, so the store's bug never showed", seed, n)
				}
			}
		})
	}
}

// TestKVBatchErrorNotAcked: a batch that returned an error is never acked,
// so a store that wrote nothing for it passes at every cut — the mutant
// that acks an errored batch demands its writes at the cuts past its
// return, where the store holds nothing of it. The workload's second batch
// fails, on a healthy disk, under exec's faulted answer, so the error only
// ends the workload.
func TestKVBatchErrorNotAcked(t *testing.T) {
	base := &batchFake{seed: 7, failAt: 2}
	base.run(t, batchWorkload(base, 1, 7), true)
	if base.batches < 2 {
		t.Fatalf("%d batches ran, want at least 2: the second one must be the failing call", base.batches)
	}
	n := int64(len(base.disk))
	for k := int64(-1); k <= n; k++ {
		f := &batchFake{seed: 7, k: k, failAt: 2}
		r := f.run(t, batchWorkload(f, 1, 7), true)
		if v := verdict(r); v != "" {
			t.Errorf("k=%d: verdict %q (%q), want a pass: an errored batch is never acked", k, v, r.fatal)
		}
		if !slices.ContainsFunc(r.logs, func(l string) bool { return strings.Contains(l, "returned an error") }) {
			t.Errorf("k=%d: logs %q lack the failing batch's error, so the case shows nothing", k, r.logs)
		}
	}
}

// TestKVBatchWiring: the first log line ends with batch=atomic only when
// the store has Batch; a client that owns fewer than two keys is refused
// after Open, naming Keys; and a reopen or a recovery whose Batch differs
// from the first Open's is refused, as a differing Maintain is.
func TestKVBatchWiring(t *testing.T) {
	t.Run("log line", func(t *testing.T) {
		f := &batchFake{seed: 7}
		r := f.run(t, batchWorkload(f, 1, 7), false)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q (%q), want a pass", v, r.fatal)
		}
		if len(r.logs) == 0 || !strings.HasSuffix(r.logs[0], " batch=atomic") {
			t.Errorf("first log %q does not end with batch=atomic", r.logs)
		}
		g := &fakeKV{k: -1, seed: 7}
		r = g.run(t, smallKV(g), false)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q (%q), want a pass", v, r.fatal)
		}
		if len(r.logs) == 0 || strings.Contains(r.logs[0], "batch=") {
			t.Errorf("first log %q names a batch without Batch", r.logs)
		}
	})
	t.Run("a client with one key is refused", func(t *testing.T) {
		f := &batchFake{seed: 7}
		w := batchWorkload(f, 2, 7)
		w.Keys, w.Ops = 3, 8
		r := f.run(t, w, true)
		if v := verdict(r); v == "" || !strings.Contains(r.fatal[0], "client 1 owns 1 of the workload's 3 keys") || !strings.Contains(r.fatal[0], "raise Keys") {
			t.Errorf("verdict %q (%q), want the two-keys refusal naming Keys", v, r.fatal)
		}
		if len(f.disk) != 0 {
			t.Errorf("%d candidates, want none: the refusal comes before the workload runs", len(f.disk))
		}
	})
	for _, tt := range []struct {
		name    string
		batchOn func(nth int) bool
		reopens int
		want    string
	}{
		{"the reopen without Batch", func(nth int) bool { return nth == 1 }, 1,
			"whose Batch is nil, the first Open's was set"},
		{"the recovery without Batch", func(nth int) bool { return nth == 1 }, 0,
			"whose Batch is nil, the first Open's was set"},
		{"the reopen with Batch when the first had none", func(nth int) bool { return nth > 1 }, 1,
			"whose Batch is set, the first Open's was nil"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &batchFake{seed: 7, batchOn: tt.batchOn}
			w := batchWorkload(f, 1, 7)
			w.Reopens = tt.reopens
			r := f.run(t, w, true)
			if v := verdict(r); v == "" || !strings.Contains(r.fatal[0], tt.want) {
				t.Errorf("verdict %q (%q), want the Batch mismatch refusal %q", v, r.fatal, tt.want)
			}
		})
	}
}

// TestKVBatchGenerator: with Batch, every client's list holds a batch of
// two or more keys, about one write in three runs as one, and a batch's
// other writes are on other distinct keys the client owns; without Batch,
// no list holds one.
func TestKVBatchGenerator(t *testing.T) {
	writes, batched := 0, 0
	for seed := uint64(1); seed <= 200; seed++ {
		c := kvConfig{seed: seed, ops: 50, keys: 8, maxValue: 64, batch: true}
		for _, clients := range []int{1, 4} {
			c.clients = clients
			for client := range uint32(clients) {
				ops := kvGenerate(c, client)
				seen := 0
				for _, g := range ops {
					if g.kind == opSync {
						if g.batch != nil {
							t.Fatalf("seed %d client %d: a Sync carries a batch", seed, client)
						}
						continue
					}
					writes++
					if g.batch == nil {
						continue
					}
					batched++
					seen++
					if n := len(g.batch); n < 1 || n > 7 {
						t.Fatalf("seed %d client %d: batch %v holds %d other writes, want 1 to 7", seed, client, g, n)
					}
					taken := map[uint32]bool{g.key: true}
					for _, e := range g.batch {
						if int(e.key) >= c.keys || int(e.key)%clients != int(client) {
							t.Fatalf("seed %d client %d: batch write on key %d, which the client does not own", seed, client, e.key)
						}
						if taken[e.key] {
							t.Fatalf("seed %d client %d: batch writes twice on key %d", seed, client, e.key)
						}
						taken[e.key] = true
						if e.kind == opPut {
							if e.size < kvMinValue || e.size > c.maxValue {
								t.Fatalf("seed %d client %d: batch put of %d bytes, want %d to %d", seed, client, e.size, kvMinValue, c.maxValue)
							}
							continue
						}
						if e.kind != opDelete {
							t.Fatalf("seed %d client %d: batch write of kind %v", seed, client, e.kind)
						}
					}
				}
				if seen == 0 {
					t.Fatalf("seed %d client %d: no batch of two or more keys in the list", seed, client)
				}
			}
		}
	}
	if f := float64(batched) / float64(writes); f < 0.2 || f > 0.5 {
		t.Errorf("%d of %d writes run as a batch (%.2f), want about one in three", batched, writes, f)
	}
	c := kvConfig{seed: 1, ops: 50, keys: 8, maxValue: 64}
	for _, g := range kvGenerate(c, 0) {
		if g.batch != nil {
			t.Fatalf("no Batch: operation %v carries a batch", g)
		}
	}
}

// TestRunKVNoBatchCalls: with no Batch the store sees exactly the generated
// calls, for 50 seeds: the sequence the golden files pin, one line per
// call, unchanged by the batch work.
func TestRunKVNoBatchCalls(t *testing.T) {
	for seed := uint64(1); seed <= 50; seed++ {
		f := &fakeKV{k: -1, seed: seed}
		w := KVWorkload{Open: f.open, Ops: 60, Keys: 8, MaxValue: 64, Seed: seed}
		if r := f.run(t, w, false); verdict(r) != "" {
			t.Fatalf("seed %d: verdict %q (%q)", seed, verdict(r), r.fatal)
		}
		var want []string
		for _, g := range kvGenerate(kvConfig{seed: seed, ops: 60, keys: 8, maxValue: 64}, 0) {
			switch g.kind {
			case opPut:
				want = append(want, fmt.Sprintf("put %s %d", kvKeyName(g.key), g.size))
			case opDelete:
				want = append(want, "delete "+string(kvKeyName(g.key)))
			default:
				want = append(want, "sync")
			}
		}
		if !slices.Equal(f.trace, want) {
			t.Fatalf("seed %d: the store calls moved off the generator's list:\n got %q\nwant %q", seed, f.trace, want)
		}
	}
}
