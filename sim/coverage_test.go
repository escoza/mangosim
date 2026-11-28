package sim

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shard"
)

// replicated returns testdata/replguest as a scenario: a leader that, by
// default, acknowledges before it has replicated (fire-and-forget forwarding).
// Check: every acknowledged key reached both followers.
func replicated(fixed bool, mod func(*Scenario)) Scenario {
	return replicatedAfter(fixed, 0, mod)
}

// replicatedAfter is replicated with a client that starts after delay.
func replicatedAfter(fixed bool, delay time.Duration, mod func(*Scenario)) Scenario {
	s := Scenario{
		Guest: "./testdata/replguest",
		Nodes: 4,
		Stop:  8 * time.Second,
		Args: func(id int) []string {
			a := []string{"-id", fmt.Sprint(id)}
			if fixed {
				a = append(a, "-fixed")
			}
			if delay > 0 {
				a = append(a, "-delay", delay.String())
			}
			return a
		},
		Check: []Check{func(r *Result) []string {
			applied := map[string]bool{}
			for _, l := range r.Lines("APPLIED ") {
				applied[fmt.Sprintf("n%d %s", l.Node, strings.TrimPrefix(l.Text, "APPLIED "))] = true
			}
			var v []string
			for _, a := range r.Lines("ACK ") {
				key := strings.TrimPrefix(a.Text, "ACK ")
				for _, f := range []int{1, 2} {
					if !applied[fmt.Sprintf("n%d %s", f, key)] {
						v = append(v, fmt.Sprintf("%s acknowledged but never applied on n%d", key, f))
					}
				}
			}
			return v
		}},
	}
	if mod != nil {
		mod(&s)
	}
	return s
}

func sweepReport(t *testing.T, s Scenario, seeds int) *Report {
	t.Helper()
	out := env(t, fmt.Sprintf("1:%d", seeds))
	o, err := EnvOptions()
	if err != nil {
		t.Fatal(err)
	}
	o.Out = out
	rep, err := Sweep(s, o)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

// The U5 pass-1 finding: with only Partitions, a fire-and-forget replication
// bug comes out clean, because a partition holds segments and delivers them
// after the heal. The sweep must say so. The default fault mix finds the bug.
func TestVacuousSweepWarnsAndDefaultMixFindsTheBug(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and sweeps")
	}
	weak := sweepReport(t, replicated(false, func(s *Scenario) { s.Partitions = 1 }), 40)
	if len(weak.Failures) != 0 {
		t.Fatalf("held partitions alone found the bug on seeds %v; the test premise is gone", weak.Failures)
	}
	if weak.FaultRuns != 40 || weak.FaultSeeds[shard.FaultPartition] == 0 || weak.FaultSeeds[shard.FaultDestructive] != 0 {
		t.Fatalf("coverage: runs %d seeds %v", weak.FaultRuns, weak.FaultSeeds)
	}
	if !strings.Contains(weak.FaultWarning, "WARNING: clean, but only 0/40 seeds lost any message or crashed any node during the workload") ||
		!strings.Contains(weak.FaultWarning, "PartitionDrops") || !strings.Contains(weak.FaultWarning, "Kills") {
		t.Fatalf("warning: %q (line %q)", weak.FaultWarning, weak.FaultLine)
	}

	strong := sweepReport(t, replicated(false, func(s *Scenario) { s.Faults = true }), 40)
	if len(strong.Failures) == 0 {
		t.Fatalf("Faults: true did not find the planted bug (coverage: %s)", strong.FaultLine)
	}
	if strong.FaultSeeds[shard.FaultKill] < 20 {
		t.Fatalf("Faults: true should kill a node during the workload in most seeds: %v", strong.FaultSeeds)
	}
	if strong.FaultWarning != "" {
		t.Fatalf("warning on a sweep that found the bug: %q", strong.FaultWarning)
	}
	t.Logf("weak: %s", weak.FaultLine)
	t.Logf("strong: %d/40 violating; %s", len(strong.Failures), strong.FaultLine)

	// The fixed leader is clean under the default mix, and with real coverage
	// (no warning).
	fixed := sweepReport(t, replicated(true, func(s *Scenario) { s.Faults = true }), 40)
	if len(fixed.Failures) != 0 || len(fixed.Errors) != 0 || fixed.FaultWarning != "" {
		t.Fatalf("fixed under Faults: failures %v errors %v warning %q", fixed.Failures, fixed.Errors, fixed.FaultWarning)
	}
}

// Run logs the coverage line and the warning, so they show with -v and in
// the mangosim test summary.
func TestRunLogsCoverageAndWarning(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and sweeps")
	}
	env(t, "1:10")
	rec := &recorder{name: "TestRepl"}
	Run(rec, replicated(true, func(s *Scenario) { s.Partitions = 1 }))
	logs := strings.Join(rec.logs, "\n")
	if len(rec.errs) != 0 || !strings.Contains(logs, "seeds where each fault hit during the workload (of 10): partition ") || !strings.Contains(logs, "WARNING: clean, but only 0/10 seeds") {
		t.Fatalf("errs %q logs:\n%s", rec.errs, logs)
	}
}

// Faults sets the default mix; explicit options win; Tune runs last.
func TestFaultsDefaultMix(t *testing.T) {
	c := Scenario{Nodes: 3, Faults: true}.config(1)
	// Two of each, spread over three quarters of the (default 10 s) run.
	if c.Net.RandPartitions != 2 || c.RandKills != 2 || !c.Net.PartitionDrops ||
		c.Net.RandWindow != 7500*time.Millisecond || c.RandKillWindow != 7500*time.Millisecond {
		t.Fatalf("default mix: partitions %d kills %d drops %v windows %v %v", c.Net.RandPartitions, c.RandKills, c.Net.PartitionDrops, c.Net.RandWindow, c.RandKillWindow)
	}
	c = Scenario{Nodes: 3, Faults: true, Partitions: 2, Kills: 3}.config(1)
	if c.Net.RandPartitions != 2 || c.RandKills != 3 {
		t.Fatalf("explicit counts overridden: %d %d", c.Net.RandPartitions, c.RandKills)
	}
	c = Scenario{Nodes: 1, Faults: true}.config(1)
	if c.RandKills != 0 {
		t.Fatalf("a kill planned on a 1-node scenario (kills never hit node 0)")
	}
	c = Scenario{Nodes: 3, Faults: true, Tune: func(c *host.Config) { c.Net.PartitionDrops = false; c.RandKills = 0 }}.config(1)
	if c.Net.PartitionDrops || c.RandKills != 0 {
		t.Fatalf("Tune did not win")
	}
	// Without Faults nothing changes: the existing options hold segments.
	c = Scenario{Nodes: 3, Partitions: 1, Kills: 1}.config(1)
	if c.Net.PartitionDrops || c.Net.RandPartitions != 1 || c.RandKills != 1 || c.RandKillWindow != 0 || c.Net.RandWindow != 0 {
		t.Fatalf("options without Faults changed: %+v", c.Net)
	}
}

// The U5 review case: a service whose client starts after a 3 s wait. Faults
// that fire before it starts must not count. Whatever the fault mix, a clean
// sweep of the buggy build must come with the WARNING; with Faults the faults
// are spread over the run, so the bug is caught too.
func TestDelayedClientFaultsAreMatchedToTheWorkload(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and sweeps")
	}
	// The early-fault options: all faults at 0.1-1.5 s, the client starts at
	// 3 s. Nothing is lost during the workload, however many kills fired.
	early := sweepReport(t, replicatedAfter(false, 3*time.Second, func(s *Scenario) {
		s.Partitions, s.Kills = 1, 1
		s.Tune = func(c *host.Config) { c.Net.PartitionDrops = true }
	}), 40)
	if len(early.Failures) != 0 {
		t.Fatalf("early faults found the bug on seeds %v; the premise is gone", early.Failures)
	}
	if early.FaultSeeds[shard.FaultKill] != 0 || early.FaultSeeds[shard.FaultOutsidePrefix+shard.FaultKill] != 40 {
		t.Fatalf("kills should all be outside the workload: %v", early.FaultSeeds)
	}
	if !strings.Contains(early.FaultWarning, "WARNING: clean, but only 0/40") || !strings.Contains(early.FaultWarning, "outside") ||
		!strings.Contains(early.FaultLine, "fired only outside the workload, not counted: ") || !strings.Contains(early.FaultLine, "kill 40") {
		t.Fatalf("early faults: warning %q line %q", early.FaultWarning, early.FaultLine)
	}
	// The default mix reaches the late client: it either catches the bug or
	// the sweep warns. (It catches it.)
	mix := sweepReport(t, replicatedAfter(false, 3*time.Second, func(s *Scenario) { s.Faults = true }), 100)
	if len(mix.Failures) == 0 && mix.FaultWarning == "" {
		t.Fatalf("clean and silent: the vacuous sweep is back (%s)", mix.FaultLine)
	}
	t.Logf("delayed client under Faults: %d/100 violating; %s", len(mix.Failures), mix.FaultLine)
	if len(mix.Failures) == 0 {
		t.Fatalf("Faults: true, spread over the run, did not catch the bug with a late client")
	}
}
