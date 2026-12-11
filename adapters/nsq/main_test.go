package nsqadapter

// Scenario tests: build the guest with `mangosim build` and run it under the host
// (one nsqd server, one client node, -servers 1).

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/trace"

	"go.escoza.com/mangosim/targets/nsq/check"
)

var wasm []byte

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "nsq")
	if err != nil {
		panic(err)
	}
	out := filepath.Join(dir, "nsq.wasm")
	mangosim := filepath.Join(dir, "mangosim")
	//lint:ignore SA1019 internal/goenv is not importable from this module's path; since Go 1.19 the go running this test is on the test binary's PATH
	cmd := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-o", mangosim, "./cmd/mangosim")
	cmd.Dir = "../.."
	if b, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "building mangosim: %v\n%s", err, b)
		os.Exit(1)
	}
	cmd = exec.Command(mangosim, "build", "-o", out, "./guest")
	if b, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "building nsq guest: %v\n%s", err, b)
		os.Exit(1)
	}
	if wasm, err = os.ReadFile(out); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func opts(t *testing.T, faults int, mix string) sim.RaftOptions {
	o := sim.Defaults()
	o.Servers, o.Faults = 1, faults
	if mix != "" {
		if err := host.ParseMix(mix, &o.Mix); err != nil {
			t.Fatal(err)
		}
		o.MixSpec = mix
	}
	// The stop must let the consume phase's window decide: the client decides
	// at most DumpWindow after DumpAt, and a run that stops earlier ends
	// undecided by construction (nsqadapter.StopFloor, targets/nsq's own
	// default stop, pinned by TestDefaultStopCoversDumpWindow in stop_test.go).
	o.StopAt = StopFloor
	return o
}

// sweepArgs is the sweep row's options as targets/nsq takes them (its defaults
// plus the sweep's -eio; TestDefaultsAreSweepRow in targets/nsq pins the
// row in scripts/sweep_lib.sh against the target's defaults).
var sweepArgs = []string{"-servers", "1", "-faults", "4", "-mix", "kill=3,power=3,slowdisk=1,clock=1",
	"-torn", "-tornprofile", "ordered", "-fs", "ext4", "-stop", StopFloor.String(), "-eio", "0.0002"}

func sweepOpts(t *testing.T) sim.RaftOptions {
	t.Helper()
	o := sim.Defaults()
	fs := flag.NewFlagSet("sweep", flag.ContinueOnError)
	resolve := sim.Register(fs, &o)
	if err := fs.Parse(sweepArgs); err != nil {
		t.Fatal(err)
	}
	if err := resolve(); err != nil {
		t.Fatal(err)
	}
	return o
}

// digest is the trace without the per-message events, for failure output.
func digest(tr []byte) string {
	var b strings.Builder
	for _, l := range strings.Split(string(tr), "\n") {
		if strings.Contains(l, " EV pub.") || strings.Contains(l, " EV effect ") || strings.Contains(l, " EV ack scope=nsq") || strings.Contains(l, " EV recv") || strings.Contains(l, " deliver ") {
			continue
		}
		if len(l) > 220 {
			l = l[:220]
		}
		b.WriteString(l + "\n")
	}
	d := b.String()
	return d[:min(len(d), 9000)]
}

// deadline is a wall deadline of d that starts after the guest is compiled for
// o's host config. The first host.Run of a guest in a process compiles it
// under whatever deadline the test holds, and a cold -race compile on a
// loaded box took over a minute. Precompile is a pool hit once the guest is
// warm for the Compiler, so every call is cheap; o.Ctx is set only to give
// the compile the context-done checks the test's own run has (sim.go: they
// are part of the compiled module).
func deadline(t *testing.T, d time.Duration, o sim.RaftOptions) (context.Context, context.CancelFunc) {
	t.Helper()
	wc, stop := context.WithCancel(context.Background())
	defer stop()
	o.Ctx = wc
	if err := host.Precompile(wasm, scenario.Config(1, o)); err != nil {
		t.Fatal(err)
	}
	return context.WithTimeout(context.Background(), d)
}

func run(t *testing.T, seed uint64, o sim.RaftOptions) (*scenario.Outcome, *check.Report) {
	t.Helper()
	out, err := scenario.Run(wasm, seed, o)
	if err != nil {
		t.Fatal(err)
	}
	return out, check.Check(out.Result.Trace, check.Config{Servers: 1, Net: scenario.Config(seed, out.Options).Net})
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
	t0 := time.Now()
	ctx, cancel := deadline(t, time.Minute, o)
	t1 := time.Now()
	defer cancel()
	warm := c.Compiles()
	if warm == 0 {
		t.Fatal("deadline compiled nothing: the run under it would compile inside the deadline")
	}
	dl, ok := ctx.Deadline()
	if !ok {
		t.Fatal("deadline returned a context with no deadline")
	}
	if lo, hi := t0.Add(time.Minute), t1.Add(time.Minute); dl.Before(lo) || dl.After(hi) {
		t.Fatalf("deadline %v outside [%v, %v]: the timer did not start after the compile with d", dl, lo, hi)
	}
	o.Ctx = ctx
	run(t, 1, o)
	if n := c.Compiles(); n != warm {
		t.Fatalf("the run under the deadline compiled %d more times", n-warm)
	}
}

// Fault-free: the workload really runs (publishes acked, the consume phase
// drains and receives every acked message, the client reaches CLIENT DONE) and
// nothing is flagged.
func TestFaultFreeClean(t *testing.T) {
	out, r := run(t, 1, opts(t, 0, ""))
	if out.Bad() || !r.OK() || len(r.Warnings) != 0 {
		tr := out.Result.Trace
		t.Logf("trace head:\n%s", tr[:min(len(tr), 4000)])
		t.Fatalf("fault-free seed 1 not clean: %s / %v", r.Summary(), out.Report.Violations)
	}
	s := r.Stats
	t.Logf("seed 1 fault-free: %s", r.Summary())
	if !s.Done || !s.Drained || s.Acked == 0 || s.Puts == 0 || s.Effects < s.Acked || s.Recv < s.Acked {
		t.Fatalf("vacuous or incomplete run: %s", r.Summary())
	}
}

// Determinism: the same seed gives the same trace.
func TestDeterministic(t *testing.T) {
	o := opts(t, 0, "")
	a, _ := run(t, 1, o)
	b, _ := run(t, 1, o)
	if !bytes.Equal(a.Result.Trace, b.Result.Trace) {
		t.Fatalf("seed 1 twice gave different traces (%d vs %d bytes)", len(a.Result.Trace), len(b.Result.Trace))
	}
}

// Canary: with a memory queue (-bug membuf, MemQueueSize 10000) an acked PUB
// sits in memory, so a process kill loses it. The unbugged build (mem-queue-size
// 0) is clean on the same seeds, which is the documented guarantee.
func TestCanaryMembuf(t *testing.T) {
	o := opts(t, 4, "kill=3")
	const seeds = 8
	caught := 0
	for seed := uint64(1); seed <= seeds; seed++ {
		if out, r := run(t, seed, o); out.Bad() || !r.OK() {
			t.Logf("trace digest:\n%s", digest(out.Result.Trace))
			t.Fatalf("unbugged seed %d not clean under kill-only: %s / %v", seed, r.Summary(), r.Violations)
		}
		b := o
		b.Bugs = "membuf"
		out, r := run(t, seed, b)
		if out.Bad() {
			caught++
			t.Logf("seed %d membuf: %v", seed, r.Classes())
		}
	}
	if caught < 2 {
		t.Fatalf("membuf canary caught on only %d of %d seeds", caught, seeds)
	}
}

// The 50-seed canary rate (NSQ_CANARY=1; about 100 runs, so it is off by
// default and run on a compute box): the unbugged build must be clean on every
// seed, and -bug membuf must be caught on at least half of the seeds.
func TestCanaryRate50(t *testing.T) {
	if os.Getenv("NSQ_CANARY") == "" {
		t.Skip("set NSQ_CANARY=1 to measure the 50-seed canary rate")
	}
	o := opts(t, 4, "kill=3")
	const seeds = 50
	caught, dirty := 0, 0
	for seed := uint64(1); seed <= seeds; seed++ {
		if out, r := run(t, seed, o); out.Bad() || !r.OK() {
			dirty++
			t.Errorf("unbugged seed %d not clean: %s / %v", seed, r.Summary(), r.Violations)
		}
		b := o
		b.Bugs = "membuf"
		if out, _ := run(t, seed, b); out.Bad() {
			caught++
		}
	}
	t.Logf("CANARY RATE: membuf caught %d/%d seeds; unbugged dirty %d/%d", caught, seeds, dirty, seeds)
	if caught*2 < seeds {
		t.Fatalf("membuf caught on only %d of %d seeds", caught, seeds)
	}
}

// The consume phase decides under the sweep row's kills. These seeds each
// failed on a guest before commit b7f26c32 or 7ebcbbc4: the consume read a not
// yet subscribed channel as empty (three polls of loss), or went silent after
// a kill right after its first connect (go-nsq had no live connection and the
// guest never redialled). With both fixes the consume drains: the client is
// done, the dump decided and not failed, and no vacuity or harness-incomplete
// class fires. Checked on the old guest in the PR (the test fails on it).
// Seeds 1014 and 1084 (nsq-fb) timed out on 17aafc55 with one message in
// flight on a connection that a slow disk broke during the dump: nsqd's 60 s
// default msg timeout held it past the window. The consumer's 1 s MsgTimeout
// requeues it. Seed 932 does not decide (TestUndecidedIsInconclusive).
func TestConsumeDecidesAfterKill(t *testing.T) {
	consumeDecides(t, 1002, 1012, 1019, 1023, 1025, 1014, 1084)
}

// consumeDecides runs each seed under the sweep row's kills and fails unless
// the consume decides with no vacuity or harness-incomplete class
// (TestConsumeDecidesAfterKill).
func consumeDecides(t *testing.T, seeds ...uint64) {
	t.Helper()
	for _, seed := range seeds {
		o := sweepOpts(t)
		ctx, cancel := deadline(t, 60*time.Second, o)
		o.Ctx = ctx
		_, r := run(t, seed, o)
		cancel()
		s := r.Stats
		if !s.Done || !s.Drained || s.DumpFailed {
			t.Errorf("seed %d: the consume did not decide: %s", seed, r.Summary())
		}
		for _, v := range r.Violations {
			if c := v.Class(); c == "harness-incomplete" || c == "vacuous run" {
				t.Errorf("seed %d: %s", seed, v)
			}
		}
	}
}

// loadedRestarts walks a trace's server incarnations (n0.K) spawned after the
// first creation of the guest's channel. It counts those that log the channel's
// creation before their first client connection (nsqd's LoadMetadata, as the
// stock binary's startup does) and names those whose first client connected
// before the channel existed.
func loadedRestarts(tr []byte) (loaded int, late []string) {
	const (
		spawned = iota + 1 // spawned after the first channel creation
		judged             // channel line or client line seen
	)
	created := false
	state := map[string]int{}
	for _, l := range strings.Split(string(tr), "\n") {
		f := strings.Fields(l)
		if len(f) < 3 || !strings.HasPrefix(f[1], "n0.") {
			continue
		}
		inc := f[1]
		switch {
		case f[2] == "spawn":
			if created {
				state[inc] = spawned
			}
		case strings.Contains(l, "| nsqd INFO: TOPIC(t): new channel(ch)"):
			if state[inc] == spawned {
				loaded++
				state[inc] = judged
			}
			created = true
		case strings.Contains(l, "| nsqd INFO: TCP: new client("):
			if state[inc] == spawned {
				late = append(late, inc)
				state[inc] = judged
			}
		}
	}
	return loaded, late
}

// planOpts is a recorded fault plan (testdata/<name>) as targets/nsq would run it:
// its args parsed over the defaults, its seed, and the faults keep accepts.
func planOpts(t *testing.T, name string, keep func(host.FaultEvent) bool) (uint64, sim.RaftOptions) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(b)
	if err != nil {
		t.Fatal(err)
	}
	o := sim.Defaults()
	fs := flag.NewFlagSet("plan", flag.ContinueOnError)
	resolve := sim.Register(fs, &o)
	if err := fs.Parse(p.Args); err != nil {
		t.Fatal(err)
	}
	if err := resolve(); err != nil {
		t.Fatal(err)
	}
	// The recorded plan's args predate the longer consume window; its faults
	// are pinned times, and the stop only needs to let the window decide
	// (nsqadapter.StopFloor, as opts sets it).
	o.StopAt = StopFloor
	var kept []host.FaultEvent
	for _, f := range p.Faults {
		if keep(f) {
			kept = append(kept, f)
		}
	}
	p.Faults = kept
	o.Plan = p
	return p.Seed, o
}

// countN0Kills counts node 0's kill lines in a trace the way the trace
// package reads them (host/plan.go FaultLines is the pattern: trace.Parse
// splits a host line into its who and message): deaths by a plain kill
// (trace.FmtKill, or a trace.KillAfter death for a deferred one — KillAfter
// covers every wait's spelling, the fsync one and any later disk-op one)
// and the deferred kills' lines at their instant (trace.KillDeferred)
// apart.
func countN0Kills(tr []byte) (kills, deferred int) {
	for _, l := range strings.Split(string(tr), "\n") {
		ln := trace.Parse(l)
		if ln.Kind != trace.Host {
			continue
		}
		if node, _, ok := trace.ParseWho(ln.Pre.Who); !ok || node != 0 {
			continue
		}
		switch {
		case ln.Msg == trace.FmtKill, trace.IsKillAfter(ln.Msg):
			kills++
		case trace.IsKillDeferred(ln.Msg):
			deferred++
		}
	}
	return kills, deferred
}

// countN0Kills' rows: the host lines as the trace prints them (every real
// spelling built from the trace package's constants, so this table follows
// a message drift with them), the lines around them, the malformed shapes a
// real trace never holds, and every who shape Parse can hand over on a host
// line at the ParseWho guard. A spelling that is not one of the lists' (another
// node, a power loss, or a mangled word) counts nothing, and so does every
// line whose who is not a node name.
func TestCountN0Kills(t *testing.T) {
	for _, c := range []struct {
		line            string
		kills, deferred int
	}{
		{"4.680008496 n0.0  " + trace.FmtKill, 1, 0},
		{"4.680008496 n0.7  " + trace.FmtKill, 1, 0}, // any incarnation of n0
		{"4.780008496 n0.0  " + trace.FmtKillAfterFsync, 1, 0},
		{"4.780008496 n0.0  " + trace.FmtKillAfterDiskOp, 1, 0}, // a later spelling reaches this reader at once
		{"4.680008496 n0.0  " + trace.FmtKillDeferredFsync, 0, 1},
		{"4.680008496 n0.0  " + trace.FmtKillDeferredDiskOp, 0, 1},
		{"4.680008496 n1.0  " + trace.FmtKill, 0, 0},          // another node's kill
		{"4.680008496 n0.0  " + trace.FmtKillPowerLoss, 0, 0}, // a power loss is not a kill death
		// n00.0 parses as node 0's incarnation 0 (ParseWho reads decimal
		// digits, leading zeros included), so the reader counts it, though
		// no real trace prints it; the old regexp n0\.\d+\s+KILL did not.
		// A looser reader only ever fails a wrong trace, never passes one.
		{"4.680008496 n00.0 " + trace.FmtKill, 1, 0},
		// A who ParseWho fails on never counts, whatever its message —
		// ParseWho returns node 0 when it fails, so only the ok check keeps
		// these lines out: a process who (host/proc.go prints KILL signal %d
		// under one), a host who that is not a node name, and one row per
		// ParseWho refusal form (no dot, a bad node part, a bad incarnation,
		// a node number past int32, an incarnation past int32).
		{"4.680008496 n0.0/p4 " + trace.FmtKill, 0, 0},
		{"4.680008496 n0.0/p4 " + trace.FmtKillAfterFsync, 0, 0},
		{"4.680008496 sim   " + trace.FmtKill, 0, 0},
		{"4.680008496 net   " + trace.FmtKillAfterFsync, 0, 0},
		{"4.680008496 n0    " + trace.FmtKill, 0, 0},
		{"4.680008496 nx.0  " + trace.FmtKill, 0, 0},
		{"4.680008496 n0.x  " + trace.FmtKill, 0, 0},
		{"4.680008496 n2147483648.0 " + trace.FmtKill, 0, 0},
		{"4.680008496 n0.2147483648 " + trace.FmtKill, 0, 0},
		{"0.000000000 sim   plan kill n0 at 4.680008496s restart 5.817500402s", 0, 0},
		{"4.680008496 n0.0  exit 137", 0, 0},
		{"4.680008496 n0.0  | nsqd saying KILL", 0, 0}, // a guest line is not a host line
		{"4.680008496 n0.0  | " + trace.FmtKill, 0, 0}, // a guest line whose message is the word itself: still not a host kill
		{"", 0, 0},                         // empty
		{"4.680008496 n0.0  KILL\r", 0, 0}, // CRLF
		{"4.680008496 n0.0  " + trace.FmtKill + " ", 0, 0},          // trailing space
		{"4.680008496 n0.0  " + trace.FmtKill + " # comment", 0, 0}, // trailing comment
		{"4.680008496 n0.0  KIL", 0, 0},                             // a prefix of the word
		{"4.680008496 n0.0  KILLS", 0, 0},                           // an extension of the word
		{"4.680008496 n0.0  KILL KILL", 0, 0},                       // two words
		{"4.680008496 n0.0 KILL", 0, 0},                             // a pad of the wrong width
	} {
		if k, d := countN0Kills([]byte(c.line)); k != c.kills || d != c.deferred {
			t.Errorf("%q: %d kills, %d deferred, want %d, %d", c.line, k, d, c.kills, c.deferred)
		}
	}
	// A mix: two plain kills and one
	// deferred one (its line at the kill's instant and its death later) on
	// n0, and another node's kill that counts for nothing.
	mix := "4.000000000 n0.0  " + trace.FmtKill + "\n" +
		"4.000000000 n0.0  exit 137\n" +
		"5.000000000 n0.1  spawn\n" +
		"6.000000000 n0.1  " + trace.FmtKillDeferredFsync + "\n" +
		"7.000000000 n0.1  " + trace.FmtKillAfterFsync + "\n" +
		"7.000000000 n0.1  exit 137\n" +
		"7.500000000 n0.2  " + trace.FmtKill + "\n" +
		"8.000000000 n1.0  " + trace.FmtKill + "\n"
	if k, d := countN0Kills([]byte(mix)); k != 3 || d != 1 {
		t.Errorf("the mix: %d kills, %d deferred, want 3, 1", k, d)
	}
}

// Recorded plans of the 10x-EIO sweep (sw-nsq-eio10x-1114, out/fail/<seed>/
// faults.json; args -faults 4 -eio 0.002 -fsyncerr linux -fs ext4 -torn
// -tornprofile ordered, kill=3,power=3,slowdisk=1,clock=1) whose losses
// follow a failed fsync of the topic's data file, a power loss and a zero
// message size read after the restart (plan nsq-excuse-gaps-1115 item 3).
// B2 (15629, 16303, 16788, 17085: a plain kill before the power loss, so
// rule 1 does not excuse) keeps no loss acked before pl; 17085 keeps ten
// acked after pl, which the fsync rule never excuses. The B1 control 17686
// keeps exactly three losses, all acked after that power loss, the restart
// writing past the hole. The plans are version 1: their faults apply as
// written, but each stream layout draws the message delays differently, so
// the kept lists are stream layout 3's (job streams4-c5a-scan-nsq; at layout
// 2, streams3f5-nsq-fs, 17085 kept c2-120 and 17686 409 losses). 16009, the other B1 control, loses nothing at layout 2
// (169 puts, 169 acked, 169 effects; its one failed fsync before pl is at
// 2.265157317 s), so it keeps and excuses nothing. Every loss the fsync rule
// excuses was acked before the power loss it names, and every loss kept was
// acked after pl. The plans' power losses keep their times, but an fsync
// costing 1 ms of virtual time moves the message timings, so 16303, 17085 and
// 17686 are re-recorded at that cost (job f2b-nsq1): 16303 and 17085 keep no
// loss and the fsync rule excuses none (17085 kept ten at layout 3), and
// 17686 keeps the 366 losses of kept17686, all acked after its power loss.
// Rule 1's in-flight form (nsq README rule 1) excused c0-117 of 17085 and
// c1-64, c2-64 and c0-65 of 17686 until a power loss cancelled the dead
// host's pending dropped-segment retransmits (#1878; job f4-ab). 17686's
// three OKs were the retransmit of n0.1's reply dropped at 4.733 s, delivered
// at 4.942 s after the power loss at 4.797 s; the client now gets them from
// n0.2 at 5.16-5.25 s, so c1-64, c2-64 and c2-65 are kept (acked after pl)
// and c0-65 is excused by rule 4 (c2-65 was before). In 17085's run n0.1's
// reply dropped at 5.951 s dies with its power loss at 5.960 s, the client's
// later puts shift, and the losses rule 1 excused at the 9.769 s power loss
// (acked before it: c0-110 to c0-117, c1-117, c1-118, c2-113 to c2-115) are
// acked by n0.3 after its restart at 10.85 s and kept; c0-117's OK, which
// crossed that power loss on the wire (0.33 ms), now comes from n0.3. No row
// shows the in-flight form now: targets/nsq/check's TestInFlightPowerLossExcuse
// and TestCaveatsInFlightEdges cover it. The row checks each in-flight excuse
// against the run's own trace (inFlightShape). 15629 and 16788 keep their rows: at the cost the
// topic-to-channel pump takes virtual time, so the zero size read comes after
// the channel's creation, and nsq rule 6, judged at the power loss with at
// most K losses (#1737), excuses 59 and 226 losses there and keeps none.
// 16009's plan no longer decides at its own seed: the fsync cost slows the
// drain until the plan's backward clock step lands mid-consume, and nsq's
// wall-clock in-flight timeout holds the backlog (guest behaviour). The row
// runs the same fault list at seed 1 (job f2-scanL, seeds 1-20000), the
// lowest seed with the control's shape: it decides, keeps and excuses nothing.
// The 17085 row runs its plan at seed 731 (job nsqmix-scan3, seeds 1-5000 of
// the five recorded plans, first mixed run found): the only real-run row with
// an excused and a kept loss in one run, 87 losses excused by the fsync rule
// and kept17085 kept, every one acked after pl.
func TestSeedFsyncEIOPlans(t *testing.T) {
	all := func(host.FaultEvent) bool { return true }
	pubOK := regexp.MustCompile(`(?m)^(\d+\.\d{9}) n\d+\.\d+\s+\| EV pub\.ok id=(\S+)$`)
	powerAt := regexp.MustCompile(`the power loss at (\d+\.\d{9})s dropped its unflushed pages`)
	lossID := regexp.MustCompile(`^ack-without-effect: "([^"]+)" \(scope "nsq"\)`)
	for _, c := range []struct {
		seed  uint64
		pl    string   // the power loss after the topic file's first failed fsync, as the trace prints it
		kept  []string // the losses that stay violations
		fsync bool     // the fsync rule excuses at least one loss
		run   uint64   // the run's seed when not the plan's (0: the plan's)
		fly   []string // the losses rule 1's in-flight form excuses, in the checker's order
	}{
		{15629, "7.833197920", nil, true, 0, nil},
		{16303, "11.640384051", nil, false, 0, nil},
		{16788, "10.812648554", nil, true, 0, nil},
		{17085, "5.959779209", kept17085, true, 731, nil},
		{16009, "9.265620303", nil, false, 1, nil},
		{17686, "4.796988673", kept17686, false, 0, nil},
	} {
		t.Run(fmt.Sprint(c.seed), func(t *testing.T) {
			seed, o := planOpts(t, fmt.Sprintf("seed%d.plan.json", c.seed), all)
			if c.run != 0 {
				seed = c.run
			}
			ctx, cancel := deadline(t, 60*time.Second, o)
			defer cancel()
			o.Ctx = ctx
			out, r := run(t, seed, o)
			tr := out.Result.Trace
			t.Logf("plan %d, seed %d: trace_sha256=%s %s", c.seed, seed, out.Result.TraceHash, r.Summary())
			if !bytes.Contains(tr, []byte(c.pl+" n0.")) {
				t.Fatalf("the trace has no line at the power loss %s s", c.pl)
			}
			okAt := map[string]string{}
			for _, m := range pubOK.FindAllSubmatch(tr, -1) {
				okAt[string(m[2])] = string(m[1])
			}
			before := func(a, b string) bool { return len(a) < len(b) || len(a) == len(b) && a < b }
			var kept []string
			for _, v := range checker.Texts(r.Violations) {
				m := lossID.FindStringSubmatch(v)
				if m == nil {
					t.Errorf("violation %s", v)
					continue
				}
				kept = append(kept, m[1])
				if !before(c.pl, okAt[m[1]]) {
					t.Errorf("%s kept, but acked at %s s, before the power loss at %s s", m[1], okAt[m[1]], c.pl)
				}
			}
			if fmt.Sprint(kept) != fmt.Sprint(c.kept) {
				t.Errorf("kept %v, want %v", kept, c.kept)
			}
			n := 0
			for _, e := range r.Excused {
				m := powerAt.FindStringSubmatch(e)
				if m == nil {
					continue
				}
				n++
				if id := lossID.FindStringSubmatch(e); id == nil || !before(okAt[id[1]], m[1]) {
					t.Errorf("fsync-excused loss not acked before its power loss: %s", e)
				}
			}
			t.Logf("plan %d: %d kept, %d excused by the fsync rule", c.seed, len(kept), n)
			if (n > 0) != c.fsync {
				t.Errorf("%d losses excused by the fsync rule, want any: %v", n, c.fsync)
			}
			var fly []string
			for _, e := range r.Excused {
				if !strings.Contains(e, "the first server kill since the pub.inv") {
					continue
				}
				id := lossID.FindStringSubmatch(e)
				if id == nil {
					t.Errorf("in-flight excuse with no loss id: %s", e)
					continue
				}
				fly = append(fly, id[1])
				inv, pl, ok, good := inFlightShape(tr, id[1])
				t.Logf("in-flight %s: pub.inv %s, power loss %s, pub.ok %s, shape %v", id[1], inv, pl, ok, good)
				if !good {
					t.Errorf("%s excused in flight without the shape: pub.inv %s, first kill %s, pub.ok %s", id[1], inv, pl, ok)
				}
			}
			if fmt.Sprint(fly) != fmt.Sprint(c.fly) {
				t.Errorf("in-flight excused %v, want %v", fly, c.fly)
			}
			if s := r.Stats; !s.Done || !s.Drained || len(r.Warnings) != 0 {
				t.Errorf("the run did not decide: %s %v", r.Summary(), r.Warnings)
			}
		})
	}
}

// inFlightShape reads rule 1's in-flight shape for op id from a one-server
// trace on its own, with no checker code: the id's first pub.inv, the first
// n0 kill strictly after it, and the id's pub.ok; good when that kill is a
// live power loss strictly before the pub.ok and no n0 process starts from
// the power loss to the pub.ok, both included.
func inFlightShape(tr []byte, id string) (inv, pl, ok string, good bool) {
	q := regexp.QuoteMeta(id)
	before := func(a, b string) bool { return len(a) < len(b) || len(a) == len(b) && a < b }
	if m := regexp.MustCompile(`(?m)^(\d+\.\d{9}) n\d+\.\d+\s+\| EV pub\.inv id=` + q + `$`).FindSubmatch(tr); m != nil {
		inv = string(m[1])
	}
	if m := regexp.MustCompile(`(?m)^(\d+\.\d{9}) n\d+\.\d+\s+\| EV pub\.ok id=` + q + `$`).FindSubmatch(tr); m != nil {
		ok = string(m[1])
	}
	if inv == "" || ok == "" {
		return inv, "", ok, false
	}
	power := false
	for _, m := range regexp.MustCompile(`(?m)^(\d+\.\d{9}) n0\.\d+\s+KILL(.*)$`).FindAllSubmatch(tr, -1) {
		if before(inv, string(m[1])) {
			pl, power = string(m[1]), string(m[2]) == " (power loss)"
			break
		}
	}
	if !power || !before(pl, ok) {
		return inv, pl, ok, false
	}
	for _, m := range regexp.MustCompile(`(?m)^(\d+\.\d{9}) n0\.\d+\s+spawn$`).FindAllSubmatch(tr, -1) {
		if at := string(m[1]); !before(at, pl) && !before(ok, at) {
			return inv, pl, ok, false
		}
	}
	return inv, pl, ok, true
}

// kept17686 is seed 17686's plan's kept losses at the fsync cost, in the
// checker's order (TestSeedFsyncEIOPlans).
var kept17686 = strings.Fields(`
c2-64 c1-64 c0-66 c0-67 c1-65 c2-65 c0-68 c1-66 c2-66 c0-69 c1-67 c0-70 c1-68 c2-67 c0-71 c0-72
c1-69 c2-68 c0-73 c1-70 c0-74 c2-69 c1-71 c0-75 c2-70 c1-72 c0-76 c2-71 c1-73 c0-77 c2-72 c1-74
c0-78 c2-73 c1-75 c0-79 c2-74 c1-76 c0-80 c2-75 c1-77 c0-81 c2-76 c1-78 c0-82 c2-77 c1-79 c0-83
c2-78 c1-80 c0-84 c1-81 c0-85 c2-79 c1-82 c0-86 c2-80 c1-83 c0-87 c2-81 c1-84 c2-82 c0-88 c1-85
c0-89 c2-83 c0-90 c1-86 c2-84 c0-91 c1-87 c2-85 c0-92 c1-88 c2-86 c0-93 c2-87 c0-94 c1-89 c2-88
c1-90 c2-89 c0-95 c1-91 c2-90 c1-92 c0-96 c2-91 c0-97 c2-92 c0-98 c1-93 c2-93 c0-99 c1-94 c2-94
c0-100 c1-95 c0-101 c1-96 c2-95 c0-102 c1-97 c2-96 c0-103 c1-98 c2-97 c0-104 c1-99 c2-98 c0-105
c2-99 c1-100 c0-106 c2-100 c1-101 c0-107 c1-102 c2-101 c1-103 c2-102 c0-108 c1-104 c2-103 c0-109
c1-105 c2-104 c2-105 c0-110 c1-106 c2-106 c0-111 c1-107 c2-107 c0-112 c1-108 c2-108 c0-113 c1-109
c2-109 c0-114 c1-110 c2-110 c1-111 c0-115 c2-111 c1-112 c0-116 c2-112 c1-113 c0-117 c2-113 c1-114
c0-118 c2-114 c1-115 c0-119 c2-115 c1-116 c1-117 c0-120 c1-118 c2-116 c0-121 c2-117 c0-122 c1-119
c2-118 c0-123 c1-120 c2-119 c0-124 c1-121 c0-125 c1-122 c2-120 c0-126 c2-121 c0-127 c1-123 c2-122
c0-128 c1-124 c2-123 c1-125 c1-126 c2-124 c0-129 c1-127 c2-125 c1-128 c0-130 c2-126 c1-129 c0-131
c2-127 c1-130 c2-128 c1-131 c2-129 c0-132 c1-132 c2-130 c0-133 c1-133 c2-131 c0-134 c2-132 c0-135
c2-133 c1-134 c2-134 c0-136 c1-135 c0-137 c1-136 c2-135 c0-138 c1-137 c2-136 c1-138 c0-139 c2-137
c1-139 c0-140 c2-138 c0-141 c2-139 c0-142 c1-140 c2-140 c1-141 c0-143 c2-141 c0-144 c2-142 c1-142
c2-143 c0-145 c2-144 c0-146 c1-143 c2-145 c0-147 c1-144 c2-146 c0-148 c1-145 c0-149 c1-146 c2-147
c0-150 c1-147 c2-148 c2-149 c1-148 c2-150 c0-151 c1-149 c0-152 c2-151 c1-150 c0-153 c2-152 c1-151
c0-154 c2-153 c1-152 c0-155 c2-154 c0-156 c2-155 c1-153 c2-156 c1-154 c2-157 c0-157 c1-155 c2-158
c0-158 c1-156 c2-159 c0-159 c1-157 c2-160 c0-160 c1-158 c0-161 c1-159 c2-161 c0-162 c2-162 c1-160
c0-163 c2-163 c1-161 c0-164 c2-164 c2-165 c1-162 c0-165 c2-166 c1-163 c1-164 c2-167 c0-166 c1-165
c2-168 c0-167 c1-166 c2-169 c0-168 c1-167 c2-170 c0-169 c1-168 c2-171 c0-170 c1-169 c2-172 c0-171
c1-170 c0-172 c2-173 c1-171 c0-173 c1-172 c2-174 c0-174 c1-173 c2-175 c0-175 c2-176 c1-174 c0-176
c2-177 c1-175 c0-177 c2-178 c1-176 c0-178 c2-179 c1-177 c0-179 c2-180 c0-180 c1-178 c2-181 c0-181
c2-182 c1-179 c0-182 c2-183 c1-180 c0-183 c2-184 c1-181 c0-184 c2-185 c1-182 c0-185 c2-186 c1-183
c0-186 c2-187 c1-184
`)

// kept17085 is seed 17085's plan's kept losses at the run seed 731 (job
// nsqmix-scan3), in the checker's order (TestSeedFsyncEIOPlans).
var kept17085 = strings.Fields(`
c0-110 c2-113 c1-117 c0-111 c1-118 c0-112 c2-114 c0-113 c2-115 c1-119 c0-114 c2-116 c1-120 c0-115
c1-121 c0-116 c1-122 c2-117 c0-117
`)

// Seed 17387's recorded plan (testdata/seed17387.plan.json, sweep
// sw-nsq-eio10x-1114 chunk 2): n0.0 fails the data dir's mkdir on an injected
// EIO at 0 s and exits 1, and the plan's first power loss (10.151931158 s,
// 1.964059641 s long) brings n0.1 up only after the client's end line
// ("CLIENT DONE puts 3 acked 0"). No server served, so the run is
// inconclusive under the startupEIO class (rule S, plan nsq-excuse-gaps-1115
// item 4), not a vacuous-run violation; the mkdir exit stays excused. On the
// checker before rule S it had two violations: the vacuous run and the
// guest's unmatched no-acked-put harness ack.
func TestSeed17387Plan(t *testing.T) {
	seed, o := planOpts(t, "seed17387.plan.json", func(host.FaultEvent) bool { return true })
	ctx, cancel := deadline(t, 60*time.Second, o)
	defer cancel()
	o.Ctx = ctx
	out, r := run(t, seed, o)
	t.Logf("seed %d: trace_sha256=%s %s", seed, out.Result.TraceHash, r.Summary())
	if len(r.Violations) != 0 || len(r.Warnings) != 1 || !strings.HasPrefix(r.Warnings[0], "startup failed on an injected EIO: ") {
		t.Fatalf("want inconclusive (startup failed on an injected EIO) only; got %s / %v / %v", r.Summary(), r.Violations, r.Warnings)
	}
	if len(r.Excused) != 1 || !strings.Contains(r.Excused[0], "n0.0 could not create its data directory /data") {
		t.Fatalf("want the one mkdir exit excused; got %v", r.Excused)
	}
}

// loadedRestarts on hand-made traces: each incarnation after the first creation
// is judged once, by whichever of its channel line and its first client line
// comes first; incarnations before the first creation are never judged.
func TestLoadedRestarts(t *testing.T) {
	const (
		spawn0  = "1.000000000 n0.0  spawn"
		create0 = "2.000000000 n0.0  | nsqd INFO: TOPIC(t): new channel(ch)"
		client0 = "1.500000000 n0.0  | nsqd INFO: TCP: new client(10.0.0.2:1)"
	)
	inc := func(k int, lines ...string) []string {
		var out []string
		for _, l := range lines {
			out = append(out, fmt.Sprintf("%d.000000000 n0.%d  %s", 10+k, k, l))
		}
		return out
	}
	spawn, create, client := "spawn", "| nsqd INFO: TOPIC(t): new channel(ch)", "| nsqd INFO: TCP: new client(10.0.0.2:2)"
	cases := []struct {
		name   string
		lines  []string
		loaded int
		late   int
	}{
		{"first incarnation, client before its channel: not judged", []string{spawn0, client0, create0}, 0, 0},
		{"restart loads before its client", append([]string{spawn0, create0}, inc(1, spawn, create, client)...), 1, 0},
		{"restart's client before its channel", append([]string{spawn0, create0}, inc(1, spawn, client, create)...), 0, 1},
		{"two restarts, the last one late (walk, last-only)", append(append([]string{spawn0, create0}, inc(1, spawn, create, client)...), inc(2, spawn, client, create)...), 1, 1},
		{"two restarts, the first one late (walk, first-only)", append(append([]string{spawn0, create0}, inc(1, spawn, client, create)...), inc(2, spawn, create, client)...), 1, 1},
		{"a restart killed before either line", append([]string{spawn0, create0}, inc(1, spawn)...), 0, 0},
		{"client node lines are ignored", []string{spawn0, create0, "11.000000000 n1.0  spawn", "11.500000000 n1.0  | nsqd INFO: TCP: new client(x)"}, 0, 0},
	}
	for _, c := range cases {
		loaded, late := loadedRestarts([]byte(strings.Join(c.lines, "\n")))
		if loaded != c.loaded || len(late) != c.late {
			t.Errorf("%s: loaded %d late %v, want %d and %d late", c.name, loaded, late, c.loaded, c.late)
		}
	}
}

// A consume that gives up is inconclusive, never a violation. Seed 1098 of the
// sweep row timed out with one acked message missing after a slow disk broke
// the consumer's connection and nsqd failed to sync the channel's metadata (on
// 17aafc55 it was violating: ack-without-effect, harness-incomplete). With the
// stock startup (start) 1098 decides (one loss, excused by an EIO put drop),
// and with the 30 s window (nsqadapter.DumpWindow) seeds 1098 and 1330 decide
// too (1330 drained within 30 s on the branch agent/nsq-dumpwin experiment),
// so the case is seed 5334 of the same row: the consume window times out
// with acked messages and nothing received (369 acked, recv 0, the dump
// undecided at 42 s), an inconclusive run, not a violation. Seed 69 had this
// shape at stream layout 3 until an fsync cost 1 ms of virtual time (nsqd
// died on an injected EIO in its startup metadata step, "disk: EIO rename
// data/nsqd.dat.<n>.tmp data/nsqd.dat", and never came back); with the cost
// it drains (ok, 371 acked). 5334 is the lowest seed of the row with this
// shape with the cost (jobs f2-scanB, seeds 1-2000, none, and f2-scanC,
// 2001-12000: 5334 and 11657; the same search as streams4-c5a-scan-nsq, which
// gives 69 alone in 1-2000 on the code before the cost, job f2-scanD), and
// defers no kill.
// (Seed 2640 had this shape before the disk's early writeback added a draw to
// the disk's stream; it now drains.
// Seed 932 had it until a kill that finds the process in an fsync waited for
// the fsync: its 4.243 s kill now dies at 4.276 s and the consume decides.
// Seed 1964 had it until stream layout 2, and 1089 (streams3f5-nsq-s1) until
// the network's drop coin left the net stream at stream layout 3, where it
// decides ok.)
func TestUndecidedIsInconclusive(t *testing.T) {
	const seed = 5334
	o := sweepOpts(t)
	ctx, cancel := deadline(t, 60*time.Second, o)
	defer cancel()
	o.Ctx = ctx
	_, r := run(t, seed, o)
	if !r.OK() || !r.Stats.DumpFailed || r.Stats.AckedSeen == 0 || len(r.Warnings) == 0 || !strings.HasPrefix(r.Warnings[0], "consume undecided: ") {
		t.Fatalf("seed %d: want inconclusive (consume undecided) on acked messages; got %s / %v", seed, r.Summary(), r.Violations)
	}
}

// The stuck class on a real run, end to end: seed 660 of the sweep row decides
// "consume stuck" — the guest's watch (its backlog held non-zero and unmoving
// for the stuck window), the state line it prints, and the checker's own
// inconclusive class for that line, with every warning under the "consume
// stuck" prefix and none under "consume undecided". This pins the format
// contract between the real guest and the real checker: the checker tests on a
// hand-written line cannot see the guest reformatting it (a guest that returns
// "timeout", or prints a detail the checker reads as malformed, fails here).
// Seed 1977 had this shape before the disk's early writeback added a draw to
// the disk's stream (it now drains); 1510 had it until stream layout 2, where
// it drains (ok, 160 acked). 660 was the lowest seed of the row with this
// shape at layout 2 (streams3f5-nsq-s1): one kill, and the client declared
// the consume stuck at 16.146 s with 486 of its 487 acked publishes received.
// Under the fsync cost (PR 1723: an fsync costs 1 ms of virtual time under
// ext4) 660 drains (ok, 454 acked), and no seed of the row has the shape in
// 1-9000 (jobs fb4-scan-stuck, fb5-scan-a and fb5-scan-b, pg, 3000 runs
// each: 77, 86 and 83 end consume undecided, 13, 12 and 15 drain with
// ack-without-effect losses, the other 2910, 2902 and 2902 drain clean), so
// the test skips, its checks unchanged, until a wider scan or a recorded
// plan finds the shape.
func TestStuckSeedDecidesStuck(t *testing.T) {
	t.Skip("no seed 1-9000 of the sweep row ends in the consume stuck class under the fsync cost (jobs fb4-scan-stuck, fb5-scan-a, fb5-scan-b); the checks below wait for a seed with the shape")
	const seed = 660
	o := sweepOpts(t)
	ctx, cancel := deadline(t, 60*time.Second, o)
	defer cancel()
	o.Ctx = ctx
	out, r := run(t, seed, o)
	if !r.OK() {
		t.Fatalf("seed %d: want ok (inconclusive), got %s / %v", seed, r.Summary(), r.Violations)
	}
	const stuckClass = "consume stuck: "
	if r.Stats.Drained || len(r.Warnings) == 0 || !hasClassPrefix(r.Warnings, stuckClass) {
		t.Fatalf("seed %d: want the consume stuck class; got %s / %v", seed, r.Summary(), r.Warnings)
	}
	for _, w := range r.Warnings {
		if !strings.HasPrefix(w, stuckClass) {
			t.Errorf("seed %d: warning outside the stuck class: %q", seed, w)
		}
	}
	if !bytes.Contains(out.Result.Trace, []byte("CLIENT dump stuck depth=")) {
		t.Errorf("seed %d: no stuck state line in the trace", seed)
	}
}

// hasClassPrefix reports whether every warning carries the prefix.
func hasClassPrefix(warnings []string, prefix string) bool {
	saw := false
	for _, w := range warnings {
		if strings.HasPrefix(w, prefix) {
			saw = true
		} else {
			return false
		}
	}
	return saw
}

// Record (NSQ_RECORD=<dir>; off by default): writes the traces the checker's
// tests use as fixtures, one real run per case.
func TestRecordFixtures(t *testing.T) {
	dir := os.Getenv("NSQ_RECORD")
	if dir == "" {
		t.Skip("set NSQ_RECORD=<dir> to record fixtures")
	}
	membuf := opts(t, 4, "kill=3")
	membuf.Bugs = "membuf"
	seed17387, o17387 := planOpts(t, "seed17387.plan.json", func(host.FaultEvent) bool { return true })
	cases := []struct {
		name string
		seed uint64
		o    sim.RaftOptions
	}{
		{"faultfree", 1, opts(t, 0, "")},
		{"kill-clean", 1, opts(t, 4, "kill=3")},
		{"membuf-kill", 1, membuf},
		// Sweep-row seeds (job nsq488-sw1, this guest): 1020 lost an acked message
		// to an injected EIO that nsqd logged as a failed put in the consume
		// window; 1092 stalled nsqd's guid generator after a clock step; 1104 lost
		// one to a process kill (writePos < file size at the recovery); 1009 lost
		// one acked just before a power loss; 1023 lost its queue to an EIO on the
		// metadata read after a power loss; 1098's consume did not decide.
		{"eio-putdrop", 1020, sweepOpts(t)},
		{"clock-stall", 1092, sweepOpts(t)},
		{"kill-window-loss", 1104, sweepOpts(t)},
		{"power-loss", 1009, sweepOpts(t)},
		{"meta-eio", 1023, sweepOpts(t)},
		{"consume-undecided", 1098, sweepOpts(t)},
		// The stock startup (this guest's start) on an injected EIO: 1165's
		// PersistMetadata write and 1282's fsync of nsqd.dat's tmp file fail,
		// and nsqd exits 1 before Main (job nsqr2-a1). 5851's EIO lands on the
		// data dir's mkdir, the first startup step (job nsqexc-cap).
		{"meta-persist-eio", 1165, sweepOpts(t)},
		{"meta-sync-eio", 1282, sweepOpts(t)},
		// Seed 10808's power loss cut the topic queue's last record; the ext4
		// profile kept the file's size past the written prefix over zero
		// chunks, and the restart delivered the zero-filled record (a
		// phantom, excused; re-recorded on the page-grain torn crash). The
		// late-writeback phase draw (disk/writeback.go) shifted the disk's
		// stream after this recording: under the current disk model seed
		// 10808 gives no phantom, so a re-record needs another seed (none in
		// 1:34000 under sweepOpts, and none since the ext4 own-fsync rule
		// under the option sets targets/nsq's TestCheckExcusesTheTornPhantomUnderTheRunsNet names).
		{"torn-phantom", 10808, sweepOpts(t)},
		{"mkdir-eio", 5851, sweepOpts(t)},
		// Seed 17387's recorded plan (sweep sw-nsq-eio10x-1114): n0.0 fails
		// the data dir's mkdir at 0 s, and the first power loss restarts it
		// only after the client's end line, so nothing was acked.
		{"startup-eio-vacuous", seed17387, o17387},
	}
	for _, c := range cases {
		out, err := scenario.Run(wasm, c.seed, c.o)
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, c.name+".trace")
		if err := os.WriteFile(p, out.Result.Trace, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: %d bytes: %s", c.name, len(out.Result.Trace), check.Check(out.Result.Trace, check.Config{Servers: 1, Net: scenario.Config(c.seed, out.Options).Net}).Summary())

	}
}
