package mystore

import (
	"errors"
	"testing"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

// TestCrashLog runs the crashtest append-log workload: a seeded sequence of
// appends (and Syncs when LogStore.Sync is set) on the store openCrashLog
// returns, a power loss at a seeded disk operation, a reopen of what survived
// it, and a check against the model of every acked call. A failure line starts
// with the rule the store broke: opens-after-crash, readable-after-crash,
// prefix-consistency, acked-survives or writes-after-recovery (after a
// read-back that passed, 3 new appends, Sync, Close and a clean reopen must
// keep both sets).
//
// Run it natively first, then under the host on many seeds:
//
//	go test -race -count=1 -run '^TestCrashLog$' .
//	eval "$(mangosim env)"
//	MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec "mangosim exec" -run '^TestCrashLog$' .
func TestCrashLog(t *testing.T) {
	// Records are at most MaxValue bytes; 0 means 512 (at most 1048576). To
	// reach bugs only a larger record exposes, such as a segment roll, set it:
	//	crashtest.RunLog(t, crashtest.LogWorkload{Open: openCrashLog, MaxValue: 1 << 20})
	crashtest.RunLog(t, crashtest.LogWorkload{Open: openCrashLog})
}

// openCrashLog opens your store on dir with its durable-write option on. Say
// here where the store documents that an append is durable when it returns; if
// it is durable only after a sync call, set LogStore.Sync. Never weaken this
// test to make it pass.
func openCrashLog(dir string) (crashtest.LogStore, error) {
	// TODO(mangosim): open your store on dir, e.g.
	//	opts := mystore.Options{SyncWrites: true}
	//	opts.BlockSize = knob.Choice("block-size", opts.BlockSize, 4<<10, 64<<10) // MANGOSIM_KNOBS=draw tries each per seed (import go.escoza.com/mangosim/mangosim/knob)
	//	db, err := mystore.Open(dir, opts)
	todo := errors.New("TODO(mangosim): fill in openCrashLog in crash_test.go")
	return crashtest.LogStore{
		// TODO(mangosim): db.Append(rec)
		Append: func(rec []byte) error { return todo },
		// TODO(mangosim): every record in append order
		Records: func() ([][]byte, error) { return nil, todo },
		// TODO(mangosim): db.Close()
		Close: func() error { return todo },
		// Optional: set Sync when the store is durable only after a sync call.
		// Sync: func() error { return db.Sync() },
		// Optional: set Maintain when the store compacts or merges on its own;
		// a pass with nothing to do is a nil error.
		// Maintain: func() error { return db.Compact() },
	}, todo
}
