package sim

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shard"
)

// TestShrinkLineInReport: report.txt (shrink-simrun PR 3) carries the
// `shrink:` line of a failing seed that has a test command: the command that
// shrinks the trace.txt beside it, its path quoted for sh. A seed that only
// held inconclusive reasons, and a target with no test command (a sim.Sweep
// has no replay line, so mangosim shrink -sim refuses its traces), print none.
func TestShrinkLineInReport(t *testing.T) {
	viol := []checker.Violation{checker.NewViolation("did not converge")}
	cases := []struct {
		name    string
		dir     string
		testCmd string
		o       shard.Outcome
		want    string // "" = no shrink line
	}{
		{"violating", "out", "go test ./kd -run '^TestKD$' -count=1", shard.Outcome{Bad: true, Violations: viol},
			"shrink: mangosim shrink -sim " + filepath.Join("out", "fail", "7", "trace.txt") + "\n"},
		{"quoted path", "out dir", "go test . -run '^T$' -count=1", shard.Outcome{Bad: true, Violations: viol},
			"shrink: mangosim shrink -sim '" + filepath.Join("out dir", "fail", "7", "trace.txt") + "'\n"},
		{"inconclusive only", "out", "go test . -run '^T$' -count=1", shard.Outcome{Inconclusive: []string{"malformed event"}}, ""},
		{"no test command", "out", "", shard.Outcome{Bad: true, Violations: viol}, ""},
	}
	for _, c := range cases {
		tg := &runTarget{s: kv(false), mod: host.Load(nil), dir: c.dir, testCmd: c.testCmd}
		o := c.o
		o.Trace = []byte("n0 1 boot\n")
		rep := string(tg.Artifacts(7, &o)["report.txt"])
		if c.want == "" {
			if strings.Contains(rep, "shrink:") {
				t.Errorf("%s: report.txt has a shrink line:\n%s", c.name, rep)
			}
			continue
		}
		if !strings.HasSuffix(rep, "\n"+c.want) {
			t.Errorf("%s: report.txt does not end with %q:\n%s", c.name, c.want, rep)
		}
	}
}

// TestShrinkLineQuoting: the line quotes like the replay line does (shq).
func TestShrinkLineQuoting(t *testing.T) {
	for in, want := range map[string]string{
		"a/b/trace.txt":  "mangosim shrink -sim a/b/trace.txt",
		"a b/trace.txt":  "mangosim shrink -sim 'a b/trace.txt'",
		"it's/trace.txt": `mangosim shrink -sim 'it'\''s/trace.txt'`,
		"$(x)/trace.txt": "mangosim shrink -sim '$(x)/trace.txt'",
	} {
		if got := shrinkLine(in); got != want {
			t.Errorf("shrinkLine(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestShrinkLineInRun: sim.Run's failure block prints the whole shrink: line
// with the trace's absolute path (unlike replay:, it has no cd), even when the
// trace lives under the module root so rel(f.Trace) would shorten it.
func TestShrinkLineInRun(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and sweeps")
	}
	out, err := os.MkdirTemp(moduleRoot(), ".mangosim-shrinkline-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(out) })
	t.Setenv("MANGOSIM_OUT", out)
	t.Setenv("MANGOSIM_SEEDS", "1:40")
	t.Setenv("MANGOSIM_J", "4")
	t.Setenv("MANGOSIM_REPLAY", "")
	s := kv(false)
	s.Name = "kv-shrinkline"
	rec := &recorder{name: "TestKV/shrinkline"}
	Run(rec, s)
	if len(rec.errs) != 1 {
		t.Fatalf("want one Errorf, got %d: %q (logs %q)", len(rec.errs), rec.errs, rec.logs)
	}
	lines := strings.Split(rec.errs[0], "\n")
	found := 0
	for i, l := range lines {
		if !strings.HasPrefix(l, "    view:   mangosim view ") {
			continue
		}
		tr := strings.TrimPrefix(l, "    view:   mangosim view ")
		if !filepath.IsAbs(tr) || rel(tr) == tr {
			t.Fatalf("trace %q is not an absolute path under moduleRoot() (rel=%q)", tr, rel(tr))
		}
		want := "    shrink: " + shrinkLine(tr)
		if i+1 >= len(lines) || lines[i+1] != want {
			got := "<eof>"
			if i+1 < len(lines) {
				got = lines[i+1]
			}
			t.Errorf("shrink line %q, want %q", got, want)
		}
		found++
	}
	if found == 0 {
		t.Fatalf("no view/shrink lines in failure message:\n%s", rec.errs[0])
	}
}
