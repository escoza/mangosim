// Package artifactreg is the registry of tool artifacts: runs where a sweep
// flagged a seed and triage showed the flag came from mangosim's own side (a
// checker rule too strict, a model unlike Linux, a harness failure), not from
// the target. Each row names a recorded trace in the repo, the verdict the
// target's own checker must give on it today (clean, or excused with a stated
// reason), the cause class and the evidence. The row format and each rule are
// in README.md.
//
// It is the counterpart of knownbug: knownbug pins what the target does
// wrong (a violation, matched by signature), this package pins what the tool
// used to get wrong (a run that must not be flagged). A row that expects a
// violation is therefore rejected by Validate.
//
// The rows are artifacts.json, embedded and parsed once into a typed Registry
// (R3). The root module cannot import an adapter's check package, so the rows
// are judged by a runner test beside each target's check package
// (<Dir>/check/artifactreg_test.go, Dir from Targets: an adapter module, or
// the root module for a registry target) that calls Verify; presence_test.go
// fails when a target with rows lacks that runner.
package artifactreg

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	_ "embed" // artifacts.json
)

//go:embed artifacts.json
var artifactsJSON []byte

// Entry is one row of a closed-set table: the stable spelling that appears in
// JSON, flags and reports, and a one-line doc.
type Entry struct {
	Name string // the spelling; non-empty, unique within its table
	Doc  string // one line; non-empty
}

// Cause says why the tool flagged a run it should not have. It is a string
// type with a table (Causes); anything else is rejected at load.
type Cause string

// The Cause values, in the order of Causes.
const (
	CauseCheckerStricter  Cause = "checker-stricter"           // a checker rule was stricter than the target's contract
	CauseModelUnlikeLinux Cause = "model-unlike-linux"         // the simulated kernel or disk behaved unlike real Linux
	CauseHarnessFailure   Cause = "harness-failure"            // the guest harness or stand-in failed, not the target
	CauseHarnessPerturbed Cause = "harness-perturbed-schedule" // harness code in the guest changed the schedule (checklist item 11)
	CauseSettleTime       Cause = "settle-time"                // the run was judged before the cluster had time to converge
)

// Causes is the table of valid Cause values.
var Causes = []Entry{
	{string(CauseCheckerStricter), "a checker rule was stricter than the target's contract; fixed by loosening it to the contract"},
	{string(CauseModelUnlikeLinux), "the simulated kernel or disk behaved unlike real Linux (docs/grounding.md)"},
	{string(CauseHarnessFailure), "the guest harness or a stand-in failed, not the target"},
	{string(CauseHarnessPerturbed), "harness code compiled into the guest changed the random stream or schedule"},
	{string(CauseSettleTime), "the run was judged before the cluster had time to converge after the last fault"},
}

// Reserved holds the causes that have no registry row yet, each with the
// reason. A cause is in the closed set because a plan or a checklist item
// names the class; TestCausesUsedOrReserved fails for a cause that has neither
// a row nor an entry here, and for an entry here that a row now uses, so a
// reservation cannot go stale. The first row of a cause removes its entry.
var Reserved = map[Cause]string{
	CauseModelUnlikeLinux: "no checker verdict to pin yet: the disk and kernel fixes are pinned by host tests (docs/grounding.md); the first row is a recorded trace a model fix turned from flagged to clean",
	CauseHarnessFailure:   "no recorded trace yet: a harness failure produces no trace a checker can judge; the first row needs one a target runner can replay",
	CauseHarnessPerturbed: "a trace recorded before the harness change no longer replays on the fixed guest, so no checker verdict survives; kept for checklist item 11 until a row can pin one",
	CauseSettleTime:       "the NATS settle PR adds row nats-1732-settle-time and removes this entry",
}

// Expect is the verdict a row's trace must get from the target's own checker.
type Expect string

// The Expect values, in the order of Expects.
const (
	ExpectClean   Expect = "clean"   // no violation and no warning
	ExpectExcused Expect = "excused" // no violation; a warning that contains the row's Reason
	ExpectBad     Expect = "bad"     // a violation; parsed so Validate can name it, never accepted
)

// Expects is the table of Expect values the parser knows. Validate accepts
// only the first two: a pinned violation belongs in knownbug.
var Expects = []Entry{
	{string(ExpectClean), "the checker reports no violation and no warning"},
	{string(ExpectExcused), "the checker reports no violation and a warning that contains reason"},
	{string(ExpectBad), "a violation; rejected by Validate, pin it in knownbug instead"},
}

// TargetInfo is one row of Targets.
type TargetInfo struct {
	Name string // the target spelling, equal to the directory name; non-empty, unique
	Dir  string // the target's directory, relative to mangosim/: its traces and its check package live under it
	Doc  string // one line; non-empty
}

// Targets is the table of valid Artifact.Target values: the targets that
// have their own check package, and where each lives. A new family is one
// line here.
var Targets = []TargetInfo{
	{"badger", "adapters/badger", "badger adapter (adapters/badger/check)"},
	{"bbolt", "adapters/bbolt", "bbolt adapter (adapters/bbolt/check)"},
	{"memberlist", "targets/memberlist", "memberlist target (targets/memberlist/check)"},
	{"nats", "adapters/nats", "nats-server adapter (adapters/nats/check)"},
	{"nutsdb", "adapters/nutsdb", "nutsdb adapter (adapters/nutsdb/check)"},
	{"paxi", "adapters/paxi", "paxi adapter (adapters/paxi/check)"},
	{"pebble", "targets/pebble", "pebble checker (targets/pebble/check)"},
}

// DirOf is the Targets Dir of name; "" when name is not a target.
func DirOf(name string) string {
	for _, t := range Targets {
		if t.Name == name {
			return t.Dir
		}
	}
	return ""
}

// IsTarget reports whether name is in Targets.
func IsTarget(name string) bool {
	for _, t := range Targets {
		if t.Name == name {
			return true
		}
	}
	return false
}

// FoundIn says in which sweep a row's artifact class showed up and how big
// the class was there, for the artifact share (Share).
type FoundIn struct {
	Job     string `json:"job"`     // the sweep job name; non-empty
	Seeds   int    `json:"seeds"`   // seeds the sweep ran; > 0
	Flagged int    `json:"flagged"` // seeds the sweep flagged (bad or inconclusive) in all, from the sweep's own tally; Flagged >= the rows that cite Job; Flagged <= Seeds
	Tally   string `json:"tally"`   // where Seeds and Flagged were read: the triage or report file and line; non-empty
}

// Artifact is one registry row.
type Artifact struct {
	ID       string   `json:"id"`                 // stable name; matches idRE, unique
	Target   string   `json:"target"`             // a Targets name
	Trace    string   `json:"trace"`              // slash path under mangosim/ to the recorded trace, inside the Targets Dir of Target; the file exists (presence_test.go)
	Seed     int64    `json:"seed"`               // the seed the trace was recorded with; >= 0
	Faults   int      `json:"faults"`             // the -faults level it was recorded with; >= 0
	Expect   Expect   `json:"expect"`             // the verdict the target's checker must give; clean or excused
	Reason   string   `json:"reason,omitempty"`   // excused only: a substring the warning must contain; empty for clean
	Cause    Cause    `json:"cause"`              // a Causes name
	Evidence string   `json:"evidence"`           // the triage file and the line or bucket that shows the cause; non-empty
	FixedBy  string   `json:"fixed_by"`           // the PR that fixed the tool, "#N"
	FoundIn  *FoundIn `json:"found_in,omitempty"` // the sweep the class was found in; nil = found outside a sweep
}

// Registry is the parsed artifacts.json.
type Registry []Artifact

var (
	idRE      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	fixedByRE = regexp.MustCompile(`^#[1-9][0-9]*$`)
)

// Load parses the embedded artifacts.json. An unknown field, Target, Cause or
// Expect, a bad trace path, a bad row, a duplicate ID or an empty file is an
// error, never a partial registry.
func Load() (Registry, error) { return Parse(artifactsJSON) }

// Parse is Load for data not embedded in the binary (tests, tools).
func Parse(data []byte) (Registry, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var r Registry
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("artifactreg: parse: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("artifactreg: parse: trailing data after the registry array")
	}
	if err := Validate(r); err != nil {
		return nil, err
	}
	return r, nil
}

// For returns the rows of one target, in registry order.
func (r Registry) For(target string) []Artifact {
	var out []Artifact
	for _, a := range r {
		if a.Target == target {
			out = append(out, a)
		}
	}
	return out
}

// Validate reports every problem in r, not just the first, or nil: the
// registry is non-empty, IDs are unique and every row is well formed. A row
// that expects a violation is a problem: that is knownbug's job.
func Validate(r Registry) error {
	if len(r) == 0 {
		return errors.New("artifactreg: empty registry")
	}
	var errs []error
	ids := map[string]int{}
	jobs := map[string]FoundIn{}
	cited := map[string]int{}
	for i, a := range r {
		bad := func(format string, args ...any) {
			errs = append(errs, fmt.Errorf("artifactreg: row %d (%q): %s", i, a.ID, fmt.Sprintf(format, args...)))
		}
		if !idRE.MatchString(a.ID) {
			bad("id must match %s", idRE)
		}
		if j, dup := ids[a.ID]; dup {
			bad("duplicate id, first at row %d", j)
		}
		ids[a.ID] = i
		if !IsTarget(a.Target) {
			bad("unknown target %q", a.Target)
		}
		checkTrace(a, bad)
		if a.Seed < 0 {
			bad("seed %d is negative", a.Seed)
		}
		if a.Faults < 0 {
			bad("faults %d is negative", a.Faults)
		}
		switch {
		case a.Expect == ExpectBad:
			bad("expect bad: a pinned violation belongs in knownbug, not here")
		case !hasName(Expects, string(a.Expect)):
			bad("unknown expect %q", a.Expect)
		case a.Expect == ExpectClean && a.Reason != "":
			bad("expect clean must have no reason (got %q)", a.Reason)
		case a.Expect == ExpectExcused && strings.TrimSpace(a.Reason) == "":
			bad("expect excused needs a reason, the substring the warning must contain")
		}
		if !hasName(Causes, string(a.Cause)) {
			bad("unknown cause %q", a.Cause)
		}
		if strings.TrimSpace(a.Evidence) == "" {
			bad("evidence is empty: name the triage file and the line or bucket")
		}
		if !fixedByRE.MatchString(a.FixedBy) {
			bad("fixed_by %q must be a PR number like #440", a.FixedBy)
		}
		if f := a.FoundIn; f != nil {
			if strings.TrimSpace(f.Job) == "" || f.Seeds <= 0 || f.Flagged < 0 || f.Flagged > f.Seeds {
				bad("found_in %+v: need a job, seeds > 0 and 0 <= flagged <= seeds", *f)
			}
			if strings.TrimSpace(f.Tally) == "" {
				bad("found_in for job %q has no tally: name the file and line the counts were read from", f.Job)
			}
			cited[f.Job]++
			if prev, seen := jobs[f.Job]; seen && prev != *f {
				bad("found_in for job %q differs from an earlier row (%+v)", f.Job, prev)
			}
			jobs[f.Job] = *f
		}
	}
	for _, j := range slices.Sorted(maps.Keys(cited)) {
		if f := jobs[j]; cited[j] > f.Flagged {
			errs = append(errs, fmt.Errorf("artifactreg: job %q: %d rows cite it but it flagged only %d seed(s): flagged counts bad and inconclusive seeds (%s)", j, cited[j], f.Flagged, f.Tally))
		}
	}
	return errors.Join(errs...)
}

// checkTrace reports a Trace that is not a clean slash path inside the
// target's Dir (Targets); an unknown target has no Dir, so every trace of it
// is outside.
func checkTrace(a Artifact, bad func(string, ...any)) {
	switch {
	case a.Trace == "":
		bad("trace is empty")
	case path.Clean(a.Trace) != a.Trace || path.IsAbs(a.Trace) || strings.Contains(a.Trace, `\`):
		bad("trace %q must be a clean relative slash path", a.Trace)
	case DirOf(a.Target) == "" || !strings.HasPrefix(a.Trace, DirOf(a.Target)+"/"):
		bad("trace %q must be inside %s/", a.Trace, DirOf(a.Target))
	}
}

func hasName(tab []Entry, name string) bool {
	for _, e := range tab {
		if e.Name == name {
			return true
		}
	}
	return false
}

// Verify compares what the target's checker said about a row's trace with
// what the row expects. violations and warnings are the checker's report
// lines. It fails closed: an unknown Expect is an error, and a clean row
// with any warning is an error (a warning is inconclusive, not clean).
func Verify(a Artifact, violations, warnings []string) error {
	if len(violations) > 0 {
		return fmt.Errorf("artifactreg: %s: expected %s, checker flagged it (violations: %d; first: %s)", a.ID, a.Expect, len(violations), violations[0])
	}
	switch a.Expect {
	case ExpectClean:
		if len(warnings) > 0 {
			return fmt.Errorf("artifactreg: %s: expected clean, checker warned: %s", a.ID, warnings[0])
		}
		return nil
	case ExpectExcused:
		for _, w := range warnings {
			if a.Reason != "" && strings.Contains(w, a.Reason) {
				return nil
			}
		}
		return fmt.Errorf("artifactreg: %s: expected a warning containing %q, got %d warning(s)", a.ID, a.Reason, len(warnings))
	}
	return fmt.Errorf("artifactreg: %s: cannot verify expect %q", a.ID, a.Expect)
}

// Share is how many artifacts a target has and of which causes.
type Share struct {
	Entries int           // rows for the target
	ByCause map[Cause]int // rows per cause; absent = 0
	Jobs    []JobShare    // one per found_in job, in order of first appearance
}

// JobShare is one sweep's artifact share: Entries registry rows out of
// Flagged flagged seeds, in a sweep of Seeds.
type JobShare struct {
	Job     string // the sweep job name
	Seeds   int    // seeds the sweep ran
	Flagged int    // seeds the sweep flagged
	Entries int    // registry rows that name this job
}

// Share returns the artifact share of one target.
func (r Registry) Share(target string) Share {
	s := Share{ByCause: map[Cause]int{}}
	at := map[string]int{}
	for _, a := range r.For(target) {
		s.Entries++
		s.ByCause[a.Cause]++
		if f := a.FoundIn; f != nil {
			i, ok := at[f.Job]
			if !ok {
				i = len(s.Jobs)
				at[f.Job] = i
				s.Jobs = append(s.Jobs, JobShare{Job: f.Job, Seeds: f.Seeds, Flagged: f.Flagged})
			}
			s.Jobs[i].Entries++
		}
	}
	return s
}
