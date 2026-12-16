package crashtest

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// The store's own writes (KVStore.Writes) tests: the refusals' table
// (TestKVWritesRefused), the check's table over a write call, which pins the
// write's name in every failure and a non-atomic call outside the batch rule
// (TestKVWriteCheckTable), the ack event of a write call's ops
// (TestKVDoneWriteCall), the generator and the force pass
// (TestKVWritesGenerator), the runs over the fake cut at every candidate
// (TestKVWritesAtomic, TestKVWritesAtomicSplit, TestKVWritesSplitNotAtomic,
// TestKVWritesLate, TestKVWritesError), the wiring (TestKVWritesWiring), the
// counts the first log line names (TestKVWritesCounts), and the calls the
// store sees unchanged without Writes (TestRunKVNoWritesBatchCalls).

// noopWrite is a write's Do for the refusals' rows: the workload never runs
// it.
func noopWrite([]KVOp) error { return nil }

// TestKVWritesRefused is the refusals' table: one row per thing a store
// value's Writes may get wrong, each refused after Open and before the
// first operation, before anything is written.
func TestKVWritesRefused(t *testing.T) {
	long := strings.Repeat("a", 33)
	rows := []struct {
		name   string
		writes []KVWrite
		want   string // a piece of the refusal message
	}{
		{"nil Do", []KVWrite{{Name: "imp"}}, "whose write 0 has a nil Do"},
		{"empty Name", []KVWrite{{Name: "", Do: noopWrite}}, `whose write 0 is named ""`},
		{"a space in the Name", []KVWrite{{Name: "imp ort", Do: noopWrite}}, `is named "imp ort"`},
		{"an upper-case Name", []KVWrite{{Name: "Import", Do: noopWrite}}, `is named "Import"`},
		{"a Name of 33", []KVWrite{{Name: long, Do: noopWrite}}, `is named "` + long},
		{"the name batch", []KVWrite{{Name: "batch", Do: noopWrite}}, `is named "batch", which Batch's calls are`},
		{"a repeated Name", []KVWrite{{Name: "imp", Do: noopWrite}, {Name: "imp", Do: noopWrite}}, `whose write 1 is named "imp", like an earlier write`},
		{"Keys below 0", []KVWrite{{Name: "imp", Keys: -1, Do: noopWrite}}, "takes Keys -1"},
		{"Keys above 8", []KVWrite{{Name: "imp", Keys: kvMaxWriteKeys + 1, Do: noopWrite}},
			fmt.Sprintf("takes Keys %d, want 0 to %d", kvMaxWriteKeys+1, kvMaxWriteKeys)},
		{"atomic with one key", []KVWrite{{Name: "imp", Keys: 1, Atomic: true, Do: noopWrite}}, "is atomic but takes Keys 1"},
		{"atomic with no Keys", []KVWrite{{Name: "imp", Atomic: true, Do: noopWrite}}, "is atomic but takes Keys 0"},
		{"PutsOnly and DeletesOnly", []KVWrite{{Name: "imp", PutsOnly: true, DeletesOnly: true, Do: noopWrite}}, "is both PutsOnly and DeletesOnly"},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			f := &batchFake{seed: 7, writeRaw: r.writes}
			w := batchWorkload(f, 1, 7)
			w.Keys, w.Ops = 3, 8
			got := f.run(t, w, true)
			if v := verdict(got); v == "" || !strings.Contains(got.fatal[0], r.want) {
				t.Errorf("verdict %q (%q), want the refusal naming %q", v, got.fatal, r.want)
			}
			if len(f.disk) != 0 {
				t.Errorf("%d candidates, want none: the refusal comes before the workload runs", len(f.disk))
			}
		})
	}
	t.Run(fmt.Sprintf("%d Writes, above %d", kvMaxWrites+1, kvMaxWrites), func(t *testing.T) {
		writes := make([]KVWrite, kvMaxWrites+1)
		for i := range writes {
			writes[i] = KVWrite{Name: fmt.Sprintf("w%d", i), Do: noopWrite}
		}
		f := &batchFake{seed: 7, writeRaw: writes}
		got := f.run(t, batchWorkload(f, 1, 7), true)
		want := fmt.Sprintf("with %d Writes, above %d", kvMaxWrites+1, kvMaxWrites)
		if v := verdict(got); v == "" || !strings.Contains(got.fatal[0], want) {
			t.Errorf("verdict %q (%q), want the count refusal naming %q", v, got.fatal, want)
		}
	})
	t.Run("an atomic write and a client that owns one key", func(t *testing.T) {
		// No Batch: with it set the refusal names Batch first, and the row
		// is about the write's message.
		f := (&batchFake{seed: 7, batchOn: func(int) bool { return false }}).withWrite("imp", 4, true, false, false)
		w := batchWorkload(f, 2, 7)
		w.Keys, w.Ops = 3, 8
		got := f.run(t, w, true)
		want := `whose write "imp" is atomic, and client 1 owns 1 of the workload's 3 keys`
		if v := verdict(got); v == "" || !strings.Contains(got.fatal[0], want) || !strings.Contains(got.fatal[0], "raise Keys") {
			t.Errorf("verdict %q (%q), want the two-keys refusal naming the write %q", v, got.fatal, want)
		}
		if len(f.disk) != 0 {
			t.Errorf("%d candidates, want none: the refusal comes before the workload runs", len(f.disk))
		}
	})
	t.Run("the same store without the atomic flag runs", func(t *testing.T) {
		// The control of the one-key-client refusal: the same shape with the
		// write not atomic, so a client that owns one key runs its calls.
		f := (&batchFake{seed: 7, batchOn: func(int) bool { return false }}).withWrite("imp", 1, false, false, false)
		w := batchWorkload(f, 2, 7)
		w.Keys, w.Ops = 3, 8
		r := f.run(t, w, false)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q (%q), want a pass", v, r.fatal)
		}
		if f.wcounts["imp"] == 0 {
			t.Error("the write never ran, want at least one call")
		}
	})
}

// write records one call of the write named name by client that begins at
// begin and returns err at end: the writes in order, a put of size or a
// delete. atomic says the write promises all-or-none. It returns the values
// the store was handed, in the writes' order.
func (b *batchModel) write(name string, atomic bool, client uint32, begin, end int64, err error, ops ...kvBatchOp) []KVOp {
	b.ms.v = begin
	bt, kvs := b.m.batchCall(client, ops, name, atomic)
	b.ms.v = end
	b.m.h.doneBatch(bt.ops, err)
	return kvs
}

// TestKVWriteCheckTable is the write call's table over the check: an atomic
// call split is judged by the batch rule and named, the same call not atomic
// is not judged, a lost acked op names the write, an errored atomic call's
// partial writes are judged, an unsynced split call is judged, and a
// one-key call never breaks the batch rule. Each row records a history,
// says what the store holds, and names the rules the check must break. The
// rows that pin text kill the name-dropped mutant.
func TestKVWriteCheckTable(t *testing.T) {
	type row struct {
		name   string
		atSync bool
		rec    func(b *batchModel) // the history and what the store holds
		cut    cut
		want   []string // the rules the check must break, in check order
		text   string   // when set: the first violation's exact line
	}
	rows := []row{
		{
			name: "an atomic write split, one key in and one out",
			rec: func(b *batchModel) {
				pre2 := b.put(0, 2, 40, 3, 4)
				kvs := b.write("import", true, 0, 5, 9, nil, kvBatchOp{kind: opPut, key: 1, size: 40}, kvBatchOp{kind: opPut, key: 2, size: 40})
				b.hold(1, kvs[0].Value) // the write's op is there
				b.hold(2, pre2)         // an older value stands in the second op's place
			},
			cut:  cut{crashed: true, k: 6},
			want: []string{RuleAtomicBatch},
			text: RuleAtomicBatch + `: write "import" of client 0: key k000001 holds the write's op, key k000002 holds what it held before the call; crash after candidate 6`,
		},
		{
			name: "the same call not atomic is judged per key only", // kills non-atomic-judged-by-the-batch-rule
			rec: func(b *batchModel) {
				pre2 := b.put(0, 2, 40, 3, 4)
				kvs := b.write("import", false, 0, 5, 9, nil, kvBatchOp{kind: opPut, key: 1, size: 40}, kvBatchOp{kind: opPut, key: 2, size: 40})
				b.hold(1, kvs[0].Value)
				b.hold(2, pre2)
			},
			cut:  cut{crashed: true, k: 6},
			want: nil,
		},
		{
			name: "a lost acked put names the write",
			rec: func(b *batchModel) {
				pre1 := b.put(0, 1, 40, 1, 2)
				b.write("import", false, 0, 5, 9, nil, kvBatchOp{kind: opPut, key: 1, size: 40})
				b.hold(1, pre1) // the write's put was lost
			},
			cut:  cut{crashed: true, k: 10}, // past the write's ack: every op of it is demanded
			want: []string{RuleAckedSurvives},
			text: RuleAckedSurvives + `: key k000001: holds the older value of put version 1 (began after candidate 1, acked at 2), want put version 2 by "import" (began after candidate 5, acked at 9); crash after candidate 10`,
		},
		{
			name: "a lost acked delete names the write",
			rec: func(b *batchModel) {
				pre1 := b.put(0, 1, 40, 1, 2)
				b.write("import", false, 0, 5, 9, nil, kvBatchOp{kind: opDelete, key: 1})
				b.hold(1, pre1) // the removal was lost
			},
			cut:  cut{crashed: true, k: 10},
			want: []string{RuleNoResurrection},
			text: RuleNoResurrection + `: key k000001: holds the value of put version 1 (began after candidate 1, acked at 2), removed by delete by "import" (began after candidate 5, acked at 9); crash after candidate 10`,
		},
		{
			name: "an errored atomic write, partially applied, is judged",
			rec: func(b *batchModel) {
				first, _, _ := batchPuts(b, 1, 2, nil) // an earlier acked batch: the run is not vacuous
				b.hold(1, first[0].Value)
				b.hold(2, first[1].Value)
				failed := b.write("import", true, 0, 5, 6, errFake, kvBatchOp{kind: opPut, key: 3, size: 40}, kvBatchOp{kind: opPut, key: 4, size: 40})
				b.hold(3, failed[0].Value) // the store made the first op before the error
				b.holdAbsent(4)            // and not the second
			},
			cut:  cut{crashed: true, k: 7},
			want: []string{RuleAtomicBatch},
		},
		{
			name:   "a clean reopen, an unsynced split write is judged",
			atSync: true,
			rec: func(b *batchModel) {
				b.put(0, 1, 40, 1, 2)
				pre2 := b.put(0, 2, 40, 3, 4)
				b.sync(5, 6) // acks the two puts
				kvs := b.write("import", true, 0, 7, 8, nil, kvBatchOp{kind: opPut, key: 1, size: 40}, kvBatchOp{kind: opPut, key: 2, size: 40})
				b.m.h.unsynced() // the workload ended before the Sync that would have acked the call
				b.hold(1, kvs[0].Value)
				b.hold(2, pre2)
			},
			cut:  cut{note: "after clean reopen 1"},
			want: []string{RuleAtomicBatch},
		},
		{
			name: "a one-key write call never breaks the batch rule",
			rec: func(b *batchModel) {
				pre1 := b.put(0, 1, 40, 1, 2)
				b.write("solo", true, 0, 5, 9, nil, kvBatchOp{kind: opPut, key: 1, size: 40})
				b.hold(1, pre1) // the write's put was lost: one key holds nothing to compare with
			},
			cut:  cut{crashed: true, k: 10},
			want: []string{RuleAckedSurvives},
		},
		{
			name: "an atomic write holds all of it",
			rec: func(b *batchModel) {
				kvs := b.write("import", true, 0, 5, 9, nil, kvBatchOp{kind: opPut, key: 1, size: 40}, kvBatchOp{kind: opPut, key: 2, size: 40})
				b.hold(1, kvs[0].Value)
				b.hold(2, kvs[1].Value)
			},
			cut:  cut{crashed: true, k: 20},
			want: nil,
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
			if r.text != "" && vs[0].String() != r.text {
				t.Errorf("violation = %q, want %q", vs[0].String(), r.text)
			}
		})
	}
}

// TestKVDoneWriteCall pins the two events a write call's ops share: one ack
// mark for the whole call (done per op would read one mark per op, and with
// several clients the mark can move between the calls), the write's name on
// every op, and no ack at all for a call that returned an error. The mark
// source counts its calls, so done per op would give the ops the marks 2, 3,
// 4 where the call gives them all 2.
func TestKVDoneWriteCall(t *testing.T) {
	for _, atSync := range []bool{false, true} {
		t.Run(fmt.Sprintf("one ack mark, atSync=%v", atSync), func(t *testing.T) {
			calls := 0
			m := newKVModel(1, func() int64 { calls++; return int64(calls) }, atSync)
			bt, _ := m.batchCall(0, []kvBatchOp{
				{kind: opPut, key: 1, size: 40}, {kind: opPut, key: 2, size: 40}, {kind: opDelete, key: 3},
			}, "import", false)
			if calls != 1 {
				t.Fatalf("%d marks read recording the call, want 1: the call begins at one mark", calls)
			}
			m.h.doneBatch(bt.ops, nil)
			if calls != 2 {
				t.Fatalf("%d marks read ending the call, want 2: one mark for all the ops", calls)
			}
			for i, o := range bt.ops {
				if o.write != "import" {
					t.Errorf("op %d: write %q, want \"import\"", i, o.write)
				}
				if o.after != 2 || o.state != opOK {
					t.Errorf("op %d: after %d state %v, want 2 and opOK", i, o.after, o.state)
				}
				want := int64(noAck)
				if !atSync {
					want = 2
				}
				if o.ack != want {
					t.Errorf("op %d: ack %d, want %d: the ops of one call ack at one mark", i, o.ack, want)
				}
			}
		})
	}
	t.Run("an errored call acks nothing", func(t *testing.T) {
		calls := 0
		m := newKVModel(1, func() int64 { calls++; return int64(calls) }, false)
		bt, _ := m.batchCall(0, []kvBatchOp{{kind: opPut, key: 1, size: 40}}, "import", false)
		m.h.doneBatch(bt.ops, errFake)
		for i, o := range bt.ops {
			if o.state != opFailed || o.ack != noAck {
				t.Errorf("op %d: state %v ack %d, want opFailed and noAck: an error never acks", i, o.state, o.ack)
			}
		}
	})
}

// TestKVBatchNumberSkipsWriteCalls: a batch's number in a failure counts the
// client's Batch calls alone, so it stays the one a reader can count in the
// test when the store has writes of its own too.
func TestKVBatchNumberSkipsWriteCalls(t *testing.T) {
	b := newBatchModel(false)
	b.write("import", false, 0, 1, 2, nil, kvBatchOp{kind: opPut, key: 1, size: 40})
	first, _ := b.m.batch(0, []kvBatchOp{{kind: opPut, key: 2, size: 40}, {kind: opPut, key: 3, size: 40}})
	b.write("import", false, 0, 3, 4, nil, kvBatchOp{kind: opPut, key: 1, size: 40})
	second, _ := b.m.batch(0, []kvBatchOp{{kind: opPut, key: 2, size: 40}, {kind: opPut, key: 3, size: 40}})
	if first.n != 1 || second.n != 2 {
		t.Errorf("batches numbered %d and %d beside two write calls, want 1 and 2", first.n, second.n)
	}
}

// TestKVWritesKeepTheBatch: with Batch and Writes both set, on lists short
// enough that the draws often make no batch, every client that writes still
// runs a batch of two keys or more: neither a write call nor the force pass
// stands in for it. Every call of an atomic write takes two keys or more
// too, also one the force pass added.
func TestKVWritesKeepTheBatch(t *testing.T) {
	writes := []KVWrite{
		{Name: "solo", Keys: 1},
		{Name: "bulk", Keys: 2, Atomic: true},
		{Name: "dels", Keys: 4, DeletesOnly: true},
	}
	calls := 0
	for seed := uint64(1); seed <= 1000; seed++ {
		for _, clients := range []int{1, 4} {
			c := kvConfig{seed: seed, ops: 12, keys: 8, maxValue: 64, clients: clients, batch: true, writes: writes}
			lists := make([][]kvGenOp, clients)
			for client := range clients {
				lists[client] = kvGenerate(c, uint32(client))
			}
			kvAssignWrites(c, lists)
			for client, ops := range lists {
				batches, wrote := 0, false
				for _, g := range ops {
					wrote = wrote || g.kind != opSync
					if g.write == "" && len(g.batch) > 0 {
						batches++
					}
					if g.write == "bulk" {
						calls++
						if len(g.batch) == 0 {
							t.Fatalf("seed %d clients %d: client %d has a call of the atomic write on one key", seed, clients, client)
						}
					}
				}
				if wrote && batches == 0 {
					t.Fatalf("seed %d clients %d: client %d writes and has no batch: %v", seed, clients, client, ops)
				}
			}
		}
	}
	if calls == 0 {
		t.Fatal("no list holds a call of the atomic write, so the case shows nothing")
	}
}

// writesOf is the three writes the generator tests run: one that only puts,
// one that only deletes, and one that takes both.
func writesOf() []KVWrite {
	return []KVWrite{
		{Name: "puts-only", Keys: 4, PutsOnly: true},
		{Name: "dels-only", Keys: 4, DeletesOnly: true},
		{Name: "both", Keys: 4},
	}
}

// writeIndex is wi, the position of the write named name in writes; -1 when
// none has it.
func writeIndex(writes []KVWrite, name string) int {
	for i := range writes {
		if writes[i].Name == name {
			return i
		}
	}
	return -1
}

// checkWriteList fails the test when client's list breaks the write calls'
// shape: the ops of a call touch distinct keys the client owns, number at
// most the write's Keys, and are each of a kind the write accepts; an op
// that opens a call of a put-only or a delete-only write is of that kind
// alone.
func checkWriteList(t *testing.T, writes []KVWrite, c kvConfig, client uint32, ops []kvGenOp) {
	t.Helper()
	n := c.clients
	if n == 0 {
		n = 1
	}
	for _, g := range ops {
		if g.write == "" {
			if g.batch != nil {
				for _, e := range g.batch {
					if e.write != "" {
						t.Fatalf("seed %d client %d: a batch's write %v carries a write's name", c.seed, client, e)
					}
				}
			}
			continue
		}
		wi := writeIndex(writes, g.write)
		if wi < 0 {
			t.Fatalf("seed %d client %d: a call of unknown write %q", c.seed, client, g.write)
		}
		w := &writes[wi]
		if got := len(g.batch) + 1; got > kvWriteKeys(w) {
			t.Fatalf("seed %d client %d: write %q takes %d keys in a call, above its Keys %d", c.seed, client, g.write, got, kvWriteKeys(w))
		}
		if !writeAccepts(w, g.kind) {
			t.Fatalf("seed %d client %d: write %q took a first write of kind %v, which it does not accept", c.seed, client, g.write, g.kind)
		}
		seen := map[uint32]bool{g.key: true}
		if int(g.key)%n != int(client) || int(g.key) >= c.keys {
			t.Fatalf("seed %d client %d: write %q on key %d, which the client does not own", c.seed, client, g.write, g.key)
		}
		for _, e := range g.batch {
			if e.write != "" {
				t.Fatalf("seed %d client %d: write %q's other write %v carries a name", c.seed, client, g.write, e)
			}
			if !writeAccepts(w, e.kind) {
				t.Fatalf("seed %d client %d: write %q took a write of kind %v, which it does not accept", c.seed, client, g.write, e.kind)
			}
			if int(e.key)%n != int(client) || int(e.key) >= c.keys {
				t.Fatalf("seed %d client %d: write %q on key %d, which the client does not own", c.seed, client, g.write, e.key)
			}
			if seen[e.key] {
				t.Fatalf("seed %d client %d: write %q writes twice on key %d", c.seed, client, g.write, e.key)
			}
			seen[e.key] = true
			if e.kind == opPut && (e.size < kvMinValue || e.size > c.maxValue) {
				t.Fatalf("seed %d client %d: write %q's put of %d bytes, want %d to %d", c.seed, client, g.write, e.size, kvMinValue, c.maxValue)
			}
		}
	}
}

// freeAcceptable reports whether any list holds an operation write could
// have taken: not a Sync, taken by nobody, of a kind the write accepts. It
// is the condition kvAssignWrites's force pass needs, checked independently
// of it.
func freeAcceptable(w *KVWrite, lists [][]kvGenOp) bool {
	for _, ops := range lists {
		for _, g := range ops {
			if g.kind != opSync && g.batch == nil && g.write == "" && writeAccepts(w, g.kind) {
				return true
			}
		}
	}
	return false
}

// TestKVWritesGenerator: over 1000 seeds, with one client and with four,
// every op of a write call is of a kind the write accepts, on distinct keys
// the client owns, at most Keys to a call; a put-only and a delete-only
// write never get an op of the other kind; the counts name each write's
// calls; and a write that no list holds is forced in whenever a free
// operation it accepts exists, so it never sits at 0 while one does.
func TestKVWritesGenerator(t *testing.T) {
	writes := writesOf()
	for seed := uint64(1); seed <= 1000; seed++ {
		for _, clients := range []int{1, 4} {
			c := kvConfig{seed: seed, ops: 50, keys: 8, maxValue: 64, clients: clients, writes: writes}
			lists := make([][]kvGenOp, clients)
			for client := range clients {
				lists[client] = kvGenerate(c, uint32(client))
			}
			counts, never := kvAssignWrites(c, lists)
			for client := range clients {
				checkWriteList(t, writes, c, uint32(client), lists[client])
			}
			// The counts are the calls the lists hold.
			got := make([]int, len(writes))
			for _, ops := range lists {
				for _, g := range ops {
					if g.write != "" {
						got[writeIndex(writes, g.write)]++
					}
				}
			}
			if !slices.Equal(got, counts) {
				t.Fatalf("seed %d clients %d: counts %v, want the lists' %v", seed, clients, counts, got)
			}
			// A write at 0 had nothing free to take, whatever the client.
			for i := range writes {
				if counts[i] > 0 {
					continue
				}
				if slices.Contains(never, writes[i].Name) {
					continue
				}
				t.Fatalf("seed %d clients %d: write %q got no call and is not named as never ran", seed, clients, writes[i].Name)
			}
			for _, name := range never {
				w := &writes[writeIndex(writes, name)]
				if freeAcceptable(w, lists) {
					t.Fatalf("seed %d clients %d: write %q never ran although a free operation it accepts exists", seed, clients, name)
				}
			}
		}
	}
}

// TestKVWritesForceOrder: the force pass gives each write a call when one
// delete and one put are free for two writes, whatever order the writes and
// the operations stand in: a write that takes both kinds never uses up the
// one operation a delete-only or put-only write could have taken.
func TestKVWritesForceOrder(t *testing.T) {
	do := func([]KVOp) error { return nil }
	both := KVWrite{Name: "both", Do: do}
	dels := KVWrite{Name: "dels", Do: do, DeletesOnly: true}
	puts := KVWrite{Name: "puts", Do: do, PutsOnly: true}
	del, put := kvGenOp{kind: opDelete}, kvGenOp{kind: opPut, size: kvMinValue}
	for _, writes := range [][]KVWrite{{both, dels}, {dels, both}, {both, puts}, {puts, both}, {dels, puts}} {
		for _, ops := range [][]kvGenOp{{del, put}, {put, del}} {
			c := kvConfig{seed: 1, ops: 2, keys: 1, maxValue: 64, clients: 1, writes: writes}
			list := slices.Clone(ops)
			counts, never := kvAssignWrites(c, [][]kvGenOp{list})
			if !slices.Equal(counts, []int{1, 1}) || len(never) != 0 {
				t.Errorf("writes %s, %s and first operation kind %v: counts %v, never %q, want one call each",
					writes[0].Name, writes[1].Name, ops[0].kind, counts, never)
			}
			for _, g := range list {
				if i := writeIndex(writes, g.write); i >= 0 && !writeAccepts(&writes[i], g.kind) {
					t.Errorf("write %q took an operation of kind %v, which it does not accept", g.write, g.kind)
				}
			}
		}
	}
}

// TestKVWritesForcedIn: with a delete-only write and a list whose every
// draw made it no call, the force pass takes the first free delete, so the
// write runs at least once; and with a list that holds no delete at all,
// the write sits at 0 and the log line says so. Both shapes are pinned
// end to end: the fake's own count matches the log line's.
func TestKVWritesForcedIn(t *testing.T) {
	forced, absent := 0, 0
	for seed := uint64(1); seed <= 300 && (forced == 0 || absent == 0); seed++ {
		f := (&batchFake{seed: seed, batchOn: func(int) bool { return false }}).withWrite("del", 1, false, false, true)
		w := batchWorkload(f, 1, seed)
		w.Ops, w.Keys, w.MaxValue = 2, 1, 64
		r := f.run(t, w, false)
		if v := verdict(r); v != "" {
			t.Fatalf("seed %d: verdict %q (%q), want a pass", seed, v, r.fatal)
		}
		// The same lists the run held, with the force pass applied.
		c := kvConfig{seed: seed, ops: 2, keys: 1, maxValue: 64, clients: 1, writes: f.writes}
		lists := [][]kvGenOp{kvGenerate(c, 0)}
		counts, never := kvAssignWrites(c, lists)
		if len(never) > 1 || (len(never) == 1 && never[0] != "del") {
			t.Fatalf("seed %d: never = %q, want at most \"del\"", seed, never)
		}
		want := fmt.Sprintf("writes=del:%d", counts[0])
		if len(never) == 1 {
			want += " (del: no operation it accepts was free)"
		}
		if len(r.logs) == 0 || !strings.Contains(r.logs[0], want) {
			t.Fatalf("seed %d: first log %q lacks %q", seed, r.logs, want)
		}
		if got := f.wcounts["del"]; got != counts[0] {
			t.Fatalf("seed %d: the store took %d calls of the write, want %d", seed, got, counts[0])
		}
		if counts[0] == 0 {
			absent++
		} else {
			forced++
		}
	}
	if forced == 0 || absent == 0 {
		t.Fatalf("seeds 1..300 left forced=%d absent=%d, want both above 0: one shape is never exercised", forced, absent)
	}
}

// genTrace renders g as the call-sequence test's fake records it: a Put, a
// Delete, or one line for a batch or a write call with its writes in order.
func genTrace(g kvGenOp) string {
	op := func(e kvGenOp) string {
		if e.kind == opDelete {
			return "delete " + string(kvKeyName(e.key))
		}
		return fmt.Sprintf("put %s %d", kvKeyName(e.key), e.size)
	}
	switch {
	case g.write != "":
		parts := []string{op(kvGenOp{kind: g.kind, key: g.key, size: g.size})}
		for _, e := range g.batch {
			parts = append(parts, op(e))
		}
		return "write " + g.write + "[" + strings.Join(parts, ", ") + "]"
	case g.batch != nil:
		parts := []string{op(kvGenOp{kind: g.kind, key: g.key, size: g.size})}
		for _, e := range g.batch {
			parts = append(parts, op(e))
		}
		return "batch[" + strings.Join(parts, ", ") + "]"
	}
	return op(g)
}

// TestRunKVNoWritesBatchCalls: with no Writes the store sees exactly the
// generated calls, for 50 seeds, with Batch set and without it — the same
// calls as on origin/main, one line per call, Puts and Deletes singly and
// batches whole.
func TestRunKVNoWritesBatchCalls(t *testing.T) {
	for _, batch := range []bool{false, true} {
		t.Run(fmt.Sprintf("batch=%v", batch), func(t *testing.T) {
			for seed := uint64(1); seed <= 50; seed++ {
				f := &batchFake{seed: seed, batchOn: func(int) bool { return batch }}
				w := KVWorkload{Open: f.open, Ops: 60, Keys: 8, MaxValue: 64, Seed: seed}
				if r := f.run(t, w, false); verdict(r) != "" {
					t.Fatalf("seed %d: verdict %q (%q)", seed, verdict(r), r.fatal)
				}
				var want []string
				for _, g := range kvGenerate(kvConfig{seed: seed, ops: 60, keys: 8, maxValue: 64, batch: batch}, 0) {
					want = append(want, genTrace(g))
				}
				if !slices.Equal(f.trace, want) {
					t.Fatalf("seed %d: the store calls moved off the generator's list:\n got %q\nwant %q", seed, f.trace, want)
				}
			}
		})
	}
}

// TestKVWritesCounts ties the first log line's writes field to the calls the
// lists hold and to the calls the store took: for 30 seeds the three writes
// of writesOf, one client, every operation run. A write the draws left out
// sits at 0 in the log line exactly when the force pass found nothing free
// for it, and the store took no call of it.
func TestKVWritesCounts(t *testing.T) {
	writes := writesOf()
	for seed := uint64(1); seed <= 30; seed++ {
		f := &batchFake{seed: seed}
		for _, w := range writes {
			ww := w
			ww.Do = f.writeDo(w.Name)
			f.writes = append(f.writes, ww)
		}
		w := batchWorkload(f, 1, seed)
		r := f.run(t, w, false)
		if v := verdict(r); v != "" {
			t.Fatalf("seed %d: verdict %q (%q), want a pass", seed, v, r.fatal)
		}
		c := kvConfig{seed: seed, ops: 50, keys: 8, maxValue: 64, clients: 1, batch: true, writes: f.writes}
		lists := [][]kvGenOp{kvGenerate(c, 0)}
		counts, never := kvAssignWrites(c, lists)
		want := " writes=" + kvWritesLine(f.writes, counts, never)
		if len(r.logs) == 0 || !strings.HasSuffix(r.logs[0], want) {
			t.Fatalf("seed %d: first log %q does not end with %q", seed, r.logs, want)
		}
		for i, wr := range f.writes {
			if got := f.wcounts[wr.Name]; got != counts[i] {
				t.Fatalf("seed %d: the store took %d calls of write %q, want the log line's %d", seed, got, wr.Name, counts[i])
			}
			if counts[i] == 0 && !slices.Contains(never, wr.Name) {
				t.Fatalf("seed %d: write %q got no call and is not named as never ran", seed, wr.Name)
			}
		}
	}
}

// TestKVWritesAtomic is the atomic write's property test, one side: a store
// whose own write holds all of a call's writes or none (one disk candidate)
// never breaks a rule, at every crash cut, with no crash, with one client
// and with four. It also pins that the write ran at least once, so the
// property is about its calls.
func TestKVWritesAtomic(t *testing.T) {
	for _, clients := range []int{1, 4} {
		t.Run(fmt.Sprintf("clients=%d", clients), func(t *testing.T) {
			for seed := uint64(1); seed <= 2; seed++ {
				base := (&batchFake{seed: seed}).withWrite("imp", 4, true, false, false)
				base.run(t, batchWorkload(base, clients, seed), false)
				if base.wcounts["imp"] == 0 {
					t.Fatalf("seed %d: the write never ran, want at least one call", seed)
				}
				n := int64(len(base.disk))
				for k := int64(-1); k <= n; k++ {
					f := (&batchFake{seed: seed, k: k}).withWrite("imp", 4, true, false, false)
					r := f.run(t, batchWorkload(f, clients, seed), false)
					if v := verdict(r); v != "" {
						t.Errorf("seed %d k=%d: verdict %q (%q), want a pass: an atomic write is all or none at every cut", seed, k, v, r.fatal)
					}
				}
			}
		})
	}
}

// TestKVWritesAtomicSplit is the property test's other side: the same store
// applying an atomic write key by key (one candidate per write) breaks
// atomic-batch at some cut, the failure names the write, and every failing
// cut fails on atomic-batch and no other rule: inside a call the whole call
// is unacked, so no earlier rule can name the loss.
func TestKVWritesAtomicSplit(t *testing.T) {
	for _, clients := range []int{1, 4} {
		t.Run(fmt.Sprintf("clients=%d", clients), func(t *testing.T) {
			saw := 0
			for seed := uint64(1); seed <= 2; seed++ {
				base := (&batchFake{seed: seed, wsplit: true}).withWrite("imp", 4, true, false, false)
				base.run(t, batchWorkload(base, clients, seed), false)
				n := int64(len(base.disk))
				for k := int64(-1); k <= n; k++ {
					f := (&batchFake{seed: seed, k: k, wsplit: true}).withWrite("imp", 4, true, false, false)
					r := f.run(t, batchWorkload(f, clients, seed), false)
					if v := verdict(r); v != "" {
						if v != RuleAtomicBatch {
							t.Errorf("seed %d k=%d: verdict %q (%q), want only %s", seed, k, v, r.fatal, RuleAtomicBatch)
						}
						if !strings.Contains(r.fatal[0], `write "imp" of client`) {
							t.Errorf("seed %d k=%d: the failure %q does not name the write", seed, k, r.fatal[0])
						}
						saw++
					}
				}
			}
			// Over both seeds: with several clients each run interleaves its
			// own way, so no one seed is sure to be cut inside a call.
			if saw == 0 {
				t.Error("no cut of any seed split a write call, so the store's bug never showed")
			}
		})
	}
}

// TestKVWritesSplitNotAtomic: the same split store with the write declared
// not atomic passes at every cut — each key of an unfinished call is judged
// on its own, and the batch rule is never applied to the call.
func TestKVWritesSplitNotAtomic(t *testing.T) {
	for _, clients := range []int{1, 4} {
		t.Run(fmt.Sprintf("clients=%d", clients), func(t *testing.T) {
			for seed := uint64(1); seed <= 2; seed++ {
				base := (&batchFake{seed: seed, wsplit: true}).withWrite("imp", 4, false, false, false)
				base.run(t, batchWorkload(base, clients, seed), false)
				if base.wcounts["imp"] == 0 {
					t.Fatalf("seed %d: the write never ran, want at least one call", seed)
				}
				n := int64(len(base.disk))
				for k := int64(-1); k <= n; k++ {
					f := (&batchFake{seed: seed, k: k, wsplit: true}).withWrite("imp", 4, false, false, false)
					r := f.run(t, batchWorkload(f, clients, seed), false)
					if v := verdict(r); v != "" {
						t.Errorf("seed %d k=%d: verdict %q (%q), want a pass: a write that is not atomic is judged per key", seed, k, v, r.fatal)
					}
				}
			}
		})
	}
}

// TestKVWritesLate: a write call that acks before its writes are durable
// (they land at the next store call or at Close) loses an acked write at a
// crash cut before the flush, which is acked-survives and names the write;
// uncrashed, Close lands them and the run passes. The write is put-only, so
// no lost removal can turn a failing cut into no-resurrection.
func TestKVWritesLate(t *testing.T) {
	for _, clients := range []int{1, 4} {
		t.Run(fmt.Sprintf("clients=%d", clients), func(t *testing.T) {
			for seed := uint64(1); seed <= 2; seed++ {
				base := (&batchFake{seed: seed, wlate: true}).withWrite("imp", 4, false, true, false)
				base.run(t, batchWorkload(base, clients, seed), false)
				n := int64(len(base.disk))
				saw := 0
				for k := int64(-1); k <= n; k++ {
					f := (&batchFake{seed: seed, k: k, wlate: true}).withWrite("imp", 4, false, true, false)
					r := f.run(t, batchWorkload(f, clients, seed), false)
					if v := verdict(r); v != "" {
						if v != RuleAckedSurvives {
							t.Errorf("seed %d k=%d: verdict %q (%q), want only %s", seed, k, v, r.fatal, RuleAckedSurvives)
						}
						if !strings.Contains(r.fatal[0], `by "imp"`) {
							t.Errorf("seed %d k=%d: the failure %q does not name the write", seed, k, r.fatal[0])
						}
						saw++
					}
				}
				if saw == 0 {
					t.Errorf("seed %d: no cut of %d lost a held write of the call, so the store's bug never showed", seed, n)
				}
			}
		})
	}
}

// TestKVWritesError: a write call that returned an error is never acked, so
// a store that wrote nothing for it passes at every cut — the mutant that
// acks an errored call demands its ops at the cuts past its return, where
// the store holds nothing of it. The workload's second write call fails, on
// a healthy disk, under exec's faulted answer, so the error only ends the
// workload.
func TestKVWritesError(t *testing.T) {
	base := (&batchFake{seed: 7, wfailAt: 2}).withWrite("imp", 4, false, false, false)
	base.run(t, batchWorkload(base, 1, 7), true)
	if base.writeCalls < 2 {
		t.Fatalf("%d write calls ran, want at least 2: the second one must be the failing call", base.writeCalls)
	}
	n := int64(len(base.disk))
	for k := int64(-1); k <= n; k++ {
		f := (&batchFake{seed: 7, k: k, wfailAt: 2}).withWrite("imp", 4, false, false, false)
		r := f.run(t, batchWorkload(f, 1, 7), true)
		if v := verdict(r); v != "" {
			t.Errorf("k=%d: verdict %q (%q), want a pass: an errored write call is never acked", k, v, r.fatal)
		}
		if !slices.ContainsFunc(r.logs, func(l string) bool { return strings.Contains(l, "returned an error") }) {
			t.Errorf("k=%d: logs %q lack the failing call's error, so the case shows nothing", k, r.logs)
		}
	}
}

// TestKVWritesWiring: the first log line names the writes and their counts,
// with batch=atomic beside them when the store has Batch too; and a reopen
// or the recovery whose Writes differ from the first Open's in number, in a
// write's name or in another field is refused, as a differing Batch is.
func TestKVWritesWiring(t *testing.T) {
	t.Run("log line", func(t *testing.T) {
		f := (&batchFake{seed: 7}).withWrite("imp", 4, false, false, false)
		r := f.run(t, batchWorkload(f, 1, 7), false)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q (%q), want a pass", v, r.fatal)
		}
		if len(r.logs) == 0 || !strings.Contains(r.logs[0], " writes=imp:") || !strings.Contains(r.logs[0], "batch=") {
			t.Errorf("first log %q lacks the writes field or batch=atomic", r.logs)
		}
		g := &fakeKV{k: -1, seed: 7}
		r = g.run(t, smallKV(g), false)
		if v := verdict(r); v != "" {
			t.Fatalf("verdict %q (%q), want a pass", v, r.fatal)
		}
		if len(r.logs) == 0 || strings.Contains(r.logs[0], "writes=") {
			t.Errorf("first log %q names writes without Writes", r.logs)
		}
	})
	for _, tt := range []struct {
		name    string
		later   *KVWrite
		reopens int
		want    string
	}{
		{"the reopen with another Keys", &KVWrite{Name: "imp", Keys: 2}, 1,
			`whose write "imp" takes Keys 2, the first Open's took 4`},
		{"the recovery with another Keys", &KVWrite{Name: "imp", Keys: 2}, 0,
			`whose write "imp" takes Keys 2, the first Open's took 4`},
		{"the reopen with another name", &KVWrite{Name: "bulk", Keys: 4}, 1,
			`whose write 0 is named "bulk", the first Open's was "imp"`},
		{"the reopen with another atomic", &KVWrite{Name: "imp", Keys: 4, Atomic: true}, 1,
			`whose write "imp" is atomic true, the first Open's was atomic false`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := (&batchFake{seed: 7, writeLater: tt.later}).withWrite("imp", 4, false, false, false)
			w := batchWorkload(f, 1, 7)
			w.Reopens = tt.reopens
			r := f.run(t, w, true)
			if v := verdict(r); v == "" || !strings.Contains(r.fatal[0], tt.want) {
				t.Errorf("verdict %q (%q), want the Writes mismatch refusal %q", v, r.fatal, tt.want)
			}
		})
	}
	t.Run("a later Open with a nil Do", func(t *testing.T) {
		first := []KVWrite{{Name: "imp", Keys: 4, Do: noopWrite}}
		if got := kvWritesDiffer(first, []KVWrite{{Name: "imp", Keys: 4}}); got != "whose write 0 has a nil Do" {
			t.Errorf("kvWritesDiffer = %q, want the nil Do refused", got)
		}
		if got := kvWritesDiffer(first, first); got != "" {
			t.Errorf("kvWritesDiffer = %q for the same Writes, want none", got)
		}
	})
	t.Run("the reopen with another count", func(t *testing.T) {
		// The later Open returns no Writes at all: the count differs.
		f := (&batchFake{seed: 7, writeDrop: true}).withWrite("imp", 4, false, false, false)
		w := batchWorkload(f, 1, 7)
		w.Reopens = 1
		r := f.run(t, w, true)
		if v := verdict(r); v == "" || !strings.Contains(r.fatal[0], "whose Writes are 0, the first Open's were 1") {
			t.Errorf("verdict %q (%q), want the count refusal", v, r.fatal)
		}
	})
}
