// Package matrix is the detection matrix: one Row per mangosim feature (a fault
// model or a search technique), with three arms over a fixed seed range.
//
//   - on: the buggy build with the feature on finds the bug on at least
//     Row.MinOn seeds, and the named Row.Seed finds it alone;
//   - off: the same buggy build with the feature switched off finds nothing;
//   - fixed: the fixed twin with the feature on finds nothing.
//
// Runs are deterministic, so each count is an exact number, not a rate. A row
// that no example covers yet is a gap row: it names the feature and the
// reason, so TestMatrixComplete passes only when every feature is accounted
// for. See SPEC.md and the plan document.
package matrix

import (
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"
)

// PathKind is how a row runs the guest.
type PathKind int

const (
	// PathSweep runs sim.Sweep over a Scenario in this process (the library path).
	PathSweep PathKind = iota + 1
	// PathCLI builds the mangosim CLI and a guest with a -std overlay set, and
	// runs `mangosim -wasm ... -sweep` (the path the yield rows need).
	PathCLI
)

// CLISpec describes a PathCLI row. The on arm builds Std and passes Flags; the
// off arm builds OffStd and passes OffFlags; the fixed arm is the on arm with
// FixedArg appended to the mangosim argv.
type CLISpec struct {
	Guest    string   // guest package, relative to the mangosim module root
	Std      string   // -std set of the on and fixed builds
	OffStd   string   // -std set of the off build
	Flags    []string // extra mangosim flags of the on and fixed arms
	OffFlags []string // extra mangosim flags of the off arm
	Nodes    int      // -nodes, the guest's node count
	Stop     string   // -stop, virtual time
	FixedArg string   // mangosim flag that selects the fixed twin ("-fixed")
}

// Row is one feature of the matrix. A row with a non-empty Gap has no arms;
// every other row has all of the run fields its Path needs.
type Row struct {
	ID       string                        // "D-torn"
	Feature  string                        // the knob, for the README
	Features []string                      // feature keys (features.go) this row accounts for
	Example  string                        // example directory under examples/, "" for a gap row
	Grounded string                        // E probe id that grounds the fault model, "" while provisional
	Gap      string                        // why the row has no arms yet and which milestone adds them; "" for a real row
	Path     PathKind                      // how the arms run; zero for a gap row
	Seeds    [2]uint64                     // inclusive seed range of the on, off and fixed sweeps
	MinOn    int                           // the on arm must find at least this many seeds
	Seed     uint64                        // a seed the on arm must find by itself
	Scenario func(fixed bool) sim.Scenario // PathSweep: the scenario with the feature on; fixed selects the twin
	Off      func(*host.Config)            // PathSweep: switches the feature off, applied after the scenario's own Tune
	CLI      *CLISpec                      // PathCLI only
}

// Arm is one of the three runs of a row.
type Arm int

const (
	// On is the buggy build with the feature on.
	On Arm = iota
	// Off is the buggy build with the feature off.
	Off
	// Fixed is the fixed twin with the feature on.
	Fixed
)

// String returns the arm name used in subtest names and the README.
func (a Arm) String() string { return [...]string{"on", "off", "fixed"}[a] }

// Counts is the outcome of one arm over a seed range.
type Counts struct {
	Runs         int      // seeds run
	Violating    []uint64 // seeds with a violation
	Inconclusive int      // seeds a check could not decide
	Errors       int      // seeds that could not be run
}

// sweepCounts runs the PathSweep arm of r over [a, b].
func (r Row) sweepCounts(arm Arm, a, b uint64, out string) (Counts, error) {
	s := r.Scenario(arm == Fixed)
	if arm == Off {
		tune := s.Tune
		s.Tune = func(c *host.Config) {
			if tune != nil {
				tune(c)
			}
			r.Off(c)
		}
		s.Name += "-off"
	}
	// Two jobs, not the example tests' four: the nightly runs at -p 2 on a shared box.
	rep, err := sim.Sweep(s, sim.Options{A: a, B: b, Jobs: 2, Out: out})
	if err != nil {
		return Counts{}, err
	}
	c := Counts{Runs: rep.Runs, Inconclusive: len(rep.Inconclusive), Errors: len(rep.Errors)}
	for _, f := range rep.Failures {
		c.Violating = append(c.Violating, f.Seed)
	}
	return c, nil
}
