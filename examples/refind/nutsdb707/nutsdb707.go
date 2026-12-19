// Package nutsdb707 re-finds github.com/nutsdb/nutsdb issue 707 with
// crashtest.CrashRecover: recovery drops the first entry of an acknowledged,
// fsynced transaction that follows an uncommitted tail left by a transaction
// split across a data-file rotation (demo.sh in this directory runs the bug
// and fixed builds with one command).
package nutsdb707

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/nutsdb/nutsdb"
)

const (
	bucket = "b"

	// PostKey is the key of the transaction Recover commits after the power
	// loss: the bug drops the first entry of such a transaction.
	PostKey = "post/0"

	// numTxs is how many acknowledged 3-key transactions Write commits.
	numTxs = 16

	// segmentSize is the store's segment size in bytes: 4 KiB, so that a
	// 3-key transaction splits across a data-file rotation.
	segmentSize = 4096

	// syncEnable is nutsdb's documented durable setting (options.go:91-94:
	// "if SyncEnable is true, slower but persistent").
	syncEnable = true
)

// open opens the store in dir with the durable setting and the small segments.
func open(dir string) (*nutsdb.DB, error) {
	return nutsdb.Open(
		nutsdb.DefaultOptions,
		nutsdb.WithDir(dir),
		nutsdb.WithSyncEnable(syncEnable),
		nutsdb.WithSegmentSize(segmentSize),
	)
}

// put commits one transaction that sets every key of keys to val.
func put(db *nutsdb.DB, keys []string, val []byte) error {
	return db.Update(func(tx *nutsdb.Tx) error {
		for _, k := range keys {
			if err := tx.Put(bucket, []byte(k), val, 0); err != nil {
				return err
			}
		}
		return nil
	})
}

// txKeys returns the three keys of transaction i.
func txKeys(i int) []string {
	return []string{
		fmt.Sprintf("t%02d/0", i),
		fmt.Sprintf("t%02d/1", i),
		fmt.Sprintf("t%02d/2", i),
	}
}

// syncTree fsyncs every file and directory under dir once after the bucket
// setup, and fails on the first error (a sync that did not happen would
// weaken the isolation silently). In v1.1.1-0.20261003025722-a74d70d521f7
// BucketManager did not fsync bucket.Meta on bucket creation (a separate gap
// fixed in d81dbbcad5d0); syncing the empty bucket once isolates issue 707
// without syncing any workload tx.
func syncTree(dir string) error {
	return filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		err = f.Sync()
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		return err
	})
}

// Write creates the bucket, syncs the tree once, and commits numTxs
// acknowledged 3-key transactions across the small segments, calling ack for
// every key once its transaction is committed.
func Write(dir string, ack func(key string)) error {
	db, err := open(dir)
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}
	if err := db.Update(func(tx *nutsdb.Tx) error {
		return tx.NewBucket(nutsdb.DataStructureBTree, bucket)
	}); err != nil {
		_ = db.Close()
		return fmt.Errorf("create bucket: %w", err)
	}
	if err := syncTree(dir); err != nil {
		_ = db.Close()
		return fmt.Errorf("sync the tree after the bucket setup: %w", err)
	}
	for i := 0; i < numTxs; i++ {
		keys := txKeys(i)
		if err := put(db, keys, bytes.Repeat([]byte{'v'}, 600+97*(i%7))); err != nil {
			_ = db.Close()
			return fmt.Errorf("put tx %d: %w", i, err)
		}
		for _, k := range keys {
			ack(k)
		}
	}
	if err := db.Close(); err != nil {
		return fmt.Errorf("close after the transactions: %w", err)
	}
	return nil
}

// Recover reopens the store in dir, commits one more acknowledged transaction
// (PostKey), closes cleanly, reopens, and returns the keys of acked, PostKey
// last, that the store does not hold.
func Recover(dir string, acked []string) (lost []string, err error) {
	db, err := open(dir)
	if err != nil {
		return nil, fmt.Errorf("open after the power loss: %w", err)
	}
	if err := put(db, []string{PostKey}, []byte("p")); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("post-crash put: %w", err)
	}
	if err := db.Close(); err != nil {
		return nil, fmt.Errorf("close after post-crash put: %w", err)
	}
	if db, err = open(dir); err != nil {
		return nil, fmt.Errorf("reopen: %w", err)
	}
	defer db.Close()
	want := append(acked, PostKey)
	for i := 0; i < len(want); i++ {
		k := want[i]
		err := db.View(func(tx *nutsdb.Tx) error {
			_, err := tx.Get(bucket, []byte(k))
			return err
		})
		if err != nil {
			lost = append(lost, k)
		}
	}
	return lost, nil
}
