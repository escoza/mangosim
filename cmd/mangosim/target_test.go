package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets"
	"go.escoza.com/mangosim/targets/targetstest"
)

// No -target given: the flag resolves to the default target, raft, and the
// usage text lists the registry names (targets/SPEC.md Invariants: Names()
// is printed into the usage text, held by the sweep -h golden).
func TestTargetFlagDefaultRaft(t *testing.T) {
	fs := flag.NewFlagSet("sweep", flag.ContinueOnError)
	lookup := targetFlag(fs)
	if u := fs.Lookup("target").Usage; u != "target to run: "+strings.Join(targets.Names(), ", ") {
		t.Errorf("-target usage %q does not list targets.Names() %v", u, targets.Names())
	}
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	got, err := lookup()
	if err != nil {
		t.Fatalf("default -target: %v", err)
	}
	if got.Name != defaultTargetName {
		t.Fatalf("default -target is %q, want %q", got.Name, defaultTargetName)
	}
}

// An unknown -target is refused, not fallen back to the default: the lookup
// errors (its message names the unknown target and lists the known ones) and
// the command exits 2 without running anything.
func TestTargetFlagUnknownRefused(t *testing.T) {
	fs := flag.NewFlagSet("sweep", flag.ContinueOnError)
	lookup := targetFlag(fs)
	if err := fs.Parse([]string{"-target", "nosuch"}); err != nil {
		t.Fatal(err)
	}
	got, err := lookup()
	if err == nil {
		t.Fatalf("-target nosuch resolved to %+v, want an error", got)
	}
	if !strings.Contains(err.Error(), "unknown target") || !strings.Contains(err.Error(), defaultTargetName) {
		t.Fatalf("error %q names neither the unknown target nor the known ones", err)
	}
	var so, se bytes.Buffer
	if rc := sweepCmd([]string{"-target", "nosuch", "--shard", digest, "--seeds", "1:2", "--out", t.TempDir()}, &so, &se); rc != 2 || !strings.Contains(se.String(), "unknown target") {
		t.Fatalf("sweep -target nosuch: rc=%d stderr=%q, want rc=2 and an unknown-target refusal", rc, se.String())
	}
}

// The lookup honours the parsed name instead of returning a fixed entry: with
// a second registry entry (targetstest.With owns the global table, R7),
// asking for it by name returns it.
func TestTargetFlagLookupHonoured(t *testing.T) {
	targetstest.With(t, sim.Target{Name: "zz-second", Summary: "second entry for this test", Guest: "./second", WASM: "second.wasm"})
	fs := flag.NewFlagSet("sweep", flag.ContinueOnError)
	lookup := targetFlag(fs)
	if err := fs.Parse([]string{"-target", "zz-second"}); err != nil {
		t.Fatal(err)
	}
	got, err := lookup()
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if got.Name != "zz-second" {
		t.Fatalf("lookup() = %q, want the parsed target zz-second", got.Name)
	}
}

// stubSeed is a per-seed runner that runs nothing: every seed is clean, and
// runs counts the seeds it was asked for.
type stubSeed struct {
	// name is the shard.Target name, the shard dir's first element.
	name string
	// runs counts Run calls (Run is called from the sweep's workers).
	runs *atomic.Int64
}

func (s stubSeed) Name() string             { return s.name }
func (s stubSeed) Options() json.RawMessage { return json.RawMessage(`{"stub":true}`) }
func (s stubSeed) Run(uint64) (*shard.Outcome, error) {
	s.runs.Add(1)
	return &shard.Outcome{TraceSHA256: strings.Repeat("0", 64)}, nil
}
func (s stubSeed) Artifacts(uint64, *shard.Outcome) map[string][]byte { return nil }

// sweep -target runs the parsed target's runner, not the default one's: with
// a stub second entry registered, `sweep -target zz-second` builds the stub's
// runner, runs every seed on it, and writes its shard under zz-second/, with
// nothing under raft/ (sweep.go: runner := tgt.Seed).
func TestSweepRunsTheParsedTarget(t *testing.T) {
	wasmPath, _ := buildRaft(t)
	rt, err := targets.Lookup(defaultTargetName)
	if err != nil {
		t.Fatal(err)
	}
	var built, runs atomic.Int64
	targetstest.With(t, sim.Target{
		Name: "zz-second", Summary: "stub entry for this test", Guest: "./second", WASM: "second.wasm",
		Flags: rt.Flags, // sweep registers the default target's flags before Parse
		Seed: func(sim.SeedSpec) shard.Target {
			built.Add(1)
			return stubSeed{name: "zz-second", runs: &runs}
		},
	})
	dir := t.TempDir()
	rc, so, se := sweep(t, wasmPath, dir, "1:3", nil, "-target", "zz-second")
	if rc != 0 {
		t.Fatalf("sweep -target zz-second: rc=%d\nstdout %s\nstderr %s", rc, so, se)
	}
	if built.Load() != 1 || runs.Load() != 3 {
		t.Fatalf("the stub's Seed ran %d times and its runner ran %d seeds, want 1 and 3 (sweep ran another target's runner)", built.Load(), runs.Load())
	}
	if _, err := os.Stat(filepath.Join(dir, "zz-second")); err != nil {
		t.Errorf("no shard under zz-second/: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, defaultTargetName)); !os.IsNotExist(err) {
		t.Errorf("sweep -target zz-second wrote under %s/ (stat err %v)", defaultTargetName, err)
	}
}

// TestSweepHashesOnce: mangosim sweep hashes its -wasm once, in the Load
// before the warm-up (host.ModuleHashes; exec speed PR 3): the warm-up and
// the identity header take the Module. The stub target runs no module of its
// own, so the count is sweep's alone. Mutant "a hash left in the warm-up"
// (host.Warm of the bytes): 2.
func TestSweepHashesOnce(t *testing.T) {
	wasmPath, _ := buildRaft(t)
	rt, err := targets.Lookup(defaultTargetName)
	if err != nil {
		t.Fatal(err)
	}
	targetstest.With(t, sim.Target{
		Name: "zz-hashonce", Summary: "stub entry for this test", Guest: "./hashonce", WASM: "hashonce.wasm",
		Flags: rt.Flags, // sweep registers the default target's flags before Parse
		Seed:  func(sim.SeedSpec) shard.Target { return stubSeed{name: "zz-hashonce", runs: new(atomic.Int64)} },
	})
	dir := t.TempDir()
	n := host.ModuleHashes()
	rc, so, se := sweep(t, wasmPath, dir, "1:3", nil, "-target", "zz-hashonce")
	if rc != 0 {
		t.Fatalf("sweep -target zz-hashonce: rc=%d\nstdout %s\nstderr %s", rc, so, se)
	}
	if got := host.ModuleHashes() - n; got != 1 {
		t.Fatalf("sweep hashed the module %d times, want 1 (Load)", got)
	}
}

// TestCommandsReadRaftFromTheRegistry pins this package's half of the
// registry dispatch: no non-test file here builds raft options, imports the
// raft target package, or holds a raft value of its own (a guest file name,
// the guest package, its build pin, the target's name). Every command reads
// those from targets.Lookup; a hand-written copy (the code this replaced)
// would drift from the registry entry the tests pin (targets/raft
// TestRegistryValues). The banned call forms are checked on the source
// text; the raft values on the parsed string literals (go/ast: comments and
// import paths are not values), so a literal split by concatenation
// ("raft-4c8f61a"+".mod") is caught too.
func TestCommandsReadRaftFromTheRegistry(t *testing.T) {
	// Each banned spelling, with what holds it instead.
	banned := []struct{ form, held string }{
		{"sim.Defaults(", "the registry entry's Flags holds the defaults"},
		{"sim.Register(", "the registry entry's Flags registers the scenario flags"},
		{"targets/raft\"", "cmd/mangosim imports targets, never targets/raft (B4)"},
	}
	// The one exception: nightly.go imports targets/raft for
	// raft.RunBounded and raft.Outcome, which the nightly's case and seed
	// runners use to bound a run and read its outcome (sim.Target has no
	// field for them, so they are not registry-dispatched). The night's
	// options, WASM name and per-seed runner still come from
	// targets.Lookup (nightlyTarget).
	exceptions := map[string]string{"nightly.go": `targets/raft"`}

	// The string literals that may name raft: prose (help, usage and report
	// text, whose bytes the goldens and the reports pin), bench's own row
	// names, and the default name itself. Each (file, literal) pair is listed
	// with its reason; a listed pair no longer in the file fails too, so the
	// list only shrinks.
	type allowed struct {
		file, why string
		lits      []string
	}
	allow := []allowed{
		{"target.go", "defaultTargetName: the one name the commands resolve the registry by", []string{"raft"}},
		{"bench.go", "bench's row and flag names (its raft row, -raft-wasm, -raft-seeds, PREFIX-raft): bench's own labels, printed and parsed by bench, not the target's values", []string{
			"raft", "raft-wasm", "raft-seeds", "raft,kv,net,cpu", "-raft", "raft ref", "bench raft options", "raft guest: %w",
		}},
		{"bench.go", "help and report text; bench is raft-only until step 6, and its output is read by ~/bin/bench", []string{
			"prebuilt raft guest (default: build ",
			"scenarios: raft, kv (seed sweeps), net, cpu (vs native)",
			"raft seeds at j=1 (the j>1 row runs 5x as many per worker)",
			"guest GOGC for every row (100, 400, 800, off); default: none set (an empty guest environ; any non-empty environ, even 100, can change raft traces)",
			"guest run-queue order for every row: fifo, random or pct:<d> (default: the guest's own). Needs a guest built with the sched set: pass one with -raft-wasm / -kv-wasm (the stock bench build has none, and an explicit mode is then an error)",
			"comma list of GOGC settings (unset,100,400,800,off): j=1 raft and kv sweeps per setting, interleaved; compares trace hashes",
			"also sample guest stacks every PERIOD (e.g. 1ms) over -prof-seeds raft seeds and print the top-20 table",
			"also print poll_oneoff and wakeup statistics for raft, kv and the net-bound run (extra pass over -prof-seeds seeds)",
			"write per-seed trace hashes of the widest raft and kv rows to PREFIX-raft and PREFIX-kv",
			"mangosim bench: %s %s/%s, %d cpus, load %s, gogc=%q mem=%dMiB fastpath=%v (imports in kv guest: %v, raft guest: %v)\n",
			"raft ref (3 servers+client, default fault mix, 20s virtual)",
			"-guestprof raft reference scenario, seeds 1..%d, j=1, wall %v profiled (%d runs):\n",
			"GOGC\traft seeds/s (j=1, seeds 1..%d)\traft hashes\tkv seeds/s (j=1, seeds 1..%d)\tkv hashes\tmax guest MiB\tload (last round)\n",
			"GOGC=%s vs %s: raft hashes equal=%v, kv hashes equal=%v\n",
		}},
		{"bench_verdict.go", "the bench verdict's report text (its S1/S2 rows are raft rows by definition)", []string{
			"floor        raft >=0.5 seeds/s/core at j=1: %s  %s\n",
			"stretch goal raft >=1.0 seeds/s/core at j=1: %s  %s\n",
			"at j=%d per core: raft %s (%s), kv %s (%s)\n",
		}},
		{"main.go", "help text (the main/help goldens; the raftsim row is the name and summary of a command, refactor step 16); it changes when the commands take -target (steps 7-8)", []string{
			"replay a failing trace (raft or sim.Run) byte for byte; exit 0 clean, 1 violates, 2 refused, 3 differs",
			"shrink a failing raft seed (or -plan) to a minimal fault plan",
			"run one shard of the raft target (--shard <image> --seeds a:b --out <dir>)",
			"coverage-guided search over raft fault plans, or a random sweep at equal cost (-mode random)",
			"raftsim",
			"run one raft seed (-seed), a seed sweep (-sweep a:b) or a -replay and check each run",
			"guest GOGC: 100, 400, 800, off (default: none set, an empty guest environ; any non-empty environ, even 100, can change raft traces)",
		}},
		{"guide.go", "usage text (golden); it changes when guide takes -target (step 8)", []string{
			"usage: mangosim guide -out DIR [-mode guided|random] [-runs N] [-cpu D] [-wasm raft.wasm] [-j N] [raft options]; mangosim guide -replay DIR [-only i,j]; mangosim guide -resume DIR -out DIR2",
		}},
		{"sweep.go", "usage text (golden); its -wasm default is read from the registry", []string{
			"usage: mangosim sweep --shard <image-digest> --seeds a:b --out <dir|gs://bucket/prefix> [-wasm raft.wasm] [-j N] [-cache DIR] [raft options]",
		}},
		{"replay.go", "help and usage text (golden); it changes when replay takes -target (step 7)", []string{
			"guest module (default: raft.wasm near the trace, in the working directory, or /raft.wasm)",
			"experimental: resume the raft trace `FILE` from a mid-run state: run its seed to -at, snapshot, and check the resumed run reproduces the rest of the trace",
			"experimental: do not replay a violating raft trace with the realistic torn rule (-tornprofile ordered in place of posix) to tag it survives, strict-only (likely model artefact; confirm with a causal A/B) or n/a",
			"usage: mangosim replay [-wasm raft.wasm] [-cache DIR] [-no-relax-check] [-strict-host] [-keep-disk DIR [-keep-disk-max-mb N]] <trace>",
			"       mangosim replay [-wasm raft.wasm] -from <trace> -at D [-sched] [-stop D]",
			"       mangosim replay [-wasm raft.wasm] -from <trace> -at D -branch A:B -out DIR [-rate]",
		}},
		{"replay_fork.go", "a refusal message (prose)", []string{
			"mangosim replay -from: %s is a %s trace; -from resumes raft traces only (sim: and exec: traces are replayed by their own commands, and have no snapshot yet)\n",
		}},
		{"exec_shrink.go", "a refusal message (prose)", []string{
			"%s is not a mangosim exec trace (target %q); mangosim shrink without -exec shrinks raft runs, and mangosim shrink -sim shrinks sim.Run traces",
		}},
		{"sim_shrink.go", "a refusal message (prose), the -sim twin of exec_shrink.go's", []string{
			"%s is not a sim.Run trace (target %q); mangosim shrink -sim shrinks the traces of sim.Run scenarios, and mangosim shrink without -sim shrinks raft runs",
		}},
		{"report.go", "flag help prose: \"drafted\" holds the letters raft", []string{
			"file holding an AI-drafted analysis, shown as plain text in the report (at most %d KiB)",
		}},
		{"shrink.go", "shrink's report line names mangosim raftsim, a command, not the target", []string{
			"trace_sha256=%s\nwrote %s\nreplay: go run ./cmd/mangosim raftsim -wasm %s -plan %s -trace t.txt\n",
		}},
		{"shrink.go", "usage text (golden); the raft-seed and -plan modes shrink the default target's raft scenario, whose flags and WASM come from the registry entry", []string{
			"usage: mangosim shrink [-seed N] [-class C] [-budget N] [-o shrunk.json] [raft options]",
			"       mangosim shrink -plan faults.json [-class C] [-budget N] [-o shrunk.json] [raft options]",
		}},
		{"bench.go", "usage text (golden); bench's -only names its own raft row, not the target's values", []string{
			"usage: mangosim bench [-only raft,kv,net,cpu] [-j N] [-raft-seeds N] [-kv-seeds N] [-src DIR] [-cache DIR] [-prof] [-guestprof 1ms]",
		}},
	}
	ok := map[[2]string]bool{}
	for _, a := range allow {
		if a.why == "" {
			t.Fatalf("allowlist entry for %s has no reason", a.file)
		}
		for _, l := range a.lits {
			ok[[2]string{a.file, l}] = true
		}
	}
	seen := map[[2]string]bool{}

	dirents, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, e := range dirents {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range banned {
			if exceptions[name] == bad.form {
				continue
			}
			if strings.Contains(string(b), bad.form) {
				t.Errorf("%s holds %q: %s, not a command's", name, bad.form, bad.held)
			}
		}
		f, err := parser.ParseFile(fset, name, b, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			if g, isGen := d.(*ast.GenDecl); isGen && g.Tok == token.IMPORT {
				continue // import paths name packages, not raft values
			}
			ast.Inspect(d, func(n ast.Node) bool {
				lit, isLit := n.(*ast.BasicLit)
				if !isLit || lit.Kind != token.STRING {
					return true
				}
				v, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Errorf("%s: cannot unquote %s: %v", fset.Position(lit.Pos()), lit.Value, err)
					return true
				}
				if !strings.Contains(strings.ToLower(v), "raft") {
					return true
				}
				key := [2]string{name, v}
				if !ok[key] {
					t.Errorf("%s: string literal %q names raft: read the value from targets.Lookup(defaultTargetName) (WASM, Guest, Modfile, Name), or allowlist prose here with its reason", fset.Position(lit.Pos()), v)
				}
				seen[key] = true
				return true
			})
		}
	}
	var stale []string
	for k := range ok {
		if !seen[k] {
			stale = append(stale, k[0]+": "+strconv.Quote(k[1]))
		}
	}
	sort.Strings(stale)
	for _, s := range stale {
		t.Errorf("allowlisted literal no longer in the file (drop it from the list): %s", s)
	}
}
