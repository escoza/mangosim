package sim

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/finals"
	"go.escoza.com/mangosim/shard"
)

var testCache string

// TestMain gives the process a compile cache of its own (sim.Run would
// otherwise use the user's cache dir).
func TestMain(m *testing.M) {
	d, err := os.MkdirTemp("", "mangosim-sim-cache-")
	if err != nil {
		panic(err)
	}
	testCache = d
	if os.Getenv("MANGOSIM_SPIN_HELPER") == "" {
		os.Setenv("MANGOSIM_CACHE", d)
	}
	code := m.Run()
	os.RemoveAll(d)
	os.Exit(code)
}

// recorder is a TB that records instead of failing, so a test can look at the
// failure output of a sweep that is supposed to fail.
type recorder struct {
	name string
	logs []string
	errs []string
}

func (r *recorder) Helper()      {}
func (r *recorder) Name() string { return r.name }
func (r *recorder) Logf(f string, a ...any) {
	r.logs = append(r.logs, fmt.Sprintf(f, a...))
}
func (r *recorder) Errorf(f string, a ...any) { r.errs = append(r.errs, fmt.Sprintf(f, a...)) }

// kv returns the spike's 3-node replicated KV (../guest) as a scenario.
func kv(fixed bool) Scenario {
	return Scenario{
		Guest: "../guest", Nodes: 3, Partitions: 1, Kills: 1,
		Args: func(id int) []string {
			a := []string{"-id", fmt.Sprint(id)}
			if fixed {
				a = append(a, "-fixed")
			}
			return a
		},
		Check: []Check{Converge},
	}
}

func env(t *testing.T, seeds string) string {
	out := t.TempDir()
	t.Setenv("MANGOSIM_OUT", out)
	t.Setenv("MANGOSIM_SEEDS", seeds)
	t.Setenv("MANGOSIM_J", "4")
	t.Setenv("MANGOSIM_REPLAY", "")
	return out
}

// The kv example with the fix passes under faults, like any other go test.
func TestRunPassesOnFixedKV(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and sweeps")
	}
	out := env(t, "1:40")
	s := kv(true)
	s.Name = "kv-fixed"
	Run(t, s)
	b, err := os.ReadFile(filepath.Join(out, "kv-fixed", "shard.json"))
	if err != nil || !strings.Contains(string(b), `"runs": 40`) || !strings.Contains(string(b), `"bad_seeds": []`) {
		t.Fatalf("shard.json: %v %s", err, b)
	}
	if _, err := os.Stat(filepath.Join(out, "kv-fixed", "fail")); err == nil {
		t.Fatal("a clean sweep wrote fail/")
	}
}

// The buggy build fails, prints a replay command, writes the artifacts, and
// the printed replay reproduces the trace byte for byte and fails again,
// hashing the module once (host.Load; exec speed PR 3).
func TestRunFailsOnBuggyKVWithReplay(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and sweeps")
	}
	out := env(t, "1:40")
	s := kv(false)
	s.Name = "kv-buggy"
	rec := &recorder{name: "TestKV/buggy"}
	Run(rec, s)
	if len(rec.errs) != 1 {
		t.Fatalf("want one Errorf, got %d: %q (logs %q)", len(rec.errs), rec.errs, rec.logs)
	}
	msg := rec.errs[0]
	for _, want := range []string{`scenario "kv-buggy"`, "did not converge", "replay: cd ", " && MANGOSIM_REPLAY=", "go test", "-run '^TestKV$/^buggy$'", "mangosim view "} {
		if !strings.Contains(msg, want) {
			t.Errorf("failure message lacks %q:\n%s", want, msg)
		}
	}
	lines := strings.Split(msg, "\n")
	shrinkLines := 0
	for i, l := range lines {
		if !strings.HasPrefix(l, "    view:   mangosim view ") {
			continue
		}
		tr := strings.TrimPrefix(l, "    view:   mangosim view ")
		want := "    shrink: " + shrinkLine(tr)
		if !filepath.IsAbs(tr) || i+1 >= len(lines) || lines[i+1] != want {
			t.Errorf("shrink line after %q: want %q\n%s", l, want, msg)
		}
		shrinkLines++
	}
	if shrinkLines == 0 {
		t.Errorf("failure message lacks a shrink line:\n%s", msg)
	}
	// The artifacts of the first failing seed.
	ents, err := os.ReadDir(filepath.Join(out, "kv-buggy", "fail"))
	if err != nil || len(ents) == 0 {
		t.Fatalf("no fail/ dir: %v", err)
	}
	dir := filepath.Join(out, "kv-buggy", "fail", ents[0].Name())
	for _, f := range []string{"trace.txt", "faults.json", "report.txt"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("missing %s: %v", f, err)
		}
	}
	// D9: each violating seed's record names its disk models; a clean one
	// carries no label.
	sum, err := os.ReadFile(filepath.Join(out, "kv-buggy", "summary.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	labelled := 0
	for _, line := range strings.Split(strings.TrimSpace(string(sum)), "\n") {
		bad := strings.Contains(line, `"violations":`) && !strings.Contains(line, `"violations":0`)
		if has := strings.Contains(line, `"disk_model":"fsync=posix torn=`); has != bad {
			t.Fatalf("violating %v, disk_model %v: %s", bad, has, line)
		} else if has {
			labelled++
		}
	}
	if labelled == 0 {
		t.Fatalf("no labelled violating seed in summary.jsonl:\n%s", sum)
	}
	// Replay it, in-process, the way the printed command does. Every outcome
	// is also written to MANGOSIM_REPLAY_STATUS as its mangosim replay exit code.
	status := filepath.Join(t.TempDir(), "status")
	t.Setenv("MANGOSIM_REPLAY_STATUS", status)
	replayAs := func(s Scenario, trace string) (*recorder, string) {
		t.Helper()
		os.Remove(status)
		t.Setenv("MANGOSIM_REPLAY", trace)
		rr := &recorder{name: "TestKV/buggy"}
		Run(rr, s)
		b, _ := os.ReadFile(status)
		return rr, string(b)
	}
	trace := filepath.Join(dir, "trace.txt")
	n := host.ModuleHashes() // a replay hashes the module once: host.Load; the header check and the re-run take the Module
	rr, st := replayAs(s, trace)
	joined := strings.Join(rr.logs, "\n")
	if !strings.Contains(joined, "reproduces") || len(rr.errs) != 1 || !strings.Contains(rr.errs[0], "did not converge") ||
		!strings.Contains(rr.errs[0], "REPRODUCED the failure") || st != "1 identical-violating\n" {
		t.Fatalf("replay did not reproduce the failure: logs %q errs %q status %q", rr.logs, rr.errs, st)
	}
	if got := host.ModuleHashes() - n; got != 1 {
		t.Fatalf("the replay hashed the module %d times, want 1 (host.Load in the replay; a hash in its header check or its re-run would count here)", got)
	}
	// The same trace without the check that fires: identical and clean, the
	// test passes (status 0).
	clean := s
	clean.Check = nil
	if rr, st := replayAs(clean, trace); len(rr.errs) != 0 || st != "0 identical\n" {
		t.Fatalf("clean replay: errs %q status %q", rr.errs, st)
	}
	// A different guest build is refused, naming the field (status 2).
	raw, _ := os.ReadFile(trace)
	h, body, _ := host.ReadTraceFile(raw, host.TraceForView)
	hb := h
	hb.GuestSHA256 = strings.Repeat("0", 64)
	bad := filepath.Join(t.TempDir(), "trace.txt")
	os.WriteFile(bad, hb.Marshal(body), 0o644)
	if rr, st := replayAs(s, bad); len(rr.errs) != 1 || !strings.Contains(rr.errs[0], "refusing to replay") || !strings.Contains(rr.errs[0], "guest_sha256") || st != "2 refused\n" {
		t.Fatalf("mismatched guest not refused: %q status %q", rr.errs, st)
	}
	// A trace of stream layout 1 (a 0.1.x recording, no streams key) is
	// refused before the run starts (status 2), with the layout message.
	h1 := h
	h1.Streams = 0
	old := filepath.Join(t.TempDir(), "trace.txt")
	os.WriteFile(old, h1.Marshal(body), 0o644)
	if rr, st := replayAs(s, old); len(rr.errs) != 1 || !strings.Contains(rr.errs[0], "random-stream layout 1 (mangosim 0.1.x)") || st != "2 refused\n" {
		t.Fatalf("layout 1 trace not refused: %q status %q", rr.errs, st)
	}
	// A body the run does not produce: DIFFERS (status 3).
	tampered := filepath.Join(t.TempDir(), "trace.txt")
	os.WriteFile(tampered, h.Marshal(append([]byte("0.000000000 sim tampered\n"), body...)), 0o644)
	if rr, st := replayAs(s, tampered); len(rr.errs) != 1 || !strings.Contains(rr.errs[0], "DIFFERS") || st != "3 differs\n" {
		t.Fatalf("tampered trace: %q status %q", rr.errs, st)
	}
	// A body edited under its header (here truncated by one line): the file
	// is damaged, not the run, so it is REFUSED (status 2), never DIFFERS.
	cut := filepath.Join(t.TempDir(), "trace.txt")
	os.WriteFile(cut, raw[:bytes.LastIndexByte(raw[:len(raw)-1], '\n')+1], 0o644)
	if rr, st := replayAs(s, cut); len(rr.errs) != 1 || !strings.Contains(rr.errs[0], "trace body does not match its header") || st != "2 refused\n" {
		t.Fatalf("truncated trace: %q status %q", rr.errs, st)
	}
	// A host that differs is a warning, not a refusal. Identical trace: the
	// violation is reported, but not as "REPRODUCED" or "as recorded" (the
	// checks run in this host, so they were not compared with the recording).
	hh := h
	hh.Host = "exe:000000000000"
	hostTrace := filepath.Join(t.TempDir(), "trace.txt")
	os.WriteFile(hostTrace, hh.Marshal(body), 0o644)
	rr, st = replayAs(s, hostTrace)
	if joined := strings.Join(rr.logs, "\n"); !strings.Contains(joined, "warning: this mangosim differs") || !strings.Contains(joined, "despite the change (host changed from exe:000000000000 to ") ||
		len(rr.errs) != 1 || !strings.Contains(rr.errs[0], host.ReplayChecksNote) || !strings.Contains(rr.errs[0], "did not converge") ||
		strings.Contains(rr.errs[0], "REPRODUCED") || strings.Contains(rr.errs[0], "as it did then") || st != "1 identical-violating\n" {
		t.Fatalf("host changed, identical: logs %q errs %q status %q", rr.logs, rr.errs, st)
	}
	// The same with the check removed: identical and clean (status 0).
	if rr, st := replayAs(clean, hostTrace); len(rr.errs) != 0 || st != "0 identical\n" {
		t.Fatalf("host changed, clean: errs %q status %q", rr.errs, st)
	}
	// A host change and a body the run does not produce: NOT REPRODUCED, may
	// be mangosim's doing (status 3).
	hostTampered := filepath.Join(t.TempDir(), "trace.txt")
	os.WriteFile(hostTampered, hh.Marshal(append([]byte("0.000000000 sim tampered\n"), body...)), 0o644)
	if rr, st := replayAs(s, hostTampered); len(rr.errs) != 1 || !strings.Contains(rr.errs[0], "NOT REPRODUCED") || !strings.Contains(rr.errs[0], "so this may be a mangosim behaviour change") || st != "3 differs\n" {
		t.Fatalf("host changed, differs: %q status %q", rr.errs, st)
	}
	// MANGOSIM_STRICT_HOST turns the host change back into a refusal (status 2).
	t.Setenv(host.StrictHostEnv, "1")
	if rr, st := replayAs(s, hostTrace); len(rr.errs) != 1 || !strings.Contains(rr.errs[0], "refusing to replay") || !strings.Contains(rr.errs[0], "host: trace has exe:000000000000") || st != "2 refused\n" {
		t.Fatalf("strict host: %q status %q", rr.errs, st)
	}
	t.Setenv(host.StrictHostEnv, "")
	// No such file: refused (status 2).
	if rr, st := replayAs(s, filepath.Join(t.TempDir(), "nope.txt")); len(rr.errs) != 1 || st != "2 refused\n" {
		t.Fatalf("missing trace: %q status %q", rr.errs, st)
	}
}

func TestLinesAndChecks(t *testing.T) {
	trace := "0.000000000 sim   plan partition [1] 0s..1s\n" +
		"0.100000000 n0.0  | EFFECT a\n" +
		"0.200000000 n1.0  | ACK a\n" +
		"0.300000000 n0.0  | EFFECT b\n" +
		"1.250000001 n0.1  | EFFECT a\n" +
		"1.300000000 n2.0  exit 2\n" +
		"1.300000000 n1.0  exit 137\n" +
		"1.400000000 n1.1  | VIOLATION bad thing\n"
	r := &Result{Seed: 1, Result: &host.Result{Trace: []byte(trace)}}
	ls := r.Lines("EFFECT ")
	if len(ls) != 3 || ls[2].Node != 0 || ls[2].Inc != 1 || ls[2].At != 1250000001*time.Nanosecond || ls[2].Text != "EFFECT a" {
		t.Fatalf("Lines: %+v", ls)
	}
	v := AtMostOnce("EFFECT ")(r)
	if len(v) != 1 || !strings.Contains(v[0], `"EFFECT a" applied 2 times`) {
		t.Fatalf("AtMostOnce: %q", v)
	}
	b := builtin(r)
	if len(b) != 2 || !strings.Contains(b[0], "n2.0 crashed (exit 2)") || !strings.Contains(b[1], "bad thing") {
		t.Fatalf("builtin: %q", b)
	}
	if v := Converge(&Result{Result: &host.Result{}}); v != nil {
		t.Fatalf("Converge on a converged run: %q", v)
	}
	if v := Converge(&Result{Final: map[int]string{0: "x", 1: "y"}, Diverged: true}); len(v) != 1 || !strings.Contains(v[0], `n0="x" n1="y"`) {
		t.Fatalf("Converge: %q", v)
	}
	child := &Result{Seed: 1, Result: &host.Result{Trace: []byte("0.100000000 n0.0  | FINAL x\n0.200000000 n1.0  | FINAL x\n0.300000000 n0.0/p4  | FINAL y\n")}}
	child.Final, child.Diverged = finals.Of(child.Trace, 2)
	if v := Converge(child); v != nil {
		t.Fatalf("a child process's FINAL line is not its node's: %q", v)
	}
}

// TestConvergeNodesPlumbing drives runCfg -> Converge at node counts other
// than 3: a 2-node run converges (no violation), a 4-node run whose node 3
// prints no FINAL line does not, and a runCfg with Nodes 0 (host.Run's
// default, 3) reads the node count the host used. The finals fill must take
// the run's count: a literal 3 or the caller's raw c.Nodes flips a row.
func TestConvergeNodesPlumbing(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and runs it")
	}
	wasm := buildTestGuest(t, "./testdata/finalsguest")
	mod := host.Load(wasm)
	s := Scenario{
		Guest: "./testdata/finalsguest", Stop: 2 * time.Second, Timeout: 30 * time.Second,
		Args:  func(id int) []string { return []string{"-id", fmt.Sprint(id)} },
		Check: []Check{Converge},
	}
	s.Nodes = 2
	r2, viol2, _, err := s.runOne(mod, 1)
	if err != nil || r2 == nil {
		t.Fatalf("2 nodes: %v", err)
	}
	if len(viol2) != 0 || r2.Diverged {
		t.Fatalf("2 nodes, both FINAL lines equal: diverged=%v, violations %q", r2.Diverged, viol2)
	}
	s4 := s
	s4.Nodes = 4
	r4, viol4, _, err := s4.runOne(mod, 1)
	if err != nil || r4 == nil {
		t.Fatalf("4 nodes: %v", err)
	}
	if !r4.Diverged || len(viol4) != 1 || !strings.Contains(viol4[0].String(), "did not converge") {
		t.Fatalf("4 nodes, node 3 has no FINAL line: diverged=%v, violations %q", r4.Diverged, viol4)
	}
	c := s.config(1)
	c.Nodes = 0 // the host's default, 3
	r0, viol0, _, err := s.runCfg(mod, c)
	if err != nil || r0 == nil {
		t.Fatalf("nodes 0: %v", err)
	}
	if r0.Nodes != 3 || len(viol0) != 0 || r0.Diverged {
		t.Fatalf("nodes 0 (host default 3), all FINAL lines equal: Result.Nodes=%d, diverged=%v, violations %q", r0.Nodes, r0.Diverged, viol0)
	}
}

func TestEnvOptions(t *testing.T) {
	t.Setenv("MANGOSIM_SEEDS", "5:9")
	t.Setenv("MANGOSIM_J", "3")
	t.Setenv("MANGOSIM_OUT", "/x/out")
	o, err := EnvOptions()
	if err != nil || o.A != 5 || o.B != 9 || o.Jobs != 3 || o.Out != "/x/out" {
		t.Fatalf("%+v %v", o, err)
	}
	for _, bad := range []struct {
		key  string // the env var to set
		val  string // the value set for it
		want string // the exact error EnvOptions must return
	}{
		{"MANGOSIM_SEEDS", "9:5", `bad MANGOSIM_SEEDS "9:5" (want a:b)`},
		{"MANGOSIM_SEEDS", "5:7x", `bad MANGOSIM_SEEDS "5:7x" (want a:b)`},
		{"MANGOSIM_SEEDS", "x", `bad MANGOSIM_SEEDS "x" (want a:b)`},
		{"MANGOSIM_J", "0", `bad MANGOSIM_J "0"`},
	} {
		t.Setenv("MANGOSIM_SEEDS", "1:2")
		t.Setenv("MANGOSIM_J", "1")
		t.Setenv(bad.key, bad.val)
		if _, err := EnvOptions(); err == nil || err.Error() != bad.want {
			t.Errorf("%s=%s: err %v, want %q", bad.key, bad.val, err, bad.want)
		}
	}
}

func TestFlatBackendLayout(t *testing.T) {
	dir := t.TempDir()
	// Reuse the shard runner's key shape: <target>/<image>/<shard>/<rest>.
	b := flat{inner: shard.DirBackend{Root: dir}}
	if err := b.Put(context.Background(), "sim/local/1-3-abc/fail/2/trace.txt", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "fail", "2", "trace.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Get(context.Background(), "sim/local/1-3-abc/shard.json"); err == nil {
		t.Fatal("missing shard.json found")
	}
	if err := b.DeletePrefix(context.Background(), "sim/local/1-3-abc/"); err != nil {
		t.Fatal(err)
	}
	keys, _ := b.List(context.Background(), "sim/local/1-3-abc/")
	if len(keys) != 1 || keys[0] != "sim/local/1-3-abc/fail/2/trace.txt" {
		t.Fatalf("List: %q", keys)
	}
}

func TestTestCommand(t *testing.T) {
	got := testCommand(&recorder{name: "TestA/b c"})
	want := `go test ./sim -run '^TestA$/^b c$' -count=1`
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

// spinScenario is testdata/spin (../host/testdata/spin): odd seeds' nodes spin
// before their first yield, even seeds' after 100ms of virtual time.
func spinScenario(timeout time.Duration) Scenario {
	return Scenario{
		Name: "spin", Guest: "../host/testdata/spin", Nodes: 2, Timeout: timeout,
		Tune: func(c *host.Config) {
			at := "start"
			if c.Seed%2 == 0 {
				at = "100ms"
			}
			c.Args = func(int) []string { return []string{"-at", at} }
		},
	}
}

// TestSpinHelper is the body of TestSpinningSeedsFinish, run in a child
// process (MANGOSIM_SPIN_HELPER=1) so that a hang is a killed child, not a hung
// test binary.
func TestSpinHelper(t *testing.T) {
	if os.Getenv("MANGOSIM_SPIN_HELPER") != "1" {
		t.Skip("run by TestSpinningSeedsFinish")
	}
	rec := &recorder{name: "TestSpin"}
	t0 := time.Now()
	Run(rec, spinScenario(time.Second))
	t.Logf("Run returned after %v: logs %q errs %q", time.Since(t0), rec.logs, rec.errs)
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "4 of 4 seeds errored") || !strings.Contains(rec.errs[0], "timeout") ||
		!strings.Contains(rec.errs[0], "was stopped") || strings.Contains(rec.errs[0], "violated") {
		t.Fatalf("errs %q", rec.errs)
	}
	if !strings.Contains(strings.Join(rec.logs, "\n"), "0 violating, 0 inconclusive, 4 errored") {
		t.Fatalf("logs %q", rec.logs)
	}
	sum, err := os.ReadFile(filepath.Join(os.Getenv("MANGOSIM_OUT"), "spin", "summary.jsonl"))
	if err != nil || strings.Count(string(sum), "timeout") != 4 {
		t.Fatalf("summary.jsonl: %v\n%s", err, sum)
	}
}

// Seeds whose guests spin without ever yielding, before the first yield and
// later, at -j 2: each is stopped at its Timeout and reported as errored with
// "timeout" (never clean, never violating), and the whole sweep returns, in
// a bound far below the old hang.
func TestSpinningSeedsFinish(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and spins")
	}
	out := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run", "^TestSpinHelper$", "-test.v", "-test.count=1")
	cmd.Env = append(os.Environ(), "MANGOSIM_SPIN_HELPER=1", "MANGOSIM_SEEDS=1:4", "MANGOSIM_J=2", "MANGOSIM_OUT="+out, "MANGOSIM_REPLAY=")
	t0 := time.Now()
	b, err := cmd.CombinedOutput()
	el := time.Since(t0)
	if ctx.Err() != nil {
		t.Fatalf("the sweep of spinning seeds did not finish within 3m (killed):\n%s", b)
	}
	if err != nil || !strings.Contains(string(b), "--- PASS: TestSpinHelper") {
		t.Fatalf("helper: %v\n%s", err, b)
	}
	t.Logf("4 spinning seeds at -j 2 finished in %v", el.Round(time.Millisecond))
}

// The compile cache: MANGOSIM_CACHE names it, "off" turns it off, and the
// default is under the user cache dir. A sweep fills it.
func TestCompileCache(t *testing.T) {
	t.Setenv("MANGOSIM_CACHE", "off")
	if d, err := CacheDir(); d != "" || err != nil {
		t.Fatalf("off: %q %v", d, err)
	}
	t.Setenv("MANGOSIM_CACHE", "")
	uc, _ := os.UserCacheDir()
	if d, err := CacheDir(); err != nil || d != filepath.Join(uc, "mangosim", "wazero") {
		t.Fatalf("default: %q %v", d, err)
	}
	t.Setenv("MANGOSIM_CACHE", "rel/dir")
	if d, _ := CacheDir(); !filepath.IsAbs(d) {
		t.Fatalf("relative MANGOSIM_CACHE not made absolute: %q", d)
	}
	if testing.Short() {
		return
	}
	// TestMain pointed this process's cache at testCache; any sweep that ran
	// (here: one seed of the kv guest) left the compiled guest there.
	env(t, "1:1")
	t.Setenv("MANGOSIM_CACHE", testCache)
	s := kv(true)
	s.Name = "kv-cache"
	Run(t, s)
	n := 0
	filepath.Walk(testCache, func(_ string, fi os.FileInfo, _ error) error {
		if fi != nil && !fi.IsDir() {
			n++
		}
		return nil
	})
	if n == 0 {
		t.Fatalf("no compile cache entries under %s", testCache)
	}
}

// TestCacheDirFrom: CacheDir reads the process environment through
// CacheDirFrom, the form mangosim exec calls with its own getenv, so the two
// apply one rule. Every other shape of the value is a directory made
// absolute: only the exact words "off" and "" are special. The default (unset)
// is read through the getenv too, never the process environment (R8): the
// process's XDG_CACHE_HOME and HOME below are decoys no getenv row may reach.
func TestCacheDirFrom(t *testing.T) {
	if runtime.GOOS == "darwin" || runtime.GOOS == "ios" {
		t.Skip("the default rows are the Linux rule ($XDG_CACHE_HOME, $HOME/.cache)")
	}
	t.Setenv("XDG_CACHE_HOME", "/decoy/xdg")
	t.Setenv("HOME", "/decoy/home")
	t.Setenv("MANGOSIM_CACHE", "off")
	if d, _ := CacheDirFrom(os.Getenv); d != "" {
		t.Fatalf("off through os.Getenv: %q", d)
	}
	t.Setenv("MANGOSIM_CACHE", "")
	if d, err := CacheDir(); err != nil || d != "/decoy/xdg/mangosim/wazero" {
		t.Fatalf("CacheDir unset: %q, %v; want the process XDG_CACHE_HOME's", d, err)
	}
	cwd, _ := os.Getwd()
	// The rows after the three plain ones are the malformed shapes of the
	// word "off": each is a directory made absolute, as any other value is.
	// Then the default: XDG_CACHE_HOME (absolute) wins over HOME/.cache; a
	// relative XDG_CACHE_HOME and neither variable are errors.
	for _, tc := range []struct{ value, xdg, home, want, err string }{
		{"off", "/x", "/h", "", ""},
		{"rel/dir", "", "", filepath.Join(cwd, "rel/dir"), ""},
		{"/abs/dir", "", "", "/abs/dir", ""},
		{"/abs/../dir", "", "", "/dir", ""},
		{"Off", "", "", filepath.Join(cwd, "Off"), ""},
		{"off ", "", "", filepath.Join(cwd, "off "), ""},
		{"offx", "", "", filepath.Join(cwd, "offx"), ""},
		{" off", "", "", filepath.Join(cwd, " off"), ""},
		{"off\n", "", "", filepath.Join(cwd, "off\n"), ""},
		{"", "/x", "/h", "/x/mangosim/wazero", ""},
		{"", "/x", "", "/x/mangosim/wazero", ""},
		{"", "", "/h", "/h/.cache/mangosim/wazero", ""},
		{"", "rel", "/h", "", "relative"},
		{"", "", "", "", "neither"},
	} {
		env := map[string]string{"MANGOSIM_CACHE": tc.value, "XDG_CACHE_HOME": tc.xdg, "HOME": tc.home}
		d, err := CacheDirFrom(func(k string) string { return env[k] })
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) || d != "" {
				t.Errorf("%q: %q, %v; want an error with %q", env, d, err, tc.err)
			}
		} else if err != nil || d != tc.want {
			t.Errorf("%q: %q, %v; want %q", env, d, err, tc.want)
		}
	}
}

// A seed that does not finish within Timeout is an errored seed with
// "timeout" in its message, and the failure output says so; a clean count is
// never printed alone.
func TestTimeoutIsAnErroredSeed(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest")
	}
	out := env(t, "1:3")
	s := kv(true)
	s.Name = "kv-timeout"
	s.Timeout = time.Nanosecond
	rec := &recorder{name: "TestKV"}
	Run(rec, s)
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "errored") || !strings.Contains(rec.errs[0], "timeout") {
		t.Fatalf("errs %q", rec.errs)
	}
	if !strings.Contains(strings.Join(rec.logs, "\n"), "3 errored") {
		t.Fatalf("logs %q", rec.logs)
	}
	rep, err := Sweep(s, Options{A: 1, B: 3, Jobs: 1, Out: out})
	if err == nil || rep == nil || len(rep.Errors) != 3 || !strings.Contains(rep.Errors[0].Err, "timeout") {
		t.Fatalf("Sweep: %+v %v", rep, err)
	}
}

// Two tests that use the same guest get different default directories.
func TestDefaultNameFromTest(t *testing.T) {
	a := Scenario{Guest: "./guest"}.withName(&recorder{name: "TestA/sub case"})
	b := Scenario{Guest: "./guest"}.withName(&recorder{name: "TestB"})
	if a.Name != "TestA-sub-case" || b.Name != "TestB" || a.validate() != nil {
		t.Fatalf("%q %q", a.Name, b.Name)
	}
	if n := (Scenario{Guest: "./guest", Name: "x"}).withName(&recorder{name: "T"}).Name; n != "x" {
		t.Fatal(n)
	}
}

func TestScenarioValidation(t *testing.T) {
	rec := &recorder{name: "T"}
	Run(rec, Scenario{})
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "Guest is empty") {
		t.Fatalf("%q", rec.errs)
	}
	rec = &recorder{name: "T"}
	Run(rec, Scenario{Guest: "./g", Name: "../x"})
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "must match") {
		t.Fatalf("%q", rec.errs)
	}
}
