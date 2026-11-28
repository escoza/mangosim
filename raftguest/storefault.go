package main

import (
	"fmt"
	"io"
	"sync"
	"syscall"

	"github.com/hashicorp/raft"
)

// Store fault modes for -storefault (the targeted search of
// the research notes): fail the first StoreLogs after a
// DeleteRange that truncates the log's suffix, which is a follower
// clearing conflicting entries in appendEntries (raft.go DeleteRange, then
// StoreLogs; on that error raft returns before setLastLog).
const (
	storeFaultOff      = ""         // no wrapper
	storeFaultOnce     = "once"     // only that StoreLogs fails and writes nothing; later writes go through. The rollback of a failed write is faithful to raft-boltdb (one tx under defer Rollback) and to raft-wal (the writer state is restored). Only bolt and the in-repo store then accept a later batch past the hole; raft-wal refuses it as non-monotonic.
	storeFaultFailStop = "failstop" // that StoreLogs and every later write fail until restart (the in-repo store's fail-stop after a write error)
	storeFaultObserve  = "observe"  // the causal control: the same wrapper, calls and trace lines, but the write goes through
)

// checkStoreFault validates the -storefault value.
func checkStoreFault(mode string) error {
	switch mode {
	case storeFaultOff, storeFaultOnce, storeFaultFailStop, storeFaultObserve:
		return nil
	}
	return fmt.Errorf("storefault: unknown mode %q (want once, failstop or observe)", mode)
}

// errStoreFault is the injected error. It wraps EIO, so it reads as a disk
// error to anything that classifies errors by errno.
var errStoreFault = fmt.Errorf("storefault: injected StoreLogs failure after a suffix DeleteRange: %w", syscall.EIO)

// faultStore is the raft-facing log and stable store with the -storefault
// injection; the guest's dump keeps reading the store underneath.
type faultStore struct {
	raft.LogStore
	raft.StableStore
	mode  string     // storeFaultOnce, storeFaultFailStop or storeFaultObserve
	out   io.Writer  // trace sink for STOREFAULT lines
	mu    sync.Mutex // guards armed, del and dead
	armed bool       // true = the next StoreLogs fails
	del   [2]uint64  // the suffix DeleteRange that armed the fault (min, max); zero value {0, 0} = none yet, read only while armed
	dead  bool       // failstop only: true after the injection, every write fails
}

// withStoreFault wraps logs and stable for mode; storeFaultOff returns
// them unwrapped.
func withStoreFault(mode string, logs raft.LogStore, stable raft.StableStore, out io.Writer) (raft.LogStore, raft.StableStore) {
	if mode == storeFaultOff {
		return logs, stable
	}
	f := &faultStore{LogStore: logs, StableStore: stable, mode: mode, out: out}
	return f, f
}

func (f *faultStore) StoreLog(l *raft.Log) error { return f.StoreLogs([]*raft.Log{l}) }

func (f *faultStore) StoreLogs(logs []*raft.Log) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dead {
		return errStoreFault
	}
	if f.armed && len(logs) > 0 {
		f.armed = false
		f.dead = f.mode == storeFaultFailStop
		fmt.Fprintf(f.out, "STOREFAULT %s storelogs %d..%d after delete %d..%d\n",
			f.mode, logs[0].Index, logs[len(logs)-1].Index, f.del[0], f.del[1])
		if f.mode != storeFaultObserve {
			return errStoreFault
		}
	}
	// A batch that starts past last+1 would leave a hole in the store: the
	// state the search looks for (raft accepted it against a stale
	// in-memory last index). It is only traced; the store takes it as is.
	if len(logs) > 0 {
		last, err := f.LogStore.LastIndex()
		if err != nil {
			return fmt.Errorf("storefault: last index: %w", err)
		}
		if last > 0 && logs[0].Index > last+1 {
			fmt.Fprintf(f.out, "STOREFAULT hole %d..%d storelogs %d..%d\n",
				last+1, logs[0].Index-1, logs[0].Index, logs[len(logs)-1].Index)
		}
	}
	return f.LogStore.StoreLogs(logs)
}

// DeleteRange arms the fault when it succeeds and removes a suffix that
// leaves a non-empty prefix: compaction keeps trailing logs (max < last),
// and a snapshot install removes the whole log (min == first).
func (f *faultStore) DeleteRange(min, max uint64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dead {
		return errStoreFault
	}
	first, err := f.LogStore.FirstIndex()
	if err != nil {
		return fmt.Errorf("storefault: first index: %w", err)
	}
	last, err := f.LogStore.LastIndex()
	if err != nil {
		return fmt.Errorf("storefault: last index: %w", err)
	}
	if err := f.LogStore.DeleteRange(min, max); err != nil {
		return err
	}
	if max >= last && min > first {
		f.armed, f.del = true, [2]uint64{min, max}
	}
	return nil
}

func (f *faultStore) Set(key, val []byte) error {
	if f.isDead() {
		return errStoreFault
	}
	return f.StableStore.Set(key, val)
}

func (f *faultStore) SetUint64(key []byte, val uint64) error {
	if f.isDead() {
		return errStoreFault
	}
	return f.StableStore.SetUint64(key, val)
}

func (f *faultStore) isDead() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dead
}
