package scenario

import (
	"bytes"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/sim"
)

// planRun runs a plan the way `raftsim -plan` does: the options come from
// the plan's own args.
func planRun(t *testing.T, w []byte, p *host.Plan) *Outcome {
	t.Helper()
	o := sim.Defaults()
	fs := flag.NewFlagSet("plan", flag.ContinueOnError)
	resolve := sim.Register(fs, &o)
	if err := fs.Parse(p.Args); err != nil {
		t.Fatal(err)
	}
	if err := resolve(); err != nil {
		t.Fatal(err)
	}
	o.Plan = p
	out, err := Run(w, p.Seed, o)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// D2: the materialised plan of a raft seed, written to faults.json and read
// back, replays the seed's trace byte for byte, with the default options
// (seed 1 is the #695 seed) and with every X1 fault on 5 servers.
func TestPlanReplaysSeed(t *testing.T) {
	x := x1(sim.Defaults())
	x.Servers, x.Faults = 5, 8
	x.Mix = host.FaultMix{Partition: 3, OneWay: 2, IsolateLeader: 3, Kill: 2, PowerLoss: 3, Pause: 2, ClockStep: 1, SlowDisk: 3}
	x.MixSpec = "partition=3,oneway=2,leader=3,kill=2,power=3,pause=2,clock=1,slowdisk=3"
	g := sim.Defaults() // P0's guest environ: a plan must carry -gogc/-mem
	g.GOGC, g.MemMiB = "400", 256
	for _, c := range []struct {
		seed uint64
		o    sim.RaftOptions
	}{{1, sim.Defaults()}, {8, x}, {3, g}} {
		p, err := PlanFor(c.seed, c.o, GuestWithSched(true))
		if err != nil {
			t.Fatal(err)
		}
		q, _, err := host.ParsePlan(p.Marshal())
		if err != nil {
			t.Fatal(err)
		}
		if args := strings.Join(q.Args, " "); c.o.GOGC != "" && (!strings.Contains(args, "-gogc 400") || !strings.Contains(args, "-mem 256")) {
			t.Fatalf("plan args lack the guest environ: %s", args)
		}
		a, b := run(t, c.seed, c.o), planRun(t, wasm, q)
		if !bytes.Equal(a.Result.Trace, b.Result.Trace) {
			t.Fatalf("seed %d: plan run %s differs from seed run %s\n%s", c.seed, b.Result.TraceHash, a.Result.TraceHash, p.Marshal())
		}
		t.Logf("seed %d: plan (%d faults, args %v) == seed run, sha256=%s %s", c.seed, len(q.Faults), q.Args, a.Result.TraceHash, a.Report.Summary())
	}
}

// Q1's result, checked in as a regression plan: `mangosim shrink -seed 1` on
// the 4c8f61a guest shrank seed 1's 6 faults to 2 (one leader isolation, then
// a pause of the new leader); re-shrunk with the in-flight partition host,
// whose holds made the earlier plan (with -client-stop 8s) clean. The plan
// shows #695 (log matching among stored entries) on 4c8f61a, v1.8.0 and
// main, whichever guest this test builds. The faults are written out, but the
// seed still draws the message delays: stream layout 3 moved them, so on
// seed 1 the two faults no longer show the class. The plan's seed was 15
// at stream layout 3 (search job streams4-c1-search2); the 1 ms fsync cost
// of 0.2.0 moved it again, and it is now 4, the lowest of 1-200 on which
// the two faults show the class (search job fsb-search2); the faults and
// the note's shrink steps are unchanged.
func TestShrunk695Plan(t *testing.T) {
	b, err := os.ReadFile("../../plans/695-seed1.json")
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Faults) > 2 || !p.Derived || !strings.Contains(p.Note, "merge faults 5+4") {
		t.Fatalf("%d faults, derived=%v note=%q: want 2 faults marked derived from the merge", len(p.Faults), p.Derived, p.Note)
	}
	out := planRun(t, wasm, p)
	if c := out.Report.Classes(); len(c) != 1 || c[0] != "log matching (stored entries)" {
		t.Fatalf("classes %v: %s", c, out.Report.Summary())
	}
	t.Logf("%s%s", p.Describe(), out.Report.Summary())
}

// otherGuest builds the raft guest against the other hashicorp/raft pin
// (4c8f61a if the tests run v1.8.0, v1.8.0 otherwise).
func otherGuest(t *testing.T) ([]byte, string) {
	mf, name := "targets/raft/modfiles/raft-4c8f61a.mod", "4c8f61a"
	if os.Getenv("RAFT_MODFILE") != "" {
		mf, name = "", "v1.8.0 (go.mod)"
	}
	out := filepath.Join(t.TempDir(), "other.wasm")
	args := []string{"build", "-o", out}
	if mf != "" {
		args = append(args, "-modfile", mf)
	}
	gocmd, err := goenv.Tool()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(gocmd, append(args, "./raftguest")...)
	cmd.Dir = "../.."
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the other raft guest: %v\n%s", err, b)
	}
	w, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return w, name
}

// D2: one plan runs against a different guest build. The traces differ on
// some seed (the guest differs), but every fault is applied at the same virtual time to the
// same node: the plan lines, kills, restarts, pauses, clock steps, slow
// disks and leader isolations match line for line.
func TestPlanOtherGuest(t *testing.T) {
	other, name := otherGuest(t)
	if bytes.Equal(other, wasm) {
		t.Fatal("the two guest builds are identical")
	}
	o := sim.Defaults()
	o.Faults = 8
	o.Mix = host.FaultMix{Partition: 1, OneWay: 1, IsolateLeader: 1, Kill: 2, PowerLoss: 2, PowerLossAll: 1, Pause: 2, ClockStep: 2, SlowDisk: 1}
	o.MixSpec = "partition=1,oneway=1,leader=1,kill=2,power=2,powerall=1,pause=2,clock=2,slowdisk=1"
	kinds := map[string]bool{}
	differ := 0 // seeds whose two traces differ
	// Seed 10 (5 before stream layout 2) is the lowest of 1-12 whose two
	// traces differ at layout 2 (job streams3r3-s1).
	for _, seed := range []uint64{1, 3, 10} {
		p, err := PlanFor(seed, o, GuestWithSched(true))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range p.Faults {
			kinds[e.Kind] = true
		}
		a, b := planRun(t, wasm, p), planRun(t, other, p)
		if !bytes.Equal(a.Result.Trace, b.Result.Trace) {
			differ++
		}
		fa, fb := host.FaultLines(a.Result.Trace), host.FaultLines(b.Result.Trace)
		if strings.Join(fa, "\n") != strings.Join(fb, "\n") {
			t.Fatalf("seed %d: faults applied differently on %s:\n%s\n--- vs ---\n%s", seed, name, strings.Join(fa, "\n"), strings.Join(fb, "\n"))
		}
		if len(fa) < len(p.Faults)*2 {
			t.Fatalf("seed %d: only %d fault lines for %d faults", seed, len(fa), len(p.Faults))
		}
		t.Logf("seed %d: %d fault lines identical; this build %s, %s %s", seed, len(fa), a.Result.TraceHash[:16], name, b.Result.TraceHash[:16])
	}
	// A seed's run need not reach code where the two pins differ (seed 1
	// does not since the store fsyncs on open), but some seed must, or the
	// test compares a guest with itself.
	if differ == 0 {
		t.Fatal("every seed gave the same trace on both builds")
	}
	if len(kinds) < 6 {
		t.Fatalf("plans covered only %v", kinds)
	}
}
