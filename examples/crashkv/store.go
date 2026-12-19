// Package crashkv is a log-structured key-value store whose test, TestCrashKV,
// checks with crashtest.RunKV that every acknowledged Put and Delete survives a
// power loss, that a reopen reads only bytes the store wrote, and that a
// removal stays removed.
//
// The store is correct by default. The planted bugs each break one rule:
// MANGOSIM_DEMO_BUG=nosync makes Put return before its fsync, which breaks
// acked-survives; delete-nosync does the same for Delete, which breaks
// no-resurrection; nocrc reads a torn tail as a record and checks no
// checksum, which breaks prefix-consistency; strict-open fails the reopen on a
// torn tail, which breaks opens-after-crash; chunk-split treats a record that
// crosses a multiple of the read chunk as torn, which breaks acked-survives;
// batch-split makes Batch write each op as its own record instead of one
// record for the whole batch, so a crash in the middle of a batch leaves a
// prefix of it readable, which breaks atomic-batch (TestCrashKVBatch);
// import-no-sync makes Import return before its one fsync, so a write of the
// store's own that returned nil is lost by a power loss, which breaks
// acked-survives (a lost delete: no-resurrection) and names the write
// (TestCrashKVWrites).
//
// nocrc and strict-open need MANGOSIM_FS=posix, which tears an unsynced
// append at any instant: the default disk, ext4, writes nothing back in so
// short a run, so there a lost append is gone whole. docs/detection.md counts
// how often mangosim exec caught each bug on seeds 1 to 200; the correct store
// passes every one.
//
// TestCrashKVClients runs the same workload with four clients on a
// group-commit store (OpenGroup): its writers wait on a syncer and a
// notifier, so the order of runnable goroutines matters, and its group-ack
// bug acks a record that was appended after the last fsync, which only some
// orders expose.
package crashkv

import (
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
)

// The record kinds. A record is kind (1 byte), key length (uint32 LE), value
// length (uint32 LE; 0 for a delete), key, value, then the IEEE CRC32 of
// everything before it (uint32 LE). A batch record is kind opBatch (1 byte),
// the number of writes (uint32 LE), then per write its kind (opPut or opDelete,
// 1 byte), the key length (uint32 LE), the value length (uint32 LE; 0 for a
// delete), the key and the value, then the IEEE CRC32 of everything before it
// (uint32 LE): one record holds the whole batch, so a power loss leaves all of
// the batch's writes or none.
const (
	opPut    byte = 1 // a Put: the key holds the value
	opDelete byte = 2 // a Delete: the key is absent
	opBatch  byte = 3 // a Batch: the ops of one atomic batch, in order
)

// Record layout lengths.
const (
	headerLen = 9 // kind, key length and value length; also what comes before each write of a batch record
	crcLen    = 4 // the checksum that ends a record
)

// Bug names one planted bug; the zero value is the correct store.
type Bug string

const (
	BugNone         Bug = ""               // the correct store
	BugNoSync       Bug = "nosync"         // Put returns before the fsync
	BugDeleteNoSync Bug = "delete-nosync"  // Delete returns before the fsync
	BugNoCRC        Bug = "nocrc"          // Open accepts a last record that is shorter than its header says, and checks no checksum
	BugStrictOpen   Bug = "strict-open"    // Open returns an error on a torn last record
	BugChunkSplit   Bug = "chunk-split"    // Open treats a record that crosses a multiple of the read chunk as torn
	BugBatchSplit   Bug = "batch-split"    // Batch writes each op as its own record, so a crash in the middle leaves a prefix readable
	BugImportNoSync Bug = "import-no-sync" // Import returns before its one fsync
	BugGroupAck     Bug = "group-ack"      // the notifier acks up to the last appended record instead of the last synced one; only OpenGroup's store uses it
	BugKeepTornTail Bug = "keep-torn-tail" // Open keeps a torn last record, so later appends land behind it
)

// defaultChunk is the read chunk's default. The chunk matters only under
// chunk-split, where Open treats a record that crosses a multiple of it as
// torn.
const defaultChunk = 1 << 20

// ParseBug parses s: the empty string is BugNone, and the nine bug names are
// the other accepted values.
func ParseBug(s string) (Bug, error) {
	switch Bug(s) {
	case BugNone, BugNoSync, BugDeleteNoSync, BugNoCRC, BugStrictOpen, BugChunkSplit, BugBatchSplit, BugImportNoSync, BugGroupAck, BugKeepTornTail:
		return Bug(s), nil
	}
	return "", fmt.Errorf("crashkv: unknown bug %q: want one of %q, %q, %q, %q, %q, %q, %q, %q, %q, %q", s, BugNone, BugNoSync, BugDeleteNoSync, BugNoCRC, BugStrictOpen, BugChunkSplit, BugBatchSplit, BugImportNoSync, BugGroupAck, BugKeepTornTail)
}

// Store is a key-value store whose records live in the file "log".
type Store struct {
	f       *os.File          // the log, open for appending
	entries map[string][]byte // the last value of each key; an absent key is deleted
	bug     Bug               // the planted bug; BugNone is the correct store
	mu      sync.Mutex        // guards f, entries and the group fields below

	group   bool           // true: Put and Delete wait for the syncer goroutine; false: they fsync themselves
	last    uint64         // sequence of the last appended record; 0 = none
	issued  uint64         // sequence of the last record the syncer fsynced or is fsyncing; 0 = none
	synced  uint64         // sequence of the last record acked as durable; 0 = none
	syncErr error          // the syncer's sticky fsync error; nil = none
	closing bool           // true: Close has asked the goroutines to stop; false: they run
	cond    *sync.Cond     // wakes the syncer and the waiting writers; nil when !group
	acks    chan uint64    // syncer to notifier: the sequence just fsynced; nil when !group
	wg      sync.WaitGroup // the syncer and notifier goroutines; Close waits on it
}

// Open opens the store in dir, creating its log if needed, and replays the
// records in order. It stops at the first record that is short or whose
// checksum is wrong, and the correct store then truncates the file to the end
// of the last good record so a later append follows good bytes. chunk is the
// read chunk; only BugChunkSplit uses it. chunk must be positive for every
// bug; Open refuses 0 and below before it touches dir.
func Open(dir string, bug Bug, chunk int) (*Store, error) {
	name := filepath.Join(dir, "log")
	if chunk <= 0 {
		return nil, fmt.Errorf("crashkv: open %s: read chunk %d is not positive", name, chunk)
	}
	_, statErr := os.Stat(name)
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("crashkv: open %s: %w", name, err)
	}
	s := &Store{f: f, entries: map[string][]byte{}, bug: bug}
	if os.IsNotExist(statErr) { // a new file's name is durable only after a directory fsync
		if err := syncDir(dir); err != nil {
			f.Close()
			return nil, fmt.Errorf("crashkv: open %s: sync dir: %w", name, err)
		}
	}
	data, err := io.ReadAll(f)
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("crashkv: open %s: read: %w", name, err)
	}
	off := 0 // the end of the last good record
	for off < len(data) {
		if data[off] == opBatch {
			ops, n, torn := readBatchRecord(data[off:])
			if torn {
				if bug == BugStrictOpen {
					f.Close()
					return nil, fmt.Errorf("crashkv: torn record at offset %d", off)
				}
				break
			}
			if bug == BugChunkSplit && off/chunk != (off+n-1)/chunk {
				break
			}
			for _, o := range ops {
				s.apply(o)
			}
			off += n
			continue
		}
		r, n, torn := readRecord(data[off:], bug)
		if torn {
			if bug == BugStrictOpen {
				f.Close()
				return nil, fmt.Errorf("crashkv: torn record at offset %d", off)
			}
			break
		}
		if bug == BugChunkSplit && off/chunk != (off+n-1)/chunk {
			break
		}
		if r.kind == opPut {
			s.entries[string(r.key)] = slices.Clone(r.value)
		} else {
			delete(s.entries, string(r.key))
		}
		off += n
	}
	// A torn tail: drop it so a later append follows good bytes. The
	// keep-torn-tail bug leaves it, so the next Open stops at the same torn
	// bytes and never reads what was appended behind them.
	if off < len(data) && bug != BugKeepTornTail {
		if err := f.Truncate(int64(off)); err != nil {
			f.Close()
			return nil, fmt.Errorf("crashkv: open %s: truncate: %w", name, err)
		}
		if err := f.Sync(); err != nil {
			f.Close()
			return nil, fmt.Errorf("crashkv: open %s: sync: %w", name, err)
		}
	}
	return s, nil
}

// OpenGroup opens a group-commit store in dir: like Open(dir, BugNone,
// defaultChunk), but Put and Delete wait for a syncer goroutine that batches
// their fsyncs and a notifier goroutine that acks them. bug is BugNone or
// BugGroupAck; every other bug applies to Open only.
func OpenGroup(dir string, bug Bug) (*Store, error) {
	if bug != BugNone && bug != BugGroupAck {
		return nil, fmt.Errorf("crashkv: OpenGroup: bug %q applies to Open only", bug)
	}
	s, err := Open(dir, BugNone, defaultChunk)
	if err != nil {
		return nil, err
	}
	s.group = true
	s.bug = bug
	s.cond = sync.NewCond(&s.mu)
	s.acks = make(chan uint64)
	s.wg.Add(2)
	go s.syncLoop()
	go s.ackLoop()
	return s, nil
}

// record is one parsed record.
type record struct {
	kind  byte   // opPut or opDelete
	key   []byte // the record's key
	value []byte // the record's value; nil for a delete
}

// Write is one write of a Batch: a Put of Value under Key, or a Delete of Key.
type Write struct {
	Key    []byte // the write's key
	Value  []byte // the value a Put stores; not read for a Delete
	Delete bool   // true removes Key; false stores Value
}

// readRecord parses the record at the start of b. n is its length; torn
// reports that b does not hold a whole record. With BugNoCRC the checksum is
// not checked and a last record with fewer value bytes than its header says
// keeps the bytes that are there.
func readRecord(b []byte, bug Bug) (r record, n int, torn bool) {
	if len(b) < headerLen {
		return record{}, 0, true
	}
	kind := b[0]
	klen := uint64(binary.LittleEndian.Uint32(b[1:5]))
	vlen := uint64(binary.LittleEndian.Uint32(b[5:9]))
	if kind != opPut && kind != opDelete {
		return record{}, 0, true
	}
	if uint64(len(b)) < headerLen+klen {
		return record{}, 0, true
	}
	body := headerLen + klen + vlen
	key := b[headerLen : headerLen+klen]
	if bug == BugNoCRC {
		if uint64(len(b)) < body { // the last value is short: keep the bytes that are there
			return record{kind: kind, key: key, value: b[headerLen+klen:]}, len(b), false
		}
	} else {
		if uint64(len(b)) < body+crcLen {
			return record{}, 0, true
		}
		if crc32.ChecksumIEEE(b[:body]) != binary.LittleEndian.Uint32(b[body:body+crcLen]) {
			return record{}, 0, true
		}
	}
	return record{kind: kind, key: key, value: b[headerLen+klen : body]}, int(body + crcLen), false
}

// readBatchRecord parses the batch record at the start of b: its ops, in
// order, n its length, torn that b does not hold a whole batch record. The
// checksum covers the whole record, so a torn batch record is torn whole:
// recovery applies all of the batch's writes or none, whatever bug is
// planted.
func readBatchRecord(b []byte) (ops []Write, n int, torn bool) {
	if len(b) < 5 || b[0] != opBatch {
		return nil, 0, true
	}
	cnt := binary.LittleEndian.Uint32(b[1:5])
	off := 5
	ops = make([]Write, 0, min(uint64(cnt), uint64(len(b))/headerLen))
	for range cnt {
		if len(b)-off < headerLen {
			return nil, 0, true
		}
		kind := b[off]
		klen := uint64(binary.LittleEndian.Uint32(b[off+1:]))
		vlen := uint64(binary.LittleEndian.Uint32(b[off+5:]))
		off += headerLen
		if (kind != opPut && kind != opDelete) || klen+vlen > uint64(len(b)-off) {
			return nil, 0, true
		}
		ops = append(ops, Write{Key: b[off : off+int(klen)], Value: b[off+int(klen) : off+int(klen+vlen)], Delete: kind == opDelete})
		off += int(klen + vlen)
	}
	if uint64(len(b)) < uint64(off)+crcLen {
		return nil, 0, true
	}
	if crc32.ChecksumIEEE(b[:off]) != binary.LittleEndian.Uint32(b[off:off+crcLen]) {
		return nil, 0, true
	}
	return ops, off + crcLen, false
}

// Put stores value under key. When it returns nil the pair is durable: the
// record is in the log and the log is fsynced, unless BugNoSync planted the
// missing fsync.
func (s *Store) Put(key, value []byte) error {
	if s.group {
		return s.putGroup(key, value)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.append(opPut, key, value); err != nil {
		return fmt.Errorf("crashkv: put %q: %w", key, err)
	}
	s.entries[string(key)] = slices.Clone(value)
	if s.bug == BugNoSync {
		return nil
	}
	if err := s.f.Sync(); err != nil {
		return fmt.Errorf("crashkv: put %q: sync: %w", key, err)
	}
	return nil
}

// Delete removes key. When it returns nil the removal is durable: the record
// is in the log and the log is fsynced, unless BugDeleteNoSync planted the
// missing fsync. A delete of an absent key still appends its record.
func (s *Store) Delete(key []byte) error {
	if s.group {
		return s.deleteGroup(key)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.append(opDelete, key, nil); err != nil {
		return fmt.Errorf("crashkv: delete %q: %w", key, err)
	}
	delete(s.entries, string(key))
	if s.bug == BugDeleteNoSync {
		return nil
	}
	if err := s.f.Sync(); err != nil {
		return fmt.Errorf("crashkv: delete %q: sync: %w", key, err)
	}
	return nil
}

// Batch applies ops as one unit: the batch's writes go to the log in one
// record — one Write, one fsync — so a power loss leaves all of the batch's
// writes or none, whether or not the batch was acked. The ops touch distinct
// keys. A nil error acks the whole batch: every one of its writes is durable
// when Batch returns. With BugBatchSplit each op is its own record instead, durable
// as it is written, so a crash in the middle of a batch leaves the records
// before the cut readable: the batch is split.
func (s *Store) Batch(ops []Write) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bug == BugBatchSplit {
		for _, o := range ops {
			kind, v := opPut, o.Value
			if o.Delete {
				kind, v = opDelete, nil
			}
			if err := s.append(kind, o.Key, v); err != nil {
				return fmt.Errorf("crashkv: batch: %w", err)
			}
			s.apply(o)
			if err := s.f.Sync(); err != nil {
				return fmt.Errorf("crashkv: batch: sync: %w", err)
			}
		}
		return nil
	}
	if _, err := s.f.Write(encodeBatch(ops)); err != nil {
		return fmt.Errorf("crashkv: batch: %w", err)
	}
	if err := s.f.Sync(); err != nil {
		return fmt.Errorf("crashkv: batch: sync: %w", err)
	}
	for _, o := range ops {
		s.apply(o)
	}
	return nil
}

// Import applies ops as a bulk write: each op is its own record, written in
// order, and one fsync at the end makes all of them durable. The call is not
// atomic: after a power loss during an Import the store holds a prefix of
// its ops, each on its own, and the recovery reads it back as a prefix. When
// it returns nil every op is durable, unless BugImportNoSync planted the
// missing fsync. A put of no bytes is still a put: an empty value survives a
// reopen as an empty value, as any Put's does.
func (s *Store) Import(ops []Write) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range ops {
		kind, v := opPut, o.Value
		if o.Delete {
			kind, v = opDelete, nil
		}
		if err := s.append(kind, o.Key, v); err != nil {
			return fmt.Errorf("crashkv: import: %w", err)
		}
		s.apply(o)
	}
	if s.bug == BugImportNoSync {
		return nil
	}
	if err := s.f.Sync(); err != nil {
		return fmt.Errorf("crashkv: import: sync: %w", err)
	}
	return nil
}

// apply applies one write to the entries in memory.
func (s *Store) apply(o Write) {
	if o.Delete {
		delete(s.entries, string(o.Key))
		return
	}
	s.entries[string(o.Key)] = slices.Clone(o.Value)
}

// encodeBatch is the bytes of one batch record holding ops, in order.
func encodeBatch(ops []Write) []byte {
	var buf []byte
	buf = append(buf, opBatch)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(ops)))
	for _, o := range ops {
		kind, v := opPut, o.Value
		if o.Delete {
			kind, v = opDelete, nil
		}
		buf = append(buf, kind)
		buf = binary.LittleEndian.AppendUint32(buf, uint32(len(o.Key)))
		buf = binary.LittleEndian.AppendUint32(buf, uint32(len(v)))
		buf = append(buf, o.Key...)
		buf = append(buf, v...)
	}
	return binary.LittleEndian.AppendUint32(buf, crc32.ChecksumIEEE(buf))
}

// putGroup is Put on a group store: it appends the record, wakes the syncer,
// and waits until the record is durable or the syncer has failed.
func (s *Store) putGroup(key, value []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.append(opPut, key, value); err != nil {
		return fmt.Errorf("crashkv: put %q: %w", key, err)
	}
	s.entries[string(key)] = slices.Clone(value)
	s.last++
	seq := s.last
	s.cond.Broadcast()
	for s.synced < seq && s.syncErr == nil {
		s.cond.Wait()
	}
	if s.syncErr != nil {
		return fmt.Errorf("crashkv: put %q: sync: %w", key, s.syncErr)
	}
	return nil
}

// deleteGroup is Delete on a group store: it appends the record, wakes the
// syncer, and waits until the record is durable or the syncer has failed.
func (s *Store) deleteGroup(key []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.append(opDelete, key, nil); err != nil {
		return fmt.Errorf("crashkv: delete %q: %w", key, err)
	}
	delete(s.entries, string(key))
	s.last++
	seq := s.last
	s.cond.Broadcast()
	for s.synced < seq && s.syncErr == nil {
		s.cond.Wait()
	}
	if s.syncErr != nil {
		return fmt.Errorf("crashkv: delete %q: sync: %w", key, s.syncErr)
	}
	return nil
}

// syncLoop is a group store's syncer goroutine: it fsyncs the log up to the
// last appended record and hands that sequence to the notifier. It closes
// acks and returns once Close has asked it to stop and it has nothing left
// to sync.
func (s *Store) syncLoop() {
	defer s.wg.Done()
	for {
		s.mu.Lock()
		for s.issued == s.last && !s.closing {
			s.cond.Wait()
		}
		if s.issued == s.last && s.closing {
			s.mu.Unlock()
			close(s.acks)
			return
		}
		upto := s.last
		s.issued = upto
		s.mu.Unlock()
		if err := s.f.Sync(); err != nil {
			s.mu.Lock()
			s.syncErr = err
			s.cond.Broadcast()
			s.mu.Unlock()
			continue
		}
		s.acks <- upto
	}
}

// ackLoop is a group store's notifier goroutine: it marks the sequences the
// syncer fsynced as durable and wakes the writers waiting on them. With
// BugGroupAck it marks the last appended sequence instead.
func (s *Store) ackLoop() {
	defer s.wg.Done()
	for upto := range s.acks {
		s.mu.Lock()
		if s.bug == BugGroupAck {
			upto = s.last
		}
		s.synced = max(s.synced, upto)
		s.cond.Broadcast()
		s.mu.Unlock()
	}
}

// Get returns a copy of key's value, and found is false when the store does
// not hold key.
func (s *Store) Get(key []byte) (value []byte, found bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.entries[string(key)]
	if !ok {
		return nil, false, nil
	}
	return slices.Clone(v), true, nil
}

// Close stops a group store's goroutines, then closes the log.
func (s *Store) Close() error {
	if s.group {
		s.mu.Lock()
		s.closing = true
		s.cond.Broadcast()
		s.mu.Unlock()
		s.wg.Wait()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.f.Close(); err != nil {
		return fmt.Errorf("crashkv: close: %w", err)
	}
	return nil
}

// append writes one record to the log in one Write call.
func (s *Store) append(kind byte, key, value []byte) error {
	buf := make([]byte, 0, headerLen+len(key)+len(value)+crcLen)
	buf = append(buf, kind)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(key)))
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(value)))
	buf = append(buf, key...)
	buf = append(buf, value...)
	buf = binary.LittleEndian.AppendUint32(buf, crc32.ChecksumIEEE(buf))
	_, err := s.f.Write(buf)
	return err
}

// syncDir fsyncs the directory dir.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
