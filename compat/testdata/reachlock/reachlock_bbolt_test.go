// reachlock_bbolt_test.go is the guest test of the bbolt lock overlays
// (bolt_wasip1.go of the v1.4.0 and v1.3.12 entries): TestReachFixBBoltLock,
// TestReachFixBBoltReadOnlyLock and TestReachFixBBoltReadOnlyVersusWriter
// copy it into a probe module over the module's public API. bbolt's own tests
// cannot check the lock in one guest: the ones that open a locked file twice
// (cmd/bbolt's sanity tests) run a second process, which wasip1 has none of,
// and TestOpen_MultipleGoroutines opens from goroutines that wait for the
// lock to be released. So: a second read-write open of an open database is
// refused while the first holds the lock, and allowed after the first closes;
// so is a read-only one, whose shared lock conflicts with the writer's
// exclusive one;
// a read-only open shares the lock (two read-only opens hold it at once, a
// read-write one times out while a reader holds it, and one succeeds once the
// readers close; a read-only one times out while a writer holds it, and
// succeeds once the writer closes); and (v1.3.12 only, where the constant
// bounds the slice over a page's value) a value past 386's maxAllocSize
// (256 MiB; wasm's int is 64-bit) is stored and read back whole.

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
	// A read-only open takes the shared lock, and the shared lock conflicts
	// with the exclusive one the first open holds: refused with ErrTimeout,
	// never granted beside it.
	if _, err := bolt.Open(path, 0600, &bolt.Options{Timeout: time.Second, ReadOnly: true}); !errors.Is(err, bolt.ErrTimeout) {
		t.Fatalf("read-only Open while the first holds the lock: %v, want ErrTimeout", err)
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

// TestReachBboltReadOnlyLock: a read-only open takes the shared lock, as
// goleveldb's TestFileStorage_ReadOnlyLocking checks for its storage. Two
// read-only opens of one database hold the lock at once, a read-write open
// with a timeout is refused with ErrTimeout while a reader holds it (one
// reader closing leaves the other's lock held), and one succeeds once both
// close: a read-only Close unlocks by closing the file (upstream's close
// calls funlock for a read-write database only). The read-only opens carry a
// Timeout too, so a lock that did not share would answer ErrTimeout at the
// second open instead of retrying forever.
func TestReachBboltReadOnlyLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	db, err := bolt.Open(path, 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	r1, err := bolt.Open(path, 0600, &bolt.Options{ReadOnly: true, Timeout: time.Second})
	if err != nil {
		t.Fatalf("first read-only Open: %v", err)
	}
	r2, err := bolt.Open(path, 0600, &bolt.Options{ReadOnly: true, Timeout: time.Second})
	if err != nil {
		t.Fatalf("second read-only Open while the first holds the lock: %v, want nil", err)
	}
	if _, err := bolt.Open(path, 0600, &bolt.Options{Timeout: 200 * time.Millisecond}); !errors.Is(err, bolt.ErrTimeout) {
		t.Fatalf("read-write Open while both readers hold the lock: %v, want ErrTimeout", err)
	}
	if err := r1.Close(); err != nil {
		t.Fatalf("first reader Close: %v", err)
	}
	if _, err := bolt.Open(path, 0600, &bolt.Options{Timeout: 200 * time.Millisecond}); !errors.Is(err, bolt.ErrTimeout) {
		t.Fatalf("read-write Open while the second reader still holds the lock: %v, want ErrTimeout", err)
	}
	if err := r2.Close(); err != nil {
		t.Fatalf("second reader Close: %v", err)
	}
	db, err = bolt.Open(path, 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		t.Fatalf("read-write Open after the readers closed: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestReachBboltReadOnlyVersusWriter: the shared lock of a read-only open
// conflicts with the exclusive lock a read-write database holds, as on Linux,
// so a read-only Open with a Timeout is refused with ErrTimeout while the
// writer is open, and succeeds once the writer has closed. A host flock that
// granted the shared lock beside the exclusive one would answer the refused
// Open with nil.
func TestReachBboltReadOnlyVersusWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	db, err := bolt.Open(path, 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := bolt.Open(path, 0600, &bolt.Options{ReadOnly: true, Timeout: 200 * time.Millisecond}); !errors.Is(err, bolt.ErrTimeout) {
		t.Fatalf("read-only Open while the writer holds the lock: %v, want ErrTimeout", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := bolt.Open(path, 0600, &bolt.Options{ReadOnly: true, Timeout: time.Second})
	if err != nil {
		t.Fatalf("read-only Open after the writer closed: %v", err)
	}
	if err := r.Close(); err != nil {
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
