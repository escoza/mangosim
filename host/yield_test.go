package host

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
)

// yieldTestSim is schedTestSim plus the yield stream, as Run builds it.
func yieldTestSim(seed uint64, pct uint32) (*Sim, *rand.Rand) {
	s, node := schedTestSim(seed)
	s.cfg.Yield = pct
	s.yieldRng = s.newRand(seed, yieldStream)
	return s, node
}

// TestYieldSeedStream: mangosim.yield_seed's bytes are the stream (seed, 8)'s
// draws, the percent and a zero word; the same seed gives the same bytes;
// the call moves no other stream (node choice, network, sched set, node);
// a branch re-seed restarts it at (branch seed, 8); a clone has its own
// copy at the same position.
func TestYieldSeedStream(t *testing.T) {
	a, _ := yieldTestSim(7, 30)
	b, _ := yieldTestSim(7, 30)
	a1, a2 := a.yieldSeedBytes(), a.yieldSeedBytes()
	if a1 != b.yieldSeedBytes() || a2 != b.yieldSeedBytes() || a1 == a2 {
		t.Fatal("same seed, different yield_seed bytes, or two calls equal")
	}
	want := rand.New(rand.NewPCG(7, 8))
	for i, x := range [][16]byte{a1, a2} {
		if got := binary.LittleEndian.Uint64(x[0:]); got != want.Uint64() {
			t.Errorf("call %d: seed %#x is not stream (7, 8)'s draw", i, got)
		}
		if p, r := binary.LittleEndian.Uint32(x[8:]), binary.LittleEndian.Uint32(x[12:]); p != 30 || r != 0 {
			t.Errorf("call %d: percent %d reserved %d, want 30 0", i, p, r)
		}
	}
	used, node := yieldTestSim(9, 50)
	for range 100 {
		used.yieldSeedBytes()
	}
	fresh, fnode := yieldTestSim(9, 50)
	for name, p := range map[string][2]*rand.Rand{
		"sched (node choice)": {used.schedRng, fresh.schedRng},
		"net":                 {used.netRng, fresh.netRng},
		"sched set":           {used.schedChaosRng, fresh.schedChaosRng},
		"node":                {node, fnode},
	} {
		if p[0].Uint64() != p[1].Uint64() {
			t.Errorf("%s stream moved by yield_seed", name)
		}
	}
	used.cfg.Branch = &Branch{Seed: 11}
	used.applyBranch(11)
	if got, w := used.yieldSeedBytes(), rand.New(rand.NewPCG(11, 8)).Uint64(); binary.LittleEndian.Uint64(got[0:]) != w {
		t.Error("applyBranch did not re-seed the yield stream with (seed, 8)")
	}
	cl := used.clone()
	if cl.yieldRng == used.yieldRng || cl.yieldSeedBytes() != used.yieldSeedBytes() {
		t.Error("clone does not carry its own copy of the yield stream")
	}
}

// TestYieldConfig: a percent above YieldMax is refused by Run, TakeSnapshot
// and ForkWith before a guest starts, and reaching yieldSeedBytes with one
// is a host bug (a panic).
func TestYieldConfig(t *testing.T) {
	if _, err := Run(nil, Config{RunSpec: RunSpec{Yield: 101}}); err == nil || !strings.Contains(err.Error(), "Config.Yield 101") {
		t.Errorf("Run with Yield 101: %v", err)
	}
	if _, err := TakeSnapshot(nil, Config{RunSpec: RunSpec{Branch: &Branch{}, Yield: 200}, Harness: Harness{Fast: true}}); err == nil || !strings.Contains(err.Error(), "Config.Yield") {
		t.Errorf("TakeSnapshot with Yield 200: %v", err)
	}
	s, _ := yieldTestSim(3, 0)
	if _, err := (&Snapshot{sim: s}).ForkWith(4, nil, func(c *Config) { c.Yield = 1000 }); err == nil || !strings.Contains(err.Error(), "Config.Yield") {
		t.Errorf("ForkWith setting Yield 1000: %v", err)
	}
	for _, p := range []uint32{0, 1, 100} {
		if err := (Config{RunSpec: RunSpec{Yield: p}}).checkYield(); err != nil {
			t.Errorf("Yield %d refused: %v", p, err)
		}
	}
	s.cfg.Yield = 101
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Error("yieldSeedBytes with an unvalidated percent did not panic")
			}
		}()
		s.yieldSeedBytes()
	}()
}

// TestYieldSetImports: YieldSet is the mangosim.yield_seed function import
// only, does not see the sched set, and never panics on a truncated or
// non-wasm module; SchedMode does not see the yield set.
func TestYieldSetImports(t *testing.T) {
	for _, c := range []struct {
		name string
		wasm []byte
		want bool
	}{
		{"yield import", importModule([3]string{ImportModule, "yield_seed", "func"}), true},
		{"after other imports", importModule([3]string{"wasi_snapshot_preview1", "fd_write", "func"}, [3]string{ImportModule, "sched_seed", "func"}, [3]string{ImportModule, "yield_seed", "func"}), true},
		{"sched only", importModule([3]string{ImportModule, "sched_seed", "func"}), false},
		{"other module", importModule([3]string{"env", "yield_seed", "func"}), false},
		{"global of that name", importModule([3]string{ImportModule, "yield_seed", "global"}), false},
		{"not wasm", []byte("hello world"), false},
		{"empty", nil, false},
	} {
		if got := YieldSet(c.wasm); got != c.want {
			t.Errorf("%s: YieldSet = %v, want %v", c.name, got, c.want)
		}
	}
	if SchedMode(importModule([3]string{ImportModule, "yield_seed", "func"})) != "" {
		t.Error("SchedMode reports the yield set as the sched set")
	}
	full := importModule([3]string{"wasi_snapshot_preview1", "fd_write", "func"}, [3]string{ImportModule, "yield_seed", "func"})
	for n := 0; n < len(full)-1; n++ {
		if YieldSet(full[:n]) {
			t.Errorf("truncated to %d of %d bytes: YieldSet true", n, len(full))
		}
	}
	if YieldSet(guestWasm) {
		t.Error("YieldSet(guestWasm) = true, want false")
	}
}

// TestHeaderYield: Header.Yield is absent at 0 (default trace files stay
// byte-identical), round-trips when set, and Diff ignores it (metadata;
// the args carry it).
func TestHeaderYield(t *testing.T) {
	body := []byte("trace body\n")
	h := NewHeader(guestWasm, 5, []string{"-seed", "5"}, disk.Strict)
	if off := h.Marshal(body); bytes.Contains(off, []byte(`"yield"`)) {
		t.Errorf("default header mentions yield:\n%s", off)
	}
	h.Yield = 25
	file := h.Marshal(body)
	if !bytes.Contains(file, []byte(`"yield":25`)) {
		t.Errorf("header lacks yield:\n%s", file)
	}
	got, b, err := ReadTraceFile(file, TraceForRerun)
	if err != nil || got.Yield != 25 || !bytes.Equal(b, body) {
		t.Fatalf("round trip: %+v %q %v", got, b, err)
	}
	other := got
	other.Yield = 0
	if d := got.Diff(other); len(d) != 0 {
		t.Errorf("Diff compares yield: %v", d)
	}
}
