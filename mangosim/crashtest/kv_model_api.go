package crashtest

// KVModel is the KV reference model for a user workload inside
// CrashRecover; write each key (client 0) from one goroutine at a time.
//
// Experimental: may change in any 0.x release.
type KVModel struct {
	m *kvModel // underlying KV model and history; nil on the zero value
}

// Op is one in-flight store operation recorded by KVModel.
//
// Experimental: may change in any 0.x release.
type Op struct {
	o *op // underlying history entry; nil on the zero value
}

// NewKVModel starts a KVModel for a CrashRecover write phase on c
// (seed as RunKV with Seed 0, marks from crash_mark; atSync=true acks at
// Sync).
//
// Experimental: may change in any 0.x release.
func NewKVModel(c *Crash, atSync bool) *KVModel {
	return newKVModelAPI(c, defaultSeed, crashMark, atSync)
}

func newKVModelAPI(c *Crash, seed func() uint64, mark func() int64, atSync bool) *KVModel {
	if c == nil {
		panic("crashtest: NewKVModel: Crash is nil")
	}
	return &KVModel{m: newKVModel(seed(), mark, atSync)}
}

// Put records a Put of key (client 0), returning Op, key bytes, and a
// self-describing value of at least 33 bytes (size when larger). Call Put
// immediately before the store call, and call Done immediately after it
// returns: a later Done reads a later crash mark, so the check can demand a
// write the crash beat, and fail a correct store.
//
// Experimental: may change in any 0.x release.
func (m *KVModel) Put(key uint32, size int) (op *Op, name, value []byte) {
	o, v := m.m.put(0, key, size)
	return &Op{o: o}, kvKeyName(key), v
}

// Delete records a Delete of key (client 0), returning Op and key. Call
// Delete immediately before the store call, and call Done immediately after
// it returns, as with Put.
//
// Experimental: may change in any 0.x release.
func (m *KVModel) Delete(key uint32) (op *Op, name []byte) {
	return &Op{o: m.m.del(0, key)}, kvKeyName(key)
}

// Sync records a Sync; with atSync, Done(nil) acks prior nil ops. Call Sync
// immediately before the store call, and call Done immediately after it
// returns, as with Put.
//
// Experimental: may change in any 0.x release.
func (m *KVModel) Sync() *Op { return &Op{o: m.m.h.sync()} }

// Done records o's return err at the current crash mark; a non-nil err
// leaves the call unknown and never acks it. Call Done immediately after
// the store call returns, before the next store call starts. Done panics on
// a nil or zero Op, or on a second call on the same Op: one call has one
// outcome.
//
// Experimental: may change in any 0.x release.
func (o *Op) Done(err error) {
	if o == nil || o.o == nil {
		panic("crashtest: Op.Done on nil Op")
	}
	o.o.done(err)
}

// Check checks every written key via get at c's cut, logs violations sorted
// and capped, and fails via each rule's own site (no t.Helper), with the
// rules in RunKV's order. It fails before any call on nil c, get or m, on a
// get error when c's cut did not crash (with a crash the error is
// RuleReadableAfterCrash of its key and the check goes on), or when
// nothing was acked or written.
//
// Experimental: may change in any 0.x release.
func (m *KVModel) Check(t TB, c *Crash, get func(key []byte) ([]byte, bool, error)) {
	switch {
	case c == nil:
		t.Fatalf("crashtest: KVModel.Check: Crash is nil")
	case get == nil:
		t.Fatalf("crashtest: KVModel.Check: get is nil")
	case m == nil || m.m == nil:
		t.Fatalf("crashtest: KVModel.Check: KVModel is nil")
	}
	if m.m.h.atSync {
		m.m.h.unsynced()
	}
	cu := cutOf(c)
	vs, err := m.m.check(cu, scrubGet(c.Dir, get))
	if err != nil {
		msg := err.Error()
		if c.Dir != "" {
			msg = scrub(err, c.Dir)
		}
		t.Fatalf("%s; %s (seed=%d)", msg, cu, m.m.seed)
	}
	for _, l := range violationLines(vs) {
		t.Logf("crashtest: %s", l)
	}
	if v, ok := failing(vs); ok {
		reportViolation(t, v, m.m.seed)
	}
	if !ackedAny(m.m.h) {
		why := "no operation returned nil"
		if m.m.h.atSync {
			why = "no Sync returned nil after a call that did"
		}
		t.Fatalf("crashtest: vacuous run: the workload acked no operation, so nothing was checked (%s) (seed=%d)", why, m.m.seed)
	}
	if c.nothingWritten() {
		t.Fatalf("crashtest: vacuous run: the store wrote nothing to the directory it was opened on, so the host had no disk operation to crash after and no crash was injected; only the uncrashed store was checked (seed=%d)", m.m.seed)
	}
}
