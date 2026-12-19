package crashtest

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// The KV workload: a seeded sequence of puts, deletes and Syncs on a store
// the user's Open returns, recorded in the KV model, cut by CrashRecover,
// and checked against what the store returns after it is opened again. A
// workload may also run a store maintenance pass and clean reopens at
// seeded points between the operations, and read while it closes.

// KVOp is one write of a Batch: a Put of Value under Key, or, when Delete
// is set, a Delete of Key, which leaves Value nil.
//
// Experimental: may change in any 0.x release.
type KVOp struct {
	// Key is the key the write goes to.
	//
	// Experimental: may change in any 0.x release.
	Key []byte
	// Value is the bytes a Put stores; nil for a Delete.
	//
	// Experimental: may change in any 0.x release.
	Value []byte
	// Delete, when true, removes Key instead of storing Value; false is a
	// Put. The store may not hold Key: that is no error.
	//
	// Experimental: may change in any 0.x release.
	Delete bool
}

// KVStore is the key-value store under test, as a value of funcs over one
// open store. Put, Delete, Get and Close are required; Sync, Maintain,
// Batch and Writes are optional.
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

	// Delete removes key. A nil error acks the call as Put's does. The
	// workload also deletes keys the store does not hold: return nil for
	// one, not the store's not-found error.
	//
	// Experimental: may change in any 0.x release.
	Delete func(key []byte) error

	// Get reads key: found is false when the store does not hold it. The
	// value may be a buffer the store reuses at the same goroutine's next
	// Get; with CloseDuringReads, two goroutines read at once.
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

	// Maintain, when set, runs one maintenance pass: a compaction, a
	// merge, a value-log garbage collection, a drop of an unrelated
	// prefix. It must not change what Get returns for the workload's
	// keys. "Nothing to do" must return a nil error, not a sentinel: a
	// non-nil error ends the workload as a Put's error does. Nil: the
	// workload runs no pass.
	//
	// Experimental: may change in any 0.x release.
	Maintain func() error

	// Batch, when set, runs ops as one atomic batch. The ops touch
	// distinct keys. A nil error acks the whole batch as a Put's does: at
	// its return, or, when Sync is set, at the next Sync that returns
	// nil. After a power loss the store holds all of the batch's writes
	// or none — also for a batch that was not acked or returned an
	// error, and with no crash: an errored batch's partial writes are
	// judged at the run's recovery check. It is never judged at a clean
	// reopen, because the error ends the workload before one runs. A
	// transaction that writes several keys is a Batch: begin, write,
	// commit inside the func. A store whose client owns fewer than two
	// keys cannot run one, so with Batch set the workload refuses before
	// it starts and names Keys. Nil: every write runs as its own Put or
	// Delete.
	//
	// Experimental: may change in any 0.x release.
	Batch func(ops []KVOp) error

	// Writes, when set, are the store's own write operations beyond Put,
	// Delete and Batch — a bulk import, a put with an expiry, a delete of
	// a range. The workload turns about one write in three that no batch
	// took into a call of one of them, and judges each call as it judges a
	// Batch's: all its ops ack by one event, all-or-none after a power
	// loss for an Atomic write, per key otherwise. Every write runs at
	// least once in a run when an operation it accepts is free; the first
	// log line names how many calls each got. A reopen or the recovery
	// refuses a store whose Writes differ from the first Open's in number
	// or in any field but Do, or hold a nil Do. Nil: the workload runs none
	// of them.
	//
	// Experimental: may change in any 0.x release.
	Writes []KVWrite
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

	// Reopens is the number of clean reopens the workload runs between its
	// operations, at seeded points; 0, the default, runs none. At each,
	// every client stops between operations and no Maintain pass runs,
	// the store is Synced (when it has Sync), closed, opened again on the
	// same directory, and every key the workload used is read and checked
	// exactly: no crash happened, so the last call that returned nil
	// decides. At most 64, and at most Ops: a value outside fails the
	// test before anything is opened.
	//
	// Experimental: may change in any 0.x release.
	Reopens int

	// CloseDuringReads, when true, makes the workload read while it
	// closes: at every Close the workload makes (the reopens and the last
	// one of the write phase, not the one after the recovery check), two
	// goroutines keep calling Get on keys the workload used, from just
	// before Close is called until a few calls after it returned. The
	// Close is held until both readers' first Get has returned, so a Close
	// never begins with no read issued on it; a read lands inside the
	// Close only when the Close yields to the guest's other goroutines at
	// least once — a Close that sleeps, or waits on a channel or a lock.
	// A Close whose only work is host disk calls blocks the whole guest
	// while it runs (wasm is single-threaded), so under the simulator no
	// read lands inside it: the readers run before it and a few calls
	// after it, and what they see is checked all the same. A read may
	// return any error; with no error it must return what the model
	// holds, and a panic crashes the test as any panic in the store does.
	// Set it only for a store that documents that reads may run while it
	// is closed. False, the default: the workload never calls Get while
	// it closes.
	//
	// Experimental: may change in any 0.x release.
	CloseDuringReads bool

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
// reads back every key it wrote. With the store's Batch set, about one
// write in three runs as a batch, and the batch rule judges each batch
// all-or-none; with the store's Writes set, about one write in three that
// no batch took runs as a call of one of them, judged by the same rules as
// a batch's. The test fails with a message that starts with the rule the
// store broke (RuleOpensAfterCrash, then RuleReadableAfterCrash,
// RulePrefixConsistency, RuleAckedSurvives, RuleNoResurrection,
// RuleAtomicBatch), or with "crashtest: vacuous run" when the workload
// acked no operation, or when under mangosim exec the store wrote nothing
// to the directory, so no crash could be injected. A store call that
// returns an error ends the workload; when the host answers crash_faulted
// with no (no fault that can make a disk or network call return an error
// was injected, or could be), it fails the test once the recovery check has
// run and found nothing, as a plain go test run's does at once; with yes,
// it only ends the workload. RuleReadableAfterCrash needs a crash: with
// none, a Get that errors on the reopen keeps the plain "crashtest:
// Get(...) after recovery" failure. With Sync, the calls the workload's
// early end left waiting for a Sync are not required, as after a failed
// Sync. The first log line names the generator version and the workload
// seed; every failure repeats the seed. A run that broke no rule and is not
// vacuous then writes after the recovery: three puts on new keys through
// the recovered store value, its Sync, Close and a clean reopen, after
// which every key the check read must read the same and the three new keys
// hold their values, else the test fails with RuleWritesAfterRecovery (a
// call's error under a fault is only logged).
//
// Experimental: may change in any 0.x release.
func RunKV(t TB, w KVWorkload) {
	t.Helper()
	runKV(t, w, kitHost{arm: crashArm, mark: crashMark, end: crashEnd, faulted: crashFaulted, seed: defaultSeed})
}

// kitHost is what a workload needs from the host: the crash scope's three
// calls, whether a fault that can fail a disk or network call has been
// injected or could be, and the seed source. RunKV passes the host's; a
// native test passes fakes, so the host's imports stay reachable from
// RunKV, RunLog, RunQueue and CrashRecover alone
// (TestEventOnlyGuestImportsNoCrash).
type kitHost struct {
	arm     func(dir string) uint32 // crash_arm
	mark    func() int64            // crash_mark: the candidate count so far
	end     func() int64            // crash_end
	faulted func() bool             // crash_faulted: a fault that can fail a disk or network call was injected, or could be
	seed    func() uint64           // the workload seed when KVWorkload.Seed is 0; called once per run
}

// Workload defaults and the generator's streams.
const (
	kvDefaultOps      = 200
	kvDefaultKeys     = 16
	kvDefaultMaxValue = 512
	kvClientStream    = 0x6b76636c69656e74 // "kvclient": client c draws from PCG(seed, kvClientStream+c)
	kvMaintainStream  = 0x6b766d61696e74   // "kvmaint": the maintain points draw from PCG(seed, kvMaintainStream)
	kvReopenStream    = 0x6b7672656f70656e // "kvreopen": the reopen points draw from PCG(seed, kvReopenStream)
	kvReadStream      = 0x6b7672656164     // "kvread": close reader r draws from PCG(seed, kvReadStream+r)
	kvBatchStream     = 0x6b766261746368   // "kvbatch": client c's batch decisions and a batch's other writes draw from PCG(seed, kvBatchStream+c)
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
	// kvMaxReopens is the most clean reopens a workload runs; the default
	// is none.
	kvMaxReopens = 64
)

// The gaps' shape: a maintain pass runs about once every kvMaintainEvery
// operations, at least twice a run; a reader of a closing store makes at
// most kvReadsMax calls, and keeps making them for kvReadsPast calls after
// Close returned, sleeping up to kvReadsSleepUs of its own seeded virtual
// time between reads, so the reads overlap Close under the simulator and
// yield to it.
const (
	kvMaintainEvery = 25
	kvReadsMax      = 1024 // the most Get calls one close reader makes
	kvReadsPast     = 3    // the calls a reader keeps making after Close returned
	kvReadsSleepUs  = 64   // the largest sleep between two of a reader's calls
)

// kvWhileClosing names the cut of a read that ran while the store closed.
const kvWhileClosing = "while the store was closing"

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

	maintain    bool               // the store has Maintain: a pass runs at maintainPts; set from the first Open
	batch       bool               // the store has Batch: about one write in three runs as a batch; set from the first Open
	writes      []KVWrite          // the store's own writes, as its first Open returned them; nil with none
	reopens     int                // clean reopens, at reopenPts
	closeReads  bool               // reads run while every Close the workload makes runs
	maintainPts []int              // the maintain points: operations completed, increasing; nil with no Maintain
	reopenPts   []int              // the reopen points: operations completed, increasing; nil with none
	stopHook    func(*atomic.Bool) // a test uses it to see when the clients' stop flag is set; nil in a run
}

// kvConfigOf checks w and resolves its defaults; it calls seed only when
// w.Seed is 0, and only once w is valid.
func kvConfigOf(w KVWorkload, seed func() uint64) (kvConfig, error) {
	switch {
	case w.Open == nil:
		return kvConfig{}, errors.New("crashtest: KVWorkload.Open is nil")
	case w.Ops < 0 || w.Keys < 0 || w.MaxValue < 0 || w.Reopens < 0:
		return kvConfig{}, fmt.Errorf("crashtest: KVWorkload Ops %d, Keys %d, MaxValue %d, Reopens %d: none may be negative", w.Ops, w.Keys, w.MaxValue, w.Reopens)
	case w.Ops > kvMaxOps:
		return kvConfig{}, fmt.Errorf("crashtest: KVWorkload.Ops %d is above %d, the most operations", w.Ops, int(kvMaxOps))
	case uint64(w.Keys) > kvMaxKeys:
		return kvConfig{}, fmt.Errorf("crashtest: KVWorkload.Keys %d is above %d, the most keys", w.Keys, uint64(kvMaxKeys))
	case w.MaxValue > kvMaxValue:
		return kvConfig{}, fmt.Errorf("crashtest: KVWorkload.MaxValue %d is above %d, the largest value", w.MaxValue, int(kvMaxValue))
	case w.MaxValue > 0 && w.MaxValue < kvMinValue:
		return kvConfig{}, fmt.Errorf("crashtest: KVWorkload.MaxValue %d is below %d, the smallest value", w.MaxValue, kvMinValue)
	case w.Reopens > kvMaxReopens:
		return kvConfig{}, fmt.Errorf("crashtest: KVWorkload.Reopens %d is above %d, the most reopens", w.Reopens, kvMaxReopens)
	case w.Clients < 0:
		return kvConfig{}, fmt.Errorf("crashtest: KVWorkload.Clients %d: none may be negative", w.Clients)
	}
	c := kvConfig{seed: w.Seed, ops: w.Ops, keys: w.Keys, maxValue: w.MaxValue, clients: w.Clients, reopens: w.Reopens, closeReads: w.CloseDuringReads}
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
	case c.reopens > c.ops:
		return kvConfig{}, fmt.Errorf("crashtest: KVWorkload.Reopens %d is above Ops %d, so a reopen would fall outside the workload", c.reopens, c.ops)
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

// kvKeysPerClient names the first client of c that owns fewer than two
// keys, which cannot run a batch of two or more or an atomic write call of
// two or more: "" when every client owns two or more, or when the store has
// no Batch and no atomic write.
func kvKeysPerClient(c *kvConfig) string {
	if !c.batch && kvAtomicWrite(c.writes) == nil {
		return ""
	}
	n := c.clients
	if n == 0 {
		n = 1
	}
	for client := range n {
		if own := (c.keys - client + n - 1) / n; own < 2 {
			return fmt.Sprintf("client %d owns %d of the workload's %d keys", client, own, c.keys)
		}
	}
	return ""
}

// kvPoints draws n distinct points uniform in [1, ops] from PCG(seed,
// stream), increasing: the operations-completed counts a gap feature fires
// at. A draw that repeats one is redrawn, so the points stay distinct, and
// the draws come from a stream of their own, so the operation lists do not
// change.
func kvPoints(seed, stream uint64, n, ops int) []int {
	if n = min(n, ops); n <= 0 {
		return nil
	}
	r := rand.New(rand.NewPCG(seed, stream))
	taken := make([]bool, ops+1)
	pts := make([]int, 0, n)
	for len(pts) < n {
		p := 1 + r.IntN(ops)
		if !taken[p] {
			taken[p] = true
			pts = append(pts, p)
		}
	}
	slices.Sort(pts)
	return pts
}

// kvGenOp is one generated operation.
type kvGenOp struct {
	kind  opKind    // put, delete or Sync
	key   uint32    // the key index; 0 for opSync
	size  int       // opPut: the value's length; 0 for every other kind
	write string    // set: the op opens a call of this write of the store's own; "" a Put, a Delete or a Batch's first write
	batch []kvGenOp // set: the op is a batch's or a write call's first write and these are its other writes, in order, on the client's other keys; nil otherwise
}

// String names g for the golden file and a message.
func (g kvGenOp) String() string {
	if g.write != "" {
		first := kvGenOp{kind: g.kind, key: g.key, size: g.size}
		return fmt.Sprintf("write %s %d writes (first %s)", g.write, len(g.batch)+1, first)
	}
	if g.batch != nil {
		first := kvGenOp{kind: g.kind, key: g.key, size: g.size}
		return fmt.Sprintf("batch %d writes (first %s)", len(g.batch)+1, first)
	}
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
// With Batch, a write that the batch stream turns into a batch carries its
// other writes: the generated write first, then 1 to 7 more on other
// distinct keys of the client's (three Puts to one Delete), so a batch of
// two or more keys is in every client's list that has a write; a write is
// one operation whichever way it runs.
// With Writes, the store's own, a write that no batch took, drawn from the
// batch stream, draws again on the writes stream: about one in three
// becomes a call of one of them, drawn among those that accept its kind,
// the generated write first, then up to Keys-1 more on other distinct keys
// of the client's, each of a kind the write accepts. The calls the draws
// made are not the whole story: kvAssignWrites forces in a call of every
// write the draws left out, so a run need not hold a write's calls here.
func kvGenerate(c kvConfig, client uint32) []kvGenOp {
	n := c.clients
	if n == 0 {
		n = 1
	}
	r := rand.New(rand.NewPCG(c.seed, kvClientStream+uint64(client)))
	var br *rand.Rand // the batch stream; nil with no Batch
	if c.batch {
		br = rand.New(rand.NewPCG(c.seed, kvBatchStream+uint64(client)))
	}
	var wr *rand.Rand // the writes stream; nil with no write of the store's own
	if len(c.writes) > 0 {
		wr = rand.New(rand.NewPCG(c.seed, kvWritesStream+uint64(client)))
	}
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
		if br != nil && g.kind != opSync && br.IntN(3) == 0 {
			// About one write in three runs as a batch: the generated write
			// first, then the batch's other writes, drawn after the op's
			// three draws and before the next op's.
			g.batch = drawBatch(br, c, client, n, own, g.key)
		} else if wr != nil && g.kind != opSync && wr.IntN(3) == 0 {
			// About one write in three that no batch took runs as a call of
			// one of the store's own writes, drawn among those that accept
			// its kind. None accepts it (they are all PutsOnly or all
			// DeletesOnly, and the draw came out the other kind): the op
			// stays a plain Put or Delete.
			if w := pickWrite(c.writes, g.kind, wr); w != nil {
				g.write = w.Name
				g.batch = drawWrites(wr, c, client, n, own, g.key, w)
			}
		}
		ops = append(ops, g)
	}
	if !wrote {
		// No draw was a Put: operation 0 becomes one, and the batch or write
		// call it may have been goes with it. kvAssignWrites runs after this
		// and gives a write left without a call another operation, if one it
		// accepts is free.
		ops[0] = kvGenOp{kind: opPut, key: first.key, size: first.size}
	}
	if br != nil {
		has := false
		for _, g := range ops {
			if g.batch != nil && g.write == "" {
				has = true
				break
			}
		}
		if !has {
			// At least one batch of two or more keys per client that has a
			// write: the first write becomes one, whether or not it is
			// operation 0 (a Sync can open the list when a later draw was a
			// Put, so the forced Put does not fire). A write call it takes
			// is that write's no more: kvAssignWrites runs after this, and
			// gives a write that no list holds another operation, if one it
			// accepts is free.
			for i, g := range ops {
				if g.kind != opSync {
					ops[i].write = ""
					ops[i].batch = drawBatch(br, c, client, n, own, g.key)
					break
				}
			}
		}
	}
	if c.sync {
		ops = append(ops, kvGenOp{kind: opSync})
	}
	return ops
}

// drawBatch draws the writes a batch holds after its first write, on first:
// 1 to 7 more writes on other distinct keys client owns (three Puts to one
// Delete), each Put of a size its own draw picks, capped at the other keys
// the client owns. It returns nil when the client owns no other key: the
// workload refuses such a client before it runs.
func drawBatch(r *rand.Rand, c kvConfig, client uint32, clients, own int, firstKey uint32) []kvGenOp {
	if own < 2 {
		return nil
	}
	n := 1 + r.IntN(7)
	n = min(n, own-1)
	taken := map[uint32]bool{firstKey: true}
	ops := make([]kvGenOp, 0, n)
	for range n {
		var key uint32
		for {
			key = client + uint32(clients)*uint32(r.IntN(own))
			if !taken[key] {
				break
			}
		}
		taken[key] = true
		w := r.IntN(4)
		g := kvGenOp{kind: opDelete, key: key}
		if w < 3 {
			g.kind = opPut
			g.size = kvMinValue + r.IntN(c.maxValue-kvMinValue+1)
		}
		ops = append(ops, g)
	}
	return ops
}

// callErr is a store call's error recorded for the verdict it gets: when
// crash_faulted answered no at it — no fault that can make a disk or
// network call return an error had been injected, or could be — the error
// is the store's own and fails the test once the recovery check has run and
// found nothing, as a plain go test run's does at once; when it answered
// yes, the error only ends the workload and is logged, because an injected
// fault may have caused it.
type callErr struct {
	msg     string // the failure text, with the directory scrubbed
	faulted bool   // crash_faulted's answer when the error happened
}

// failCallErr is a no-fault store error's one reporting site, as
// reportViolation's rules have one each: the failure a native run gives at
// once, raised here, after the recovery check ran and found nothing
// (RunKV's doc). mangosim shrink -exec keys a failure by its location, so
// every shape reports through this one line.
func failCallErr(t TB, ce callErr, seed uint64) {
	t.Fatalf("crashtest: %s (seed=%d)", ce.msg, seed)
}

// callErrOf records a store call's error msg for the verdict it gets, with
// crash_faulted's answer at it. A kitHost with no answer (a test's bare
// kitHost) reads as faulted: the lenient verdict, which cannot fail a run
// whose error a fault really caused.
func callErrOf(h kitHost, msg string) *callErr {
	f := h.faulted
	if f == nil {
		f = func() bool { return true }
	}
	return &callErr{msg: msg, faulted: f()}
}

// runKV is RunKV on host h.
func runKV(t TB, w KVWorkload, h kitHost) {
	t.Helper()
	c, err := kvConfigOf(w, h.seed)
	if err != nil {
		t.Fatalf("%v", err)
	}
	var m *kvModel
	var ce *callErr // the store call's error that ended the workload, nil when it ran to its end
	crashRecover(t, func(cr *Crash) { m, ce = kvWrite(t, w.Open, h, &c, cr.Dir) },
		func(cr *Crash) { kvRecover(t, w.Open, h, &c, m, ce, cr) }, h.arm, h.end)
}

// kvRun is one write phase's state: the store value in use, the model, and
// what the workload's gaps need. One client runs on the calling goroutine;
// more run on goroutines of their own, and a points goroutine runs the
// maintain passes and the clean reopens between their operations.
type kvRun struct {
	t     TB                            // the test's TB: only the calling goroutine touches it
	h     kitHost                       // the crash scope's calls, crash_faulted and the seed source
	c     *kvConfig                     // the resolved workload, with its sync, maintain and points set
	dir   string                        // the directory under test, scrubbed out of every message
	open  func(string) (KVStore, error) // the workload's Open, for every reopen
	m     *kvModel                      // the model of the calls recorded so far
	s     KVStore                       // the store value in use, replaced by every clean reopen
	dead  bool                          // a reopen's Open failed, or a refusal ended the run: no store value was adopted, the phase is over
	lists [][]kvGenOp                   // the drawn operation lists, when the store has Writes of its own; nil draws a client's list when its goroutine starts
	bnds  []kvBoundary                  // the maintain and reopen points, increasing
	bi    int                           // the next boundary, for the one-client loop

	stop  atomic.Bool // set when the workload ends early: every client stops before its next operation
	ce    *callErr    // the first store call's error that ended the workload
	emu   sync.Mutex  // guards ce, fatal, rdErr and vios: the first error or violation wins
	fatal string      // a refusal recorded off the calling goroutine; kvWrite raises it; "" none
	rdErr string      // the first read error a close reader met, logged once; "" none
	vios  []violation // the wrong reads and the wrong reopen checks, in find order

	mw   *kvProgress // operations completed, for the points goroutine; nil with one client or no points
	gate *kvGate     // the clients park here between operations while a reopen runs; nil with one client
	mmu  sync.Mutex  // holds one maintain pass or one reopen: never two of either at once
}

// kvBoundary is one point between operations: a maintain pass, a clean
// reopen, or both. op is the operations completed when it runs, 1-based
// over the whole workload whatever the Clients; it runs after the op'th
// operation and before the one that follows.
type kvBoundary struct {
	op       int  // the operations completed when it runs
	maintain bool // a maintain pass runs here
	reopen   int  // the clean reopen's number, 1-based; 0 none
}

// kvBoundaries merges the maintain and reopen points into one increasing
// list; at one op a maintain pass runs first, then the reopen. Every shape's
// workload draws its own points and merges them here.
func kvBoundaries(maintainPts, reopenPts []int) []kvBoundary {
	out := make([]kvBoundary, 0, len(maintainPts)+len(reopenPts))
	for _, p := range maintainPts {
		out = append(out, kvBoundary{op: p, maintain: true})
	}
	for i, p := range reopenPts {
		out = append(out, kvBoundary{op: p, reopen: i + 1})
	}
	slices.SortStableFunc(out, func(a, b kvBoundary) int { return cmp.Compare(a.op, b.op) })
	return out
}

// opsOf returns client's operation list: the one kvWrite drew when the
// store has Writes of its own, or a draw here, as the runs without them
// have always made it.
func (r *kvRun) opsOf(client uint32) []kvGenOp {
	if r.lists != nil {
		return r.lists[client]
	}
	return kvGenerate(*r.c, client)
}

// init draws the gap points and builds the multi-client coordination. The
// points come from streams of their own, so the operation lists do not
// change, and are drawn only when the feature they serve is on.
func (r *kvRun) init() {
	if r.c.maintain {
		r.c.maintainPts = kvPoints(r.c.seed, kvMaintainStream, max(2, r.c.ops/kvMaintainEvery), r.c.ops)
	}
	if r.c.reopens > 0 {
		r.c.reopenPts = kvPoints(r.c.seed, kvReopenStream, r.c.reopens, r.c.ops)
	}
	r.bnds = kvBoundaries(r.c.maintainPts, r.c.reopenPts)
	if r.c.clients > 1 {
		r.gate = newGate(r.c.clients)
		if len(r.bnds) > 0 {
			r.mw = newProgress()
		}
	}
}

// end records the first store call's error that ends the workload, with
// crash_faulted's answer at it, sets the clients' stop flag, and returns
// it: the second error finds the first recorded and returns that. It logs
// nothing: kvWrite logs a faulted error from its own goroutine, and a
// no-fault error fails through failCallErr after the recovery check.
func (r *kvRun) end(msg string) *callErr {
	r.emu.Lock()
	defer r.emu.Unlock()
	if r.ce != nil {
		return r.ce
	}
	r.ce = callErrOf(r.h, msg)
	r.stop.Store(true)
	if r.mw != nil {
		r.mw.finish()
	}
	return r.ce
}

// bad records the first wrong read or wrong reopen check: it stops the
// workload, since the store broke a rule and the rest of the run judges
// nothing new. kvWrite reports it, so no goroutine but the caller's
// touches t.
func (r *kvRun) bad(v violation) {
	r.emu.Lock()
	defer r.emu.Unlock()
	if r.ce != nil || len(r.vios) > 0 {
		return
	}
	r.vios = append(r.vios, v)
	r.stop.Store(true)
	if r.mw != nil {
		r.mw.finish()
	}
}

// absorb moves what one Close's readers found into the run: the first read
// error to log, and every wrong read. It runs on the goroutine that closed
// the store, after finish joined the readers.
func (r *kvRun) absorb(rd *kvReads) {
	r.emu.Lock()
	if rd.err != "" && r.rdErr == "" {
		r.rdErr = rd.err
	}
	r.emu.Unlock()
	for _, v := range rd.bad {
		r.bad(v)
	}
}

// refuse records a refusal that fails the test whatever the host answers —
// the reopen returned a KVStore that misses a required func, or whose
// Maintain differs from the first Open's — stops the workload, and marks
// the phase over: no store value is adopted, so nothing closes or reads
// one. reopen runs on the points goroutine with Clients above 1, and FailNow
// there would end only that goroutine and leave the clients running on a
// closed store, so kvWrite raises it on the calling goroutine; with one
// client the same path keeps the refusal to its one reporting site.
func (r *kvRun) refuse(msg string) {
	r.emu.Lock()
	if r.fatal == "" {
		r.fatal = msg
	}
	r.emu.Unlock()
	r.stop.Store(true)
	if r.mw != nil {
		r.mw.finish()
	}
}

// kvWrite opens the store on dir, runs the workload on it, closes it, and
// returns the model of what it did and, when a store call's error ended it
// early, the verdict it gets. It sets c.sync and c.maintain from the store.
// With Sync, the calls still waiting for a Sync when the workload and Close
// are done are left unsynced (history.unsynced).
func kvWrite(t TB, open func(string) (KVStore, error), h kitHost, c *kvConfig, dir string) (m *kvModel, ce *callErr) {
	s, err := openKV(open, dir)
	if err != nil {
		t.Fatalf("crashtest: Open before the workload: %s (seed=%d)", scrub(err, dir), c.seed)
	}
	if f := s.missing(); f != "" {
		t.Fatalf("crashtest: Open returned a KVStore with no %s (seed=%d)", f, c.seed)
	}
	c.writes = s.Writes
	if msg := kvWritesRefused(c.writes); msg != "" {
		t.Fatalf("crashtest: Open returned a KVStore %s (seed=%d)", msg, c.seed)
	}
	c.maintain = s.Maintain != nil
	c.sync = s.Sync != nil
	c.batch = s.Batch != nil
	if f := kvKeysPerClient(c); f != "" {
		if c.batch {
			t.Fatalf("crashtest: Open returned a KVStore with Batch, and %s: raise Keys so every client owns two (seed=%d)", f, c.seed)
		}
		t.Fatalf("crashtest: Open returned a KVStore whose write %q is atomic, and %s: raise Keys so every client owns two (seed=%d)", kvAtomicWrite(c.writes).Name, f, c.seed)
	}
	var lists [][]kvGenOp // the drawn lists, when the store has Writes of its own
	var wcounts []int
	var wnever []string
	if len(c.writes) > 0 {
		n := c.clients
		if n == 0 {
			n = 1
		}
		lists = make([][]kvGenOp, n)
		for client := range lists {
			lists[client] = kvGenerate(*c, uint32(client))
		}
		wcounts, wnever = kvAssignWrites(*c, lists)
	}
	sync := "call"
	if c.sync {
		sync = "Sync"
	}
	line := fmt.Sprintf("crashtest: kv workload gen=%d seed=%d ops=%d keys=%d clients=%d sync=%s", kvGen, c.seed, c.ops, c.keys, c.clients, sync)
	if c.batch {
		line += " batch=atomic"
	}
	if len(c.writes) > 0 {
		line += " writes=" + kvWritesLine(c.writes, wcounts, wnever)
	}
	t.Logf("%s", line)
	m = newKVModel(c.seed, h.mark, c.sync)
	r := &kvRun{t: t, h: h, c: c, dir: dir, open: open, m: m, s: s, lists: lists}
	r.init()
	if c.clients == 1 {
		// One client runs on the calling goroutine, exactly as before
		// Clients existed: the same calls in the same order.
		r.inline()
	} else {
		kvRunClients(r)
	}
	if r.fatal != "" {
		// A refusal recorded off this goroutine (reopen's, with Clients
		// above 1): FailNow there would end only its goroutine, so it is
		// raised here, once the clients are joined and nothing runs on the
		// store.
		t.Fatalf("crashtest: %s (seed=%d)", r.fatal, c.seed)
	}
	if !r.dead {
		rd := r.readers(r.s)
		rd.waitBegun()
		err := r.s.Close()
		rd.closed()
		rd.finish()
		r.absorb(rd)
		if err != nil {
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
	if r.rdErr != "" {
		t.Logf("crashtest: %s", r.rdErr)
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

// inline runs the workload's operation list on the calling goroutine, with
// a maintain pass and a clean reopen between operations at their points.
func (r *kvRun) inline() {
	ops := r.opsOf(0)
	for i, g := range ops {
		if r.stop.Load() {
			return
		}
		if err := kvDo(r.m, r.s, 0, g, nil, nil); err != nil {
			r.end(fmt.Sprintf("op %d of %d (%s) returned an error, so the workload ended there: %s", i+1, len(ops), g, scrub(err, r.dir)))
			return
		}
		for r.bi < len(r.bnds) && r.bnds[r.bi].op <= i+1 {
			b := r.bnds[r.bi]
			r.bi++
			if e := r.at(&b); e != nil {
				return
			}
		}
	}
}

// kvRunClients runs r's clients, one goroutine each, on their own keys,
// plus a points goroutine for the maintain passes and the clean reopens (no
// points: none). A store call's error sets the shared stop flag (in kvDo,
// before the record is updated), so every client sees it before its next
// operation; the first recorded wins. No goroutine but the caller's
// touches t: a panic is left unrecovered, so it crashes the test with its
// stack.
func kvRunClients(r *kvRun) *callErr {
	if r.c.stopHook != nil {
		r.c.stopHook(&r.stop)
	}
	var mu sync.Mutex
	var first *callErr
	var wg sync.WaitGroup
	for i := range r.c.clients {
		wg.Add(1)
		go func(client uint32) {
			defer wg.Done()
			defer r.gate.retire()
			ops := r.opsOf(client)
			for i, g := range ops {
				if r.stop.Load() {
					return
				}
				r.gate.park() // between operations: a clean reopen holds here
				if r.stop.Load() {
					return
				}
				if err := kvDo(r.m, r.s, client, g, &r.stop, r.mw); err != nil {
					e := r.end(fmt.Sprintf("client %d op %d of %d (%s) returned an error, so the workload ended there: %s", client, i+1, len(ops), g, scrub(err, r.dir)))
					mu.Lock()
					if first == nil {
						first = e
					}
					mu.Unlock()
					return
				}
			}
		}(uint32(i))
	}
	if len(r.bnds) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.points()
		}()
	}
	wg.Wait()
	return first
}

// points runs the maintain passes and the clean reopens at their points,
// between the clients' operations, on the goroutine that called it.
func (r *kvRun) points() {
	for i := range r.bnds {
		b := &r.bnds[i]
		r.mw.wait(b.op)
		if r.stop.Load() {
			return
		}
		if e := r.at(b); e != nil {
			return
		}
	}
}

// at runs one boundary: the maintain pass first, then the clean reopen. It
// returns the error that ended the workload, nil when both ran or the
// workload already ended.
func (r *kvRun) at(b *kvBoundary) *callErr {
	if b.maintain {
		if e := r.maintain(b.op); e != nil {
			return e
		}
	}
	if b.reopen > 0 {
		if e := r.reopen(b.reopen, b.op); e != nil {
			return e
		}
	}
	return nil
}

// ended reports whether the workload already ended: a store call's error was
// recorded. end writes r.ce and the points goroutine reads it here, so the
// read takes r.emu: bare, it is a data race with a client's end (go test
// -race, Clients above 1).
func (r *kvRun) ended() bool {
	r.emu.Lock()
	defer r.emu.Unlock()
	return r.ce != nil
}

// maintain runs one maintenance pass on the store. Never two passes at
// once, and none while a reopen runs: both hold r.mmu. It runs on the
// calling goroutine with one client, on the points goroutine with more.
func (r *kvRun) maintain(op int) *callErr {
	r.mmu.Lock()
	defer r.mmu.Unlock()
	if r.ended() || r.dead {
		return nil
	}
	if err := r.s.Maintain(); err != nil {
		return r.end(fmt.Sprintf("maintain at op %d of %d returned an error, so the workload ended there: %s", op, r.c.ops, scrub(err, r.dir)))
	}
	return nil
}

// reopen runs clean reopen n, after op completed operations: with several
// clients, every client stops between operations and no Maintain pass
// runs; then, when the store has Sync, a recorded Sync; the readers the
// workload runs at its Closes; Close; Open on the same directory; and
// every key the workload used is read and checked exactly, no crash having
// happened. An error from this Sync, Close, Open or the check's reads ends
// the workload for the verdict a store call's error gets; a wrong value is
// reported under the rule it breaks; a KVStore that misses a required func
// or whose Maintain differs from the first Open's is a refusal (refuse),
// raised on the calling goroutine.
func (r *kvRun) reopen(n, op int) *callErr {
	r.mmu.Lock()
	defer r.mmu.Unlock()
	if r.ended() || r.dead {
		return nil
	}
	if r.gate != nil {
		r.gate.holdClients()
		defer r.gate.releaseClients()
	}
	if r.c.sync {
		o := r.m.h.sync()
		err := r.s.Sync()
		o.done(err)
		if err != nil {
			return r.end(fmt.Sprintf("Sync before clean reopen %d at op %d of %d: %s", n, op, r.c.ops, scrub(err, r.dir)))
		}
	}
	old := r.s
	rd := r.readers(old)
	rd.waitBegun()
	err := old.Close()
	rd.closed()
	rd.finish()
	r.absorb(rd)
	if err != nil {
		return r.end(fmt.Sprintf("Close before clean reopen %d at op %d of %d: %s", n, op, r.c.ops, scrub(err, r.dir)))
	}
	s, err := openKV(r.open, r.dir)
	if err != nil {
		r.dead = true
		return r.end(fmt.Sprintf("Open after clean reopen %d at op %d of %d: %s", n, op, r.c.ops, scrub(err, r.dir)))
	}
	if f := s.missing(); f != "" {
		r.dead = true
		r.refuse(fmt.Sprintf("the reopen returned a KVStore with no %s", f))
		return nil
	}
	if (s.Maintain != nil) != r.c.maintain {
		r.dead = true
		r.refuse(fmt.Sprintf("the reopen returned a KVStore whose Maintain is %s, the first Open's was %s", maintainName(s.Maintain != nil), maintainName(r.c.maintain)))
		return nil
	}
	if (s.Batch != nil) != r.c.batch {
		r.dead = true
		r.refuse(fmt.Sprintf("the reopen returned a KVStore whose Batch is %s, the first Open's was %s", maintainName(s.Batch != nil), maintainName(r.c.batch)))
		return nil
	}
	if msg := kvWritesDiffer(r.c.writes, s.Writes); msg != "" {
		r.dead = true
		r.refuse("the reopen returned a KVStore " + msg)
		return nil
	}
	r.s = s
	vs, err := r.m.check(cut{note: fmt.Sprintf("after clean reopen %d", n)}, scrubGet(r.dir, s.Get))
	if err != nil {
		// A read error after a clean reopen gets the verdict a store call's
		// error gets (end): under a fault that can fail a call it only ends
		// the workload, and with none it fails after the recovery check, as
		// a native run's does at once.
		return r.end(fmt.Sprintf("Get after clean reopen %d at op %d of %d: %s", n, op, r.c.ops, scrub(err, r.dir)))
	}
	if v, ok := failing(vs); ok {
		r.bad(v)
	}
	return nil
}

// maintainName is whether a store has an optional func, for a refusal message.
func maintainName(has bool) string {
	if has {
		return "set"
	}
	return "nil"
}

// kvDo makes g's store call for client, recorded in m. stop, when not nil,
// is set the moment the call returns an error, before the record is updated:
// the other clients then see it before their next operation. With one
// client stop is nil and nothing changes. mw, when not nil, counts the
// completed operation for the points goroutine.
func kvDo(m *kvModel, s KVStore, client uint32, g kvGenOp, stop *atomic.Bool, mw *kvProgress) error {
	if g.batch != nil || g.write != "" {
		return kvDoCall(m, s, client, g, stop, mw)
	}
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
	if mw != nil {
		mw.step()
	}
	return err
}

// kvRecover opens the store again on what survived, reads back every key
// the workload used, and fails t on the first broken rule, else on a
// vacuous run: no operation acked, or (under mangosim exec) a store that
// wrote nothing, so no crash could be injected; ce is the store call's
// error that ended the workload, nil when it ran to its end. A no-fault
// error fails after all of that found nothing, as a native run's does. A
// run that passed all of that then takes the write-after-recovery step
// (after.go): three puts on new keys before the Close, and a clean reopen
// after it, judged under RuleWritesAfterRecovery.
func kvRecover(t TB, open func(string) (KVStore, error), h kitHost, c *kvConfig, m *kvModel, ce *callErr, cr *Crash) {
	cu := cutOf(cr)
	s, err := openKV(open, cr.Dir)
	if err != nil {
		reportViolation(t, violation{rule: RuleOpensAfterCrash, subject: "Open", detail: scrub(err, cr.Dir) + "; " + cu.String()}, c.seed)
	}
	if f := s.missing(); f != "" {
		t.Fatalf("crashtest: the reopen returned a KVStore with no %s (seed=%d)", f, c.seed)
	}
	if (s.Maintain != nil) != c.maintain {
		t.Fatalf("crashtest: the reopen returned a KVStore whose Maintain is %s, the first Open's was %s (seed=%d)", maintainName(s.Maintain != nil), maintainName(c.maintain), c.seed)
	}
	if (s.Batch != nil) != c.batch {
		t.Fatalf("crashtest: the reopen returned a KVStore whose Batch is %s, the first Open's was %s (seed=%d)", maintainName(s.Batch != nil), maintainName(c.batch), c.seed)
	}
	if msg := kvWritesDiffer(c.writes, s.Writes); msg != "" {
		t.Fatalf("crashtest: the reopen returned a KVStore %s (seed=%d)", msg, c.seed)
	}
	ka := &kvAfter{open: open, dir: cr.Dir, s: s, seed: c.seed, maxValue: c.maxValue} // the write-after-recovery step's side; record keeps the check's reads
	vs, err := m.check(cu, ka.record(scrubGet(cr.Dir, s.Get)))
	if err != nil {
		t.Fatalf("%s; %s (seed=%d)", scrub(err, cr.Dir), cu, c.seed)
	}
	var after *afterRun // the write-after-recovery step, nil when it does not run
	if afterDue(vs, ackedAny(m.h), cr, ce) {
		after = writeAfterRecovery(t, h, ka, cu, cr.Dir, c.seed)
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

// scrubGet wraps get so a read error's text names no directory: the
// RuleReadableAfterCrash violation that carries it is logged and reported
// as check built it, and no path of the caller's passes through. dir "" (a
// Crash with none) returns get as it is: scrub of an empty dir would mangle
// every message.
func scrubGet(dir string, get func(key []byte) ([]byte, bool, error)) func(key []byte) ([]byte, bool, error) {
	if dir == "" {
		return get
	}
	return func(key []byte) ([]byte, bool, error) {
		v, found, err := get(key)
		if err != nil {
			return v, found, errors.New(scrub(err, dir))
		}
		return v, found, nil
	}
}

// kvProgress is the workload's completed-operation count for the points
// goroutine: the clients step it, the points goroutine waits at each
// point, and an ended workload wakes it at once.
type kvProgress struct {
	mu   sync.Mutex // guards done and end
	cond *sync.Cond // broadcast on step and finish; lazily built by newProgress
	done int        // operations completed
	end  bool       // the workload ended: no more operations will complete
}

// newProgress returns a progress at 0, not ended.
func newProgress() *kvProgress {
	p := &kvProgress{}
	p.cond = sync.NewCond(&p.mu)
	return p
}

// step counts one completed operation.
func (p *kvProgress) step() {
	p.mu.Lock()
	p.done++
	p.mu.Unlock()
	p.cond.Broadcast()
}

// finish wakes the waiting goroutine for good: the workload ended.
func (p *kvProgress) finish() {
	p.mu.Lock()
	p.end = true
	p.mu.Unlock()
	p.cond.Broadcast()
}

// wait blocks until n operations completed or the workload ended.
func (p *kvProgress) wait(n int) {
	p.mu.Lock()
	for p.done < n && !p.end {
		p.cond.Wait()
	}
	p.mu.Unlock()
}

// kvGate parks the clients between operations while a clean reopen runs:
// the points goroutine holds it (every client stops between operations and
// no Maintain pass runs), does the reopen, and releases it. A client that
// stops for good retires instead of parking, so a hold never waits for it.
type kvGate struct {
	mu      sync.Mutex    // guards the rest
	cond    *sync.Cond    // broadcast when a client parks, retires or the hold releases; lazily built
	hold    bool          // a reopen asked the clients to stop
	gen     int           // the hold's number: a client parks for one hold only
	parked  int           // clients parked for the current hold
	gone    int           // clients that stopped for good
	clients int           // how many must park or retire before the reopen runs
	rel     chan struct{} // closed when the current hold releases; nil when none is open
}

// newGate returns a gate for clients clients, nothing held.
func newGate(clients int) *kvGate {
	g := &kvGate{clients: clients}
	g.cond = sync.NewCond(&g.mu)
	return g
}

// park blocks between operations while a reopen holds, and returns at once
// when none does. It counts for the hold it parked at, never for a later
// one.
func (g *kvGate) park() {
	g.mu.Lock()
	if !g.hold {
		g.mu.Unlock()
		return
	}
	gen := g.gen
	g.parked++
	g.cond.Broadcast()
	rel := g.rel
	g.mu.Unlock()
	<-rel
	g.mu.Lock()
	if gen == g.gen {
		g.parked--
	}
	g.mu.Unlock()
}

// retire counts a client that stopped for good, so a hold does not wait
// for it.
func (g *kvGate) retire() {
	g.mu.Lock()
	g.gone++
	g.cond.Broadcast()
	g.mu.Unlock()
}

// holdClients stops every client between operations: each is parked at
// this hold or retired. It returns with the clients stopped; the caller
// releases with releaseClients.
func (g *kvGate) holdClients() {
	g.mu.Lock()
	g.hold, g.gen, g.parked = true, g.gen+1, 0
	g.rel = make(chan struct{})
	g.cond.Broadcast()
	for g.parked+g.gone < g.clients {
		g.cond.Wait()
	}
	g.mu.Unlock()
}

// releaseClients lets the parked clients go on.
func (g *kvGate) releaseClients() {
	g.mu.Lock()
	g.hold = false
	close(g.rel)
	g.rel = nil
	g.cond.Broadcast()
	g.mu.Unlock()
}
