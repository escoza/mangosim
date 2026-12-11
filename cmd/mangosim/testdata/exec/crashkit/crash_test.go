// Package crashkit is the fixture of the crash kit's exec tests
// (exec_kit_test.go): a store that keeps its data in memory and ignores the
// directory RunKV opens it on, a Sync store whose write path fails once
// and whose Close keeps what no Sync acked off the disk, and a crash-correct
// file-per-key store whose Delete of an absent key touches no disk.
package crashkit

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

// mem is the in-memory store's data, shared by the store's Opens: the
// directory is never written.
var (
	memMu sync.Mutex
	mem   = map[string][]byte{}
)

// TestInMemoryStore runs RunKV over a store that ignores its directory. It
// passes natively and with faults off; under CrashSeeded the scope counts
// no disk operation, so there is nothing to crash after.
func TestInMemoryStore(t *testing.T) {
	crashtest.RunKV(t, crashtest.KVWorkload{
		Ops: 20,
		Open: func(string) (crashtest.KVStore, error) {
			return crashtest.KVStore{
				Put: func(k, v []byte) error {
					memMu.Lock()
					defer memMu.Unlock()
					mem[string(k)] = slices.Clone(v)
					return nil
				},
				Delete: func(k []byte) error {
					memMu.Lock()
					defer memMu.Unlock()
					delete(mem, string(k))
					return nil
				},
				Get: func(k []byte) ([]byte, bool, error) {
					memMu.Lock()
					defer memMu.Unlock()
					v, ok := mem[string(k)]
					return slices.Clone(v), ok, nil
				},
				Close: func() error { return nil },
			}, nil
		},
	})
}

// TestSyncStoreEarlyError runs RunKV over a file-per-key Sync store whose
// 10th store call (Put, Delete or Sync) fails, as an injected disk fault
// makes it, and whose Close drops what no Sync acked: durability is at
// Sync, not at Close. The workload ends at the failure with writes no Sync
// acked, which a correct run does not require. Each file is written in the
// open, so a power loss between its creation and its write leaves a torn
// value: a real crash bug the crash cuts find.
func TestSyncStoreEarlyError(t *testing.T) {
	crashtest.RunKV(t, crashtest.KVWorkload{
		Ops:      40,
		Keys:     4,
		MaxValue: 64,
		Seed:     7,
		Open: func(dir string) (crashtest.KVStore, error) {
			type item struct {
				k string // the store key
				v []byte // the value; nil: a delete
			}
			var buf []item // what no Sync acked yet
			calls := 0
			p := func(k string) string { return filepath.Join(dir, k) }
			return crashtest.KVStore{
				Put: func(k, v []byte) error {
					calls++
					if calls == 10 {
						return errors.New("input/output error")
					}
					buf = append(buf, item{k: string(k), v: slices.Clone(v)})
					return nil
				},
				Delete: func(k []byte) error {
					calls++
					if calls == 10 {
						return errors.New("input/output error")
					}
					buf = append(buf, item{k: string(k)})
					return nil
				},
				Sync: func() error {
					calls++
					if calls == 10 {
						return errors.New("input/output error")
					}
					for _, it := range buf {
						if it.v == nil {
							if err := os.Remove(p(it.k)); err != nil && !os.IsNotExist(err) {
								return err
							}
							continue
						}
						f, err := os.Create(p(it.k))
						if err != nil {
							return err
						}
						if _, err := f.Write(it.v); err != nil {
							f.Close()
							return err
						}
						if err := f.Sync(); err != nil {
							f.Close()
							return err
						}
						if err := f.Close(); err != nil {
							return err
						}
					}
					if d, err := os.Open(dir); err == nil {
						_ = d.Sync()
						_ = d.Close()
					}
					buf = nil
					return nil
				},
				Get: func(k []byte) ([]byte, bool, error) {
					b, err := os.ReadFile(p(string(k)))
					if os.IsNotExist(err) {
						return nil, false, nil
					}
					return b, err == nil, err
				},
				Close: func() error {
					buf = nil // what no Sync acked is dropped
					return nil
				},
			}, nil
		},
	})
}

// TestFilePerKeyStore runs RunKV over a crash-correct file-per-key store
// without Sync whose Delete of an absent key touches no disk: it removes
// nothing and returns nil, so a workload of only Deletes of keys never put
// changes nothing on the directory. Put writes the value to a temporary
// file, fsyncs it, renames it over the key's name and fsyncs the directory
// before it returns, so a power loss leaves a key's file absent or whole.
// At Ops: 1 the generator's forced Put is the whole workload, so every seed
// writes and the crash scope counts candidates (fix round 2's probe shape:
// when the forced Put fired only on all-Sync lists, the seeds whose one draw
// was a Delete wrote nothing and failed as vacuous).
func TestFilePerKeyStore(t *testing.T) {
	crashtest.RunKV(t, crashtest.KVWorkload{
		Ops:      1,
		Keys:     4,
		MaxValue: 64,
		Open: func(dir string) (crashtest.KVStore, error) {
			p := func(k []byte) string { return filepath.Join(dir, string(k)) }
			return crashtest.KVStore{
				Put: func(k, v []byte) error {
					f, err := os.CreateTemp(dir, ".tmp-*")
					if err != nil {
						return err
					}
					name := f.Name()
					_, err = f.Write(v)
					if err == nil {
						err = f.Sync()
					}
					if cerr := f.Close(); err == nil {
						err = cerr
					}
					if err != nil {
						os.Remove(name)
						return err
					}
					if err := os.Rename(name, p(k)); err != nil {
						os.Remove(name)
						return err
					}
					return syncKitDir(dir)
				},
				Delete: func(k []byte) error {
					err := os.Remove(p(k))
					if os.IsNotExist(err) {
						return nil // absent: nothing on the disk changed
					}
					if err != nil {
						return err
					}
					return syncKitDir(dir)
				},
				Get: func(k []byte) ([]byte, bool, error) {
					b, err := os.ReadFile(p(k))
					if os.IsNotExist(err) {
						return nil, false, nil
					}
					if err != nil {
						return nil, false, err
					}
					return b, true, nil
				},
				Close: func() error { return nil },
			}, nil
		},
	})
}

// syncKitDir fsyncs the directory dir, so a file's name is durable.
func syncKitDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
