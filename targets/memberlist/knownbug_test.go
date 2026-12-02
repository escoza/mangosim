package memberlist

// The known-bug judging of the memberlist target: judge over synthetic
// registries (the real one has no memberlist row), the outcome fields a
// judged seed carries (Known, the summary's known= field, known-warn), and
// the real guest through Run with rows injected, as the mlsim driver's
// driver.Judge did.

import (
	"slices"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/driver"
	"go.escoza.com/mangosim/knownbug"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"

	"go.escoza.com/mangosim/targets/memberlist/check"
)

// row is a synthetic memberlist registry row of class (the registry has none).
func row(id, target, class, detail string) knownbug.Bug {
	return knownbug.Bug{ID: id, Target: target, Sig: knownbug.Signature{Class: class, Detail: detail},
		Status: knownbug.StatusKnown, Repro: knownbug.Repro{Seed: 1}}
}

// judgeOf is a target judging with reg, over a fake outcome.
func judgeOf(reg knownbug.Registry) *target {
	return newTarget(sim.SeedSpec{}, reg, nil).(*target)
}

// The real registry has no memberlist row, so every recorded trace stays
// violating (fail closed): judge says no ids for each.
func TestJudgeKnownRealRegistry(t *testing.T) {
	reg, err := knownbug.Load()
	if err != nil {
		t.Fatal(err)
	}
	tg := judgeOf(reg)
	for _, name := range fixtureNames {
		rep := check.Check(load(t, name), check.Config{Servers: 5})
		if ids := tg.judge(rep); ids != nil {
			t.Errorf("%s: judged known against the real registry: %v", name, ids)
		}
		r, err := tg.Outcome(fakeOut(), rep)
		if err != nil {
			t.Errorf("%s: outcome error %v", name, err)
			continue
		}
		if r.Known != nil || strings.Contains(r.Summary, " known=") {
			t.Errorf("%s: outcome carries known ids against the real registry: %v %q", name, r.Known, r.Summary)
		}
	}
}

// With a synthetic row in the test only: a row for every violation class of
// a trace marks it known (ids in registry order); a row for part of its
// classes, a row of another target, a row whose detail does not match, and
// a nil or empty registry leave it violating. A known seed with warnings is
// the known-warn triple: Bad, Known and Inconclusive together (the driver's
// KnownWarn), and the ids land in the summary's known= field before end=.
func TestJudgeKnownSyntheticRows(t *testing.T) {
	const old = "oldguest-seed2795-cut.txt.gz"     // 8 x malformed-event
	const nosus = "nosuspect-seed1-faults0.txt.gz" // false-death, convergence
	malformed := row("ml-malformed", "memberlist", "malformed-event", "EVENT leave node4")
	falseDeath := row("ml-falsedeath", "memberlist", "false-death", "")
	converge := row("ml-converge", "memberlist", "convergence", "")
	for _, c := range []struct {
		name  string
		trace string
		reg   knownbug.Registry
		want  string // known ids joined by ",", "" = violating
	}{
		{"every class has a row", old, knownbug.Registry{malformed}, "ml-malformed"},
		{"two rows, registry order", nosus, knownbug.Registry{converge, falseDeath}, "ml-converge,ml-falsedeath"},
		{"one class of two uncovered", nosus, knownbug.Registry{falseDeath}, ""},
		{"detail does not match", old, knownbug.Registry{row("x", "memberlist", "malformed-event", "no such text")}, ""},
		{"row of another target", old, knownbug.Registry{row("x", "nats", "malformed-event", "")}, ""},
		{"row of another class", old, knownbug.Registry{falseDeath}, ""},
		{"empty registry", old, knownbug.Registry{}, ""},
		{"nil registry", old, nil, ""},
	} {
		rep := check.Check(load(t, c.trace), check.Config{Servers: 5})
		ids := judgeOf(c.reg).judge(rep)
		if got := strings.Join(ids, ","); got != c.want {
			t.Errorf("%s: judge = %q, want %q", c.name, got, c.want)
		}
		// and through Outcome: Known and the summary's known= field agree
		r, err := judgeOf(c.reg).Outcome(fakeOut(), rep)
		if err != nil {
			t.Errorf("%s: outcome error %v", c.name, err)
			continue
		}
		if !r.Bad {
			t.Errorf("%s: a judged seed that is not bad (Known must ride a bad outcome)", c.name)
		}
		if got := strings.Join(r.Known, ","); got != c.want {
			t.Errorf("%s: Outcome.Known = %q, want %q", c.name, got, c.want)
		}
		if want := " known=" + c.want + " end="; c.want != "" && !strings.Contains(r.Summary, want) {
			t.Errorf("%s: summary %q lacks %q", c.name, r.Summary, want)
		}
		if c.want == "" && strings.Contains(r.Summary, " known=") {
			t.Errorf("%s: an unexplained seed carries a known= field: %q", c.name, r.Summary)
		}
		if c.want != "" && r.Summary != withKnown(rep.Summary(), r.Known) {
			t.Errorf("%s: summary %q is not the checker's with known= before end=", c.name, r.Summary)
		}
	}
	// known-warn: the ids explain every violation and warnings stay — the
	// driver's KnownWarn is Bad + Known + Inconclusive on one outcome.
	rep := &check.Report{Violations: viol("false-death: x"), Warnings: []string{"convergence: w"}, Stats: check.Stats{JoinsOK: 1}}
	r, err := judgeOf(knownbug.Registry{falseDeath}).Outcome(fakeOut(), rep)
	if err != nil || !r.Bad || !slices.Equal(r.Known, []string{"ml-falsedeath"}) {
		t.Fatalf("known-warn: err %v outcome %+v", err, r)
	}
	if !slices.Equal(r.Inconclusive, []string{"convergence"}) || !strings.Contains(r.Summary, " known=ml-falsedeath end=") {
		t.Fatalf("known-warn: inconclusive %v summary %q, want the warning classes and the known= field", r.Inconclusive, r.Summary)
	}
	// a violating seed with warnings and no row stays plain bad: its
	// warnings are no inconclusive (they rode the CLASS line, not WCLASS).
	r, err = judgeOf(nil).Outcome(fakeOut(), rep)
	if err != nil || !r.Bad || r.Known != nil || r.Inconclusive != nil {
		t.Fatalf("plain violating with warnings: err %v outcome %+v", err, r)
	}
	// judge is not called on a non-bad report: an inconclusive or errored
	// seed never becomes known (the driver judged Violating only).
	warnOnly := &check.Report{Warnings: []string{"convergence: w"}, Stats: check.Stats{JoinsOK: 1}}
	if r, err := judgeOf(knownbug.Registry{row("ml-w", "memberlist", "convergence", "")}).Outcome(fakeOut(), warnOnly); err != nil || r.Bad || r.Known != nil {
		t.Fatalf("warnings with a warning-class row: err %v outcome %+v, want inconclusive and never known", err, r)
	}
	if _, err := judgeOf(knownbug.Registry{row("ml-v", "memberlist", "vacuous run", "")}).Outcome(fakeOut(), &check.Report{Violations: viol("vacuous run: no Join reached a peer")}); err == nil {
		t.Fatal("a vacuous report with a vacuous-class row is not an error any more")
	}
}

// runReal is Run on the real guest with the seed, the command line args and
// registry reg, as the sweep runs it.
func runReal(t *testing.T, seed uint64, reg knownbug.Registry, args ...string) (*shard.Outcome, error) {
	t.Helper()
	tg := newTarget(sim.SeedSpec{Wasm: wasm, O: parsed(t, args), Bounds: sim.Bounds{WallLimit: 2 * time.Minute}}, reg, nil)
	return tg.Run(seed)
}

// canarySeed is the -bug nosuspect canary's seed in TestRunSeedKnownRows:
// a violating run with two or more classes. Seed 1 had them up to stream
// layout 2; at layout 3 (the per-operation network coins on their own
// streams) seed 1 has only false-death, and seed 3 is the lowest of 1-20
// with false-death and convergence (scan job streams4-c1-tscan2).
const canarySeed = 3

// rowsFor is one synthetic memberlist row ("ml-<class>") per class of cs.
func rowsFor(cs ...string) knownbug.Registry {
	var reg knownbug.Registry
	for _, cl := range cs {
		reg = append(reg, row("ml-"+cl, "memberlist", cl, ""))
	}
	return reg
}

// classesOf is the distinct classes of the report's violations.
func classesOf(rep *check.Report) []string { return rep.Classes() }

// Run with a synthetic memberlist row (the registry has none) on the real
// guest: the verdict and the known ids. Only a violating seed whose every
// class has a row is known; a row for part of its classes, or any row on an
// inconclusive, errored or clean seed, changes nothing.
func TestRunSeedKnownRows(t *testing.T) {
	canary := []string{"-faults", "0", "-bug", "nosuspect"}
	plain, err := runReal(t, canarySeed, nil, canary...)
	if err != nil || !plain.Bad || plain.Known != nil || len(classesOf(check.Check(plain.Trace, check.Config{Servers: 5}))) < 2 {
		t.Fatalf("canary without a row: err %v outcome %+v, want bad with two or more classes and no known ids", err, plain)
	}
	all := rowsFor(classesOf(check.Check(plain.Trace, check.Config{Servers: 5}))...)
	var wantIDs []string
	for _, b := range all {
		wantIDs = append(wantIDs, b.ID)
	}
	otherTarget := slices.Clone(all)
	otherTarget[0].Target = "nats"
	for _, c := range []struct {
		name string
		seed uint64 // canarySeed for the canary rows; the other rows keep seed 1
		args []string
		reg  func(first *shard.Outcome) knownbug.Registry
		want string // the mlsim driver verdict the outcome must reproduce
	}{
		{"every class has a row", canarySeed, canary, func(f *shard.Outcome) knownbug.Registry {
			return rowsFor(classesOf(check.Check(f.Trace, check.Config{Servers: 5}))...)
		}, driver.Known},
		{"one class uncovered", canarySeed, canary, func(f *shard.Outcome) knownbug.Registry {
			return rowsFor(classesOf(check.Check(f.Trace, check.Config{Servers: 5}))...)[1:]
		}, driver.Violating},
		{"row of another target", canarySeed, canary, func(*shard.Outcome) knownbug.Registry { return otherTarget }, driver.Violating},
		{"no registry", canarySeed, canary, func(*shard.Outcome) knownbug.Registry { return nil }, driver.Violating},
		{"inconclusive with rows", 1, []string{"-faults", "0", "-stop", "5s"}, func(f *shard.Outcome) knownbug.Registry { return rowsFor(f.Inconclusive...) }, driver.Inconclusive},
		{"errored with rows", 1, []string{"-faults", "0", "-stop", "1ms"}, func(*shard.Outcome) knownbug.Registry { return all }, driver.Errored},
		{"clean with rows", 1, []string{"-faults", "0"}, func(*shard.Outcome) knownbug.Registry { return all }, driver.Clean},
	} {
		// The rows come from the seed's own first run without a registry
		// (the run is deterministic).
		first, ferr := runReal(t, c.seed, nil, c.args...)
		var reg knownbug.Registry
		switch {
		case ferr != nil:
			reg = all
		default:
			reg = c.reg(first)
		}
		r, rerr := runReal(t, c.seed, reg, c.args...)
		if got := outcomeVerdict(r, rerr); got != c.want {
			t.Errorf("%s: verdict %s, want %s (outcome %+v err %v)", c.name, got, c.want, r, rerr)
		}
		known := c.want == driver.Known
		if r != nil && known != (r.Known != nil) {
			t.Errorf("%s: known=%v, want the ids on the outcome: %+v", c.name, r.Known, r)
		}
		if r != nil && strings.Contains(r.Summary, " known=") != known {
			t.Errorf("%s: summary %q, known= field present = %v", c.name, r.Summary, known)
		}
	}
	// The known seed: its ids in registry order, one known= field, and
	// nothing else different from the violating seed's summary.
	k, err := runReal(t, canarySeed, all, canary...)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(k.Known, wantIDs) {
		t.Errorf("known = %v, want %v", k.Known, wantIDs)
	}
	field := " known=" + strings.Join(wantIDs, ",")
	if !strings.Contains(k.Summary, field+" end=") || strings.Replace(k.Summary, field, "", 1) != plain.Summary {
		t.Errorf("known summary differs beyond known=:\n%s\n%s", k.Summary, plain.Summary)
	}
}

// outcomeVerdict names an outcome the way the mlsim driver's verdicts did.
func outcomeVerdict(r *shard.Outcome, err error) string {
	switch {
	case err != nil:
		return driver.Errored
	case r.Bad:
		if r.Known != nil {
			return driver.Known
		}
		return driver.Violating
	case len(r.Inconclusive) > 0:
		return driver.Inconclusive
	}
	return driver.Clean
}

// main hands sweep knownbug.Load(). While the registry has no memberlist row
// a nil registry behaves the same, so no run of the sweep can tell the two
// apart. The PR that adds the first memberlist row also adds a test that
// the sweep prints the known-seed line for the row's seed, and drops this
// guard.
func TestRegistryNoMemberlistRowYet(t *testing.T) {
	reg, err := knownbug.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range reg {
		if b.Target == "memberlist" {
			t.Errorf("row %s targets memberlist: add a sweep test that its seed is reported known, then drop this guard", b.ID)
		}
	}
}

// memberlist records no violation time (At -1), so a row that needs the
// violation before the first fault never matches (fail closed), and the first
// fault is 0, "from the start".
func TestKnownRunNoTimes(t *testing.T) {
	rep := &check.Report{Violations: []checker.Violation{checker.NewViolation("false-death: x")}, Stats: check.Stats{JoinsOK: 1}}
	run := knownRun(rep)
	if len(run.Violations) != 1 || run.Violations[0].At != -1 || run.Violations[0].Class != "false-death" || run.FirstFault != 0 {
		t.Fatalf("knownRun = %+v", run)
	}
}
