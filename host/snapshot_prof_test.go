package host

import (
	"testing"
	"time"
)

// A fork's Prof is the one passed to Fork/ForkWith (forkSim's
// c.cfg.Prof = prof), never the snapshot run's: the fork's accounting lands
// in the passed Prof alone, and a nil Prof stays nil (#563 follow-up: no
// test pinned it). The parent Prof is set on the snapshot's own config so
// the fork inheriting it would show as parent.Runs growing.
func TestSnapshotForkProfIsTheOnePassed(t *testing.T) {
	c := cfg(2, false, true)
	c.Fast = true
	c.Ctx = warmCtx(t, guestWasm, c, time.Minute)
	c.Branch = &Branch{At: 300 * time.Millisecond, Keep: true}
	parent := &Prof{}
	c.Prof = parent
	sn, err := TakeSnapshot(guestWasm, c)
	if err != nil {
		t.Fatal(err)
	}
	if parent.Runs != 1 {
		t.Fatalf("the snapshot run accounted %d runs into the parent Prof, want 1 (its own)", parent.Runs)
	}
	fork := &Prof{}
	r, err := sn.Fork(0, fork)
	if err != nil || r == nil {
		t.Fatalf("fork with a Prof: %v (result %v)", err, r != nil)
	}
	if fork.Runs != 1 {
		t.Fatalf("the fork accounted %d runs into the Prof passed to Fork, want 1", fork.Runs)
	}
	var tot time.Duration
	for _, d := range fork.D {
		tot += d
	}
	if tot <= 0 {
		t.Fatal("the fork's Prof holds no accounted wall time")
	}
	if parent.Runs != 1 {
		t.Fatalf("the fork accounted into the snapshot run's Prof: parent runs=%d, want still 1", parent.Runs)
	}
	// nil stays nil: forkSim builds the config ForkWith(0, nil, nil) runs
	// (snapshot.go), and it must not inherit the snapshot's Prof either.
	c2, err := sn.forkSim(0, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c2.cfg.Prof != nil {
		t.Fatalf("a nil Prof did not stay nil on the fork: %+v", c2.cfg.Prof)
	}
}
