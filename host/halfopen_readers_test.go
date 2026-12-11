package host_test

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/coverage"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/trace"
	"go.escoza.com/mangosim/viewer"
)

// TestHalfOpenTraceReaders runs the halfopensrv guest with a planned
// net-halfopen whose trace holds both half-open trace formats (HALF-OPEN
// and half-open discard) plus the two timer give-ups, and feeds the trace
// to trace.Parse, coverage, viewer and shard: none may refuse a line or
// error.
func TestHalfOpenTraceReaders(t *testing.T) {
	out := filepath.Join(t.TempDir(), "halfopensrv.wasm")
	cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-o", out, "./testdata/halfopensrv")
	cmd.Env = append(cmd.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build halfopensrv: %v\n%s", err, b)
	}
	wasm, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	net := host.NetConfig{MinLat: time.Millisecond, MaxLat: 5 * time.Millisecond, RTO: 50 * time.Millisecond}
	res, err := host.Run(wasm, host.Config{
		RunSpec: host.RunSpec{
			Seed:   1,
			Nodes:  2,
			StopAt: 1000 * time.Second,
			Net:    net,
			Arm: &host.Arm{On: "READY", Off: "DONE", Net: net, Ops: []host.FaultEvent{{Kind: host.FNetHalfOpen, Nodes: []int{1}, Op: 0}},
				OpsVersion: host.PlanVersion},
			Args: func(id int) []string { return []string{"-id", fmt.Sprint(id), "-w2", "100", "-off", "200"} },
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"HALF-OPEN", "half-open discard", "keepalive timeout at", "retransmit timeout at"} {
		if !bytes.Contains(res.Trace, []byte(want)) {
			t.Fatalf("trace missing %q:\n%s", want, res.Trace)
		}
	}
	for i, l := range strings.Split(strings.TrimSuffix(string(res.Trace), "\n"), "\n") {
		if p := trace.Parse(l); p.Kind == trace.Refused {
			t.Errorf("line %d refused by trace.Parse: %q", i+1, l)
		}
	}
	if ks := coverage.Analyze(res.Trace); len(ks) == 0 {
		t.Errorf("coverage.Analyze returned empty set")
	}
	m := viewer.Parse(res.Trace, "half-open")
	if len(m.Lines) == 0 {
		t.Errorf("viewer.Parse returned no lines")
	}
	var html bytes.Buffer
	if err := viewer.Render(&html, res.Trace, "half-open", viewer.Recorded{}); err != nil || html.Len() == 0 {
		t.Errorf("viewer.Render: err=%v len=%d", err, html.Len())
	}
	if sc := shard.Analyze(res.Trace); !sc.Window {
		t.Errorf("shard.Analyze did not find workload window: %+v", sc)
	}
}
