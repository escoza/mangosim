package mystore

import (
	"errors"
	"testing"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

// TestCrashKV runs the crashtest KV workload: a seeded sequence of puts and
// deletes on the store openCrashKV returns, a power loss at a seeded disk
// operation, a reopen of what survived it, and a check against the model of
// every acked call. A failure line starts with the rule the store broke:
// opens-after-crash, readable-after-crash, prefix-consistency,
// acked-survives, no-resurrection, atomic-batch or writes-after-recovery
// (after a read-back that passed, 3 new puts, Sync, Close and a clean
// reopen must keep both sets).
//
// Off by default, and on only when the store's docs say so: KVStore.Maintain
// (one maintenance pass; "nothing to do" is a nil error), KVWorkload.Reopens
// (clean reopens between operations, at most 64), KVWorkload.CloseDuringReads
// (reads may run while the store closes) and KVStore.Batch (an atomic batch;
// the ops of one batch touch distinct keys and all of them survive together).
//
// Run it natively first, then under the host on many seeds:
//
//	go test -race -count=1 -run '^TestCrashKV$' .
//	eval "$(mangosim env)"
//	MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec "mangosim exec" -run '^TestCrashKV$' .
func TestCrashKV(t *testing.T) {
	crashtest.RunKV(t, crashtest.KVWorkload{Open: openCrashKV})
}

// openCrashKV opens your store on dir with its durable-write option on. Say
// here where the store documents that a write is durable when it returns; if
// it is durable only after a sync call, set KVStore.Sync. Never weaken this
// test to make it pass.
func openCrashKV(dir string) (crashtest.KVStore, error) {
	// TODO(mangosim): open your store on dir, e.g.
	//	opts := mystore.Options{SyncWrites: true}
	//	opts.BlockSize = knob.Choice("block-size", opts.BlockSize, 4<<10, 64<<10) // MANGOSIM_KNOBS=draw tries each per seed (import go.escoza.com/mangosim/mangosim/knob)
	//	db, err := mystore.Open(dir, opts)
	todo := errors.New("TODO(mangosim): fill in openCrashKV in crash_test.go")
	return crashtest.KVStore{
		// TODO(mangosim): db.Put(key, value)
		Put: func(key, value []byte) error { return todo },
		// TODO(mangosim): db.Delete(key)
		Delete: func(key []byte) error { return todo },
		// TODO(mangosim): found is false for an absent key
		Get: func(key []byte) ([]byte, bool, error) { return nil, false, todo },
		// TODO(mangosim): db.Close()
		Close: func() error { return todo },
		// TODO(mangosim): set only when the store's docs promise an atomic
		// batch: a transaction that writes several keys is a Batch —
		// begin, write, commit inside the func; nil runs every write alone.
		// Batch: func(ops []crashtest.KVOp) error {
		// 	return db.Update(func(tx *mystore.Tx) error { ... })
		// },
		// TODO(mangosim): a write of the store's own (a bulk import, a range delete) is one KVWrite on Writes; nil runs none of them.
	}, todo
}
