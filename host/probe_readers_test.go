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

// TestProbeTraceReaders runs a probed guest whose trace holds all three
// silent-prober trace formats (open, discard, close) and feeds the trace to
// trace.Parse, coverage, viewer and shard: none may refuse a line or error.
func TestProbeTraceReaders(t *testing.T) {
	out := filepath.Join(t.TempDir(), "probesrv.wasm")
	cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-o", out, "./testdata/probesrv")
	cmd.Env = append(cmd.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build probesrv: %v\n%s", err, b)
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
			StopAt: 300 * time.Millisecond,
			Net:    net,
			Arm:    &host.Arm{On: "READY", Off: "DONE", Net: net, ProbeProb: 1},
			Args:   func(id int) []string { return []string{"-id", fmt.Sprint(id), "-writes", "2", "-off", "100"} },
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"probe open", "probe discard", "probe close"} {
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
	m := viewer.Parse(res.Trace, "probed")
	if len(m.Lines) == 0 {
		t.Errorf("viewer.Parse returned no lines")
	}
	var html bytes.Buffer
	if err := viewer.Render(&html, res.Trace, "probed", viewer.Recorded{}); err != nil || html.Len() == 0 {
		t.Errorf("viewer.Render: err=%v len=%d", err, html.Len())
	}
	if sc := shard.Analyze(res.Trace); !sc.Window {
		t.Errorf("shard.Analyze did not find workload window: %+v", sc)
	}
}
