package main

// ---- the MANGOSIM_*_OK excuses ----

import (
	"fmt"
	"strings"
)

// execExcuse is one MANGOSIM_*_OK setting of mangosim exec: a class of
// outcome that does not fail the package while its variable is 1.
type execExcuse struct {
	env    string // the variable's name, MANGOSIM_ and upper-case words
	cls    string // the class it excuses: a key of exitCounts (a roll-up of exec_classify.go, or tagFaultSurfaced)
	code   int    // the exit code the class gives while the excuse is unset
	strict bool   // true: 1 is on, 0 or unset is off and any other value is refused; false: 1 is on and any other value is off (the 0.1.x excuses)
	faults bool   // true: 1 needs a fault profile or a plan (execOpts.arm); refused otherwise
	doc    string // one line: what is excused, as excuseHelp prints it after the variable
}

// execExcuses is every excuse of mangosim exec, in the order the help lists
// them (A3). excuseHelp prints each entry's line of the help, setExcuses
// reads each entry's variable, exitOf judges each entry's class by it, and
// the exit-rule tests build their matrices from it, so an excuse cannot be
// parsed and not judged, or judged and not tested.
var execExcuses = []execExcuse{
	{"MANGOSIM_FLAKY_OK", rollFlaky, 1, false, false, "flaky tests do not fail the package (CI adoption)"},
	{"MANGOSIM_INCONCLUSIVE_OK", rollInconclusive, 3, false, false, "inconclusive tests (t.Skip, no verdict) do not fail it"},
	{"MANGOSIM_UNSUPPORTED_OK", rollUnsupported, 3, false, false, "unsupported tests (could not be evaluated) do not fail it"},
	{"MANGOSIM_FAULT_SURFACED_OK", tagFaultSurfaced, 1, true, true, "fault-surfaced tests (a fault-fail whose own check reported the injected error) do not fail it"},
}

// excuseHelp is the options lines of mangosim exec -h for the excuses, one
// per entry of execExcuses (no closing newline): "  NAME=1" padded to the
// column the help lists its settings in, then the entry's doc.
func excuseHelp() string {
	var lines []string
	for _, e := range execExcuses {
		lines = append(lines, fmt.Sprintf("  %-26s %s", e.env+"=1", e.doc))
	}
	return strings.Join(lines, "\n")
}

// setExcuses reads every excuse's variable into o, after setFaults (an
// excuse that needs faults reads o.arm): 1 sets the excuse, 0 or an unset
// variable leaves it unset, any other value is refused by a strict excuse
// and read as unset by the others.
func (o *execOpts) setExcuses(getenv func(string) string) error {
	o.excused = map[string]bool{}
	for _, e := range execExcuses {
		v := getenv(e.env)
		switch {
		case v == "1":
			if e.faults && o.arm == nil {
				return fmt.Errorf("%s=1 needs a MANGOSIM_FAULTS profile (it is none)", e.env)
			}
			o.excused[e.cls] = true
		case v == "", v == "0", !e.strict:
		default:
			return fmt.Errorf("%s=%q: want 1 (or 0/unset)", e.env, v)
		}
	}
	return nil
}
