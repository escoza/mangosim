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

	// RuleReadableAfterCrash: the store opened on the bytes that survived,
	// and reading what it holds returned an error. It needs a crash: with
	// no crash a read error is reported as itself, without a rule.
	//
	// Experimental: may change in any 0.x release.
	RuleReadableAfterCrash = "readable-after-crash"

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

	// RuleAtomicBatch: a store with Batch split a batch: after the power
	// loss one key of the batch holds the batch's write and another holds
	// what it held before the batch, so the store kept part of the batch and
	// lost the rest. Checked for batches that were not acked or returned an
	// error too: all of a batch's writes or none is the contract even then.
	//
	// Experimental: may change in any 0.x release.
	RuleAtomicBatch = "atomic-batch"

	// RuleWritesAfterRecovery: after a recovery read-back that broke no
	// other rule, RunKV, RunLog and RunQueue write three new items through
	// the recovered store value, Sync it when it has Sync, close it and
	// open it again cleanly; a call of that step returned an error, or the
	// read after the reopen lost or changed a recovered item, lost or
	// changed a new one, or holds one no call wrote. Checked with and
	// without a crash: a store that loses a write at a clean reopen is
	// wrong too.
	//
	// Experimental: may change in any 0.x release.
	RuleWritesAfterRecovery = "writes-after-recovery"
)

// ruleOrder is the order the rules are evaluated in: the first one with a
// violation fails the test. A store that does not open cannot be read; a
// store that opens but returns read errors makes every other verdict
// meaningless; a read of bytes never written makes its loss and
// resurrection verdicts meaningless; a lost write is checked before an
// undone removal; a split batch is judged after them, so a run whose lost
// or resurrected key is one of the batch's keeps its earlier verdict; the
// writes after the recovery come last, as they run only when the
// read-back broke no other rule.
var ruleOrder = [...]string{RuleOpensAfterCrash, RuleReadableAfterCrash, RulePrefixConsistency, RuleAckedSurvives, RuleNoResurrection, RuleAtomicBatch, RuleWritesAfterRecovery}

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
	case RuleReadableAfterCrash:
		failReadableAfterCrash(t, msg)
	case RulePrefixConsistency:
		failPrefixConsistency(t, msg)
	case RuleAckedSurvives:
		failAckedSurvives(t, msg)
	case RuleNoResurrection:
		failNoResurrection(t, msg)
	case RuleAtomicBatch:
		failAtomicBatch(t, msg)
	case RuleWritesAfterRecovery:
		failWritesAfterRecovery(t, msg)
	default:
		t.Fatalf("crashtest: unknown rule: %s", msg)
	}
}

// failOpensAfterCrash is RuleOpensAfterCrash's reporting site.
func failOpensAfterCrash(t TB, msg string) { t.Fatalf("%s", msg) }

// failReadableAfterCrash is RuleReadableAfterCrash's reporting site.
func failReadableAfterCrash(t TB, msg string) { t.Fatalf("%s", msg) }

// failPrefixConsistency is RulePrefixConsistency's reporting site.
func failPrefixConsistency(t TB, msg string) { t.Fatalf("%s", msg) }

// failAckedSurvives is RuleAckedSurvives's reporting site.
func failAckedSurvives(t TB, msg string) { t.Fatalf("%s", msg) }

// failNoResurrection is RuleNoResurrection's reporting site.
func failNoResurrection(t TB, msg string) { t.Fatalf("%s", msg) }

// failAtomicBatch is RuleAtomicBatch's reporting site.
func failAtomicBatch(t TB, msg string) { t.Fatalf("%s", msg) }

// failWritesAfterRecovery is RuleWritesAfterRecovery's reporting site.
func failWritesAfterRecovery(t TB, msg string) { t.Fatalf("%s", msg) }
