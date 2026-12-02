package raftcmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// Through the binary and the real raft guest: a -trace file's header names
// the registry target that ran (Header.Target = "raft", the registry name
// of the one scenario every raftsim run is), so `mangosim replay` dispatches
// on it instead of guessing.
func TestTraceFileTargetHeader(t *testing.T) {
	if testing.Short() {
		t.Skip("builds raftsim and the raft guest")
	}
	dir := t.TempDir()
	bin := goBuild(t, dir, "mangosim", "./cmd/mangosim", false)
	wasm := goBuild(t, dir, "raft.wasm", "./raftguest", true)
	trace := filepath.Join(dir, "raft.txt")
	b, err := exec.Command(bin, "raftsim", "-wasm", wasm, "-faults", "0", "-stop", "3s", "-seed", "2", "-trace", trace).CombinedOutput()
	if err != nil {
		t.Fatalf("raftsim -trace: %v\n%s", err, b)
	}
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if h.Target != "raft" {
		t.Fatalf("-trace header Target %q, want the registry name %q", h.Target, "raft")
	}
	if h.Seed != 2 || len(body) == 0 {
		t.Fatalf("-trace header seed %d, body %d bytes, want the run's seed and its trace", h.Seed, len(body))
	}
	if !strings.Contains(string(b), "trace_sha256=") {
		t.Fatalf("raftsim printed no run line:\n%s", b)
	}
}
