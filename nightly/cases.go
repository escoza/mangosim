package nightly

import "go.escoza.com/mangosim/checker"

// What a case run showed.
const (
	ObsClean        = "clean"
	ObsViolates     = "violates"     // the expected class (or any, if none was named) showed
	ObsOtherClass   = "other-class"  // it violates, but not the expected class
	ObsInconclusive = "inconclusive" // a check could not decide: neither clean nor violating
	ObsError        = "error"        // the run failed or timed out
)

// Status words on the dashboard.
const (
	StatusStillPresent = "still present"
	StatusGone         = "gone"
	StatusChanged      = "changed"
	StatusClean        = "clean"
	StatusRegressed    = "REGRESSED"
	StatusQuarantined  = "quarantined"
)

// CaseResult is one regression plan or control after a run.
type CaseResult struct {
	Name     string   `json:"name"`                   // config case name, unique across regression and controls
	Role     string   `json:"role"`                   // "regression" or "control"
	Expect   string   `json:"expect"`                 // "violates" or "clean" (ExpectViolates, ExpectClean)
	Class    string   `json:"class,omitempty"`        // violation class the case must show; "" = any class, or Expect is clean
	Observed string   `json:"observed"`               // Obs* word the run reduced to (Observe)
	Status   string   `json:"status"`                 // Status* word judged from Expect and Observed (Judge, JudgeControl)
	OK       bool     `json:"ok"`                     // the outcome is the expected one
	Classes  []string `json:"classes,omitempty"`      // violation classes the run showed (checker.Class), in checker order; empty = none
	TraceSHA string   `json:"trace_sha256,omitempty"` // sha256 of the run trace, hex; "" = no trace was produced
	Detail   string   `json:"detail,omitempty"`       // error or inconclusive reasons
	Trace    string   `json:"trace,omitempty"`        // path of the stored trace, relative to the run directory
}

// Observe reduces a run to one of the Obs words. classes are the violation
// classes (checker.Class) in checker order; want is the expected class ("" =
// any).
func Observe(errored bool, inconclusive bool, classes []string, want string) string {
	switch {
	case errored:
		return ObsError
	case len(classes) > 0:
		if want == "" {
			return ObsViolates
		}
		for _, c := range classes {
			if checker.ClassIs(c, want) {
				return ObsViolates
			}
		}
		return ObsOtherClass
	case inconclusive:
		return ObsInconclusive
	}
	return ObsClean
}

// Judge turns an observation into the dashboard status and whether it is the
// expected outcome. Any change of outcome is reported (OK false): a plan that
// no longer reproduces ("gone") may mean the bug was fixed, or that the plan
// stopped being valid, so a human looks. Inconclusive and errored runs are
// quarantined: not "still present", not "gone", not "clean".
func Judge(expect, observed string) (status string, ok bool) {
	switch observed {
	case ObsError, ObsInconclusive:
		return StatusQuarantined, false
	}
	if expect == ExpectViolates {
		switch observed {
		case ObsViolates:
			return StatusStillPresent, true
		case ObsClean:
			return StatusGone, false
		}
		return StatusChanged, false
	}
	if observed == ObsClean {
		return StatusClean, true
	}
	return StatusRegressed, false
}

// Control statuses: a planted-bug calibration that fires is "fired" (not
// "still present"), one that stays quiet is "silent" (the checker or the
// fault model has gone blind).
const (
	StatusFired  = "fired"
	StatusSilent = "silent"
)

// JudgeControl is Judge for a control run.
func JudgeControl(expect, observed string) (status string, ok bool) {
	status, ok = Judge(expect, observed)
	switch status {
	case StatusStillPresent:
		status = StatusFired
	case StatusGone:
		status = StatusSilent
	}
	return status, ok
}

// ControlsInvalid reports whether a control did not run or could not decide
// (errored, timed out, inconclusive), and why. Such a night proves nothing:
// the calibration may be silent for a reason that is not the checker's. It
// differs from a failed control, which ran and gave the wrong answer.
func ControlsInvalid(controls []CaseResult) (bool, string) {
	for _, c := range controls {
		if c.Observed == ObsError || c.Observed == ObsInconclusive {
			return true, "control " + c.Name + " did not run to a verdict (" + c.Observed + "): " + c.Detail
		}
	}
	return false, ""
}

// ControlsFailed reports whether any control did not give its expected
// outcome (including a quarantined one): the target's hits are then frozen.
func ControlsFailed(controls []CaseResult) bool {
	for _, c := range controls {
		if !c.OK {
			return true
		}
	}
	return false
}
