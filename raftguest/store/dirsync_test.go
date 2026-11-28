package store

import (
	"errors"
	"fmt"
	"syscall"
	"testing"

	"github.com/hashicorp/raft"
)

// TestCompactionDirSyncFailureIsFailStop: the directory fsync after the
// compaction's rename fails. The rename may not be durable and the store's
// handle is on the unlinked file, so an append after the failure could be
// lost on restart. The store must stop: no later write is acknowledged, and
// a restart replays every acknowledged record with no hole — with the
// rename still live (a restart, no power loss) and with the power lost
// before any directory fsync committed it (the model's crash undoes the
// rename, so the old file is "wal" again).
func TestCompactionDirSyncFailureIsFailStop(t *testing.T) {
	for _, powerLost := range []bool{false, true} {
		t.Run(fmt.Sprint("powerLost=", powerLost), func(t *testing.T) {
			d := newDiskFS(t)
			s := d.open("/data")
			dirSyncs := 0
			d.failDirSync = func(dir string) bool {
				if dir != "/data" {
					t.Errorf("directory fsync of %q, want %q", dir, "/data")
				}
				dirSyncs++
				return true
			}
			var acked []uint64
			var failedAt uint64
			for i := uint64(1); i < 200 && failedAt == 0; i++ {
				err := s.StoreLogs([]*raft.Log{entry(i, 1)})
				switch {
				case err == nil:
					acked = append(acked, i)
				case errors.Is(err, ErrFailStop) && errors.Is(err, syscall.EIO):
					failedAt = i
				default:
					t.Fatalf("append %d: err %v", i, err)
				}
			}
			if failedAt == 0 {
				t.Fatal("compaction never ran")
			}
			if dirSyncs != 1 {
				t.Fatalf("%d directory fsyncs, want 1", dirSyncs)
			}
			// Nothing after the failure is acknowledged, and nothing is
			// written, even though the directory fsync would now succeed.
			d.failDirSync = nil
			size := s.size
			refused := map[string]func() error{
				"StoreLogs":   func() error { return s.StoreLogs([]*raft.Log{entry(failedAt+1, 1)}) },
				"SetUint64":   func() error { return s.SetUint64([]byte("CurrentTerm"), 2) },
				"Set":         func() error { return s.Set([]byte("k"), []byte("v")) },
				"DeleteRange": func() error { return s.DeleteRange(1, 1) },
			}
			for name, call := range refused {
				if err := call(); !errors.Is(err, ErrFailStop) || !errors.Is(err, syscall.EIO) {
					t.Errorf("%s after the failed directory fsync: err %v, want the sticky ErrFailStop", name, err)
				}
			}
			if s.size != size {
				t.Errorf("store size moved from %d to %d after the failure", size, s.size)
			}
			s.Close()

			if powerLost {
				// The journal never committed the rename, so the crash undoes
				// it: the old file is "wal" again. The failing append was
				// fsynced into it before the compaction began, so it is
				// durable there too.
				d.powerLoss(nil)
			}
			s2 := d.open("/data")
			defer s2.Close()
			for _, i := range acked {
				var l raft.Log
				if err := s2.GetLog(i, &l); err != nil || l.Term != 1 {
					t.Fatalf("acknowledged entry %d lost on replay: %v %+v (%s)", i, err, l, s2.Recovered)
				}
			}
			// The failing append is there (it was durable before the
			// compaction began); no refused write is.
			if first, last := idx(s2); first != 1 || last != failedAt {
				t.Fatalf("first/last %d/%d after replay, want 1/%d (%s)", first, last, failedAt, s2.Recovered)
			}
			if v, _ := s2.GetUint64([]byte("CurrentTerm")); v != 0 {
				t.Fatalf("refused term %d replayed", v)
			}
			if _, err := s2.Get([]byte("k")); err == nil {
				t.Fatal("refused Set replayed")
			}
			if err := s2.StoreLogs([]*raft.Log{entry(failedAt+1, 1)}); err != nil {
				t.Fatalf("append after restart: %v", err)
			}
		})
	}
}

func idx(s *Store) (first, last uint64) {
	first, _ = s.FirstIndex()
	last, _ = s.LastIndex()
	return
}
