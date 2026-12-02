package scenario

import (
	"flag"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"
)

// parseOpts parses args over Defaults() with sim.Register.
func parseLive(args ...string) (sim.RaftOptions, error) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	o := sim.Defaults()
	resolve := sim.Register(fs, &o)
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	return o, resolve()
}

// The liveness flags round-trip through sim.Args and ReplayCommand, are
// absent when off, and -liveness-at/-bound fail without -liveness or below 0.
func TestLivenessFlags(t *testing.T) {
	if a := strings.Join(sim.Args(sim.Defaults()), " "); strings.Contains(a, "liveness") {
		t.Fatalf("default args carry liveness: %s", a)
	}
	for _, args := range [][]string{{"-liveness"}, {"-liveness", "-liveness-at", "15s", "-liveness-bound", "8s"}} {
		o, err := parseLive(args...)
		if err != nil {
			t.Fatal(err)
		}
		back, err := parseLive(sim.Args(o)...)
		if err != nil {
			t.Fatal(err)
		}
		if back.Liveness != o.Liveness || back.LivenessAt != o.LivenessAt || back.LivenessBound != o.LivenessBound {
			t.Errorf("%v: round trip gave %v %v %v", args, back.Liveness, back.LivenessAt, back.LivenessBound)
		}
		if rc := ReplayCommand(1, o, GuestWithSched(false)); !strings.Contains(rc, " "+strings.Join(args, " ")) {
			t.Errorf("replay command %q lacks %v", rc, args)
		}
	}
	for _, args := range [][]string{{"-liveness-at", "15s"}, {"-liveness-bound", "8s"}, {"-liveness", "-liveness-at", "-1s"}} {
		if _, err := parseLive(args...); err == nil {
			t.Errorf("%v: no error", args)
		}
	}
}

// Off, Config has no phase, the default stop time and the guest args as
// before; on, the phase is 14s/6s with the core unpinned, the run lasts to
// At+Bound+5s and the client issues ops to At+Bound and dumps 1s later,
// with an explicit -args flag still winning. A plan's phase wins.
func TestLivenessConfig(t *testing.T) {
	off := Config(1, sim.Defaults())
	if off.Liveness != nil || off.StopAt != 20*time.Second {
		t.Fatalf("off: liveness %v stop %v", off.Liveness, off.StopAt)
	}
	if got, want := off.Args(3), []string{"-id", "3", "-n", "3", "-read", "mix", "-role", "client"}; !slices.Equal(got, want) {
		t.Fatalf("off: client args %v, want %v", got, want)
	}
	o := sim.Defaults()
	o.Liveness, o.ExtraArgs = true, []string{"-client-stop", "30s"}
	c := Config(1, o)
	if l := c.Liveness; l == nil || l.At.D() != 14*time.Second || l.Bound.D() != 6*time.Second || l.Core != nil {
		t.Fatalf("on: liveness %+v", c.Liveness)
	}
	if c.StopAt != 25*time.Second {
		t.Errorf("on: stop %v, want 25s", c.StopAt)
	}
	a := strings.Join(c.Args(3), " ")
	if !strings.HasSuffix(a, "-client-stop 20s -dump 21s -client-stop 30s") {
		t.Errorf("on: client args %q", a)
	}
	o.StopAt = 40 * time.Second
	if c := Config(1, o); c.StopAt != 40*time.Second {
		t.Errorf("a longer -stop was shortened to %v", c.StopAt)
	}
	o = sim.Defaults()
	o.Plan = &host.Plan{Liveness: &host.LivenessSpec{At: host.Dur(10 * time.Second), Bound: host.Dur(4 * time.Second), Core: []int{1, 2}}}
	if c := Config(1, o); c.Liveness == nil || !slices.Equal(c.Liveness.Core, []int{1, 2}) || c.StopAt != 20*time.Second {
		t.Errorf("plan phase: liveness %+v stop %v", c.Liveness, c.StopAt)
	}
}

// A -liveness run writes its phase line, and its plan (PlanFor) pins the
// drawn core and replays the run byte for byte.
func TestLivenessRunReplaysFromPlan(t *testing.T) {
	o := sim.Defaults()
	o.Liveness = true
	out := run(t, 2, o)
	if !strings.Contains(string(out.Result.Trace), "14.000000000 sim   LIVENESS core=") {
		t.Fatal("no LIVENESS line at 14s")
	}
	p, err := PlanFor(2, o, GuestOf(wasm))
	if err != nil {
		t.Fatal(err)
	}
	if p.Liveness == nil || len(p.Liveness.Core) != 2 || !slices.Contains(p.Args, "-liveness") {
		t.Fatalf("plan liveness %+v args %v", p.Liveness, p.Args)
	}
	po, err := parseLive(p.Args...)
	if err != nil {
		t.Fatal(err)
	}
	q, _, err := host.ParsePlan(p.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	po.Plan = q
	if got := run(t, q.Seed, po); got.Result.TraceHash != out.Result.TraceHash {
		t.Fatalf("plan run %s, seed run %s", got.Result.TraceHash, out.Result.TraceHash)
	}
}
