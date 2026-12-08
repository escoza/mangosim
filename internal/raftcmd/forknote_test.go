package raftcmd

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/targets/raft"
)

// TestSweepForkBranchNote (C10 of the replay-branch-host-wait plan):
// `sweep -branch D -fork` asked for at an instant inside a host wait prints
// N1 once on stderr (the waiter, and the point it took), takes that point,
// and its hashes equal those of the same sweep without -fork, which prints
// no note: the fork path is the plain one run from a snapshot, and a sweep
// has no bound (it must equal the sweep that cannot refuse mid-run).
func TestSweepForkBranchNote(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the raft guest")
	}
	dir := t.TempDir()
	wasmPath := goBuild(t, dir, "raft.wasm", "./raftguest", true)
	wasm, err := os.ReadFile(wasmPath)
	if err != nil {
		t.Fatal(err)
	}
	flags := []string{"-faults", "3", "-stop", "6s"}
	// The options of the sweep, parsed as Main parses them.
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	o, resolve := raft.Target.Flags(fs)
	if err = fs.Parse(flags); err != nil {
		t.Fatal(err)
	}
	if err := resolve(); err != nil {
		t.Fatal(err)
	}
	// The first instant of the 50 ms grid at which a host wait moves the
	// branch point of the base seed's prefix (by more than nothing), and the
	// snapshot it gave.
	var at time.Duration
	var sn *host.Snapshot
	for a := 50 * time.Millisecond; a <= o.StopAt && sn == nil; a += 50 * time.Millisecond {
		oo := *o
		oo.Branch, oo.BaseSeed = &host.Branch{At: a, Keep: true}, 2
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		oo.Ctx = ctx
		s, err := scenario.Snapshot(wasm, oo)
		cancel()
		if err != nil {
			t.Fatalf("snapshot of seed 2 asked at %v: %v", a, err)
		}
		if s.Waited != nil && s.At > s.Waited.From { // a real move: a wait ending in its own instant moves nothing
			at, sn = a, s
		}
	}
	if sn == nil {
		t.Fatal("no instant on the 50 ms grid up to 6s has a host wait moving the branch point: the sweep's N1 has no fixture")
	}
	run := func(extra ...string) (rc int, so, se, hashes string) {
		t.Helper()
		hf := filepath.Join(t.TempDir(), "hashes")
		args := append([]string{"-wasm", wasmPath}, flags...)
		args = append(args, "-sweep", "1:3", "-j", "2", "-branch", at.String(), "-base", "2", "-hashes", hf)
		args = append(args, extra...)
		var stdout, stderr bytes.Buffer
		rc = Main(args, &stdout, &stderr)
		b, err := os.ReadFile(hf)
		if err != nil {
			t.Fatalf("sweep %v wrote no -hashes file: %v\n%s\n%s", extra, err, stdout.String(), stderr.String())
		}
		return rc, stdout.String(), stderr.String(), string(b)
	}
	rc, so, se, withFork := run("-fork")
	if rc != 0 && rc != 1 {
		t.Fatalf("sweep -fork: rc=%d\n%s\n%s", rc, so, se)
	}
	n1 := fmt.Sprintf("raftsim: -branch %v: %s; using the next branch point with no node in a host wait, %v (%v later)\n", at, sn.Waited.Wait(), sn.At, sn.At-sn.Waited.From)
	if se != n1 {
		t.Fatalf("sweep -fork stderr: want exactly\n%sgot:\n%s", n1, se)
	}
	if !strings.Contains(so, fmt.Sprintf("snapshot at %v (base seed 2): ", sn.At)) {
		t.Fatalf("sweep -fork took another point:\n%s", so)
	}
	rc2, so2, se2, plain := run()
	if rc2 != rc || strings.Contains(se2, "is waiting") || strings.Count(plain, "\n") != 3 || plain != withFork {
		t.Fatalf("sweep without -fork: rc=%d (with -fork %d), stderr:\n%s\nhashes with -fork:\n%s\nhashes without:\n%s\nstdout:\n%s", rc2, rc, se2, withFork, plain, so2)
	}
}
