package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

// TestExecViewLine: printExecSummary and writeExecReport print a view
// command under each replay command, naming the same trace path. The rows
// cover a failing test, a test with no trace, a fault-fail with its plan
// lines, a path that needs quoting, two failing tests, a failing seed after
// a passing one that has a trace, and the report.md table.
func TestExecViewLine(t *testing.T) {
	const (
		replayPrefix = "mangosim exec:     replay: "
		viewPrefix   = "mangosim exec:     view:   "
		viewCmd      = "mangosim view "
		replayCmd    = "mangosim replay "
	)

	// rec is one record with a trace, its replay and its view command.
	rec := func(seed uint64, class, trace string) execRecord {
		r := execRecord{Seed: seed, Class: class, Trace: trace}
		if trace != "" {
			r.Replay = replayCmd + shellQuotePath(trace)
			r.view = viewCmd + shellQuotePath(trace)
		}
		return r
	}
	// report is an execReport whose header writeExecReport can print.
	report := func(tests ...execTest) *execReport {
		return &execReport{Package: "p", Dir: "/d", GuestSHA256: "0123456789abcdef", MountSHA256: "0123456789abcdef",
			Host: "h", Seeds: "1:1", Faults: "none", Timeout: "1m0s", Net: "simnet", StdSets: "none", Sched: "none", Compat: "none", Tests: tests}
	}
	summary := func(t *testing.T, rep *execReport) string {
		t.Helper()
		var b bytes.Buffer
		printExecSummary(&b, rep, &execOpts{})
		return b.String()
	}
	// withPrefix returns the lines of s that start with prefix, prefix cut.
	withPrefix := func(s, prefix string) []string {
		var out []string
		for _, l := range strings.Split(strings.TrimSuffix(s, "\n"), "\n") {
			if strings.HasPrefix(l, prefix) {
				out = append(out, strings.TrimPrefix(l, prefix))
			}
		}
		return out
	}
	// viewArg is the trace path text a summary view line names.
	viewArg := func(line string) string {
		return strings.TrimPrefix(strings.TrimPrefix(line, viewPrefix), viewCmd)
	}
	replayArg := func(line string) string {
		return strings.TrimPrefix(strings.TrimPrefix(line, replayPrefix), replayCmd)
	}

	t.Run("a failing test: view directly after replay, same path", func(t *testing.T) {
		trace := "/out/exec/T/1/trace.txt"
		s := summary(t, report(rollTest("T", []execRecord{rec(1, clsFail, trace)})))
		lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
		ri := -1
		for i, l := range lines {
			if strings.HasPrefix(l, replayPrefix) {
				ri = i
				break
			}
		}
		if ri < 0 {
			t.Fatalf("no replay line in:\n%s", s)
		}
		if ri+1 >= len(lines) || !strings.HasPrefix(lines[ri+1], viewPrefix) {
			t.Fatalf("no view line directly after the replay line:\n%s", s)
		}
		if got, want := viewArg(lines[ri+1]), replayArg(lines[ri]); got != want || got == "" {
			t.Errorf("view path %q, want the replay path %q", got, want)
		}
	})

	t.Run("no replay: no view line, empty report.md cell", func(t *testing.T) {
		rep := report(rollTest("T", []execRecord{{Seed: 1, Class: clsPass}}))
		s := summary(t, rep)
		if strings.Contains(s, "view:") {
			t.Errorf("summary has a view line without a replay:\n%s", s)
		}
		out := t.TempDir()
		if err := writeExecReport(out, rep); err != nil {
			t.Fatalf("writeExecReport: %v", err)
		}
		md, err := os.ReadFile(filepath.Join(out, "report.md"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(md), "| T | stable-pass |  |  |  |  |") {
			t.Errorf("report.md row does not end with an empty replay and view cell:\n%s", md)
		}
		if strings.Contains(string(md), "mangosim view ") {
			t.Errorf("report.md has a view command for a test with no replay:\n%s", md)
		}
	})

	t.Run("fault-fail: replay, view, seed plan, plan replay", func(t *testing.T) {
		trace := "/out/exec/T/2/trace.txt"
		r := rec(2, clsFaultFail, trace)
		r.Reason = "fails under faults"
		r.FaultPlan = "/out/exec/T/2/faults.json"
		r.PlanReplay = "cd /out && MANGOSIM_PLAN=/out/exec/T/2/faults.json mangosim exec x.wasm"
		r.FaultKinds = "1 net-drop"
		r.FaultsInjected = 1
		s := summary(t, report(rollTest("T", []execRecord{r})))
		lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
		index := func(prefix string) int {
			for i, l := range lines {
				if strings.HasPrefix(l, prefix) {
					return i
				}
			}
			return -1
		}
		ri := index(replayPrefix)
		vi := index(viewPrefix)
		si := index("mangosim exec:     seed 2 fault plan ")
		pi := index("mangosim exec:     plan replay: ")
		if ri < 0 || vi < 0 || si < 0 || pi < 0 {
			t.Fatalf("missing line: replay=%d view=%d seed=%d plan=%d:\n%s", ri, vi, si, pi, s)
		}
		if vi != ri+1 || si <= vi || pi <= si {
			t.Errorf("order replay(%d), view(%d), seed(%d), plan(%d), want view right after replay and before the plan lines:\n%s", ri, vi, si, pi, s)
		}
		if n := len(withPrefix(s, viewPrefix)); n != 1 {
			t.Errorf("%d view lines, want 1:\n%s", n, s)
		}
	})

	t.Run("quoted path: view path equals replay path", func(t *testing.T) {
		// Drive writeExecTrace, not a hand-built record: this row is the one
		// that pins the view command's construction from the trace path.
		out := filepath.Join(t.TempDir(), "my dir", "it's")
		o := &execOpts{out: out, timeout: time.Minute, vlimit: time.Hour, faults: "none"}
		rep := &execReport{Dir: "/d", GuestSHA256: "0123456789abcdef", MountSHA256: "0123456789abcdef"}
		var r execRecord
		if err := writeExecTrace(o, rep, "/d/test.wasm", "T", 1, nil, nil, &host.Result{}, &r); err != nil {
			t.Fatalf("writeExecTrace: %v", err)
		}
		trace := filepath.Join(out, "T", "1", "trace.txt")
		if !strings.Contains(trace, " ") || !strings.Contains(trace, "'") {
			t.Fatalf("trace path %q lacks the blank and the quote this row needs", trace)
		}
		s := summary(t, report(rollTest("T", []execRecord{r})))
		views := withPrefix(s, viewPrefix)
		replays := withPrefix(s, replayPrefix)
		if len(views) != 1 || len(replays) != 1 {
			t.Fatalf("view lines %d, replay lines %d:\n%s", len(views), len(replays), s)
		}
		got := viewArg(views[0])
		if want := replayArg(replays[0]); got != want {
			t.Errorf("view path %q, want the replay path %q", got, want)
		}
		if got == trace {
			t.Errorf("view path %q is not quoted", got)
		}
	})

	t.Run("two failing tests: each view names its own trace", func(t *testing.T) {
		t1, t2 := "/out/exec/A/1/trace.txt", "/out/exec/B/1/trace.txt"
		s := summary(t, report(
			rollTest("A", []execRecord{rec(1, clsFail, t1)}),
			rollTest("B", []execRecord{rec(1, clsFail, t2)}),
		))
		views := withPrefix(s, viewPrefix)
		if len(views) != 2 {
			t.Fatalf("%d view lines, want 2:\n%s", len(views), s)
		}
		for i, want := range []string{t1, t2} {
			if got := viewArg(views[i]); got != want {
				t.Errorf("view line %d names %q, want %q", i, got, want)
			}
		}
	})

	t.Run("pass seed with a trace, then a failing seed: view names the failing seed", func(t *testing.T) {
		t1, t2 := "/out/exec/T/1/trace.txt", "/out/exec/T/2/trace.txt"
		s := summary(t, report(rollTest("T", []execRecord{rec(1, clsPass, t1), rec(2, clsFail, t2)})))
		views := withPrefix(s, viewPrefix)
		if len(views) != 1 {
			t.Fatalf("%d view lines, want 1:\n%s", len(views), s)
		}
		if got := viewArg(views[0]); got != t2 {
			t.Errorf("view line names %q, want the failing seed's trace %q", got, t2)
		}
	})

	t.Run("report.md: a view cell per row, one command per replay", func(t *testing.T) {
		t1, t2 := "/out/exec/A/1/trace.txt", "/out/exec/C/2/trace.txt"
		c := rec(2, clsFaultFail, t2)
		c.FaultPlan, c.PlanReplay = "/out/exec/C/2/faults.json", "mangosim exec x.wasm"
		rep := report(
			rollTest("A", []execRecord{rec(1, clsFail, t1)}),
			rollTest("B", []execRecord{{Seed: 1, Class: clsPass}}),
			rollTest("C", []execRecord{c}),
		)
		out := t.TempDir()
		if err := writeExecReport(out, rep); err != nil {
			t.Fatalf("writeExecReport: %v", err)
		}
		md, err := os.ReadFile(filepath.Join(out, "report.md"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(md), "| test | class | failing seeds | reason | replay | view |\n|---|---|---|---|---|---|\n") {
			t.Errorf("report.md header or separator is not the view table's:\n%s", md)
		}
		var rows [][]string
		for _, line := range strings.Split(string(md), "\n") {
			if !strings.HasPrefix(line, "|") {
				continue
			}
			line = strings.Trim(line, "|")
			cells := strings.Split(line, "|")
			for i := range cells {
				cells[i] = strings.TrimSpace(cells[i])
			}
			rows = append(rows, cells)
		}
		withReplay := 0
		for _, cells := range rows {
			if len(cells) != 6 || cells[0] == "test" || cells[0] == "---" {
				continue
			}
			replay, view := cells[4], cells[5]
			if replay == "" {
				if view != "" {
					t.Errorf("row %q has view %q without a replay", cells[0], view)
				}
				continue
			}
			withReplay++
			if want := viewCmd + strings.TrimPrefix(replay, replayCmd); view != want {
				t.Errorf("row %q view %q, want %q", cells[0], view, want)
			}
		}
		if withReplay != 2 {
			t.Errorf("%d rows with a replay, want 2:\n%s", withReplay, md)
		}
		if n := strings.Count(string(md), viewCmd); n != withReplay {
			t.Errorf("%d view commands in report.md, want one per replay (%d):\n%s", n, withReplay, md)
		}
	})
}
