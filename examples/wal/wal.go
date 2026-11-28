// Package wal is gallery example (f): a write-ahead log of
// [length u32][crc32 u32][payload] records with crash recovery. A record is
// acknowledged once a Sync after its Append returned; the invariant is that
// Open returns every acknowledged record byte for byte after a power loss
// with torn writes.
//
// PLANTED BUG (Log.Fixed == false): recovery trusts the length prefix, so a
// torn payload comes back as data and the torn tail stays in place. The fix
// verifies the checksum and truncates at the first bad record.
package wal

import (
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
)

const hdr = 8 // length + crc

// Log is an open log. Fixed selects the checked recovery.
type Log struct {
	Fixed bool     // checked recovery (the fix) when true
	f     *os.File // the log file
}

// Open creates the log in dir if needed, recovers it and returns the
// surviving records.
func Open(dir string, fixed bool) (*Log, [][]byte, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "wal"), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, nil, err
	}
	if err := syncDir(dir); err != nil { // the directory entry must be durable too
		return nil, nil, err
	}
	l := &Log{Fixed: fixed, f: f}
	recs, err := l.recover()
	return l, recs, err
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (l *Log) recover() ([][]byte, error) {
	st, err := l.f.Stat()
	if err != nil {
		return nil, err
	}
	buf := make([]byte, st.Size())
	if _, err := l.f.ReadAt(buf, 0); err != nil && len(buf) > 0 {
		return nil, err
	}
	var recs [][]byte
	off := 0
	for off+hdr <= len(buf) {
		n := int(binary.LittleEndian.Uint32(buf[off:]))
		if n == 0 || off+hdr+n > len(buf) {
			break
		}
		payload := buf[off+hdr : off+hdr+n]
		if l.Fixed && crc32.ChecksumIEEE(payload) != binary.LittleEndian.Uint32(buf[off+4:]) {
			break
		}
		recs = append(recs, append([]byte(nil), payload...))
		off += hdr + n
	}
	if l.Fixed && off < len(buf) { // drop the torn tail so appends continue from the last good record
		if err := l.f.Truncate(int64(off)); err != nil {
			return nil, err
		}
		if err := l.f.Sync(); err != nil {
			return nil, err
		}
	}
	return recs, nil
}

// Sync makes every appended record durable.
func (l *Log) Sync() error { return l.f.Sync() }

// Append writes one record at the end of the file (not yet durable).
func (l *Log) Append(payload []byte) error {
	st, err := l.f.Stat()
	if err != nil {
		return err
	}
	rec := make([]byte, hdr+len(payload))
	binary.LittleEndian.PutUint32(rec, uint32(len(payload)))
	binary.LittleEndian.PutUint32(rec[4:], crc32.ChecksumIEEE(payload))
	copy(rec[hdr:], payload)
	_, err = l.f.WriteAt(rec, st.Size())
	return err
}
