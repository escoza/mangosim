package store

import (
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"syscall"
	"testing"

	"github.com/hashicorp/raft"

	"go.escoza.com/mangosim/disk"
)

func mustOpen(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func entry(i, term uint64) *raft.Log {
	return &raft.Log{Index: i, Term: term, Data: []byte(fmt.Sprint("d", i))}
}

// TestFailedFsyncIsSticky: after one failed fsync every later mutating call
// returns the sticky error (wrapping the first EIO), memory does not serve
// the failed or refused data, the failed record is cut from the file, and
// nothing is written after it.
func TestFailedFsyncIsSticky(t *testing.T) {
	d := newDiskFSMode(t, disk.FsyncErrLinux)
	s := d.open("/data")
	for i := uint64(1); i <= 3; i++ {
		if err := s.StoreLogs([]*raft.Log{entry(i, 1)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetUint64([]byte("CurrentTerm"), 1); err != nil {
		t.Fatal(err)
	}
	d.failWAL = "fsync"
	err := s.StoreLogs([]*raft.Log{entry(4, 1)})
	if !errors.Is(err, syscall.EIO) || !errors.Is(err, ErrFailStop) {
		t.Fatalf("failed fsync: err %v, want ErrFailStop wrapping EIO", err)
	}
	end := s.size // the failed record is cut from the file
	if got := d.size(t, "/data/wal"); got != end {
		t.Fatalf("file size %d after the failed record, want %d (the record cut)", got, end)
	}
	// The disk works again (the fault is spent), yet the store stays stopped.
	calls := map[string]func() error{
		"StoreLogs retry": func() error { return s.StoreLogs([]*raft.Log{entry(4, 1)}) },
		"StoreLogs next":  func() error { return s.StoreLogs([]*raft.Log{entry(4, 2), entry(5, 2)}) },
		"SetUint64":       func() error { return s.SetUint64([]byte("CurrentTerm"), 2) },
		"Set":             func() error { return s.Set([]byte("LastVoteCand"), []byte("n1")) },
		"DeleteRange":     func() error { return s.DeleteRange(3, 3) },
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, ErrFailStop) || !errors.Is(err, syscall.EIO) {
			t.Errorf("%s after a failed fsync: err %v, want the sticky ErrFailStop", name, err)
		}
	}
	if got := d.size(t, "/data/wal"); got != end {
		t.Fatalf("file grew to %d past the failed record (end %d)", got, end)
	}
	if last, _ := s.LastIndex(); last != 3 {
		t.Fatalf("last index %d, want 3 (failed and refused entries rolled back)", last)
	}
	var l raft.Log
	if err := s.GetLog(3, &l); err != nil || string(l.Data) != "d3" {
		t.Fatalf("log 3 after the refused DeleteRange: %v %+v", err, l)
	}
	if v, _ := s.GetUint64([]byte("CurrentTerm")); v != 1 {
		t.Fatalf("term %d, want 1", v)
	}
	if _, err := s.Get([]byte("LastVoteCand")); err == nil {
		t.Fatal("refused Set is served from memory")
	}
}

// TestFailedWriteIsSticky: a failed (partial) record write poisons the store
// as a failed fsync does, and the torn record is cut from the file.
func TestFailedWriteIsSticky(t *testing.T) {
	d := newDiskFSMode(t, disk.FsyncErrLinux)
	s := d.open("/data")
	if err := s.StoreLogs([]*raft.Log{entry(1, 1)}); err != nil {
		t.Fatal(err)
	}
	good := d.size(t, "/data/wal")
	d.tornWrite = func(n int) int { return n / 2 } // a torn, partial write
	if err := s.StoreLogs([]*raft.Log{entry(2, 1)}); !errors.Is(err, syscall.EIO) {
		t.Fatalf("failed write: err %v, want EIO", err)
	}
	size := d.size(t, "/data/wal")
	if size != good {
		t.Fatalf("file size %d after the partial write, want %d (the torn record cut)", size, good)
	}
	if err := s.SetUint64([]byte("CurrentTerm"), 2); !errors.Is(err, ErrFailStop) {
		t.Fatalf("Set after a failed write: err %v, want ErrFailStop", err)
	}
	if got := d.size(t, "/data/wal"); got != size {
		t.Fatalf("file grew from %d to %d after the failed write", size, got)
	}
}

// TestFailedFsyncReplayNoHole is the M1-STORE1 shape: an fsync fails, raft
// retries and moves on (a new term, the same entry again), and a power loss
// drops the failed writeback. Every write the store acknowledged must
// replay; before the fail-stop fix the acknowledged term and entry sat after
// the hole and replay discarded them.
func TestFailedFsyncReplayNoHole(t *testing.T) {
	d := newDiskFSMode(t, disk.FsyncErrLinux)
	s := d.open("/data")
	for i := uint64(1); i <= 3; i++ {
		if err := s.StoreLogs([]*raft.Log{entry(i, 1)}); err != nil {
			t.Fatal(err)
		}
	}
	d.failWAL = "fsync"
	if err := s.StoreLogs([]*raft.Log{entry(4, 1)}); err == nil {
		t.Fatal("injected fsync error not returned")
	}
	acked := map[string]bool{}
	if s.SetUint64([]byte("CurrentTerm"), 2) == nil {
		acked["term 2"] = true
	}
	if s.StoreLogs([]*raft.Log{entry(4, 2)}) == nil {
		acked["entry 4"] = true
	}
	d.powerLoss(s)

	s2 := d.open("/data")
	defer s2.Close()
	if acked["term 2"] {
		if v, _ := s2.GetUint64([]byte("CurrentTerm")); v != 2 {
			t.Errorf("acknowledged term 2 lost on replay: term %d (%s)", v, s2.Recovered)
		}
	}
	if acked["entry 4"] {
		var l raft.Log
		if err := s2.GetLog(4, &l); err != nil || l.Term != 2 {
			t.Errorf("acknowledged entry 4 lost on replay: %v %+v (%s)", err, l, s2.Recovered)
		}
	}
	if last, _ := s2.LastIndex(); last < 3 {
		t.Fatalf("durable entries lost: last %d (%s)", last, s2.Recovered)
	}
	// After the restart the store accepts writes again.
	if err := s2.StoreLogs([]*raft.Log{entry(4, 2)}); err != nil {
		t.Fatalf("append after restart: %v", err)
	}
}

// model is the state the store has acknowledged.
type model struct {
	logs map[uint64]uint64 // index -> term
	term uint64
}

func (m *model) bounds() (first, last uint64) {
	for i := range m.logs {
		if first == 0 || i < first {
			first = i
		}
		if i > last {
			last = i
		}
	}
	return
}

func checkModel(t *testing.T, tag string, s *Store, m *model) {
	t.Helper()
	first, last := m.bounds()
	gf, _ := s.FirstIndex()
	gl, _ := s.LastIndex()
	if gf != first || gl != last {
		t.Fatalf("%s: first/last %d/%d, want %d/%d (%s)", tag, gf, gl, first, last, s.Recovered)
	}
	for i, term := range m.logs {
		var l raft.Log
		if err := s.GetLog(i, &l); err != nil || l.Term != term {
			t.Fatalf("%s: log %d: %v term %d, want term %d (%s)", tag, i, err, l.Term, term, s.Recovered)
		}
	}
	if v, _ := s.GetUint64([]byte("CurrentTerm")); v != m.term {
		t.Fatalf("%s: term %d, want %d (%s)", tag, v, m.term, s.Recovered)
	}
}

// Coverage floors for TestFailStopRandomNoHole (it logs the actual numbers).
// The seeds are fixed, so the counters are deterministic; the floors have a
// margin and exist so the test cannot silently degrade into one that fails
// at op 9 and checks nothing after it.
const (
	randSeeds             = 60
	randOps               = 50
	minMeanOKOps          = 42 // mean successful (acknowledged) ops per seed, of randOps
	minCompactingSeeds    = randSeeds * 9 / 10
	minEpisodesAfterCompn = 50 // failures that began after the seed's first compaction
	minCompactions        = randSeeds * 8
)

// TestFailStopRandomNoHole drives random raft-like op sequences (append,
// conflict truncation, prefix compaction, term updates) with 1-2 injected
// faults per seed (a failed fsync or a partial write) at random op indices.
// After a fault the store keeps being driven for a few ops (all must be
// refused), then a power loss drops every failed writeback and the node
// restarts after checking the model; the run goes on
// from the replayed state, so a later fault is exercised against a store that
// has replayed and compacted. Replay must give exactly the acknowledged
// state: no hole can discard an acknowledged record, and no failed record is
// served. CompactAt is small, so most seeds compact several times.
func TestFailStopRandomNoHole(t *testing.T) {
	var okOps, failOps, faults, episodesAfterCompaction, compactingSeeds, compactions int
	for seed := int64(1); seed <= randSeeds; seed++ {
		rng := rand.New(rand.NewSource(seed))
		seedCompactions := 0
		opt := Options{
			CompactAt: int64(384 + rng.Intn(640)),
			Logf: func(f string, a ...any) {
				if strings.HasPrefix(f, "store: compacted") {
					seedCompactions++
				}
			},
		}
		d := newDiskFSMode(t, disk.FsyncErrLinux)
		s, err := open(d, "/data", opt)
		if err != nil {
			t.Fatalf("seed %d: open: %v", seed, err)
		}
		// 1-2 faults, each armed just before a random op.
		faultAt := map[int]int{} // op index -> kind (0 fsync, 1 partial write)
		for n := 1 + rng.Intn(2); n > 0; n-- {
			faultAt[rng.Intn(randOps)] = rng.Intn(2)
		}
		m := &model{logs: map[uint64]uint64{}}
		restartAt := 0 // op index of the restart after a failure; 0 = healthy
		for op := 0; op < randOps; op++ {
			if restartAt != 0 && op >= restartAt {
				// Power loss drops the failed writebacks, then the node restarts.
				tag := fmt.Sprintf("seed %d op %d", seed, op)
				checkModel(t, tag+" before the power loss", s, m)
				d.powerLoss(s)
				restartAt = 0
				if s, err = open(d, "/data", opt); err != nil {
					t.Fatalf("seed %d: restart open: %v", seed, err)
				}
				checkModel(t, tag+" after replay", s, m)
			}
			d.failWAL, d.tornWrite = "", nil
			if kind, ok := faultAt[op]; ok && s.failed == nil { // a fault armed on a stopped store cannot fire
				faults++
				if kind == 0 {
					d.failWAL = "fsync"
				} else {
					d.tornWrite = func(n int) int { return rng.Intn(n) }
				}
			}
			first, last := m.bounds()
			var err error
			switch r := rng.Intn(100); {
			case r < 60: // append the next entry, maybe in a batch
				n := uint64(1 + rng.Intn(3))
				var b []*raft.Log
				for i := last + 1; i <= last+n; i++ {
					b = append(b, entry(i, m.term))
				}
				if err = s.StoreLogs(b); err == nil {
					for _, l := range b {
						m.logs[l.Index] = l.Term
					}
				}
			case r < 75 && last > 0: // conflict truncation of a suffix
				k := first + uint64(rng.Int63n(int64(last-first+1)))
				if err = s.DeleteRange(k, last); err == nil {
					for i := k; i <= last; i++ {
						delete(m.logs, i)
					}
				}
			case r < 85 && last > first: // compaction after a snapshot
				k := first + uint64(rng.Int63n(int64(last-first)))
				if err = s.DeleteRange(first, k); err == nil {
					for i := first; i <= k; i++ {
						delete(m.logs, i)
					}
				}
			default: // a new term
				if err = s.SetUint64([]byte("CurrentTerm"), m.term+1); err == nil {
					m.term++
				}
			}
			if err == nil {
				okOps++
				continue
			}
			failOps++
			if !errors.Is(err, ErrFailStop) {
				t.Fatalf("seed %d op %d: err %v, want ErrFailStop", seed, op, err)
			}
			if restartAt == 0 { // the first failure: the node limps on for a few ops
				restartAt = op + 1 + rng.Intn(5)
				if seedCompactions > 0 {
					episodesAfterCompaction++
				}
			}
		}
		if seedCompactions > 0 {
			compactingSeeds++
		}
		compactions += seedCompactions
		tag := fmt.Sprintf("seed %d end", seed)
		checkModel(t, tag+" before the power loss", s, m)
		d.powerLoss(s)
		s2, err := open(d, "/data", Options{})
		if err != nil {
			t.Fatalf("seed %d: final open: %v", seed, err)
		}
		checkModel(t, tag+" after replay", s2, m)
		s2.Close()
	}
	mean := float64(okOps) / randSeeds
	t.Logf("%d seeds: mean ok ops %.1f of %d, %d failed ops, %d faults armed, %d failures began after a compaction, %d/%d seeds compacted, %d compactions",
		randSeeds, mean, randOps, failOps, faults, episodesAfterCompaction, compactingSeeds, randSeeds, compactions)
	if mean < minMeanOKOps {
		t.Errorf("mean ok ops %.1f < %d: the faults end the runs too early", mean, minMeanOKOps)
	}
	if compactingSeeds < minCompactingSeeds {
		t.Errorf("%d compacting seeds < %d", compactingSeeds, minCompactingSeeds)
	}
	if episodesAfterCompaction < minEpisodesAfterCompn {
		t.Errorf("%d failures after a compaction < %d", episodesAfterCompaction, minEpisodesAfterCompn)
	}
	if compactions < minCompactions {
		t.Errorf("%d compactions < %d", compactions, minCompactions)
	}
}
