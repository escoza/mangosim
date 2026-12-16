// Package kitreadable is the fixture of the readable-after-crash rule's exec
// test (exec_kit_test.go TestExecKitReadable): a file-per-key store whose Put
// makes the key's name durable but returns before the value's bytes are
// durable, so a power loss leaves a value file torn, and whose Get verifies a
// length-and-checksum envelope and answers a torn file with an error. The
// store always opens, so a run that fails on the rule fails on the read, not
// on the open: what survived is there and cannot be read.
//
// A new fixture directory, not a file beside the existing exec fixtures:
// their traces are frozen, and a guest there that changes its disk
// operations moves them.
package kitreadable

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

// envelope is v as the store keeps it: its length, then v, then the checksum
// of v. Get reads the length, takes the file at its word, and refuses a file
// that holds fewer bytes or a wrong checksum: a record the power cut left
// torn is an error to read, not bytes to hand back.
func envelope(v []byte) []byte {
	b := binary.LittleEndian.AppendUint32(nil, uint32(len(v)))
	b = append(b, v...)
	return binary.LittleEndian.AppendUint32(b, crc32.ChecksumIEEE(v))
}

// TestReadableStore runs RunKV over the torn-read store. Sync is nil: the
// store's contract says a Put is durable when it returns, and the planted bug
// breaks exactly that — the name is fsynced, the data is not. A crash after a
// page write of the data leaves the file at a kept prefix of the pages, so
// the reopened store opens fine and the key's read comes back an error: the
// kit's readable-after-crash. A delete is durable when it returns (the
// directory is fsynced), so no run breaks another rule: the failing seeds of
// a seeds run fail on this rule alone.
func TestReadableStore(t *testing.T) {
	crashtest.RunKV(t, crashtest.KVWorkload{
		Ops:      40,
		Keys:     4,
		MaxValue: 16 << 10, // four 4 KiB pages: a cut inside the write leaves a prefix
		Open: func(dir string) (crashtest.KVStore, error) {
			p := func(k []byte) string { return filepath.Join(dir, string(k)) }
			return crashtest.KVStore{
				Put: func(k, v []byte) error {
					// The name is durable before the data is written, so a
					// reopened store always holds the key it acked — and
					// cannot read it when a crash cut the write.
					if _, err := os.Stat(p(k)); errors.Is(err, os.ErrNotExist) {
						f, err := os.Create(p(k))
						if err != nil {
							return err
						}
						if err := f.Sync(); err != nil {
							f.Close()
							return err
						}
						f.Close()
					}
					// The bug: the value is written and Put returns nil
					// with no fsync, so the bytes are not durable.
					return os.WriteFile(p(k), envelope(v), 0o644)
				},
				Delete: func(k []byte) error {
					if err := os.Remove(p(k)); err != nil && !errors.Is(err, os.ErrNotExist) {
						return err
					}
					return syncReadableDir(dir)
				},
				Get: func(k []byte) ([]byte, bool, error) {
					b, err := os.ReadFile(p(k))
					if errors.Is(err, os.ErrNotExist) {
						return nil, false, nil
					}
					if err != nil {
						return nil, false, err
					}
					if len(b) < 8 {
						return nil, false, fmt.Errorf("read %s: torn record: %d bytes, shorter than the envelope", p(k), len(b))
					}
					n := binary.LittleEndian.Uint32(b)
					if len(b) != int(n)+8 {
						return nil, false, fmt.Errorf("read %s: torn record: %d bytes, its envelope says %d", p(k), len(b), n+8)
					}
					v := b[4 : 4+n]
					if crc32.ChecksumIEEE(v) != binary.LittleEndian.Uint32(b[4+n:]) {
						return nil, false, fmt.Errorf("read %s: torn record: the checksum does not match", p(k))
					}
					return append([]byte(nil), v...), true, nil
				},
				Close: func() error { return nil },
			}, nil
		},
	})
}

// syncReadableDir fsyncs the directory dir, so a name change is durable.
func syncReadableDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
