package scenario

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"go.escoza.com/mangosim/fastpath"
	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/sim"
)

// The raft guest built with the fast-path overlay (its store's records carry
// CRC-32C, so the host is called) gives the same trace hash and checker
// verdict per seed as the guest TestMain built without it.
func TestFastpathSameTraces(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a guest and runs seeds")
	}
	dir := t.TempDir()
	gocmd, err := goenv.Tool()
	if err != nil {
		t.Fatal(err)
	}
	b, err := fastpath.Write(fastpath.Options{Go: gocmd, Dir: "../.."}, filepath.Join(dir, "ov"))
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "raft-fast.wasm")
	args := append([]string{"build", "-o", out}, trimArgs...)
	if mf := os.Getenv("RAFT_MODFILE"); mf != "" {
		args = append(args, "-modfile", mf)
	}
	cmd := exec.Command(b.Go, append(append(args, b.Flags()...), "./raftguest")...)
	cmd.Dir = "../.."
	cmd.Env = append(append(os.Environ(), b.Env...), "GOOS=wasip1", "GOARCH=wasm")
	if o, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, o)
	}
	fast, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	o := sim.Defaults()
	// Layout-robust seeds only. The two guests are built with different
	// overlays, so their wasm binaries differ in layout. With the in-flight
	// partition host, a seed's trace can depend on that layout (the guest's
	// GC, and so where it yields, moves with it), so some seeds differ
	// between the two builds. Both builds are -trimpath -buildvcs=false
	// (trimArgs), so neither layout depends on the checkout path: untrimmed,
	// seeds 1, 3 and 4 passed or failed, or changed hash, by checkout path
	// length (reviews 550, 3120 and 3125). Seeds 1, 2 and 4 were picked by
	// a scan of seeds 1-40 at the trimmed builds of refactor step 18 P1, at
	// checkout path lengths 55, 84 and 185: every seed had one (plain, fast,
	// verdict) at all three, and all but 3, 7 and 37 the same hash with and
	// without the overlay. Seed 1's run is bad and 2's and 4's are clean, so
	// both verdicts are compared (hashcheck-fastpath.sh excludes
	// layout-sensitive seeds the same way).
	for _, seed := range []uint64{1, 2, 4} {
		a := run(t, seed, o)
		f, err := Run(fast, seed, o)
		if err != nil {
			t.Fatal(err)
		}
		if a.Result.TraceHash != f.Result.TraceHash || a.Bad() != f.Bad() {
			t.Errorf("seed %d: trace %s bad=%v without the overlay, %s bad=%v with it", seed, a.Result.TraceHash, a.Bad(), f.Result.TraceHash, f.Bad())
		}
		if a.Result.FastCalls != 0 || f.Result.FastCalls == 0 {
			t.Errorf("seed %d: %d fast-path calls without the overlay, %d with it", seed, a.Result.FastCalls, f.Result.FastCalls)
		}
		t.Logf("seed %d: %s, %d fast-path calls, %d bytes", seed, f.Result.TraceHash[:12], f.Result.FastCalls, f.Result.FastBytes)
	}
}
