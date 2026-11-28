package check

// Input classes of Check, each with its expected outcome. The fixtures are
// three real recorded runs of the nsq guest (testdata/*.trace.gz, recorded by
// TestRecordFixtures in ../main_test.go: seed 1, fault-free; seed 1 under
// kill-only with 4 kills; seed 1 under kill-only with -bug membuf). Each
// failure-path case edits one real trace in one place, so a case fails when,
// and only when, the single rule it is about changes.

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
)

func load(t *testing.T, name string) []string {
	t.Helper()
	f, err := os.Open("../testdata/" + name + ".trace.gz")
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
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func join(ls []string) []byte { return []byte(strings.Join(ls, "\n") + "\n") }

// edit applies f to each line; f returns the replacement lines (none = drop).
func edit(ls []string, f func(string) []string) []string {
	var out []string
	for _, l := range ls {
		out = append(out, f(l)...)
	}
	return out
}

func keep(l string) []string { return []string{l} }

// newViolations makes one violation per text, in order.
func newViolations(texts ...string) []checker.Violation {
	vs := make([]checker.Violation, len(texts))
	for i, t := range texts {
		vs[i] = checker.NewViolation(t)
	}
	return vs
}

func classes(r *Report) string { return strings.Join(r.Classes(), ",") }

func want(t *testing.T, r *Report, class string) {
	t.Helper()
	for _, c := range r.Classes() {
		if c == class {
			return
		}
	}
	t.Fatalf("want class %q; got %q (%s)", class, classes(r), r.Summary())
}

func TestRealRunsPass(t *testing.T) {
	for _, n := range []string{"faultfree", "kill-clean"} {
		r := Check(join(load(t, n)), Config{Servers: 1})
		if !r.OK() || len(r.Warnings) != 0 {
			t.Fatalf("%s: %s / %v / %v", n, r.Summary(), r.Violations, r.Warnings)
		}
		s := r.Stats
		if !s.Done || !s.Drained || s.Acked == 0 || s.Effects < s.Acked || s.Recv < s.Acked {
			t.Fatalf("%s: vacuous: %s", n, r.Summary())
		}
	}
}

// The kill-only run restarts nsqd four times; its acked messages all survive
// (mem-queue-size 0), which is the documented guarantee, so it passes above.
// The membuf run loses them: the kit's ack-has-effect fires, not a harness class.
func TestMembufLossIsAckWithoutEffect(t *testing.T) {
	r := Check(join(load(t, "membuf-kill")), Config{Servers: 1})
	want(t, r, "ack-without-effect")
	if r.Stats.Acked == 0 || r.Stats.Effects != 0 {
		t.Fatalf("fixture changed: %s", r.Summary())
	}
}

func TestInputClasses(t *testing.T) {
	ff := load(t, "faultfree")
	has := func(l, s string) bool { return strings.Contains(l, s) }
	cases := []struct {
		name  string
		trace []byte
		class string // required class; "" = must be ok; "warn:<p>" = ok, inconclusive with a warning starting <p>
		dup   bool   // duplicates: counted, still ok
	}{
		{"empty trace is vacuous, never a pass", nil, "vacuous run", false},
		{"no publish at all (ops=0)", join(edit(ff, func(l string) []string {
			if has(l, " EV pub.") || has(l, "CLIENT DONE") || has(l, "EV ack scope=nsq") || has(l, "EV effect scope=nsq") {
				return nil
			}
			return keep(l)
		})), "vacuous run", false},
		{"run cut before the client end line", join(func() []string {
			var out []string
			for _, l := range ff {
				if has(l, "CLIENT dump drained") {
					break
				}
				out = append(out, l)
			}
			return out
		}()), "vacuous run", false},
		{"consume phase failed (dump-failed)", join(edit(ff, func(l string) []string {
			switch {
			case has(l, "CLIENT dump drained"):
				return []string{"13.934356614 n1.0  | CLIENT dump FAILED puts 578 acked 578",
					"13.934356614 n1.0  | EV ack scope=harness id=dump-failed"}
			case has(l, "EV ack scope=nsq"), has(l, "EV effect scope=nsq"):
				return nil
			}
			return keep(l)
		})), "warn:consume undecided: harness-incomplete", false},
		{"client reports fewer acks than the trace", join(edit(ff, func(l string) []string {
			return keep(strings.Replace(l, "CLIENT DONE puts 578 acked 578", "CLIENT DONE puts 578 acked 577", 1))
		})), "harness-incomplete", false},
		{"one held ack never released", join(func() []string {
			dropped := false
			return edit(ff, func(l string) []string {
				if !dropped && has(l, "EV ack scope=nsq") {
					dropped = true
					return nil
				}
				return keep(l)
			})
		}()), "harness-incomplete", false},
		{"phantom delivery", join(edit(ff, func(l string) []string {
			return keep(strings.Replace(l, "dups 0 other 0", "dups 0 other 2", 1))
		})), "phantom-delivery", false},
		{"server exits with status 2", append(join(ff), []byte("20.100000000 n0.5  exit 2\n")...), "restart failure", false},
		{"client exits with status 3", append(join(ff), []byte("20.100000000 n1.1  exit 3\n")...), "client crash", false},
		{"redeliveries are legal at-least-once", join(edit(ff, func(l string) []string {
			return keep(strings.Replace(l, "dups 0 other 0", "dups 7 other 0", 1))
		})), "", true},
		{"exit 0 and 137 are not failures", append(join(ff), []byte("20.100000000 n0.5  exit 137\n20.100000000 n1.1  exit 0\n")...), "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := Check(c.trace, Config{Servers: 1})
			if p, ok := strings.CutPrefix(c.class, "warn:"); ok {
				found := false
				for _, w := range r.Warnings {
					found = found || strings.HasPrefix(w, p)
				}
				if !r.OK() || !found {
					t.Fatalf("want ok with a warning %q; got %s / %v / %v", p, r.Summary(), r.Violations, r.Warnings)
				}
				return
			}
			if c.class == "" {
				if !r.OK() {
					t.Fatalf("want ok; got %s / %v", r.Summary(), r.Violations)
				}
				if c.dup && r.Stats.Dups != 7 {
					t.Fatalf("dups = %d, want 7", r.Stats.Dups)
				}
				return
			}
			if r.OK() {
				t.Fatalf("want %q; run was ok: %s", c.class, r.Summary())
			}
			found := false
			for _, v := range checker.Texts(r.Violations) {
				if strings.HasPrefix(v, c.class) {
					found = true
				}
			}
			if !found {
				t.Fatalf("want a violation starting %q; got %v", c.class, r.Violations)
			}
		})
	}
}

func violations(r *Report, prefix string) (n int) {
	for _, v := range checker.Texts(r.Violations) {
		if strings.HasPrefix(v, prefix) {
			n++
		}
	}
	return n
}

// The client printed its end line but no publish was acknowledged (ops=0): a
// vacuous run, not a pass.
func TestEndLineWithZeroAcks(t *testing.T) {
	ls := edit(load(t, "faultfree"), func(l string) []string {
		if strings.Contains(l, " EV pub.ok") || strings.Contains(l, "EV ack scope=nsq") || strings.Contains(l, "EV effect scope=nsq") {
			return nil
		}
		return keep(strings.Replace(l, "acked 578", "acked 0", 1))
	})
	r := Check(join(ls), Config{Servers: 1})
	if violations(r, "vacuous run") == 0 {
		t.Fatalf("zero-ack run not vacuous: %s", r.Summary())
	}
}

// A run cut at the client end line has the drain and the acks in the trace but
// not the client's own counters: the acks are counted from the trace, so the
// only violation is the missing end line, not a bogus released-acks mismatch.
func TestCutAtEndLineCountsAcksFromTrace(t *testing.T) {
	var cut []string
	for _, l := range load(t, "faultfree") {
		if strings.Contains(l, "CLIENT DONE") {
			break
		}
		cut = append(cut, l)
	}
	r := Check(join(cut), Config{Servers: 1})
	if violations(r, "vacuous run") == 0 || violations(r, "harness-incomplete") != 0 {
		t.Fatalf("want only the vacuity; got %v", r.Violations)
	}
}

// A real loss wins over a vacuous report: the membuf trace with its client end
// line removed still names the ack-without-effect, next to the vacuity.
func TestRealViolationSurvivesVacuity(t *testing.T) {
	ls := edit(load(t, "membuf-kill"), func(l string) []string {
		if strings.Contains(l, "CLIENT DONE") {
			return nil
		}
		return keep(l)
	})
	r := Check(join(ls), Config{Servers: 1})
	want(t, r, "ack-without-effect")
	found := false
	for _, v := range checker.Texts(r.Violations) {
		found = found || strings.HasPrefix(v, "vacuous run")
	}
	if !found {
		t.Fatalf("no vacuity next to the loss: %v", r.Violations)
	}
}

// The checker reads the trace once; the same bytes give the same report.
func TestCheckDeterministic(t *testing.T) {
	tr := join(load(t, "kill-clean"))
	a, b := Check(tr, Config{}), Check(bytes.Clone(tr), Config{Servers: 1})
	if fmt.Sprint(a.Stats, a.Violations) != fmt.Sprint(b.Stats, b.Violations) {
		t.Fatalf("reports differ: %s vs %s", a.Summary(), b.Summary())
	}
}

// Ops is the publish ops as the trace records them (pub.inv), the number the
// sweep's pre-flight reads as the run's work: real runs have ops > 0 equal to
// the client's own puts, a trace with no pub.inv has ops=0, and the run line
// starts with it.
func TestOpsFromTrace(t *testing.T) {
	for _, n := range []string{"faultfree", "kill-clean", "membuf-kill"} {
		r := Check(join(load(t, n)), Config{Servers: 1})
		if r.Stats.Ops == 0 || r.Stats.Ops != r.Stats.Puts {
			t.Fatalf("%s: ops %d, client puts %d: %s", n, r.Stats.Ops, r.Stats.Puts, r.Summary())
		}
		if !strings.HasPrefix(r.Summary(), fmt.Sprintf("ops=%d puts=", r.Stats.Ops)) {
			t.Fatalf("%s: the run line does not start with ops=: %s", n, r.Summary())
		}
	}
	ls := edit(load(t, "faultfree"), func(l string) []string {
		if strings.Contains(l, " EV pub.inv ") {
			return nil
		}
		return keep(l)
	})
	r := Check(join(ls), Config{Servers: 1})
	if r.Stats.Ops != 0 || !strings.HasPrefix(r.Summary(), "ops=0 ") {
		t.Fatalf("no pub.inv in the trace but ops %d: %s", r.Stats.Ops, r.Summary())
	}
	if e := Check(nil, Config{}); e.Stats.Ops != 0 || e.OK() {
		t.Fatalf("empty trace: ops %d ok %v", e.Stats.Ops, e.OK())
	}
}
