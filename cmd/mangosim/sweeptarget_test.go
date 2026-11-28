package main

import (
	"bytes"
	"flag"
	"io"
	"reflect"
	"strings"
	"testing"

	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets"
	"go.escoza.com/mangosim/targets/targetstest"
)

// targetSweepOptions are the target and scenario options mangosim sweep
// resolves for args, through sweepCmd's own path: sweepTarget, then
// registerSweep with that target, the real parse, and the check that the
// parsed -target names the same target.
func targetSweepOptions(t *testing.T, args []string) (sim.Target, sim.RaftOptions) {
	t.Helper()
	rt, err := sweepTarget(args)
	if err != nil {
		t.Fatalf("%q: %v", args, err)
	}
	fs := flag.NewFlagSet("sweep", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	v := registerSweep(fs, rt)
	if err := fs.Parse(args); err != nil {
		t.Fatalf("%q: %v", args, err)
	}
	if err := v.resolve(); err != nil {
		t.Fatalf("%q: %v", args, err)
	}
	if got, err := v.lookupTarget(); err != nil || got.Name != rt.Name {
		t.Fatalf("%q: parsed -target %q (%v), pre-parse %q", args, got.Name, err, rt.Name)
	}
	return rt, *v.o
}

// mangosim sweep -target <name> with no scenario flag resolves <name>'s own
// Flags defaults, for every registry target and every flag form around
// -target (pebble's one server, never raft's three); no -target is the
// default, and a -target that flag parsing does not read as one (after "--",
// after a non-flag argument, or as another flag's value) is no -target.
func TestSweepTargetDefaults(t *testing.T) {
	for _, tg := range targets.All {
		fs := flag.NewFlagSet(tg.Name, flag.ContinueOnError)
		want, resolve := tg.Flags(fs)
		if err := fs.Parse(nil); err != nil || resolve() != nil {
			t.Fatalf("%s: defaults do not resolve", tg.Name)
		}
		other := "pebble"
		if tg.Name == other {
			other = defaultTargetName
		}
		for _, args := range [][]string{
			{"-target", tg.Name},
			// -f v after
			{"-target", tg.Name, "-seeds", "1:1"},
			// -f v before
			{"-shard", "x", "-target", tg.Name},
			// -f=v before
			{"-seeds=1:1", "-target", tg.Name},
			// --f v
			{"--shard", "x", "--target", tg.Name},
			// -target=v
			{"-target=" + tg.Name},
			// --target=v
			{"--target=" + tg.Name, "-seeds", "1:1"},
			// a bool flag before
			{"-no-relax-check", "-target", tg.Name},
			// a bool flag =v before
			{"-fast=false", "-target", tg.Name},
			// the last one wins
			{"-target", other, "-target", tg.Name},
			// "--" ends the flags
			{"-target", tg.Name, "--", "-target", other},
			// a non-flag ends them
			{"-target", tg.Name, "x", "-target", other},
			// three value flags before
			{"-j", "2", "-cache", "c", "-wasm", "w", "-target", tg.Name},
		} {
			rt, o := targetSweepOptions(t, args)
			if rt.Name != tg.Name || !reflect.DeepEqual(o, *want) {
				t.Errorf("%q: target %s options\n %+v\nwant %s's defaults\n %+v", args, rt.Name, o, tg.Name, *want)
			}
		}
	}
	for _, args := range [][]string{
		nil,
		{"-seeds", "1:1"},
		// after "--": an argument
		{"--", "-target", "pebble"},
		// after a non-flag: an argument
		{"x", "-target", "pebble"},
		// -target is -shard's value, pebble an argument
		{"-shard", "-target", "pebble"},
	} {
		if rt, _ := targetSweepOptions(t, args); rt.Name != defaultTargetName {
			t.Errorf("%q: target %s, want %s", args, rt.Name, defaultTargetName)
		}
	}
	if _, o := targetSweepOptions(t, []string{"-shard", "x", "-target", "pebble"}); o.Servers != 1 {
		t.Errorf("-target pebble runs %d servers, want pebble's 1", o.Servers)
	}
}

// sweepTarget's throwaway parse uses the default target's flags, which read
// args the way the named target's flags do only if every registry target
// registers the same flag names, each a bool flag or not alike.
func TestTargetsRegisterTheSameFlags(t *testing.T) {
	shape := func(tg sim.Target) map[string]bool {
		fs := flag.NewFlagSet(tg.Name, flag.ContinueOnError)
		registerSweep(fs, tg)
		m := map[string]bool{}
		fs.VisitAll(func(f *flag.Flag) {
			b, ok := f.Value.(interface{ IsBoolFlag() bool })
			m[f.Name] = ok && b.IsBoolFlag()
		})
		return m
	}
	def, err := targets.Lookup(defaultTargetName)
	if err != nil {
		t.Fatal(err)
	}
	want := shape(def)
	for _, tg := range targets.All {
		if got := shape(tg); !reflect.DeepEqual(got, want) {
			t.Errorf("%s registers flags %v, %s %v: sweepTarget's pre-parse would read args differently", tg.Name, got, def.Name, want)
		}
	}
}

// A -target the pre-parse and the real parse read differently fails the
// sweep closed. The stub's -servers is a bool flag (the default target's
// takes a value), so in `-target zz-bool -servers -target <default>` the
// pre-parse stops at -servers' bad value and names the stub, while the real
// parse with the stub's flags reads the second -target: sweepCmd refuses.
func TestSweepTargetDisagreementFailsClosed(t *testing.T) {
	rt, err := targets.Lookup(defaultTargetName)
	if err != nil {
		t.Fatal(err)
	}
	targetstest.With(t, sim.Target{
		Name: "zz-bool", Summary: "stub entry for this test", Guest: "./x", WASM: "x.wasm",
		Flags: func(fs *flag.FlagSet) (*sim.RaftOptions, func() error) {
			fs.Bool("servers", false, "")
			d := sim.Defaults()
			return &d, func() error { return nil }
		},
		Seed: rt.Seed,
	})
	var so, se bytes.Buffer
	rc := sweepCmd([]string{"-target", "zz-bool", "-servers", "-target", defaultTargetName}, &so, &se)
	if rc != 2 || !strings.Contains(se.String(), "sweepTarget read the command line differently") {
		t.Fatalf("rc=%d stderr %q, want rc 2 and the disagreement error", rc, se.String())
	}
}

// mangosim sweep refuses leftover words after the flags (sweepCmd, right after
// fs.Parse): Go's flag parser stops at the first non-flag word, so a -target
// behind one was never read and the sweep would judge the guest with the
// default raft checker — the vacuous run check_target_args (sweep_lib.sh)
// cannot always see coming (`-torn true -target pebble` passes the bash
// check). rc 2 and the exact stderr line naming the words, for every shape:
// a bool flag given a value, a stray word between flags, words after the
// -- terminator (arguments, not flags).
func TestSweepRefusesLeftoverArguments(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want string
	}{
		{
			args: []string{"-torn", "true", "-target", "pebble"},
			want: "sweep: unexpected argument(s) after the flags: true -target pebble",
		},
		{
			args: []string{"-servers", "1", "stray", "-target", "pebble"},
			want: "sweep: unexpected argument(s) after the flags: stray -target pebble",
		},
		{
			args: []string{"-target", "pebble", "--", "-target", "raft"},
			want: "sweep: unexpected argument(s) after the flags: -target raft",
		},
		{
			args: []string{"--seeds", "1:2", "stray"},
			want: "sweep: unexpected argument(s) after the flags: stray",
		},
	} {
		var so, se bytes.Buffer
		rc := sweepCmd(tt.args, &so, &se)
		if rc != 2 {
			t.Errorf("%q: rc=%d, want 2", tt.args, rc)
		}
		if got := se.String(); got != tt.want+"\n" {
			t.Errorf("%q: stderr %q, want %q", tt.args, got, tt.want+"\n")
		}
	}
}
