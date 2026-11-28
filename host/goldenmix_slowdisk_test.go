package host

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// TestSlowDiskMixPlansUnchanged is TestDefaultMixPlansUnchanged for mixes
// that draw SlowDisk, the kind genFaults used to select as its default
// case: D8 appended the persistent disk kinds after it, so a mix with
// their weights 0 must pick exactly as before. The golden file was
// captured on origin/main a15b949 (before D8). Regenerate only for an
// intended trace-breaking change: go test ./host -run SlowDiskMixPlans -update.
func TestSlowDiskMixPlansUnchanged(t *testing.T) {
	mixes := []FaultMix{
		{Partition: 3, OneWay: 2, IsolateLeader: 3, Kill: 2, PowerLoss: 3, PowerLossAll: 1, Pause: 2, ClockStep: 2, SlowDisk: 2},
		{Kill: 1, SlowDisk: 3},
		{SlowDisk: 1},
	}
	var b strings.Builder
	for mi, m := range mixes {
		for seed := uint64(1); seed <= 30; seed++ {
			p, err := GeneratePlan(Config{RunSpec: RunSpec{Seed: seed, Nodes: 3, RandFaults: 6, StopAt: 20 * time.Second, FaultMix: m}})
			if err != nil {
				t.Fatal(err)
			}
			j, err := json.Marshal(p.Faults)
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&b, "%d %d %s\n", mi, seed, j)
		}
	}
	got := b.String()
	const path = "testdata/slowdiskmix-plans.golden"
	if *updateGolden {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		gl, wl := strings.Split(got, "\n"), strings.Split(string(want), "\n")
		for i := 0; i < len(gl) && i < len(wl); i++ {
			if gl[i] != wl[i] {
				t.Fatalf("line %d differs from %s:\n got %s\nwant %s", i+1, path, gl[i], wl[i])
			}
		}
		t.Fatalf("length differs from %s", path)
	}
}
