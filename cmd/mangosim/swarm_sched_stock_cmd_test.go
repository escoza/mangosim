package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"
)

// Seed 29 under -swarm -swarm-modes sched -bug nosync -stop 8s draws pct:2
// and violates on the stock guest (which runs it fifo: the draw is not
// applied there).
const stockSchedSeed = 29

func stockSchedGuest(t *testing.T) (string, []byte) {
	t.Helper()
	wasmPath, wasm := buildRaft(t)
	if host.SchedMode(wasm) != "" {
		t.Skip("the test guest has the sched set")
	}
	o := sim.Defaults()
	o.Swarm, o.SwarmModes = true, []string{host.SwarmModeSched}
	if c := host.SwarmDraw(stockSchedSeed, o.SwarmSpace()); !strings.HasPrefix(c.Sched, "pct:") {
		t.Fatalf("seed %d draws sched %q: the test does not exercise a drawn mode", stockSchedSeed, c.Sched)
	}
	return wasmPath, wasm
}

func noSchedmode(t *testing.T, what string, args []string) {
	t.Helper()
	if slices.Contains(args, "-schedmode") {
		t.Errorf("%s holds -schedmode on a guest without the sched set: %v", what, args)
	}
}

// mangosim shrink -swarm -swarm-modes sched on a stock guest shrinks the seed
// as the run it was (fifo): the start plan and the written plan carry no
// -schedmode, and the shrunk plan runs on that guest.
func TestShrinkSwarmSchedOnStockGuest(t *testing.T) {
	wasmPath, wasm := stockSchedGuest(t)
	out := filepath.Join(t.TempDir(), "shrunk.json")
	var so, se bytes.Buffer
	args := []string{"-wasm", wasmPath, "-seed", "29", "-swarm", "-swarm-modes", "sched", "-bug", "nosync", "-stop", "8s", "-fs", "posix", "-fsyncerr", "posix",
		"-budget", "6", "-q", "-o", out}
	if rc := shrinkRun1(args, &so, &se, shrinkLimits{}, new(int)); rc != 0 {
		t.Fatalf("mangosim shrink: rc=%d\n%s\n%s", rc, so.String(), se.String())
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(b)
	if err != nil {
		t.Fatal(err)
	}
	noSchedmode(t, "shrunk plan args", p.Args)
	po := sim.Defaults()
	pfs := flag.NewFlagSet("plan", flag.ContinueOnError)
	resolve := sim.Register(pfs, &po)
	if err := pfs.Parse(p.Args); err != nil || resolve() != nil {
		t.Fatalf("plan args %v: %v", p.Args, err)
	}
	po.Plan = p
	r, err := scenario.Run(wasm, p.Seed, po)
	if err != nil {
		t.Fatalf("shrunk plan does not run on the stock guest: %v", err)
	}
	if !r.Bad() {
		t.Errorf("shrunk plan no longer violates: %s", r.Report.Summary())
	}
}

// A nightly whose scenario draws the sched mode, on a stock guest: the hit's
// trace header and faults.json carry no -schedmode, the hit confirms (it is
// not filed as a determinism break), and `mangosim replay` of it works.
func TestNightlySwarmSchedOnStockGuest(t *testing.T) {
	wasmPath, _ := stockSchedGuest(t)
	dir, out := t.TempDir(), t.TempDir()
	cfg := nightlyConfig(t, dir, goodCases)
	b, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	b = bytes.Replace(b, []byte(`scenario: {args: ["-bug", "nosync", "-mix", "power=1,powerall=2,kill=1", "-faults", "4", "-stop", "8s"]}`),
		[]byte(`scenario: {args: ["-swarm", "-swarm-modes", "sched", "-bug", "nosync", "-stop", "8s", "-fs", "posix", "-fsyncerr", "posix"]}`), 1)
	if !bytes.Contains(b, []byte("-swarm-modes")) {
		t.Fatal("scenario line not replaced")
	}
	if err := os.WriteFile(cfg, b, 0o644); err != nil {
		t.Fatal(err)
	}
	rc, so, se := runNightly("-config", cfg, "-root", "../..", "-out", out, "-wasm", wasmPath, "-j", "2", "-cache", nightlyCache(),
		"-run-id", "n1", "-seeds", "29:29")
	r := loadRun(t, out, "n1")
	if len(r.NonDeterministic) != 0 || len(r.Hits) != 1 {
		t.Fatalf("rc=%d non-deterministic %+v hits %+v\n%s\n%s", rc, r.NonDeterministic, r.Hits, so, se)
	}
	hit := filepath.Join(out, "demo", "n1", r.Hits[0].Dir)
	tb, err := os.ReadFile(filepath.Join(hit, "trace.txt"))
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := host.ReadTraceFile(tb, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	noSchedmode(t, "trace header args", h.Args)
	fb, err := os.ReadFile(filepath.Join(hit, "faults.json"))
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(fb)
	if err != nil {
		t.Fatal(err)
	}
	noSchedmode(t, "faults.json args", p.Args)
	var rso, rse bytes.Buffer
	if rc := replayCmd([]string{filepath.Join(hit, "trace.txt")}, &rso, &rse); rc != 1 || !strings.Contains(rso.String(), "trace identical") {
		t.Errorf("replay of the hit: rc=%d\n%s\n%s", rc, rso.String(), rse.String())
	}
}
