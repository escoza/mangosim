package main

// Pair coverage in the exec report: the per-seed and per-test folds
// (TestPairFold), the report.json fields and summary line on the real
// fixture (TestExecPairsReport), and MANGOSIM_PAIRS_REQUIRE's exit code and
// line (TestExecPairsRequire).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// pairsReportDir is the fixture of the pair report's all-seen, missing-only
// and no-pair forms. Its tests pass, so they keep no trace file: the report
// reads the pairs from the run's in-memory trace. The some-missing form uses
// the pair coverage fixture's failing test (pairsDir, exec_pairs_test.go).
const pairsReportDir = "testdata/exec/pairsreport"

// TestPairFold: the union over the seeds and the missing fold, through the
// real roll-up (rollTest), one row per shape a test's records take.
func TestPairFold(t *testing.T) {
	rows := []struct {
		name    string
		recs    []execRecord
		seen    []string // the union of the reached pairs
		want    []string // the union of the declared pairs
		missing []string // declared in any seed, seen in none
	}{
		{"empty", nil, nil, nil, nil},
		{"declared only", []execRecord{{pairsWant: []string{"Get@compaction"}}}, nil, []string{"Get@compaction"}, []string{"Get@compaction"}},
		{"seen only", []execRecord{{Pairs: []string{"Put@flush"}}}, []string{"Put@flush"}, nil, nil},
		{"overlap", []execRecord{{Pairs: []string{"Put@flush"}, pairsWant: []string{"Put@flush"}}}, []string{"Put@flush"}, []string{"Put@flush"}, nil},
		{"declared in one seed and seen in another", []execRecord{
			{Pairs: []string{"Put@flush"}},
			{pairsWant: []string{"Put@flush"}},
		}, []string{"Put@flush"}, []string{"Put@flush"}, nil},
		{"duplicate declaration", []execRecord{
			{pairsWant: []string{"Put@flush"}},
			{pairsWant: []string{"Put@flush"}},
		}, nil, []string{"Put@flush"}, []string{"Put@flush"}},
		{"union sorted", []execRecord{
			{Pairs: []string{"b@x"}},
			{Pairs: []string{"a@y"}},
		}, []string{"a@y", "b@x"}, nil, nil},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			tt := rollTest("Test", r.recs)
			if !slices.Equal(tt.Pairs, r.seen) {
				t.Errorf("pairs %q, want %q", tt.Pairs, r.seen)
			}
			if !slices.Equal(tt.pairsWant, r.want) {
				t.Errorf("declared %q, want %q", tt.pairsWant, r.want)
			}
			if !slices.Equal(tt.PairsMissing, r.missing) {
				t.Errorf("pairs_missing %q, want %q", tt.PairsMissing, r.missing)
			}
		})
	}
}

// rawReportTest returns test name's entry of the run's report.json, as raw
// JSON fields, so a test reads the bytes the schema wrote and not only the
// unmarshalled struct.
func rawReportTest(t *testing.T, out, dir, name string) map[string]json.RawMessage {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(execPkgOut(t, out, dir), "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Tests []map[string]json.RawMessage `json:"tests"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	for _, tm := range doc.Tests {
		var n string
		if err := json.Unmarshal(tm["name"], &n); err == nil && n == name {
			return tm
		}
	}
	t.Fatalf("report.json has no test %q:\n%s", name, b)
	return nil
}

// rawPairField returns the field's pairs and whether the field is there: an
// omitted field and an empty list both mean none, but only the first keeps
// the bytes a run without the markers wrote.
func rawPairField(t *testing.T, obj map[string]json.RawMessage, key string) ([]string, bool) {
	t.Helper()
	raw, ok := obj[key]
	if !ok {
		return nil, false
	}
	var vals []string
	if err := json.Unmarshal(raw, &vals); err != nil {
		t.Fatalf("%s: %v", key, err)
	}
	return vals, true
}

// rawSeedPairs returns each seed's pairs field of a test's raw entry, in seed
// order; a seed with no pairs field gives nil.
func rawSeedPairs(t *testing.T, tm map[string]json.RawMessage) [][]string {
	t.Helper()
	var seeds []map[string]json.RawMessage
	if err := json.Unmarshal(tm["seeds"], &seeds); err != nil {
		t.Fatal(err)
	}
	got := make([][]string, len(seeds))
	for i, s := range seeds {
		got[i], _ = rawPairField(t, s, "pairs")
	}
	return got
}

// pairSummaryLine returns the summary's pairs line for test name, whole, or
// "" when the summary has none.
func pairSummaryLine(out, name string) string {
	prefix := "mangosim exec:   pairs " + name + ":"
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, prefix) {
			return l
		}
	}
	return ""
}

// TestExecPairsReport: the report.json pairs fields and the summary line,
// whole, on the real fixtures: the pair coverage fixture's failing test (one
// pair reached, one declared and never reached), and the report fixture's
// all-seen, missing-only and no-pair tests.
func TestExecPairsReport(t *testing.T) {
	// Built before any subtest runs a guest: buildTestWasm takes a path
	// relative to the package directory, and runExec chdirs.
	pairsWasm := buildTestWasm(t, pairsDir)
	reportWasm := buildTestWasm(t, pairsReportDir)
	t.Run("some missing", func(t *testing.T) {
		wasm := pairsWasm
		env := map[string]string{"MANGOSIM_SEEDS": "1:2"}
		rc, out, rep := runExec(t, pairsDir, wasm, env, "-test.run=^TestPairs$")
		tt := testByName(rep, "TestPairs")
		if rc != 1 || tt == nil || tt.Rollup != rollStableFail || len(tt.Seeds) != 2 {
			t.Fatalf("exit %d, %+v; want exit 1 and stable-fail over 2 seeds\n%s", rc, tt, out)
		}
		if want := []string{"Put@flush"}; !slices.Equal(tt.Pairs, want) {
			t.Errorf("test pairs %q, want %q", tt.Pairs, want)
		}
		if want := []string{"Get@compaction"}; !slices.Equal(tt.PairsMissing, want) {
			t.Errorf("test pairs_missing %q, want %q", tt.PairsMissing, want)
		}
		tm := rawReportTest(t, env["MANGOSIM_OUT"], pairsDir, "TestPairs")
		if got, ok := rawPairField(t, tm, "pairs"); !ok || !slices.Equal(got, []string{"Put@flush"}) {
			t.Errorf("report.json pairs %q (present %v), want [Put@flush]", got, ok)
		}
		if got, ok := rawPairField(t, tm, "pairs_missing"); !ok || !slices.Equal(got, []string{"Get@compaction"}) {
			t.Errorf("report.json pairs_missing %q (present %v), want [Get@compaction]", got, ok)
		}
		for i, got := range rawSeedPairs(t, tm) {
			if want := []string{"Put@flush"}; !slices.Equal(got, want) {
				t.Errorf("seed %d pairs %q, want %q", i+1, got, want)
			}
		}
		if want := "mangosim exec:   pairs TestPairs: 1 seen, 1 of 2 declared; never overlapped: Get@compaction"; pairSummaryLine(out, "TestPairs") != want {
			t.Errorf("summary line %q, want %q", pairSummaryLine(out, "TestPairs"), want)
		}
	})

	t.Run("all seen", func(t *testing.T) {
		wasm := reportWasm
		env := map[string]string{"MANGOSIM_SEEDS": "1:1"}
		rc, out, rep := runExec(t, pairsReportDir, wasm, env, "-test.run=^TestAllSeen$")
		tt := testByName(rep, "TestAllSeen")
		if rc != 0 || tt == nil || tt.Rollup != rollStablePass {
			t.Fatalf("exit %d, %+v; want exit 0 and a stable pass\n%s", rc, tt, out)
		}
		if want := []string{"Put@flush"}; !slices.Equal(tt.Pairs, want) || len(tt.PairsMissing) != 0 {
			t.Errorf("test pairs %q, pairs_missing %q; want %q and none", tt.Pairs, tt.PairsMissing, want)
		}
		tm := rawReportTest(t, env["MANGOSIM_OUT"], pairsReportDir, "TestAllSeen")
		if got, ok := rawPairField(t, tm, "pairs"); !ok || !slices.Equal(got, []string{"Put@flush"}) {
			t.Errorf("report.json pairs %q (present %v), want [Put@flush]", got, ok)
		}
		if _, ok := rawPairField(t, tm, "pairs_missing"); ok {
			t.Error("report.json pairs_missing is present, want it left out when none is missing")
		}
		if want := "mangosim exec:   pairs TestAllSeen: 1 seen, 1 of 1 declared"; pairSummaryLine(out, "TestAllSeen") != want {
			t.Errorf("summary line %q, want %q", pairSummaryLine(out, "TestAllSeen"), want)
		}
	})

	t.Run("missing only", func(t *testing.T) {
		wasm := reportWasm
		env := map[string]string{"MANGOSIM_SEEDS": "1:1"}
		rc, out, rep := runExec(t, pairsReportDir, wasm, env, "-test.run=^TestMissing$")
		tt := testByName(rep, "TestMissing")
		if rc != 0 || tt == nil || tt.Rollup != rollStablePass {
			t.Fatalf("exit %d, %+v; want exit 0 and a stable pass\n%s", rc, tt, out)
		}
		if len(tt.Pairs) != 0 || !slices.Equal(tt.PairsMissing, []string{"Get@compaction"}) {
			t.Errorf("test pairs %q, pairs_missing %q; want none seen and [Get@compaction] missing", tt.Pairs, tt.PairsMissing)
		}
		tm := rawReportTest(t, env["MANGOSIM_OUT"], pairsReportDir, "TestMissing")
		if _, ok := rawPairField(t, tm, "pairs"); ok {
			t.Error("report.json pairs is present, want it left out when no pair was reached")
		}
		if got, ok := rawPairField(t, tm, "pairs_missing"); !ok || !slices.Equal(got, []string{"Get@compaction"}) {
			t.Errorf("report.json pairs_missing %q (present %v), want [Get@compaction]", got, ok)
		}
		if want := "mangosim exec:   pairs TestMissing: 0 seen, 0 of 1 declared; never overlapped: Get@compaction"; pairSummaryLine(out, "TestMissing") != want {
			t.Errorf("summary line %q, want %q", pairSummaryLine(out, "TestMissing"), want)
		}
	})

	t.Run("no pairs", func(t *testing.T) {
		wasm := reportWasm
		env := map[string]string{"MANGOSIM_SEEDS": "1:1"}
		rc, out, rep := runExec(t, pairsReportDir, wasm, env, "-test.run=^TestNoPairs$")
		tt := testByName(rep, "TestNoPairs")
		if rc != 0 || tt == nil || tt.Rollup != rollStablePass {
			t.Fatalf("exit %d, %+v; want exit 0 and a stable pass\n%s", rc, tt, out)
		}
		if len(tt.Pairs) != 0 || len(tt.PairsMissing) != 0 {
			t.Errorf("test pairs %q, pairs_missing %q; want none of either", tt.Pairs, tt.PairsMissing)
		}
		tm := rawReportTest(t, env["MANGOSIM_OUT"], pairsReportDir, "TestNoPairs")
		for _, key := range []string{"pairs", "pairs_missing"} {
			if _, ok := rawPairField(t, tm, key); ok {
				t.Errorf("report.json %s is present, want it left out when there is no pair", key)
			}
		}
		if l := pairSummaryLine(out, "TestNoPairs"); l != "" {
			t.Errorf("summary line %q, want none", l)
		}
	})

	t.Run("no pairs, failing", func(t *testing.T) {
		// A row in the summary and no pair: the line must still be left out,
		// so a row alone does not print "0 seen, 0 of 0 declared".
		wasm := reportWasm
		env := map[string]string{"MANGOSIM_SEEDS": "1:1"}
		rc, out, rep := runExec(t, pairsReportDir, wasm, env, "-test.run=^TestNoPairsFail$")
		tt := testByName(rep, "TestNoPairsFail")
		if rc != 1 || tt == nil || tt.Rollup != rollStableFail {
			t.Fatalf("exit %d, %+v; want exit 1 and a stable fail\n%s", rc, tt, out)
		}
		if l := pairSummaryLine(out, "TestNoPairsFail"); l != "" {
			t.Errorf("summary line %q, want none", l)
		}
		tm := rawReportTest(t, env["MANGOSIM_OUT"], pairsReportDir, "TestNoPairsFail")
		for _, key := range []string{"pairs", "pairs_missing"} {
			if _, ok := rawPairField(t, tm, key); ok {
				t.Errorf("report.json %s is present, want it left out when there is no pair", key)
			}
		}
	})
}

// TestExecPairsRequire: MANGOSIM_PAIRS_REQUIRE's exit code and line: unset
// and 0 change nothing, 1 fails a missing pair and passes when none is
// missing, and any other value is refused (exit 2) naming the value.
func TestExecPairsRequire(t *testing.T) {
	wasm := buildTestWasm(t, pairsReportDir)
	rows := []struct {
		name     string
		env      map[string]string
		test     string
		wantExit int
		wantLine string // the exact stdout line, "" = none
	}{
		{"unset, a missing pair does not fail", nil, "TestMissing", 0, ""},
		{"0, a missing pair does not fail", map[string]string{"MANGOSIM_PAIRS_REQUIRE": "0"}, "TestMissing", 0, ""},
		{"1, a missing pair fails", map[string]string{"MANGOSIM_PAIRS_REQUIRE": "1"}, "TestMissing", 1,
			"mangosim exec: pairs required: TestMissing: never overlapped: Get@compaction"},
		{"1, no missing pair passes", map[string]string{"MANGOSIM_PAIRS_REQUIRE": "1"}, "TestAllSeen", 0, ""},
		{"1, no pair at all passes", map[string]string{"MANGOSIM_PAIRS_REQUIRE": "1"}, "TestNoPairs", 0, ""},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			env := map[string]string{"MANGOSIM_SEEDS": "1:1"}
			for k, v := range r.env {
				env[k] = v
			}
			rc, out, _ := runExec(t, pairsReportDir, wasm, env, "-test.run=^"+r.test+"$")
			if rc != r.wantExit {
				t.Fatalf("exit %d, want %d\n%s", rc, r.wantExit, out)
			}
			got := ""
			for _, l := range strings.Split(out, "\n") {
				if strings.HasPrefix(l, "mangosim exec: pairs required:") {
					got = l
				}
			}
			if got != r.wantLine {
				t.Errorf("pairs required line %q, want %q", got, r.wantLine)
			}
		})
	}

	t.Run("yes is refused", func(t *testing.T) {
		rc, _, stderr := execMainIn(t, pairsReportDir, wasm, map[string]string{"MANGOSIM_PAIRS_REQUIRE": "yes", "MANGOSIM_CACHE": "off"}, "-test.run=^TestNoPairs$")
		want := "mangosim exec: MANGOSIM_PAIRS_REQUIRE=\"yes\": want 1 (or 0/unset)\n"
		if rc != 2 || stderr != want {
			t.Fatalf("exit %d, stderr %q; want 2 and %q", rc, stderr, want)
		}
	})
}
