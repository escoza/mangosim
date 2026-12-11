package crashtest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// updateQueueGolden is the package's one -update flag (kv_test.go's
// updateKVGolden), which also rewrites testdata/queue-gen1.golden.
var updateQueueGolden = updateKVGolden

// TestQueueGeneratorGolden: the operation list of the default workload at
// seed 1 (what a native run makes), without and with Sync, is the golden
// file, so a changed draw order or op mix is a visible diff (R28;
// regenerate with -update).
func TestQueueGeneratorGolden(t *testing.T) {
	var b strings.Builder
	for _, c := range []queueConfig{
		{seed: 1, ops: kvDefaultOps, maxValue: kvDefaultMaxValue},
		{seed: 1, ops: kvDefaultOps, maxValue: kvDefaultMaxValue, sync: true},
	} {
		fmt.Fprintf(&b, "# gen=%d seed=%d ops=%d maxvalue=%d sync=%v\n", kvGen, c.seed, c.ops, c.maxValue, c.sync)
		for i, g := range queueGenerate(c) {
			fmt.Fprintf(&b, "%d %s\n", i+1, g)
		}
	}
	file := filepath.Join("testdata", "queue-gen1.golden")
	if *updateQueueGolden {
		if err := os.WriteFile(file, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if got := b.String(); got != string(want) {
		gl, wl := strings.Split(got, "\n"), strings.Split(string(want), "\n")
		for i := range max(len(gl), len(wl)) {
			if i >= len(gl) || i >= len(wl) || gl[i] != wl[i] {
				t.Fatalf("generator differs from %s at line %d:\n got %q\nwant %q\n(go test -run TestQueueGeneratorGolden -update rewrites it)", file, i+1, at(gl, i), at(wl, i))
			}
		}
	}
}

// TestQueueConfigRefused: a nil Open, a negative number and a number above
// its maximum fail with the whole message, and the seed source is not called.
func TestQueueConfigRefused(t *testing.T) {
	type row struct {
		name string
		in   queueInput
		want string
	}
	rows := []row{
		{"nil Open", queueInput{}, "crashtest: QueueWorkload.Open is nil"},
		{"negative Ops", queueInput{open: true, ops: -1}, "crashtest: QueueWorkload Ops -1, MaxValue 0: none may be negative"},
		{"negative MaxValue", queueInput{open: true, maxValue: -1}, "crashtest: QueueWorkload Ops 0, MaxValue -1: none may be negative"},
		{"Ops too large", queueInput{open: true, ops: kvMaxOps + 1}, fmt.Sprintf("crashtest: QueueWorkload.Ops %d is above %d, the most operations", kvMaxOps+1, kvMaxOps)},
		{"MaxValue too large", queueInput{open: true, maxValue: kvMaxValue + 1}, fmt.Sprintf("crashtest: QueueWorkload.MaxValue %d is above %d, the largest record", kvMaxValue+1, kvMaxValue)},
	}
	for _, tt := range rows {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			_, err := queueConfigOf(tt.in, func() uint64 { calls++; return 1 })
			if err == nil || err.Error() != tt.want {
				t.Errorf("queueConfigOf said %v, want %q", err, tt.want)
			}
			if calls != 0 {
				t.Errorf("the seed source was called %d times on a refusal, want 0", calls)
			}
		})
	}
}

// TestQueueConfigBounds: the defaults resolve, each maximum is the most the
// generator and the message format hold, the maximum is accepted, and a
// MaxValue below the model's floor is raised to it. Edge rows sit at each
// limit.
func TestQueueConfigBounds(t *testing.T) {
	seed := func() uint64 { return 1 }
	accepted := []struct {
		name     string
		in       queueInput
		ops      int
		maxValue int
	}{
		{"Ops 0", queueInput{open: true}, kvDefaultOps, kvDefaultMaxValue},
		{"Ops 1", queueInput{open: true, ops: 1}, 1, kvDefaultMaxValue},
		{"Ops at the maximum", queueInput{open: true, ops: kvMaxOps}, kvMaxOps, kvDefaultMaxValue},
		{"MaxValue 0", queueInput{open: true}, kvDefaultOps, kvDefaultMaxValue},
		{"MaxValue 1", queueInput{open: true, maxValue: 1}, kvDefaultOps, kvMinValue},
		{"MaxValue one below the floor", queueInput{open: true, maxValue: kvMinValue - 1}, kvDefaultOps, kvMinValue},
		{"MaxValue at the floor", queueInput{open: true, maxValue: kvMinValue}, kvDefaultOps, kvMinValue},
		{"MaxValue at the maximum", queueInput{open: true, maxValue: kvMaxValue}, kvDefaultOps, kvMaxValue},
	}
	for _, tt := range accepted {
		c, err := queueConfigOf(tt.in, seed)
		if err != nil || c.ops != tt.ops || c.maxValue != tt.maxValue || c.seed != 1 {
			t.Errorf("%s: queueConfigOf said %+v, %v; want ops %d, maxValue %d, seed 1", tt.name, c, err, tt.ops, tt.maxValue)
		}
	}
	calls := 0
	counting := func() uint64 { calls++; return 4242 }
	if c, err := queueConfigOf(queueInput{open: true}, counting); err != nil || c.seed != 4242 || calls != 1 {
		t.Errorf("Seed 0: config %+v, %v, %d source calls; want seed 4242 and 1 call", c, err, calls)
	}
	if c, err := queueConfigOf(queueInput{open: true, seed: 5}, counting); err != nil || c.seed != 5 || calls != 1 {
		t.Errorf("Seed 5: config %+v, %v, %d source calls; want seed 5 and no second call", c, err, calls)
	}
}

// TestQueueGenerateNoSyncWithoutSync: a store with no Sync draws no Sync,
// over seeds 1..50; a store with Sync draws at least one over the same
// seeds.
func TestQueueGenerateNoSyncWithoutSync(t *testing.T) {
	for s := uint64(1); s <= 50; s++ {
		for _, g := range queueGenerate(queueConfig{seed: s, ops: kvDefaultOps, maxValue: kvDefaultMaxValue}) {
			if g.kind == opSync {
				t.Fatalf("seed %d without Sync drew a Sync: %v", s, g)
			}
		}
	}
	saw := false
	for s := uint64(1); s <= 50 && !saw; s++ {
		for _, g := range queueGenerate(queueConfig{seed: s, ops: kvDefaultOps, maxValue: kvDefaultMaxValue, sync: true}) {
			if g.kind == opSync {
				saw = true
				break
			}
		}
	}
	if !saw {
		t.Fatal("50 seeds with Sync drew no Sync")
	}
}
