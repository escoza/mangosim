package crashtest

import (
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"math/rand/v2"
	"slices"
	"strconv"
)

// The KV model: per key, the puts and deletes the workload made, and the
// check of what the reopened store holds against them.
//
// Each key is written by one client, one call at a time, so its calls form
// one sequence and the check does not depend on how clients interleave.
// For a crash after candidate k the store may hold, per key, the state
// after the last acked call or after any started call that follows it
// (the window); with no crash the window is the calls after the last one
// that returned nil, so the check is exact.

// kvGen is the value format and generator version, in every value's header.
const kvGen = 1

// Value layout: kvMagic, gen (1 byte), then little-endian seed (8), client
// (4), key (4), version (4) and total length (4), a body, and the IEEE
// CRC32 of everything before it (4).
const (
	kvMagic      = "ckv:"                               // the first bytes of every value
	kvHeaderLen  = len(kvMagic) + 1 + 8 + 4 + 4 + 4 + 4 // bytes before the body
	kvMinValue   = kvHeaderLen + 4                      // a value with an empty body
	kvBodyStream = 0x6b76626f6479                       // "kvbody": the PCG stream of a value's body, salted by its id
)

// valueID is what a value's header says about it.
type valueID struct {
	gen     uint8  // kvGen of the run that wrote it
	seed    uint64 // the workload seed
	client  uint32 // the client that wrote it
	key     uint32 // the key index it was written to
	version uint32 // 1 + the puts on that key before it
}

// encodeValue returns the value of id: size bytes (at least kvMinValue),
// with a body that is a pure function of id.
func encodeValue(id valueID, size int) []byte {
	size = max(size, kvMinValue)
	b := make([]byte, size)
	copy(b, kvMagic)
	b[len(kvMagic)] = id.gen
	n := len(kvMagic) + 1
	binary.LittleEndian.PutUint64(b[n:], id.seed)
	binary.LittleEndian.PutUint32(b[n+8:], id.client)
	binary.LittleEndian.PutUint32(b[n+12:], id.key)
	binary.LittleEndian.PutUint32(b[n+16:], id.version)
	binary.LittleEndian.PutUint32(b[n+20:], uint32(size))
	r := rand.New(rand.NewPCG(id.seed^kvBodyStream, uint64(id.client)<<32|uint64(id.key)^uint64(id.version)<<16))
	for i := kvHeaderLen; i < size-4; i++ {
		b[i] = byte(r.Uint32())
	}
	binary.LittleEndian.PutUint32(b[size-4:], crc32.ChecksumIEEE(b[:size-4]))
	return b
}

// decodeValue reads the header of b, after checking its magic, its length
// and its checksum: an error means b is not a whole value of any run.
func decodeValue(b []byte) (valueID, error) {
	switch {
	case len(b) < kvMinValue:
		return valueID{}, fmt.Errorf("%d bytes, shorter than any value", len(b))
	case string(b[:len(kvMagic)]) != kvMagic:
		return valueID{}, errors.New("no value header")
	}
	n := len(kvMagic) + 1
	if l := binary.LittleEndian.Uint32(b[n+20:]); uint64(l) != uint64(len(b)) {
		return valueID{}, fmt.Errorf("%d bytes, its header says %d", len(b), l)
	}
	if binary.LittleEndian.Uint32(b[len(b)-4:]) != crc32.ChecksumIEEE(b[:len(b)-4]) {
		return valueID{}, errors.New("checksum mismatch")
	}
	return valueID{
		gen:     b[len(kvMagic)],
		seed:    binary.LittleEndian.Uint64(b[n:]),
		client:  binary.LittleEndian.Uint32(b[n+8:]),
		key:     binary.LittleEndian.Uint32(b[n+12:]),
		version: binary.LittleEndian.Uint32(b[n+16:]),
	}, nil
}

// kvKeyName is the store key of key index i.
func kvKeyName(i uint32) []byte {
	return fmt.Appendf(nil, "k%06d", i)
}

// kvKey is one key's calls.
type kvKey struct {
	index  uint32 // the key index
	client uint32 // the one client that writes it
	name   []byte // kvKeyName(index)
	ops    []*op  // its puts and deletes, in call order
	puts   uint32 // puts recorded so far: the last put's version
}

// kvModel is the KV reference model of one workload.
type kvModel struct {
	h       *history          // every call, with the marks; h.mu guards keys and order too
	seed    uint64            // the workload seed, in every value's header
	keys    map[uint32]*kvKey // by key index; lookup only, never ranged
	used    []*kvKey          // the keys in first-use order
	batches []*kvBatch        // the Batch calls, in call order; nil with no Batch
}

// kvBatch is one recorded call that holds several writes: a Batch call, or
// a call of one of the store's own writes. The writes it made, per key,
// with each write's op and its index in the key's call list. All its ops
// share the call's before mark and are acked by one event
// (history.doneBatch).
type kvBatch struct {
	client uint32   // the client that made the call
	n      int      // a Batch call's number in its client's order, 1-based
	write  string   // the write whose call this is, named in every failure about it; "" a Batch call
	atomic bool     // the call's write promises all-or-none, so the batch rule judges it; always true for a Batch call
	keys   []uint32 // the keys it wrote, in op order; distinct, the call's contract's
	idx    []int    // each key's op's index in that key's call list, in op order
	ops    []*op    // the call's ops, in op order
}

// kvBatchOp is one write of a batch the model records: a put of size bytes,
// or a delete when kind is opDelete.
type kvBatchOp struct {
	kind opKind // opPut or opDelete; a batch holds no Sync
	key  uint32 // the key index the write goes to
	size int    // opPut: the value's length; 0 for a delete
}

// newKVModel returns an empty model of a workload with seed whose store
// calls read marks from mark; atSync: durability is at Sync.
func newKVModel(seed uint64, mark func() int64, atSync bool) *kvModel {
	return &kvModel{h: newHistory(mark, atSync), seed: seed, keys: map[uint32]*kvKey{}}
}

// keyLocked returns key's record, made on first use; h.mu is held. A key
// written by two clients is a workload bug.
func (m *kvModel) keyLocked(client, key uint32) *kvKey {
	k := m.keys[key]
	if k == nil {
		k = &kvKey{index: key, client: client, name: kvKeyName(key)}
		m.keys[key] = k
		m.used = append(m.used, k)
	}
	if k.client != client {
		panic("crashtest: key " + strconv.FormatUint(uint64(key), 10) + " written by two clients")
	}
	return k
}

// put records a Put of key by client that is about to be made, and returns
// it with the value to put (size bytes, at least kvMinValue).
func (m *kvModel) put(client, key uint32, size int) (*op, []byte) {
	m.h.mu.Lock()
	defer m.h.mu.Unlock()
	k := m.keyLocked(client, key)
	k.puts++
	v := encodeValue(valueID{gen: kvGen, seed: m.seed, client: client, key: key, version: k.puts}, size)
	o := m.h.beginLocked(opPut)
	o.key, o.version = key, k.puts
	k.ops = append(k.ops, o)
	return o, v
}

// del records a Delete of key by client that is about to be made.
func (m *kvModel) del(client, key uint32) *op {
	m.h.mu.Lock()
	defer m.h.mu.Unlock()
	k := m.keyLocked(client, key)
	o := m.h.beginLocked(opDelete)
	o.key = key
	k.ops = append(k.ops, o)
	return o
}

// batch records the writes of one Batch call by client that is about to be
// made: one op per key, all at the batch's one before mark, and returns the
// batch's record with the op list to hand to the store, in ops' order. All
// the ops are acked by one event: the caller ends the batch with
// history.doneBatch, never with done per op. It panics on an op that is not
// a put or a delete, or on two ops on one key: the Batch contract's ops
// touch distinct keys.
func (m *kvModel) batch(client uint32, ops []kvBatchOp) (*kvBatch, []KVOp) {
	return m.batchCall(client, ops, "", true)
}

// batchCall is batch for a call of one of the store's own writes too: write
// is the write's name ("" a Batch call), kept on every op the call makes, so
// every failure about one names it, and atomic says the call's write
// promises all-or-none, so the batch rule judges it. A Batch call is always
// atomic.
func (m *kvModel) batchCall(client uint32, ops []kvBatchOp, write string, atomic bool) (*kvBatch, []KVOp) {
	m.h.mu.Lock()
	defer m.h.mu.Unlock()
	before := m.h.mark()
	b := &kvBatch{client: client, n: 1, write: write, atomic: atomic || write == ""}
	for _, pb := range m.batches {
		if pb.client == client && pb.write == "" {
			b.n++
		}
	}
	kvs := make([]KVOp, 0, len(ops))
	seen := map[uint32]bool{}
	for i, bo := range ops {
		k := m.keyLocked(client, bo.key)
		if seen[bo.key] {
			panic("crashtest: batch op " + strconv.Itoa(i) + " repeats key " + strconv.FormatUint(uint64(bo.key), 10))
		}
		seen[bo.key] = true
		var o *op
		switch bo.kind {
		case opPut:
			k.puts++
			o = m.h.beginAtLocked(opPut, before)
			o.key, o.version = bo.key, k.puts
			kvs = append(kvs, KVOp{Key: k.name, Value: encodeValue(valueID{gen: kvGen, seed: m.seed, client: client, key: bo.key, version: k.puts}, bo.size)})
		case opDelete:
			o = m.h.beginAtLocked(opDelete, before)
			o.key = bo.key
			kvs = append(kvs, KVOp{Key: k.name, Delete: true})
		default:
			panic("crashtest: batch op " + strconv.Itoa(i) + " is not a put or a delete")
		}
		o.write = write
		k.ops = append(k.ops, o)
		b.ops = append(b.ops, o)
		b.keys = append(b.keys, bo.key)
		b.idx = append(b.idx, len(k.ops)-1)
	}
	m.batches = append(m.batches, b)
	return b, kvs
}

// check reads every key the workload used through get, in key order, and
// returns the violations of what it holds against the model at cut c,
// sorted. A get error at a crashed cut is one RuleReadableAfterCrash
// violation of its key and the check goes on to the next key, so a report
// also lists the lost and torn keys; with no crash it stops the check and
// is returned, for the caller to fail as itself: there the error is the
// glue or the store's ordinary behaviour, not a crash defect.
func (m *kvModel) check(c cut, get func(key []byte) ([]byte, bool, error)) ([]violation, error) {
	m.h.mu.Lock()
	defer m.h.mu.Unlock()
	keys := slices.Clone(m.used)
	slices.SortFunc(keys, func(a, b *kvKey) int { return cmp.Compare(a.index, b.index) })
	var vs []violation
	var reads map[uint32]batchRead // what the check read, per key index; nil with no batch to judge
	var badKeys map[uint32]bool    // the keys whose read broke another rule at this cut
	if len(m.batches) > 0 {
		reads = make(map[uint32]batchRead, len(keys))
		badKeys = make(map[uint32]bool)
	}
	for _, k := range keys {
		v, found, err := get(k.name)
		if err != nil {
			if !c.crashed {
				return nil, fmt.Errorf("crashtest: Get(%s) after recovery: %w", k.name, err)
			}
			vs = append(vs, violation{rule: RuleReadableAfterCrash, subject: "key " + string(k.name), detail: err.Error() + "; " + c.String()})
			if reads != nil {
				reads[k.index] = batchRead{err: true}
			}
			continue
		}
		if bad, ok := m.checkKey(c, k, v, found); !ok {
			vs = append(vs, bad)
			if badKeys != nil {
				badKeys[k.index] = true
			}
		}
		if reads != nil {
			// A copy: the batch rule decodes v after the last read, and the
			// store may reuse its buffer at the next Get (KVStore.Get).
			reads[k.index] = batchRead{v: slices.Clone(v), found: found}
		}
	}
	if reads != nil {
		vs = append(vs, m.checkBatchesLocked(c, reads, badKeys)...)
	}
	sortViolations(vs)
	return vs, nil
}

// batchRead is one key's read at a check, for the batch rule.
type batchRead struct {
	v     []byte // what the key held, the check's own copy; nil when absent
	found bool   // the key held a value
	err   bool   // the read returned an error: the key could not be read
}

// How batchPos classifies one key of a batch.
const (
	batchIn   = iota // the store holds exactly the batch's write on the key
	batchOut         // every state that explains the read is before the batch's write on it
	batchNone        // a later call covered the batch's write, or several states explain the read
)

// batchPos classifies what key k holds (v, or absent when !found) at cut c
// against the batch's op at index i of k.ops. P is the set of positions
// whose state is what was read — for a value, the position of the put with
// that version; for an absent key, every delete position, and before the
// first call when no call on the key is acked — holding only started
// positions from the last acked one on. The key is in when P is exactly
// {i}, out when every position in P is before i (an empty P too: nothing in
// the window explains the read), and neither when a later call on the key
// covered the batch's write or when several states explain the read. A key
// whose read broke another rule is judged by that rule, never here.
func batchPos(c cut, k *kvKey, i int, v []byte, found bool) int {
	last := -1 // the index in k.ops of the last acked call; -1: none
	for j, o := range k.ops {
		if c.acked(o) {
			last = j
		}
	}
	window := func(j int) bool { return j >= last && c.started(k.ops[j]) }
	if !found {
		n, at, before := 0, false, true // delete positions in the window; whether one is i; whether all are before i
		for j, o := range k.ops {
			if o.kind != opDelete || !window(j) {
				continue
			}
			n++
			at = at || j == i
			if j >= i {
				before = false
			}
		}
		switch {
		case n == 1 && at && last >= 0:
			// P is exactly {i}: the one delete position in the window is the
			// batch's, and no call is unacked-before-the-batch to add the
			// position before the first call.
			return batchIn
		case before:
			// Every delete position in the window is before i, and the
			// position before the first call, when it is in P, is before i
			// too: the key holds what it held before the batch. An empty P
			// (nothing in the window explains the read) is out too.
			return batchOut
		}
		return batchNone
	}
	id, err := decodeValue(v)
	if err != nil {
		return batchNone // torn or foreign bytes: prefix-consistency judged the key
	}
	p := slices.IndexFunc(k.ops, func(o *op) bool { return o.kind == opPut && o.version == id.version })
	if p < 0 || !window(p) {
		// P is empty: another rule has judged the key already, or the key
		// holds what it held before the batch.
		return batchOut
	}
	switch {
	case p == i:
		return batchIn // P is exactly {i}: one put per version
	case p < i:
		return batchOut // every position in P is before i: an older value stands
	}
	return batchNone // a later put covered the batch's write
}

// checkBatchesLocked judges every recorded batch at cut c with the reads
// the check made; h.mu is held. A batch with a key that broke another rule
// at this cut, or that could not be read, is not judged. A call of a write
// that is not atomic is judged per key only, never here. The call breaks
// RuleAtomicBatch when one of its keys is in and another is out: the store
// kept part of the call and lost the rest. No order is claimed between
// calls or between keys: a store that keeps a later write and loses an
// earlier unacked call breaks no rule here.
func (m *kvModel) checkBatchesLocked(c cut, reads map[uint32]batchRead, badKeys map[uint32]bool) []violation {
	var vs []violation
	for _, b := range m.batches {
		if !b.atomic {
			continue
		}
		subject := fmt.Sprintf("batch %d of client %d", b.n, b.client)
		inWhat, outWhat := "holds the batch's write", "holds what it held before the batch"
		if b.write != "" {
			subject = fmt.Sprintf("write %q of client %d", b.write, b.client)
			inWhat, outWhat = "holds the write's op", "holds what it held before the call"
		}
		var inKey, outKey uint32
		hasIn, hasOut, skip := false, false, false
		for j, key := range b.keys {
			rd, ok := reads[key]
			if !ok || rd.err || badKeys[key] {
				skip = true
				break
			}
			switch batchPos(c, m.keys[key], b.idx[j], rd.v, rd.found) {
			case batchIn:
				if !hasIn {
					hasIn, inKey = true, key
				}
			case batchOut:
				if !hasOut {
					hasOut, outKey = true, key
				}
			}
			if hasIn && hasOut {
				break
			}
		}
		if skip || !hasIn || !hasOut {
			continue
		}
		vs = append(vs, violation{
			rule:    RuleAtomicBatch,
			subject: subject,
			detail:  fmt.Sprintf("key %s %s, key %s %s; %s", kvKeyName(inKey), inWhat, kvKeyName(outKey), outWhat, c.String()),
		})
	}
	return vs
}

// checkKey judges what key k holds (v, or absent when !found) at cut c;
// ok is false with the violation when it breaks a rule.
func (m *kvModel) checkKey(c cut, k *kvKey, v []byte, found bool) (violation, bool) {
	last := -1 // the index in k.ops of the last acked call; -1: none
	for i, o := range k.ops {
		if c.acked(o) {
			last = i
		}
	}
	bad := func(rule, format string, args ...any) (violation, bool) {
		return violation{rule: rule, subject: "key " + string(k.name), detail: fmt.Sprintf(format, args...) + "; " + c.String()}, false
	}
	if !found {
		if last < 0 || k.ops[last].kind == opDelete {
			return violation{}, true
		}
		for _, o := range k.ops[last+1:] {
			if o.kind == opDelete && c.started(o) {
				return violation{}, true
			}
		}
		return bad(RuleAckedSurvives, "absent, want %s", k.ops[last])
	}
	id, err := decodeValue(v)
	if err != nil {
		return bad(RulePrefixConsistency, "holds bytes no put wrote (%v)", err)
	}
	if id.gen != kvGen || id.seed != m.seed || id.client != k.client || id.key != k.index {
		return bad(RulePrefixConsistency, "holds a value of another key or run (gen %d, seed %d, client %d, key %d)", id.gen, id.seed, id.client, id.key)
	}
	i := slices.IndexFunc(k.ops, func(o *op) bool { return o.kind == opPut && o.version == id.version })
	switch {
	case i < 0:
		return bad(RulePrefixConsistency, "holds version %d, which no put wrote", id.version)
	case !c.started(k.ops[i]):
		return bad(RulePrefixConsistency, "holds the value of %s, which had not started", k.ops[i])
	case i >= last:
		return violation{}, true // the acked value, or a started call after it
	case k.ops[last].kind == opPut:
		return bad(RuleAckedSurvives, "holds the older value of %s, want %s", k.ops[i], k.ops[last])
	}
	return bad(RuleNoResurrection, "holds the value of %s, removed by %s", k.ops[i], k.ops[last])
}

// String names o for a message: kind, version, the write of KVStore.Writes
// that made it, and the marks. An op made by Put, Delete or Batch names
// none, so every failure about one keeps its text byte for byte.
func (o *op) String() string {
	s := "delete"
	if o.kind == opPut {
		s = "put version " + strconv.FormatUint(uint64(o.version), 10)
	}
	if o.write != "" {
		s += " by " + strconv.Quote(o.write)
	}
	s += " (began after candidate " + strconv.FormatInt(o.before, 10)
	if o.ack != noAck {
		s += ", acked at " + strconv.FormatInt(o.ack, 10)
	}
	return s + ")"
}

// String names the cut for a message.
func (c cut) String() string {
	if c.crashed {
		return "crash after candidate " + strconv.FormatInt(c.k, 10)
	}
	if c.note != "" {
		return c.note
	}
	return "no crash"
}

// checkOne judges what key k holds (v, found) at cut c: the check of one
// key, for a read outside the recovery check. The workload's clients lock
// the history only while they record a call.
func (m *kvModel) checkOne(c cut, k *kvKey, v []byte, found bool) (violation, bool) {
	m.h.mu.Lock()
	defer m.h.mu.Unlock()
	return m.checkKey(c, k, v, found)
}

// usedKeys returns the keys the workload used, in first-use order.
func (m *kvModel) usedKeys() []*kvKey {
	m.h.mu.Lock()
	defer m.h.mu.Unlock()
	return slices.Clone(m.used)
}
