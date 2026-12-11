package crashtest

import (
	"slices"
	"strconv"
	"strings"
)

// The rule ids. A failure message starts with one of them, so a script, a
// report or an agent can match the rule a store broke.
//
// Experimental: the ids may change in any 0.x release.
const (
	// RuleOpensAfterCrash: the store's Open, on the bytes that survived,
	// returned an error or panicked.
	//
	// Experimental: may change in any 0.x release.
	RuleOpensAfterCrash = "opens-after-crash"

	// RulePrefixConsistency: per key, the store returned bytes no operation
	// of the workload wrote there (torn or foreign bytes), or an
	// operation's result although the operation had not started when the
	// power went.
	//
	// Experimental: may change in any 0.x release.
	RulePrefixConsistency = "prefix-consistency"

	// RuleAckedSurvives: an acked write is missing, or an older value
	// stands in its place.
	//
	// Experimental: may change in any 0.x release.
	RuleAckedSurvives = "acked-survives"

	// RuleNoResurrection: an acked removal is undone: what it removed is
	// back.
	//
	// Experimental: may change in any 0.x release.
	RuleNoResurrection = "no-resurrection"
)

// ruleOrder is the order the rules are evaluated in: the first one with a
// violation fails the test. A store that does not open cannot be read; a
// read of bytes never written makes its loss and resurrection verdicts
// meaningless; a lost write is checked before an undone removal.
var ruleOrder = [...]string{RuleOpensAfterCrash, RulePrefixConsistency, RuleAckedSurvives, RuleNoResurrection}

// maxLoggedViolations is how many violations a report lists before it
// counts the rest.
const maxLoggedViolations = 10

// violation is one broken rule on one subject.
type violation struct {
	rule    string // one of ruleOrder
	subject string // what broke it, e.g. "key k000003"; sorts the violations of one rule
	detail  string // what was read and what the model allowed; no path, no address
}

// String is the violation's report line: the rule id first.
func (v violation) String() string {
	return v.rule + ": " + v.subject + ": " + v.detail
}

// ruleRank is rule's position in ruleOrder; an unknown rule sorts last.
func ruleRank(rule string) int {
	if i := slices.Index(ruleOrder[:], rule); i >= 0 {
		return i
	}
	return len(ruleOrder)
}

// sortViolations sorts vs by rule order, then subject, then detail.
func sortViolations(vs []violation) {
	slices.SortFunc(vs, func(a, b violation) int {
		if d := ruleRank(a.rule) - ruleRank(b.rule); d != 0 {
			return d
		}
		if c := strings.Compare(a.subject, b.subject); c != 0 {
			return c
		}
		return strings.Compare(a.detail, b.detail)
	})
}

// failing returns the violation that fails the test: the first of vs, by
// subject, of the first rule in ruleOrder that vs breaks. ok is false
// when vs is empty.
func failing(vs []violation) (v violation, ok bool) {
	if len(vs) == 0 {
		return violation{}, false
	}
	s := slices.Clone(vs)
	sortViolations(s)
	return s[0], true
}

// violationLines is the report of vs: one line per violation, sorted, at
// most maxLoggedViolations, then one line counting the rest.
func violationLines(vs []violation) []string {
	s := slices.Clone(vs)
	sortViolations(s)
	var out []string
	for i, v := range s {
		if i == maxLoggedViolations {
			out = append(out, "and "+strconv.Itoa(len(s)-i)+" more violations")
			break
		}
		out = append(out, v.String())
	}
	return out
}

// reportViolation fails t on v through its rule's own site, the message
// ending with the workload seed. Each site is its own function with its
// own Fatalf line and none calls t.Helper, so the location go test prints
// is one line per rule, and mangosim shrink -exec, which keys a failure by
// its locations, never slides from one rule to another
// (TestKVReportSites). An unknown rule fails too.
func reportViolation(t TB, v violation, seed uint64) {
	msg := v.String() + " (seed=" + strconv.FormatUint(seed, 10) + ")"
	switch v.rule {
	case RuleOpensAfterCrash:
		failOpensAfterCrash(t, msg)
	case RulePrefixConsistency:
		failPrefixConsistency(t, msg)
	case RuleAckedSurvives:
		failAckedSurvives(t, msg)
	case RuleNoResurrection:
		failNoResurrection(t, msg)
	default:
		t.Fatalf("crashtest: unknown rule: %s", msg)
	}
}

// failOpensAfterCrash is RuleOpensAfterCrash's reporting site.
func failOpensAfterCrash(t TB, msg string) { t.Fatalf("%s", msg) }

// failPrefixConsistency is RulePrefixConsistency's reporting site.
func failPrefixConsistency(t TB, msg string) { t.Fatalf("%s", msg) }

// failAckedSurvives is RuleAckedSurvives's reporting site.
func failAckedSurvives(t TB, msg string) { t.Fatalf("%s", msg) }

// failNoResurrection is RuleNoResurrection's reporting site.
func failNoResurrection(t TB, msg string) { t.Fatalf("%s", msg) }
