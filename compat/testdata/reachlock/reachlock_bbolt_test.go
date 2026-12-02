// reachlock_bbolt_test.go is the guest test of the bbolt lock overlays
// (bolt_wasip1.go of the v1.4.0 and v1.3.12 entries): TestReachFixBBoltLock
// copies it into a probe module over the module's public API. bbolt's own
// tests cannot check the lock in one guest: the ones that open a locked
// file twice (cmd/bbolt's sanity tests) run a second process, which wasip1
// has none of, and TestOpen_MultipleGoroutines opens from goroutines that
// wait for the lock to be released. So: a second read-write open of an open
// database is refused while the first holds the lock, and allowed after the
// first closes; and (v1.3.12 only, where the constant bounds the slice over
// a page's value) a value past 386's maxAllocSize (256 MiB; wasm's int is
// 64-bit) is stored and read back whole.

package main

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func TestReachBboltLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	db, err := bolt.Open(path, 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	_, err = bolt.Open(path, 0600, &bolt.Options{Timeout: time.Second})
	if !errors.Is(err, bolt.ErrTimeout) {
		t.Fatalf("second Open while the first holds the lock: %v, want ErrTimeout", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = bolt.Open(path, 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		t.Fatalf("Open after the first closed: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestReachBboltAllocSize(t *testing.T) {
	key := []byte("k")
	value := make([]byte, 1<<28) // 256 MiB
	path := filepath.Join(t.TempDir(), "db")
	db, err := bolt.Open(path, 0600, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists([]byte("data"))
		if err != nil {
			return err
		}
		return b.Put(key, value)
	}); err != nil {
		t.Fatal(err)
	}
	var got []byte
	if err := db.View(func(tx *bolt.Tx) error {
		got = tx.Bucket([]byte("data")).Get(key)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(value) {
		t.Fatalf("read back %d bytes, want %d", len(got), len(value))
	}
}
