package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/shrink"
	"go.escoza.com/mangosim/sim"
)

// A trace written by `raftsim -plan F -trace t.txt` (header args name the
// plan file; the header embeds the plan) replays byte for byte with
// `mangosim replay`, with the plan file gone. The plan carries -gogc 400, and
// that option is what makes the trace: without it the trace differs.
func TestReplayOfPlanTrace(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	// The full 20 s default scenario: short runs (-stop 8s) do not GC
	// enough for GOGC to show in the trace.
	o := sim.Defaults()
	o.GOGC = "400"
	p, err := scenario.PlanFor(3, o, scenario.GuestWithSched(false))
	if err != nil {
		t.Fatal(err)
	}
	p.Faults = p.Faults[1:] // an edited plan, not the seed's own
	if !strings.Contains(strings.Join(p.Args, " "), "-gogc 400") {
		t.Fatalf("plan args lack -gogc: %v", p.Args)
	}
	// Run it the way raftsim -plan does: options from the plan's args.
	ro := sim.Defaults()
	rfs := flag.NewFlagSet("plan", flag.ContinueOnError)
	resolve := sim.Register(rfs, &ro)
	if err := rfs.Parse(p.Args); err != nil || resolve() != nil || ro.GOGC != "400" {
		t.Fatalf("plan args %v: %v gogc=%q", p.Args, err, ro.GOGC)
	}
	ro.Plan = p
	out, err := scenario.Run(wasm, p.Seed, ro)
	if err != nil {
		t.Fatal(err)
	}
	h := host.NewHeader(wasm, p.Seed, []string{"-wasm", wasmPath, "-plan", "/nonexistent/faults.json", "-trace", "t.txt"}, ro.Model())
	h.Plan = p
	file := filepath.Join(t.TempDir(), "t.txt")
	if err := os.WriteFile(file, h.Marshal(out.Result.Trace), 0o644); err != nil {
		t.Fatal(err)
	}
	var so, se bytes.Buffer
	if rc := replayCmd([]string{"-wasm", wasmPath, file}, &so, &se); rc != 0 || !strings.Contains(so.String(), "replay: trace identical") {
		t.Fatalf("replay of a plan trace: rc=%d\n%s\n%s", rc, so.String(), se.String())
	}
	ro.GOGC = ""
	plain, err := scenario.Run(wasm, p.Seed, ro)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(plain.Result.Trace, out.Result.Trace) {
		t.Fatal("-gogc 400 did not change the trace; the test proves nothing about carrying it")
	}
	t.Logf("plan trace %s replayed identically; without -gogc it would be %s", out.Result.TraceHash, plain.Result.TraceHash)
}

func TestSplitWorkload(t *testing.T) {
	rest, w, err := splitWorkload(strings.Fields("-precheck -client-stop 8s -clients=2 -yieldlog 0.1 --client-stop=9s"))
	if err != nil || strings.Join(rest, " ") != "-precheck -yieldlog 0.1" || w != (shrink.Workload{Clients: 2, ClientStop: 9 * time.Second}) {
		t.Fatalf("%q %+v %v", rest, w, err)
	}
	for _, bad := range []string{"-clients", "-clients 0", "-client-stop soon"} {
		if _, _, err := splitWorkload(strings.Fields(bad)); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

// Q6: mangosim shrink takes -swarm only with -seed (it draws the seed's
// configuration and shrinks the resulting ordinary plan); with -plan the
// plan's args already hold the drawn flags, so -swarm is refused.
func TestShrinkSwarmWithPlanRefused(t *testing.T) {
	p, err := scenario.PlanFor(3, sim.Defaults(), scenario.GuestWithSched(false))
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "faults.json")
	if err := os.WriteFile(file, p.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	var so, se bytes.Buffer
	if rc := shrinkRun1([]string{"-plan", file, "-swarm"}, &so, &se, shrinkLimits{}, new(int)); rc != 2 || !strings.Contains(se.String(), "-swarm does not combine with -plan") {
		t.Fatalf("rc=%d stderr=%q", rc, se.String())
	}
}

// mangosim shrink -plan applies the plan's args, then the command line on top,
// with the command line parsed once: a -faultpick on the command line is
// accepted next to the plan's own pick (the old code parsed it twice and
// refused it as "already picked"). The run stops at the -swarm refusal, which
// comes right after the flags are parsed.
func TestShrinkPlanFaultpickOnCommandLine(t *testing.T) {
	p, err := scenario.PlanFor(3, sim.Defaults(), scenario.GuestWithSched(false))
	if err != nil {
		t.Fatal(err)
	}
	p.Args = append(p.Args, "-faultpick", "n1:5=eio")
	file := filepath.Join(t.TempDir(), "faults.json")
	if err := os.WriteFile(file, p.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, pick := range []string{"n2:7=eio", "n3:1=ok"} {
		var so, se bytes.Buffer
		if rc := shrinkRun1([]string{"-plan", file, "-faultpick", pick, "-swarm"}, &so, &se, shrinkLimits{}, new(int)); rc != 2 || !strings.Contains(se.String(), "-swarm does not combine with -plan") {
			t.Fatalf("-faultpick %s: rc=%d stderr=%q, want the -swarm refusal after a clean parse", pick, rc, se.String())
		}
	}
	// The same op in the plan and on the command line stays an error.
	var so, se bytes.Buffer
	if rc := shrinkRun1([]string{"-plan", file, "-faultpick", "n1:5=ok", "-swarm"}, &so, &se, shrinkLimits{}, new(int)); rc != 2 || !strings.Contains(se.String(), "already picked") {
		t.Fatalf("same op: rc=%d stderr=%q, want \"already picked\"", rc, se.String())
	}
}

// mangosim shrink -plan: where the plan's args and the command line set the same
// option, the command line wins. The plan carries -gogc 400; the command line
// says -gogc 200 and the written plan must hold 200. A control run with no
// command-line -gogc keeps the plan's 400, so the 200 comes from the command
// line and not from a default.
func TestShrinkPlanCommandLineBeatsPlanArgs(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	base := sim.Defaults()
	base.Swarm, base.Bugs, base.GOGC = true, "nosync", "400"
	base.RestartOnExit = true // not a command-line option here: the plan's args and Plan.Supervisor carry it
	start, err := scenario.PlanFor(2, base, scenario.GuestOf(wasm))
	if err != nil {
		t.Fatal(err)
	}
	if got := planOptions(t, start).GOGC; got != "400" {
		t.Fatalf("plan args %v: gogc=%q, want 400", start.Args, got)
	}
	if !planOptions(t, start).RestartOnExit || start.Supervisor == nil {
		t.Fatalf("plan args %v, supervisor %+v: want -restart-on-exit and the policy", start.Args, start.Supervisor)
	}
	dir := t.TempDir()
	in := filepath.Join(dir, "faults.json")
	if err := os.WriteFile(in, start.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		extra []string
		want  string
	}{
		{"plan only", nil, "400"},
		{"command line", []string{"-gogc", "200"}, "200"},
	} {
		out := filepath.Join(dir, strings.ReplaceAll(c.name, " ", "-")+".json")
		args := append([]string{"-wasm", wasmPath, "-plan", in, "-budget", "4", "-q", "-unrandomise=false", "-o", out}, c.extra...)
		var so, se bytes.Buffer
		if rc := shrinkRun1(args, &so, &se, shrinkLimits{}, new(int)); rc != 0 {
			t.Fatalf("%s: rc=%d\n%s\n%s", c.name, rc, so.String(), se.String())
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		p, _, err := host.ParsePlan(b)
		if err != nil {
			t.Fatal(err)
		}
		if got := planOptions(t, p).GOGC; got != c.want {
			t.Errorf("%s: written plan has -gogc %q, want %q (args %v)", c.name, got, c.want, p.Args)
		}
		if !planOptions(t, p).RestartOnExit || p.Supervisor == nil {
			t.Errorf("%s: the shrink dropped the supervisor policy (args %v, supervisor %+v)", c.name, p.Args, p.Supervisor)
		}
	}
}

// raftSummary matches mangosim shrink's summary line: its shrinking run
// count and whatever follows the kept class.
var raftSummary = regexp.MustCompile(`(?m)^shrunk \d+ -> \d+ fault\(s\) in \d+ runs \((\d+) shrinking \+ 1 replay check\), wall \S+, keeping "[^"]*"(.*)$`)

// A raft shrink cut short by -budget says so on its summary line; one that
// finished does not. The finished run's shrinking count S is the boundary:
// -budget S+1 finishes (the replay check is one of the budget), S is cut;
// -budget 60, well above, is the unlimited run.
func TestShrinkRaftBudgetNote(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	base := sim.Defaults()
	base.Swarm, base.Bugs = true, "nosync"
	start, err := scenario.PlanFor(2, base, scenario.GuestOf(wasm))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	in := filepath.Join(dir, "faults.json")
	if err := os.WriteFile(in, start.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(budget int) (int, string) {
		t.Helper()
		var so, se bytes.Buffer
		args := []string{"-wasm", wasmPath, "-plan", in, "-budget", strconv.Itoa(budget), "-q", "-unrandomise=false", "-merge=false", "-o", filepath.Join(dir, "shrunk.json")}
		rc := shrinkRun1(args, &so, &se, shrinkLimits{}, new(int))
		m := raftSummary.FindStringSubmatch(so.String())
		if rc != 0 || m == nil {
			t.Fatalf("-budget %d: rc=%d, no summary line\n%s\n%s", budget, rc, so.String(), se.String())
		}
		n, _ := strconv.Atoi(m[1])
		return n, m[2]
	}
	const note = " (budget reached: may not be minimal; raise -budget)"
	full, tail := run(60)
	if tail != "" || full+1 >= 60 {
		t.Fatalf("-budget 60: %d shrinking runs, tail %q: want a finished shrink, no note", full, tail)
	}
	for _, r := range []struct {
		budget int
		note   bool
	}{{full, true}, {full + 1, false}} {
		if _, tail := run(r.budget); (tail == note) != r.note || tail != "" && tail != note {
			t.Errorf("-budget %d (finished in %d shrinking runs): summary tail %q, want note %v", r.budget, full, tail, r.note)
		}
	}
}
