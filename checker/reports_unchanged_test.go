package checker

// TestReportsUnchanged pins what Check prints on every trace the package
// keeps (the recorded corpus traces, the testdata fixtures and the
// hand-written traces of the timed classes, timeFixtures): the violation
// texts, the warnings and the summary line. The golden was recorded on the
// code before violations carried a time (checker/SPEC.md "Violation time"),
// so it shows that the time moved no printed byte. Texts are compared, never
// Violation structs: a timed violation is not == an untimed one of the same
// text.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// reportsGolden is the golden file of TestReportsUnchanged. With
// CHECKER_REPORTS_GOLDEN_WRITE=1 the test writes it instead of comparing.
var reportsGolden = filepath.Join("testdata", "reports-unchanged.json")

// timeFixture is one hand-written trace with a violation of a timed class.
type timeFixture struct {
	name  string // the fixture's name (and its golden key)
	trace []byte // the trace Check reads (3 servers)
}

// timeFixtures is one trace per timed class of SPEC.md "Violation time".
// Each one puts an earlier line of the same node before the line the time
// must come from, so a site that takes an earlier line's time is caught.
func timeFixtures() []timeFixture {
	var ack tr
	ack.ev(1*ms, 0, "effect", "id", "b").ev(4*ms, 1, "ack", "id", "a").ev(6*ms, 1, "ack", "id", "a")
	var lease tr
	acq(&lease, 10*ms, 1, "L", "a", "ttl", 100*ms) // [10,110)
	acq(&lease, 50*ms, 2, "L", "b", "ttl", 100*ms) // [50,150): the overlap starts at 50ms
	return []timeFixture{
		{"ack-without-effect", []byte(ack.b.String())},
		{"lease exclusivity", []byte(lease.b.String())},
		{"log matching (stored entries)", storeTrace(
			line(1.0, "n0.0", "APPEND 5 3 0 ab"),
			line(1.2, "n1.0", "APPEND 4 3 0 ef"),
			line(1.5, "n1.0", "APPEND 5 3 0 cd"),
		)},
		{"store recovery", storeTrace(
			openLine("n2.0"),
			hostLine(9.28, "n2.0", "exit 137"),
			line(9.61, "n2.1", "panic: sealed segment has no index block"),
			hostLine(9.75, "n2.1", "exit 2"),
		)},
		{"guest fatal", storeTrace(
			hostLine(4.9, "n2.0", "disk: fsync ino=5 LOST"),
			line(5, "n2.0", "panic: log not found"),
			hostLine(5.2, "n2.0", "exit 2"),
		)},
		{"store unreadable (restart)", suEdit(suBase, "", nil)},
		{"store unreadable (dump reopen)", suEdit(suDump, "", nil)},
	}
}

// reportTraces is every trace TestReportsUnchanged reads, by name.
func reportTraces(t *testing.T) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	files, err := filepath.Glob(filepath.Join("..", "testdata", "corpus", "traces", "*.trace.gz"))
	if err != nil || len(files) < 8 {
		t.Fatalf("corpus traces: %d (%v)", len(files), err)
	}
	for _, f := range files {
		out["corpus/"+filepath.Base(f)] = gunzipFile(t, f)
	}
	local, err := filepath.Glob(filepath.Join("testdata", "*", "*.txt"))
	if err != nil || len(local) < 4 {
		t.Fatalf("testdata traces: %d (%v)", len(local), err)
	}
	for _, f := range local {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out["testdata/"+filepath.Base(filepath.Dir(f))+"/"+filepath.Base(f)] = b
	}
	for _, f := range timeFixtures() {
		out["fixture/"+f.name] = f.trace
	}
	return out
}

// printedReport is what Check prints of one trace.
type printedReport struct {
	Violations []string `json:"violations"`
	Warnings   []string `json:"warnings"`
	Summary    string   `json:"summary"`
}

func TestReportsUnchanged(t *testing.T) {
	got := map[string]printedReport{}
	for name, b := range reportTraces(t) {
		r := Check(b, 3)
		got[name] = printedReport{Texts(r.Violations), r.Warnings, r.Summary()}
	}
	if os.Getenv("CHECKER_REPORTS_GOLDEN_WRITE") == "1" {
		b, err := json.MarshalIndent(got, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(reportsGolden, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(reportsGolden)
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]printedReport
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Errorf("%d traces, golden has %d", len(got), len(want))
	}
	nviol := 0
	for name, w := range want {
		g, ok := got[name]
		switch {
		case !ok:
			t.Errorf("%s: in the golden, not read", name)
		case !slices.Equal(g.Violations, w.Violations):
			t.Errorf("%s: violations\n%q\nwant\n%q", name, g.Violations, w.Violations)
		case !slices.Equal(g.Warnings, w.Warnings):
			t.Errorf("%s: warnings\n%q\nwant\n%q", name, g.Warnings, w.Warnings)
		case g.Summary != w.Summary:
			t.Errorf("%s: summary %q, want %q", name, g.Summary, w.Summary)
		}
		nviol += len(w.Violations)
	}
	if nviol == 0 {
		t.Fatal("the golden holds no violation: the comparison would be vacuous")
	}
}
