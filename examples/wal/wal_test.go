package wal_test

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"
)

// bugSeed is a seed on which the buggy build breaks the invariant, and the
// fixed build is clean.
const bugSeed = 1

func scenario(fixed bool) sim.Scenario {
	name := "wal-buggy"
	if fixed {
		name = "wal-fixed"
	}
	return sim.Scenario{
		Name:  name,
		Guest: "./guest",
		Nodes: 2, // node 1 is the logger; node 0 is never faulted
		Args: func(id int) []string {
			a := []string{"-id", fmt.Sprint(id)}
			if fixed {
				a = append(a, "-fixed")
			}
			return a
		},
		Stop: 3 * time.Second,
		Tune: func(c *host.Config) {
			c.Disk.Torn = true // un-fsynced sectors survive a power loss on a coin each
			for _, at := range []time.Duration{400, 900, 1400, 1900} {
				c.Kills = append(c.Kills, host.Kill{Node: 1, At: at * time.Millisecond, RestartAt: at*time.Millisecond + 50*time.Millisecond, PowerLoss: true})
			}
		},
		// The guest prints VIOLATION for a recovered record that is not what
		// was appended. This check adds the durability half: every record
		// acknowledged before a power loss must be recovered by the restart,
		// so a fixed log that drops data (or does nothing) fails too.
		Check: []sim.Check{func(r *sim.Result) []string {
			var v []string
			acked := 0
			events := r.Lines("")
			for _, l := range events {
				if l.Node != 1 {
					continue
				}
				switch {
				case strings.HasPrefix(l.Text, "ACKED "):
					acked, _ = strconv.Atoi(strings.TrimPrefix(l.Text, "ACKED "))
				case strings.HasPrefix(l.Text, "RECOVERED "):
					if n, _ := strconv.Atoi(strings.TrimPrefix(l.Text, "RECOVERED ")); n < acked {
						v = append(v, fmt.Sprintf("n1@%v: recovered %d records, but %d were acknowledged", l.At, n, acked))
					}
				}
			}
			if fixed && acked < 100 {
				v = append(v, fmt.Sprintf("fixed log acknowledged only %d records", acked))
			}
			return v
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

// The fixed log recovers every acknowledged record, over 40 seeds.
func TestWALFixed(t *testing.T) {
	rep := sweep(t, true, 1, 40)
	if len(rep.Failures) != 0 || len(rep.Inconclusive) != 0 || len(rep.Errors) != 0 {
		t.Fatalf("failures=%+v inconclusive=%+v errors=%+v", rep.Failures, rep.Inconclusive, rep.Errors)
	}
}

// The planted bug is found by the sweep, and bugSeed reproduces it by itself.
func TestWALPlantedBugIsCaught(t *testing.T) {
	start := time.Now()
	rep := sweep(t, false, 1, 40)
	t.Logf("buggy: %d of %d seeds violate, in %v; first: %+v", len(rep.Failures), rep.Runs, time.Since(start), rep.Failures[:min(1, len(rep.Failures))])
	if len(rep.Failures) == 0 {
		t.Fatal("the sweep did not find the planted bug")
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
//	MANGOSIM_DEMO_BUG=1 mangosim test ./examples/wal -seeds 1:40
func TestWALDemoBug(t *testing.T) {
	if os.Getenv("MANGOSIM_DEMO_BUG") == "" && os.Getenv("MANGOSIM_REPLAY") == "" && os.Getenv("MANGOSIM_PLAN") == "" && os.Getenv("MANGOSIM_SHRINK") == "" {
		t.Skip("set MANGOSIM_DEMO_BUG=1 to run the buggy build as a failing test")
	}
	sim.Run(t, scenario(false))
}
