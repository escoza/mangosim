package host

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

var updateGolden = flag.Bool("update", false, "rewrite testdata golden files")

// TestDefaultMixPlansUnchanged compares the planned faults of seeds 1-50
// under the zero FaultMix (DefaultMix) with a golden file captured on
// origin/main before the D6-D9 knobs (the plan document
// section 5): a fault kind added with weight 0 must not move any draw.
// Only the fault list is compared, not the plan's mix field, so new
// FaultMix fields alone do not fail it. Regenerate only for an intended
// trace-breaking change: go test ./host -run DefaultMixPlans -update.
func TestDefaultMixPlansUnchanged(t *testing.T) {
	var b strings.Builder
	for seed := uint64(1); seed <= 50; seed++ {
		p, err := GeneratePlan(Config{RunSpec: RunSpec{Seed: seed, Nodes: 3, RandFaults: 6, StopAt: 20 * time.Second}})
		if err != nil {
			t.Fatal(err)
		}
		j, err := json.Marshal(p.Faults)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "%d %s\n", seed, j)
	}
	got := b.String()
	const path = "testdata/defaultmix-plans.golden"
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
