package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"
)

// TestParseYield: canonical decimal percents only, so a percent has one
// spelling in a header, a replay line and a run id.
func TestParseYield(t *testing.T) {
	for v, want := range map[string]uint32{"0": 0, "1": 1, "30": 30, "100": 100} {
		if got, err := host.ParseYield(v); err != nil || got != want {
			t.Errorf("ParseYield(%q) = %d %v, want %d", v, got, err, want)
		}
	}
	for _, v := range []string{"", "101", "-1", "+5", "05", "5%", "0.5", " 5", "1e1"} {
		if _, err := host.ParseYield(v); err == nil {
			t.Errorf("ParseYield(%q) accepted", v)
		}
	}
}

// TestEnvYield: MANGOSIM_YIELD applies when -yield is not given, an explicit
// -yield (even 0) wins, a bad value is refused with the variable's name; a
// non-zero yield is refused for a guest without the set.
func TestEnvYield(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == yieldEnv {
				return v
			}
			return ""
		}
	}
	for _, c := range []struct {
		args []string
		env  string
		want uint32
		err  string
	}{
		{nil, "", 0, ""},
		{nil, "25", 25, ""},
		{[]string{"-yield", "10"}, "25", 10, ""},
		{[]string{"-yield", "0"}, "25", 0, ""},
		{nil, "250", 0, "MANGOSIM_YIELD"},
	} {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var got uint32
		fs.Func("yield", "", func(v string) (err error) { got, err = host.ParseYield(v); return err })
		if err := fs.Parse(c.args); err != nil {
			t.Fatal(err)
		}
		err := envYield(fs, env(c.env), &got)
		if (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) || got != c.want {
			t.Errorf("%v env %q: got %d err %v, want %d %q", c.args, c.env, got, err, c.want, c.err)
		}
	}
	if err := checkYield(0, []byte("not wasm")); err != nil {
		t.Errorf("yield 0 refused: %v", err)
	}
	if err := checkYield(5, []byte("not wasm")); err == nil || !strings.Contains(err.Error(), "no yield set") {
		t.Errorf("yield 5 on a guest without the set: %v", err)
	}
}

// TestYieldOptionArgs: -yield survives the option-args round trip that
// header args, plans and replays use; 0 writes nothing and keeps the run
// id; each percent is its own run id; the replay command carries it.
func TestYieldOptionArgs(t *testing.T) {
	o := sim.Defaults()
	if slices.Contains(sim.Args(o), "-yield") {
		t.Error("Yield 0 writes -yield")
	}
	base := sweepRunID(t, nil)
	if sweepRunID(t, []string{"-yield", "0"}) != base {
		t.Error("-yield 0 changed the run id")
	}
	if a, b := sweepRunID(t, []string{"-yield", "10"}), sweepRunID(t, []string{"-yield", "20"}); a == base || b == base || a == b {
		t.Error("-yield 10 and 20 do not each have their own run id")
	}
	o.Yield = 30
	args := sim.Args(o)
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	back := sim.Defaults()
	resolve := sim.Register(fs, &back)
	if err := fs.Parse(args); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	if err := resolve(); err != nil || back.Yield != 30 {
		t.Errorf("round trip of Yield 30 gave %d %v (args %v)", back.Yield, err, args)
	}
	if cmd := scenario.ReplayCommand(1, o, scenario.GuestWithSched(false)); !strings.Contains(cmd, " -yield 30") {
		t.Errorf("ReplayCommand lacks -yield 30: %s", cmd)
	}
	if fs.Parse([]string{"-yield", "101"}) == nil {
		t.Error("-yield 101 accepted")
	}
}

// yieldGuests caches the guests built with a -std list, across -count runs
// (the go build cache makes a rebuild cheap but not free).
var yieldGuests sync.Map // "pkg|std" -> []byte

// buildWithStd builds ./pkg (a mangosim main package) for wasip1 with the
// stdoverlay sets std, as mangosim build -std does.
func buildWithStd(t *testing.T, pkg, std string) []byte {
	t.Helper()
	if testing.Short() {
		t.Skip("builds a guest")
	}
	if w, ok := yieldGuests.Load(pkg + "|" + std); ok {
		return w.([]byte)
	}
	sets, err := stdSets(std)
	if err != nil {
		t.Fatal(err)
	}
	kvs, err := stdEnvPairs(sets, t.TempDir(), os.Getenv("GOFLAGS"), os.Getenv("PATH"))
	if err != nil {
		skipNoOverlay(t, err)
	}
	out := filepath.Join(t.TempDir(), "g.wasm")
	gocmd, err := goenv.Tool()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(gocmd, "build", "-trimpath", "-buildvcs=false", "-o", out, "./"+pkg)
	cmd.Dir = "../.."
	cmd.Env = append(os.Environ(), kvs...)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building %s with -std %s: %v\n%s", pkg, std, err, b)
	}
	w, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	yieldGuests.Store(pkg+"|"+std, w)
	return w
}

// kvYieldHash is the trace hash of a short kv run (as `mangosim -seed s`).
func kvYieldHash(t *testing.T, wasm []byte, seed uint64, yield uint32) string {
	t.Helper()
	r, err := host.Run(wasm, host.Config{
		RunSpec: host.RunSpec{
			Seed:   seed,
			Nodes:  3,
			StopAt: 3 * time.Second,
			Net:    host.DefaultNet(),
			Yield:  yield,
			Args:   func(id int) []string { return []string{"-id", fmt.Sprint(id), "-mode", "kv", "-bench", "2000"} },
		},
		Harness: host.Harness{
			Fast: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return r.TraceHash
}

// TestYieldKVDeterministic: on the kv guest, the yield set at -yield 0 is
// trace-neutral (equal to the guest without the set: no yield is taken and
// mangosim.yield_seed writes nothing); at -yield 30 the same seed gives the same
// trace three times, and the yields change the trace of some seed.
func TestYieldKVDeterministic(t *testing.T) {
	plain := buildWithStd(t, "guest", defaultStd)
	on := buildWithStd(t, "guest", defaultStd+",yield")
	if host.YieldSet(plain) || !host.YieldSet(on) {
		t.Fatalf("YieldSet: plain %v, with the set %v", host.YieldSet(plain), host.YieldSet(on))
	}
	changed := 0
	for seed := uint64(1); seed <= 3; seed++ {
		base := kvYieldHash(t, plain, seed, 0)
		if got := kvYieldHash(t, on, seed, 0); got != base {
			t.Errorf("seed %d: the yield set at 0 changed the trace (%s, plain %s)", seed, got, base)
		}
		y := kvYieldHash(t, on, seed, 30)
		for i := 0; i < 2; i++ {
			if again := kvYieldHash(t, on, seed, 30); again != y {
				t.Fatalf("seed %d -yield 30: run %d hash %s, first %s", seed, i+2, again, y)
			}
		}
		if y != base {
			changed++
		}
	}
	if changed == 0 {
		t.Error("-yield 30 changed no seed's trace: the yield points are not exercised")
	}
}

// TestYieldRaftReplay: a raft sweep at -yield 30 on a guest with the set
// records the percent in each failing trace's header (Yield, and -yield in
// Args), and mangosim replay reproduces the identical trace from the header
// alone, with MANGOSIM_YIELD unset. A sweep at -yield 30 on a guest without the
// set is refused.
func TestYieldRaftReplay(t *testing.T) {
	wasm := buildWithStd(t, "raftguest", defaultStd+",yield")
	dir := t.TempDir()
	wasmPath := filepath.Join(dir, "raft.wasm")
	if err := os.WriteFile(wasmPath, wasm, 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	rc, so, se := sweep(t, wasmPath, out, "8:9", append([]string{"-yield", "30"}, planted...))
	if rc != 0 {
		t.Fatalf("sweep: %d %s %s", rc, so, se)
	}
	sd := shardDirs(t, out)
	if len(sd) != 1 {
		t.Fatalf("shard dirs: %v", sd)
	}
	seeds := failSeeds(t, sd[0])
	if len(seeds) == 0 {
		t.Fatalf("planted bug found nothing in seeds 8:9 at -yield 30: %s", so)
	}
	trace := filepath.Join(sd[0], "fail", seeds[0], "trace.txt")
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if h.Yield != 30 || !strings.Contains(strings.Join(h.Args, " "), "-yield 30") || !bytes.Contains(raw[:bytes.IndexByte(raw, '\n')], []byte(`"yield":30`)) {
		t.Errorf("header: Yield %d, args %v", h.Yield, h.Args)
	}
	var ro, re bytes.Buffer
	if rc := replayCmd([]string{"-wasm", wasmPath, trace}, &ro, &re); rc != 1 || !strings.Contains(ro.String(), "replay: trace identical") {
		t.Fatalf("replay: rc=%d\n%s\n%s", rc, ro.String(), re.String())
	}
	plain := buildWithStd(t, "raftguest", defaultStd)
	plainPath := filepath.Join(dir, "plain.wasm")
	if err := os.WriteFile(plainPath, plain, 0o644); err != nil {
		t.Fatal(err)
	}
	if rc, so, se := sweep(t, plainPath, filepath.Join(dir, "out2"), "1:1", append([]string{"-yield", "30"}, planted...)); rc == 0 || !strings.Contains(so+se, "no yield set") {
		t.Errorf("sweep -yield 30 on a guest without the set: rc %d\n%s%s", rc, so, se)
	}
}
