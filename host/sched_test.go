package host

import (
	"encoding/binary"
	"math/rand/v2"
	"strings"
	"testing"
)

// schedTestSim builds a Sim's streams as Run does, plus one node stream,
// without a guest.
func schedTestSim(seed uint64) (*Sim, *rand.Rand) {
	s := &Sim{cfg: Config{RunSpec: RunSpec{Seed: seed}}, pcg: map[*rand.Rand]*rand.PCG{}}
	s.schedRng = s.newRand(seed, schedStream)
	s.netRng = s.newRand(seed, netStream)
	setCoinRngs(s, seed)
	s.schedChaosRng = s.newRand(seed, schedChaosStream)
	return s, s.newRand(seed, nodeStream(0, 0))
}

// TestSchedSeedStream: mangosim.sched_seed's bytes are the seed's stream
// (seed, 4) draws, mode 1 and depth 0; the same seed gives the same bytes,
// another seed others; the call leaves the node-choice, network and node
// streams where a sim that never made it has them; and a branch re-seed
// restarts the stream at (branch seed, 4).
func TestSchedSeedStream(t *testing.T) {
	a, _ := schedTestSim(7)
	b, _ := schedTestSim(7)
	c, _ := schedTestSim(8)
	a1, a2 := a.schedSeedBytes(), a.schedSeedBytes()
	if a1 != b.schedSeedBytes() || a2 != b.schedSeedBytes() {
		t.Fatal("same seed, different sched_seed bytes")
	}
	if a1 == c.schedSeedBytes() || a1 == a2 {
		t.Fatal("another seed or the next call gave the same bytes")
	}
	want := rand.New(rand.NewPCG(7, 4))
	for i, x := range [][16]byte{a1, a2} {
		if got := binary.LittleEndian.Uint64(x[0:]); got != want.Uint64() {
			t.Errorf("call %d: seed %#x is not stream (7, 4)'s draw", i, got)
		}
		if m, d := binary.LittleEndian.Uint32(x[8:]), binary.LittleEndian.Uint32(x[12:]); m != schedModeRandom || d != 0 {
			t.Errorf("call %d: mode %d depth %d, want 1 0", i, m, d)
		}
	}

	used, node := schedTestSim(9)
	for range 100 {
		used.schedSeedBytes()
	}
	fresh, fnode := schedTestSim(9)
	for name, p := range map[string][2]*rand.Rand{
		"sched (node choice)": {used.schedRng, fresh.schedRng},
		"net":                 {used.netRng, fresh.netRng},
		"node":                {node, fnode},
	} {
		if p[0].Uint64() != p[1].Uint64() {
			t.Errorf("%s stream moved by sched_seed", name)
		}
	}

	used.cfg.Branch = &Branch{Seed: 11}
	used.applyBranch(11)
	if got, w := used.schedSeedBytes(), rand.New(rand.NewPCG(11, 4)).Uint64(); binary.LittleEndian.Uint64(got[0:]) != w {
		t.Error("applyBranch did not re-seed the sched stream with (seed, 4)")
	}
	cl := used.clone()
	if cl.schedChaosRng == used.schedChaosRng || cl.schedSeedBytes() != used.schedSeedBytes() {
		t.Error("clone does not carry its own copy of the sched stream")
	}
}

// TestSchedMode: ParseSched's table (canonical spellings only), the mode
// and depth bytes mangosim.sched_seed writes for each, and a bad Config.Sched
// refused by Run, TakeSnapshot and ForkWith before a guest starts.
func TestSchedMode(t *testing.T) {
	for _, c := range []struct {
		v           string
		mode, depth uint32
	}{{"", 1, 0}, {"random", 1, 0}, {"fifo", 0, 0}, {"pct:0", 2, 0}, {"pct:1", 2, 1}, {"pct:4", 2, 4}, {"pct:16", 2, 16}} {
		m, d, err := ParseSched(c.v)
		if err != nil || m != c.mode || d != c.depth {
			t.Errorf("ParseSched(%q) = %d %d %v, want %d %d", c.v, m, d, err, c.mode, c.depth)
		}
		s, _ := schedTestSim(3)
		s.cfg.Sched = c.v
		b := s.schedSeedBytes()
		if m, d := binary.LittleEndian.Uint32(b[8:]), binary.LittleEndian.Uint32(b[12:]); m != c.mode || d != c.depth {
			t.Errorf("%q: sched_seed wrote mode %d depth %d, want %d %d", c.v, m, d, c.mode, c.depth)
		}
	}
	for _, v := range []string{"Random", "FIFO", "pct", "pct:", "pct:17", "pct:-1", "pct:04", "pct:+4", "pct:4 ", "pct:1e1", "uniform"} {
		if _, _, err := ParseSched(v); err == nil || !strings.Contains(err.Error(), "want fifo, random or pct:<d>") {
			t.Errorf("ParseSched(%q): %v, want an error", v, err)
		}
	}
	if _, err := Run(nil, Config{RunSpec: RunSpec{Sched: "pct:17"}}); err == nil || !strings.Contains(err.Error(), `Config.Sched: sched "pct:17"`) {
		t.Errorf("Run with an unknown mode: %v", err)
	}
	if _, err := TakeSnapshot(nil, Config{RunSpec: RunSpec{Branch: &Branch{}, Sched: "lifo"}, Harness: Harness{Fast: true}}); err == nil || !strings.Contains(err.Error(), "Config.Sched") {
		t.Errorf("TakeSnapshot with an unknown mode: %v", err)
	}
	s, _ := schedTestSim(3)
	if _, err := (&Snapshot{sim: s}).ForkWith(4, nil, func(c *Config) { c.Sched = "pct:99" }); err == nil || !strings.Contains(err.Error(), "Config.Sched") {
		t.Errorf("ForkWith setting an unknown mode: %v", err)
	}
	s.cfg.Sched = "bogus"
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Error("schedSeedBytes with an unvalidated bad mode did not panic")
			}
		}()
		s.schedSeedBytes()
	}()
}
