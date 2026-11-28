package host

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// TestSimnetUnchanged: the kv guest (simnet, no stdoverlay set) gives
// the per-seed trace hashes recorded from origin/main before T2, for seeds
// 1-30 with random partitions and kills on. T2's host paths (port 0,
// mangosim.sock_name, ephemeral dial ports) must not move a simnet trace.
// hashcheck.sh checks the same against a live baseline host. Re-recorded
// after the arrival-time partition check (heldAtArrival): 11 seeds moved,
// each first at a `held ... (in flight)` line (PR body, Round 2).
//
// MANGOSIM_UPDATE_SIMNET_GOLDEN=1 rewrites the golden (run it on the baseline
// tree, not on a change under test).
func TestSimnetUnchanged(t *testing.T) {
	const golden = "testdata/simnet-kv-hashes.txt"
	var b strings.Builder
	for seed := uint64(1); seed <= 30; seed++ {
		fmt.Fprintf(&b, "%d %s\n", seed, run(t, cfg(seed, false, true)).TraceHash)
	}
	if os.Getenv("MANGOSIM_UPDATE_SIMNET_GOLDEN") == "1" {
		if err := os.WriteFile(golden, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got := b.String(); got != string(want) {
		t.Errorf("simnet kv hashes moved:\n%s\nwant\n%s", got, want)
	}
}
