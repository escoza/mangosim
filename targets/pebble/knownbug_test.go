// The pebble target's known-bug registry test (the
// counterpart of adapters/paxi/scenario/knownbug_test.go). The pebble scenario
// itself is raftguest/scenario with the options of target.go (flags).

package pebble

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"testing"

	"go.escoza.com/mangosim/knownbug"
	"go.escoza.com/mangosim/sim"

	"go.escoza.com/mangosim/targets/pebble/check"
)

// bugTarget is the knownbug.Bug.Target this adapter owns.
const bugTarget = "pebble"

// pebbleChecks are the adapter-side checks of knownbug.Validate. Each fails
// closed: a target other than pebble, an unknown class, a mask (pebble has no
// overlay), a rule or unparseable args is an error, never a pass.
func pebbleChecks() knownbug.Checks {
	return knownbug.Checks{
		ClassKnown: func(tg, class string) bool {
			known, _ := check.ClassKnown(class)
			return tg == bugTarget && known
		},
		MaskExists: func(string, string) bool { return false }, // pebble has no source overlay
		ParseRule: func(string) error {
			return errors.New("no rule parser wired yet (host.ParseRules, plan C1)")
		},
		ParseRepro: func(tg string, args []string) error {
			if tg != bugTarget {
				return fmt.Errorf("target %q is not %q", tg, bugTarget)
			}
			fs := flag.NewFlagSet("repro", flag.ContinueOnError)
			fs.SetOutput(io.Discard)
			o := sim.Defaults()
			resolve := sim.Register(fs, &o)
			if err := fs.Parse(args); err != nil {
				return err
			}
			if fs.NArg() != 0 {
				return fmt.Errorf("stray arguments %q", fs.Args())
			}
			return resolve()
		},
	}
}

// wantPebbleRows is whether the registry must hold a pebble row. The pebble
// rows are held (knownbug/bugs-held.json): teardown_held_test.go, which the
// public export leaves out with them, sets it in its init, so the private tree
// wants at least one row and the export none.
var wantPebbleRows bool

// TestKnownBugRegistryPebble validates every pebble row of the registry against
// this adapter: its root and consequence classes are classes the checker
// prints, with the right warning bit, and its repro args parse.
func TestKnownBugRegistryPebble(t *testing.T) {
	reg, err := knownbug.Load()
	if err != nil {
		t.Fatal(err)
	}
	rows := reg.For(bugTarget)
	if wantPebbleRows != (len(rows) > 0) {
		t.Fatalf("%d pebble rows in the registry, want rows %v", len(rows), wantPebbleRows)
	}
	if len(rows) == 0 {
		return // Validate rejects an empty registry; the export has no pebble row to check
	}
	if err := knownbug.Validate(rows, pebbleChecks()); err != nil {
		t.Fatal(err)
	}
	for _, b := range rows {
		known, warn := check.ClassKnown(b.Sig.Class)
		if !known || warn != b.Sig.Warn {
			t.Errorf("%s: class %q: known %v, checker warning class %v, row Sig.Warn %v", b.ID, b.Sig.Class, known, warn, b.Sig.Warn)
		}
		for _, q := range b.Consequences {
			if known, warn := check.ClassKnown(q.Class); !known || warn {
				t.Errorf("%s: consequence class %q: known %v, warning %v; want a violation class", b.ID, q.Class, known, warn)
			}
		}
	}
}

// The checks reject what they must, so a pebble row with a bad class, a
// consequence of an unknown class, a mask, a rule or bad args fails the test
// above.
func TestPebbleChecksReject(t *testing.T) {
	good := knownbug.Bug{
		ID: "plant", Target: bugTarget, Sig: knownbug.Signature{Class: "open-teardown-panic", PreFault: true},
		Consequences: []knownbug.Consequence{{Class: "vacuous run", Detail: "^vacuous run: "}},
		Status:       knownbug.StatusKnown, Repro: knownbug.Repro{Seed: 1, Args: []string{"-faults", "0"}},
	}
	if err := knownbug.Validate(knownbug.Registry{good}, pebbleChecks()); err != nil {
		t.Fatalf("the good plant is rejected: %v", err)
	}
	for _, c := range []struct {
		name string
		edit func(*knownbug.Bug)
		want string
	}{
		{"unknown class", func(b *knownbug.Bug) { b.Sig.Class = "no such class" }, "is not a class"},
		{"unknown consequence class", func(b *knownbug.Bug) {
			b.Consequences = []knownbug.Consequence{{Class: "no such class", Detail: "^x"}}
		}, "consequence 0: class"},
		{"mask", func(b *knownbug.Bug) { b.Mask = "m" }, "no overlay file"},
		{"rule with no parser", func(b *knownbug.Bug) { b.Rule = "pause on leader" }, "rule:"},
		{"unknown flag", func(b *knownbug.Bug) { b.Repro.Args = []string{"-nosuchflag"} }, "repro args"},
		{"stray argument", func(b *knownbug.Bug) { b.Repro.Args = []string{"extra"} }, "repro args"},
		{"wrong target", func(b *knownbug.Bug) { b.Target = "nats" }, "is not a class"},
	} {
		b := good
		c.edit(&b)
		err := knownbug.Validate(knownbug.Registry{b}, pebbleChecks())
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err %v, want it to contain %q", c.name, err, c.want)
		}
	}
}
