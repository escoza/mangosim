package sim

// The module-once hashing of sim.Run (the exec-speed plan, PR 3): sweep
// loads the guest once (host.Load) and the precompile, the identity header,
// every seed's run and every failing seed's header take the Module, so a
// sweep hashes the guest once whatever the seed count (host.ModuleHashes).
// The mutants these rows kill: a hash put back in precompile, runOne or
// Artifacts adds one per call.

import (
	"path/filepath"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shard"
)

// TestRunOneHashesOnce: runOne (the one seed's run, what a sweep's workers
// call) hashes the Module never; Load hashed it once.
func TestRunOneHashesOnce(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and runs it")
	}
	wasm := buildTestGuest(t, "./testdata/replguest")
	s := Scenario{Guest: "./testdata/replguest", Nodes: 3, Stop: 2 * time.Second,
		Timeout: 30 * time.Second} // a stuck seed fails fast instead of hanging the test
	n := host.ModuleHashes()
	mod := host.Load(wasm)
	if got := host.ModuleHashes() - n; got != 1 {
		t.Fatalf("Load hashed the guest %d times, want 1", got)
	}
	n = host.ModuleHashes()
	for seed := uint64(1); seed <= 3; seed++ {
		r, _, _, err := s.runOne(mod, seed)
		if err != nil || r == nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
	}
	if got := host.ModuleHashes() - n; got != 0 {
		t.Fatalf("three seeds hashed the module %d times, want 0 (the Module is not hashed per run)", got)
	}
}

// TestSweepHashesOnce: a sweep (what Run does) of three seeds hashes the
// guest exactly once, in its Load: the precompile, the identity header and
// each seed's run (runOne) add none. A failing seed's header is
// TestArtifactsHashesNothing.
func TestSweepHashesOnce(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and sweeps")
	}
	s := kv(true)
	s.Name = "kv-hashonce"
	base := t.TempDir()
	mod, out := filepath.Join(base, "module"), filepath.Join(base, "mangosim-out")
	n := host.ModuleHashes()
	rep, err := sweep(s, Options{A: 1, B: 3, Jobs: 1, Out: out}, "", mod)
	if err != nil || rep == nil || rep.Runs != 3 {
		t.Fatalf("sweep = %+v, %v (want 3 runs)", rep, err)
	}
	if got := host.ModuleHashes() - n; got != 1 {
		t.Fatalf("a sweep of %d seeds hashed the module %d times, want 1 (Load in sweep)", rep.Runs, got)
	}
}

// TestArtifactsHashesNothing: the header Artifacts writes for a failing
// seed (guest_sha256 and all) comes from the target's Module, so a sweep's
// failing seeds hash nothing.
func TestArtifactsHashesNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest")
	}
	wasm := buildTestGuest(t, "./testdata/replguest")
	s := Scenario{Guest: "./testdata/replguest", Nodes: 3, Stop: 2 * time.Second}
	tgt := &runTarget{s: s, mod: host.Load(wasm), dir: t.TempDir(), udp: "guest"}
	n := host.ModuleHashes()
	files := tgt.Artifacts(1, &shard.Outcome{Bad: true, Trace: []byte("n0 1 boot\n")})
	if len(files) != 3 {
		t.Fatalf("Artifacts wrote %d files, want trace.txt, faults.json and report.txt", len(files))
	}
	if got := host.ModuleHashes() - n; got != 0 {
		t.Fatalf("Artifacts hashed the module %d times, want 0", got)
	}
}
