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
	_, cancel := deadline(t, time.Minute, o)
	defer cancel()
	warm := c.Compiles()
	if warm == 0 {
		t.Fatal("deadline compiled nothing: the run under it would compile inside the deadline")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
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
	p, err := host.ParsePlan(b)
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
// rule 1 does not excuse) keeps no loss acked before pl; 17085 keeps its six
// acked after its second power loss (9.769085044 s: three acks the client
// logged 41 ms after it, three into the file n0.3 reopened, past the hole),
// which the fsync rule never excuses. The B1 controls (16009, 17686) keep
// exactly their losses acked after that power loss, the restart writing
// past the hole. Every loss the fsync rule excuses was acked before the
// power loss it names, and every loss kept was acked after pl.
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
	}{
		{15629, "7.833197920", nil, true},
		{16303, "11.640384051", nil, true},
		{16788, "10.812648554", nil, true},
		{17085, "5.959779209", []string{"c2-120", "c0-119", "c1-126", "c2-121", "c0-120", "c1-127"}, true},
		{16009, "9.265620303", []string{
			"c2-39", "c0-38", "c1-37", "c2-40", "c0-39", "c1-38", "c2-41", "c1-39", "c2-42", "c0-40", "c1-40", "c2-43", "c0-41", "c1-41", "c0-42", "c0-43", "c2-44", "c1-42", "c2-45", "c1-43", "c2-46", "c1-44", "c0-44", "c2-47", "c1-45", "c0-45", "c2-48", "c1-46", "c0-46", "c2-49"}, false},
		{17686, "4.796988673", []string{"c0-177"}, false},
	} {
		t.Run(fmt.Sprint(c.seed), func(t *testing.T) {
			seed, o := planOpts(t, fmt.Sprintf("seed%d.plan.json", c.seed), all)
			ctx, cancel := deadline(t, 60*time.Second, o)
			defer cancel()
			o.Ctx = ctx
			out, r := run(t, seed, o)
			tr := out.Result.Trace
			t.Logf("seed %d: trace_sha256=%s %s", c.seed, out.Result.TraceHash, r.Summary())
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
			if (n > 0) != c.fsync {
				t.Errorf("%d losses excused by the fsync rule, want any: %v", n, c.fsync)
			}
			if s := r.Stats; !s.Done || !s.Drained || len(r.Warnings) != 0 {
				t.Errorf("the run did not decide: %s %v", r.Summary(), r.Warnings)
			}
		})
	}
}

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
// so the case is seed 1964 of the same row: nsqd died on an injected EIO in
// its startup metadata step and never came back (an excused restart failure),
// so nothing is left to drain and the window times out with a dead server
// (n0.2 spawns at 8.416 s, "disk: EIO rename data/nsqd.dat.<n>.tmp
// data/nsqd.dat", "exit 1"; the dump times out at 42 s, 271 acked). (Seed
// 2640 had this shape before the disk's early writeback added a draw to the
// disk's stream; it now drains. Seed 932 had it until a kill that finds the
// process in an fsync waited for the fsync: its 4.243 s kill now dies at
// 4.276 s and the consume decides. 1964 is the first seed of this shape in
// seeds 1:1964 of the row now; 156 of those seeds defer a kill, 1964 none.)
func TestUndecidedIsInconclusive(t *testing.T) {
	const seed = 1964
	o := sweepOpts(t)
	ctx, cancel := deadline(t, 60*time.Second, o)
	defer cancel()
	o.Ctx = ctx
	_, r := run(t, seed, o)
	if !r.OK() || !r.Stats.DumpFailed || r.Stats.AckedSeen == 0 || len(r.Warnings) == 0 || !strings.HasPrefix(r.Warnings[0], "consume undecided: ") {
		t.Fatalf("seed %d: want inconclusive (consume undecided) on acked messages; got %s / %v", seed, r.Summary(), r.Violations)
	}
}

// The stuck class on a real run, end to end: seed 1510 of the sweep row decides
// "consume stuck" — the guest's watch (its backlog held non-zero and unmoving
// for the stuck window), the state line it prints, and the checker's own
// inconclusive class for that line, with every warning under the "consume
// stuck" prefix and none under "consume undecided". This pins the format
// contract between the real guest and the real checker: the checker tests on a
// hand-written line cannot see the guest reformatting it (a guest that returns
// "timeout", or prints a detail the checker reads as malformed, fails here).
// Seed 1977 had this shape before the disk's early writeback added a draw to
// the disk's stream (it now drains); 1510 was found in seeds 1:3658 of the row
// on the current disk model, with 862, 3458 and 3563.
func TestStuckSeedDecidesStuck(t *testing.T) {
	const seed = 1510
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
