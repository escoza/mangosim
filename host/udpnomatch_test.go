package host

import (
	"context"
	"math/rand/v2"
	"testing"
)

// TestUdpNomatchCostsOnlyItsLine: the report a no-socket UDP send makes
// (udpnomatch.go) moves nothing the schedule reads. A call leaves the virtual
// clock, the push counter, the event queue, the connection ids and every
// stream it could reach (the scheduler's, the network's, the datagram coins'
// and the calling node's own) where they were; what it adds is its trace line
// (the first time per address only) and the run's record. So a guest that
// never misses runs the same with or without the import, and one that misses
// gains one line per address and nothing else (H1). A bad pointer adds
// nothing at all. The traces of guests that never call it can still move with
// the guest binary's layout (scripts/targethash.sh "When a pin moves"); that
// is the net overlay's code size, not this path.
func TestUdpNomatchCostsOnlyItsLine(t *testing.T) {
	stream := func(i uint64) *rand.Rand { return rand.New(rand.NewPCG(7, i)) }
	n := &node{name: "n0.0", rng: stream(1)}
	s := &Sim{now: 12_345_678_901, seq: 41, connID: 5, byName: map[string]*node{n.name: n},
		schedRng: stream(2), netRng: stream(3), udpLossRng: stream(4), udpReorderRng: stream(5), udpDupRng: stream(6)}
	addr := "127.0.0.1:9"
	m := stubMod{name: n.name, mem: stubMem{b: []byte(addr)}}
	ctx := context.Background()

	s.udpNomatch(ctx, m, []uint64{9, 3, uint64(len(addr))}) // out of memory: dropped
	if s.trace.Len() != 0 || s.udpMissN != 0 || s.udpMissLast != "" || n.udpMissSeen != nil {
		t.Fatalf("a bad pointer left trace %q, count %d, last %q, seen %v; want nothing", s.trace.String(), s.udpMissN, s.udpMissLast, n.udpMissSeen)
	}
	for i := 0; i < 3; i++ {
		s.udpNomatch(ctx, m, []uint64{9, 0, uint64(len(addr))})
	}
	if got, want := s.trace.String(), "12.345678901 n0.0  udp to 127.0.0.1:9: no socket\n"; got != want {
		t.Fatalf("trace %q, want the one line %q", got, want)
	}
	if s.udpMissN != 3 || s.udpMissLast != addr {
		t.Fatalf("record count %d last %q, want 3 %q", s.udpMissN, s.udpMissLast, addr)
	}
	if s.now != 12_345_678_901 || s.seq != 41 || s.connID != 5 || len(s.evq) != 0 {
		t.Fatalf("now %d seq %d connID %d events %d: the report moved the schedule's state", s.now, s.seq, s.connID, len(s.evq))
	}
	for i, r := range []*rand.Rand{n.rng, s.schedRng, s.netRng, s.udpLossRng, s.udpReorderRng, s.udpDupRng} {
		if got, want := r.Uint64(), stream(uint64(i+1)).Uint64(); got != want {
			t.Fatalf("stream %d drew: next %#x, want the untouched %#x", i+1, got, want)
		}
	}
}
