package host

import (
	"encoding/binary"
	"math/rand/v2"
	"testing"
	"time"
)

// TestSchedSeedSnapshotRestore: SPEC-sched invariant 6 for a real snapshot.
// A snapshot holds the sched stream at (seed, 4); every restore (Fork and
// ForkWith clone it) gets its own copy at the same position, and a draw from
// one copy moves neither the snapshot nor another copy. The host test guest
// has no sched set, so the stream is advanced here, on the detached sim.
func TestSchedSeedSnapshotRestore(t *testing.T) {
	c := cfg(5, false, false)
	c.Fast = true
	c.Branch = &Branch{At: 500 * time.Millisecond, Keep: true}
	sn, err := TakeSnapshot(guestWasm, c)
	if err != nil {
		t.Fatal(err)
	}
	want := rand.New(rand.NewPCG(5, schedChaosStream))
	next := func() uint64 { return want.Uint64() }
	draw := func(s *Sim) uint64 { b := s.schedSeedBytes(); return binary.LittleEndian.Uint64(b[0:]) }

	if got := draw(sn.sim); got != next() {
		t.Fatalf("snapshot's first draw is not stream (5, 4)'s")
	}
	if got := draw(sn.sim); got != next() { // advance: a restore must keep the position
		t.Fatalf("snapshot's second draw is not stream (5, 4)'s")
	}
	a, b := sn.sim.clone(), sn.sim.clone()
	if a.schedChaosRng == b.schedChaosRng || a.schedChaosRng == sn.sim.schedChaosRng {
		t.Fatal("restored sims share the sched stream")
	}
	third, fourth := next(), next()
	if got := draw(a); got != third {
		t.Errorf("restore a: draw %#x, want the snapshot position's next draw %#x", got, third)
	}
	if got := draw(a); got != fourth {
		t.Errorf("restore a: second draw %#x, want %#x", got, fourth)
	}
	if got := draw(b); got != third {
		t.Errorf("restore b moved by restore a: draw %#x, want %#x", got, third)
	}
	if got := draw(sn.sim); got != third {
		t.Errorf("snapshot moved by its restores: draw %#x, want %#x", got, third)
	}
}
