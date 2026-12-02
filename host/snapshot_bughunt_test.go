package host

import (
	"bytes"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

// A guest that exits by itself after the branch point: Fork must equal the
// fresh run with the same Branch (Keep).
func TestBughuntForkSelfExit(t *testing.T) {
	w := netrealismWasm(t)
	c := nrCfg(1, "exit", DefaultNet())
	c.Fast = true
	c.Branch = &Branch{At: 500 * time.Millisecond, Keep: true}
	fresh, err := Run(w, c)
	if err != nil {
		t.Fatal(err)
	}
	sn, err := TakeSnapshot(w, c)
	if err != nil {
		t.Fatal(err)
	}
	got, err := sn.Fork(0, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("fresh:\n%s", fresh.Trace)
	t.Logf("fork:\n%s", got.Trace)
	traceDiff(t, "fork(keep) vs fresh", fresh.Trace, got.Trace)
}

// A child compiled from disk before the branch point, exec'd again after it
// (by a restarted incarnation): Fork must equal the fresh run.
func TestForkTwiceChildModCache(t *testing.T) {
	c := procCfg(9, "diskwasm")
	c.Env = []string{"PATH=/bin"}
	c.Files = []File{{Path: "bin", Dir: true}, {Path: "bin/tool.wasm", Data: execWasm(t)}}
	c.Kills = []Kill{{Node: 0, At: 5 * time.Second, RestartAt: 6 * time.Second}}
	c.StopAt = 10 * time.Second
	c.Fast = true
	c.Branch = &Branch{At: 3 * time.Second, Keep: true}
	fresh := procRun(t, c)
	sn, err := TakeSnapshot(execWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		got, err := sn.Fork(0, nil)
		if err != nil {
			t.Fatalf("fork %d: %v", i, err)
		}
		if i == 0 {
			t.Logf("fresh tail:\n%s", tail(fresh.Trace, 8))
			t.Logf("fork tail:\n%s", tail(got.Trace, 8))
		}
		if !strings.Contains(string(fresh.Trace), "n0.1  | RESULT diskwasm \"from disk\"") {
			t.Fatalf("fresh run did not exec twice:\n%s", fresh.Trace)
		}
		traceDiff(t, "fork(keep) vs fresh", fresh.Trace, got.Trace)
	}
}

// At a branch point a live child process is re-seeded on its own stream,
// as spawnProc seeded it, not on its incarnation's (bughunt 5).
func TestApplyBranchChildStream(t *testing.T) {
	s := &Sim{cfg: Config{RunSpec: RunSpec{Nodes: 1, Branch: &Branch{Seed: 7}}}, byName: map[string]*node{}, pcg: map[*rand.Rand]*rand.PCG{}}
	s.schedRng = s.newRand(1, schedStream)
	s.netRng = s.newRand(1, netStream)
	setCoinRngs(s, 1)
	s.schedChaosRng = s.newRand(1, schedChaosStream)
	parent := &node{id: 0, inc: 2, name: "n0.2", state: stBlocked, rng: s.newRand(1, nodeStream(0, 2))}
	child := &node{id: 0, inc: 2, name: "n0.2/p4", state: stBlocked, rng: s.newRand(1, childStream(0, 2, 4)), proc: &proc{pid: 4}}
	s.nodes = []*node{parent}
	for _, n := range []*node{parent, child} {
		s.byName[n.name] = n
	}
	s.applyBranch(7)
	for _, c := range []struct {
		n      *node
		stream uint64
	}{{parent, nodeStream(0, 2)}, {child, childStream(0, 2, 4)}} {
		got, _ := s.pcg[c.n.rng].MarshalBinary()
		want, _ := rand.NewPCG(7, c.stream).MarshalBinary()
		if !bytes.Equal(got, want) {
			t.Errorf("%s: after the branch the PCG state is %x, want seed 7 stream %#x (%x)", c.n.name, got, c.stream, want)
		}
	}
}
