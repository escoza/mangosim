package raft

import (
	"bytes"
	"flag"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
)

// digest is the fake image digest the run-id tests stamp on their shards.
const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// -clockphase changes every trace whose guest reads wall time, so a phased
// sweep is a different run id; off (the default) leaves the options JSON, and
// so every existing run id, unchanged.
func TestSweepClockPhaseRunID(t *testing.T) {
	d := sim.Defaults()
	id := func(o sim.RaftOptions) string {
		return shard.Spec{Target: New(sim.SeedSpec{O: o}), Identity: shard.Identity{Image: digest, GuestSHA256: "g"}, A: 1, B: 4}.RunID()
	}
	if strings.Contains(string(New(sim.SeedSpec{O: d}).Options()), "clockphase") {
		t.Fatalf("off options mention clockphase: %s", New(sim.SeedSpec{O: d}).Options())
	}
	on := d
	on.ClockPhase = host.ClockPhaseSeed
	if !strings.Contains(string(New(sim.SeedSpec{O: on}).Options()), `"clockphase":"seed"`) {
		t.Fatalf("seed options lack clockphase: %s", New(sim.SeedSpec{O: on}).Options())
	}
	if id(d) == id(on) {
		t.Errorf("run ids equal: off=%s seed=%s", id(d), id(on))
	}
	// Two computations of the same options are one run id: Options must not
	// depend on map order, a clock or anything else that varies per call.
	if stable, again := id(on), id(on); stable != again {
		t.Errorf("run id not stable: %s vs %s", stable, again)
	}
}

// -clockcharge changes every trace, so a charged sweep is a different run id;
// off (the default) leaves the options JSON, and so every existing run id,
// unchanged.
func TestSweepClockChargeRunID(t *testing.T) {
	d := sim.Defaults()
	id := func(o sim.RaftOptions) string {
		return shard.Spec{Target: New(sim.SeedSpec{O: o}), Identity: shard.Identity{Image: digest, GuestSHA256: "g"}, A: 1, B: 4}.RunID()
	}
	if strings.Contains(string(New(sim.SeedSpec{O: d}).Options()), "clockcharge") {
		t.Fatalf("off options mention clockcharge: %s", New(sim.SeedSpec{O: d}).Options())
	}
	a, b := d, d
	a.ClockCharge = time.Microsecond
	b.ClockCharge = 10 * time.Microsecond
	if !strings.Contains(string(New(sim.SeedSpec{O: a}).Options()), `"clockcharge":"1µs"`) {
		t.Fatalf("1us options lack clockcharge: %s", New(sim.SeedSpec{O: a}).Options())
	}
	if id(d) == id(a) || id(a) == id(b) || id(d) == id(b) {
		t.Errorf("run ids not distinct: off=%s 1us=%s 10us=%s", id(d), id(a), id(b))
	}
	// Two computations of the same options are one run id (see TestSweepClockPhaseRunID).
	if stable, again := id(a), id(a); stable != again {
		t.Errorf("run id not stable: %s vs %s", stable, again)
	}
}

// D10: -netclose linux is a different run id; the default (posix) leaves the
// options JSON, and so every existing run id, unchanged.
func TestSweepNetCloseRunID(t *testing.T) {
	d := sim.Defaults()
	lin := d
	lin.NetClose = host.CloseLinux
	posix, linux := New(sim.SeedSpec{O: d}), New(sim.SeedSpec{O: lin})
	if strings.Contains(string(posix.Options()), "netclose") {
		t.Fatalf("posix options mention netclose: %s", posix.Options())
	}
	if !strings.Contains(string(linux.Options()), `"netclose":"linux"`) {
		t.Fatalf("linux options lack netclose: %s", linux.Options())
	}
	id := func(tg shard.Target) string {
		return shard.Spec{Target: tg, Identity: shard.Identity{Image: digest, GuestSHA256: "g"}, A: 1, B: 4}.RunID()
	}
	if id(posix) == id(linux) {
		t.Errorf("posix and linux share run id %s", id(posix))
	}
}

// D11: -netpower silent and -keepalive are part of the run id; the defaults
// leave the options JSON, and so every existing run id, unchanged.
func TestSweepNetPowerRunID(t *testing.T) {
	d := sim.Defaults()
	silent, ka := d, d
	silent.PowerLoss = host.PowerLossSilent
	ka.PowerLoss, ka.KeepAlive = host.PowerLossSilent, 40*time.Second
	base, sil, kal := New(sim.SeedSpec{O: d}), New(sim.SeedSpec{O: silent}), New(sim.SeedSpec{O: ka})
	if s := string(base.Options()); strings.Contains(s, "netpower") || strings.Contains(s, "keepalive") {
		t.Fatalf("default options mention D11: %s", s)
	}
	if !strings.Contains(string(sil.Options()), `"netpower":"silent"`) || !strings.Contains(string(kal.Options()), `"keepalive":40000000000`) {
		t.Fatalf("options lack the D11 fields: %s %s", sil.Options(), kal.Options())
	}
	id := func(tg shard.Target) string {
		return shard.Spec{Target: tg, Identity: shard.Identity{Image: digest, GuestSHA256: "g"}, A: 1, B: 4}.RunID()
	}
	if id(base) == id(sil) || id(sil) == id(kal) || id(base) == id(kal) {
		t.Errorf("run ids collide: %s %s %s", id(base), id(sil), id(kal))
	}
}

// Q6: -swarm changes what every seed means, so it is part of the run id; and
// without it the options JSON has no swarm key (older shards keep their ids).
func TestSweepSwarmRunIDDiffers(t *testing.T) {
	d := sim.Defaults()
	plain := New(sim.SeedSpec{O: d})
	sw := d
	sw.Swarm = true
	swarm := New(sim.SeedSpec{O: sw})
	modes := sw
	modes.SwarmModes = []string{"fsyncerr", "tornprofile"}
	swarmModes := New(sim.SeedSpec{O: modes})
	rev := sw
	rev.SwarmModes = []string{"tornprofile", "fsyncerr"}
	swarmRev := New(sim.SeedSpec{O: rev})
	// -swarm-modes without -swarm does nothing and must not change the id.
	inert := d
	inert.SwarmModes = []string{"fsyncerr"}
	plainModes := New(sim.SeedSpec{O: inert})

	if strings.Contains(string(plain.Options()), "swarm") {
		t.Fatalf("plain options mention swarm: %s", plain.Options())
	}
	id := func(tg shard.Target) string {
		return shard.Spec{Target: tg, Identity: shard.Identity{Image: digest, GuestSHA256: "g"}, A: 1, B: 4}.RunID()
	}
	ids := map[string]string{"plain": id(plain), "swarm": id(swarm), "swarm+modes": id(swarmModes)}
	if ids["plain"] == ids["swarm"] || ids["swarm"] == ids["swarm+modes"] || ids["plain"] == ids["swarm+modes"] {
		t.Errorf("run ids collide: %v", ids)
	}
	if id(swarmRev) != id(swarmModes) {
		t.Error("the order of -swarm-modes changes the run id")
	}
	if id(plainModes) != id(plain) {
		t.Error("-swarm-modes without -swarm changes the run id")
	}
}

// TestRegistryValues pins the entry's values: the commands read their guest
// build, -wasm defaults and target name from them (after step 5-b no string
// literal in cmd/mangosim names raft except allowlisted prose and the default
// name, TestCommandsReadRaftFromTheRegistry), so a drifted
// value changes what sweep and bench run and build. The literals are the
// values the commands used to hold by hand.
func TestRegistryValues(t *testing.T) {
	want := []struct{ field, got, want string }{
		{"Name", Target.Name, "raft"},
		{"Summary", Target.Summary, "hashicorp/raft 3-node kv (raftguest)"},
		{"Guest", Target.Guest, "./raftguest"},
		{"Modfile", Target.Modfile, "targets/raft/modfiles/raft-4c8f61a.mod"},
		{"WASM", Target.WASM, "raft.wasm"},
	}
	for _, w := range want {
		if w.got != w.want {
			t.Errorf("Target.%s = %q, want %q", w.field, w.got, w.want)
		}
	}
}

// TestFlagsAreTheScenarioDefaults pins Flags against the hand-written pair
// every command used to hold (d := defaults; register(fs, &d)): parsing the
// same arguments through both gives the same run id, so the flags sweep,
// guide, replay, shrink, nightly and bench parse cannot have moved.
func TestFlagsAreTheScenarioDefaults(t *testing.T) {
	for _, args := range [][]string{nil, {"-servers", "5"}, {"-fs", "posix", "-fsyncerr", "posix"}, {"-swarm", "-faults", "2"}} {
		viaFlags := flag.NewFlagSet("via Flags", flag.ContinueOnError)
		viaFlags.SetOutput(io.Discard)
		o, resolve := Target.Flags(viaFlags)
		if err := viaFlags.Parse(args); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if err := resolve(); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		hand := flag.NewFlagSet("hand-written", flag.ContinueOnError)
		hand.SetOutput(io.Discard)
		d := sim.Defaults()
		hresolve := sim.Register(hand, &d)
		if err := hand.Parse(args); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if err := hresolve(); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if got, want := string(sim.RunID(*o)), string(sim.RunID(d)); got != want {
			t.Errorf("%v: Flags run id %s, hand-written pair's %s", args, got, want)
		}
	}
}

// The sweep's relax-check replay goes through RelaxBounded, whose options
// come from Bounds.Apply: one place builds every bounded options set, so no
// caller can hand scenario.RelaxCheck an unbounded copy. The mutant that
// reverts the call to scenario.RelaxCheck(t.wasm, seed, t.o) fails here (and
// the runtime behaviour is TestRelaxCheckReplayIsBounded in cmd/mangosim).
func TestRelaxCheckGoesThroughBounds(t *testing.T) {
	src, err := os.ReadFile("target.go")
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(src, []byte("scenario.RelaxCheck(")); n != 1 {
		t.Fatalf("target.go holds %d scenario.RelaxCheck( calls, want exactly the one inside RelaxBounded", n)
	}
	if !bytes.Contains(src, []byte("rr, err := RelaxBounded(t.bounds, context.Background(), t.wasm, seed, t.o)")) {
		t.Fatal("the relax-check replay does not go through RelaxBounded")
	}
	if !bytes.Contains(src, []byte("ro, cancel := b.Apply(parent, o)")) ||
		!bytes.Contains(src, []byte("scenario.RelaxCheck(wasm, seed, ro)")) {
		t.Fatal("RelaxBounded does not build the replay options with Bounds.Apply")
	}
}

// TestOutcomeRecordFields pins the PR-4 record fields' path from the report
// (checker.countTags): the sweep readers read these instead of the summary
// string, so a target that drops one, or swaps tagged for untagged, writes a
// record the readers misread.
func TestOutcomeRecordFields(t *testing.T) {
	out := &scenario.Outcome{
		Result: &host.Result{TraceHash: "abc", Trace: []byte("t\n"), Steps: 7, VirtEnd: time.Second},
		Report: &checker.Report{
			ClientOps: 9,
			Amnesia:   []string{"n0.1 at 2.1s"},
			Violations: []checker.Violation{
				checker.NewViolation("state machine safety: index 5 applied as (t2,aa) by n0.0 and (t3,bb) by n0.1 [node-amnesia: n0.1 at 2.1s]"),
				checker.NewViolation("election safety: term 3 voted twice"),
				checker.NewViolation("liveness: client stuck within 1s of 10s: core n0 applied up to index 3 (was 3) but no put of the client was acknowledged [core-damaged-before-at: n0 disk: EIO fsync ino=4 at 2s]"),
			},
		},
	}
	r := Outcome(out)
	if r.ClientOps != 9 || r.AmnesiaTagged != 1 || r.AmnesiaUntagged != 2 || !r.LivenessDamaged {
		t.Fatalf("record fields = client_ops %d tagged %d untagged %d damaged %v, want 9, 1, 2, true",
			r.ClientOps, r.AmnesiaTagged, r.AmnesiaUntagged, r.LivenessDamaged)
	}
}
