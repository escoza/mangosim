package lockclient_test

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/sim"
)

// bugSeed is a seed on which the buggy build violates lease exclusivity, and
// the fixed build is clean.
const bugSeed = 5

func scenario(fixed bool) sim.Scenario {
	name := "lockclient-buggy"
	if fixed {
		name = "lockclient-fixed"
	}
	return sim.Scenario{
		Name:  name,
		Guest: "./guest",
		Nodes: 3, // node 0 is the lock server, nodes 1 and 2 are clients
		Args: func(id int) []string {
			a := []string{"-id", fmt.Sprint(id)}
			if fixed {
				a = append(a, "-fixed")
			}
			return a
		},
		Stop:       6 * time.Second,
		Partitions: 2, // held partitions stall a call rather than lose it; the bug needs neither (a 200 ms retransmit alone outlives the lease)
		// No Check list: the server prints VIOLATION for a write accepted
		// outside a live lease, and the invariant kit also runs on every seed
		// over the server's lease and fence events (lease exclusivity,
		// fencing-token order).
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

// The fenced server never accepts a write outside a live lease, over 40 seeds.
func TestLockFixed(t *testing.T) {
	rep := sweep(t, true, 1, 40)
	if len(rep.Failures) != 0 || len(rep.Inconclusive) != 0 || len(rep.Errors) != 0 {
		t.Fatalf("failures=%+v inconclusive=%+v errors=%+v", rep.Failures, rep.Inconclusive, rep.Errors)
	}
}

// The same, over 200 seeds.
func TestLockFixed200Seeds(t *testing.T) {
	if testing.Short() {
		t.Skip("200 seeds")
	}
	rep := sweep(t, true, 1, 200)
	if len(rep.Failures) != 0 || len(rep.Inconclusive) != 0 || len(rep.Errors) != 0 {
		t.Fatalf("failures=%+v inconclusive=%+v errors=%+v", rep.Failures, rep.Inconclusive, rep.Errors)
	}
}

// The planted bug is found by the sweep, and bugSeed reproduces it by itself.
func TestLockPlantedBugIsCaught(t *testing.T) {
	start := time.Now()
	rep := sweep(t, false, 1, 40)
	t.Logf("buggy: %d of %d seeds violate, in %v; first: %+v", len(rep.Failures), rep.Runs, time.Since(start), rep.Failures[:min(1, len(rep.Failures))])
	if len(rep.Failures) == 0 {
		t.Fatal("the sweep did not find the planted bug")
	}
	if !strings.Contains(strings.Join(checker.Texts(rep.Failures[0].Violations), "\n"), "outside its lease") {
		t.Fatalf("not a fencing violation: %q", checker.Texts(rep.Failures[0].Violations))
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
//	MANGOSIM_DEMO_BUG=1 mangosim test ./examples/lockclient -seeds 1:40
func TestLockDemoBug(t *testing.T) {
	if os.Getenv("MANGOSIM_DEMO_BUG") == "" && os.Getenv("MANGOSIM_REPLAY") == "" && os.Getenv("MANGOSIM_PLAN") == "" && os.Getenv("MANGOSIM_SHRINK") == "" {
		t.Skip("set MANGOSIM_DEMO_BUG=1 to run the buggy build as a failing test")
	}
	sim.Run(t, scenario(false))
}
