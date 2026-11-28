// Package e2e builds the etcd/raft guest and runs it under the host, with the
// shared checker, as acceptance tests.
package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"
)

var wasm, wasmTLA []byte

func build(dir, name string, args ...string) []byte {
	out := filepath.Join(dir, name)
	gocmd, err := goenv.Tool()
	if err != nil {
		fmt.Fprintf(os.Stderr, "finding go: %v\n", err)
		os.Exit(1)
	}
	cmd := exec.Command(gocmd, append(append([]string{"build"}, args...), "-o", out, "./adapters/etcdraft")...)
	cmd.Dir = "../../.."
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "building etcdraft guest: %v\n%s", err, b)
		os.Exit(1)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		panic(err)
	}
	return b
}

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "etcdraft")
	if err != nil {
		panic(err)
	}
	wasm = build(dir, "etcd.wasm")
	wasmTLA = build(dir, "etcd_tla.wasm", "-tags=with_tla") // acceptance: also builds with with_tla
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// With no faults the cluster elects one leader, commits a few hundred
// operations, every server dumps its log, and every check passes.
func TestNoFaultsClean(t *testing.T) {
	o := sim.Defaults()
	o.Faults = 0
	out, err := scenario.Run(wasm, 1, o)
	if err != nil {
		t.Fatal(err)
	}
	r := out.Report
	if out.Bad() || r.Dumps != 3 || r.OKWrites < 20 || r.OKReads < 20 {
		t.Fatalf("not clean or no progress: %s", r.Summary())
	}
}

// Same seed, same trace hash: with the full fault mix (power loss, kill,
// partitions, pauses, clock steps) and with scheduler steps traced.
func TestSameSeedSameTrace(t *testing.T) {
	for _, seed := range []uint64{3, 7} {
		o := sim.Defaults()
		o.TraceSched = seed == 7
		a, err := scenario.Run(wasm, seed, o)
		if err != nil {
			t.Fatal(err)
		}
		b, err := scenario.Run(wasm, seed, o)
		if err != nil {
			t.Fatal(err)
		}
		if a.Result.TraceHash != b.Result.TraceHash {
			t.Fatalf("seed %d: trace hashes differ: %s vs %s", seed, a.Result.TraceHash, b.Result.TraceHash)
		}
		if a.Bad() {
			t.Errorf("seed %d: %s", seed, a.Report.Summary())
		}
	}
	a, _ := scenario.Run(wasm, 3, sim.Defaults())
	b, _ := scenario.Run(wasm, 4, sim.Defaults())
	if a.Result.TraceHash == b.Result.TraceHash {
		t.Fatal("different seeds gave the same trace")
	}
}

// The with_tla build emits per-node events; the host merges them into one
// NDJSON stream in virtual-time order (the input of K3).
func TestTLATraceNDJSON(t *testing.T) {
	o := sim.Defaults()
	o.Faults = 0
	out, err := scenario.Run(wasmTLA, 1, o)
	if err != nil {
		t.Fatal(err)
	}
	if out.Bad() {
		t.Fatalf("with_tla run not clean: %s", out.Report.Summary())
	}
	lines := strings.Split(strings.TrimSpace(string(checker.TLANDJSON(out.Result.Trace))), "\n")
	seen := map[string]bool{}
	nodes := map[string]bool{}
	for _, l := range lines {
		var e struct{ Name, Nid string }
		if err := json.Unmarshal([]byte(l), &e); err != nil || e.Name == "" || e.Nid == "" {
			t.Fatalf("bad NDJSON line %q: %v", l, err)
		}
		seen[e.Name], nodes[e.Nid] = true, true
	}
	for _, n := range []string{"InitState", "BecomeLeader", "Commit", "SendAppendEntriesRequest", "ReceiveAppendEntriesResponse"} {
		if !seen[n] {
			t.Errorf("no %s event in %d lines", n, len(lines))
		}
	}
	if len(nodes) != 3 {
		t.Errorf("events from %d nodes, want 3", len(nodes))
	}
	if n := len(checker.TLANDJSON(wasm2trace(t))); n != 0 {
		t.Errorf("plain build emitted %d bytes of TLA events", n)
	}
}

// Calibration: the planted "ack before fsync" bug (-bug nosync) is caught
// under cluster-wide power loss, and the same seeds without it are clean.
func TestNoSyncCalibration(t *testing.T) {
	for _, seed := range []uint64{1, 2, 3} {
		o := sim.Defaults()
		o.Faults, o.Mix.PowerLossAll = 3, 1
		ctl, err := scenario.Run(wasm, seed, o)
		if err != nil {
			t.Fatal(err)
		}
		if ctl.Bad() {
			t.Errorf("control seed %d flagged: %s", seed, ctl.Report.Summary())
		}
		o.Bugs = "nosync"
		bug, err := scenario.Run(wasm, seed, o)
		if err != nil {
			t.Fatal(err)
		}
		if !bug.Bad() {
			t.Errorf("planted nosync not caught on seed %d: %s", seed, bug.Report.Summary())
		}
	}
}

func wasm2trace(t *testing.T) []byte {
	o := sim.Defaults()
	o.Faults = 0
	out, err := scenario.Run(wasm, 1, o)
	if err != nil {
		t.Fatal(err)
	}
	return out.Result.Trace
}
