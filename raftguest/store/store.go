// Package store is a small file-backed raft.LogStore + raft.StableStore.
//
// raft-boltdb (bbolt: mmap, flock) and raft-wal (bbolt metadb, etcd flock)
// do not compile for wasip1, so this in-repo store stands in. It is one
// append-only file of CRC-framed records (log batches, range deletes, stable
// key sets), replayed on open; the first bad or short record ends the valid
// prefix and the file is truncated there. When the file grows it is rewritten
// with the live state via tmp file + fsync + rename + directory fsync.
//
// Fail-stop: after a failed record write, fsync or post-rename directory
// fsync the store is poisoned. Every later StoreLogs, DeleteRange and Set
// returns ErrFailStop (wrapping the first error) and writes nothing, until
// the node restarts and Open replays the file; a failed record is cut from the file first, so the
// replay does not serve it — save the one case cut's doc lists under "Not covered": the cut's
// truncate and zero-fill both fail, a later Open replays the record, and a power loss can drop it.
// Without this, a record written after a failed fsync could be made durable by a later fsync while
// the failed record's pages were dropped (Linux "fsyncgate": the failed writeback is marked clean,
// on ext4, XFS and btrfs), and replay, which stops at the first bad record, would discard every
// acknowledged record after the hole. etcd's WAL and PostgreSQL (since its fsyncgate fix) stop the
// same way. The error goes to hashicorp/raft like any store error: a leader steps
// down on a failed StoreLogs, a follower rejects the AppendEntries, and a
// failed term update panics raft, which crashes the node. Reads keep serving
// the in-memory state, which never holds a record whose own write or fsync
// failed: those are rolled back before the error returns. A record whose
// compaction failed before the rename is served: it was already durable in
// the WAL when the rewrite began, so it stays in memory and reads serve it
// although the call returned an error, and the store stays usable (the next
// write retries the compaction). After the failed post-rename directory
// fsync the store is poisoned, but its record too is served from memory
// until the restart replays it.
//
// Options plant durability bugs for calibration.
package store

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/hashicorp/raft"
)

// ErrFailStop is returned (wrapping the first write or fsync error) by every
// mutating call after the store has failed once; see the package comment.
var ErrFailStop = errors.New("store: fail-stop after a failed write or fsync, restart to recover")

type Options struct {
	NoSync       bool                 // BUG: log appends/deletes are acknowledged without fsync
	NoSyncStable bool                 // BUG: term/vote updates are acknowledged without fsync
	NoDirSync    bool                 // BUG: no directory fsync after create/rename
	CompactAt    int64                // WAL size in bytes that triggers compaction; 0 = 256 KiB
	Logf         func(string, ...any) // log sink for store events; nil = none
	// OnAppend, if set, is called for every entry stored (not on replay).
	OnAppend func(*raft.Log)
}

const (
	recLogs   = 1
	recDelete = 2
	recSet    = 3
)

var crcTab = crc32.MakeTable(crc32.Castagnoli)

type Store struct {
	mu        sync.Mutex           // guards the other fields
	dir       string               // directory holding the WAL
	fs        fsys                 // file system the WAL is on; osFS outside tests
	f         walFile              // open WAL file
	size      int64                // current WAL size, bytes
	logs      map[uint64]*raft.Log // raft log entries by index
	first     uint64               // index of the first stored log entry; 0 = empty
	last      uint64               // index of the last stored log entry; 0 = empty
	kv        map[string][]byte    // stable store (term, vote) key-value pairs
	opt       Options              // options, with defaults filled in
	failed    error                // sticky ErrFailStop after a write/fsync error; nil = healthy
	Recovered string               // summary of the last open
}

// Open opens the store in dir, creating it if needed, and replays the WAL.
// Before it serves any replayed record it fsyncs the WAL file and then every
// directory from dir up to the root, whether or not they already existed. A
// name or a record that an earlier process created can still be only in the
// page cache, dirty, because the process stopped before its fsync ran (or a
// directory fsync failed: a failed directory fsync leaves the journal as it
// was), and a power loss would drop it after the store had served it.
// These fsyncs make such data durable; they do not make durable a record
// whose own fsync failed, because Linux marks that writeback clean and
// persists none of its bytes on a retry (only the size, as zeros). A failed append therefore cuts its
// record from the WAL (see cut), so replay never serves it. If this WAL
// fsync itself fails, Open tries to re-dirty the tail before returning the
// error (it writes the bytes it read back, so the next Open's fsync
// persists them): under Linux the failed writeback is clean, and the next
// Open would otherwise replay it without making it durable. Not covered:
// if that re-dirty write fails too, or if a failed append's truncate and
// zero-fill writes both fail (see cut), a later Open replays the record,
// and a power loss can drop it.
func Open(dir string, opt Options) (*Store, error) { return open(osFS{}, dir, opt) }

// open is Open on the file system fs.
func open(fs fsys, dir string, opt Options) (*Store, error) {
	if opt.CompactAt == 0 {
		opt.CompactAt = 256 << 10
	}
	if err := fs.MkdirAll(dir); err != nil {
		return nil, err
	}
	s := &Store{dir: dir, fs: fs, logs: map[uint64]*raft.Log{}, kv: map[string][]byte{}, opt: opt}
	f, err := fs.OpenFile(filepath.Join(dir, "wal"), os.O_RDWR|os.O_CREATE)
	if err != nil {
		return nil, err
	}
	s.f = f
	b, err := io.ReadAll(f)
	if err != nil {
		f.Close()
		return nil, err
	}
	if !opt.NoSync {
		if err := f.Sync(); err != nil {
			// Linux (fsyncgate) marks the failed writeback clean, so the
			// dirty tail this fsync was persisting stays readable in the
			// page cache while no later fsync writes it: the next Open
			// would replay it without making it durable, and a power loss
			// would drop it after it had been served. Re-dirty the bytes
			// instead of truncating back to the last durable offset: that
			// offset is not observable through the file API, while a
			// rewrite of the bytes just read makes the whole cached tail
			// persistable again (already-durable bytes are rewritten
			// unchanged; under posix the tail is still dirty and the
			// rewrite changes nothing).
			if _, werr := f.WriteAt(b, 0); werr != nil && opt.Logf != nil {
				opt.Logf("store: re-dirty of the WAL after a failed open fsync: %v", werr)
			}
			f.Close()
			return nil, fmt.Errorf("store: fsync of the WAL on open: %w", err)
		}
	}
	if !opt.NoDirSync {
		if err := syncDirs(fs, dir); err != nil {
			f.Close()
			return nil, err
		}
	}
	off, n := 0, 0
	for {
		if len(b)-off < 8 {
			break
		}
		l := int(binary.LittleEndian.Uint32(b[off:]))
		c := binary.LittleEndian.Uint32(b[off+4:])
		if l == 0 || len(b)-off-8 < l || crc32.Checksum(b[off+8:off+8+l], crcTab) != c {
			break
		}
		if err := s.apply(b[off+8 : off+8+l]); err != nil {
			break
		}
		off += 8 + l
		n++
	}
	s.Recovered = fmt.Sprintf("records=%d bytes=%d discarded=%d first=%d last=%d", n, off, len(b)-off, s.first, s.last)
	if off != len(b) {
		if err := f.Truncate(int64(off)); err != nil {
			f.Close()
			return nil, err
		}
		if err := f.Sync(); err != nil {
			f.Close()
			return nil, err
		}
	}
	s.size = int64(off)
	return s, nil
}

// syncDirs fsyncs dir and then each of its ancestors up to the root, so the
// WAL's name in dir and the name of every directory on the path are durable.
// A relative dir stops at "." (filepath.Dir(".") == "."), so "/" is never
// synced for one.
func syncDirs(fs fsys, dir string) error {
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		if err := fs.SyncDir(d); err != nil {
			return fmt.Errorf("store: fsync of directory %s: %w", d, err)
		}
		if filepath.Dir(d) == d {
			return nil
		}
	}
}

// fsys is the file system the store runs on: the os package outside tests,
// the sim's disk model (disk) in the crash tests.
type fsys interface {
	MkdirAll(dir string) error
	OpenFile(path string, flag int) (walFile, error)
	Rename(from, to string) error
	Remove(path string) error
	SyncDir(dir string) error
}

// walFile is an open WAL file; *os.File implements it.
type walFile interface {
	io.Reader
	io.ReaderAt
	io.WriterAt
	Sync() error
	Truncate(size int64) error
	Close() error
}

// osFS is fsys on the os package.
type osFS struct{}

func (osFS) MkdirAll(dir string) error    { return os.MkdirAll(dir, 0o755) }
func (osFS) Rename(from, to string) error { return os.Rename(from, to) }
func (osFS) Remove(path string) error     { return os.Remove(path) }

func (osFS) OpenFile(path string, flag int) (walFile, error) {
	return os.OpenFile(path, flag, 0o644)
}

func (osFS) SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (s *Store) Close() error { return s.f.Close() }

// ---- record encoding ----

func putU32(b []byte, v uint32) []byte { return binary.LittleEndian.AppendUint32(b, v) }
func putU64(b []byte, v uint64) []byte { return binary.LittleEndian.AppendUint64(b, v) }
func putBytes(b, v []byte) []byte      { return append(putU32(b, uint32(len(v))), v...) }

type reader struct {
	b   []byte // bytes not yet decoded
	err error  // decode error (short input); nil = none
}

func (r *reader) u32() uint32 {
	if len(r.b) < 4 {
		r.err = io.ErrUnexpectedEOF
		return 0
	}
	v := binary.LittleEndian.Uint32(r.b)
	r.b = r.b[4:]
	return v
}
func (r *reader) u64() uint64 {
	if len(r.b) < 8 {
		r.err = io.ErrUnexpectedEOF
		return 0
	}
	v := binary.LittleEndian.Uint64(r.b)
	r.b = r.b[8:]
	return v
}
func (r *reader) bytes() []byte {
	n := int(r.u32())
	if r.err != nil || len(r.b) < n {
		r.err = io.ErrUnexpectedEOF
		return nil
	}
	v := append([]byte(nil), r.b[:n]...)
	r.b = r.b[n:]
	return v
}

func encodeLogs(logs []*raft.Log) []byte {
	b := []byte{recLogs}
	b = putU32(b, uint32(len(logs)))
	for _, l := range logs {
		b = putU64(b, l.Index)
		b = putU64(b, l.Term)
		b = append(b, byte(l.Type))
		b = putBytes(b, l.Data)
		b = putBytes(b, l.Extensions)
		b = putU64(b, uint64(l.AppendedAt.UnixNano()))
	}
	return b
}

func (s *Store) apply(p []byte) error {
	r := &reader{b: p[1:]}
	switch p[0] {
	case recLogs:
		n := int(r.u32())
		for i := 0; i < n && r.err == nil; i++ {
			l := &raft.Log{Index: r.u64(), Term: r.u64()}
			if len(r.b) < 1 {
				return io.ErrUnexpectedEOF
			}
			l.Type = raft.LogType(r.b[0])
			r.b = r.b[1:]
			l.Data = r.bytes()
			l.Extensions = r.bytes()
			l.AppendedAt = time.Unix(0, int64(r.u64())).UTC()
			if r.err == nil {
				s.putLog(l)
			}
		}
	case recDelete:
		min, max := r.u64(), r.u64()
		if r.err == nil {
			s.deleteRange(min, max)
		}
	case recSet:
		k, v := r.bytes(), r.bytes()
		if r.err == nil {
			s.kv[string(k)] = v
		}
	default:
		return errors.New("bad record type")
	}
	return r.err
}

func (s *Store) putLog(l *raft.Log) {
	s.logs[l.Index] = l
	if s.first == 0 || l.Index < s.first {
		s.first = l.Index
	}
	if l.Index > s.last {
		s.last = l.Index
	}
}

func (s *Store) deleteRange(min, max uint64) {
	for i := min; i <= max; i++ {
		delete(s.logs, i)
	}
	if min <= s.first {
		s.first = max + 1
	}
	if max >= s.last {
		s.last = min - 1
	}
	if s.first > s.last || len(s.logs) == 0 {
		s.first, s.last = 0, 0
	}
}

func frame(p []byte) []byte {
	b := make([]byte, 8, 8+len(p))
	binary.LittleEndian.PutUint32(b, uint32(len(p)))
	binary.LittleEndian.PutUint32(b[4:], crc32.Checksum(p, crcTab))
	return append(b, p...)
}

// write appends one record. Memory is updated by the caller before the call
// (compaction needs it), so on any error the caller's rollback undoes it: a
// store that reports failure must not serve the data. A failed record write
// or fsync also poisons the store (fail-stop, see the package comment) and
// cuts the failed record from the file (see cut); nothing is ever written
// after it.
// A compaction error comes after a durable write and is not rolled back;
// only one after the rename (the directory fsync) poisons the store.
func (s *Store) write(p []byte, sync bool, rollback func()) error {
	if s.failed != nil {
		rollback()
		return s.failed
	}
	b := frame(p)
	if _, err := s.writeAt(b, s.size); err != nil {
		rollback()
		return s.cut(s.poison("write", s.size, err), int64(len(b)))
	}
	s.size += int64(len(b))
	if sync {
		if err := s.sync(); err != nil {
			rollback()
			s.size -= int64(len(b))
			return s.cut(s.poison("fsync", s.size, err), int64(len(b)))
		}
	}
	return s.maybeCompact()
}

// cut truncates the WAL to s.size, the end of the last record that did not
// fail, so the failed record is not in the page cache when the process
// restarts, and returns err; n is the failed record's frame length. After a
// failed fsync Linux (ext4, XFS) marks the failed writeback clean
// ("fsyncgate"): the cache still holds the record, a later fsync returns OK
// without persisting it, and a power loss drops it. Open's WAL fsync
// therefore cannot make it durable, so replaying it would serve a record
// that a power loss then loses. Every record before s.size had a successful
// fsync (or NoSync, the planted bug), so the cut drops nothing acknowledged.
// If the truncate fails too, the record's bytes are still in the cache and
// a restart would replay them, so the failed record's region is overwritten
// with zeros instead: replay stops at the zero length whether or not the
// truncate or a later fsync ever lands. (When the failed write reached the
// cache only partly, or not at all, the zero write pads the file to
// s.size+n; that tail is torn and the next Open truncates it.) If that
// write fails too there is nothing left to try: the error is logged, when
// Logf is set. Not covered: a later Open replays the record, and a power
// loss can drop it.
func (s *Store) cut(err error, n int64) error {
	if terr := s.f.Truncate(s.size); terr != nil {
		if _, werr := s.writeAt(make([]byte, n), s.size); werr != nil && s.opt.Logf != nil {
			s.opt.Logf("store: zero-fill of the failed record at %d after the failed truncate: %v (truncate: %v)", s.size, werr, terr)
		}
	}
	return err
}

func (s *Store) writeAt(b []byte, off int64) (int, error) {
	return s.f.WriteAt(b, off)
}

func (s *Store) sync() error {
	return s.f.Sync()
}

func (s *Store) syncDirAfterRename() error {
	return s.fs.SyncDir(s.dir)
}

// poison makes the store fail-stop and returns the sticky error. off is
// the failed record's offset (0 for the compaction's directory fsync).
func (s *Store) poison(op string, off int64, err error) error {
	s.failed = fmt.Errorf("%w: %s error at offset %d: %w", ErrFailStop, op, off, err)
	if s.opt.Logf != nil {
		s.opt.Logf("store: fail-stop after %s error at offset %d: %v", op, off, err)
	}
	return s.failed
}

// maybeCompact rewrites the file with only live state.
func (s *Store) maybeCompact() error {
	if s.size < s.opt.CompactAt {
		return nil
	}
	tmp := filepath.Join(s.dir, "wal.tmp")
	f, err := s.fs.OpenFile(tmp, os.O_RDWR|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return err
	}
	var out []byte
	keys := make([]string, 0, len(s.kv))
	for k := range s.kv {
		keys = append(keys, k)
	}
	sortStrings(keys)
	for _, k := range keys {
		p := []byte{recSet}
		p = putBytes(p, []byte(k))
		p = putBytes(p, s.kv[k])
		out = append(out, frame(p)...)
	}
	if s.first > 0 {
		var batch []*raft.Log
		for i := s.first; i <= s.last; i++ {
			if l := s.logs[i]; l != nil {
				batch = append(batch, l)
			}
			if len(batch) == 64 || i == s.last {
				out = append(out, frame(encodeLogs(batch))...)
				batch = nil
			}
		}
	}
	if _, err := f.WriteAt(out, 0); err != nil {
		return s.abortCompact(f, tmp, err)
	}
	if err := f.Sync(); err != nil {
		return s.abortCompact(f, tmp, err)
	}
	if err := s.fs.Rename(tmp, filepath.Join(s.dir, "wal")); err != nil {
		return s.abortCompact(f, tmp, err)
	}
	if !s.opt.NoDirSync {
		if err := s.syncDirAfterRename(); err != nil {
			// The rename may not be durable and s.f is now unlinked, so a
			// later append to either file could be lost on restart.
			f.Close()
			return s.poison("directory fsync", 0, err)
		}
	}
	s.f.Close()
	s.f = f
	s.size = int64(len(out))
	if s.opt.Logf != nil {
		s.opt.Logf("store: compacted to %d bytes (logs %d..%d)", s.size, s.first, s.last)
	}
	return nil
}

// abortCompact cleans up a compaction that failed before its rename: it
// closes the tmp file and removes it, both best effort, and returns err
// unchanged. The store keeps running on the old WAL (the triggering record
// was durable before the rewrite began), so a leaked handle or a stray
// wal.tmp would outlive the failure: wal.tmp would only be reclaimed by the
// next compaction's O_TRUNC. A Close or Remove error is logged, never
// returned: it must not mask the error that failed the compaction.
func (s *Store) abortCompact(f walFile, tmp string, err error) error {
	if cerr := f.Close(); cerr != nil && s.opt.Logf != nil {
		s.opt.Logf("store: close of %s after the failed compaction: %v", tmp, cerr)
	}
	if rerr := s.fs.Remove(tmp); rerr != nil && s.opt.Logf != nil {
		s.opt.Logf("store: remove of %s after the failed compaction: %v", tmp, rerr)
	}
	return err
}

func sortStrings(a []string) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j] < a[j-1]; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}

// ---- raft.LogStore ----

func (s *Store) FirstIndex() (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.first, nil
}

func (s *Store) LastIndex() (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last, nil
}

func (s *Store) GetLog(index uint64, log *raft.Log) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.logs[index]
	if l == nil {
		return raft.ErrLogNotFound
	}
	*log = *l
	return nil
}

func (s *Store) StoreLog(log *raft.Log) error { return s.StoreLogs([]*raft.Log{log}) }

func (s *Store) StoreLogs(logs []*raft.Log) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make([]*raft.Log, len(logs))
	for i, l := range logs {
		c := *l
		c.Data = append([]byte(nil), l.Data...)
		c.Extensions = append([]byte(nil), l.Extensions...)
		cp[i] = &c
	}
	type prev struct {
		l     *raft.Log // entry that held the index before the write; nil = none
		first uint64    // first index before the write
		last  uint64    // last index before the write
	}
	old := make([]prev, len(cp))
	for i, l := range cp {
		old[i] = prev{s.logs[l.Index], s.first, s.last}
		s.putLog(l)
	}
	err := s.write(encodeLogs(cp), !s.opt.NoSync, func() {
		for i := len(cp) - 1; i >= 0; i-- {
			if old[i].l == nil {
				delete(s.logs, cp[i].Index)
			} else {
				s.logs[cp[i].Index] = old[i].l
			}
			s.first, s.last = old[i].first, old[i].last
		}
	})
	if err == nil && s.opt.OnAppend != nil {
		for _, l := range cp {
			s.opt.OnAppend(l)
		}
	}
	return err
}

func (s *Store) DeleteRange(min, max uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	gone := map[uint64]*raft.Log{}
	for i := min; i <= max; i++ {
		if l, ok := s.logs[i]; ok {
			gone[i] = l
		}
	}
	first, last := s.first, s.last
	s.deleteRange(min, max)
	p := []byte{recDelete}
	p = putU64(p, min)
	p = putU64(p, max)
	return s.write(p, !s.opt.NoSync, func() {
		for i, l := range gone {
			s.logs[i] = l
		}
		s.first, s.last = first, last
	})
}

// ---- raft.StableStore ----

func (s *Store) Set(key []byte, val []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, had := s.kv[string(key)]
	s.kv[string(key)] = append([]byte(nil), val...)
	p := []byte{recSet}
	p = putBytes(p, key)
	p = putBytes(p, val)
	return s.write(p, !s.opt.NoSyncStable, func() {
		if had {
			s.kv[string(key)] = old
		} else {
			delete(s.kv, string(key))
		}
	})
}

func (s *Store) Get(key []byte) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.kv[string(key)]
	if !ok {
		return nil, errors.New("not found")
	}
	return append([]byte(nil), v...), nil
}

func (s *Store) SetUint64(key []byte, val uint64) error {
	return s.Set(key, binary.BigEndian.AppendUint64(nil, val))
}

func (s *Store) GetUint64(key []byte) (uint64, error) {
	v, err := s.Get(key)
	if err != nil {
		return 0, err // "not found", which raft treats as 0
	}
	if len(v) != 8 {
		return 0, errors.New("bad uint64")
	}
	return binary.BigEndian.Uint64(v), nil
}

// Entries returns all stored logs in index order (for the end-of-run dump).
func (s *Store) Entries() []*raft.Log {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*raft.Log
	if s.first == 0 {
		return nil
	}
	for i := s.first; i <= s.last; i++ {
		if l := s.logs[i]; l != nil {
			out = append(out, l)
		}
	}
	return out
}
