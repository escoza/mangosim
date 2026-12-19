// Package crashlog is a segmented append-only log whose test, TestCrashLog,
// checks with crashtest.RunLog that every record an acknowledged Sync covers
// survives a power loss, that a reopen reads only bytes the log wrote, and
// that a reopen after a crash succeeds.
//
// The log is a sequence of segment files seg-%06d.log in its directory. Only
// the exact name the log writes for an index counts as that segment; any other
// file, such as one with a sign or a space in the number, is foreign and
// ignored. A record is its payload's length (uint32 LE), the payload, then the
// IEEE CRC32 of the payload (uint32 LE). Append writes to the current segment
// without an fsync; when the segment would pass segSize it rolls: the old
// segment is fsynced, the next one is created and fsynced, and the directory
// is fsynced. Sync fsyncs the current segment, which is where a record's
// durability starts. Open reads the segments in order and stops at the first
// torn or bad record of the last segment, truncating that tail; a bad record
// in an earlier segment is an error, while a torn tail there ends that
// segment's records and the next segment follows.
//
// The store is correct by default. The planted bugs each break one rule:
// MANGOSIM_DEMO_BUG=nosync makes Sync return before its fsync, which breaks
// acked-survives; roll-early skips the old segment's fsync at a roll, so a
// later Sync acks records after a lost tail, which breaks
// prefix-consistency; nocrc accepts a record that is short or whose checksum
// is wrong, which breaks prefix-consistency; strict-open fails the reopen on
// a torn last record, which breaks opens-after-crash; keep-torn-tail skips
// Open's truncate of a torn last record, so the records appended after the
// recovery land behind the torn bytes and the next Open stops before them,
// which breaks writes-after-recovery. The log has no remove
// operation, so no-resurrection cannot be broken and no bug plants it.
//
// Maintain compacts the current segment: it rewrites its records into a
// temporary file, fsyncs it, and renames it over the segment, so the rewrite
// is durable before the name changes. Two bugs aim at the workload's gap
// features: maintain-no-sync skips the rewrite's fsync, so a crash after the
// rename can leave the segment short of the records the log acked, which
// breaks acked-survives. It shows with MANGOSIM_FS=posix: ext4, the default,
// writes a file's data out when a rename puts it over an existing name, so
// there the missing fsync loses nothing. reopen-drops-last makes Open ignore
// the last whole record, which a clean reopen's check (LogWorkload.Reopens)
// and the recovery check both catch, as acked-survives.
//
// nocrc, strict-open and keep-torn-tail need MANGOSIM_FS=posix too, which
// tears an unsynced append at any instant: ext4 writes nothing back in so short a run, so there
// a lost append is gone whole. The gap bugs run on TestCrashLogMaintain and
// TestCrashLogReopens, whose workloads wire Maintain and set Reopens.
// docs/detection.md counts how often mangosim exec caught each bug on seeds 1
// to 200; the correct log passes every one.
package crashlog

import (
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Record layout lengths.
const (
	lenLen = 4 // the payload length that starts a record
	crcLen = 4 // the checksum that ends a record
)

// Segment file names: seg-%06d.log.
const (
	segPrefix = "seg-"
	segSuffix = ".log"
	segDigits = 6
)

// Bug names one planted bug; the zero value is the correct store.
type Bug string

const (
	BugNone            Bug = ""                  // the correct store
	BugNoSync          Bug = "nosync"            // Sync returns nil without the fsync
	BugRollEarly       Bug = "roll-early"        // a roll does not fsync the old segment
	BugNoCRC           Bug = "nocrc"             // Open accepts a record that is short or whose checksum is wrong
	BugStrictOpen      Bug = "strict-open"       // Open returns an error on a torn last record
	BugMaintainNoSync  Bug = "maintain-no-sync"  // Maintain renames the rewritten segment without the fsync
	BugReopenDropsLast Bug = "reopen-drops-last" // Open ignores the last whole record
	BugKeepTornTail    Bug = "keep-torn-tail"    // Open keeps a torn last record, so later appends land behind it
)

// ParseBug parses s: the empty string is BugNone, and the seven bug names
// are the other accepted values.
func ParseBug(s string) (Bug, error) {
	switch Bug(s) {
	case BugNone, BugNoSync, BugRollEarly, BugNoCRC, BugStrictOpen, BugMaintainNoSync, BugReopenDropsLast, BugKeepTornTail:
		return Bug(s), nil
	}
	return "", fmt.Errorf("crashlog: unknown bug %q: want one of %q, %q, %q, %q, %q, %q, %q, %q", s, BugNone, BugNoSync, BugRollEarly, BugNoCRC, BugStrictOpen, BugMaintainNoSync, BugReopenDropsLast, BugKeepTornTail)
}

// Store is an append-only log whose records live in segment files in dir.
type Store struct {
	dir      string               // the directory the segments live in
	segSize  int                  // the size in bytes a segment may reach before a roll
	bug      Bug                  // the planted bug; BugNone is the correct store
	f        *os.File             // the current segment, open for appending
	seg      int                  // the current segment's index
	n        int64                // the current segment's size in bytes
	segRecs  int                  // the records of the current segment; a compaction rewrites these
	recs     [][]byte             // every record the log holds, in append order
	syncFile func(*os.File) error // the fsync the store calls; a test replaces it to count calls
	mu       sync.Mutex           // guards every field above
}

// Open opens the log in dir, creating its first segment if needed, and reads
// every segment in order. It stops at the first torn or bad record of the last
// segment, truncating the file to the end of the last good record so a later
// append follows good bytes. A bad record in an earlier segment is an error;
// a torn tail in an earlier segment ends that segment's records, and the next
// segment follows, so the log holds a hole. segSize is the size a segment may
// reach before a roll; Open refuses 0 and below before it touches dir.
func Open(dir string, bug Bug, segSize int) (*Store, error) {
	if segSize <= 0 {
		return nil, fmt.Errorf("crashlog: open %s: segment size %d is not positive", dir, segSize)
	}
	segs, err := segmentNames(dir)
	if err != nil {
		return nil, fmt.Errorf("crashlog: open %s: %w", dir, err)
	}
	s := &Store{dir: dir, segSize: segSize, bug: bug, syncFile: (*os.File).Sync}
	if len(segs) == 0 {
		if err := s.createSegment(0); err != nil {
			return nil, fmt.Errorf("crashlog: open %s: %w", dir, err)
		}
		if err := syncDir(dir); err != nil { // a new file's name is durable only after a directory fsync
			s.f.Close()
			return nil, fmt.Errorf("crashlog: open %s: sync dir: %w", dir, err)
		}
		return s, nil
	}
	for i, name := range segs {
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("crashlog: open %s: read: %w", path, err)
		}
		recs, off, p := parseRecords(data, bug)
		last := i == len(segs)-1
		if p == problemBad && !last {
			return nil, fmt.Errorf("crashlog: %s: %s record at offset %d", path, p, off)
		}
		if p != problemNone && last && bug == BugStrictOpen {
			return nil, fmt.Errorf("crashlog: %s: %s record at offset %d", path, p, off)
		}
		s.recs = append(s.recs, recs...)
		if !last {
			continue
		}
		s.segRecs = len(recs)
		if bug == BugReopenDropsLast && len(recs) > 0 {
			// The bug: the last whole record is ignored, as if it was never
			// written; its bytes stay, so a later append follows them.
			s.recs = s.recs[:len(s.recs)-1]
			s.segRecs--
		}
		f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0o644)
		if err != nil {
			return nil, fmt.Errorf("crashlog: open %s: %w", path, err)
		}
		s.f, s.seg, s.n = f, i, int64(off)
		// A torn tail: drop it so a later append follows good bytes. The
		// keep-torn-tail bug leaves it, so the next Open stops at the same
		// torn bytes and never reads what was appended behind them.
		if off < len(data) && bug != BugKeepTornTail {
			if err := f.Truncate(int64(off)); err != nil {
				f.Close()
				return nil, fmt.Errorf("crashlog: open %s: truncate: %w", path, err)
			}
			if err := s.syncFile(f); err != nil {
				f.Close()
				return nil, fmt.Errorf("crashlog: open %s: sync: %w", path, err)
			}
		}
	}
	return s, nil
}

// problem is how a segment's records end.
type problem int

const (
	problemNone problem = iota // every byte is a whole record
	problemTorn                // the segment ends inside a record
	problemBad                 // a record's checksum does not match
)

// String names p for a message.
func (p problem) String() string {
	switch p {
	case problemTorn:
		return "torn"
	case problemBad:
		return "bad"
	}
	return ""
}

// parseRecords parses every record at the start of data, in order, and
// returns them with off, the end of the last good one, and the first problem.
// With BugNoCRC a record whose bytes are short or whose checksum is wrong is
// accepted: a short one keeps the payload bytes that are there.
func parseRecords(data []byte, bug Bug) (recs [][]byte, off int, p problem) {
	for off < len(data) {
		rest := data[off:]
		if len(rest) < lenLen {
			if bug == BugNoCRC {
				return append(recs, slices.Clone(rest)), len(data), problemNone
			}
			return recs, off, problemTorn
		}
		n := uint64(binary.LittleEndian.Uint32(rest[:lenLen]))
		end := uint64(lenLen) + n + crcLen
		if uint64(len(rest)) < end {
			if bug == BugNoCRC { // the payload is short: keep the bytes that are there
				return append(recs, slices.Clone(rest[lenLen:])), len(data), problemNone
			}
			return recs, off, problemTorn
		}
		payload := rest[lenLen : lenLen+int(n)]
		if bug != BugNoCRC && crc32.ChecksumIEEE(payload) != binary.LittleEndian.Uint32(rest[lenLen+int(n):end]) {
			return recs, off, problemBad
		}
		recs = append(recs, slices.Clone(payload))
		off += int(end)
	}
	return recs, off, problemNone
}

// Append appends rec to the current segment. It does not fsync: with a Sync
// set, rec is durable once a later Sync returns nil. When the segment would
// pass segSize, Append rolls to the next one first.
func (s *Store) Append(rec []byte) error {
	if uint64(len(rec)) > math.MaxUint32 {
		return fmt.Errorf("crashlog: append: record of %d bytes is too long", len(rec))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := int64(lenLen + len(rec) + crcLen)
	if s.n > 0 && s.n+n > int64(s.segSize) {
		if err := s.roll(); err != nil {
			return fmt.Errorf("crashlog: append: %w", err)
		}
	}
	buf := make([]byte, 0, n)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(rec)))
	buf = append(buf, rec...)
	buf = binary.LittleEndian.AppendUint32(buf, crc32.ChecksumIEEE(rec))
	if _, err := s.f.Write(buf); err != nil { // one Write, so a crash tears it at a page, not mid-record
		return fmt.Errorf("crashlog: append: %w", err)
	}
	s.n += n
	s.segRecs++
	s.recs = append(s.recs, slices.Clone(rec))
	return nil
}

// Maintain compacts the current segment: it rewrites its records into a
// temporary file, fsyncs the temporary file, renames it over the segment,
// and fsyncs the directory, so the rewrite is durable before the name
// changes. A segment with no record is left alone. Records the reader sees
// do not change: the rewrite holds exactly what the segment held.
func (s *Store) Maintain() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.n == 0 {
		return nil // nothing to do
	}
	path := filepath.Join(s.dir, segName(s.seg))
	tmp, err := os.OpenFile(path+".tmp", os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("crashlog: maintain: %w", err)
	}
	buf := make([]byte, 0, s.n)
	for _, rec := range s.recs[len(s.recs)-s.segRecs:] {
		buf = binary.LittleEndian.AppendUint32(buf, uint32(len(rec)))
		buf = append(buf, rec...)
		buf = binary.LittleEndian.AppendUint32(buf, crc32.ChecksumIEEE(rec))
	}
	if _, err := tmp.Write(buf); err != nil {
		tmp.Close()
		return fmt.Errorf("crashlog: maintain: %w", err)
	}
	if s.bug != BugMaintainNoSync {
		// The rewrite must be durable before the rename: a crash after the
		// rename would otherwise find the segment's name over bytes it never
		// kept.
		if err := tmp.Sync(); err != nil {
			tmp.Close()
			return fmt.Errorf("crashlog: maintain: sync: %w", err)
		}
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("crashlog: maintain: %w", err)
	}
	if err := s.f.Close(); err != nil {
		return fmt.Errorf("crashlog: maintain: close: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("crashlog: maintain: rename: %w", err)
	}
	if err := syncDir(s.dir); err != nil {
		return fmt.Errorf("crashlog: maintain: sync dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("crashlog: maintain: reopen: %w", err)
	}
	s.f = f
	s.n = int64(len(buf))
	return nil
}

// Sync makes every record appended so far durable, unless BugNoSync planted
// the missing fsync.
func (s *Store) Sync() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bug == BugNoSync {
		return nil
	}
	if err := s.syncFile(s.f); err != nil {
		return fmt.Errorf("crashlog: sync: %w", err)
	}
	return nil
}

// Records returns a copy of every record the log holds, in append order.
func (s *Store) Records() ([][]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([][]byte, len(s.recs))
	for i, rec := range s.recs {
		out[i] = slices.Clone(rec)
	}
	return out, nil
}

// Close closes the current segment. It does not fsync: a record's durability
// starts at a Sync that returned nil.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.f.Close(); err != nil {
		return fmt.Errorf("crashlog: close: %w", err)
	}
	return nil
}

// roll closes the current segment and starts the next one. It fsyncs the old
// segment (unless BugRollEarly), creates and fsyncs the next one, and fsyncs
// the directory, so the new name is durable.
func (s *Store) roll() error {
	old := s.seg
	if s.bug != BugRollEarly {
		if err := s.syncFile(s.f); err != nil {
			return fmt.Errorf("sync segment %d: %w", old, err)
		}
	}
	if err := s.f.Close(); err != nil {
		return fmt.Errorf("close segment %d: %w", old, err)
	}
	if err := s.createSegment(old + 1); err != nil {
		return err
	}
	if err := s.syncFile(s.f); err != nil {
		return fmt.Errorf("sync segment %d: %w", s.seg, err)
	}
	if err := syncDir(s.dir); err != nil {
		return fmt.Errorf("sync dir: %w", err)
	}
	return nil
}

// createSegment creates segment i and makes it the current one.
func (s *Store) createSegment(i int) error {
	path := filepath.Join(s.dir, segName(i))
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("create segment %d: %w", i, err)
	}
	s.f, s.seg, s.n, s.segRecs = f, i, 0, 0
	return nil
}

// segmentNames returns the segment files of dir, in index order. A gap in the
// indices is an error: the log holds no record after a missing segment.
func segmentNames(dir string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	type seg struct {
		idx  int    // the index the name encodes
		name string // the file name
	}
	var segs []seg
	for _, e := range ents {
		idx, ok := segIndex(e.Name())
		if !ok || e.IsDir() {
			continue
		}
		segs = append(segs, seg{idx: idx, name: e.Name()})
	}
	sort.Slice(segs, func(i, j int) bool { return segs[i].idx < segs[j].idx })
	for i, s := range segs {
		if s.idx != i {
			return nil, fmt.Errorf("segment %s is missing", segName(i))
		}
	}
	names := make([]string, len(segs))
	for i, s := range segs {
		names[i] = s.name
	}
	return names, nil
}

// segIndex parses name as a segment file name and returns its index; ok is
// false for any other name. A name counts only when it is exactly the one
// segName writes for its index: a sign that strconv.Atoi accepts, a space it
// refuses, or extra zero padding all make the file foreign, not a second copy
// of a segment the log also holds under its canonical name.
func segIndex(name string) (idx int, ok bool) {
	if !strings.HasPrefix(name, segPrefix) || !strings.HasSuffix(name, segSuffix) {
		return 0, false
	}
	mid := name[len(segPrefix) : len(name)-len(segSuffix)]
	n, err := strconv.Atoi(mid)
	if err != nil || n < 0 {
		return 0, false
	}
	if segName(n) != name {
		return 0, false
	}
	return n, true
}

// segName is segment i's file name.
func segName(i int) string {
	return fmt.Sprintf("%s%0*d%s", segPrefix, segDigits, i, segSuffix)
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
