package sim

import (
	"regexp"
	"strings"
)

// shrinkLine is the command that shrinks the failing trace at path (R1: one
// place builds it, for the failure block and for report.txt). Only a run of a
// scenario that has a test command (replay != "") prints it: mangosim shrink
// -sim refuses a trace without one.
func shrinkLine(trace string) string { return "mangosim shrink -sim " + shq(trace) }

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_./:@%+=,-]+$`)

// shq quotes s for sh when it needs it.
func shq(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
