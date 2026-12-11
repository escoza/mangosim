package crashtest

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
)

// The KV workload: a seeded sequence of puts, deletes and Syncs on a store
// the user's Open returns, recorded in the KV model, cut by CrashRecover,
// and checked against what the store returns after it is opened again.

// KVStore is the key-value store under test, as a value of funcs over one
// open store. Put, Delete, Get and Close are required; Sync is optional.
//
// Experimental: may change in any 0.x release.
type KVStore struct {
	// Put stores value under key. A nil error acks the call: by the
	// store's contract the pair survives a power loss from its return on,
	// or, when Sync is set, from the return of the next Sync that
	// succeeds.
	//
	// Experimental: may change in any 0.x release.
	Put func(key, value []byte) error

	// Delete removes key. A nil error acks the call as Put's does.
	//
	// Experimental: may change in any 0.x release.
	Delete func(key []byte) error

	// Get reads key: found is false when the store does not hold it.
	//
	// Experimental: may change in any 0.x release.
	Get func(key []byte) (value []byte, found bool, err error)

	// Close closes the store.
	//
	// Experimental: may change in any 0.x release.
	Close func() error

	// Sync, when set, is where the store's durability is: a Put or Delete
	// that returned nil survives a power loss once a later Sync returns
	// nil. Nil: each call is durable when it returns nil.
	//
	// Experimental: may change in any 0.x release.
	Sync func() error
}

// KVWorkload is what RunKV runs: how to open the store, and the size of the
// seeded workload. The zero value of each number is its default.
//
// Experimental: may change in any 0.x release.
type KVWorkload struct {
	// Open opens the store kept in dir, which RunKV made: empty on the
	// first call, and holding what survived the power loss on the second.
	// Required.
	//
	// Experimental: may change in any 0.x release.
	Open func(dir string) (KVStore, error)

	// Ops is the number of generated operations; 0 means 200. At most
	// 1048576: a larger value fails the test before anything is opened.
	//
	// Experimental: may change in any 0.x release.
	Ops int

	// Keys is the number of distinct keys the operations draw from; 0
	// means 16. At most 4294967295: a larger value fails the test before
	// anything is opened.
	//
	// Experimental: may change in any 0.x release.
	Keys int

	// MaxValue is the largest value in bytes; 0 means 512, and at most
	// 1048576: a larger value fails the test before anything is opened. A
	// value is at least 33 bytes: a self-describing header and a checksum.
	//
	// Experimental: may change in any 0.x release.
	MaxValue int

	// Clients is the number of goroutines that run the workload, each on
	// its own keys; 0 means 1. Set it above 1 only for a store that is
	// documented as safe for concurrent use. At most 64, and at most Keys
	// and at most Ops (each after its default): a larger value fails the
	// test before anything is opened.
	//
	// Experimental: may change in any 0.x release.
	Clients int

	// Seed is the workload seed. 0: under mangosim exec a value drawn from
	// the run's seed, so each seed runs another workload and a replay the
	// same one; under plain go test, 1.
	//
	// Experimental: may change in any 0.x release.
	Seed uint64
}

// RunKV opens the store on a new directory, runs a seeded sequence of
// puts, deletes and (when the store has Sync) Syncs on it, closes it, and,
// inside CrashRecover, opens it again on what survived the power loss and
// reads back every key it wrote. The test fails with a message that starts
// with the rule the store broke (RuleOpensAfterCrash, then
// RulePrefixConsistency, RuleAckedSurvives, RuleNoResurrection), or with
// "crashtest: vacuous run" when the workload acked no operation, or when
// under mangosim exec the store wrote nothing to the directory, so no
// crash could be injected. A store call that returns an error ends the
// workload; under plain go test, where no fault is injected, it fails the
// test. With Sync, the calls the workload's early end left waiting for a
// Sync are not required, as after a failed Sync. The first log line names
// the generator version and the workload seed; every failure repeats the
// seed.
//
// Experimental: may change in any 0.x release.
func RunKV(t TB, w KVWorkload) {
	t.Helper()
	runKV(t, w, kitHost{arm: crashArm, mark: crashMark, end: crashEnd, native: native, seed: defaultSeed})
}

// kitHost is what a workload needs from the host: the crash scope's three
// calls, whether a fault can be injected, and the seed source. RunKV passes
// the host's; a native test passes fakes, so the host's imports stay
// reachable from RunKV and CrashRecover alone (TestEventOnlyGuestImportsNoCrash).
type kitHost struct {
	arm    func(dir string) uint32 // crash_arm
	mark   func() int64            // crash_mark: the candidate count so far
	end    func() int64            // crash_end
	native bool                    // no host injects a fault: a store call's error is the store's own failure
	seed   func() uint64           // the workload seed when KVWorkload.Seed is 0; called once per run
}

// Workload defaults and the generator's streams.
const (
	kvDefaultOps      = 200
	kvDefaultKeys     = 16
	kvDefaultMaxValue = 512
	kvClientStream    = 0x6b76636c69656e74 // "kvclient": client c draws from PCG(seed, kvClientStream+c)
)

// Workload maxima. kvConfigOf refuses a value above them before the scope
// is armed or the store opened, so the generator and the value format never
// wrap, truncate or overflow: the list kvGenerate allocates holds
// kvMaxOps+1 entries, a key index is a uint32 and a value's length is the
// uint32 of its header. A million calls and a 1 MiB value are the most a
// run can write in a useful time (a value's body is one draw a byte).
const (
	// kvMaxOps is the most operations a workload runs; the default is 200.
	kvMaxOps = 1 << 20
	// kvMaxKeys is the most distinct keys; the default is 16.
	kvMaxKeys = math.MaxUint32
	// kvMaxValue is the largest value, in bytes; the default is 512.
	kvMaxValue = 1 << 20
	// kvMaxClients is the most goroutines that run the workload; the
	// default is 1.
	kvMaxClients = 64
)

// kvMix is generator version kvGen's op mix: the kinds in the order a kind
// draw indexes them, with their weights. opSync is left out for a store
// with no Sync. A change here is a change of kvGen.
var kvMix = [...]struct {
	kind   opKind // what the drawn operation does
	weight int    // its share of the draws
}{{opPut, 6}, {opDelete, 2}, {opSync, 2}}

// kvConfig is a KVWorkload with its defaults resolved and its seed drawn.
type kvConfig struct {
	seed     uint64 // the workload seed
	ops      int    // generated operations
	keys     int    // distinct keys
	maxValue int    // the largest value in bytes, at least kvMinValue
	clients  int    // goroutines that run the workload, each on its own keys
	sync     bool   // the store has Sync: the mix draws Syncs and a final Sync acks the tail

	// stopHook, when set, is called with the clients' stop flag before any
	// client runs: a test uses it to see when the flag is set. Nil in a run.
	stopHook func(*atomic.Bool)
}

// kvConfigOf checks w and resolves its defaults; it calls seed only when
// w.Seed is 0, and only once w is valid.
func kvConfigOf(w KVWorkload, seed func() uint64) (kvConfig, error) {
	switch {
	case w.Open == nil:
		return kvConfig{}, errors.New("crashtest: KVWorkload.Open is nil")
	case w.Ops < 0 || w.Keys < 0 || w.MaxValue < 0:
		return kvConfig{}, fmt.Errorf("crashtest: KVWorkload Ops %d, Keys %d, MaxValue %d: none may be negative", w.Ops, w.Keys, w.MaxValue)
	case w.Ops > kvMaxOps:
		return kvConfig{}, fmt.Errorf("crashtest: KVWorkload.Ops %d is above %d, the most operations", w.Ops, int(kvMaxOps))
	case uint64(w.Keys) > kvMaxKeys:
		return kvConfig{}, fmt.Errorf("crashtest: KVWorkload.Keys %d is above %d, the most keys", w.Keys, uint64(kvMaxKeys))
	case w.MaxValue > kvMaxValue:
		return kvConfig{}, fmt.Errorf("crashtest: KVWorkload.MaxValue %d is above %d, the largest value", w.MaxValue, int(kvMaxValue))
	case w.MaxValue > 0 && w.MaxValue < kvMinValue:
		return kvConfig{}, fmt.Errorf("crashtest: KVWorkload.MaxValue %d is below %d, the smallest value", w.MaxValue, kvMinValue)
	case w.Clients < 0:
		return kvConfig{}, fmt.Errorf("crashtest: KVWorkload.Clients %d: none may be negative", w.Clients)
	}
	c := kvConfig{seed: w.Seed, ops: w.Ops, keys: w.Keys, maxValue: w.MaxValue, clients: w.Clients}
	c.ops = cmpOr(c.ops, kvDefaultOps)
	c.keys = cmpOr(c.keys, kvDefaultKeys)
	c.maxValue = cmpOr(c.maxValue, kvDefaultMaxValue)
	c.clients = cmpOr(c.clients, 1)
	switch {
	case c.clients > kvMaxClients:
		return kvConfig{}, fmt.Errorf("crashtest: KVWorkload.Clients %d is above %d, the most clients", c.clients, kvMaxClients)
	case c.clients > c.keys:
		return kvConfig{}, fmt.Errorf("crashtest: KVWorkload.Clients %d is above Keys %d, so a client would own no key", c.clients, c.keys)
	case c.clients > c.ops:
		return kvConfig{}, fmt.Errorf("crashtest: KVWorkload.Clients %d is above Ops %d, so a client would run no operation", c.clients, c.ops)
	}
	if c.seed == 0 {
		c.seed = seed()
	}
	return c, nil
}

// cmpOr is v, or def when v is 0.
func cmpOr(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

// kvGenOp is one generated operation.
type kvGenOp struct {
	kind opKind // put, delete or Sync
	key  uint32 // the key index; 0 for opSync
	size int    // opPut: the value's length; 0 for every other kind
}

// String names g for the golden file and a message.
func (g kvGenOp) String() string {
	switch g.kind {
	case opPut:
		return fmt.Sprintf("put %s %d", kvKeyName(g.key), g.size)
	case opDelete:
		return "delete " + string(kvKeyName(g.key))
	}
	return "sync"
}

// kvGenerate is client's operation list for c: per operation three draws
// from the client's stream, always all three and in this order: kind, key,
// size. Client client of c.clients owns the key indexes i with
// i%c.clients == client and draws only those; it runs c.ops/c.clients of the
// operations, plus one when client < c.ops%c.clients. With Sync a final Sync
// follows, so a correct store acks its tail.
// The list holds a Put: when no draw came out one (a small workload can
// draw only Deletes and Syncs) the first operation is a Put of its own key
// and size draws. A Delete is not enough: a correct store may write
// nothing for Deletes of keys never put — it may answer them without
// touching the disk — and under mangosim exec such a run then counts no
// crash candidate and fails as vacuous (kvRecover), on a store that broke
// no rule. A Put, by the store's contract, writes before it acks.
func kvGenerate(c kvConfig, client uint32) []kvGenOp {
	n := c.clients
	if n == 0 {
		n = 1
	}
	r := rand.New(rand.NewPCG(c.seed, kvClientStream+uint64(client)))
	total := 0
	for _, m := range kvMix {
		if m.kind != opSync || c.sync {
			total += m.weight
		}
	}
	mine := c.ops / n // this client's share of the operations, plus one for c < ops%n
	if int(client) < c.ops%n {
		mine++
	}
	own := (c.keys - int(client) + n - 1) / n // the key indexes this client owns: client, client+n, ...
	ops := make([]kvGenOp, 0, mine+1)
	var first kvGenOp // the first operation's key and size draws, kept for the Put it becomes when no draw was a Put
	wrote := false    // the list drew a Put: a correct store then writes at least once
	for i := range mine {
		w := r.IntN(total)
		g := kvGenOp{key: uint32(client) + uint32(n)*uint32(r.IntN(own))}
		size := kvMinValue + r.IntN(c.maxValue-kvMinValue+1)
		if i == 0 {
			first.key, first.size = g.key, size
		}
		for _, m := range kvMix {
			if w < m.weight {
				g.kind = m.kind
				break
			}
			w -= m.weight
		}
		switch g.kind {
		case opPut:
			g.size = size
		case opSync:
			g.key = 0
		}
		if g.kind == opPut {
			wrote = true
		}
		ops = append(ops, g)
	}
	if !wrote {
		ops[0] = kvGenOp{kind: opPut, key: first.key, size: first.size}
	}
	if c.sync {
		ops = append(ops, kvGenOp{kind: opSync})
	}
	return ops
}

// runKV is RunKV on host h.
func runKV(t TB, w KVWorkload, h kitHost) {
	t.Helper()
	c, err := kvConfigOf(w, h.seed)
	if err != nil {
		t.Fatalf("%v", err)
	}
	var m *kvModel
	var ended string // why the workload ended early; "" when it ran to its end
	crashRecover(t, func(cr *Crash) { m, ended = kvWrite(t, w.Open, h, &c, cr.Dir) },
		func(cr *Crash) { kvRecover(t, w.Open, h, c, m, ended, cr) }, h.arm, h.end)
}

// kvWrite opens the store on dir, runs the workload on it, closes it, and
// returns the model of what it did and, when a store call's error ended
// it early, why. It sets c.sync from the store. With Sync, the calls still
// waiting for a Sync when the workload and Close are done are left unsynced
// (history.unsynced).
func kvWrite(t TB, open func(string) (KVStore, error), h kitHost, c *kvConfig, dir string) (m *kvModel, ended string) {
	s, err := openKV(open, dir)
	if err != nil {
		t.Fatalf("crashtest: Open before the workload: %s (seed=%d)", scrub(err, dir), c.seed)
	}
	if f := s.missing(); f != "" {
		t.Fatalf("crashtest: Open returned a KVStore with no %s (seed=%d)", f, c.seed)
	}
	c.sync = s.Sync != nil
	sync := "call"
	if c.sync {
		sync = "Sync"
	}
	t.Logf("crashtest: kv workload gen=%d seed=%d ops=%d keys=%d clients=%d sync=%s", kvGen, c.seed, c.ops, c.keys, c.clients, sync)
	m = newKVModel(c.seed, h.mark, c.sync)
	if c.clients == 1 {
		// One client runs on the calling goroutine, exactly as before
		// Clients existed: the same calls in the same order.
		ops := kvGenerate(*c, 0)
		for i, g := range ops {
			if err := kvDo(m, s, 0, g, nil); err != nil {
				ended = fmt.Sprintf("op %d of %d (%s) returned an error, so the workload ended there: %s", i+1, len(ops), g, scrub(err, dir))
				if h.native {
					t.Fatalf("crashtest: %s (seed=%d)", ended, c.seed)
				}
				t.Logf("crashtest: %s", ended)
				break
			}
		}
	} else {
		ended = kvRunClients(m, s, *c, dir)
		if ended != "" {
			if h.native {
				t.Fatalf("crashtest: %s (seed=%d)", ended, c.seed)
			}
			t.Logf("crashtest: %s", ended)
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

// kvRunClients runs c's clients, one goroutine each, on their own keys, and
// returns why the workload ended early, or "" when every client ran its
// list. A store call's error sets the shared stop flag (in kvDo, before the
// record is updated), so every client sees it before its next operation;
// the client that saw it records the reason, and the first recorded wins. No
// goroutine but the caller's touches t: a panic is left unrecovered, so it
// crashes the test with its stack.
func kvRunClients(m *kvModel, s KVStore, c kvConfig, dir string) string {
	var stop atomic.Bool
	if c.stopHook != nil {
		c.stopHook(&stop)
	}
	var mu sync.Mutex
	var ended string
	var wg sync.WaitGroup
	for i := range c.clients {
		wg.Add(1)
		go func(client uint32) {
			defer wg.Done()
			ops := kvGenerate(c, client)
			for i, g := range ops {
				if stop.Load() {
					return
				}
				if err := kvDo(m, s, client, g, &stop); err != nil {
					mu.Lock()
					if ended == "" {
						ended = fmt.Sprintf("client %d op %d of %d (%s) returned an error, so the workload ended there: %s", client, i+1, len(ops), g, scrub(err, dir))
					}
					mu.Unlock()
					return
				}
			}
		}(uint32(i))
	}
	wg.Wait()
	return ended
}

// kvDo makes g's store call for client, recorded in m. stop, when not nil,
// is set the moment the call returns an error, before the record is updated:
// the other clients then see it before their next operation. With one
// client stop is nil and nothing changes.
func kvDo(m *kvModel, s KVStore, client uint32, g kvGenOp, stop *atomic.Bool) error {
	var o *op
	var err error
	switch g.kind {
	case opPut:
		var v []byte
		o, v = m.put(client, g.key, g.size)
		err = s.Put(kvKeyName(g.key), v)
	case opDelete:
		o = m.del(client, g.key)
		err = s.Delete(kvKeyName(g.key))
	default:
		o = m.h.sync()
		err = s.Sync()
	}
	if err != nil && stop != nil {
		stop.Store(true)
	}
	o.done(err)
	return err
}

// kvRecover opens the store again on what survived, reads back every key
// the workload used, and fails t on the first broken rule, else on a
// vacuous run: no operation acked, or (under mangosim exec) a store that
// wrote nothing, so no crash could be injected; ended is kvWrite's.
func kvRecover(t TB, open func(string) (KVStore, error), h kitHost, c kvConfig, m *kvModel, ended string, cr *Crash) {
	cu := cutOf(cr)
	s, err := openKV(open, cr.Dir)
	if err != nil {
		reportViolation(t, violation{rule: RuleOpensAfterCrash, subject: "Open", detail: scrub(err, cr.Dir) + "; " + cu.String()}, c.seed)
	}
	if f := s.missing(); f != "" {
		t.Fatalf("crashtest: the reopen returned a KVStore with no %s (seed=%d)", f, c.seed)
	}
	vs, err := m.check(cu, s.Get)
	if err != nil {
		t.Fatalf("%s; %s (seed=%d)", scrub(err, cr.Dir), cu, c.seed)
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

// storeErr reports a store call's error outside the workload: a failure
// when no fault can be injected, a log line otherwise.
func storeErr(t TB, h kitHost, msg string, seed uint64) {
	if h.native {
		t.Fatalf("crashtest: %s (seed=%d)", msg, seed)
	}
	t.Logf("crashtest: %s", msg)
}

// ackedAny reports whether any call of h was acked by the store's contract:
// a run with none checked nothing. It ignores the crash cut: a crash before
// the first ack is a real case that the check passes, not a vacuous run.
func ackedAny(h *history) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, o := range h.ops {
		if o.ack != noAck {
			return true
		}
	}
	return false
}

// openKV calls open on dir, turning a panic into an error.
func openKV(open func(string) (KVStore, error), dir string) (s KVStore, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	return open(dir)
}

// missing names the first required field of s that is nil, or "".
func (s KVStore) missing() string {
	switch {
	case s.Put == nil:
		return "Put"
	case s.Delete == nil:
		return "Delete"
	case s.Get == nil:
		return "Get"
	case s.Close == nil:
		return "Close"
	}
	return ""
}

// scrub is err's text with dir replaced by "$DIR", so a message names no
// temporary directory and keys alike across seeds.
func scrub(err error, dir string) string {
	return strings.ReplaceAll(err.Error(), dir, "$DIR")
}
