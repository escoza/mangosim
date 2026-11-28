package checker

// Corpus tests: the checker's one-line summary and client-op count against real recorded runs
// (testdata/corpus, see its README; recorded once, never in CI). No sim runs here. The corpus keeps
// the summary line, not the trace, so Check itself is not re-run; what is checked is the contract the
// sweep readers rely on: Summary() reproduces the recorded line from its parts (kit_events and kit_ops
// included), and the client-op count the vacuity guard uses is what the readers print as ops/opsmin. That
// count is computed by Report.countClientOps, the method Check itself calls, on a Report rebuilt from the
// recorded summary (history ops carrying the recorded outcomes, the kit report): not by a copy of its rule.
// A record with an error and no summary (an errored run: the guest never ran a workload) has no checker
// summary to test; it is listed in the corpus, and TestCorpusErroredRunHasNoSummary says so.

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/anishathalye/porcupine"
)

type corpusRun struct {
	name    string
	expect  map[string]string // EXPECT key -> value (first line per key)
	summary string            // the recorded checker summary ("" for an errored run)
	errText string            // the record's error (an errored run has no checker summary)
}

// corpusRuns returns the mangosim-kind runs of the corpus (natsim runs have no checker summary).
func corpusRuns(t *testing.T) []corpusRun {
	t.Helper()
	root := filepath.Join("..", "testdata", "corpus")
	dirs, err := filepath.Glob(filepath.Join(root, "*", "*"))
	if err != nil {
		t.Fatal(err)
	}
	var runs []corpusRun
	for _, d := range dirs {
		raw, err := os.ReadFile(filepath.Join(d, "EXPECT"))
		if err != nil {
			continue // not a run dir
		}
		sums, _ := filepath.Glob(filepath.Join(d, "chunks", "0", "out", "raft", "*", "*", "summary.jsonl"))
		if len(sums) == 0 {
			continue // a natsim run
		}
		if len(sums) != 1 {
			t.Fatalf("%s: %d summary.jsonl files, want 1", d, len(sums))
		}
		data, err := os.ReadFile(sums[0])
		if err != nil {
			t.Fatal(err)
		}
		var rec struct {
			Summary string `json:"summary"`
			Error   string `json:"error"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(string(data))), &rec); err != nil {
			t.Fatalf("%s: %v", d, err)
		}
		r := corpusRun{name: filepath.ToSlash(strings.TrimPrefix(d, root+string(filepath.Separator))), expect: map[string]string{}, summary: rec.Summary, errText: rec.Error}
		for _, l := range strings.Split(string(raw), "\n") {
			if l == "" || strings.HasPrefix(l, "#") {
				continue
			}
			k, v, _ := strings.Cut(l, " ")
			if _, dup := r.expect[k]; !dup {
				r.expect[k] = v
			}
		}
		runs = append(runs, r)
	}
	if len(runs) < 8 {
		t.Fatalf("only %d mangosim corpus runs, want >= 8 (corpus moved or EXPECT missing?)", len(runs))
	}
	return runs
}

var reKV = regexp.MustCompile(`\b([a-z_]+)=(\d+)\b`)

// reportFromSummary rebuilds a Report whose Summary() should print exactly the recorded line.
func reportFromSummary(t *testing.T, s string) (rep *Report, k *KitReport) {
	t.Helper()
	head, tail, hasViol := strings.Cut(s, " VIOLATIONS=")
	kv := map[string]int{}
	for _, m := range reKV.FindAllStringSubmatch(head, -1) {
		n, _ := strconv.Atoi(m[2])
		kv[m[1]] = n
	}
	addViolations := func() {
		if hasViol {
			nStr, list, _ := strings.Cut(tail, ": ")
			n, err := strconv.Atoi(nStr)
			if err != nil {
				t.Fatalf("bad VIOLATIONS= in %s", s)
			}
			parts := strings.Split(list, " | ")
			if len(parts) != min(n, 3) {
				t.Fatalf("VIOLATIONS=%d lists %d, want %d: %s", n, len(parts), min(n, 3), s)
			}
			for _, p := range parts {
				rep.Violations = append(rep.Violations, NewViolation(p))
			}
			for len(rep.Violations) < n {
				rep.Violations = append(rep.Violations, NewViolation("(not in the summary)"))
			}
		}
	}
	if _, raft := kv["ok_w"]; !raft {
		// The kit-only shape (KitOnly): ops=0 kit_events=N kit_ops=M, no raft counter.
		for _, k := range []string{"ops", "kit_events", "kit_ops"} {
			if _, ok := kv[k]; !ok {
				t.Fatalf("kit-only summary has no %s=: %s", k, s)
			}
		}
		if kv["ops"] != 0 || strings.Contains(head, "lin=") {
			t.Fatalf("kit-only summary has raft fields: %s", s)
		}
		k = &KitReport{Events: kv["kit_events"], ClientOps: kv["kit_ops"], FirstOp: 1}
		rep = &Report{Kit: k, Linearizable: porcupine.Ok}
		rep.countClientOps(k)
		addViolations()
		return rep, k
	}
	for _, k := range []string{"ops", "ok_w", "ok_r", "info", "fail", "terms", "max_index", "dumps"} {
		if _, ok := kv[k]; !ok {
			t.Fatalf("summary has no %s=: %s", k, s)
		}
	}
	if !strings.Contains(head, " lin=Ok") {
		t.Fatalf("corpus summary is not lin=Ok (the rebuild below only knows Ok): %s", s)
	}
	rep = &Report{
		Ops: kv["ops"], OKWrites: kv["ok_w"], OKReads: kv["ok_r"], Info: kv["info"], Fail: kv["fail"],
		Leaders: map[uint64]string{}, MaxIndex: uint64(kv["max_index"]), Dumps: kv["dumps"],
		Linearizable: porcupine.Ok, RaftLines: true,
	}
	for i := 0; i < kv["terms"]; i++ {
		rep.Leaders[uint64(i+1)] = "n1.0"
	}
	if strings.Contains(head, "lin_unknown=") {
		t.Fatalf("corpus summary has lin_unknown (not rebuilt): %s", s)
	}
	// The history: one op per recorded outcome (ok_w and ok_r ok, fail, info), and the rest of ops pending.
	if n := kv["ok_w"] + kv["ok_r"] + kv["info"] + kv["fail"]; n > kv["ops"] {
		t.Fatalf("summary has %d outcomes for %d ops: %s", n, kv["ops"], s)
	}
	for _, o := range []struct {
		status string
		n      int
	}{{"ok", kv["ok_w"] + kv["ok_r"]}, {"fail", kv["fail"]}, {"info", kv["info"]}, {"", kv["ops"] - kv["ok_w"] - kv["ok_r"] - kv["info"] - kv["fail"]}} {
		for i := 0; i < o.n; i++ {
			rep.History = append(rep.History, Op{ID: len(rep.History), Call: int64(len(rep.History) + 1), Status: o.status})
		}
	}
	// What CheckKit returns for a run with no kit events: no client ops, FirstOp = none.
	k = &KitReport{FirstOp: math.MaxInt64}
	if ev, ok := kv["kit_events"]; ok {
		k = &KitReport{Events: ev, ClientOps: kv["kit_ops"], FirstOp: 1}
		rep.Kit = k
	}
	rep.countClientOps(k)
	addViolations()
	return rep, k
}

func TestCorpusSummaryRoundTrip(t *testing.T) {
	for _, r := range corpusRuns(t) {
		if r.errText != "" {
			continue
		}
		t.Run(r.name, func(t *testing.T) {
			rep, _ := reportFromSummary(t, r.summary)
			if got := rep.Summary(); got != r.summary {
				t.Errorf("Summary() = %q\nrecorded      %q", got, r.summary)
			}
		})
	}
}

func TestCorpusClientOps(t *testing.T) {
	sawKit := false
	for _, r := range corpusRuns(t) {
		if r.errText != "" {
			continue
		}
		t.Run(r.name, func(t *testing.T) {
			rep, _ := reportFromSummary(t, r.summary)
			ops := rep.ClientOps // set by Report.countClientOps, the method Check calls
			want, err := strconv.Atoi(r.expect["client_ops"])
			if err != nil || want <= 0 {
				t.Fatalf("EXPECT client_ops %q: want a positive number", r.expect["client_ops"])
			}
			if ops != want {
				t.Errorf("client ops from the summary = %d, EXPECT %d", ops, want)
			}
			// The vacuity guard on that count: a real run is not vacuous, and the same run with 0 ops is.
			if v := vacuousReasons(nil, ops, 0); len(v) != 0 {
				t.Errorf("vacuousReasons(ops=%d) = %v, want none", ops, v)
			}
			if v := vacuousReasons(nil, 0, 0); len(v) != 1 || v[0] != VacuousNoOps {
				t.Errorf("vacuousReasons(ops=0) = %v, want [VacuousNoOps]", v)
			}
			if rep.Kit != nil {
				sawKit = true
				// A kit-shaped run (nutsdb) has no raft history ops: only kit_ops keeps it non-vacuous.
				if rep.Ops != 0 || rep.Kit.ClientOps != want {
					t.Errorf("kit run: Ops=%d Kit.ClientOps=%d, want 0 and %d", rep.Ops, rep.Kit.ClientOps, want)
				}
			} else if rep.Ops != want {
				t.Errorf("raft run: Ops=%d, want %d", rep.Ops, want)
			}
			// The verdict EXPECT names agrees with the violation count in the summary.
			switch r.expect["verdict"] {
			case "clean":
				if len(rep.Violations) != 0 || !rep.OK() {
					t.Errorf("clean run has violations: %v", Texts(rep.Violations))
				}
			case "violating":
				n, _ := strconv.Atoi(r.expect["violations"])
				if n == 0 || len(rep.Violations) != n || rep.OK() {
					t.Errorf("violating run: %d violations, EXPECT %d", len(rep.Violations), n)
				}
			default:
				t.Errorf("EXPECT verdict %q: want clean or violating", r.expect["verdict"])
			}
		})
	}
	if !sawKit {
		t.Error("no kit-shaped run (kit_events/kit_ops) in the corpus: the kit_ops count is unguarded")
	}
}

// An errored run (nutsdb/vacuous-s1: the guest was given a flag it does not define and ran no workload) keeps
// an error in its record and no checker summary. The record's error is what vacuousReasons says for a run
// with no client op, and Report.countClientOps gives 0 for the empty run.
func TestCorpusErroredRunHasNoSummary(t *testing.T) {
	saw := false
	for _, r := range corpusRuns(t) {
		if r.errText == "" {
			if r.expect["verdict"] == "errored" {
				t.Errorf("%s: EXPECT says errored, the record has no error", r.name)
			}
			continue
		}
		saw = true
		t.Run(r.name, func(t *testing.T) {
			if r.expect["verdict"] != "errored" || r.summary != "" {
				t.Errorf("EXPECT verdict %q, summary %q: an errored run has verdict errored and no summary", r.expect["verdict"], r.summary)
			}
			rep := &Report{}
			first := rep.countClientOps(&KitReport{FirstOp: math.MaxInt64})
			if rep.ClientOps != 0 || first != math.MaxInt64 {
				t.Fatalf("countClientOps(empty run) = %d, %d", rep.ClientOps, first)
			}
			v := vacuousReasons(nil, rep.ClientOps, first)
			if len(v) != 1 || v[0] != VacuousNoOps {
				t.Fatalf("vacuousReasons(empty run) = %v, want [VacuousNoOps]", v)
			}
			if !strings.HasPrefix(r.errText, VacuousNoOps) {
				t.Errorf("recorded error %q does not start with VacuousNoOps", r.errText)
			}
			if !strings.Contains(r.errText, "exited 2 at 0s, before the first client op") {
				t.Errorf("recorded error has no usage-exit reason: %q", r.errText)
			}
		})
	}
	if !saw {
		t.Error("no errored run in the corpus: the vacuous path is unguarded")
	}
}
