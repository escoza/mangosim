package httpretry_test

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"
)

// scenario is the template to copy: a stock service, no adapter. Node 0 is the
// server, nodes 1 and 2 are clients. Each run gets one random network
// partition and one kill-and-restart of a client (which then repeats its
// payments under the same idempotency keys).
func scenario(fixed bool) sim.Scenario {
	name := "httpretry-buggy"
	if fixed {
		name = "httpretry-fixed"
	}
	return sim.Scenario{
		Name:  name,
		Guest: "./guest",
		Nodes: 3,
		Args: func(id int) []string {
			a := []string{"-id", fmt.Sprint(id)}
			if fixed {
				a = append(a, "-fixed")
			}
			return a
		},
		Stop:       6 * time.Second,
		Partitions: 1,
		Kills:      1,
		Tune:       func(c *host.Config) { c.Net.RandWindow = 1500 * time.Millisecond },
		// No Check list: the invariant kit runs on every seed. The guest
		// emits "effect" and "ack" events, so duplicate side effects
		// (at-most-once) and acknowledged-but-never-applied charges
		// (ack-without-effect) are both checked.
	}
}

// The fixed service comes out clean over the seed range.
func TestIdempotencyFixed(t *testing.T) {
	sim.Run(t, scenario(true))
}

// The fixed service stays clean over 200 seeds, through the kit alone.
func TestIdempotencyFixed200Seeds(t *testing.T) {
	if testing.Short() {
		t.Skip("200 seeds")
	}
	o, err := sim.EnvOptions()
	if err != nil {
		t.Fatal(err)
	}
	o.A, o.B = 1, 200
	o.Out = t.TempDir()
	rep, err := sim.Sweep(scenario(true), o)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Runs != 200 || len(rep.Failures) != 0 || len(rep.Inconclusive) != 0 || len(rep.Errors) != 0 {
		t.Fatalf("runs=%d failures=%+v inconclusive=%+v errors=%+v", rep.Runs, rep.Failures, rep.Inconclusive, rep.Errors)
	}
}

// The same scenarios under the default fault mix (Scenario.Faults: dropping
// partitions and kill-and-restarts, spread over the run). The fixed service
// stays clean with real coverage (no warning). The planted bug is NOT a
// lost-message bug: it needs a partition that holds a client's retries and
// delivers them together, so the dropping mix usually misses it (0 of 100 on
// the last run) while the coverage line looks healthy. That is the limit of
// the coverage warning, and why the docs say to sweep held Partitions as well
// for timeout/retry/duplicate bugs (TestIdempotencyPlantedBugIsCaught does).
func TestIdempotencyDefaultFaultMix(t *testing.T) {
	o, err := sim.EnvOptions()
	if err != nil {
		t.Fatal(err)
	}
	o.A, o.B = 1, 100
	o.Out = t.TempDir()
	mix := func(fixed bool) sim.Scenario {
		s := scenario(fixed)
		s.Name += "-faults"
		s.Partitions, s.Kills, s.Faults = 0, 0, true
		return s
	}
	rep, err := sim.Sweep(mix(true), o)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Failures) != 0 || len(rep.Inconclusive) != 0 || rep.FaultWarning != "" {
		t.Fatalf("fixed under Faults: failures %+v inconclusive %+v warning %q", rep.Failures, rep.Inconclusive, rep.FaultWarning)
	}
	rep, err = sim.Sweep(mix(false), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("buggy under Faults (informational; the count depends on timing): %d of %d seeds violate; %s", len(rep.Failures), rep.Runs, rep.FaultLine)
}

// The planted bug is caught by the sweep, on some seeds but not all (it
// depends on message timing), and the failure carries a replay command.
func TestIdempotencyPlantedBugIsCaught(t *testing.T) {
	o, err := sim.EnvOptions()
	if err != nil {
		t.Fatal(err)
	}
	o.A, o.B = max(o.A, 1), max(o.B, 100) // enough seeds to see it
	o.Out = t.TempDir()
	rep, err := sim.Sweep(scenario(false), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("buggy build: %d of %d seeds violate; first: %+v", len(rep.Failures), rep.Runs, rep.Failures[:min(1, len(rep.Failures))])
	if len(rep.Failures) == 0 {
		t.Fatal("the sweep did not find the planted bug")
	}
	if len(rep.Failures) == rep.Runs {
		t.Fatal("the bug fires on every seed; it should depend on timing")
	}
	if !strings.Contains(strings.Join(checker.Texts(rep.Failures[0].Violations), "\n"), "at-most-once: effect ") {
		t.Fatalf("not a duplicate-effect violation: %q", checker.Texts(rep.Failures[0].Violations))
	}
}

// The planted bug as a plain failing test, for trying `mangosim test`:
//
//	MANGOSIM_DEMO_BUG=1 mangosim test ./examples/httpretry -seeds 1:100 -j 6
//
// It fails with a replay command per violating seed. Off by default, so that
// `go test ./...` stays green.
func TestIdempotencyDemoBug(t *testing.T) {
	if os.Getenv("MANGOSIM_DEMO_BUG") == "" && os.Getenv("MANGOSIM_REPLAY") == "" && os.Getenv("MANGOSIM_PLAN") == "" && os.Getenv("MANGOSIM_SHRINK") == "" { // a replay line must not skip
		t.Skip("set MANGOSIM_DEMO_BUG=1 to run the buggy build as a failing test")
	}
	sim.Run(t, scenario(false))
}
