// Package knownbug is the registry of bugs a sweep has already found, and the
// matching of a violating seed against it. Two uses read the same rows:
//
//   - Judge, which every sweep judge (TargetInfo.Judge) calls after its
//     checker: a seed whose every violation matches is reported as
//     known:<id> instead of bad.
//   - Match and Resolve, the candidate states of the masking plan
//     (the plan document): a per-seed counterfactual
//     confirms or rejects a Candidate.
//
// The rows are bugs.json and bugs-held.json, embedded and parsed once into a
// typed Registry (R3); bugs-held.json holds the rows of findings not yet
// public, and the public export leaves it out (scripts/export-deny.txt). A seed is a candidate only when every violation is a row's root
// (Sig) or a consequence of a row whose root matched in the same run, and no
// matched row is StatusOurs; anything else is new (fail closed). The row
// format and each row's scope are in README.md.
package knownbug

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// bugsFS holds bugs.json and, in this repository's tree, bugsHeld. The glob
// matches bugs.json alone where bugsHeld is not shipped.
//
//go:embed bugs*.json
var bugsFS embed.FS

// bugsHeld is the file of the rows whose findings are not yet public. Its
// rows follow bugs.json's in the Registry.
const bugsHeld = "bugs-held.json"

// Entry is one row of a closed-set table: the stable spelling that appears in
// JSON, flags and reports, and a one-line doc.
type Entry struct {
	Name string // the spelling; non-empty, unique within its table
	Doc  string // one line; non-empty
}

// Status says what a registry row is. It is a string type with a table
// (Statuses); anything else is rejected at load.
type Status string

// The Status values, in the order of Statuses.
const (
	StatusKnown         Status = "known"          // a characterised upstream bug; its seeds may be confirmed and masked
	StatusFixedUpstream Status = "fixed-upstream" // fixed in a later upstream release; kept so old traces still resolve
	StatusOurs          Status = "ours"           // a mangosim-side bug: never masked, never continued past
)

// Statuses is the table of valid Status values.
var Statuses = []Entry{
	{string(StatusKnown), "characterised upstream bug; confirmed seeds count as known"},
	{string(StatusFixedUpstream), "fixed in a later upstream release; kept so old traces still resolve"},
	{string(StatusOurs), "mangosim-side bug; never masked, never continued past, never a candidate"},
}

// TargetInfo is one row of Targets.
type TargetInfo struct {
	Name  string // the Bug.Target spelling; non-empty, unique
	Doc   string // one line; non-empty
	Judge string // the sweep judge's source file, relative to mangosim/, that calls Judge (TestJudgesCallKnownbug); non-empty
}

// Targets is the table of valid Bug.Target values (the sweep target families a
// signature is valid for) and the judge of each. A new family is one line here.
var Targets = []TargetInfo{
	{"badger", "badger adapter sweeps (TARGET=badger: mangosim sweep's raft target judges the guest)", "targets/raft/target.go"},
	{"memberlist", "memberlist target sweeps (mangosim sweep -target memberlist)", "targets/memberlist/target.go"},
	{"nats", "nats-server adapter sweeps (SWEEP_TARGETS nats-*)", "adapters/nats/cmd/natsim/main.go"},
	{"nsq", "nsq target sweeps (mangosim sweep -target nsq)", "targets/nsq/target.go"},
	{"paxi", "paxi adapter sweeps (TARGET=paxi, paxisim)", "driver/driver.go"}, // paxisim sets Target.Known; driver judges for it
	{"pebble", "pebble sweeps (mangosim sweep -target pebble)", "targets/pebble/target.go"},
	{"raft", "raft and raft-main sweeps (mangosim sweep)", "targets/raft/target.go"},
	{"rosedb", "rosedb adapter sweeps (TARGET=rosedb: mangosim sweep's raft target judges the guest)", "targets/raft/target.go"},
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

// State is where a Candidate is in the confirmation order.
type State string

// The State values, in the order of States.
const (
	StateCandidate          State = "candidate"           // every violation class of the seed matches a registry row; not yet checked
	StateConfirmed          State = "confirmed"           // the per-seed check cleared the class
	StateConfirmedDivergent State = "confirmed-divergent" // the check cleared the class but the detail did not match Canon
	StateUnconfirmed        State = "unconfirmed"         // the check ran (or could not) and did not clear the class; the seed is new
)

// States is the table of valid State values.
var States = []Entry{
	{string(StateCandidate), "every violation class matches a non-ours row; no check yet"},
	{string(StateConfirmed), "the per-seed check cleared the class"},
	{string(StateConfirmedDivergent), "the check cleared the class but the detail differs from Canon"},
	{string(StateUnconfirmed), "the check did not clear the class (see Reason); reported as new"},
}

// Reason says why a Candidate is unconfirmed.
type Reason string

// The Reason values, in the order of Reasons.
const (
	ReasonMaskNotHit   Reason = "mask not hit"        // the masked re-run cleared the class but printed no MASK hit line
	ReasonSurvivedMask Reason = "class survived mask" // the class is still in the masked re-run
	ReasonSurvivedRule Reason = "class survived rule" // the class is still in the rule re-run
	ReasonRuleNotFired Reason = "rule did not fire"   // the rule re-run cleared the class but printed no RULE skip line
	ReasonDivergent    Reason = "divergent detail"    // the detail does not match Canon and the check did not clear it
	ReasonNoCheck      Reason = "no check for row"    // the row has no Mask, no Rule and no lever-3 search for this seed
	ReasonBudget       Reason = "budget"              // the confirmation budget was exhausted before this seed
)

// Reasons is the table of valid Reason values.
var Reasons = []Entry{
	{string(ReasonMaskNotHit), "masked re-run cleared the class without a MASK hit line"},
	{string(ReasonSurvivedMask), "the class survived the masked re-run"},
	{string(ReasonSurvivedRule), "the class survived the rule re-run"},
	{string(ReasonRuleNotFired), "rule re-run cleared the class without a RULE skip line"},
	{string(ReasonDivergent), "detail does not match Canon and the check did not clear it"},
	{string(ReasonNoCheck), "the row has no check that can run on this seed"},
	{string(ReasonBudget), "confirmation budget exhausted"},
}

// Signature is what a violating run looks like.
type Signature struct {
	Class  string `json:"class"`            // violation class as the checker prints it, e.g. "undelivered", "log matching"; non-empty
	Detail string `json:"detail,omitempty"` // Go regexp over the violation text; a violation of Class whose text does not match is not this row; "" = any
	Warn   bool   `json:"warn,omitempty"`   // Class is an inconclusive-warning class, not a violation class; false = violation
	// PreFault: the root matches only a violation whose At is recorded
	// (>= 0) and before Run.FirstFault, or any recorded At in a run with no
	// faults. It never applies to Bug.Consequences. false = any time.
	PreFault bool `json:"prefault,omitempty"`
}

// Consequence is a follow-on violation of a row's bug: it matches only in a
// run where the same row's root matched, at or after that root's At.
type Consequence struct {
	Class  string `json:"class"`  // violation class as the checker prints it; non-empty
	Detail string `json:"detail"` // Go regexp over the violation text; non-empty (Check): a consequence never matches any text
}

// Violation is one violation of a checked run, as the judge passes it.
type Violation struct {
	Class string        // the checker's class (checker.Class of Text)
	Text  string        // the full violation text
	At    time.Duration // virtual time the checker recorded; < 0 = not recorded (a PreFault root or a consequence then does not match)
}

// Run is one checked run, built by the judge from its checker's report and
// the run's fault plan.
type Run struct {
	Violations []Violation   // every violation of the run, in checker order
	FirstFault time.Duration // virtual time of the run's first planned fault; < 0 = no faults; 0 (zero value) = from the start, so no PreFault root matches
}

// Repro is one run that shows the bug unmasked.
type Repro struct {
	Seed uint64   `json:"seed"` // sweep seed; > 0
	Args []string `json:"args"` // target flags after the seed, in order; empty = the target's defaults
}

// Bug is one registry row.
type Bug struct {
	ID       string    `json:"id"`       // registry key, lower-case [a-z0-9-], unique; sweep reports and traces print it
	Target   string    `json:"target"`   // a Targets name: the sweep family Sig is valid for
	Sig      Signature `json:"sig"`      // what a violating run of this bug looks like
	Canon    string    `json:"canon"`    // Go regexp over the violation text of the characterised form; "" = none known; a candidate whose text does not match is divergent
	Status   Status    `json:"status"`   // a Statuses name
	Mask     string    `json:"mask"`     // overlay mask name [a-z0-9_]+ (adapters/<target>/overlay/mask_<Mask>.py); "" = no source mask
	Rule     string    `json:"rule"`     // trigger-avoidance rule text; "" = trigger not characterised
	Repro    Repro     `json:"repro"`    // one seed and args that show the bug unmasked
	Upstream string    `json:"upstream"` // issue or PR URL for the report; "" = none filed

	// Consequences are the classes a run of this bug also prints because of
	// it; nil = none. See Consequence and the package doc.
	Consequences []Consequence `json:"consequences,omitempty"`

	// Unverified marks a row whose Sig.Class was inferred from reading the
	// checker, not copied from a real trace of Repro. Such a row is still
	// matched (a wrong class fails safe: the seeds stay new), and Validate
	// still requires the class to exist. false = the class was seen in a
	// recorded run.
	Unverified bool `json:"unverified,omitempty"`
}

// Registry is the list of rows, in file order. Order is stable and only
// appended to, because reports print rows in it.
type Registry []Bug

// Candidate is a seed's hypothesis that its violations are one registry row.
type Candidate struct {
	ID        string   // Bug.ID of the row
	Classes   []string // the seed's violation classes this row covers, in first-seen order
	Divergent bool     // some covered violation's text does not match the row's Canon (false when Canon is "")
	State     State    // StateCandidate from Match; moved on by Resolve
	Reason    Reason   // why StateUnconfirmed; "" in every other state
}

// ErrResolve is the panic value of Resolve called on a Candidate that is not
// in StateCandidate, or with an unknown Reason: a programmer error.
var ErrResolve = errors.New("knownbug: Resolve on a non-candidate or with an unknown reason")

var (
	idRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	maskRE = regexp.MustCompile(`^[a-z0-9_]+$`)
)

// Load parses the embedded bugs.json, then bugsHeld when it is embedded. It
// fails closed: an unknown field, an unknown Status or Target, a bad regexp,
// a duplicate ID (in one file or across the two) or an empty file is an
// error, never a partial registry.
func Load() (Registry, error) { return load(bugsFS) }

// load is Load over fsys, which holds bugs.json and may hold bugsHeld.
func load(fsys fs.FS) (Registry, error) {
	pub, err := fs.ReadFile(fsys, "bugs.json")
	if err != nil {
		return nil, fmt.Errorf("knownbug: %w", err)
	}
	r, err := Parse(pub)
	if err != nil {
		return nil, err
	}
	held, err := fs.ReadFile(fsys, bugsHeld)
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return nil, fmt.Errorf("knownbug: %w", err)
	}
	h, err := Parse(held)
	if err != nil {
		return nil, fmt.Errorf("knownbug: %s: %w", bugsHeld, err)
	}
	r = append(r, h...)
	if err := r.Check(); err != nil {
		return nil, err
	}
	return r, nil
}

// Parse is Load for data not embedded in the binary (tests, tools).
func Parse(data []byte) (Registry, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var r Registry
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("knownbug: parse: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("knownbug: parse: trailing data after the registry array")
	}
	if err := r.Check(); err != nil {
		return nil, err
	}
	return r, nil
}

// For returns the rows of one target, in registry order.
func (r Registry) For(target string) Registry {
	var out Registry
	for _, b := range r {
		if b.Target == target {
			out = append(out, b)
		}
	}
	return out
}

// Masks returns the distinct mask names of the target's StatusKnown rows that
// have one, in registry order: the list a masked sweep target switches on.
func (r Registry) Masks(target string) []string {
	var out []string
	seen := map[string]bool{}
	for _, b := range r.For(target) {
		if b.Status == StatusKnown && b.Mask != "" && !seen[b.Mask] {
			seen[b.Mask] = true
			out = append(out, b.Mask)
		}
	}
	return out
}

// Match returns the candidates for one violating run. The run is a candidate
// only if every violation is the root of a row of the target (same Class,
// Sig.Detail matches, and Sig.PreFault holds) or a consequence of a row whose
// root matched in this run (Bug.Consequences), and no row whose root matched
// is StatusOurs. A matched violation beside an unmatched one makes the run
// new, and so does a root of an ours row. A run with no violations matches
// nothing (fail closed). A row that covers several violations is one
// Candidate; rows come in registry order. Every Candidate is in
// StateCandidate: Match never confirms.
func (r Registry) Match(target string, run Run) []Candidate {
	if len(run.Violations) == 0 {
		return nil
	}
	var out []Candidate
	idx := map[string]int{}              // Bug.ID to its position in out
	rootAt := map[string]time.Duration{} // Bug.ID to the earliest At of its matched roots
	var rest []Violation                 // violations that are no row's root
	for _, v := range run.Violations {
		hits := r.hits(target, v, run.FirstFault)
		if len(hits) == 0 {
			rest = append(rest, v)
			continue
		}
		for _, b := range hits {
			if b.Status == StatusOurs {
				return nil
			}
			j, ok := idx[b.ID]
			if !ok {
				j = len(out)
				idx[b.ID] = j
				out = append(out, Candidate{ID: b.ID, State: StateCandidate})
				rootAt[b.ID] = v.At
			}
			rootAt[b.ID] = min(rootAt[b.ID], v.At)
			out[j].addViolation(v.Class, !canonMatches(b, v.Text))
		}
	}
	for _, v := range rest {
		covered := false
		for _, b := range r {
			at, ok := rootAt[b.ID]
			if ok && b.Target == target && b.consequenceMatches(v, at) {
				covered = true
				out[idx[b.ID]].addViolation(v.Class, false)
			}
		}
		if !covered {
			return nil
		}
	}
	return r.inRegistryOrder(out)
}

// Judge is the verdict every sweep judge asks for after its checker ran: ids
// are the known rows the run's violations are, in registry order, and ok
// means every violation matched (Match) and no candidate is Divergent. ok is
// false, and ids nil, otherwise: the seed is bad, never partly known. Judge
// is pure; load the Registry once before the seed pool (R6).
func Judge(reg Registry, target string, run Run) (ids []string, ok bool) {
	cs := reg.Match(target, run)
	for _, c := range cs {
		if c.Divergent {
			return nil, false
		}
		ids = append(ids, c.ID)
	}
	return ids, len(ids) > 0
}

// consequenceMatches reports whether v is one of b's Consequences in a run
// where b's root matched at rootAt: same class, a non-empty detail that
// compiles and matches, and both times recorded with v at or after the root.
func (b Bug) consequenceMatches(v Violation, rootAt time.Duration) bool {
	if rootAt < 0 || v.At < rootAt {
		return false
	}
	for _, c := range b.Consequences {
		if c.Class != v.Class || c.Detail == "" {
			continue
		}
		if re, err := regexp.Compile(c.Detail); err == nil && re.MatchString(v.Text) {
			return true
		}
	}
	return false
}

// preFault reports whether a violation at at is before the first fault: the
// time is recorded and the run has no faults (firstFault < 0) or at is
// earlier than it.
func preFault(at, firstFault time.Duration) bool {
	return at >= 0 && (firstFault < 0 || at < firstFault)
}

// addViolation records one covered violation of class.
func (c *Candidate) addViolation(class string, divergent bool) {
	seen := false
	for _, x := range c.Classes {
		seen = seen || x == class
	}
	if !seen {
		c.Classes = append(c.Classes, class)
	}
	c.Divergent = c.Divergent || divergent
}

// hits returns the rows of target whose root (Sig) matches the violation.
func (r Registry) hits(target string, v Violation, firstFault time.Duration) []Bug {
	var out []Bug
	for _, b := range r {
		if b.Target == target && b.Sig.Class == v.Class && sigDetailMatches(b, v.Text) &&
			(!b.Sig.PreFault || preFault(v.At, firstFault)) {
			out = append(out, b)
		}
	}
	return out
}

// sigDetailMatches reports whether detail satisfies the row's Sig.Detail; an
// empty pattern matches anything, a pattern that does not compile matches
// nothing (a broken row never makes a violation known).
func sigDetailMatches(b Bug, detail string) bool {
	if b.Sig.Detail == "" {
		return true
	}
	re, err := regexp.Compile(b.Sig.Detail)
	return err == nil && re.MatchString(detail)
}

// canonMatches reports whether detail has the characterised form. A row with
// no Canon has no divergent form, so it matches; a Canon that does not compile
// does not.
func canonMatches(b Bug, detail string) bool {
	if b.Canon == "" {
		return true
	}
	re, err := regexp.Compile(b.Canon)
	return err == nil && re.MatchString(detail)
}

// inRegistryOrder sorts candidates by their row's position in r.
func (r Registry) inRegistryOrder(cs []Candidate) []Candidate {
	pos := map[string]int{}
	for i, b := range r {
		if _, ok := pos[b.ID]; !ok {
			pos[b.ID] = i
		}
	}
	for i := 1; i < len(cs); i++ {
		for j := i; j > 0 && pos[cs[j].ID] < pos[cs[j-1].ID]; j-- {
			cs[j], cs[j-1] = cs[j-1], cs[j]
		}
	}
	return cs
}

// Resolve records the outcome of the per-seed check. cleared means the check
// removed the class (the caller has already required its MASK hit or RULE skip
// line). A cleared candidate is StateConfirmed, or StateConfirmedDivergent when
// Divergent. An uncleared one is StateUnconfirmed with reason, except that a
// divergent one always carries ReasonDivergent. It panics with ErrResolve on a
// candidate that is not in StateCandidate, or on an uncleared outcome whose
// reason is not in Reasons.
func (c Candidate) Resolve(cleared bool, reason Reason) Candidate {
	if c.State != StateCandidate || (!cleared && !hasName(Reasons, string(reason))) {
		panic(ErrResolve)
	}
	switch {
	case cleared && c.Divergent:
		c.State = StateConfirmedDivergent
	case cleared:
		c.State = StateConfirmed
	case c.Divergent:
		c.State, c.Reason = StateUnconfirmed, ReasonDivergent
	default:
		c.State, c.Reason = StateUnconfirmed, reason
	}
	return c
}

// Checks are the per-adapter checks Validate cannot do itself. A nil callback
// that a row needs is an error, never a pass.
type Checks struct {
	ClassKnown func(target, class string) bool          // the target's checker can print this class (violation, or warning when warn)
	MaskExists func(target, name string) bool           // overlay/mask_<name>.py exists for the target; needed only by rows with a Mask
	ParseRule  func(rule string) error                  // the rule text parses; needed only by rows with a Rule
	ParseRepro func(target string, args []string) error // the target's flag parser accepts the repro args
}

// Validate runs the intrinsic checks of Check, then the callbacks over every
// row. It reports every problem, not only the first.
func Validate(r Registry, c Checks) error {
	errs := []error{r.Check()}
	for _, b := range r {
		errs = append(errs, b.validate(c))
	}
	return errors.Join(errs...)
}

// validate runs c over one row.
func (b Bug) validate(c Checks) error {
	var errs []error
	bad := func(format string, a ...any) {
		errs = append(errs, fmt.Errorf("knownbug: %s: "+format, append([]any{b.ID}, a...)...))
	}
	switch {
	case c.ClassKnown == nil:
		bad("no ClassKnown check provided")
	case !c.ClassKnown(b.Target, b.Sig.Class):
		bad("class %q is not a class of target %q", b.Sig.Class, b.Target)
	}
	for i, q := range b.Consequences {
		if c.ClassKnown != nil && !c.ClassKnown(b.Target, q.Class) {
			bad("consequence %d: class %q is not a class of target %q", i, q.Class, b.Target)
		}
	}
	if c.ParseRepro == nil {
		bad("no ParseRepro check provided")
	} else if err := c.ParseRepro(b.Target, b.Repro.Args); err != nil {
		bad("repro args: %w", err)
	}
	if b.Mask != "" && c.MaskExists == nil {
		bad("no MaskExists check provided")
	} else if b.Mask != "" && !c.MaskExists(b.Target, b.Mask) {
		bad("mask %q has no overlay file for target %q", b.Mask, b.Target)
	}
	if b.Rule != "" && c.ParseRule == nil {
		bad("no ParseRule check provided")
	} else if b.Rule != "" {
		if err := c.ParseRule(b.Rule); err != nil {
			bad("rule: %w", err)
		}
	}
	return errors.Join(errs...)
}

// Check is the intrinsic validation: schema, tables and patterns, with no
// adapter knowledge. An empty registry is an error.
func (r Registry) Check() error {
	if len(r) == 0 {
		return errors.New("knownbug: empty registry")
	}
	var errs []error
	seen := map[string]bool{}
	for i, b := range r {
		if seen[b.ID] {
			errs = append(errs, fmt.Errorf("knownbug: row %d: duplicate id %q", i, b.ID))
		}
		seen[b.ID] = true
		errs = append(errs, b.check(i))
	}
	return errors.Join(errs...)
}

// check is the intrinsic validation of one row; i is its index for messages.
func (b Bug) check(i int) error {
	var errs []error
	bad := func(format string, a ...any) {
		errs = append(errs, fmt.Errorf("knownbug: row %d (%q): "+format, append([]any{i, b.ID}, a...)...))
	}
	if !idRE.MatchString(b.ID) {
		bad("id must match %s", idRE)
	}
	if !IsTarget(b.Target) {
		bad("unknown target %q", b.Target)
	}
	if !hasName(Statuses, string(b.Status)) {
		bad("unknown status %q", b.Status)
	}
	if b.Sig.Class == "" {
		bad("sig.class is empty")
	}
	for j, q := range b.Consequences {
		if q.Class == "" {
			bad("consequence %d: class is empty", j)
		}
		if q.Detail == "" {
			bad("consequence %d: detail is empty (a consequence must pin its text)", j)
		} else if _, err := regexp.Compile(q.Detail); err != nil {
			bad("consequence %d: detail: %v", j, err)
		}
	}
	for name, pat := range map[string]string{"sig.detail": b.Sig.Detail, "canon": b.Canon} {
		if _, err := regexp.Compile(pat); err != nil {
			bad("%s: %v", name, err)
		}
	}
	if b.Mask != "" && !maskRE.MatchString(b.Mask) {
		bad("mask must match %s", maskRE)
	}
	if b.Repro.Seed == 0 {
		bad("repro.seed is 0 or missing (seeds start at 1)")
	}
	if u, err := url.Parse(b.Upstream); b.Upstream != "" && (err != nil || !strings.HasPrefix(b.Upstream, "https://") || u.Host == "") {
		bad("upstream %q is not an https URL", b.Upstream)
	}
	return errors.Join(errs...)
}

// hasName reports whether table lists name.
func hasName(table []Entry, name string) bool {
	for _, e := range table {
		if e.Name == name {
			return true
		}
	}
	return false
}
