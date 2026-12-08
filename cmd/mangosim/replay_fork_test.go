package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/nightly"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets/raft"
)

// seedTrace writes the trace of a raft run of seed with the given options, as
// `raftsim -trace` does: the header args are the seed and the options.
func seedTrace(t *testing.T, wasm []byte, seed uint64, faults int, stop time.Duration) (path string, o sim.RaftOptions) {
	t.Helper()
	return seedTraceModel(t, wasm, seed, faults, stop, disk.Strict)
}

// seedTraceModel is seedTrace under disk model m: the header args carry m's
// -fs/-fsyncerr flags, and the header records m (as raftsim -trace does).
func seedTraceModel(t *testing.T, wasm []byte, seed uint64, faults int, stop time.Duration, m disk.Model) (path string, o sim.RaftOptions) {
	t.Helper()
	d := sim.Defaults()
	d.Faults, d.StopAt = faults, stop
	scenario.ApplyModel(&d, m)
	args := append([]string{"-seed", fmt.Sprint(seed)}, sim.Args(d)...)
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	op, resolve := raft.Target.Flags(fs)
	fs.Uint64("seed", 0, "")
	fs.BoolVar(&op.Fast, "fast", true, "")
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	if err := resolve(); err != nil {
		t.Fatal(err)
	}
	out, err := scenario.Run(wasm, seed, *op)
	if err != nil {
		t.Fatal(err)
	}
	h := host.NewHeader(wasm, seed, args, op.Model())
	h.Target = "raft"
	path = filepath.Join(t.TempDir(), "trace.txt")
	if err := os.WriteFile(path, h.Marshal(out.Result.Trace), 0o644); err != nil {
		t.Fatal(err)
	}
	return path, *op
}

func replayArgs(t *testing.T, wasmPath string, args ...string) (int, string, string) {
	t.Helper()
	var so, se bytes.Buffer
	rc := replayCmd(append([]string{"-wasm", wasmPath}, args...), &so, &se)
	return rc, so.String(), se.String()
}

// `mangosim replay -from T -at D` resumes the run from the snapshot point and
// reproduces the rest of the trace byte for byte, for traces from both
// writers (`raftsim -trace` style and `mangosim sweep --shard`), at the start,
// in the middle, and past the end (nothing left to resume).
// The replay -branch parse refuses trailing text after the second number (an
// Sscanf leftover that used to be ignored, e.g. "5:7x") and an inverted range,
// and keeps a good A:B.
func TestReplayBranchSeedsParse(t *testing.T) {
	var so, se bytes.Buffer
	if rc := replayBranch(replayFromFlags{branch: "5:7x"}, "", "", &so, &se); rc != 2 ||
		!strings.Contains(se.String(), "mangosim replay: bad -branch (want A:B): 5:7x") {
		t.Errorf("bad -branch: rc=%d\n%s", rc, se.String())
	}
	// Fresh buffers: a refusal must not leak into the next row's assertion.
	so2, se2 := &bytes.Buffer{}, &bytes.Buffer{}
	if rc := replayBranch(replayFromFlags{branch: "7:5"}, "", "", so2, se2); rc != 2 ||
		!strings.Contains(se2.String(), "mangosim replay: bad -branch (want A:B): 7:5") {
		t.Errorf("inverted -branch: rc=%d\n%s", rc, se2.String())
	}
	// A good A:B passes the branch parse: the next check (-out) fires instead.
	so3, se3 := &bytes.Buffer{}, &bytes.Buffer{}
	if rc := replayBranch(replayFromFlags{branch: "5:7"}, "", "", so3, se3); rc != 2 ||
		strings.Contains(se3.String(), "bad -branch") || !strings.Contains(se3.String(), "-branch needs -out DIR") {
		t.Errorf("good A:B: rc=%d\n%s", rc, se3.String())
	}
}

func TestReplayFrom(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	trace, _ := seedTrace(t, wasm, 2, 0, 3*time.Second)
	for _, at := range [][2]string{{"0", "0s"}, {"1s", "1s"}, {"2s", "2s"}} {
		rc, so, se := replayArgs(t, wasmPath, "-from", trace, "-at", at[0])
		if rc != 0 || !strings.Contains(so, "resumed at ") || !strings.Contains(so, fmt.Sprintf("(asked %s); trace matches %s", at[1], trace)) {
			t.Fatalf("-at %s: rc=%d\n%s\n%s", at[0], rc, so, se)
		}
	}
	// Two runs of the same -at agree to the byte: the snapshot is deterministic.
	rc1, so1, _ := replayArgs(t, wasmPath, "-from", trace, "-at", "2s")
	rc2, so2, _ := replayArgs(t, wasmPath, "-from", trace, "-at", "2s")
	strip := func(s string) string { // wall time differs
		var keep []string
		for _, l := range strings.Split(s, "\n") {
			if !strings.HasPrefix(l, "seed=") {
				keep = append(keep, l)
			}
		}
		return strings.Join(keep, "\n")
	}
	if rc1 != 0 || rc2 != 0 || strip(so1) != strip(so2) {
		t.Fatalf("two resumes differ:\n%s\n%s", so1, so2)
	}
	// Past the end of the run: nothing left to resume, exit 0.
	rc, so, se := replayArgs(t, wasmPath, "-from", trace, "-at", "30s")
	if rc != 0 || !strings.Contains(so, "nothing left to resume") {
		t.Fatalf("-at 30s: rc=%d\n%s\n%s", rc, so, se)
	}
	// A body that is not what the run produces: DIFFERS, exit 3.
	raw, _ := os.ReadFile(trace)
	h, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	altered := filepath.Join(t.TempDir(), "trace.txt")
	os.WriteFile(altered, h.Marshal(append(body[:len(body):len(body)], []byte("9.000000000 sim tampered\n")...)), 0o644)
	if rc, so, se := replayArgs(t, wasmPath, "-from", altered, "-at", "1s"); rc != 3 || !strings.Contains(so, "DIFFERS") {
		t.Fatalf("tampered: rc=%d\n%s\n%s", rc, so, se)
	}
	// -from takes the trace as its value; flags of the resume need -from.
	if rc, _, se := replayArgs(t, wasmPath, "-from", trace, trace); rc != 2 {
		t.Fatalf("-from with an argument: rc=%d %s", rc, se)
	}
	if rc, _, se := replayArgs(t, wasmPath, "-at", "1s", trace); rc != 2 || !strings.Contains(se, "go with -from") {
		t.Fatalf("-at without -from: rc=%d %s", rc, se)
	}

	// The other writer: a failing trace from `mangosim sweep --shard` resumes with
	// exit 1 (reproduced, and it violates), as the plain replay does.
	dir := t.TempDir()
	if rc, so, se := sweep(t, wasmPath, dir, "8:10", planted); rc != 0 {
		t.Fatalf("sweep: %d %s %s", rc, so, se)
	}
	sd := shardDirs(t, dir)
	seeds := failSeeds(t, sd[0])
	if len(seeds) == 0 {
		t.Fatal("planted bug found nothing in seeds 8:10")
	}
	shardTrace := filepath.Join(sd[0], "fail", seeds[0], "trace.txt")
	rc, so, se = replayArgs(t, wasmPath, "-from", shardTrace, "-at", "2s")
	if rc != 1 || !strings.Contains(so, "resumed at ") || !strings.Contains(so, "the failure is reproduced") {
		t.Fatalf("shard trace -at 2s: rc=%d\n%s\n%s", rc, so, se)
	}
}

// TestReplayFromTargetRefused pins the -from dispatch (loadFrom): a trace
// whose header names a known target with no mangosim replay of its own, or a
// name the registry does not know, is refused (exit 2, nothing runs) naming
// it — the same refusal `mangosim replay` makes, now made inside
// optionsFromHeader so no caller can skip it — never resumed with the raft
// scenario and judged by the raft checker. The control proves the fixture:
// the same trace with its own raft target still resumes.
func TestReplayFromTargetRefused(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	trace, _ := seedTrace(t, wasm, 2, 0, 3*time.Second)
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if h.Target != "raft" {
		t.Fatalf("seedTrace header Target %q, want the registry name raft", h.Target)
	}
	// Control: the trace with its own target resumes (rc 0), so the refusals
	// below prove the refusal, not a broken fixture.
	if rc, so, se := replayArgs(t, wasmPath, "-from", trace, "-at", "1s"); rc != 0 || !strings.Contains(so, "resumed at ") {
		t.Fatalf("control: rc=%d\n%s\n%s", rc, so, se)
	}
	rewrite := func(name, target string) string {
		t.Helper()
		hh := h
		hh.Target = target
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, hh.Marshal(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// A known non-raft registry target: refused naming it, nothing run.
	peb := rewrite("pebble.txt", "pebble")
	if rc, so, se := replayArgs(t, wasmPath, "-from", peb, "-at", "1s"); rc != 2 || so != "" ||
		!strings.Contains(se, `the trace's target "pebble" is known but has no mangosim replay`) {
		t.Fatalf("pebble target: rc=%d\n%s\n%s", rc, so, se)
	}
	// An unknown name: the registry's refusal.
	unk := rewrite("nosuch.txt", "nosuchtarget")
	if rc, so, se := replayArgs(t, wasmPath, "-from", unk, "-at", "1s"); rc != 2 || so != "" ||
		!strings.Contains(se, `unknown target "nosuchtarget"`) {
		t.Fatalf("unknown target: rc=%d\n%s\n%s", rc, so, se)
	}
}

// -sched and -stop apply to the resumed part only, and the comparison says
// what it compared.
func TestReplayFromSchedFiltered(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	trace, _ := seedTrace(t, wasm, 2, 0, 4*time.Second)
	rc, so, se := replayArgs(t, wasmPath, "-from", trace, "-at", "1s", "-sched")
	if rc != 0 || !strings.Contains(so, "compared without the scheduler 'run' lines") {
		t.Fatalf("-sched: rc=%d\n%s\n%s", rc, so, se)
	}
	rc, so, se = replayArgs(t, wasmPath, "-from", trace, "-at", "1s", "-stop", "3s")
	if rc != 0 || !strings.Contains(so, "compared only up to virtual time 3s") {
		t.Fatalf("-stop: rc=%d\n%s\n%s", rc, so, se)
	}
	// the filters themselves
	in := []byte("0.000000000 n0 boot\n0.100000000 n1 run\n1.500000000 sim x\n2.000000000 sim y\n")
	if got := string(dropRunLines(in)); got != "0.000000000 n0 boot\n1.500000000 sim x\n2.000000000 sim y\n" {
		t.Fatalf("dropRunLines: %q", got)
	}
	if got := string(traceBefore(in, 2*time.Second)); got != "0.000000000 n0 boot\n0.100000000 n1 run\n1.500000000 sim x\n" {
		t.Fatalf("traceBefore: %q", got)
	}
}

// branchTraces forks seeds a:b of trace at at into a fresh directory.
func branchTraces(t *testing.T, wasmPath, trace, at, seeds string, extra ...string) (dir, stdout string) {
	t.Helper()
	dir = t.TempDir()
	rc, so, se := replayArgs(t, wasmPath, append([]string{"-from", trace, "-at", at, "-branch", seeds, "-out", dir}, extra...)...)
	if rc != 0 && rc != 1 {
		t.Fatalf("-branch %s: rc=%d\n%s\n%s", seeds, rc, so, se)
	}
	return dir, so
}

// Each fork `mangosim replay -branch` writes equals a fresh `raftsim -branch AT
// -base BASE -seed S` run (TestForkReseedEqualsFresh at the CLI level), is
// labelled as a fork in its header, and is named by (base, at, seed).
func TestBranchEqualsFreshBranch(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	trace, o := seedTrace(t, wasm, 2, 3, 6*time.Second)
	at := 2 * time.Second
	// -at 2s is a point no host wait moved: stderr stays empty (no N1), and
	// each fork's point is the asked-for time.
	dir := t.TempDir()
	rc, so, se := replayArgs(t, wasmPath, "-from", trace, "-at", "2s", "-branch", "1:10", "-out", dir)
	if (rc != 0 && rc != 1) || se != "" {
		t.Fatalf("-branch 1:10: rc=%d\n%s\n%s", rc, so, se)
	}
	if !strings.Contains(so, "10 forks of seed 2 at 2s: ") || !strings.Contains(so, "(forks are not seeds)") {
		t.Fatalf("summary:\n%s", so)
	}
	o.Branch, o.BaseSeed = &host.Branch{At: at}, 2
	for s := uint64(1); s <= 10; s++ {
		name := filepath.Join(dir, fmt.Sprintf("fork-2-2s-%d.trace", s))
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		h, body, err := host.ReadTraceFile(raw, host.TraceForView)
		if err != nil {
			t.Fatal(err)
		}
		fresh, err := scenario.Run(wasm, s, o)
		if err != nil {
			t.Fatal(err)
		}
		if h.TraceSHA256 != fresh.Result.TraceHash || !bytes.Equal(body, fresh.Result.Trace) {
			t.Fatalf("fork %d differs from a fresh raftsim -branch run: %s vs %s", s, h.TraceSHA256, fresh.Result.TraceHash)
		}
		if h.Fork == nil || *h.Fork != (host.ForkInfo{Base: 2, At: "2s", Seed: s, Point: "2s"}) || h.Target != "raft" || h.Seed != s {
			t.Fatalf("fork %d header: %+v", s, h)
		}
		if !strings.Contains(strings.Join(h.Args, " "), fmt.Sprintf("-seed %d", s)) || !strings.Contains(strings.Join(h.Args, " "), "-branch 2s -base 2") || !strings.HasPrefix(h.Replay, "mangosim replay ") {
			t.Fatalf("fork %d args/replay: %v %q", s, h.Args, h.Replay)
		}
	}
	// A fork trace is not a trace to resume from.
	rc, _, se = replayArgs(t, wasmPath, "-from", filepath.Join(dir, "fork-2-2s-1.trace"), "-at", "1s")
	if rc != 2 || !strings.Contains(se, "use the fork's own header: mangosim replay") {
		t.Fatalf("-from a fork trace: rc=%d %s", rc, se)
	}
	// -branch needs -out, a range, and no -sched/-stop.
	for _, a := range [][]string{{"-branch", "1:2"}, {"-branch", "3:1", "-out", dir}, {"-branch", "1:2", "-out", dir, "-sched"}, {"-out", dir}} {
		if rc, _, _ := replayArgs(t, wasmPath, append([]string{"-from", trace, "-at", "1s"}, a...)...); rc != 2 {
			t.Fatalf("%v: rc=%d, want 2", a, rc)
		}
	}
}

// A fork trace replays from its header: exit 0/1 as for a seed, a tampered
// body is DIFFERS (3), and raftsim's own -branch traces (no fork field, the
// flags in the args) replay too, which `mangosim replay` used to refuse.
func TestReplayForkTrace(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	trace, o := seedTrace(t, wasm, 2, 3, 6*time.Second)
	dir, _ := branchTraces(t, wasmPath, trace, "2s", "1:3", "-rate")
	for s := 1; s <= 3; s++ {
		f := filepath.Join(dir, fmt.Sprintf("fork-2-2s-%d.trace", s))
		rc, so, se := replayArgs(t, wasmPath, f)
		if (rc != 0 && rc != 1) || !strings.Contains(so, fmt.Sprintf("trace identical to %s (fork of seed 2 at 2s, branch seed %d)", f, s)) {
			t.Fatalf("fork %d: rc=%d\n%s\n%s", s, rc, so, se)
		}
	}
	// tampered
	f := filepath.Join(dir, "fork-2-2s-1.trace")
	raw, _ := os.ReadFile(f)
	h, body, _ := host.ReadTraceFile(raw, host.TraceForView)
	bad := filepath.Join(t.TempDir(), "bad.trace")
	os.WriteFile(bad, h.Marshal(append(body[:len(body):len(body)], []byte("9.000000000 sim tampered\n")...)), 0o644)
	if rc, so, _ := replayArgs(t, wasmPath, bad); rc != 3 || !strings.Contains(so, "DIFFERS") {
		t.Fatalf("tampered fork: rc=%d\n%s", rc, so)
	}
	// a fork field that disagrees with the build: the fork marker is part of the header diff
	h2 := h
	h2.Fork = nil
	h2.Args = []string{"-seed", "1"} // a plain seed with the wrong args is not a fork
	if len(h.Diff(h2)) == 0 {
		t.Fatal("Diff ignores the fork marker")
	}
	// raftsim -branch style: no fork field.
	o.Branch, o.BaseSeed = &host.Branch{At: 2 * time.Second}, 2
	out, err := scenario.Run(wasm, 4, o)
	if err != nil {
		t.Fatal(err)
	}
	args := append(append([]string{"-seed", "4"}, sim.Args(o)...), "-branch", "2s", "-base", "2")
	rh := host.NewHeader(wasm, 4, args, o.Model())
	rh.Target = "raft"
	rs := filepath.Join(t.TempDir(), "raftsim.trace")
	os.WriteFile(rs, rh.Marshal(out.Result.Trace), 0o644)
	if rc, so, se := replayArgs(t, wasmPath, rs); (rc != 0 && rc != 1) || !strings.Contains(so, "trace identical to") {
		t.Fatalf("raftsim -branch trace: rc=%d\n%s\n%s", rc, so, se)
	}
}

// `-rate` prints the snapshot cost, the fork rate and the restore split.
func TestBranchRate(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	trace, _ := seedTrace(t, wasm, 2, 0, 3*time.Second)
	_, so := branchTraces(t, wasmPath, trace, "1s", "1:3", "-rate")
	for _, want := range []string{"snapshot ", " MiB), forks/s ", "wall per fork ", "split (3 forks, accounting on)"} {
		if !strings.Contains(so, want) {
			t.Fatalf("-rate output lacks %q:\n%s", want, so)
		}
	}
}

// A trace made from a fault plan resumes with -from (the snapshot copies the
// plan, applied at time 0 as in a plain replay) but cannot be forked: a fork
// re-seeds the fault plan.
func TestReplayFromPlanTrace(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	o := sim.Defaults()
	o.StopAt = 5 * time.Second
	p, err := scenario.PlanFor(3, o, scenario.GuestWithSched(false))
	if err != nil {
		t.Fatal(err)
	}
	ro := sim.Defaults()
	fs := flag.NewFlagSet("plan", flag.ContinueOnError)
	resolve := sim.Register(fs, &ro)
	if err := fs.Parse(p.Args); err != nil || resolve() != nil {
		t.Fatalf("plan args %v: %v", p.Args, err)
	}
	ro.Plan = p
	out, err := scenario.Run(wasm, p.Seed, ro)
	if err != nil {
		t.Fatal(err)
	}
	h := host.NewHeader(wasm, p.Seed, []string{"-plan", "/nonexistent/faults.json"}, ro.Model())
	h.Plan = p
	file := filepath.Join(t.TempDir(), "t.txt")
	if err := os.WriteFile(file, h.Marshal(out.Result.Trace), 0o644); err != nil {
		t.Fatal(err)
	}
	rc, so, se := replayArgs(t, wasmPath, "-from", file, "-at", "2s")
	if (rc != 0 && rc != 1) || !strings.Contains(so, "resumed at ") {
		t.Fatalf("-from a plan trace: rc=%d\n%s\n%s", rc, so, se)
	}
	rc, _, se = replayArgs(t, wasmPath, "-from", file, "-at", "2s", "-branch", "1:2", "-out", t.TempDir())
	if rc != 2 || !strings.Contains(se, "fault plan") {
		t.Fatalf("-branch of a plan trace: rc=%d %s", rc, se)
	}
}

// forkRecords appends n fork records to a shard's summary.jsonl.
func addForkRecords(t *testing.T, shardDir string, n int) {
	t.Helper()
	p := filepath.Join(shardDir, "summary.jsonl")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := shard.ReadSummary(b)
	if err != nil || len(recs) == 0 {
		t.Fatal(err, len(recs))
	}
	for i := 0; i < n; i++ {
		r := recs[0]
		r.Seed = uint64(100 + i)
		r.Fork = &host.ForkInfo{Base: recs[0].Seed, At: "2s", Seed: r.Seed}
		j, _ := json.Marshal(r)
		b = append(b, append(j, '\n')...)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// `mangosim hashes` skips fork records, says how many, and the seed list is
// unchanged: forks never pad a seed count.
func TestHashesIgnoreForks(t *testing.T) {
	wasmPath, _ := buildRaft(t)
	dir := t.TempDir()
	opts := []string{"-faults", "0", "-stop", "3s"}
	if rc, so, se := sweep(t, wasmPath, dir, "1:5", opts); rc != 0 {
		t.Fatalf("sweep: %d %s %s", rc, so, se)
	}
	rc, want, _ := hashes("-seeds", "1:5", dir)
	if rc != 0 || strings.Count(want, "\n") != 5 {
		t.Fatalf("hashes of 5 seeds: rc=%d\n%s", rc, want)
	}
	addForkRecords(t, shardDirs(t, dir)[0], 5)
	rc, got, se := hashes("-seeds", "1:5", dir)
	if rc != 0 || got != want || !strings.Contains(se, "5 forks ignored") {
		t.Fatalf("hashes with 5 forks added: rc=%d\n%s\nstderr: %s\nwant:\n%s", rc, got, se, want)
	}
}

// A night's quarantine (and so its seed bookkeeping) skips fork records: a
// results directory with 5 seeds and 5 forks is 5 seeds.
func TestNightlyIgnoresForks(t *testing.T) {
	var recs []shard.Record
	for i := 0; i < 5; i++ {
		recs = append(recs, shard.Record{Seed: uint64(i + 1), OK: i != 2, Error: map[bool]string{true: "timeout: x"}[i == 2]})
	}
	for i := 0; i < 5; i++ {
		recs = append(recs, shard.Record{Seed: uint64(100 + i), Error: "timeout: fork", Fork: &host.ForkInfo{Base: 1, At: "2s", Seed: uint64(100 + i)}})
	}
	seeds, forks := shard.SeedRecords(recs)
	if len(seeds) != 5 || forks != 5 {
		t.Fatalf("SeedRecords: %d seeds, %d forks", len(seeds), forks)
	}
	n := &nightlyRun{rep: &nightly.RunReport{}}
	n.quarantineRecords(recs)
	if len(n.rep.Quarantine) != 1 || n.rep.Quarantine[0].Seed != 3 {
		t.Fatalf("quarantine: %+v", n.rep.Quarantine)
	}
}

// A base trace made with -sched yields fork traces that carry -sched in their
// header args, so `mangosim replay` of a fork re-runs with the scheduler lines
// and matches (sim.Args alone omits -sched).
func TestBranchForkKeepsSched(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	d := sim.Defaults()
	d.Faults, d.StopAt, d.TraceSched = 0, 4*time.Second, true
	args := append(append([]string{"-seed", "5"}, sim.Args(d)...), "-sched")
	out, err := scenario.Run(wasm, 5, d)
	if err != nil {
		t.Fatal(err)
	}
	h := host.NewHeader(wasm, 5, args, d.Model())
	h.Target = "raft"
	trace := filepath.Join(t.TempDir(), "sched.trace")
	if err := os.WriteFile(trace, h.Marshal(out.Result.Trace), 0o644); err != nil {
		t.Fatal(err)
	}
	dir, _ := branchTraces(t, wasmPath, trace, "2s", "1:2")
	for s := 1; s <= 2; s++ {
		f := filepath.Join(dir, fmt.Sprintf("fork-5-2s-%d.trace", s))
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		fh, body, err := host.ReadTraceFile(raw, host.TraceForView)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(fh.Args, "-sched") || !bytes.Contains(body, []byte(" run\n")) {
			t.Fatalf("fork %d: header args %v lack -sched, or the trace has no scheduler lines", s, fh.Args)
		}
		rc, so, se := replayArgs(t, wasmPath, f)
		if (rc != 0 && rc != 1) || strings.Contains(so, "DIFFERS") {
			t.Fatalf("fork %d of a -sched base: rc=%d\n%s\n%s", s, rc, so, se)
		}
	}
}

// `-stop` of a plain resume cannot reach past the base trace's own stop: the
// trace has nothing there to compare, which used to give a false DIFFERS.
func TestReplayFromStopPastEnd(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	trace, _ := seedTrace(t, wasm, 6, 0, 4*time.Second)
	rc, so, se := replayArgs(t, wasmPath, "-from", trace, "-at", "1s", "-stop", "6s")
	if rc != 2 || !strings.Contains(se, "-stop 6s is past the end") || strings.Contains(so, "DIFFERS") {
		t.Fatalf("-stop 6s on a 4s trace: rc=%d\n%s\n%s", rc, so, se)
	}
	rc, so, se = replayArgs(t, wasmPath, "-from", trace, "-at", "1s", "-stop", "4s")
	if rc != 0 || !strings.Contains(so, "compared only up to virtual time 4s") {
		t.Fatalf("-stop 4s on a 4s trace: rc=%d\n%s\n%s", rc, so, se)
	}
}
