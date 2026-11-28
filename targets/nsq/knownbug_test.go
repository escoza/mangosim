package nsq

// Known-bug judging, the nsqsim driver's KnownRule moved into the target's
// Outcome: knownbug.Judge on a violating seed only, every violation at -1
// and FirstFault 0 (nsq records no violation time, so no PreFault row
// matches). The registry has no nsq row (TestRegistryNoNsqRowYet), so the
// tests use synthetic rows.

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/knownbug"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets/nsq/check"
)

// row is a synthetic registry row of class on target.
func row(id, target, class, detail string, prefault bool) knownbug.Bug {
	return knownbug.Bug{ID: id, Target: target, Sig: knownbug.Signature{Class: class, Detail: detail, PreFault: prefault},
		Status: knownbug.StatusKnown, Repro: knownbug.Repro{Seed: 1}}
}

// judgeOf is a target judging with reg.
func judgeOf(reg knownbug.Registry) *target {
	return newTarget(sim.SeedSpec{}, reg, nil).(*target)
}

// The membuf-kill fixture through Outcome: violating under the production
// registry (it has no row for it), known under a registry with a row for its
// class, and violating again when the row is on another target, needs a
// pre-fault time (the nsq checker records none, so it never matches), or
// another violation sits beside it; a row's detail is matched against the
// violation text. The ids land in Known and in the summary before end=.
func TestJudgeKnownFailsClosed(t *testing.T) {
	rep := check.Check(fixture(t, "membuf-kill"), check.Config{Servers: 1})
	if verdict(rep) != violating {
		t.Fatalf("fixture: %s", rep.Summary())
	}
	cl := classes(rep.Violations)[0]
	prod, err := knownbug.Load()
	if err != nil {
		t.Fatal(err)
	}
	other := *rep
	other.Violations = append(slices.Clone(rep.Violations), checker.NewViolation("phantom-delivery: x"))
	plain := knownbug.Registry{row("nsq-test-plain", "nsq", cl, "", false)}
	prefault := knownbug.Registry{row("nsq-test-pre", "nsq", cl, "", true)}
	textRow := knownbug.Registry{row("nsq-test-detail", "nsq", cl, "^"+regexp.QuoteMeta(cl)+": ", false)}
	missRow := knownbug.Registry{row("nsq-test-miss", "nsq", cl, "no such text", false)}
	wrong := knownbug.Registry{row("nsq-test-paxi", "paxi", cl, "", false)}
	for _, c := range []struct {
		name string
		reg  knownbug.Registry
		rep  *check.Report
		want string // the explaining row, "" = stays violating
	}{
		{"production registry", prod, rep, ""},
		{"row for the class", plain, rep, "nsq-test-plain"},
		{"another violation beside it", plain, &other, ""},
		{"row whose detail matches the violation text", textRow, rep, "nsq-test-detail"},
		{"row whose detail misses the violation text", missRow, rep, ""},
		{"no rows", nil, rep, ""},
		{"a paxi row", wrong, rep, ""},
		{"prefault row (the checker records no time)", prefault, rep, ""},
	} {
		r, err := judgeOf(c.reg).Outcome(fakeOut(), c.rep)
		if err != nil || !r.Bad {
			t.Fatalf("%s: %+v %v, want bad", c.name, r, err)
		}
		if got := strings.Join(r.Known, ","); got != c.want {
			t.Errorf("%s: known=%q, want %q", c.name, got, c.want)
		}
		if c.want != "" && !strings.Contains(r.Summary, " known="+c.want+" end=3s: ") {
			t.Errorf("%s: summary %q lacks known= before end=", c.name, r.Summary)
		}
		if c.want == "" && strings.Contains(r.Summary, "known=") {
			t.Errorf("%s: summary %q has known=", c.name, r.Summary)
		}
	}
}

// Only a violating seed is judged: an errored seed (ops=0 with the harness
// classes, or vacuous only) stays errored under rows for every class it
// shows, an inconclusive or clean one gets no ids, and a violating seed with
// one row per class is known with exactly those ids in registry order.
func TestOutcomeJudgesOnlyViolating(t *testing.T) {
	all := knownbug.Registry{
		row("nsq-t-ack", "nsq", "ack-without-effect", "", false),
		row("nsq-t-inc", "nsq", "harness-incomplete", "", false),
		row("nsq-t-vac", "nsq", "vacuous run", "", false),
		row("nsq-t-pd", "nsq", "phantom-delivery", "", false),
	}
	tg := judgeOf(all)
	for _, rep := range []*check.Report{
		{Violations: newViolations("vacuous run: x", "ack-without-effect: y", "harness-incomplete: z")},
		{Violations: newViolations("vacuous run: x"), Stats: check.Stats{Ops: 3}},
	} {
		if r, err := tg.Outcome(fakeOut(), rep); err == nil || r != nil {
			t.Errorf("errored seed %s: %+v %v, want the vacuous: error", rep.Summary(), r, err)
		}
	}
	for _, rep := range []*check.Report{
		{Warnings: []string{"consume undecided: x"}, Stats: check.Stats{Ops: 3}},
		{Stats: check.Stats{Ops: 3}},
	} {
		if r, err := tg.Outcome(fakeOut(), rep); err != nil || r.Bad || r.Known != nil || strings.Contains(r.Summary, "known=") {
			t.Errorf("seed %s: %+v %v, want not bad, not known", rep.Summary(), r, err)
		}
	}
	rep := &check.Report{Violations: newViolations("phantom-delivery: a", "ack-without-effect: b"), Stats: check.Stats{Ops: 3}}
	r, err := tg.Outcome(fakeOut(), rep)
	if err != nil || !r.Bad || !slices.Equal(r.Known, []string{"nsq-t-ack", "nsq-t-pd"}) || r.Inconclusive != nil {
		t.Fatalf("violating seed: %+v %v, want known [nsq-t-ack nsq-t-pd]", r, err)
	}
}

// main hands the sweep knownbug.Load(). While the registry has no nsq row a
// nil registry behaves the same, so no run of the sweep can tell the two
// apart. The PR that adds the first nsq row also adds a test that the sweep
// reports the row's seed known, and drops this guard.
func TestRegistryNoNsqRowYet(t *testing.T) {
	reg, err := knownbug.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range reg {
		if b.Target == "nsq" {
			t.Errorf("row %s targets nsq: add a sweep test that its seed is reported known, then drop this guard", b.ID)
		}
	}
}

// nsq records no violation time, so a PreFault row never makes a violating
// seed known, and the target judges without the fault plan (knownRun:
// FirstFault 0). Positive control: the same rows without PreFault explain
// the seed. If nsq starts recording violation times, the At check fails:
// then wire the first fault back (driver.FirstFault on the seed's plan and
// the run's resolved options) and test it at the Run level.
func TestPreFaultRowNeverKnown(t *testing.T) {
	for _, rep := range []*check.Report{
		check.Check(fixture(t, "membuf-kill"), check.Config{Servers: 1}),
		{Violations: newViolations("ack-without-effect: x", "phantom-delivery: y"), Stats: check.Stats{Ops: 1}},
	} {
		if verdict(rep) != violating {
			t.Fatalf("report %s: not violating", rep.Summary())
		}
		run := knownRun(rep)
		if run.FirstFault != 0 || len(run.Violations) != len(rep.Violations) {
			t.Fatalf("knownRun = %+v, want FirstFault 0 and every violation", run)
		}
		var pre, plain knownbug.Registry
		for i, v := range run.Violations {
			if v.At >= 0 {
				t.Fatalf("violation %q has a recorded time %v: nsq now records times, so PreFault rows can match; wire the first fault back", v.Text, v.At)
			}
			if v.Class != rep.Violations[i].Class() || v.Text != rep.Violations[i].Text() {
				t.Fatalf("knownRun violation %d = %+v, want %q", i, v, rep.Violations[i].Text())
			}
			pre = append(pre, row(fmt.Sprintf("nsq-test-pre%d", i), "nsq", v.Class, "", true))
			plain = append(plain, row(fmt.Sprintf("nsq-test-plain%d", i), "nsq", v.Class, "", false))
		}
		if r, err := judgeOf(pre).Outcome(fakeOut(), rep); err != nil || !r.Bad || r.Known != nil {
			t.Errorf("%s under PreFault rows: %+v %v, want bad and not known", rep.Summary(), r, err)
		}
		if r, err := judgeOf(plain).Outcome(fakeOut(), rep); err != nil || !r.Bad || r.Known == nil {
			t.Errorf("%s under the same rows without PreFault: %+v %v, want known (positive control)", rep.Summary(), r, err)
		}
	}
}

// Run on the real guest with synthetic rows: the canary (-bug membuf,
// kill-only) is known under a row for its class, while a vacuous (errored)
// run stays errored under a row for "vacuous run", the only class it shows.
func TestRunSeedKnownOnlyForViolating(t *testing.T) {
	run := func(reg knownbug.Registry, args ...string) (*shard.Outcome, error) {
		tg := newTarget(sim.SeedSpec{Wasm: wasm, O: parsed(t, args), Bounds: sim.Bounds{WallLimit: 2 * time.Minute}}, reg, nil)
		return tg.Run(1)
	}
	r, err := run(knownbug.Registry{row("nsq-test-row0", "nsq", "ack-without-effect", "", false)},
		"-faults", "4", "-mix", "kill=3", "-eio", "0", "-torn=false", "-tornprofile", "posix", "-bug", "membuf")
	if err != nil || !r.Bad || !slices.Equal(r.Known, []string{"nsq-test-row0"}) || !strings.Contains(r.Summary, " known=nsq-test-row0 end=") {
		t.Fatalf("canary under a row: %+v %v", r, err)
	}
	r, err = run(knownbug.Registry{row("nsq-test-row0", "nsq", "vacuous run", "", false)}, "-faults", "0", "-stop", "1ms")
	if err == nil || r != nil || !strings.Contains(err.Error(), "vacuous run") {
		t.Fatalf("vacuous seed under a vacuous-run row: %+v %v, want errored showing the row's class", r, err)
	}
	if !strings.HasPrefix(err.Error(), "vacuous: ") {
		t.Fatalf("errored seed: %v", fmt.Sprint(err))
	}
}
