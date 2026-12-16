// Package kittier2 is the fixture of the crash kit's Tier 2 exec tests
// (exec_kit_tier2_test.go): one file-per-key store, correct by default,
// whose planted bugs the Tier 2 kit surfaces. MANGOSIM_DEMO_BUG selects the
// bug; unset, the store is the correct twin. The workload always runs with
// KVStore.Maintain set, two clean reopens and reads while it closes, so the
// twin passes with all three on and each bug is reachable in a run.
//
// The bugs, one kit surface each:
//
//   - refuse: the 20th store call returns an error on a healthy disk. Only
//     part 4 sees it: a run with no fault that can fail a call fails it;
//     under a fault profile or a plan that holds one, it only ends the
//     workload. A replayed plan whose faults are crash-points alone answers
//     no too, so the failure survives a plan re-run and a shrink.
//   - maintain-breaks-puts: after its first pass the store refuses every
//     Put. Only part 4 sees it, for the same reason.
//   - open-second-fails: the second Open fails; under exec the recovery
//     Open that follows the crash fails the same way, so every seed fails
//     and names opens-after-crash.
//   - maintain-drop-newest: a pass drops every key's file, the newest value
//     included; the workload's later puts cover the keys again, so the loss
//     shows at the recovery check of a seed whose crash cut follows the last
//     pass: fault-fail, acked-survives.
//   - maintain-resurrect: a pass writes a deleted key's old bytes back over
//     the newer value the key holds, so a seed whose crash cut follows the
//     pass loses the newer put: fault-fail, acked-survives.
//   - maintain-late: Put renames its file over the key but never fsyncs the
//     directory, so a power loss loses acked puts (acked-survives); with no
//     crash the check passes, so the bug is fault-fail.
//   - close-loses-last: Close applies every write it buffered but the last,
//     which it drops. The close readers' first reads after Close returned
//     miss the dropped write: stable-fail, acked-survives ("while the store
//     was closing").
//   - close-unmaps: Close unmaps what a running Get reads: after a store
//     value is closed, its Get answers "not found" for a key that is there.
//     Only CloseDuringReads' readers call Get at a Close, so only they
//     catch it: stable-fail, acked-survives ("while the store was closing").
package kittier2

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

// bug is the planted bug MANGOSIM_DEMO_BUG names; "" is the correct twin.
var bug = func() string {
	b := os.Getenv("MANGOSIM_DEMO_BUG")
	if b == "" {
		return ""
	}
	for _, name := range []string{
		"refuse", "maintain-breaks-puts", "open-second-fails", "maintain-drop-newest",
		"maintain-resurrect", "maintain-late", "close-loses-last", "close-unmaps",
	} {
		if b == name {
			return b
		}
	}
	panic("kittier2: unknown MANGOSIM_DEMO_BUG " + b)
}()

// st is the store's shared state; mu guards it. A workload with reopens
// runs several store values over one directory.
var (
	stMu    sync.Mutex
	stBuf   []item // close-loses-last: writes the store acked but has not applied
	stLast  *item  // its newest buffered write, the one Close drops
	stBroke bool   // maintain-breaks-puts: the store refuses every Put
	stBack  []byte // maintain-resurrect: a deleted key's bytes, kept for the pass
	stName  string // its key; "" none
	stCalls int    // every Put, Delete and Maintain, for refuse's 20th
	stSeq   int    // unique temp-file names
)

type item struct {
	key string
	val []byte // nil: a delete
}

// open is KVWorkload.Open.
func open(dir string) (crashtest.KVStore, error) {
	if bug == "open-second-fails" && dirHasData(dir) {
		return crashtest.KVStore{}, errors.New("open " + dir + "/LOCK: busy")
	}
	shut := false // close-unmaps: this store value has been closed
	return crashtest.KVStore{
		Put: func(k, v []byte) error {
			if refused() {
				return errors.New("input/output error")
			}
			if storeBroke() {
				return errors.New("store: compaction left the memtable read-only")
			}
			it := item{key: string(k), val: slices.Clone(v)}
			if bug == "close-loses-last" {
				return buffer(it)
			}
			return apply(dir, it)
		},
		Delete: func(k []byte) error {
			if refused() {
				return errors.New("input/output error")
			}
			if storeBroke() {
				return errors.New("store: compaction left the memtable read-only")
			}
			if bug == "maintain-resurrect" {
				keepDeleted(dir, string(k))
			}
			it := item{key: string(k)}
			if bug == "close-loses-last" {
				return buffer(it)
			}
			return apply(dir, it)
		},
		Get: func(k []byte) ([]byte, bool, error) {
			stMu.Lock()
			unmapped := shut && bug == "close-unmaps"
			buffered := stLast
			stMu.Unlock()
			if unmapped {
				return nil, false, nil // not found, though the key is there
			}
			if bug == "close-loses-last" && buffered != nil && string(k) == buffered.key {
				// The store's own newest write, acked and not yet on disk.
				if buffered.val == nil {
					return nil, false, nil
				}
				return slices.Clone(buffered.val), true, nil
			}
			b, err := os.ReadFile(p(dir, string(k)))
			if os.IsNotExist(err) {
				return nil, false, nil
			}
			if err != nil {
				return nil, false, err
			}
			return b, true, nil
		},
		Close: func() error {
			if err := flush(dir); err != nil {
				return err
			}
			shut = true
			return nil
		},
		Maintain: func() error {
			return maintain(dir)
		},
	}, nil
}

// p is the file of key k in dir.
func p(dir, k string) string { return filepath.Join(dir, k) }

// refused counts one store call and reports whether the refuse bug fails
// it: the 20th, on a healthy disk.
func refused() bool {
	stMu.Lock()
	defer stMu.Unlock()
	stCalls++
	return bug == "refuse" && stCalls == 20
}

// storeBroke reports whether maintain-breaks-puts' pass has run.
func storeBroke() bool {
	stMu.Lock()
	defer stMu.Unlock()
	return bug == "maintain-breaks-puts" && stBroke
}

// syncDir makes dir's entries durable. The maintain-late bug skips it for
// a put's rename only: its acked puts are lost at a power loss, its acked
// deletes stay durable, so the bug breaks one rule and no other.
func syncDir(dir string, put bool) error {
	if bug == "maintain-late" && put {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// apply writes it to the disk the way Put does: a temp file, fsynced,
// renamed over the key, the directory fsynced.
func apply(dir string, it item) error {
	stMu.Lock()
	stSeq++
	tmp := filepath.Join(dir, ".tmp-"+strconv.Itoa(stSeq))
	stMu.Unlock()
	if it.val == nil {
		if err := os.Remove(p(dir, it.key)); err != nil && !os.IsNotExist(err) {
			return err
		}
		return syncDir(dir, false)
	}
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	_, err = f.Write(it.val)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, p(dir, it.key)); err != nil {
		os.Remove(tmp)
		return err
	}
	return syncDir(dir, it.val != nil)
}

// keepDeleted keeps a deleted key's bytes, so the pass can bring it back.
func keepDeleted(dir, k string) {
	stMu.Lock()
	defer stMu.Unlock()
	if b, err := os.ReadFile(p(dir, k)); err == nil {
		stBack, stName = b, k
	} else {
		stBack, stName = nil, ""
	}
}

// maintain is the store's one maintenance pass: a no-op on the correct
// twin, and each maintain bug's payload here. It holds stMu only to decide,
// never across a disk call, which takes it itself (nextSeq).
func maintain(dir string) error {
	stMu.Lock()
	stCalls++
	if bug == "refuse" && stCalls == 20 {
		stMu.Unlock()
		return errors.New("input/output error")
	}
	var back item // maintain-resurrect: the file the pass re-writes, nil none
	switch bug {
	case "maintain-breaks-puts":
		stBroke = true
	case "maintain-drop-newest":
		// The compaction drops every key's file, the newest value included.
		ents, err := os.ReadDir(dir)
		if err != nil {
			stMu.Unlock()
			return err
		}
		stMu.Unlock()
		for _, e := range ents {
			if !strings.HasPrefix(e.Name(), ".") {
				if err := os.Remove(p(dir, e.Name())); err != nil {
					return err
				}
			}
		}
		return nil
	case "maintain-resurrect":
		if stName != "" {
			back = item{key: stName, val: stBack}
			stName, stBack = "", nil
		}
	}
	stMu.Unlock()
	if back.key != "" {
		return apply(dir, back)
	}
	return nil
}

// dirHasData reports whether dir holds a database file, so the second Open
// can fail on it.
func dirHasData(dir string) bool {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), ".") {
			return true
		}
	}
	return false
}

// buffer is close-loses-last's Put and Delete: the write is acked and kept
// in memory, the newest apart, so Close can drop it.
func buffer(it item) error {
	stMu.Lock()
	defer stMu.Unlock()
	if stLast != nil {
		stBuf = append(stBuf, *stLast)
	}
	stLast = &it
	return nil
}

// flush is close-loses-last's Close: every buffered write but the newest
// reaches the disk; the newest is dropped, though the store acked it. It
// holds stMu only to take the buffer, never across a disk call, which
// takes it itself (nextSeq).
func flush(dir string) error {
	stMu.Lock()
	if bug != "close-loses-last" {
		stMu.Unlock()
		return nil
	}
	buf := stBuf
	stBuf = nil
	stLast = nil
	stMu.Unlock()
	for _, it := range buf {
		if err := apply(dir, it); err != nil {
			return err
		}
	}
	return nil
}

// TestTier2Store runs the kit's Tier 2 workload over the fixture's store:
// a maintenance pass at the seeded points, two clean reopens, and reads
// while the store closes. Unset MANGOSIM_DEMO_BUG is the correct twin.
func TestTier2Store(t *testing.T) {
	crashtest.RunKV(t, crashtest.KVWorkload{
		Open:             open,
		Ops:              80,
		Keys:             8,
		MaxValue:         64,
		Seed:             7,
		Reopens:          2,
		CloseDuringReads: true,
	})
}
