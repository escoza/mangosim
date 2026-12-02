package scenario

import (
	"bytes"
	"flag"
	"reflect"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"
)

// parseOpts parses raftsim-style option flags the way raftsim does, on top
// of Defaults.
func parseOpts(t *testing.T, args []string) sim.RaftOptions {
	t.Helper()
	o := sim.Defaults()
	fs := flag.NewFlagSet("opts", flag.ContinueOnError)
	resolve := sim.Register(fs, &o)
	// the flags raftsim itself owns
	fs.String("seed", "", "")
	fs.String("trace", "", "")
	fs.String("wasm", "", "")
	if err := fs.Parse(args); err != nil {
		t.Fatalf("parse %v: %v", args, err)
	}
	if err := resolve(); err != nil {
		t.Fatalf("resolve %v: %v", args, err)
	}
	return o
}

func swarmOpts(modes ...string) sim.RaftOptions {
	o := sim.Defaults()
	o.Swarm, o.SwarmModes = true, modes
	return o
}

// resolved is o with seed's swarm draw applied for a guest with the sched set.
func resolved(t *testing.T, seed uint64, o sim.RaftOptions) sim.RaftOptions {
	t.Helper()
	ro, _, err := Resolve(seed, o, GuestWithSched(true))
	if err != nil {
		t.Fatal(err)
	}
	return ro
}

// The materialisers refuse a swarm without the guest (the zero Guest), and
// Config refuses an unresolved swarm: a caller cannot write a swarm run's
// flags, plan or config without saying which guest it is for.
func TestSwarmNeedsGuest(t *testing.T) {
	o := swarmOpts(host.SwarmModeSched)
	if _, _, err := Resolve(1, o, Guest{}); err == nil {
		t.Error("Resolve accepted the zero Guest")
	}
	if _, _, err := SwarmHeaderArgs(1, nil, o, Guest{}); err == nil {
		t.Error("SwarmHeaderArgs accepted the zero Guest")
	}
	if _, err := PlanFor(1, o, Guest{}); err == nil {
		t.Error("PlanFor accepted the zero Guest")
	}
	mustPanic := func(name string, f func()) {
		defer func() {
			if recover() == nil {
				t.Errorf("%s did not panic", name)
			}
		}()
		f()
	}
	mustPanic("ApplySwarm", func() { ApplySwarm(host.SwarmDraw(1, o.SwarmSpace()), o, Guest{}) })
	mustPanic("Config", func() { Config(1, o) })
	// Off, the guest is not needed.
	if _, _, err := Resolve(1, sim.Defaults(), Guest{}); err != nil {
		t.Error(err)
	}
}

// A replay line whose draw cannot be resolved says so: the unresolved line
// plus " # replay flags unresolved: <err>" instead of a wrong command printed
// as if right (raftsim's sweep BAD/ERRORED lines print ReplayCommand
// verbatim). A resolved line carries no marker and is what it was.
func TestReplayCommandUnresolved(t *testing.T) {
	const marker = " # replay flags unresolved: "
	plan := swarmOpts()
	plan.Plan = &host.Plan{}
	branch := swarmOpts()
	branch.Branch = &host.Branch{}
	for _, tc := range []struct {
		name string
		o    sim.RaftOptions
		g    Guest
	}{
		{"zero guest", swarmOpts(), Guest{}},
		{"plan", plan, GuestWithSched(true)},
		{"branch", branch, GuestWithSched(true)},
	} {
		_, _, err := Resolve(1, tc.o, tc.g)
		if err == nil {
			t.Fatalf("%s: Resolve succeeded, want the failure the marker carries", tc.name)
		}
		bare := tc.o
		bare.Swarm, bare.SwarmModes = false, nil
		want := ReplayCommand(1, bare, Guest{}) + marker + err.Error()
		if cmd := ReplayCommand(1, tc.o, tc.g); cmd != want {
			t.Errorf("%s: replay line %q, want the unresolved line plus the marker: %q", tc.name, cmd, want)
		}
	}
	// Off, and a resolved swarm draw: no marker, and a resolved line is the
	// line of the drawn flags (byte-identical to a non-swarm run's).
	if cmd := ReplayCommand(1, sim.Defaults(), Guest{}); strings.Contains(cmd, marker) {
		t.Errorf("swarm off marked unresolved: %q", cmd)
	}
	sw := ReplayCommand(1, swarmOpts(), GuestWithSched(true))
	if strings.Contains(sw, marker) {
		t.Errorf("resolved swarm line marked unresolved: %q", sw)
	}
	if plain := ReplayCommand(1, resolved(t, 1, swarmOpts()), Guest{}); sw != plain {
		t.Errorf("resolved swarm line %q is not the drawn flags' line %q", sw, plain)
	}
}

// Off, a Config is what it was: the swarm fields are inert unless Swarm is
// set, no draw is made, and sim.Args emits no swarm flag.
func TestSwarmOffConfigUnchanged(t *testing.T) {
	x := x1(sim.Defaults())
	x.Servers, x.Faults = 5, 8
	for _, base := range []sim.RaftOptions{sim.Defaults(), x} {
		withModes := base
		withModes.SwarmModes = []string{host.SwarmModeFsyncErr} // set but Swarm off: ignored
		for seed := uint64(1); seed <= 5; seed++ {
			a, b := Config(seed, base), Config(seed, withModes)
			for id := 0; id <= a.Servers; id++ {
				if !reflect.DeepEqual(a.Args(id), b.Args(id)) {
					t.Fatalf("seed %d node %d: guest args differ", seed, id)
				}
			}
			a.Args, b.Args = nil, nil
			if !reflect.DeepEqual(a, b) {
				t.Fatalf("seed %d: Config changed by inert swarm fields:\n%+v\n%+v", seed, a, b)
			}
		}
		for _, f := range sim.Args(withModes) {
			if strings.HasPrefix(f, "-swarm") {
				t.Fatalf("sim.Args with Swarm off emits %s", f)
			}
		}
		if h, c, err := SwarmHeaderArgs(3, []string{"-seed", "3"}, withModes, GuestWithSched(true)); err != nil || c != nil || !reflect.DeepEqual(h, []string{"-seed", "3"}) {
			t.Fatalf("SwarmHeaderArgs with Swarm off: %v %v %v", h, c, err)
		}
	}
	// And on, it does change the config.
	if a, b := Config(7, sim.Defaults()), Config(7, resolved(t, 7, swarmOpts())); reflect.DeepEqual(a.RandFaults, b.RandFaults) && a.Servers == b.Servers && a.FaultMix == b.FaultMix {
		t.Fatalf("seed 7 -swarm left the config alone")
	}
}

// The draw reaches the run: servers, faults and mix of the Config are the
// choice's, and distinct seeds draw distinct configurations.
func TestSwarmConfigIsDraw(t *testing.T) {
	seen := map[string]bool{}
	for seed := uint64(1); seed <= 40; seed++ {
		o := swarmOpts()
		c := host.SwarmDraw(seed, o.SwarmSpace())
		cfg := Config(seed, resolved(t, seed, o))
		if cfg.Servers != c.Servers || cfg.Nodes != c.Servers+1 || cfg.RandFaults != c.Faults || cfg.FaultMix != c.Mix {
			t.Fatalf("seed %d: config does not follow the draw %+v", seed, c)
		}
		if got := cfg.Args(0); !strings.Contains(strings.Join(got, " "), "-clients") {
			// -clients rides in the extra args: every node gets them.
			t.Fatalf("seed %d: node args %v lack -clients", seed, got)
		}
		seen[strings.Join(sim.Args(ApplySwarm(c, sim.Defaults(), GuestWithSched(true))), " ")] = true
	}
	if len(seen) < 35 {
		t.Fatalf("40 seeds gave %d distinct configurations", len(seen))
	}
}

// ApplySwarm keeps the user's other options and replaces -clients wherever
// it was given.
func TestSwarmKeepsOtherOptions(t *testing.T) {
	o := swarmOpts()
	o.Bugs = "nosync"
	o.ExtraArgs = []string{"-store", "wal", "-clients", "9", "-clients=8", "--clients", "7", "-keys", "4"}
	o.EIO = 0.5 // a rate the draw leaves inactive keeps this value
	for seed := uint64(1); seed <= 20; seed++ {
		c := host.SwarmDraw(seed, o.SwarmSpace())
		a := ApplySwarm(c, o, GuestWithSched(true))
		if a.Swarm || a.SwarmModes != nil || a.Bugs != "nosync" {
			t.Fatalf("seed %d: %+v", seed, a)
		}
		if c.EIO == 0 && a.EIO != 0.5 || c.EIO != 0 && a.EIO != c.EIO {
			t.Fatalf("seed %d: eio %v with draw %v", seed, a.EIO, c.EIO)
		}
		want := []string{"-store", "wal", "-keys", "4", "-clients", string(rune('0' + c.Clients))}
		if !reflect.DeepEqual(a.ExtraArgs, want) {
			t.Fatalf("seed %d: extra args %v, want %v", seed, a.ExtraArgs, want)
		}
	}
}

// sim.Args of an applied draw is canonical: parsing it back through the
// raftsim flags gives the same options, floats and durations included.
func TestSwarmArgsCanonical(t *testing.T) {
	sp := swarmOpts(host.SwarmModes...)
	for seed := uint64(1); seed <= 300; seed++ {
		a, c, err := Resolve(seed, sp, GuestWithSched(true))
		if err != nil || c == nil {
			t.Fatalf("seed %d: %v %v", seed, c, err)
		}
		args := sim.Args(a)
		for _, f := range args {
			if strings.HasPrefix(f, "-swarm") {
				t.Fatalf("seed %d: applied args carry %s: %v", seed, f, args)
			}
		}
		b := parseOpts(t, args)
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("seed %d: args %v parse to different options:\n%+v\n%+v", seed, args, a, b)
		}
		if got := sim.Args(b); !reflect.DeepEqual(got, args) {
			t.Fatalf("seed %d: args not canonical: %v vs %v", seed, got, args)
		}
	}
}

func TestSwarmFlags(t *testing.T) {
	o := parseOpts(t, []string{"-swarm", "-swarm-modes", "tornprofile,fsyncerr"})
	if !o.Swarm || !reflect.DeepEqual(o.SwarmModes, []string{"fsyncerr", "tornprofile"}) {
		t.Fatalf("flags gave %+v", o)
	}
	if got := strings.Join(sim.Args(o), " "); !strings.HasSuffix(got, "-swarm -swarm-modes fsyncerr,tornprofile") {
		t.Fatalf("unresolved args %q", got)
	}
	for _, bad := range [][]string{{"-swarm-modes", "fsyncerr"}, {"-swarm", "-swarm-modes", "nope"}} {
		o := sim.Defaults()
		fs := flag.NewFlagSet("bad", flag.ContinueOnError)
		resolve := sim.Register(fs, &o)
		if err := fs.Parse(bad); err != nil {
			t.Fatal(err)
		}
		if resolve() == nil {
			t.Fatalf("%v accepted", bad)
		}
	}
}

func TestSwarmHeaderArgsStrip(t *testing.T) {
	o := swarmOpts("fsyncerr")
	for _, in := range [][]string{
		{"-wasm", "r.wasm", "-seed", "7", "-swarm", "-swarm-modes", "fsyncerr", "-trace", "t.txt"},
		{"-wasm", "r.wasm", "-seed", "7", "--swarm=true", "-swarm-modes=fsyncerr", "-trace", "t.txt"},
	} {
		out, c, err := SwarmHeaderArgs(7, in, o, GuestWithSched(true))
		if err != nil || c == nil {
			t.Fatal(c, err)
		}
		line := strings.Join(out, " ")
		if strings.Contains(line, "-swarm") || !strings.HasPrefix(line, "-wasm r.wasm -seed 7 -trace t.txt -servers ") {
			t.Fatalf("header args %q", line)
		}
		if !c.Has(host.SwarmModeFsyncErr) || !strings.Contains(line, "-mix partition=") {
			t.Fatalf("header args %q lack the drawn flags (%+v)", line, c)
		}
	}
}

func TestSwarmRefusesPlanAndBranch(t *testing.T) {
	o := swarmOpts()
	o.Branch = &host.Branch{}
	if _, err := Run(wasm, 1, o); err == nil {
		t.Fatal("-swarm -branch ran")
	}
	if _, err := Snapshot(wasm, o); err == nil {
		t.Fatal("-swarm snapshot taken")
	}
	o.Branch, o.Plan = nil, &host.Plan{}
	if _, err := Run(wasm, 1, o); err == nil {
		t.Fatal("-swarm -plan ran")
	}
}

// Q6: a swarm run replays from its header alone. The header's args hold the
// drawn flags and no -swarm; a plain run of those args, on a parse that has
// never heard of swarm mode, gives the same trace, and the header keeps the
// structured choice.
func TestSwarmReplayFromArgs(t *testing.T) {
	for _, c := range []struct {
		seed  uint64
		modes []string
	}{{7, nil}, {8, []string{host.SwarmModeFsyncErr, host.SwarmModeTornProfile}}} {
		o := swarmOpts(c.modes...)
		a := run(t, c.seed, o)
		args, choice, err := SwarmHeaderArgs(c.seed, []string{"-seed", "x"}, o, GuestWithSched(true))
		if err != nil {
			t.Fatal(err)
		}
		h := host.NewHeader(wasm, c.seed, args, a.Options.Model()) // the drawn model, as raftsim -trace
		h.Swarm = choice
		got, body, err := host.ReadTraceFile(h.Marshal(a.Result.Trace), host.TraceForView)
		if err != nil || !bytes.Equal(body, a.Result.Trace) {
			t.Fatalf("seed %d: header round trip: %v", c.seed, err)
		}
		if choice == nil || !reflect.DeepEqual(got.Swarm, choice) || !reflect.DeepEqual(*choice, host.SwarmDraw(c.seed, o.SwarmSpace())) {
			t.Fatalf("seed %d: header swarm %+v, drawn %+v", c.seed, got.Swarm, choice)
		}
		for _, f := range got.Args {
			if strings.HasPrefix(f, "-swarm") {
				t.Fatalf("seed %d: header args carry %s", c.seed, f)
			}
		}
		ro := parseOpts(t, got.Args)
		if ro.Swarm {
			t.Fatal("replay options still have Swarm")
		}
		b := run(t, c.seed, ro)
		if !bytes.Equal(a.Result.Trace, b.Result.Trace) {
			t.Fatalf("seed %d: replay from header args %v gave %s, swarm run %s", c.seed, got.Args, b.Result.TraceHash, a.Result.TraceHash)
		}
		if plain := run(t, c.seed, sim.Defaults()); bytes.Equal(plain.Result.Trace, a.Result.Trace) {
			t.Fatalf("seed %d: the swarm run is the default run", c.seed)
		}
		t.Logf("seed %d: %v replays, sha256=%s %s", c.seed, got.Args, a.Result.TraceHash, a.Report.Summary())
	}
}

// Q6: the plan of a swarm seed is an ordinary plan: its args are the drawn
// flags, and running it gives the swarm run's trace.
func TestSwarmPlanRoundTrip(t *testing.T) {
	o := swarmOpts()
	for _, seed := range []uint64{7, 9} {
		p, err := PlanFor(seed, o, GuestWithSched(true))
		if err != nil {
			t.Fatal(err)
		}
		if line := strings.Join(p.Args, " "); strings.Contains(line, "-swarm") || !strings.Contains(line, "-mix partition=") {
			t.Fatalf("plan args %q", line)
		}
		q, _, err := host.ParsePlan(p.Marshal())
		if err != nil {
			t.Fatal(err)
		}
		a, b := run(t, seed, o), planRun(t, wasm, q)
		if !bytes.Equal(a.Result.Trace, b.Result.Trace) {
			t.Fatalf("seed %d: plan run %s differs from swarm run %s\n%s", seed, b.Result.TraceHash, a.Result.TraceHash, p.Marshal())
		}
		if !strings.Contains(ReplayCommand(seed, o, GuestWithSched(true)), "-mix partition=") || strings.Contains(ReplayCommand(seed, o, GuestWithSched(true)), "-swarm") {
			t.Fatalf("replay command %q", ReplayCommand(seed, o, GuestWithSched(true)))
		}
	}
}
