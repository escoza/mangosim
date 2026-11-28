package host

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// This file uses no supervisor API on purpose: it compiles on the tree
// before Config.Supervisor, which is where its golden was recorded.

var (
	supOnce sync.Once
	supWasm []byte
)

// supervisorWasm builds host/testdata/supervisor once per process.
func supervisorWasm(t *testing.T) []byte {
	t.Helper()
	supOnce.Do(func() { supWasm = buildWasm(t, "./testdata/supervisor") })
	if supWasm == nil {
		t.Fatal("testdata/supervisor did not build")
	}
	return supWasm
}

// supCfg runs the supervisor guest on nodes nodes (the first servers are
// servers) for 10s of virtual time, args appended to every node's argv.
func supCfg(nodes, servers int, args ...string) Config {
	return Config{
		RunSpec: RunSpec{
			Seed:    1,
			Nodes:   nodes,
			Servers: servers,
			StopAt:  10 * time.Second,
			Net:     DefaultNet(),
			Args:    func(id int) []string { return append([]string{"-id", fmt.Sprint(id)}, args...) },
		},
	}
}

// TestSupervisorOffByteIdentical: with no supervisor policy, seeds 1-50 of
// the kv guest (random partitions and kills) and of the supervisor guest
// (every server exits 1 on every boot, 700ms after it, with a random kill
// and partition, so exited runs its self-exit path again and again) give the
// trace hashes recorded on origin/main b81781b5, before Config.Supervisor
// existed (the plan document, checklist item 11: the
// workload reaches the changed site). The selfexit half re-recorded once:
// planFaults now draws its random partitions and kills from Servers (=3)
// instead of Nodes (=4), so those traces changed on purpose (the kv half,
// Servers unset, did not move).
//
// MANGOSIM_UPDATE_SUPERVISOR_GOLDEN=1 rewrites the golden (run it on the
// baseline tree, not on a change under test).
func TestSupervisorOffByteIdentical(t *testing.T) {
	const golden = "testdata/supervisor_off_hashes.txt"
	if testing.Short() {
		t.Skip("100 runs")
	}
	var b strings.Builder
	for seed := uint64(1); seed <= 50; seed++ {
		fmt.Fprintf(&b, "kv %d %s\n", seed, run(t, cfg(seed, false, true)).TraceHash)
	}
	wasm := supervisorWasm(t)
	selfExits := 0
	for seed := uint64(1); seed <= 50; seed++ {
		c := supCfg(4, 3, "-exit", "0,1,2", "-exits", "-1", "-after", "700ms")
		c.Seed = seed
		c.RandKills, c.Net.RandPartitions = 1, 1
		r, err := Run(wasm, c)
		if err != nil {
			t.Fatal(err)
		}
		selfExits += strings.Count(string(r.Trace), "| EXIT 1")
		fmt.Fprintf(&b, "selfexit %d %s\n", seed, r.TraceHash)
	}
	if selfExits < 50 {
		t.Fatalf("only %d self-exits in 50 seeds: the workload does not reach exited's self-exit path", selfExits)
	}
	if os.Getenv("MANGOSIM_UPDATE_SUPERVISOR_GOLDEN") == "1" {
		if err := os.WriteFile(golden, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("golden:\n%s", b.String())
		return
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got := b.String(); got != string(want) {
		t.Errorf("hashes with the supervisor off moved:\n%s\nwant\n%s", got, want)
	}
}
