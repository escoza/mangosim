// Package crashqueue is a durable FIFO queue whose test, TestCrashQueue,
// checks with crashtest.RunQueue that every message an acknowledged Sync
// covers survives a power loss, that an acknowledged Pop does not come back,
// that a reopen reads only bytes the queue wrote, and that a reopen after a
// crash succeeds.
//
// On disk, data holds push records (length uint32 LE, payload, IEEE CRC32 of
// length and payload uint32 LE) and head holds the uint64 LE popped count at
// offset 0. Push appends without fsync; Pop advances the in-memory head; Sync
// fsyncs data, then writes and fsyncs head. The first Open creates both files
// and fsyncs the directory; Open truncates at the first torn or bad record and
// skips head messages.
//
// Correct by default. MANGOSIM_DEMO_BUG=<name> plants one bug: nosync skips
// data fsync (acked-survives); pop-nosync skips head fsync (no-resurrection);
// nocrc accepts a short or bad-CRC record (prefix-consistency); strict-open
// fails Open on a torn or bad record (opens-after-crash); keep-torn-tail
// skips Open's truncate of a torn or bad tail, so what is pushed after the
// recovery lands behind it and the next Open loses it
// (writes-after-recovery, MANGOSIM_FS=posix).
//
// Maintain compacts the data file: it rewrites every push record it holds
// into a temporary file, fsyncs it, and renames it over the data file, so the
// rewrite is durable before the name changes; the head file keeps its popped
// count, which the rewritten records' order still matches. Two bugs aim at
// the workload's gap features: maintain-no-sync skips the rewrite's fsync,
// so a crash after the rename can leave the queue short of messages an acked
// Sync covers (acked-survives). It shows with MANGOSIM_FS=posix: ext4, the
// default, writes a file's data out when a rename puts it over an existing
// name, so there the missing fsync loses nothing. reopen-drops-last makes
// Open ignore the last whole record, which the workload's judged pops
// (QueueWorkload.Reopens, with "after clean reopen n" in the message) and the
// recovery drain catch on the seeds where a later pop shows the drop.
//
//	MANGOSIM_DEMO_BUG=nosync MANGOSIM_SEEDS=1:50 go test -count=1 -timeout 0 -exec 'mangosim exec' ./examples/crashqueue
//	go test -count=1 ./examples/crashqueue
//
// nocrc and strict-open need MANGOSIM_FS=posix too, which tears an unsynced
// append at any instant: ext4 writes nothing back in so short a run, so there
// a lost append is gone whole.
//
// The gap bugs run on TestCrashQueueMaintain and TestCrashQueueReopens,
// whose workloads wire Maintain and set Reopens. docs/detection.md counts how
// often mangosim exec caught each bug on seeds 1 to 200; the correct queue
// passes every one.
package crashqueue

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
)

const (
	lenLen  = 4 // uint32 LE payload length starting each push record (bytes)
	crcLen  = 4 // uint32 LE IEEE CRC32 ending each push record (bytes)
	headLen = 8 // uint64 LE popped-message count in the head file (bytes)
)

// Bug names one planted bug; the zero value is the correct store.
type Bug string

const (
	BugNone            Bug = ""                  // the correct store
	BugNoSync          Bug = "nosync"            // Sync skips the data fsync
	BugPopNoSync       Bug = "pop-nosync"        // Sync skips the head fsync
	BugNoCRC           Bug = "nocrc"             // Open accepts a short or bad-CRC record
	BugStrictOpen      Bug = "strict-open"       // Open fails on a torn or bad record
	BugMaintainNoSync  Bug = "maintain-no-sync"  // Maintain renames the rewritten data without the fsync
	BugReopenDropsLast Bug = "reopen-drops-last" // Open ignores the last whole record
	BugKeepTornTail    Bug = "keep-torn-tail"    // Open keeps a torn last record, so later pushes land behind it
)

// ParseBug parses s: "" is BugNone, and the seven bug names are the other valid values.
func ParseBug(s string) (Bug, error) {
	switch Bug(s) {
	case BugNone, BugNoSync, BugPopNoSync, BugNoCRC, BugStrictOpen, BugMaintainNoSync, BugReopenDropsLast, BugKeepTornTail:
		return Bug(s), nil
	}
	return "", fmt.Errorf("crashqueue: unknown bug %q: want one of %q, %q, %q, %q, %q, %q, %q, %q", s, BugNone, BugNoSync, BugPopNoSync, BugNoCRC, BugStrictOpen, BugMaintainNoSync, BugReopenDropsLast, BugKeepTornTail)
}

// Store is a durable FIFO queue backed by data and head files in its directory.
type Store struct {
	dir      string     // the directory the files live in; a compaction rewrites data here
	data     *os.File   // push-record log, open for appending; non-nil while open
	headFile *os.File   // 8-byte popped-count file, written at offset 0; non-nil while open
	bug      Bug        // planted bug; BugNone is the correct store
	recs     [][]byte   // unpopped messages in FIFO order; empty when none, nil until a push or loaded record
	head     uint64     // count of popped messages; 0 = none popped
	mu       sync.Mutex // guards every field above; zero value is unlocked
}

// Open opens the queue in dir, creating data and head and fsyncing dir on first
// open, truncating any torn or bad tail, and skipping head popped messages.
func Open(dir string, bug Bug) (s *Store, err error) {
	dataPath, headPath := filepath.Join(dir, "data"), filepath.Join(dir, "head")
	_, dErr := os.Stat(dataPath)
	_, hErr := os.Stat(headPath)
	dataFile, err := os.OpenFile(dataPath, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("crashqueue: open %s: %w", dataPath, err)
	}
	headFile, err := os.OpenFile(headPath, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		dataFile.Close()
		return nil, fmt.Errorf("crashqueue: open %s: %w", headPath, err)
	}
	defer func() {
		if err != nil {
			dataFile.Close()
			headFile.Close()
		}
	}()
	var head uint64
	switch hb, rErr := os.ReadFile(headPath); {
	case rErr != nil:
		return nil, fmt.Errorf("crashqueue: open %s: read: %w", headPath, rErr)
	case len(hb) == 0:
		if _, err = headFile.WriteAt(make([]byte, headLen), 0); err == nil {
			err = headFile.Sync()
		}
		if err != nil {
			return nil, fmt.Errorf("crashqueue: open %s: init: %w", headPath, err)
		}
	case len(hb) == headLen:
		head = binary.LittleEndian.Uint64(hb)
	default:
		return nil, fmt.Errorf("crashqueue: open %s: size %d bytes, want %d", headPath, len(hb), headLen)
	}
	if os.IsNotExist(dErr) || os.IsNotExist(hErr) { // new file names need a directory fsync
		if err = syncDir(dir); err != nil {
			return nil, fmt.Errorf("crashqueue: open %s: sync dir: %w", dir, err)
		}
	}
	raw, err := os.ReadFile(dataPath)
	if err != nil {
		return nil, fmt.Errorf("crashqueue: open %s: read: %w", dataPath, err)
	}
	recs, off, prob := parseRecords(raw, bug)
	if prob != "" && bug == BugStrictOpen {
		return nil, fmt.Errorf("crashqueue: %s: %s record at offset %d", dataPath, prob, off)
	}
	if bug == BugReopenDropsLast && len(recs) > 0 {
		// The bug: the last whole record is ignored, as if it was never
		// pushed; its bytes stay, so a later push follows them.
		recs = recs[:len(recs)-1]
	}
	// Drop a torn or bad tail so later appends follow good bytes; the
	// keep-torn-tail bug leaves it, so the next Open stops at it and loses
	// what was pushed behind it.
	if off < len(raw) && bug != BugKeepTornTail {
		if err = dataFile.Truncate(int64(off)); err == nil {
			err = dataFile.Sync()
		}
		if err != nil {
			return nil, fmt.Errorf("crashqueue: open %s: truncate: %w", dataPath, err)
		}
	}
	head = min(head, uint64(len(recs)))
	return &Store{dir: dir, data: dataFile, headFile: headFile, bug: bug, recs: recs[head:], head: head}, nil
}

// Maintain compacts the data file: it rewrites every push record it holds
// into a temporary file, fsyncs the temporary file, renames it over the
// data file, and fsyncs the directory, so the rewrite is durable before the
// name changes. The head file keeps its popped count, which the rewritten
// records' order still matches, and what Pop returns does not change: the
// rewrite holds exactly the records the file held.
func (s *Store) Maintain() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	dataPath := filepath.Join(s.dir, "data")
	raw, err := os.ReadFile(dataPath)
	if err != nil {
		return fmt.Errorf("crashqueue: maintain: %w", err)
	}
	recs, _, _ := parseRecords(raw, BugNone)
	buf := make([]byte, 0, len(raw))
	for _, rec := range recs {
		start := len(buf) // the record's own bytes, whose checksum ends it
		buf = binary.LittleEndian.AppendUint32(buf, uint32(len(rec)))
		buf = append(buf, rec...)
		buf = binary.LittleEndian.AppendUint32(buf, crc32.ChecksumIEEE(buf[start:]))
	}
	tmp, err := os.OpenFile(dataPath+".tmp", os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("crashqueue: maintain: %w", err)
	}
	if _, err := tmp.Write(buf); err != nil {
		tmp.Close()
		return fmt.Errorf("crashqueue: maintain: %w", err)
	}
	if s.bug != BugMaintainNoSync {
		// The rewrite must be durable before the rename: a crash after the
		// rename would otherwise find the data's name over bytes it never
		// kept.
		if err := tmp.Sync(); err != nil {
			tmp.Close()
			return fmt.Errorf("crashqueue: maintain: sync: %w", err)
		}
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("crashqueue: maintain: %w", err)
	}
	if err := s.data.Close(); err != nil { // the open file would otherwise keep the old inode
		return fmt.Errorf("crashqueue: maintain: close: %w", err)
	}
	if err := os.Rename(tmp.Name(), dataPath); err != nil {
		return fmt.Errorf("crashqueue: maintain: rename: %w", err)
	}
	if err := syncDir(s.dir); err != nil {
		return fmt.Errorf("crashqueue: maintain: sync dir: %w", err)
	}
	ndata, err := os.OpenFile(dataPath, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("crashqueue: maintain: reopen: %w", err)
	}
	s.data = ndata
	return nil
}

// parseRecords decodes push records from data and returns the end offset and problem ("", "torn", "bad").
func parseRecords(data []byte, bug Bug) (recs [][]byte, off int, prob string) {
	for off < len(data) {
		rest := data[off:]
		if len(rest) < lenLen || uint64(len(rest)) < uint64(lenLen)+uint64(binary.LittleEndian.Uint32(rest[:lenLen]))+crcLen {
			if bug == BugNoCRC {
				return append(recs, slices.Clone(rest[min(len(rest), lenLen):])), len(data), ""
			}
			return recs, off, "torn"
		}
		bodyEnd := lenLen + int(binary.LittleEndian.Uint32(rest[:lenLen]))
		end := bodyEnd + crcLen
		if bug != BugNoCRC && crc32.ChecksumIEEE(rest[:bodyEnd]) != binary.LittleEndian.Uint32(rest[bodyEnd:end]) {
			return recs, off, "bad"
		}
		recs = append(recs, slices.Clone(rest[lenLen:bodyEnd]))
		off += end
	}
	return recs, off, ""
}

// Push appends msg to data without fsync; durability starts at Sync.
func (s *Store) Push(msg []byte) error {
	if uint64(len(msg)) > math.MaxUint32 {
		return fmt.Errorf("crashqueue: push: message of %d bytes is too long", len(msg))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	buf := append(binary.LittleEndian.AppendUint32(make([]byte, 0, lenLen+len(msg)+crcLen), uint32(len(msg))), msg...)
	buf = binary.LittleEndian.AppendUint32(buf, crc32.ChecksumIEEE(buf))
	if _, err := s.data.Write(buf); err != nil { // single Write tears at page boundaries
		return fmt.Errorf("crashqueue: push: %w", err)
	}
	s.recs = append(s.recs, slices.Clone(msg))
	return nil
}

// Pop removes and returns the head message, advancing only the in-memory head.
func (s *Store) Pop() ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.recs) == 0 {
		return nil, false, nil
	}
	msg := s.recs[0]
	s.recs[0], s.recs = nil, s.recs[1:]
	s.head++
	return msg, true, nil
}

// Sync fsyncs data, then writes and fsyncs head at offset 0.
func (s *Store) Sync() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bug != BugNoSync {
		if err := s.data.Sync(); err != nil {
			return fmt.Errorf("crashqueue: sync data: %w", err)
		}
	}
	_, err := s.headFile.WriteAt(binary.LittleEndian.AppendUint64(nil, s.head), 0)
	if err == nil && s.bug != BugPopNoSync {
		err = s.headFile.Sync()
	}
	if err != nil {
		return fmt.Errorf("crashqueue: sync head: %w", err)
	}
	return nil
}

// Close closes both files without fsyncing.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := errors.Join(s.data.Close(), s.headFile.Close()); err != nil {
		return fmt.Errorf("crashqueue: close: %w", err)
	}
	return nil
}

// syncDir fsyncs dir.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
