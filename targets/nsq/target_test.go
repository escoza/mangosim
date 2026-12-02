package nsq

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/driver"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/knownbug"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets/nsq/check"
)

// driverDefaults are nsqsim's defaults (adapters/nsq/cmd/nsqsim/main.go:59-63
// on main before step 6-b, with nsqadapter.StopFloor's value), kept here so
// TestHostConfigEqualsDriverPath compares the target with the driver path
// it replaced.
var driverDefaults = [][2]string{
	{"servers", "1"}, {"faults", "4"}, {"mix", "kill=3,power=3,slowdisk=1,clock=1"},
	{"torn", "true"}, {"tornprofile", "ordered"}, {"stop", "47s"},
}

// driverTarget is the parse half of nsqsim's driver.Target.
var driverTarget = driver.Target[check.Report]{Prog: "nsqsim", Name: "nsq", DefaultWASM: "nsq.wasm",
	Defaults: driverDefaults, Timeout: 5 * time.Minute, TimeoutHelp: "wall-clock limit of one seed's run; a seed that hits it is errored"}

// parsed is the options the target's flags give for args.
func parsed(t *testing.T, args []string) sim.RaftOptions {
	t.Helper()
	fs := flag.NewFlagSet("nsq", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	o, resolve := Target.Flags(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatalf("parse %q: %v", args, err)
	}
	if err := resolve(); err != nil {
		t.Fatalf("resolve %q: %v", args, err)
	}
	return *o
}

// sweepRowArgs is the GUEST_ARGS of the nsq row in scripts/sweep_lib.sh,
// without its -target pair (the target is chosen by name, not a flag).
func sweepRowArgs(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "scripts", "sweep_lib.sh"))
	if err != nil {
		t.Fatal(err)
	}
	row := regexp.MustCompile(`(?s)\n\s*nsq\)[^\n]*\n[^\n]*\n\s*GUEST_ARGS=\(([^)]*)\)`).FindSubmatch(b)
	if row == nil {
		t.Fatal("no nsq row in sweep_lib.sh")
	}
	args := strings.Fields(string(row[1]))
	if len(args) < 2 || args[0] != "-target" || args[1] != "nsq" {
		t.Fatalf("the nsq row's GUEST_ARGS do not start with -target nsq: %v", args)
	}
	return args[2:]
}

// The target's flags give the same run options and the same host config as
// nsqsim's driver.Parse did, for no flags, the sweep row and the faults-0
// arm: the port changes no run.
func TestHostConfigEqualsDriverPath(t *testing.T) {
	for _, args := range [][]string{nil, sweepRowArgs(t), {"-faults", "0"}, {"-eio", "0"}} {
		c, err := driver.Parse(driverTarget, args, io.Discard)
		if err != nil {
			t.Fatalf("driver.Parse %q: %v", args, err)
		}
		o := parsed(t, args)
		if a, b := string(sim.RunID(o)), string(sim.RunID(c.O)); a != b {
			t.Errorf("%q: run id\n %s\nwant (driver path)\n %s", args, a, b)
		}
		for seed := uint64(1); seed <= 5; seed++ {
			got, want := sim.HostConfig(seed, o), sim.HostConfig(seed, c.O)
			if (got.Args == nil) != (want.Args == nil) {
				t.Fatalf("%q seed %d: host config Args nil %v, want (driver path) nil %v", args, seed, got.Args == nil, want.Args == nil)
			}
			for n := 0; got.Args != nil && n <= max(got.Nodes, want.Nodes); n++ {
				if a, b := got.Args(n), want.Args(n); !slices.Equal(a, b) {
					t.Errorf("%q seed %d: node %d argv %q, want (driver path) %q", args, seed, n, a, b)
				}
			}
			got.Args, want.Args = nil, nil
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%q seed %d: host config\n %+v\nwant (driver path)\n %+v", args, seed, got, want)
			}
		}
	}
	o := parsed(t, nil)
	if o.Servers != 1 || o.Faults != 4 || !o.Torn || o.StopAt != 47*time.Second || o.EIO != 0 {
		t.Fatalf("defaults not applied: %+v", o)
	}
}

// newTarget stores the seed spec and the registry, and a load error.
func TestSeedSpecFields(t *testing.T) {
	o := parsed(t, []string{"-faults", "2"})
	b := sim.Bounds{WallLimit: time.Minute}
	reg := knownbug.Registry{}
	got := newTarget(sim.SeedSpec{Wasm: []byte("w"), O: o, NoRelax: true, Bounds: b}, reg, nil).(*target)
	want := &target{wasm: []byte("w"), o: o, args: sim.Args(o), bounds: b, reg: reg}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("newTarget stored %+v, want %+v", got, want)
	}
	if got.Name() != "nsq" || string(got.Options()) != string(sim.RunID(o)) {
		t.Fatalf("Name %q Options %s", got.Name(), got.Options())
	}
	boom := fmt.Errorf("registry boom")
	got = newTarget(sim.SeedSpec{Wasm: []byte("w"), O: o}, nil, boom).(*target)
	if got.reg != nil || got.regErr != boom {
		t.Fatalf("newTarget stored reg %v err %v, want nil and the error", got.reg, got.regErr)
	}
}

// A registry that failed to load fails every seed with its error, before
// the seed runs (fail closed, never an unjudged verdict).
func TestRegistryLoadErrorErrorsSeeds(t *testing.T) {
	boom := fmt.Errorf("registry boom")
	tg := newTarget(sim.SeedSpec{Wasm: wasm, O: parsed(t, []string{"-faults", "0"})}, nil, boom)
	if _, err := tg.Run(1); err == nil || !strings.Contains(err.Error(), "registry boom") {
		t.Fatalf("Run with a failed registry: %v, want the load error", err)
	}
}

// Target names the registry entry, its guest and module, and its wasm.
func TestTargetComplete(t *testing.T) {
	if Target.Name != "nsq" || Target.Guest != "adapters/nsq/guest" || Target.Modfile != "adapters/nsq/go.mod" ||
		Target.WASM != "nsq.wasm" || Target.Summary == "" || Target.Flags == nil || Target.Seed == nil {
		t.Fatalf("Target %+v", Target)
	}
}

// newViolations makes one violation per text, in order.
func newViolations(texts ...string) []checker.Violation {
	vs := make([]checker.Violation, len(texts))
	for i, t := range texts {
		vs[i] = checker.NewViolation(t)
	}
	return vs
}

// A violation beats a vacuous run; a run with only "vacuous run" or no ops is
// errored, never clean; warnings alone are inconclusive.
func TestVerdictClasses(t *testing.T) {
	for _, c := range []struct {
		name string
		rep  check.Report
		want string
	}{
		{"real and vacuous", check.Report{Violations: newViolations("vacuous run: x", "ack-without-effect: y"), Stats: check.Stats{Ops: 3}}, violating},
		{"vacuous only", check.Report{Violations: newViolations("vacuous run: x"), Stats: check.Stats{Ops: 3}}, errored},
		{"zero ops", check.Report{}, errored},
		{"zero ops, the cut run's harness classes", check.Report{Violations: newViolations("vacuous run: x", "ack-without-effect: y", "harness-incomplete: z")}, errored},
		{"zero ops, a restart failure", check.Report{Violations: newViolations("vacuous run: x", "restart failure: n0.0 exited with status 2")}, violating},
		{"ops, harness-incomplete", check.Report{Violations: newViolations("harness-incomplete: z"), Stats: check.Stats{Ops: 2}}, violating},
		{"zero ops with a warning", check.Report{Warnings: []string{"w: z"}}, errored},
		{"warning", check.Report{Warnings: []string{"w: z"}, Stats: check.Stats{Ops: 1}}, inconclusive},
		{"clean", check.Report{Stats: check.Stats{Ops: 1}}, clean},
	} {
		if got := verdict(&c.rep); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	got := classes(newViolations("vacuous run: a", "harness-incomplete: b", "harness-incomplete: c", "ack-without-effect: d"))
	if fmt.Sprint(got) != "[harness-incomplete ack-without-effect]" {
		t.Errorf("classes = %q", got)
	}
	got = warningClasses([]string{"vacuous run: a", "nsqd stalled: b", "consume undecided: c", "nsqd stalled: d"})
	if fmt.Sprint(got) != "[nsqd stalled consume undecided]" {
		t.Errorf("warningClasses = %q", got)
	}
}

// The recorded fixtures through the verdict: the fault-free and the
// kill-only runs are clean with ops > 0; the membuf-kill run (the planted
// canary: an acked publish lost to a process kill) is violating with the
// kit's ack-without-effect.
func TestVerdictRecorded(t *testing.T) {
	for _, c := range []struct {
		name, want, class string
	}{
		{"faultfree", clean, ""},
		{"kill-clean", clean, ""},
		{"membuf-kill", violating, "ack-without-effect"},
	} {
		rep := check.Check(fixture(t, c.name), check.Config{Servers: 1})
		if got := verdict(rep); got != c.want || rep.Stats.Ops == 0 {
			t.Errorf("%s: verdict %s ops %d, want %s with ops > 0: %s", c.name, got, rep.Stats.Ops, c.want, rep.Summary())
		}
		if c.class != "" && !slices.Contains(classes(rep.Violations), c.class) {
			t.Errorf("%s: classes %v lack %s", c.name, classes(rep.Violations), c.class)
		}
	}
	if rep := check.Check(nil, check.Config{Servers: 1}); verdict(rep) != errored {
		t.Errorf("an empty trace is %s, want errored: %s", verdict(rep), rep.Summary())
	}
}

// fakeOut is a run's outcome with a fixed hash, trace, steps and end.
func fakeOut() *scenario.Outcome {
	return &scenario.Outcome{Result: &host.Result{TraceHash: "abc", Trace: []byte("t\n"), Steps: 7, VirtEnd: 3 * time.Second}}
}

// noReg judges with no registry: nothing is known.
var noReg = &target{}

// Outcome maps each verdict as the nsqsim driver did: errored is an error
// with the vacuous: prefix and the checker's summary; violating is bad with
// one violation per class (vacuous run dropped) and the trace kept;
// inconclusive carries the warning classes and the trace; clean keeps no
// trace. The summary is the nsqsim seed line's middle.
func TestOutcomeVerdicts(t *testing.T) {
	for _, c := range []struct {
		name    string
		rep     check.Report
		err     bool
		bad     bool
		classes []string
		inconc  []string
		trace   bool
	}{
		{"clean", check.Report{Stats: check.Stats{Ops: 2}}, false, false, nil, nil, false},
		{"violating", check.Report{Violations: newViolations("vacuous run: v", "ack-without-effect: a", "ack-without-effect: b", "phantom-delivery: c"), Stats: check.Stats{Ops: 2}},
			false, true, []string{"ack-without-effect", "phantom-delivery"}, nil, true},
		{"violating with warnings: no known-warn, no inconclusive", check.Report{Violations: newViolations("ack-without-effect: a"), Warnings: []string{"consume undecided: x"}, Stats: check.Stats{Ops: 2}},
			false, true, []string{"ack-without-effect"}, nil, true},
		{"inconclusive", check.Report{Warnings: []string{"consume undecided: x", "nsqd stalled: y", "consume undecided: z"}, Stats: check.Stats{Ops: 2}},
			false, false, nil, []string{"consume undecided", "nsqd stalled"}, true},
		// warningClasses drops the "vacuous run" class: a seed whose only
		// warnings are of that class is still never ok (pebble's guard).
		{"inconclusive: vacuous-run warnings only", check.Report{Warnings: []string{"vacuous run: no message consumed", "vacuous run: no topic"}, Stats: check.Stats{Ops: 2}},
			false, false, nil, []string{"vacuous run: no message consumed", "vacuous run: no topic"}, true},
		{"errored: vacuous only", check.Report{Violations: newViolations("vacuous run: v"), Stats: check.Stats{Ops: 2}}, true, false, nil, nil, false},
		{"errored: ops=0", check.Report{Warnings: []string{"w: z"}}, true, false, nil, nil, false},
	} {
		r, err := noReg.Outcome(fakeOut(), &c.rep)
		if c.err {
			if err == nil || !strings.HasPrefix(err.Error(), "vacuous: ") || !strings.HasSuffix(err.Error(), c.rep.Summary()) || r != nil {
				t.Errorf("%s: outcome %+v err %v, want the vacuous: error", c.name, r, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var got []string
		for _, v := range r.Violations {
			got = append(got, v.Class())
		}
		if r.Bad != c.bad || !slices.Equal(got, c.classes) || !slices.Equal(r.Inconclusive, c.inconc) || (r.Trace != nil) != c.trace || r.Known != nil {
			t.Errorf("%s: bad %v classes %q inconclusive %q trace %v known %v, want %v %q %q %v none", c.name, r.Bad, got, r.Inconclusive, r.Trace != nil, r.Known, c.bad, c.classes, c.inconc, c.trace)
		}
		if r.TraceSHA256 != "abc" || r.Steps != 7 || r.VirtEnd != 3*time.Second {
			t.Errorf("%s: sha %q steps %d end %v", c.name, r.TraceSHA256, r.Steps, r.VirtEnd)
		}
		counters, v, _ := strings.Cut(c.rep.Summary(), ": ")
		if want := counters + " end=3s: " + v; r.Summary != want {
			t.Errorf("%s: summary %q, want %q", c.name, r.Summary, want)
		}
	}
}

// The seed line's regexps (the judge hosts' end= arm, as seedRE in
// adapters/paxi/cmd/paxisim, and the preflight's ops reader) read a record summary as they read nsqsim's seed
// line: known= sits before end=, never in the verdict text, with one id
// and with two.
var (
	sumRE = regexp.MustCompile(`^ops=(\d+) .*? end=\S+: (.*)$`)
)

func TestKnownSeedSummary(t *testing.T) {
	rep := &check.Report{Violations: newViolations("ack-without-effect: x"), Stats: check.Stats{Ops: 4}}
	for _, ids := range [][]string{{"nsq-a"}, {"nsq-a", "nsq-b"}} {
		s := seedSummary(rep.Summary(), ids, 3*time.Second)
		m := sumRE.FindStringSubmatch(s)
		if m == nil || m[1] != "4" || !strings.Contains(s, " known="+strings.Join(ids, ",")+" end=3s: ") || strings.Contains(m[2], "known") ||
			m[2] != "1 violation(s): ack-without-effect" {
			t.Fatalf("summary %q (parsed %q)", s, m)
		}
	}
	if s := seedSummary(rep.Summary(), nil, time.Second); strings.Contains(s, "known=") || !strings.HasSuffix(s, " end=1s: 1 violation(s): ack-without-effect") {
		t.Fatalf("a seed without known rows: %q", s)
	}
}

// The sweep's nsq row in scripts/sweep_lib.sh passes the defaults, flag for
// flag, plus the sweep's -eio and -fs ext4 (which the disk model already
// is): parsed through the target's flags it gives the options of no flags
// but -eio.
func TestDefaultsAreSweepRow(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "scripts", "sweep_lib.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`\n\s*nsq\)[^\n]*KIND=mangosim;`).Match(b) {
		t.Fatal("no nsq row with KIND=mangosim in sweep_lib.sh")
	}
	fromRow, def := parsed(t, sweepRowArgs(t)), parsed(t, nil)
	// The row is the defaults plus the sweep's -eio, which is deliberately not a
	// default: a faults-0 run drops -eio and must then have no disk errors.
	if def.EIO != 0 || fromRow.EIO != sweepEIO {
		t.Fatalf("EIO: default %v (want 0), sweep row %v (want %v)", def.EIO, fromRow.EIO, sweepEIO)
	}
	fromRow.EIO = 0
	if got, want := sim.Args(fromRow), sim.Args(def); !slices.Equal(got, want) {
		t.Fatalf("sweep_lib.sh nsq GUEST_ARGS give\n %v\nthe target's defaults give\n %v", got, want)
	}
}

// The target's disk model is the commands' one default, disk.DefaultModel():
// the defaults table has no -fs or -fsyncerr row of its own, so a run with
// no flags and the sweep's nsq row both run it.
func TestDefaultsDiskModel(t *testing.T) {
	want := disk.DefaultModel()
	if got := parsed(t, nil).Model(); got != want {
		t.Errorf("no flags runs %v, want disk.DefaultModel() %v", got, want)
	}
	for _, d := range defaults {
		if d[0] == "fs" || d[0] == "fsyncerr" {
			t.Errorf("defaults hold a -%s %s row: the disk model comes from sim.Defaults() (R1)", d[0], d[1])
		}
	}
	if got := parsed(t, sweepRowArgs(t)).Model(); got != want {
		t.Errorf("the sweep's nsq row runs %v, want disk.DefaultModel() %v", got, want)
	}
}

// The checker's latency premise (check.inTail and check.oldID order a
// publish invoked at or after another's pub.ok after that one's write): the
// network the target runs, by default and with the sweep row's flags, has a
// positive MinLat, and no fault arm replaces it; checkConfig hands that Net
// to the checker, under which seed 10808's torn phantom is excused.
func TestNetFloorUnderTheChecker(t *testing.T) {
	tr := fixture(t, "torn-phantom")
	for name, o := range map[string]sim.RaftOptions{"defaults": parsed(t, nil), "sweep row": parsed(t, sweepRowArgs(t))} {
		if o.Swarm {
			t.Fatalf("%s: a swarm run resolves its own config; the premise is not pinned for it", name)
		}
		cfg := scenario.Config(1, o)
		if cfg.Net.MinLat <= 0 || cfg.Net.MaxLat < cfg.Net.MinLat {
			t.Errorf("%s: Net MinLat %v, MaxLat %v: the nsq checker's same-instant order needs MinLat > 0", name, cfg.Net.MinLat, cfg.Net.MaxLat)
		}
		if cfg.Arm != nil {
			t.Errorf("%s: a fault arm (%+v) can replace the network's latency", name, cfg.Arm)
		}
		if rep := check.Check(tr, check.Config{Servers: 1, Net: cfg.Net}); !rep.OK() || len(rep.Excused) != 1 || !strings.HasPrefix(rep.Excused[0], "phantom-delivery") {
			t.Errorf("%s: seed 10808 under the run's Net: %s / %v", name, rep.Summary(), rep.Excused)
		}
		if rep := check.Check(tr, check.Config{Servers: 1}); rep.OK() {
			t.Errorf("%s: seed 10808 under the zero Net is excused", name)
		}
	}
}

// checkConfig, the config Run hands the checker, builds its Net from the
// run's options (scenario.Config): under the sweep row's options seed
// 10808's phantom is excused, under the zero Net it is not, and under
// -partdrop (a Net whose partitions drop segments, which netBound refuses)
// the phantom-delivery violation stands, so the Net the checker sees is the
// one these options give, not a fixed bounded one.
func TestCheckExcusesTheTornPhantomUnderTheRunsNet(t *testing.T) {
	tr := fixture(t, "torn-phantom")
	row := []string{"-eio", fmt.Sprint(sweepEIO)}
	through := func(args ...string) *check.Report {
		t.Helper()
		cfg := checkConfig(10808, parsed(t, args))
		if cfg.Servers != 1 {
			t.Fatalf("checkConfig servers %d, want the run's 1", cfg.Servers)
		}
		return check.Check(tr, cfg)
	}
	if rep := through(row...); !rep.OK() || len(rep.Excused) != 1 || !strings.HasPrefix(rep.Excused[0], "phantom-delivery") {
		t.Fatalf("seed 10808 through checkConfig: %s / %v", rep.Summary(), rep.Excused)
	}
	if z := check.Check(tr, check.Config{Servers: 1}); z.OK() {
		t.Fatalf("seed 10808 under the zero Net: %s / %v", z.Summary(), z.Excused)
	}
	rep := through(append(row, "-partdrop")...)
	if rep.OK() || len(rep.Excused) != 0 || len(rep.Violations) != 1 || !strings.HasPrefix(rep.Violations[0].Text(), "phantom-delivery") {
		t.Fatalf("seed 10808 through checkConfig under -partdrop: %s / %v", rep.Summary(), rep.Excused)
	}
}

// runSeed runs one seed through Target.Seed with the production registry.
func runSeed(t *testing.T, seed uint64, args ...string) (*shard.Outcome, shard.Target, error) {
	t.Helper()
	tg := Target.Seed(sim.SeedSpec{Wasm: wasm, O: parsed(t, args), Bounds: sim.Bounds{WallLimit: 2 * time.Minute}})
	r, err := tg.Run(seed)
	return r, tg, err
}

// Fault-free seeds 1 and 2 are clean with ops > 0 and keep no trace.
func TestRunFaultFreeClean(t *testing.T) {
	for _, s := range []uint64{1, 2} {
		r, _, err := runSeed(t, s, "-faults", "0")
		if err != nil || r.Bad || len(r.Inconclusive) > 0 || r.Trace != nil {
			t.Fatalf("seed %d: %+v %v", s, r, err)
		}
		if m := sumRE.FindStringSubmatch(r.Summary); m == nil || m[1] == "0" || m[2] != "ok" {
			t.Errorf("seed %d: summary %q", s, r.Summary)
		}
	}
}

// The canary (-bug membuf, kill-only, no disk errors, no torn writes) is
// violating on seed 1 (the recorded membuf-kill fixture is this run) with the
// kit's ack-without-effect class and its trace and fault plan (target nsq) as
// artifacts; the same seed without the bug is clean.
func TestRunCanaryCaught(t *testing.T) {
	arm := []string{"-faults", "4", "-mix", "kill=3", "-eio", "0", "-torn=false", "-tornprofile", "posix"}
	r, tg, err := runSeed(t, 1, append(slices.Clone(arm), "-bug", "membuf")...)
	if err != nil || !r.Bad || r.Trace == nil || !slices.ContainsFunc(r.Violations, func(v checker.Violation) bool { return v.Class() == "ack-without-effect" }) {
		t.Fatalf("canary: %+v %v", r, err)
	}
	if !slices.Contains(r.Faults, shard.FaultKill) {
		t.Errorf("canary faults %v, want %s (FillFaults)", r.Faults, shard.FaultKill)
	}
	if m := sumRE.FindStringSubmatch(r.Summary); m == nil || m[1] == "0" || !strings.Contains(m[2], "violation(s)") {
		t.Errorf("canary summary %q", r.Summary)
	}
	files := tg.(*target).Artifacts(1, r)
	if !strings.Contains(string(files["faults.json"]), `"target": "nsq"`) && !strings.Contains(string(files["faults.json"]), `"target":"nsq"`) {
		t.Errorf("faults.json %s, want target nsq", files["faults.json"])
	}
	if len(files["trace.txt"]) <= len(r.Trace) {
		t.Errorf("trace.txt has no replay header")
	}
	if r, _, err := runSeed(t, 1, arm...); err != nil || r.Bad || len(r.Inconclusive) > 0 {
		t.Fatalf("unbugged: %+v %v", r, err)
	} else if r.Faults == nil || len(r.Faults) == 0 {
		t.Errorf("unbugged faults %v, want the kinds the kill mix fired", r.Faults)
	}
}

// A run stopped before the client did anything is errored (vacuous: and the
// checker's summary), never clean.
func TestRunVacuousErrored(t *testing.T) {
	r, _, err := runSeed(t, 1, "-faults", "0", "-stop", "1ms")
	if err == nil || r != nil || !strings.HasPrefix(err.Error(), "vacuous: ops=0 ") {
		t.Fatalf("%+v %v, want the vacuous: error", r, err)
	}
}

// shardRecords runs seeds a:b through shard.Run and reads its summary.jsonl.
func shardRecords(t *testing.T, a, b int, args ...string) []shard.Record {
	t.Helper()
	be, err := shard.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	tg := Target.Seed(sim.SeedSpec{Wasm: wasm, O: parsed(t, args), Bounds: sim.Bounds{WallLimit: 2 * time.Minute}})
	spec := shard.Spec{Target: tg, Identity: shard.Identity{Image: "sha256:" + strings.Repeat("0", 64), GuestSHA256: "guestsha", Host: "h", Go: "go"},
		A: uint64(a), B: uint64(b), Jobs: 2}
	ctx := context.Background()
	if _, err := shard.Run(ctx, spec, be); err != nil {
		t.Fatal(err)
	}
	sum, err := be.Get(ctx, spec.Prefix()+"summary.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	recs, err := shard.ReadSummary(sum)
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

// The sweep row's seeds 1:2 are the targethash file's rows 1-2 (H1: the
// same shas as the recorded file, whose 30 rows the port must not move).
func TestHashRowsClean(t *testing.T) {
	rows := shard.Verdicts(shardRecords(t, 1, 2, sweepRowArgs(t)...))
	want, err := os.ReadFile(filepath.Join("..", "..", "scripts", "targethash", "nsq.txt"))
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Split(string(want), "\n") // [header, row 1, ..., row 30, ""]
	if got := rows; got != all[1]+"\n"+all[2]+"\n" {
		t.Fatalf("rows of seeds 1:2 under the sweep row:\n%q\nwant the targethash file's rows 1-2:\n%q", got, all[1]+"\n"+all[2]+"\n")
	}
}

// The canary through the shard: its row is violating with the
// ack-without-effect class, and the record carries the class.
func TestHashRowsCanary(t *testing.T) {
	recs := shardRecords(t, 1, 1, "-faults", "4", "-mix", "kill=3", "-eio", "0", "-torn=false", "-tornprofile", "posix", "-bug", "membuf")
	rows := shard.Verdicts(recs)
	f := strings.SplitN(strings.TrimRight(rows, "\n"), " ", 4)
	if len(f) != 4 || f[0] != "1" || f[2] != "violating" || !strings.Contains(f[3], "ack-without-effect") {
		t.Fatalf("canary row %q is not a violating row with the ack-without-effect class", rows)
	}
	if !slices.Contains(recs[0].Classes, "ack-without-effect") || recs[0].Known != nil {
		t.Fatalf("canary record classes %v known %v", recs[0].Classes, recs[0].Known)
	}
}

// Under -swarm the failing seed's trace header carries the seed's drawn
// args and disk model (scenario.Resolve), as the driver wrote the run's
// resolved options, never the sweep's own. -swarm-modes fsyncerr draws the
// failed-fsync model, so some seed's model differs from the sweep's.
func TestArtifactsSwarmHeader(t *testing.T) {
	o := parsed(t, []string{"-swarm", "-swarm-modes", "fsyncerr"})
	tg := newTarget(sim.SeedSpec{Wasm: wasm, O: o}, nil, nil).(*target)
	body := []byte("trace body\n")
	otherModel, otherArgs := false, false
	for seed := uint64(1); seed <= 16; seed++ {
		ro, _, err := scenario.Resolve(seed, o, scenario.GuestOf(wasm))
		if err != nil {
			t.Fatalf("seed %d: resolve: %v", seed, err)
		}
		h, got, err := host.ReadTraceFile(tg.Artifacts(seed, &shard.Outcome{Trace: body})["trace.txt"], host.TraceForView)
		if err != nil || string(got) != string(body) {
			t.Fatalf("seed %d: trace.txt: %v, body %q", seed, err, got)
		}
		if want := append([]string{"-seed", fmt.Sprint(seed)}, sim.Args(ro)...); !slices.Equal(h.Args, want) {
			t.Errorf("seed %d: header args %q, want the drawn %q", seed, h.Args, want)
		}
		if h.Disk != ro.Model().String() {
			t.Errorf("seed %d: header disk %q, want the drawn %q", seed, h.Disk, ro.Model().String())
		}
		otherModel = otherModel || ro.Model().String() != o.Model().String()
		otherArgs = otherArgs || !slices.Equal(sim.Args(ro), sim.Args(o))
	}
	if !otherModel || !otherArgs {
		t.Fatalf("seeds 1..16: a drawn model other than the sweep's %v, drawn args other than the sweep's %v: want both", otherModel, otherArgs)
	}
}
