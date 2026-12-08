package grpcpool_test

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/sim"
)

// bugSeed is a seed on which the buggy build has a stuck call, and the fixed
// build is clean.
const bugSeed = 1

func scenario(fixed bool) sim.Scenario {
	name := "grpcpool-buggy"
	if fixed {
		name = "grpcpool-fixed"
	}
	return sim.Scenario{
		Name:  name,
		Guest: "./guest",
		Nodes: 2, // node 0 calls (never faulted), node 1 is the service
		Args: func(id int) []string {
			a := []string{"-id", fmt.Sprint(id)}
			if fixed {
				a = append(a, "-fixed")
			}
			return a
		},
		Stop:       6 * time.Second,
		Partitions: 2, // held partitions: a stalled connection, not a lost one
		Kills:      1, // the service's node is killed and restarted
		// The guest's watchdog prints VIOLATION for a stuck call. This check
		// makes sure a fixed client is not clean by doing nothing.
		Check: []sim.Check{func(r *sim.Result) []string {
			if ok := len(r.Lines("OK ")); fixed && ok < 20 {
				return []string{fmt.Sprintf("fixed client completed only %d calls", ok)}
			}
			return nil
		}},
	}
}

func sweep(t *testing.T, fixed bool, a, b uint64) *sim.Report {
	t.Helper()
	rep, err := sim.Sweep(scenario(fixed), sim.Options{A: a, B: b, Jobs: 4, Out: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

// The fixed client has no stuck call, over 40 seeds.
func TestPoolFixed(t *testing.T) {
	rep := sweep(t, true, 1, 40)
	if len(rep.Failures) != 0 || len(rep.Inconclusive) != 0 || len(rep.Errors) != 0 {
		t.Fatalf("failures=%+v inconclusive=%+v errors=%+v", rep.Failures, rep.Inconclusive, rep.Errors)
	}
}

// The planted bug is found by the sweep, and bugSeed reproduces it by itself.
func TestPoolPlantedBugIsCaught(t *testing.T) {
	start := time.Now()
	rep := sweep(t, false, 1, 40)
	t.Logf("buggy: %d of %d seeds violate, in %v; first: %+v", len(rep.Failures), rep.Runs, time.Since(start), rep.Failures[:min(1, len(rep.Failures))])
	if len(rep.Failures) == 0 {
		t.Fatal("the sweep did not find the planted bug")
	}
	if !strings.Contains(strings.Join(checker.Texts(rep.Failures[0].Violations), "\n"), "stuck") {
		t.Fatalf("not a stuck-call violation: %q", checker.Texts(rep.Failures[0].Violations))
	}
	if one := sweep(t, false, bugSeed, bugSeed); len(one.Failures) != 1 {
		t.Fatalf("seed %d: buggy build did not violate", bugSeed)
	}
	if one := sweep(t, true, bugSeed, bugSeed); len(one.Failures) != 0 {
		t.Fatalf("seed %d: fixed build violated: %+v", bugSeed, one.Failures)
	}
}

// The planted bug as a plain failing test, for trying `mangosim test`:
//
//	MANGOSIM_DEMO_BUG=1 mangosim test ./examples/grpcpool -seeds 1:40
func TestPoolDemoBug(t *testing.T) {
	if os.Getenv("MANGOSIM_DEMO_BUG") == "" && os.Getenv("MANGOSIM_REPLAY") == "" && os.Getenv("MANGOSIM_PLAN") == "" && os.Getenv("MANGOSIM_SHRINK") == "" {
		t.Skip("set MANGOSIM_DEMO_BUG=1 to run the buggy build as a failing test")
	}
	sim.Run(t, scenario(false))
}
