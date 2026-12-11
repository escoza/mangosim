package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestExecReportMDPipeInPath: a trace path holding a `|` (a MANGOSIM_OUT
// directory whose name has one) must not split the report.md row past its
// six columns. The replay and view cells escape the pipe the way the reason
// cell does, so a GFM renderer keeps the row whole and the view column does
// not show the tail of the replay command.
func TestExecReportMDPipeInPath(t *testing.T) {
	trace := "/out/u/a|b/exec/p/T/1/trace.txt"
	r := execRecord{Seed: 1, Class: clsFail, Trace: trace, Replay: "mangosim replay " + shellQuote(trace), view: "mangosim view " + shellQuotePath(trace)}
	rep := &execReport{Package: "p", Dir: "/d", GuestSHA256: "0123456789abcdef", MountSHA256: "0123456789abcdef",
		Host: "h", Seeds: "1:1", Faults: "none", Timeout: "1m0s", Net: "simnet", StdSets: "none", Sched: "none", Compat: "none",
		Tests: []execTest{rollTest("T", []execRecord{r})}}
	out := t.TempDir()
	if err := writeExecReport(out, rep); err != nil {
		t.Fatal(err)
	}
	md, _ := os.ReadFile(filepath.Join(out, "report.md"))
	for _, l := range strings.Split(string(md), "\n") {
		if !strings.HasPrefix(l, "| T |") {
			continue
		}
		cells := strings.Split(strings.ReplaceAll(l, `\|`, "\x00"), "|")
		cells = cells[1 : len(cells)-1]
		if len(cells) != 6 {
			t.Fatalf("row has %d cells, want 6; view cell renders as %q, want %q", len(cells), strings.TrimSpace(cells[5]), rep.Tests[0].View)
		}
		return
	}
	t.Fatalf("no row for T:\n%s", md)
}

// TestExecReportMDPipeCells: the replay and view cells round-trip the whole
// command for a path with no pipe (the control: the cells do not move), one
// pipe, two pipes, and a pipe next to a single quote. Each cell is compared
// whole after the table's `\|` escape is undone.
func TestExecReportMDPipeCells(t *testing.T) {
	cases := []struct {
		name  string
		trace string
	}{
		{"no pipe", "/out/u/ab/exec/p/T/1/trace.txt"},
		{"one pipe", "/out/u/a|b/exec/p/T/1/trace.txt"},
		{"two pipes", "/out/u/a|b|c/exec/p/T/1/trace.txt"},
		{"pipe next to a quote", "/out/u/a|'b/exec/p/T/1/trace.txt"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := execRecord{Seed: 1, Class: clsFail, Trace: c.trace, Replay: "mangosim replay " + shellQuote(c.trace), view: "mangosim view " + shellQuotePath(c.trace)}
			rep := pipeReport(rollTest("T", []execRecord{r}))
			out := t.TempDir()
			if err := writeExecReport(out, rep); err != nil {
				t.Fatalf("writeExecReport: %v", err)
			}
			md, err := os.ReadFile(filepath.Join(out, "report.md"))
			if err != nil {
				t.Fatal(err)
			}
			cells := mdRow(t, string(md), "T")
			if len(cells) != 6 {
				t.Fatalf("row has %d cells, want 6", len(cells))
			}
			if got, want := cells[4], rep.Tests[0].Replay; got != want {
				t.Errorf("replay cell %q, want %q", got, want)
			}
			if got, want := cells[5], rep.Tests[0].View; got != want {
				t.Errorf("view cell %q, want %q", got, want)
			}
		})
	}
}

// pipeReport is an execReport whose header writeExecReport can print.
func pipeReport(tests ...execTest) *execReport {
	return &execReport{Package: "p", Dir: "/d", GuestSHA256: "0123456789abcdef", MountSHA256: "0123456789abcdef",
		Host: "h", Seeds: "1:1", Faults: "none", Timeout: "1m0s", Net: "simnet", StdSets: "none", Sched: "none", Compat: "none", Tests: tests}
}

// mdRow returns the six cells of md's row for name: the `\|` escape undone to
// `|`, the table's padding spaces trimmed.
func mdRow(t *testing.T, md, name string) []string {
	t.Helper()
	for _, l := range strings.Split(md, "\n") {
		if !strings.HasPrefix(l, "| "+name+" |") {
			continue
		}
		cells := strings.Split(strings.ReplaceAll(l, `\|`, "\x00"), "|")
		cells = cells[1 : len(cells)-1]
		for i := range cells {
			cells[i] = strings.TrimSpace(strings.ReplaceAll(cells[i], "\x00", "|"))
		}
		return cells
	}
	t.Fatalf("no row for %s:\n%s", name, md)
	return nil
}
