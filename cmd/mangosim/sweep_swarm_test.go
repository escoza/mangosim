package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
)

var swarmPlanted = []string{"-swarm", "-bug", "nosync"}

// Q6: a failing swarm seed's artifacts replay without swarm support. The
// sweep records each seed's choice; faults.json and the trace header carry the
// drawn flags (no -swarm), `raftsim -plan faults.json` reproduces the recorded
// trace_sha256, and `mangosim replay` of trace.txt reproduces it too.
func TestSweepSwarmPlanReplays(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	dir := t.TempDir()
	rc, so, se := sweep(t, wasmPath, dir, "2:4", swarmPlanted)
	if rc != 0 {
		t.Fatalf("sweep rc=%d\n%s\n%s", rc, so, se)
	}
	dirs := shardDirs(t, dir)
	if len(dirs) != 1 {
		t.Fatalf("shard dirs %v", dirs)
	}
	pre := dirs[0]
	b, err := os.ReadFile(filepath.Join(pre, "summary.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	recs, err := shard.ReadSummary(b)
	if err != nil || len(recs) != 3 {
		t.Fatalf("%d records, %v", len(recs), err)
	}
	mj, _ := os.ReadFile(filepath.Join(pre, "shard.json"))
	if !strings.Contains(string(mj), `"swarm": true`) {
		t.Errorf("shard.json lacks swarm: %s", mj)
	}

	base := sim.Defaults()
	base.Swarm, base.Bugs = true, "nosync"
	nbad := 0
	for _, r := range recs {
		if r.Swarm == nil {
			t.Fatalf("seed %d: no swarm choice in the record", r.Seed)
		}
		ro, choice, err := scenario.Resolve(r.Seed, base, scenario.GuestWithSched(false))
		if err != nil {
			t.Fatal(err)
		}
		want, _ := json.Marshal(choice)
		if string(r.Swarm) != string(want) {
			t.Errorf("seed %d: record swarm %s, draw %s", r.Seed, r.Swarm, want)
		}
		// The sweep's hash is the hash of a plain run of the drawn flags.
		out, err := scenario.Run(wasm, r.Seed, base)
		if err != nil {
			t.Fatal(err)
		}
		if out.Result.TraceHash != r.TraceSHA256 || !reflect.DeepEqual(out.Swarm, choice) ||
			!reflect.DeepEqual(sim.Args(out.Options), sim.Args(ro)) {
			t.Errorf("seed %d: Run hash %s, record %s; outcome swarm/options differ from Resolve", r.Seed, out.Result.TraceHash, r.TraceSHA256)
		}
		if r.OK {
			continue
		}
		nbad++
		fail := filepath.Join(pre, "fail", strconv.FormatUint(r.Seed, 10))

		fb, err := os.ReadFile(filepath.Join(fail, "faults.json"))
		if err != nil {
			t.Fatal(err)
		}
		p, _, err := host.ParsePlan(fb)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.Join(p.Args, " "), "swarm") || !reflect.DeepEqual(p.Args, sim.Args(ro)) {
			t.Errorf("seed %d: plan args %v, want the drawn flags %v", r.Seed, p.Args, sim.Args(ro))
		}
		// raftsim -plan: the plan's args, then the plan.
		po := sim.Defaults()
		pfs := flag.NewFlagSet("plan", flag.ContinueOnError)
		resolve := sim.Register(pfs, &po)
		if err := pfs.Parse(p.Args); err != nil || resolve() != nil {
			t.Fatalf("plan args %v: %v", p.Args, err)
		}
		po.Plan = p
		pr, err := scenario.Run(wasm, p.Seed, po)
		if err != nil {
			t.Fatal(err)
		}
		if pr.Result.TraceHash != r.TraceSHA256 {
			t.Errorf("seed %d: plan run hash %s, sweep record %s", r.Seed, pr.Result.TraceHash, r.TraceSHA256)
		}

		// The trace header: drawn flags, the choice as metadata, and a replay
		// that needs no swarm support.
		tb, err := os.ReadFile(filepath.Join(fail, "trace.txt"))
		if err != nil {
			t.Fatal(err)
		}
		h, _, err := host.ReadTraceFile(tb, host.TraceForView)
		if err != nil {
			t.Fatal(err)
		}
		if h.Swarm == nil {
			t.Fatalf("seed %d: trace header has no swarm choice", r.Seed)
		}
		if hj, _ := json.Marshal(h.Swarm); string(hj) != string(r.Swarm) {
			t.Errorf("seed %d: header swarm %s, record %s", r.Seed, hj, r.Swarm)
		}
		if strings.Contains(strings.Join(h.Args, " "), "-swarm") {
			t.Errorf("seed %d: header args hold -swarm: %v", r.Seed, h.Args)
		}
		var rso, rse bytes.Buffer
		code := replayCmd([]string{"-wasm", wasmPath, filepath.Join(fail, "trace.txt")}, &rso, &rse)
		if code != int(sim.ReplayViolates) || !strings.Contains(rso.String(), "replay: trace identical") || !strings.Contains(rso.String(), "swarm: {") {
			t.Errorf("seed %d: replay rc=%d\n%s\n%s", r.Seed, code, rso.String(), rse.String())
		}
	}
	if nbad == 0 {
		t.Fatal("the planted bug produced no failing swarm seed; the artifact paths were not exercised")
	}
}
