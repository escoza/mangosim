package memberlist

// Scenario tests: build the guest with `mangosim build` (it applies the compat
// overlay for go-sockaddr) and run it under raftguest/scenario, the way
// `mangosim sweep` does: 5 memberlist servers plus the scenario's idle client
// node, seeded faults.

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets/memberlist/check"
)

var wasm []byte

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "memberlist")
	if err != nil {
		panic(err)
	}
	out := filepath.Join(dir, "memberlist.wasm")
	cmd := exec.Command("bash", "../../adapters/memberlist/build.sh", out)
	if b, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "building memberlist guest: %v\n%s", err, b)
		os.Exit(1)
	}
	if wasm, err = os.ReadFile(out); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// opts is the sweep's scenario: 5 servers, a 60 s run, faults from mix
// (sweepMix, target.go).
func opts(t *testing.T, faults int, mix, bug string) sim.RaftOptions {
	t.Helper()
	o := sim.Defaults()
	o.Servers, o.Faults, o.StopAt, o.Bugs = 5, faults, 60*time.Second, bug
	if mix != "" {
		if err := host.ParseMix(mix, &o.Mix); err != nil {
			t.Fatal(err)
		}
		o.MixSpec = mix
	}
	return o
}

// warm compiles the guest for o before a deadline starts: the first host.Run
// of a process compiles it, a minute or more under -race on a loaded box
// (host/watchdog_test.go warmCtx). Precompile is a pool hit once warm; o.Ctx is
// set on the warm copy only to give the compile the context-done checks the run
// has (they are part of the compiled module).
func warm(t *testing.T, o sim.RaftOptions) {
	t.Helper()
	wc, stop := context.WithCancel(context.Background())
	defer stop()
	o.Ctx = wc
	if err := host.Precompile(wasm, scenario.Config(1, o)); err != nil {
		t.Fatal(err)
	}
}

func run(t *testing.T, seed uint64, o sim.RaftOptions) (*scenario.Outcome, *check.Report) {
	t.Helper()
	warm(t, o)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	o.Ctx = ctx
	out, err := scenario.Run(wasm, seed, o)
	if err != nil {
		t.Fatal(err)
	}
	return out, check.Check(out.Result.Trace, check.Config{Servers: o.Servers})
}

// Fault-free: every server joins, the leaver leaves, the rest converge on the
// four live servers, and nothing is flagged or inconclusive.
func TestFaultFreeClean(t *testing.T) {
	for seed := uint64(1); seed <= 3; seed++ {
		_, r := run(t, seed, opts(t, 0, "", ""))
		t.Logf("seed %d: %s", seed, r.Summary())
		if !r.OK() || len(r.Warnings) != 0 {
			t.Fatalf("fault-free seed %d not clean: %s\n%v\n%v", seed, r.Summary(), r.Violations, r.Warnings)
		}
		if s := r.Stats; s.Ops() == 0 || s.Live != 4 || s.Leavers != 1 || s.Members == 0 {
			t.Fatalf("seed %d: vacuous or unexpected shape: %s", seed, r.Summary())
		}
	}
}

// The same seed gives a byte-identical trace (H1 for the guest), and another
// seed a different one.
func TestDeterministic(t *testing.T) {
	o := opts(t, 4, sweepMix, "")
	a, _ := run(t, 7, o)
	b, _ := run(t, 7, o)
	if a.Result.TraceHash != b.Result.TraceHash {
		t.Fatalf("seed 7 twice: %s vs %s", a.Result.TraceHash, b.Result.TraceHash)
	}
	if c, _ := run(t, 8, o); c.Result.TraceHash == a.Result.TraceHash {
		t.Fatal("seeds 7 and 8 gave the same trace")
	}
}

// The canary: -bug nosuspect (no suspicion period, no indirect or TCP
// probes) declares reachable nodes dead on a single lost datagram; the
// false-death rule must flag it on fault-free seeds, where the unbugged guest
// is clean (TestFaultFreeClean).
func TestNoSuspectCaught(t *testing.T) {
	for seed := uint64(1); seed <= 3; seed++ {
		_, r := run(t, seed, opts(t, 0, "", "nosuspect"))
		t.Logf("seed %d: %s", seed, r.Summary())
		if !hasClass(r, "false-death") {
			t.Fatalf("seed %d: -bug nosuspect not caught: %s", seed, r.Summary())
		}
	}
}

// An unknown -bug exits 2 before memberlist starts (R3), and the checker
// reads such a run as vacuous, never clean.
func TestUnknownBugVacuous(t *testing.T) {
	_, r := run(t, 1, opts(t, 0, "", "nosuch"))
	if r.OK() || !hasClass(r, "vacuous run") {
		t.Fatalf("unknown -bug not vacuous: %s %v", r.Summary(), r.Violations)
	}
}

// leaveLines are the trace's "EVENT leave" lines as "nI.J nodeX state=S
// inc=K" (whatever follows the node name), and the "Marking nodeX as failed"
// decisions as "nI.J nodeX".
func leaveLines(tr []byte) (leaves, marks []string) {
	re := regexp.MustCompile(`(?m)^\d+\.\d{9} (n\d+\.\d+)  \| (?:EVENT leave (\S+)(.*)$|ML INFO Marking (\S+) as failed)`)
	for _, m := range re.FindAllStringSubmatch(string(tr), -1) {
		if m[4] != "" {
			marks = append(marks, m[1]+" "+m[4])
			continue
		}
		leaves = append(leaves, strings.TrimSpace(m[1]+" "+m[2]+m[3]))
	}
	return leaves, marks
}

// incOf is the K of a leaveLines entry's " inc=K" suffix; it fails the test
// on any other suffix or a K below 1 (memberlist's first incarnation is 1).
func incOf(t *testing.T, l string) uint64 {
	t.Helper()
	i := strings.LastIndex(l, " inc=")
	k, err := strconv.ParseUint(l[i+len(" inc="):], 10, 32)
	if i < 0 || err != nil || k < 1 {
		t.Fatalf("leave %q has no inc=K with K >= 1", l)
	}
	return k
}

// The behaviour guard for the guest's nodeStateMirror (guest/main.go): read
// through the mirror, memberlist v0.7.0's NotifyLeave reports state=left for
// a graceful leave and state=dead for a failure, and the leave's incarnation:
// the graceful leaver's own line and every observer's read the same one, and
// every observer of one failure reads the same one. If the library's
// nodeState layout changes, the mirror reads another field: the words swap,
// the incarnations disagree or the guest exits on ERR layout, and this fails.
func TestLeaveState(t *testing.T) {
	// Graceful: fault-free, node4 leaves at 8 s and nobody fails. Every
	// server (node4 too, for itself) sees exactly one leave, state=left.
	for seed := uint64(1); seed <= 2; seed++ {
		out, r := run(t, seed, opts(t, 0, "", ""))
		leaves, marks := leaveLines(out.Result.Trace)
		t.Logf("graceful seed %d: %s; leaves %v", seed, r.Summary(), leaves)
		if !r.OK() || len(marks) != 0 {
			t.Fatalf("graceful seed %d: %s %v marks %v", seed, r.Summary(), r.Violations, marks)
		}
		sort.Strings(leaves)
		if len(leaves) != 5 {
			t.Fatalf("graceful seed %d: leaves %q, want 5", seed, leaves)
		}
		// the leaver's own line (n4.0 sorts last) carries its final
		// incarnation; every observer must read that one
		fin := incOf(t, leaves[4])
		var want []string
		for n := 0; n < 5; n++ {
			want = append(want, fmt.Sprintf("n%d.0 node4 state=left inc=%d", n, fin))
		}
		if strings.Join(leaves, ";") != strings.Join(want, ";") {
			t.Fatalf("graceful seed %d: leaves %q, want %q", seed, leaves, want)
		}
	}
	// Failure: no leaver; n2 is killed at 12 s and stays dead, so the others
	// mark node2 failed. Nobody sends a dead message about itself, so every
	// leave is state=dead, and every observer that marks node2 failed, or
	// learns of it, prints one.
	for seed := uint64(1); seed <= 2; seed++ {
		o := opts(t, 0, "", "")
		o.ExtraArgs = []string{"-leaver", "-1"}
		o.Plan = &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: seed,
			Faults: []host.FaultEvent{{At: host.Dur(12 * time.Second), Kind: host.FKill, Nodes: []int{2}}}}
		out, r := run(t, seed, o)
		leaves, marks := leaveLines(out.Result.Trace)
		t.Logf("kill seed %d: %s; marks %v leaves %v", seed, r.Summary(), marks, leaves)
		if hasClass(r, "guest error") || hasClass(r, "guest crash") || hasClass(r, "malformed-event") {
			t.Fatalf("kill seed %d: %v", seed, r.Violations)
		}
		var by []string
		var inc uint64
		for _, l := range leaves {
			k := incOf(t, l)
			who, ok := strings.CutSuffix(l, fmt.Sprintf(" node2 state=dead inc=%d", k))
			if !ok || (inc != 0 && k != inc) {
				t.Fatalf("kill seed %d: %q is not a state=dead leave of the killed node2 at the others' incarnation %d", seed, l, inc)
			}
			by, inc = append(by, who), k
		}
		sort.Strings(by)
		if want := "n0.0,n1.0,n3.0,n4.0"; strings.Join(by, ",") != want {
			t.Fatalf("kill seed %d: state=dead leaves by %v, want one by each of %s", seed, by, want)
		}
		for _, m := range marks {
			if !strings.HasSuffix(m, " node2") || !slices.Contains(by, strings.TrimSuffix(m, " node2")) {
				t.Fatalf("kill seed %d: mark %q without its state=dead leave: %v", seed, m, leaves)
			}
		}
		if len(marks) == 0 {
			t.Fatalf("kill seed %d: nobody marked node2 failed: the dead case is vacuous", seed)
		}
	}
	// Incarnation above 1: in seed 3228 (the sweep's mix) n1 and n0 mark
	// node4 failed (incarnation 1) and node4 refutes just before its leave,
	// so it leaves at 2. The mirror must read 2 on the leaver's line and 1 on
	// the verdict, not a constant or another field. Seed 2795 before stream
	// layout 2, 863 at layout 2 (jobs streams3r4-ml, streams3r5-ml). At
	// layout 3 no seed of 1-1000 shows it (job streams4-c1-tscan2); 3228 is
	// the lowest of 1001-5500 where node4 refutes, leaves at 2 and two
	// observers keep the verdict at 1 (job streams4-c2-scan).
	out, r := run(t, 3228, opts(t, 4, sweepMix, ""))
	leaves, _ := leaveLines(out.Result.Trace)
	t.Logf("refute seed 3228: %s; leaves %v", r.Summary(), leaves)
	for _, l := range []string{"n4.0 node4 state=left inc=2", "n3.0 node4 state=left inc=2", "n1.0 node4 state=dead inc=1", "n0.0 node4 state=dead inc=1"} {
		if !slices.Contains(leaves, l) {
			t.Fatalf("refute seed 3228: no leave %q in %q", l, leaves)
		}
	}
	if !bytes.Contains(out.Result.Trace, []byte(" n4.0  | ML WARN Refuting a suspect message")) {
		t.Fatalf("refute seed 3228: node4 never refuted, so incarnation 2 is not shown")
	}
}

func hasClass(r *check.Report, c string) bool {
	for _, v := range r.Violations {
		if v.Class() == c {
			return true
		}
	}
	return false
}

// TestExplore runs MEMBERLIST_SEEDS=a:b of the sweep's faulted arm and logs
// each verdict (MEMBERLIST_BUG and MEMBERLIST_FAULTS override); skipped by
// default. Failing seeds' traces go to MEMBERLIST_OUT when set.
func TestExplore(t *testing.T) {
	spec := os.Getenv("MEMBERLIST_SEEDS")
	if spec == "" {
		t.Skip("set MEMBERLIST_SEEDS=a:b")
	}
	a, b, _ := strings.Cut(spec, ":")
	lo, _ := strconv.ParseUint(a, 10, 64)
	hi, _ := strconv.ParseUint(b, 10, 64)
	faults := 4
	if f := os.Getenv("MEMBERLIST_FAULTS"); f != "" {
		faults, _ = strconv.Atoi(f)
	}
	o := opts(t, faults, sweepMix, os.Getenv("MEMBERLIST_BUG"))
	if d := os.Getenv("MEMBERLIST_DROP"); d != "" {
		o.Drop, _ = strconv.ParseFloat(d, 64)
	}
	for seed := lo; seed <= hi; seed++ {
		out, r := run(t, seed, o)
		v := "ok"
		if !r.OK() {
			v = "BAD"
		} else if len(r.Warnings) > 0 {
			v = "INCONC"
		}
		t.Logf("EXPLORE seed=%d %s %s", seed, v, r.Summary())
		for _, x := range append(checker.Texts(r.Violations), r.Warnings...) {
			t.Logf("  %s", x)
		}
		if d := os.Getenv("MEMBERLIST_OUT"); d != "" && v != "ok" {
			os.WriteFile(filepath.Join(d, fmt.Sprintf("seed%d.txt", seed)), out.Result.Trace, 0o644)
		}
	}
}

// The deadline starts after the compile: on a Compiler that has compiled
// nothing, warm compiles the guest, and the run under the deadline compiles
// nothing more (a Fast run takes the warm runtime from the pool).
func TestDeadlineStartsAfterCompile(t *testing.T) {
	c, err := host.NewCompiler("")
	if err != nil {
		t.Fatal(err)
	}
	o := opts(t, 0, "", "")
	o.Compiler = c
	warm(t, o)
	n := c.Compiles()
	if n == 0 {
		t.Fatal("warm compiled nothing: the deadline would start before the compile")
	}
	run(t, 1, o)
	if m := c.Compiles(); m != n {
		t.Fatalf("the run under the deadline compiled %d more times", m-n)
	}
}
