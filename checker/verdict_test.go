package checker

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/exporttree"
)

// The four seed-line forms, byte for byte (the log's seed line;
// sweep_preflight.sh's F0_KNOWN reads it).
func TestSummarizeForms(t *testing.T) {
	for _, c := range []struct {
		name    string
		v       Verdict
		reasons []string
		classes []string
		want    string
	}{
		{"ok", VerdictOK, nil, nil, "ok"},
		{"ok ignores reasons", VerdictOK, []string{"x"}, []string{"y"}, "ok"},
		{"bad", VerdictBad, []string{"a: 1", "a: 2", "b: 3"}, []string{"a", "b"}, "3 violation(s): a, b"},
		{"inconclusive", VerdictInconclusive, []string{"convergence unchecked: 1 left", "second"}, nil, "INCONCLUSIVE: convergence unchecked: 1 left"},
		{"harness-error", VerdictHarnessError, []string{"restart-failed-enospc by n0.1", "second"}, nil, "HARNESS-ERROR: restart-failed-enospc by n0.1"},
		// Fail closed: a non-ok verdict never loses its prefix or reads as ok.
		{"inconclusive without reason", VerdictInconclusive, nil, nil, "INCONCLUSIVE: (no reason given)"},
		{"harness-error without reason", VerdictHarnessError, nil, nil, "HARNESS-ERROR: (no reason given)"},
		{"bad without lines", VerdictBad, nil, nil, "1 violation(s): (no class given)"},
		{"unknown verdict", Verdict(9), []string{"r"}, nil, "UNKNOWN-VERDICT Verdict(9): r"},
		{"negative verdict", Verdict(-1), nil, nil, "UNKNOWN-VERDICT Verdict(-1): (no reason given)"},
	} {
		if got := Summarize(c.v, c.reasons, c.classes); got != c.want {
			t.Errorf("%s: Summarize = %q, want %q", c.name, got, c.want)
		}
	}
}

// Summarize reproduces the verdict text today's producers print, byte for
// byte, on lines a real natsim -wl run recorded (scripts/testdata), so a
// producer that switches to it moves no golden.
func TestSummarizeMatchesRecordedLines(t *testing.T) {
	data, err := os.ReadFile("../scripts/testdata/natsim-wl-lines.txt")
	if err != nil {
		t.Fatal(err)
	}
	verdictRE := regexp.MustCompile(`^seed=\d+ .* purged=\S+: (.*)$`)
	badRE := regexp.MustCompile(`^(\d+) violation\(s\): (.*)$`)
	seen := map[Verdict]int{}
	for _, ln := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(ln, "seed=") {
			continue
		}
		m := verdictRE.FindStringSubmatch(ln)
		if m == nil {
			t.Fatalf("unreadable seed line %.80q", ln)
		}
		text := m[1]
		var v Verdict
		var reasons, classes []string
		switch {
		case text == "ok":
			v = VerdictOK
		case strings.HasPrefix(text, inconclusivePrefix):
			v, reasons = VerdictInconclusive, []string{strings.TrimPrefix(text, inconclusivePrefix)}
		case badRE.MatchString(text):
			b := badRE.FindStringSubmatch(text)
			n, _ := strconv.Atoi(b[1])
			v, classes = VerdictBad, strings.Split(b[2], ", ")
			reasons = make([]string, n) // only the count shows on the line
		default:
			t.Fatalf("seed line with an unknown verdict %q", text)
		}
		seen[v]++
		if got := Summarize(v, reasons, classes); got != text {
			t.Errorf("Summarize(%s) = %q, the recorded line says %q", v, got, text)
		}
	}
	if seen[VerdictOK] == 0 || seen[VerdictBad] == 0 || seen[VerdictInconclusive] == 0 {
		t.Fatalf("fixture lost a form: %v", seen)
	}
}

// Every Verdict has a distinct name; a value outside the set has none.
func TestVerdictStringsComplete(t *testing.T) {
	want := []string{"ok", "inconclusive", "harness-error", "bad"}
	var got []string
	for v := VerdictOK; v <= VerdictBad; v++ {
		got = append(got, v.String())
	}
	if !slices.Equal(got, want) {
		t.Errorf("verdict names %q, want %q", got, want)
	}
	if s := Verdict(len(want)).String(); slices.Contains(want, s) {
		t.Errorf("Verdict(%d).String() = %q, a known name", len(want), s)
	}
}

// summarizeProducers are the files that print a seed line's verdict text
// (the plan document "Who produces the text today").
var summarizeProducers = []string{
	"adapters/badger/check/check.go",
	"adapters/bbolt/check/check.go",
	"adapters/nats/check/check.go",
	"targets/nsq/check/check.go",
	"adapters/nutsdb/check/check.go",
	"adapters/paxi/check/check.go",
	"shard/runner.go",
	"targets/memberlist/check/check.go",
	"targets/pebble/check/check.go",
}

// summarizePending lists the producers that do not call checker.Summarize
// yet, each with the PR that converts it (the plan's PR split). Each such PR
// deletes its own entry; TestJudgesUseSummarize fails on a stale one.
var summarizePending = map[string]string{
	"adapters/badger/check/check.go":    "R4 badger",
	"adapters/bbolt/check/check.go":     "R5 bbolt",
	"targets/memberlist/check/check.go": "R5 memberlist",
	"adapters/nats/check/check.go":      "R5 nats (after #463)",
	"adapters/nutsdb/check/check.go":    "R5 nutsdb",
	"adapters/paxi/check/check.go":      "R5 paxi",
	"targets/pebble/check/check.go":     "R3 pebble",
	"shard/runner.go":                   "R2 runner half (blocked: Record.Summary is the target's stats line, see the R2 PR body)",
}

// verdictLiterals are the hand-written forms of the verdict text, one per
// non-ok Verdict: a file holding one prints a verdict without Summarize. The
// prefix words match without their ": " (a split form such as
// fmt.Sprintf("%s: %s", "INCONCLUSIVE", w) is caught), and the violation
// form matches without its ": ". This is a literal scan, so it has a limit:
// text built from smaller pieces ("INCON"+"CLUSIVE", "violation"+"(s)")
// is not caught; the goldens of each producer's PR are the guard there.
var verdictLiterals = []string{
	`"` + strings.TrimSuffix(inconclusivePrefix, ": "),
	`"` + strings.TrimSuffix(harnessErrorPrefix, ": "),
	`violation(s)`,
}

// summarizeProblems returns what is wrong with the verdict producers under
// root: a producer file that is missing; one that does not call
// checker.Summarize( and is not pending; a pending one that already calls it
// (stale); a converted one that still holds a verdict literal; a pending
// entry that is no producer; and any other non-test Go file under root that
// holds a verdict literal (a producer missing from the list). verdict.go,
// the one place the literals live, is exempt.
func summarizeProblems(root string, producers []string, pending map[string]string) []string {
	var out []string
	known := map[string]bool{}
	literal := func(src string) bool {
		return slices.ContainsFunc(verdictLiterals, func(l string) bool { return strings.Contains(src, l) })
	}
	for _, p := range producers {
		known[p] = true
		b, err := os.ReadFile(filepath.Join(root, p))
		if err != nil {
			out = append(out, p+": producer file missing")
			continue
		}
		src := string(b)
		switch calls := strings.Contains(src, "checker.Summarize("); {
		case calls && pending[p] != "":
			out = append(out, p+": calls checker.Summarize, delete its summarizePending entry")
		case !calls && pending[p] == "":
			out = append(out, p+": does not call checker.Summarize(")
		case calls && literal(src):
			out = append(out, p+": calls checker.Summarize but still writes a verdict literal")
		}
	}
	for p := range pending {
		if !known[p] {
			out = append(out, p+": summarizePending entry for a file not in summarizeProducers")
		}
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if strings.Contains(d.Name(), "_overlay") || d.Name() == "testdata" || d.Name() == "vendor" || strings.HasPrefix(d.Name(), ".") && rel != "." {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") || known[rel] || rel == "checker/verdict.go" {
			return nil
		}
		if b, err := os.ReadFile(path); err == nil && literal(string(b)) {
			out = append(out, rel+": writes a verdict literal but is not in summarizeProducers")
		}
		return nil
	})
	if err != nil {
		out = append(out, "walk: "+err.Error())
	}
	slices.Sort(out)
	return out
}

// shippedProducers returns producers and pending without the files root
// does not hold, and how many it dropped. Only the export tree calls it: the
// export leaves out some adapters (scripts/export-deny.txt), so a producer
// absent there is unshipped, while in the private tree it is missing.
func shippedProducers(root string, producers []string, pending map[string]string) ([]string, map[string]string, int) {
	var kept []string
	keptPending := maps.Clone(pending)
	for _, p := range producers {
		if _, err := os.Lstat(filepath.Join(root, p)); err != nil {
			delete(keptPending, p)
			continue
		}
		kept = append(kept, p)
	}
	return kept, keptPending, len(producers) - len(kept)
}

// TestShippedProducers: shippedProducers keeps the producers root holds,
// drops the others (the first and the last are absent, so a walk that skips
// either keeps one) and their pending rows, counts the drops, and leaves
// its inputs alone.
func TestShippedProducers(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a", "x.go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	producers := []string{"gone/p.go", "a/x.go", "gone2/q.go"}
	pending := map[string]string{"gone/p.go": "#1", "a/x.go": "#2", "gone2/q.go": "#3"}
	got, gotPending, dropped := shippedProducers(root, producers, pending)
	if !slices.Equal(got, []string{"a/x.go"}) || !maps.Equal(gotPending, map[string]string{"a/x.go": "#2"}) || dropped != 2 {
		t.Errorf("shippedProducers = %q, %v, %d; want [a/x.go], map[a/x.go:#2], 2", got, gotPending, dropped)
	}
	if len(pending) != 3 || len(producers) != 3 {
		t.Errorf("shippedProducers changed its inputs: %q, %v", producers, pending)
	}
}

// Every seed-line verdict producer calls checker.Summarize, or is pending
// with the PR that converts it; forgetting a producer is a test error.
func TestJudgesUseSummarize(t *testing.T) {
	producers, pending, dropped := summarizeProducers, summarizePending, 0
	if exporttree.Exported(t) {
		producers, pending, dropped = shippedProducers("..", producers, pending)
	}
	if p := summarizeProblems("..", producers, pending); len(p) != 0 {
		t.Errorf("producers: %v", p)
	}
	// The walk reaches every producer: with none listed, it reports exactly
	// the seven adapter check.go files that still write one (shard/runner.go
	// and the nsq adapter, which builds its verdict through Summarize alone,
	// hold no literal), so a walk that skips a directory it should read fails
	// here.
	noLiteral := map[string]bool{"shard/runner.go": true, "targets/nsq/check/check.go": true}
	var want []string
	for _, p := range producers {
		if !noLiteral[p] {
			want = append(want, p+": writes a verdict literal but is not in summarizeProducers")
		}
	}
	if p := summarizeProblems("..", nil, nil); !slices.Equal(p, want) || len(want) != 7-dropped {
		t.Errorf("walk with no producers listed: %q, want the seven adapter producers less %d unshipped: %q", p, dropped, want)
	}
	// a calls Summarize, b writes the literal; the rest are not Go source the
	// walk reads (a test file, testdata) or are verdict.go itself.
	base := map[string]string{
		"a/check.go":         "package check\nvar _ = checker.Summarize(v, w, c)\n",
		"b/check.go":         "package check\nvar _ = \"INCONCLUSIVE: \" + w\n",
		"b/check_test.go":    "package check\nvar _ = \"INCONCLUSIVE: \"\n",
		"testdata/x.go":      "package x\nvar _ = \"INCONCLUSIVE: \"\n",
		"checker/verdict.go": "package checker\nconst p = \"INCONCLUSIVE: \"\n",
	}
	ab := []string{"a/check.go", "b/check.go"}
	pendB := map[string]string{"b/check.go": "later"}
	for _, c := range []struct {
		name      string
		extra     map[string]string // files on top of base
		producers []string
		pending   map[string]string
		want      []string // problems, sorted
	}{
		{"b pending", nil, ab, pendB, nil},
		{"b not pending", nil, ab, nil, []string{"b/check.go: does not call checker.Summarize("}},
		{"a stale pending", nil, ab, map[string]string{"a/check.go": "x", "b/check.go": "later"},
			[]string{"a/check.go: calls checker.Summarize, delete its summarizePending entry"}},
		{"pending unknown file", nil, ab, map[string]string{"b/check.go": "later", "zz/check.go": "x"},
			[]string{"zz/check.go: summarizePending entry for a file not in summarizeProducers"}},
		{"missing producer file", nil, append(slices.Clone(ab), "gone/check.go"), pendB, []string{"gone/check.go: producer file missing"}},
		{"converted with a HARNESS-ERROR literal left", map[string]string{"c/check.go": "package check\nvar _ = checker.Summarize(v, w, c) + \"HARNESS-ERROR: \"\n"},
			append(slices.Clone(ab), "c/check.go"), pendB, []string{"c/check.go: calls checker.Summarize but still writes a verdict literal"}},
		{"converted with a violation(s) literal left", map[string]string{"c/check.go": "package check\nvar _ = checker.Summarize(v, w, c) + fmt.Sprintf(\"%d violation(s): \", n)\n"},
			append(slices.Clone(ab), "c/check.go"), pendB, []string{"c/check.go: calls checker.Summarize but still writes a verdict literal"}},
		{"unlisted producer (Sprintf form)", map[string]string{"e/stray.go": "package e\nvar _ = fmt.Sprintf(\"INCONCLUSIVE: %s\", w)\n"},
			ab, pendB, []string{"e/stray.go: writes a verdict literal but is not in summarizeProducers"}},
		{"unlisted producer (split INCONCLUSIVE prefix)", map[string]string{"f/stray.go": "package f\nvar _ = fmt.Sprintf(\"%s: %s\", \"INCONCLUSIVE\", w)\n"},
			ab, pendB, []string{"f/stray.go: writes a verdict literal but is not in summarizeProducers"}},
		{"unlisted producer (split HARNESS-ERROR prefix)", map[string]string{"g/stray.go": "package g\nvar _ = \"HARNESS-ERROR\" + \": \" + w\n"},
			ab, pendB, []string{"g/stray.go: writes a verdict literal but is not in summarizeProducers"}},
		{"unlisted producer (violation form)", map[string]string{"d/main.go": "package main\nvar _ = fmt.Sprintf(\"%d violation(s): %s\", n, c)\n"},
			ab, pendB, []string{"d/main.go: writes a verdict literal but is not in summarizeProducers"}},
	} {
		dir := t.TempDir()
		for _, files := range []map[string]string{base, c.extra} {
			for name, src := range files {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
		if p := summarizeProblems(dir, c.producers, c.pending); !slices.Equal(p, c.want) {
			t.Errorf("%s: problems %q, want %q", c.name, p, c.want)
		}
	}
}
