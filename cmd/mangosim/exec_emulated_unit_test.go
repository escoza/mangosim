package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/diag"
)

// summaryRows is what printExecSummary prints for one test "T" with recs,
// without its header line and its last two lines (unsupported, report): the
// test's own rows, "" when it has none.
func summaryRows(t *testing.T, recs []execRecord) string {
	t.Helper()
	var b bytes.Buffer
	printExecSummary(&b, &execReport{Tests: []execTest{rollTest("T", recs)}}, &execOpts{})
	lines := strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")
	if len(lines) < 3 || !strings.HasPrefix(lines[0], "mangosim exec: ") || lines[len(lines)-2] != "mangosim exec: unsupported: 0" {
		t.Fatalf("summary shape changed:\n%s", b.String())
	}
	if len(lines) == 3 {
		return ""
	}
	return strings.Join(lines[1:len(lines)-2], "\n") + "\n"
}

// TestExecEmulatedSummaryRows: printExecSummary's rows for one test over
// (roll-up, emulated): a stable pass is listed only when a seed read an
// emulated table; a listed test that read one has the note row right under
// its row and before its replay row; the note names the union over its seeds
// (execTest.Emulated), sorted, each once.
func TestExecEmulatedSummaryRows(t *testing.T) {
	note := func(tables string) string {
		return "mangosim exec:     note: emulated " + tables + " (fixed values; see " + emulatedDoc + ")\n"
	}
	pass := func(seed uint64, emulated ...string) execRecord {
		return execRecord{Seed: seed, Class: clsPass, Emulated: emulated}
	}
	fail := func(seed uint64, emulated ...string) execRecord {
		return execRecord{Seed: seed, Class: clsFail, Reason: "want 1, got 2", Replay: "mangosim replay t.txt", Emulated: emulated}
	}
	const (
		passRow  = "mangosim exec:   stable-pass   T\n"
		failRow  = "mangosim exec:   stable-fail   T failing seeds [1]: want 1, got 2\n"
		flakyRow = "mangosim exec:   flaky         T failing seeds [2]: 1 of 2 seeds fail\n"
		replay   = "mangosim exec:     replay: mangosim replay t.txt\n"
	)
	for _, c := range []struct {
		name     string
		recs     []execRecord
		wantRows string // the test's summary rows; "" = none
		wantEmul []string
	}{
		{"pass, no read", []execRecord{pass(1)}, "", nil},
		{"pass, rlimit", []execRecord{pass(1, "rlimit")}, passRow + note("rlimit"), []string{"rlimit"}},
		{"pass, uname", []execRecord{pass(1, "uname")}, passRow + note("uname"), []string{"uname"}},
		{"pass, both in one seed, sorted", []execRecord{pass(1, "uname", "rlimit")}, passRow + note("rlimit, uname"), []string{"rlimit", "uname"}},
		{"pass, union over seeds", []execRecord{pass(1, "uname"), pass(2, "rlimit")}, passRow + note("rlimit, uname"), []string{"rlimit", "uname"}},
		{"pass, once over seeds", []execRecord{pass(1, "rlimit"), pass(2, "rlimit")}, passRow + note("rlimit"), []string{"rlimit"}},
		{"pass, one seed reads", []execRecord{pass(1), pass(2, "rlimit")}, passRow + note("rlimit"), []string{"rlimit"}},
		{"fail, no read", []execRecord{fail(1)}, failRow + replay, nil},
		{"fail, uname: note before replay", []execRecord{fail(1, "uname")}, failRow + note("uname") + replay, []string{"uname"}},
		{"flaky, the failing seed reads", []execRecord{pass(1), fail(2, "rlimit")}, flakyRow + note("rlimit") + replay, []string{"rlimit"}},
		{"flaky, the passing seed reads", []execRecord{pass(1, "uname"), fail(2)}, flakyRow + note("uname") + replay, []string{"uname"}},
		{"no seed", nil, "mangosim exec:   inconclusive  T: no seed produced a known class\n", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := summaryRows(t, c.recs); got != c.wantRows {
				t.Errorf("rows:\n got:\n%s\nwant:\n%s", got, c.wantRows)
			}
			if got := rollTest("T", c.recs).Emulated; !slices.Equal(got, c.wantEmul) {
				t.Errorf("execTest.Emulated %q, want %q", got, c.wantEmul)
			}
		})
	}
}

// TestExecEmulatedDocAnchor: the note's link is the exec page's section on
// the limits, and that section documents the note.
func TestExecEmulatedDocAnchor(t *testing.T) {
	page, err := os.ReadFile(filepath.Join(testWd, "..", "..", "docs", "exec.md"))
	if err != nil {
		t.Fatal(err)
	}
	const heading = "## Limits of exec mode\n"
	if !strings.Contains(string(page), heading) {
		t.Errorf("docs/exec.md has no heading %q", heading)
	}
	if want := diag.DocsBase + "docs/exec.md#limits-of-exec-mode"; emulatedDoc != want {
		t.Errorf("emulatedDoc %q, want %q", emulatedDoc, want)
	}
	if !strings.Contains(string(page), "note: emulated ") {
		t.Errorf("docs/exec.md does not document the note row")
	}
}
