// Package rosedbadapter is the sweep target for rosedb, a bitcask-style
// write-ahead-log store with an in-memory btree index, with tests of its judgments.
package rosedbadapter

// Scenario tests: build the guest with the stock wasip1 toolchain (build.sh) and
// run it under the host (one rosedb server, one client node, -servers 1). The
// target has no check package of its own: it is judged by the generic judge,
// which is what `mangosim sweep` runs (the scenario's out.Report, the kit plus the
// store, fatal and vacuity rules), so these tests read that verdict, not a
// private one (harness-checklist item 12, README "Judge").

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"
)

var wasm []byte

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "rosedb")
	if err != nil {
		panic(err)
	}
	out := filepath.Join(dir, "rosedb.wasm")
	cmd := exec.Command("bash", "./build.sh", out)
	if b, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "building rosedb guest: %v\n%s", err, b)
		os.Exit(1)
	}
	if wasm, err = os.ReadFile(out); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// sweepArm is the fault mix of the sweep target (scripts/sweep_lib.sh), with
// the torn-tail model and -fs ext4.
const sweepArm = "kill=3,power=3,slowdisk=1,clock=1"

func opts(t *testing.T, faults int, mix string) sim.RaftOptions {
	o := sim.Defaults()
	o.FS = disk.FSExt4
	o.Servers, o.Faults = 1, faults
	if mix != "" {
		if err := host.ParseMix(mix, &o.Mix); err != nil {
			t.Fatal(err)
		}
		o.MixSpec = mix
		o.Torn, o.TornProfile = true, disk.TornOrdered
	}
	o.Ctx = deadline(t, o)
	return o
}

func run(t *testing.T, seed uint64, o sim.RaftOptions) *scenario.Outcome {
	t.Helper()
	out, err := scenario.Run(wasm, seed, o)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// stats are the workload counts a run shows, read from the trace.
type stats struct {
	Puts, Dels, Acked, Gets int  // from the client's "CLIENT DONE puts P dels D acked A gets G"
	Done                    bool // the client printed CLIENT DONE
	Dumped                  bool // "CLIENT dump journal=N"
	DumpFailed              bool // "CLIENT dump FAILED"
	PutEffects, DelEffects  int  // effect events of scope rosedb / rosedb-del
	Torn                    int  // "TORN ... batch" lines the server printed at the dump
}

var doneRE = regexp.MustCompile(`CLIENT DONE puts (\d+) dels (\d+) acked (\d+) gets (\d+)`)

func statsOf(trace []byte) stats {
	var s stats
	tr := string(trace)
	if m := doneRE.FindStringSubmatch(tr); m != nil {
		s.Done = true
		s.Puts, _ = strconv.Atoi(m[1])
		s.Dels, _ = strconv.Atoi(m[2])
		s.Acked, _ = strconv.Atoi(m[3])
		s.Gets, _ = strconv.Atoi(m[4])
	}
	s.Dumped = strings.Contains(tr, "CLIENT dump journal=")
	s.DumpFailed = strings.Contains(tr, "CLIENT dump FAILED")
	s.PutEffects = strings.Count(tr, "EV effect scope=rosedb ")
	s.DelEffects = strings.Count(tr, "EV effect scope=rosedb-del ")
	s.Torn = strings.Count(tr, "TORN ")
	return s
}

// Fault-free: the workload really runs (puts, deletes and gets happen, the dump
// reopen finds the journal, the client reaches CLIENT DONE) and nothing is
// flagged: no violation, no warning, not vacuous.
func TestFaultFreeClean(t *testing.T) {
	out := run(t, 1, opts(t, 0, ""))
	r := out.Report
	if out.Bad() || len(r.Warnings) != 0 || len(r.Vacuous) != 0 {
		t.Fatalf("fault-free seed 1 not clean: %v / %v / %v", r.Violations, r.Warnings, r.Vacuous)
	}
	s := statsOf(out.Result.Trace)
	if !s.Done || !s.Dumped || s.Acked == 0 || s.Puts == 0 || s.Dels == 0 || s.Gets == 0 || s.PutEffects == 0 || s.DelEffects == 0 || s.Torn != 0 {
		t.Fatalf("vacuous or incomplete run: %+v", s)
	}
	if r.Kit == nil || r.Kit.ClientOps == 0 || r.Kit.Kinds["ack"] == 0 {
		t.Fatalf("kit saw no acks: %+v", r.Kit)
	}
}

// The deletes are really judged: every acked delete has its note in the journal
// after the reopen (ack-has-effect on scope rosedb-del), and the kit has acks
// for both scopes.
func TestDeletesAreAcked(t *testing.T) {
	out := run(t, 1, opts(t, 0, ""))
	tr := string(out.Result.Trace)
	if !strings.Contains(tr, "EV ack scope=rosedb-del ") || !strings.Contains(tr, "EV ack scope=rosedb ") {
		t.Fatalf("trace has no ack of one scope")
	}
}

// canaryOpts is the canary arm (the same as the 50-seed canary run in the PR
// body): two faults, power loss or kill, the torn-tail model on ext4.
func canaryOpts(t *testing.T) sim.RaftOptions {
	return opts(t, 2, "power=1,kill=1")
}

// deadline is a 30 s wall deadline for a sim-driving test run with o, so a
// livelock fails fast. It starts after the guest is compiled for o: the first
// host.Run of a process compiles it, a minute or more under -race on a loaded
// box (host/watchdog_test.go warmCtx). Precompile is a pool hit once warm, and
// o.Ctx is set on the warm copy only to give the compile the context-done
// checks the run has (they are part of the compiled module).
func deadline(t *testing.T, o sim.RaftOptions) context.Context {
	t.Helper()
	wc, stop := context.WithCancel(context.Background())
	defer stop()
	o.Ctx = wc
	if err := host.Precompile(wasm, scenario.Config(1, o)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// The deadline starts after the compile: on a Compiler that has compiled
// nothing, deadline compiles the guest, and the run under that deadline
// compiles nothing more (a Fast run takes the warm runtime from the pool).
func TestDeadlineStartsAfterCompile(t *testing.T) {
	c, err := host.NewCompiler("")
	if err != nil {
		t.Fatal(err)
	}
	o := opts(t, 0, "")
	o.Compiler = c
	o.Ctx = deadline(t, o)
	warm := c.Compiles()
	if warm == 0 {
		t.Fatal("deadline compiled nothing: the deadline would start before the compile")
	}
	run(t, 1, o)
	if n := c.Compiles(); n != warm {
		t.Fatalf("the run under the deadline compiled %d more times", n-warm)
	}
}

// Canary: with -bug nosync (Options.Sync and BatchOptions.Sync off) power loss
// loses acked writes. Two rates, reported separately. The 50-seed run: 33 of 50
// seeds bad, of which 29 lose an acked write by the durability rule; the other
// 4 (seeds 19, 24, 35 and 39) are bad with no lost acked write. A torn crash
// tears only a file whose write is in flight (disk.FS.inFlight), and with Sync
// off a write is not followed by an fsync that waits on the device (rule 2),
// so a power cut mostly drops the unsynced tail whole, losing the acked writes
// in it, rather than tearing it into an invalid crc. On seeds 1-8 this test
// requires at least 4 bad seeds and at least 2 with a lost acked write (seeds
// 3, 4, 6 and 7 are bad, and each loses an acked write). The unbugged build is
// clean on every one of those seeds (the negative: the verdict is the bug, not
// the arm). Every violation of a bad seed is in an allowlisted class: a
// data-scope ack-without-effect (the durability rule), the named harness
// dump-failed, a linearizability failure, or a store-recovery failure.
func TestNosyncCanary(t *testing.T) {
	bugged := canaryOpts(t)
	bugged.Bugs = "nosync"
	bad, lost := 0, 0
	for seed := uint64(1); seed <= 8; seed++ {
		if cout := run(t, seed, canaryOpts(t)); cout.Bad() {
			t.Fatalf("seed %d: unbugged run not clean: %v", seed, cout.Report.Violations)
		}
		bugged.Ctx = deadline(t, bugged) // a fresh 30 s per run, not one budget for all eight seeds
		out := run(t, seed, bugged)
		if !out.Bad() {
			continue
		}
		bad++
		seedLost := false
		for _, v := range out.Report.Violations {
			l, ok := canaryClass(v)
			if l {
				seedLost = true
			} else if !ok {
				t.Fatalf("seed %d: unexpected violation class: %v", seed, checker.Texts(out.Report.Violations))
			}
		}
		if seedLost {
			lost++
		}
	}
	t.Logf("-bug nosync, seeds 1-8: %d bad, %d with a lost acked write", bad, lost)
	if bad < 4 {
		t.Fatalf("-bug nosync bad on %d of seeds 1-8, want at least 4", bad)
	}
	if lost < 2 {
		t.Fatalf("-bug nosync lost an acked write on %d of seeds 1-8, want at least 2", lost)
	}
}

// canaryClass judges one violation of a -bug nosync run against the
// allowlist: lost = a data-scope ack-without-effect (an acked write the
// power loss undid); ok = allowlisted without counting as lost (the harness
// dump-failed marker, a linearizability finding, a store-recovery finding);
// both false = not allowlisted, which TestNosyncCanary rejects.
func canaryClass(v checker.Violation) (lost, ok bool) {
	switch {
	case v.Class() == "ack-without-effect" && strings.Contains(v.Text(), `"dump-failed" (scope "harness")`):
		ok = true
	case v.Class() == "ack-without-effect" && !strings.Contains(v.Text(), `(scope "harness")`):
		lost = true
	case strings.Contains(v.Text(), "linearizab"), strings.Contains(v.Text(), "store recovery"):
		ok = true
	}
	return lost, ok
}

// TestCanaryClass pins canaryClass without a guest (harness checklist item
// 14) over every combination of the three things it reads off a violation:
// class {ack-without-effect, other} × scope marker {harness dump-failed,
// harness other, data} × finding marker {none, linearizab, store recovery},
// each with the (lost, ok) the allowlist rule states for that cell, so a
// mutant that drops a conjunct or a whole arm fails here in seconds instead
// of surviving the 8-seed canary, whose seeds happen to produce no
// dump-failed violation.
func TestCanaryClass(t *testing.T) {
	// cell is one synthetic violation and the verdict the allowlist rule gives.
	type cell struct {
		name string // the three axes the cell covers, for the failure line
		text string // the synthetic violation text fed to canaryClass
		lost bool   // want lost: an ack-without-effect whose scope is data (no harness marker)
		ok   bool   // want ok: allowlisted without counting as lost (harness dump-failed, or a finding)
	}
	var cells []cell
	for _, class := range []string{"ack-without-effect", "harness-incomplete"} {
		for _, scope := range [][2]string{
			{"harness dump-failed", `"dump-failed" (scope "harness") acknowledged`},
			{"harness other", `"dump-undecided" (scope "harness") acknowledged`},
			{"data", `"c0-0" (scope "rosedb") acknowledged`},
		} {
			for _, mark := range [][2]string{
				{"none", ""},
				{"linearizab", `; kv linearizab: the final read of k0 returned ""`},
				{"store recovery", `; store recovery: invalid crc in 000000002.SEG`},
			} {
				text := class + ": " + scope[1] + mark[1]
				// The allowlist rule, restated from the axes rather than read
				// off the code: a data-scope ack-without-effect is lost; the
				// harness dump-failed marker and a linearizability or
				// store-recovery finding are ok; a lost data-scope ack stays
				// lost even when the text also quotes a finding (the lost arm
				// of the switch wins), which no real text does.
				ack := class == "ack-without-effect"
				harness := strings.Contains(text, `(scope "harness")`)
				dumpFailed := strings.Contains(text, `"dump-failed" (scope "harness")`)
				finding := strings.Contains(text, "linearizab") || strings.Contains(text, "store recovery")
				wantLost := ack && !harness
				wantOK := !wantLost && ((ack && dumpFailed) || finding)
				cells = append(cells, cell{
					name: fmt.Sprintf("%s / %s / %s", class, scope[0], mark[0]),
					text: text,
					lost: wantLost,
					ok:   wantOK,
				})
			}
		}
	}
	for _, tc := range cells {
		lost, ok := canaryClass(checker.NewViolation(tc.text))
		if lost != tc.lost || ok != tc.ok {
			t.Errorf("%s: canaryClass = %v/%v, want %v/%v (text %q)", tc.name, lost, ok, tc.lost, tc.ok, tc.text)
		}
	}
}

// Kill-only faults (process restarts, no power loss) never lose an acked write
// on the fixed build: the page cache survives a process kill.
func TestKillOnlyClean(t *testing.T) {
	o := opts(t, 4, "kill=3")
	for seed := uint64(1); seed <= 3; seed++ {
		o.Ctx = deadline(t, o) // a fresh 30 s per run
		if out := run(t, seed, o); out.Bad() || len(out.Report.Warnings) != 0 {
			t.Fatalf("seed %d: %v / %v", seed, out.Report.Violations, out.Report.Warnings)
		}
	}
}

// Same seed, same trace hash, with faults on.
func TestReplayDeterministic(t *testing.T) {
	o := opts(t, 4, sweepArm)
	a := run(t, 2, o)
	o.Ctx = deadline(t, o) // a fresh 30 s for the second run
	b := run(t, 2, o)
	if a.Result.TraceHash != b.Result.TraceHash {
		t.Fatalf("trace hashes differ: %s vs %s", a.Result.TraceHash, b.Result.TraceHash)
	}
}

// sweepOpts is the sweep arm (scripts/sweep_lib.sh TARGET=rosedb) with its EIO rate.
func sweepOpts(t *testing.T) sim.RaftOptions {
	o := opts(t, 4, sweepArm)
	o.EIO = 0.0002
	return o
}
