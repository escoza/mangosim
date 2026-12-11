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
	h    *history          // every call, with the marks; h.mu guards keys and order too
	seed uint64            // the workload seed, in every value's header
	keys map[uint32]*kvKey // by key index; lookup only, never ranged
	used []*kvKey          // the keys in first-use order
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

// check reads every key the workload used through get, in key order, and
// returns the violations of what it holds against the model at cut c,
// sorted. A get error stops the check and is returned.
func (m *kvModel) check(c cut, get func(key []byte) ([]byte, bool, error)) ([]violation, error) {
	m.h.mu.Lock()
	defer m.h.mu.Unlock()
	keys := slices.Clone(m.used)
	slices.SortFunc(keys, func(a, b *kvKey) int { return cmp.Compare(a.index, b.index) })
	var vs []violation
	for _, k := range keys {
		v, found, err := get(k.name)
		if err != nil {
			return nil, fmt.Errorf("crashtest: Get(%s) after recovery: %w", k.name, err)
		}
		if bad, ok := m.checkKey(c, k, v, found); !ok {
			vs = append(vs, bad)
		}
	}
	sortViolations(vs)
	return vs, nil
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

// String names o for a message: kind, version and marks.
func (o *op) String() string {
	s := "delete"
	if o.kind == opPut {
		s = "put version " + strconv.FormatUint(uint64(o.version), 10)
	}
	s += " (began after candidate " + strconv.FormatInt(o.before, 10)
	if o.ack != noAck {
		s += ", acked at " + strconv.FormatInt(o.ack, 10)
	}
	return s + ")"
}

// String names the cut for a message.
func (c cut) String() string {
	if !c.crashed {
		return "no crash"
	}
	return "crash after candidate " + strconv.FormatInt(c.k, 10)
}
