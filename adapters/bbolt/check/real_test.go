package check

// Mutation evidence on real traces. ../testdata/ holds two traces recorded
// from the real guest under the host (adapters/bbolt/record_test.go):
//
//	clean-seed1-faults0   fault-free seed 1: 1201-put workload, dump finds all
//	posix-lost-seed6      posix disk model, power loss, my.db's directory entry lost
//
// Each checker failure path gets one test that plants one mutant in the clean
// trace and expects exactly that path to fire; the control asserts the
// unmutated trace is clean, so a mutant that fires proves the path, not noise.

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func load(t *testing.T, name string) []byte {
	t.Helper()
	f, err := os.Open("../testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// mutate rewrites the trace line by line; f returns the replacement lines.
func mutate(trace []byte, f func(line string) []string) []byte {
	var out []string
	for _, l := range strings.Split(strings.TrimRight(string(trace), "\n"), "\n") {
		out = append(out, f(l)...)
	}
	return []byte(strings.Join(out, "\n") + "\n")
}

func realClean(t *testing.T) []byte {
	t.Helper()
	tr := load(t, "clean-seed1-faults0.txt.gz")
	r := Check(tr, Config{Servers: 1})
	if !r.OK() || len(r.Warnings) != 0 || !r.Stats.Done || !r.Stats.Dumped || r.Stats.Acked < 100 || r.Stats.Effects < r.Stats.Acked {
		t.Fatalf("control: the recorded clean trace is not clean or not live: %s %v", r.Summary(), r.Violations)
	}
	return tr
}

// Real violation: the recorded posix power-loss trace loses acked puts, and the
// checker says ack-without-effect, not a vacuous or harness class.
func TestRealPosixLossIsAckWithoutEffect(t *testing.T) {
	r := Check(load(t, "posix-lost-seed6.txt.gz"), Config{Servers: 1})
	if !hasClass(r, "ack-without-effect") || count(r, "ack-without-effect") < 50 {
		t.Fatalf("recorded loss not flagged: %s", r.Summary())
	}
	if hasClass(r, "harness-incomplete") || hasClass(r, "restart failure") {
		t.Fatalf("a lost-entry run is a clean dump, not a harness or restart failure: %v", r.Classes())
	}
	if !r.Stats.Dumped || r.Stats.Acked == 0 {
		t.Fatalf("not live: %s", r.Summary())
	}
}

// Planted mutant: one effect line removed from the clean trace -> exactly one
// ack-without-effect.
func TestMutantEffectRemoved(t *testing.T) {
	done := false
	tr := mutate(realClean(t), func(l string) []string {
		if !done && strings.Contains(l, " | EV effect scope=bbolt ") {
			done = true
			return nil
		}
		return []string{l}
	})
	r := Check(tr, Config{Servers: 1})
	if count(r, "ack-without-effect") != 1 {
		t.Fatalf("want exactly 1 ack-without-effect, got %s %v", r.Summary(), r.Violations)
	}
}

// Vacuous path 1: the client never printed CLIENT DONE.
func TestMutantNoClientDone(t *testing.T) {
	tr := mutate(realClean(t), func(l string) []string {
		if strings.Contains(l, "CLIENT DONE") {
			return nil
		}
		return []string{l}
	})
	r := Check(tr, Config{Servers: 1})
	if !hasClass(r, "vacuous run") {
		t.Fatalf("want vacuous run, got %s %v", r.Summary(), r.Violations)
	}
}

// Vacuous path 2 (ops == 0): CLIENT DONE is there but no put was acked and no
// kv.ok is in the trace. Without the check a run with zero acked puts and zero
// effects would pass as clean.
func TestMutantZeroOps(t *testing.T) {
	doneRE := regexp.MustCompile(`CLIENT DONE puts \d+ acked \d+`)
	tr := mutate(realClean(t), func(l string) []string {
		switch {
		case strings.Contains(l, " | EV kv.ok ") || strings.Contains(l, " | EV effect scope=bbolt ") ||
			strings.Contains(l, " | EV ack scope=bbolt "):
			return nil
		case strings.Contains(l, "CLIENT DONE"):
			return []string{doneRE.ReplaceAllString(l, "CLIENT DONE puts 0 acked 0")}
		}
		return []string{l}
	})
	r := Check(tr, Config{Servers: 1})
	if !hasClass(r, "vacuous run") {
		t.Fatalf("a zero-op run must be vacuous, got %s %v", r.Summary(), r.Violations)
	}
}

// Harness-incomplete path: the dump line is gone, so durability was never
// observed even though puts were acked.
func TestMutantDumpMissing(t *testing.T) {
	tr := mutate(realClean(t), func(l string) []string {
		if strings.Contains(l, "CLIENT dump journal=") || strings.Contains(l, " | EV effect scope=bbolt ") {
			return nil
		}
		return []string{l}
	})
	r := Check(tr, Config{Servers: 1})
	if !hasClass(r, "harness-incomplete") {
		t.Fatalf("want harness-incomplete, got %s %v", r.Summary(), r.Violations)
	}
}

// Malformed line -> inconclusive (a warning), never a pass: the unterminated
// quote on one real kv event.
func TestMutantMalformedLine(t *testing.T) {
	done := false
	tr := mutate(realClean(t), func(l string) []string {
		if !done && strings.Contains(l, " | EV kv.inv ") {
			done = true
			return []string{l + ` bad="unterminated`}
		}
		return []string{l}
	})
	r := Check(tr, Config{Servers: 1})
	if len(r.Warnings) == 0 || !strings.Contains(r.Summary(), "INCONCLUSIVE") {
		t.Fatalf("a malformed event must make the run inconclusive: %s", r.Summary())
	}
}

// Errored-seed paths: a server that exits with a failure status at a restart is
// a restart failure; a client crash is its own class.
func TestMutantExitStatus(t *testing.T) {
	exit := regexp.MustCompile(`^(\S+) (n\d+\.\d+)\s+exit (\d+)$`)
	mut := func(prefix string) *Report {
		done := false
		tr := mutate(realClean(t), func(l string) []string {
			if m := exit.FindStringSubmatch(l); m != nil && !done && strings.HasPrefix(m[2], prefix) {
				done = true
				return []string{m[1] + " " + m[2] + "  exit 2"}
			}
			return []string{l}
		})
		if !done {
			t.Fatalf("no exit line for %s in the clean trace", prefix)
		}
		return Check(tr, Config{Servers: 1})
	}
	if r := mut("n0."); !hasClass(r, "restart failure") {
		t.Fatalf("server exit 2: %s %v", r.Summary(), r.Violations)
	}
	if r := mut("n1."); !hasClass(r, "client crash") {
		t.Fatalf("client exit 2: %s %v", r.Summary(), r.Violations)
	}
}

// bbolt's own consistency check: a CHECK FAIL line (with the harness ack the
// guest emits) is a consistency-check violation plus the kit's ack-without-effect.
func TestMutantCheckFail(t *testing.T) {
	done := false
	tr := mutate(realClean(t), func(l string) []string {
		if !done && strings.Contains(l, " | EV kv.inv ") {
			done = true
			return []string{
				"1.000000000 n0.0  | CHECK FAIL page 7: invalid type",
				"1.000000000 n0.0  | EV ack scope=harness id=check-failed-1",
				l,
			}
		}
		return []string{l}
	})
	r := Check(tr, Config{Servers: 1})
	if !hasClass(r, "consistency-check") || !hasClass(r, "ack-without-effect") {
		t.Fatalf("want consistency-check and the kit's ack-without-effect: %s %v", r.Summary(), r.Violations)
	}
}

// cleanExitLines is the number of exit-looking lines in the clean base
// trace, ../testdata/clean-seed1-faults0.txt.gz: 2, counted once by a one-off
// pass over the decompressed trace that applies trace.IsExitLine's rule
// (a field among the first three, before any "|", starts with "exit"). The
// two lines are "19.030201817 n1.0  exit 0" and "20.000000000 n0.0  exit
// 137". The count is hard-coded, never built with trace.IsExitLine in the
// test: an expected count from the function under test would pass whatever
// IsExitLine stopped calling exit-looking.
const cleanExitLines = 2

// exitNotReadWarnings are the two warnings the trailing-space mutation must
// raise, verbatim: one per exit line of the clean base trace (the two lines
// cleanExitLines counts), with the mutated line — its added trailing space
// included — quoted the way Check quotes a refused exit line. They are
// hard-coded literals, never built with trace.IsExitLine (the function under
// test, see cleanExitLines).
var exitNotReadWarnings = []string{
	`inconclusive: exit line not read (not as the host prints it): "19.030201817 n1.0  exit 0 "`,
	`inconclusive: exit line not read (not as the host prints it): "20.000000000 n0.0  exit 137 "`,
}

// Adversarial false-positive pass: mutations that change nothing the checker
// should care about must leave the real clean trace clean.
func TestNoFalsePositiveOnBenignMutants(t *testing.T) {
	base := realClean(t)
	shift := regexp.MustCompile(`^(\d+)\.(\d{9}) `)
	cases := map[string]func(string) []string{
		// every timestamp 100 s later: relative order is all that matters.
		"shifted-times": func(l string) []string {
			if m := shift.FindStringSubmatch(l); m != nil {
				n := 0
				for _, c := range m[1] {
					n = n*10 + int(c-'0')
				}
				return []string{strings.Replace(l, m[1]+"."+m[2], itoa(n+100)+"."+m[2], 1)}
			}
			return []string{l}
		},
		// a benign extra server line, a kill with the usual 137 status, a plan line.
		"noise-lines": func(l string) []string {
			if strings.Contains(l, "CLIENT dump journal=") {
				return []string{
					"0.500000000 n0.0  | SERVER up nosync false",
					"0.500000000 n0.0  KILL",
					"0.500000000 n0.0  exit 137",
					"0.000000000 sim   plan slow-disk n0 x63 at 7s for 2s",
					l,
				}
			}
			return []string{l}
		},
		// a CRLF-free trailing space on every line.
		"trailing-space": func(l string) []string { return []string{l + " "} },
	}
	for name, f := range cases {
		r := Check(mutate(base, f), Config{Servers: 1})
		var want []string // the warnings the mutation must raise (nil = none)
		if name == "trailing-space" {
			// An exit line with a trailing space is not as the host prints it:
			// it is no exit, and it is not dropped either (trace.Exits refuses
			// it, and Check warns once per line, quoting it). No violation, no
			// other warning. The expected count is the hard-coded
			// cleanExitLines, not a count built with trace.IsExitLine (the
			// function under test, see the constant); the warnings themselves
			// are expected verbatim (exitNotReadWarnings), quoted line and all.
			if len(r.Warnings) == 0 {
				t.Fatal("the clean trace has no exit line; the trailing-space row checks nothing")
			}
			if len(r.Warnings) != cleanExitLines {
				t.Errorf("trailing-space: %d exit-not-read warnings, want the hard-coded %d", len(r.Warnings), cleanExitLines)
			}
			if !slices.Equal(r.Warnings, exitNotReadWarnings) {
				t.Errorf("trailing-space: warnings %q, want verbatim %q", r.Warnings, exitNotReadWarnings)
			}
			if !r.OK() {
				t.Errorf("trailing-space: false positive: %s %v", r.Summary(), r.Violations)
			}
			continue
		}
		if !r.OK() || !slices.Equal(r.Warnings, want) {
			t.Errorf("%s: false positive: %s %v %q, want warnings %q", name, r.Summary(), r.Violations, r.Warnings, want)
		}
	}
	if bytes.Equal(base, mutate(base, func(l string) []string { return []string{l} })) == false {
		t.Fatal("identity mutation changed the trace")
	}
}

func itoa(n int) string {
	var b []byte
	if n == 0 {
		return "0"
	}
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}
