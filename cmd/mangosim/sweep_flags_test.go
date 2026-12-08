package main

import (
	"encoding/json"
	"flag"
	"io"
	"strconv"
	"testing"
	"time"

	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets/raft"
)

// sweepFlagsNoEffect lists the scenario flags that must NOT change a sweep's
// run id, each with the reason. Everything else registered by
// sim.Register has to change the raft target's Options(), or two sweeps
// that differ in it would share a results store (D10 -netclose, the clock
// charge flag, ...).
var sweepFlagsNoEffect = map[string]string{
	// (none today: sim.Register holds only flags that change a
	// seed's result. Output paths, -j, -fast, -cache and trace verbosity are
	// sweep or raftsim flags, not scenario flags.)
}

// sweepFlagsTODO lists flags known to be missing from the run id, with the
// PR that fixes them. An entry whose flag now changes the run id fails the
// test, so the entry is removed with the fix.
var sweepFlagsTODO = map[string]string{}

// sweepFlagValues gives, for flags whose non-default value the test cannot
// derive from the flag's type, the argv that sets it (and, for a flag that
// does nothing alone, the prerequisite flags the baseline then also gets).
var sweepFlagValues = map[string]struct{ pre, set []string }{
	"bug":              {set: []string{"-bug", "nosync"}},
	"read":             {set: []string{"-read", "log"}},
	"gogc":             {set: []string{"-gogc", "400"}},
	"mix":              {set: []string{"-mix", "partition=3"}},
	"args":             {set: []string{"-args", "-x 1"}},
	"schedmode":        {set: []string{"-schedmode", "fifo"}},
	"yield":            {set: []string{"-yield", "50"}},
	"swarm-modes":      {pre: []string{"-swarm"}, set: []string{"-swarm-modes", "fsyncerr"}},
	"liveness-at":      {pre: []string{"-liveness"}, set: []string{"-liveness-at", "15s"}},
	"liveness-bound":   {pre: []string{"-liveness"}, set: []string{"-liveness-bound", "8s"}},
	"restart-delay":    {pre: []string{"-restart-on-exit"}, set: []string{"-restart-delay", "1s"}},
	"restart-max":      {pre: []string{"-restart-on-exit"}, set: []string{"-restart-max", "2"}},
	"restart-interval": {pre: []string{"-restart-on-exit"}, set: []string{"-restart-interval", "7s"}},
	"netpower":         {set: []string{"-netpower", "silent"}},
	"keepalive":        {pre: []string{"-netpower", "silent"}, set: []string{"-keepalive", "40s"}},
	"faultpick":        {set: []string{"-faultpick", "n1:5=ok"}},
	"fs":               {set: []string{"-fs", "xfs"}},
}

// nonDefaultArgs is argv that sets f to a value different from its default.
func nonDefaultArgs(t *testing.T, f *flag.Flag) (pre, set []string) {
	t.Helper()
	if v, ok := sweepFlagValues[f.Name]; ok {
		return v.pre, v.set
	}
	one := func(v string) []string { return []string{"-" + f.Name + "=" + v} }
	if g, ok := f.Value.(flag.Getter); ok {
		switch d := g.Get().(type) {
		case bool:
			return nil, one(strconv.FormatBool(!d))
		case int:
			return nil, one(strconv.Itoa(d + 2))
		case uint64:
			return nil, one(strconv.FormatUint(d+2, 10))
		case float64:
			return nil, one(strconv.FormatFloat(d+0.25, 'g', -1, 64))
		case time.Duration:
			return nil, one((d + 7*time.Second).String())
		}
	}
	// Enum-like flags registered with TextVar: try every value the flag may
	// take until one parses and differs from the default.
	for _, c := range []string{"linux", "ordered", "writeback", "posix", "seed"} {
		fs := flag.NewFlagSet("probe", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		o := sim.Defaults()
		sim.Register(fs, &o)
		if fs.Parse(one(c)) == nil && fs.Lookup(f.Name).Value.String() != f.DefValue {
			return nil, one(c)
		}
	}
	t.Fatalf("flag -%s: cannot derive a non-default value; add it to sweepFlagValues", f.Name)
	return nil, nil
}

// sweepRunID is the run id of a sweep parsed from args over the defaults.
func sweepRunID(t *testing.T, args []string) string {
	t.Helper()
	fs := flag.NewFlagSet("sweep", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	o, resolve := raft.Target.Flags(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	if err := resolve(); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	spec := shard.Spec{Target: raft.New(sim.SeedSpec{O: *o}), Identity: shard.Identity{Image: digest, GuestSHA256: "g"}, A: 1, B: 4}
	return spec.RunID()
}

// sweepOptions is the raft target's run-id options JSON of a sweep parsed
// from args over the defaults, decoded.
func sweepOptions(t *testing.T, args []string) map[string]any {
	t.Helper()
	fs := flag.NewFlagSet("sweep", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	o, resolve := raft.Target.Flags(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	if err := resolve(); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	var m map[string]any
	if err := json.Unmarshal(raft.New(sim.SeedSpec{O: *o}).Options(), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// The disk model is part of the sweep run id (WP4 PR3): a default sweep
// names ext4+linux, so it is a different run from a strict one, and a strict
// sweep (-fs posix -fsyncerr posix) names neither field, so it keeps the run
// id every sweep had before the default moved.
func TestSweepRunIDDiskModel(t *testing.T) {
	strict := []string{"-fs", "posix", "-fsyncerr", "posix"}
	if sweepRunID(t, nil) == sweepRunID(t, strict) {
		t.Fatal("a default sweep and a strict (-fs posix -fsyncerr posix) sweep share a run id")
	}
	if d := sweepOptions(t, nil); d["fs"] != "ext4" || d["fsyncerr"] != "linux" {
		t.Fatalf("default sweep options: fs=%v fsyncerr=%v, want ext4 and linux", d["fs"], d["fsyncerr"])
	}
	s := sweepOptions(t, strict)
	for _, k := range []string{"fs", "fsyncerr"} {
		if v, ok := s[k]; ok {
			t.Errorf("strict sweep options name %s=%v: the pre-WP4 run id moved", k, v)
		}
	}
}

// -tornprofile ordered512 (the sector-coin opt-in) is its own sweep run:
// its run id differs from ordered's and its run-id options name it, so a
// sweep under the page grain and one under the sector coin never share
// shards.
func TestSweepRunIDOrdered512(t *testing.T) {
	ord := []string{"-torn", "-tornprofile", "ordered"}
	o512 := []string{"-torn", "-tornprofile", "ordered512"}
	if sweepRunID(t, ord) == sweepRunID(t, o512) {
		t.Fatal("-tornprofile ordered and ordered512 share a sweep run id")
	}
	if got := sweepOptions(t, o512)["tornprofile"]; got != "ordered512" {
		t.Fatalf("run-id options tornprofile=%v, want ordered512", got)
	}
}

// Every flag sim.Register defines (found by iterating the flag set,
// so a new flag is covered the day it is added) must change the sweep run id
// when set to a non-default value, unless it is on sweepFlagsNoEffect (or,
// temporarily, sweepFlagsTODO).
func TestSweepRunIDCoversEveryScenarioFlag(t *testing.T) {
	fs := flag.NewFlagSet("sweep", flag.ContinueOnError)
	raft.Target.Flags(fs)
	n := 0
	fs.VisitAll(func(f *flag.Flag) {
		n++
		t.Run(f.Name, func(t *testing.T) {
			pre, set := nonDefaultArgs(t, f)
			base := sweepRunID(t, pre)
			changed := sweepRunID(t, append(append([]string{}, pre...), set...)) != base
			why, noEffect := sweepFlagsNoEffect[f.Name]
			todo, isTODO := sweepFlagsTODO[f.Name]
			switch {
			case noEffect && changed:
				t.Errorf("-%s is allowlisted as having no effect (%s) but changes the run id; remove it from sweepFlagsNoEffect", f.Name, why)
			case isTODO && changed:
				t.Errorf("-%s now changes the run id; remove it from sweepFlagsTODO (%s)", f.Name, todo)
			case !changed && !noEffect && !isTODO:
				t.Errorf("-%s does not change the sweep run id: add it to the raft target's Options() (only when non-default, so existing run ids stay), or to sweepFlagsNoEffect with a reason", f.Name)
			}
		})
	})
	if n < 15 {
		t.Fatalf("only %d scenario flags found: the iteration is broken", n)
	}
}
