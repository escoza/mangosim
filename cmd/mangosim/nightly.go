package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/nightly"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets"
	"go.escoza.com/mangosim/targets/raft"
)

// nightlyCmd is `mangosim nightly -config continuous/<target>.yaml` (N1): one
// night of the continuous run for one target. It
//
//  1. fetches the upstream ref and builds the guest for wasip1 (or takes a
//     prebuilt one with -wasm);
//  2. runs the controls (the planted-bug calibration must fire, the clean
//     control must stay clean) and the regression plans, through the shard
//     runner, and flags any change of outcome;
//  3. spends the seed budget in shards through the shard runner (skipped
//     when a control failed);
//  4. replays every failing seed's class twice (`mangosim replay`'s code): a hit
//     is recorded only if both replays give the trace that was written;
//     otherwise it is a determinism break, not a finding;
//  5. files hits in classes.json by signature (a known class is attached to
//     its entry; at most max_new_classes new ones enter the queue per night),
//     shrinks the new ones (`mangosim shrink`), and writes the dashboard.
//
// Seeds with an inconclusive check or a timeout are quarantined: never counted
// as clean, never hits. Output is <out>/<target>/<run-id>/ plus classes.json,
// state.json and index.html in <out>/<target>/. Nothing is published and
// nothing is filed upstream.
//
// Exit 0: the night ran and nothing needs a human (hits are results, not
// alarms). 1: it ran but raised an alarm (build failure, failed control,
// changed regression outcome, determinism break, window exhausted). 2: it
// could not run.
func nightlyCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("nightly", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "target config (continuous/<target>.yaml)")
	root := fs.String("root", ".", "the mangosim module root (config paths are relative to it)")
	outDir := fs.String("out", "", "output root (default <root>/continuous/out)")
	jobs := fs.Int("j", min(runtime.NumCPU(), 6), "parallel runs")
	runID := fs.String("run-id", "", "run id (default: UTC timestamp)")
	wasmPath := fs.String("wasm", "", "use this prebuilt guest instead of fetching and building (dry runs, tests)")
	ref := fs.String("ref", "", "override upstream.ref (a sha, branch or tag)")
	seeds := fs.String("seeds", "", "override the night's seed range a:b (state.json is not advanced)")
	window := fs.Duration("window", 0, "override the config's window")
	cacheDir := fs.String("cache", "", "wazero compile cache dir (default <out>/<target>/cache)")
	unfreeze := fs.Bool("unfreeze", false, "clear a freeze left by a failed control (the controls run again tonight)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fail := func(a ...any) int { fmt.Fprintln(stderr, append([]any{"mangosim nightly:"}, a...)...); return 2 }
	if *cfgPath == "" {
		return fail("usage: mangosim nightly -config continuous/<target>.yaml [-j N] [-wasm prebuilt.wasm] [-seeds a:b] [-window D] [-unfreeze]")
	}
	cfg, err := nightly.Load(*cfgPath)
	if err != nil {
		return fail(err)
	}
	if *ref != "" {
		cfg.Upstream.Ref = *ref
	}
	if *window > 0 {
		cfg.Window = *window
	}
	// The night's registry target comes from where the nightly's own input
	// names it: the config's target field (nightlyTarget). Refused here,
	// before any output directory is written.
	rt, err := nightlyTarget(cfg.Target)
	if err != nil {
		return fail(err)
	}
	n := &nightlyRun{cfg: cfg, rt: rt, root: *root, jobs: max(*jobs, 1), stdout: stdout, stderr: stderr, start: time.Now()}
	if n.root, err = filepath.Abs(*root); err != nil {
		return fail(err)
	}
	if *outDir == "" {
		*outDir = filepath.Join(n.root, "continuous", "out")
	}
	if n.out, err = filepath.Abs(*outDir); err != nil {
		return fail(err)
	}
	n.targetDir = filepath.Join(n.out, cfg.Target)
	n.runID = *runID
	if n.runID == "" {
		n.runID = n.start.UTC().Format("20060102T150405Z")
	}
	n.runDir = filepath.Join(n.targetDir, n.runID)
	n.cache = *cacheDir
	if n.cache == "" {
		n.cache = filepath.Join(n.targetDir, "cache")
	}
	n.prebuilt = *wasmPath
	n.unfreeze = *unfreeze
	if *seeds != "" {
		sr, err := shard.ParseSeedRange(*seeds)
		if err != nil || sr.Last < sr.First {
			return fail("bad -seeds (want a:b):", *seeds)
		}
		n.seedRange = &shard.Range{A: sr.First, B: sr.Last}
	}
	return n.run()
}

type nightlyRun struct {
	// cfg is the target's config as loaded (continuous/<target>.yaml), with
	// -ref and -window applied.
	cfg *nightly.Config // set by nightlyCmd, never nil
	rt  sim.Target      // the registry target the night runs (nightlyTarget): its WASM name, Flags and Seed
	// root, out: absolute: the mangosim module root (-root, config paths are
	// relative to it) and the output root (-out, default <root>/continuous/out)
	root, out         string
	targetDir, runDir string       // <out>/<target> (holds the lock, state.json, cache and class db) and this run's <targetDir>/<runID>
	runID, cache      string       // this run's id (default: the UTC timestamp) and the wazero compile cache dir
	prebuilt          string       // -wasm: a prebuilt guest to run instead of fetching and building; "" builds upstream
	jobs              int          // parallel shard workers (-j, at least 1)
	unfreeze          bool         // -unfreeze: clear state.json's control-failure freeze before running
	seedRange         *shard.Range // -seeds a:b override; nil runs the config's range and advances state.NextSeed
	stdout, stderr    io.Writer    // the command's streams: the summary and alarms on stdout, progress and errors on stderr
	start             time.Time    // wall start of the run; the window deadline and logf's elapsed time come from it
	// rep is the run report under construction; finish writes it as run.json.
	rep         *nightly.RunReport // nil until run() builds it, and no reader sees nil
	state       nightly.State      // state.json (next seed, failure counts, freeze), loaded at start and saved in finish
	wasmPath    string             // where the guest wasm is written, in the run directory
	wasm        []byte             // the guest's bytes, read once after the build; every case and seed run uses them
	identity    shard.Identity     // the shard identity of the night's runs (the image names target and harness version)
	be          shard.DirBackend   // the shard store under <runDir>/shards
	seedOpts    sim.RaftOptions    // the seed runs' resolved options (the target's flags, Fast, the shared Compiler)
	comp        *host.Compiler     // the -cache dir's Compiler: seeds, cases, replays and shrinks share it
	hitDeadline time.Time          // wall time the window ends; filing and shrinking hits stop after it
	ctx         context.Context    // the night: its deadline (the window) stops every run
	fetchFailed bool               // the build failed at fetch (network or ref), not at compile: it does not count toward the 7-build pause
	// casesRan is false only when shard.Run of the controls and regression plans
	// failed; that invalidates the night (no cases leaves it true)
	casesRan bool
}

func (n *nightlyRun) logf(f string, a ...any) {
	fmt.Fprintf(n.stderr, "%s nightly %s: %s\n", time.Since(n.start).Round(time.Second), n.cfg.Target, fmt.Sprintf(f, a...))
}

func (n *nightlyRun) alarm(f string, a ...any) {
	n.rep.Alarms = append(n.rep.Alarms, fmt.Sprintf(f, a...))
}

func (n *nightlyRun) run() int {
	cfg := n.cfg
	fail := func(a ...any) int { fmt.Fprintln(n.stderr, append([]any{"mangosim nightly:"}, a...)...); return 2 }
	// One night at a time per target: a second process on the same output
	// directory (a cron job started while the last one hangs) refuses to start.
	if err := os.MkdirAll(n.targetDir, 0o755); err != nil {
		return fail(err)
	}
	unlock, err := lockDir(n.targetDir)
	if err != nil {
		return fail(err)
	}
	defer unlock()
	if _, err := os.Stat(n.runDir); err == nil {
		return fail("run directory exists:", n.runDir)
	}
	if err := os.MkdirAll(n.runDir, 0o755); err != nil {
		return fail(err)
	}
	if n.state, err = nightly.LoadState(n.targetDir); err != nil {
		return fail(err)
	}
	if n.unfreeze {
		n.state.Frozen, n.state.FrozenReason = false, ""
	}
	if err := os.MkdirAll(n.cache, 0o755); err != nil {
		return fail(err)
	}
	if n.comp, err = compilerFor(n.cache); err != nil {
		return fail(err)
	}
	// The whole night is bounded by the window; the seed budget leaves the
	// last fifth of it for replays and shrinking.
	ctx, cancel := context.WithDeadline(context.Background(), n.start.Add(cfg.Window))
	defer cancel()
	n.ctx = ctx
	n.hitDeadline = n.start.Add(cfg.Window)
	seedDeadline := n.start.Add(cfg.Window * 4 / 5)

	rep := &nightly.RunReport{Target: cfg.Target, RunID: n.runID, Harness: cfg.HarnessVersion, Started: n.start.UTC(), Window: cfg.Window.String()}
	n.rep = rep
	rep.Upstream.Repo, rep.Upstream.Ref, rep.Upstream.Pinned = cfg.Upstream.Repo, cfg.Upstream.Ref, shaRE.MatchString(cfg.Upstream.Ref)

	if !n.fetchAndBuild(ctx) {
		if n.fetchFailed {
			// A fetch failure (network, bad ref) says nothing about whether
			// upstream compiles, so it does not count toward the 7-build pause.
			n.state.FetchFailures++
			n.alarm("fetching upstream failed (%d consecutive); nothing was run: %s", n.state.FetchFailures, lastLine(rep.Build.Log))
		} else {
			n.state.BuildFailures++
			n.alarm("the wasip1 build failed at %s (%d consecutive failures); nothing was run. A compile break upstream is itself a signal.", short12(rep.Upstream.Commit), n.state.BuildFailures)
			if n.state.BuildFailures >= 7 {
				n.alarm("7 consecutive build failures: the plan's noise-control rule pauses this target; pausing is not automated, a human pauses it")
			}
		}
		rep.Build.Failures = n.state.BuildFailures
		return n.finish(nil)
	}
	n.state.BuildFailures, n.state.FetchFailures = 0, 0

	n.runCases(ctx)
	// A control that did not run (a bad flag, a shard error), or ran to no
	// verdict (error, timeout, inconclusive), invalidates the night: the
	// calibration proves nothing, so no seed is run and no hit is queued.
	if !n.casesRan {
		rep.Invalid, rep.InvalidReason = true, "the controls and regression plans did not run"
	} else if bad, why := nightly.ControlsInvalid(rep.Controls); bad {
		rep.Invalid, rep.InvalidReason = true, why
	} else if len(rep.Controls) < len(n.cfg.Controls) {
		rep.Invalid, rep.InvalidReason = true, fmt.Sprintf("%d of %d controls did not run", len(n.cfg.Controls)-len(rep.Controls), len(n.cfg.Controls))
	}
	if rep.Invalid {
		n.alarm("INVALID NIGHT: %s. No seeds were run and nothing was filed.", rep.InvalidReason)
		rep.Seeds.Skipped = "invalid night: " + rep.InvalidReason
		return n.finish(nil)
	}
	if nightly.ControlsFailed(rep.Controls) && !n.state.Frozen {
		n.state.Frozen = true
		n.state.FrozenReason = fmt.Sprintf("a control failed on %s (run %s)", rep.Upstream.Commit, n.runID)
	}
	rep.Frozen, rep.FrozenReason = n.state.Frozen, n.state.FrozenReason
	if rep.Frozen {
		n.alarm("FROZEN: %s; hits are not filed and the seed budget was not spent. Fix the control, then run mangosim nightly -unfreeze.", rep.FrozenReason)
	}

	db, err := nightly.LoadDB(n.targetDir, cfg.Target, cfg.HarnessVersion)
	if err != nil {
		return fail(err)
	}
	if !rep.Frozen {
		n.runSeeds(ctx, seedDeadline)
		n.fileHits(ctx, db)
	} else {
		rep.Seeds.Skipped = "frozen by a failed control"
	}
	return n.finish(db)
}

// nightlyTarget is the registry target a night runs: the config's target
// field when it names a registry target, else the default. The field names
// the system under test and the output directory
// (continuous/out/<target>/), which need not be registry names —
// continuous/hashicorp-raft.yaml's target is not one — so an unknown name is
// that case, not an error, and the default target's scenario runs, as it
// always has, unless the name is a near miss of a registry name
// (nearestRegistryName: a misspelling such as "pebbel" or "Pebble"), which
// is refused naming it and the name it is near: the night asked for that
// registry target, and the default's scenario is not it.
// A known target other than the default is refused naming it and
// the command, in the form of replayTarget: the night's case and seed
// runners bound and read runs through the default target's scenario (its
// checks judge the trace), so another target's config is never judged with
// another target's checker.
func nightlyTarget(name string) (sim.Target, error) {
	rt, err := targets.Lookup(name)
	if err != nil {
		if near, dist := nearestRegistryName(name); dist <= nearNameDist {
			return sim.Target{}, fmt.Errorf("the config's target %q is not a registry target but is close to %q: fix the spelling, or pick a name that is not near a registry name", name, near)
		}
		return targets.Lookup(defaultTargetName)
	}
	if rt.Name != defaultTargetName {
		return sim.Target{}, fmt.Errorf("the config's target %q is known but has no mangosim nightly yet: mangosim nightly runs the %s scenario (a config target that is not a registry name, or %q)", rt.Name, defaultTargetName, defaultTargetName)
	}
	return rt, nil
}

// nearNameDist is how far a config's target field may be from the nearest
// registry name when it is not one (nearestRegistryName counts edits,
// ignoring case). At or under it the name is a misspelling of that registry
// target and the night is refused; over it the name is the system under
// test (hashicorp-raft is 10 edits from raft, demo 4 from its nearest) and
// the default target runs. 2 catches a wrong, missing or extra character
// and a swapped pair.
const nearNameDist = 2

// nearestRegistryName returns the registry name nearest to name and its
// edit distance, ignoring case. A tie goes to the name first in registry
// order, so the error that names it is the same from run to run.
func nearestRegistryName(name string) (string, int) {
	lower := []rune(strings.ToLower(name))
	best, bestDist := "", math.MaxInt
	for _, n := range targets.Names() {
		if d := editDistance(lower, []rune(n)); d < bestDist {
			best, bestDist = n, d
		}
	}
	return best, bestDist
}

// editDistance is the Levenshtein distance between a and b: the fewest
// single-rune insertions, deletions and substitutions that turn a into b.
// It keeps two rows of the matrix: both words are short (a target field and
// a registry name), so nothing here is tuned.
func editDistance(a, b []rune) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			sub := prev[j-1]
			if a[i-1] != b[j-1] {
				sub++
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, sub)
		}
		prev = cur
	}
	return prev[len(b)]
}

// fetchAndBuild resolves the upstream commit, builds the guest and reads its
// identity. It reports whether there is a guest to run.
func (n *nightlyRun) fetchAndBuild(ctx context.Context) bool {
	rep, cfg := n.rep, n.cfg
	t0 := time.Now()
	defer func() { rep.Build.Secs = time.Since(t0).Seconds() }()
	// The guest's file name is the night's registry target's -wasm default.
	n.wasmPath = filepath.Join(n.runDir, n.rt.WASM)
	if n.prebuilt != "" {
		b, err := os.ReadFile(n.prebuilt)
		if err != nil {
			rep.Build.Status, rep.Build.Log = "failed", err.Error()
			return false
		}
		if err := os.WriteFile(n.wasmPath, b, 0o644); err != nil {
			rep.Build.Status, rep.Build.Log = "failed", err.Error()
			return false
		}
		rep.Build.Status, rep.Upstream.Commit = "prebuilt", "(prebuilt guest "+n.prebuilt+")"
	} else {
		n.logf("fetching %s @ %s", cfg.Upstream.Repo, cfg.Upstream.Ref)
		checkout := filepath.Join(n.targetDir, "src")
		commit, subject, err := fetchUpstream(ctx, cfg.Upstream.Repo, cfg.Upstream.Ref, checkout)
		if err != nil {
			// Not a build failure: the network or the ref, not the code.
			n.fetchFailed = true
			rep.Build.Status, rep.Build.Log, rep.Build.FetchFailed = "fetch-failed", err.Error(), true
			return false
		}
		rep.Upstream.Commit, rep.Upstream.Subject = commit, subject
		n.logf("building the wasip1 guest at %.12s", commit)
		if err := buildGuest(ctx, cfg, n.root, checkout, n.wasmPath); err != nil {
			rep.Build.Status, rep.Build.Log = "failed", err.Error()
			return false
		}
		rep.Build.Status = "ok"
	}
	wasm, err := os.ReadFile(n.wasmPath)
	if err != nil {
		rep.Build.Status, rep.Build.Log = "failed", err.Error()
		return false
	}
	n.wasm = wasm
	hdr := host.NewHeader(wasm, 0, nil, disk.Strict) // build identity only
	rep.Build.GuestSHA = hdr.GuestSHA256
	rep.Host, rep.Go = hdr.Host, hdr.Go
	// There is no container image here: the image slot of the shard identity
	// names the target and harness version, so results of different harness
	// versions can never share a shard key.
	rep.Identity = fmt.Sprintf("nightly:%s:h%d", cfg.Target, cfg.HarnessVersion)
	n.identity = shard.Identity{Image: rep.Identity, GuestSHA256: hdr.GuestSHA256, Host: hdr.Host, Go: hdr.Go}
	n.be = shard.DirBackend{Root: filepath.Join(n.runDir, "shards")}
	n.logf("guest %.12s, host %.12s", hdr.GuestSHA256, hdr.Host)
	// Compile once before any worker starts, so they do not all compile.
	if err := host.Warm(wasm, true, n.comp); err != nil {
		rep.Build.Status, rep.Build.Log = "failed", "the guest does not load: "+err.Error()
		return false
	}
	return true
}

func short12(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// ---------------------------------------------------------------------
// Controls and regression plans: cases run as one shard whose "seeds" are
// case indexes.

// caseSpec is a case with its resolved options.
type caseSpec struct {
	nightly.Case
	role     string          // control or regression
	opts     sim.RaftOptions // the case's resolved options (the target's flags parsed with the plan's and the case's args); Fast and Compiler are set
	seed     uint64          // the seed the case runs: the case's, or its plan's
	plan     *host.Plan      // the case's parsed plan (Plan), nil when it has none
	planNote host.PlanNote   // the case's plan note (host.ParsePlan): how a run of a plan older than this host writes differs; "" = none. runCases logs it before the case runs
	// target is the registry name of the target whose flags parsed opts and
	// whose scenario ran (the night's registry target, resolveCase's rt); it
	// is the Header.Target of the case's trace. Empty only in a hand-built
	// spec.
	target string
}

func resolveCase(rt sim.Target, root string, k nightly.Case, role string) (*caseSpec, error) {
	// The case's scenario flags come from the night's registry target (the
	// same one runSeeds parses); its name is the case trace's Header.Target.
	c := &caseSpec{Case: k, role: role, seed: k.Seed, target: rt.Name}
	fs := flag.NewFlagSet(k.Name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	o, resolve := rt.Flags(fs)
	if k.Plan != "" {
		var note host.PlanNote
		b, err := os.ReadFile(filepath.Join(root, k.Plan))
		if err == nil {
			c.plan, note, err = host.ParsePlan(b)
		}
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", role, k.Name, err)
		}
		c.planNote = note // resolveCase has no log; runCases prints it before the case runs
		// The plan's options first, the case's args on top, as raftsim -plan does.
		if err := fs.Parse(c.plan.Args); err != nil {
			return nil, fmt.Errorf("%s %s: plan args: %w", role, k.Name, err)
		}
		c.seed = c.plan.Seed
	}
	if err := fs.Parse(k.Args); err != nil {
		return nil, fmt.Errorf("%s %s: args: %w", role, k.Name, err)
	}
	if err := resolve(); err != nil {
		return nil, fmt.Errorf("%s %s: %w", role, k.Name, err)
	}
	c.opts = *o
	c.opts.Fast, c.opts.Plan = true, c.plan
	return c, nil
}

// caseRun is what one case showed.
type caseRun struct {
	// classes are the violation classes the case's outcome showed
	// (scenario.Report.Classes).
	classes      []string // nil when the run errored (set only on an outcome) or it showed no violations
	inconclusive []string // why the checks could not decide (inconclusiveOf); empty when they decided
	traceSHA     string   // sha256 hex of the case's trace; "" when the run errored
	err          error    // the run's error; nil means it ran to an outcome
}

// caseTarget is a shard.Target whose seeds are indexes into the cases.
type caseTarget struct {
	parent context.Context  // the night: its deadline stops every run
	wasm   []byte           // the guest bytes every case runs
	cases  []*caseSpec      // the resolved specs; the shard's "seed" i is an index into it
	bounds sim.Bounds       // per-case wall limit (Config.SeedTimeout) and D4 watchdog (Config.Watchdog), preempting
	mu     sync.Mutex       // guards runs
	runs   map[int]*caseRun // case index -> the case's outcome so far, written by Run, read after the shard
}

func (t *caseTarget) Name() string { return "nightly-cases" }

// Options is the shard's options record: the cases as their JSON records, so
// the shard's run id (a hash of the record) covers every case's name, role,
// expect, class, seed, plan and args.
func (t *caseTarget) Options() json.RawMessage {
	type c struct {
		Name   string   `json:"name"`                  // the case's name
		Role   string   `json:"role"`                  // control or regression
		Expect string   `json:"expect"`                // "clean" or "violates", from the config
		Class  string   `json:"class,omitempty"`       // the class the case must show; "" accepts any
		Seed   uint64   `json:"seed"`                  // the seed the case runs
		Plan   string   `json:"plan_sha256,omitempty"` // sha256 hex of the case's plan, "" when it has none
		Args   []string `json:"args"`                  // the case's scenario flags (sim.Args of its resolved options), not the seed or the plan
	}
	var cs []c
	for _, k := range t.cases {
		x := c{k.Name, k.role, k.Expect, k.Class, k.seed, "", sim.Args(k.opts)}
		if k.plan != nil {
			sum := sha256.Sum256(k.plan.Marshal())
			x.Plan = hex.EncodeToString(sum[:])
		}
		cs = append(cs, x)
	}
	j, _ := json.Marshal(struct {
		Cases []c `json:"cases"` // the cases as their JSON records
	}{cs})
	return j
}

func (t *caseTarget) Run(i uint64) (*shard.Outcome, error) {
	k := t.cases[i]
	out, err := raft.RunBounded(t.bounds, t.parent, t.wasm, k.seed, k.opts)
	cr := &caseRun{err: err}
	t.mu.Lock()
	t.runs[int(i)] = cr
	t.mu.Unlock()
	if err != nil {
		return nil, err
	}
	o := raft.Outcome(out)
	o.Inconclusive = inconclusiveOf(out)
	if len(o.Inconclusive) > 0 {
		o.Trace = out.Result.Trace
	}
	cr.classes, cr.inconclusive, cr.traceSHA = out.Report.Classes(), o.Inconclusive, o.TraceSHA256
	return o, nil
}

func (t *caseTarget) Artifacts(i uint64, o *shard.Outcome) map[string][]byte {
	k := t.cases[i]
	h := host.NewHeader(t.wasm, k.seed, append([]string{"-seed", fmt.Sprint(k.seed)}, sim.Args(k.opts)...), k.opts.Model())
	h.Target = k.target // the registry name of the target that ran, for mangosim replay
	h.Plan = k.plan
	var fj []byte
	if k.plan != nil {
		fj = k.plan.Marshal()
	} else if p, err := scenario.PlanFor(k.seed, k.opts, scenario.GuestOf(t.wasm)); err == nil {
		fj = p.Marshal()
	} else {
		fj, _ = json.Marshal(map[string]string{"error": err.Error()})
	}
	return map[string][]byte{"trace.txt": h.Marshal(o.Trace), "faults.json": fj}
}

// inconclusiveOf says why the checks could not decide a run (the
// linearizability check timed out, the invariant kit could not read or decide
// part of the trace); empty when they decided.
func inconclusiveOf(out *scenario.Outcome) []string { return out.Report.Inconclusive() }

func (n *nightlyRun) runCases(ctx context.Context) {
	cfg := n.cfg
	n.casesRan = true
	var cases []*caseSpec
	for _, group := range []struct {
		role  string         // control or regression
		cases []nightly.Case // the config's cases of that role
	}{{"control", cfg.Controls}, {"regression", cfg.Regression}} {
		for _, k := range group.cases {
			c, err := resolveCase(n.rt, n.root, k, group.role)
			if err != nil {
				// Not silently dropped: it is reported as an errored case, and an
				// errored control invalidates the night.
				n.addCase(nightly.CaseResult{Name: k.Name, Role: group.role, Expect: k.Expect, Class: k.Class,
					Observed: nightly.ObsError, Status: nightly.StatusQuarantined, Detail: err.Error()})
				continue
			}
			c.opts.Compiler = n.comp
			cases = append(cases, c)
		}
	}
	if len(cases) == 0 {
		return
	}
	for _, c := range cases {
		if c.planNote != "" { // a stored plan older than this host writes: said once per case, before it runs
			n.logf("%s %s: %s", c.role, c.Name, c.planNote)
		}
	}
	t := &caseTarget{parent: ctx, wasm: n.wasm, cases: cases, bounds: nightBounds(cfg.SeedTimeout, cfg.Watchdog), runs: map[int]*caseRun{}}
	spec := shard.Spec{Target: t, Identity: n.identity, A: 0, B: uint64(len(cases) - 1), Jobs: min(n.jobs, len(cases))}
	n.logf("running %d controls and regression plans", len(cases))
	if _, err := shard.Run(ctx, spec, n.be); err != nil {
		n.casesRan = false
		n.alarm("controls and regression plans did not run: %v", err)
		return
	}
	for i, c := range cases {
		cr := t.runs[i]
		if cr == nil {
			cr = &caseRun{err: errors.New("the case did not run")}
		}
		res := nightly.CaseResult{Name: c.Name, Role: c.role, Expect: c.Expect, Class: c.Class, Classes: cr.classes, TraceSHA: cr.traceSHA}
		res.Observed = nightly.Observe(cr.err != nil, len(cr.inconclusive) > 0, cr.classes, c.Class)
		judge := nightly.Judge
		if c.role == "control" {
			judge = nightly.JudgeControl
		}
		res.Status, res.OK = judge(c.Expect, res.Observed)
		switch {
		case cr.err != nil:
			res.Detail = cr.err.Error()
		case len(cr.inconclusive) > 0:
			res.Detail = strings.Join(cr.inconclusive, "; ")
		}
		if tr := fmt.Sprintf("shards/%sfail/%d/trace.txt", spec.Prefix(), i); exists(filepath.Join(n.runDir, tr)) {
			res.Trace = tr
		}
		n.addCase(res)
	}
}

// addCase records a control or regression result and raises the alarm for an
// unexpected one.
func (n *nightlyRun) addCase(res nightly.CaseResult) {
	n.logf("%s %s: %s (expected %s)", res.Role, res.Name, res.Status, res.Expect)
	if res.Role == "control" {
		n.rep.Controls = append(n.rep.Controls, res)
		if !res.OK {
			n.alarm("control %s: %s (expected %s%s; observed %s) %s", res.Name, res.Status, res.Expect, classSuffix(res.Class), res.Observed, res.Detail)
		}
		return
	}
	n.rep.Regression = append(n.rep.Regression, res)
	if !res.OK {
		n.alarm("regression plan %s: %s (expected %s%s; observed %s). A change of outcome: a fix upstream, or a plan that stopped being valid. %s", res.Name, res.Status, res.Expect, classSuffix(res.Class), res.Observed, res.Detail)
	}
}

func classSuffix(c string) string {
	if c == "" {
		return ""
	}
	return " " + c
}

// ---------------------------------------------------------------------
// The seed budget.

// seedTarget is the night's registry target with the nightly's per-seed
// timeout and its reading of "inconclusive".
type seedTarget struct {
	parent context.Context // the night: its deadline stops every run
	wasm   []byte          // the guest the night built (or took with -wasm)
	o      sim.RaftOptions // the night's resolved scenario options (cfg.Scenario.Args over sim.Defaults)
	// Target is the night's registry target (nightlyTarget): Name, Options
	// (sim.RunID of o) and Artifacts. Run is this type's own: the night has
	// its own bounds, deadline and reading of inconclusive.
	shard.Target
	bounds sim.Bounds // per-seed wall limit (Config.SeedTimeout, testSeedTimeout) and D4 watchdog (Config.Watchdog), preempting
}

// nightBounds are the nightly's bounds on one run: the wall limit enforced
// through a cancellable Ctx (Preempt), so a guest spinning without yielding
// is stopped too, and the D4 watchdog when configured.
func nightBounds(limit, watchdog time.Duration) sim.Bounds {
	return sim.Bounds{WallLimit: limit, Preempt: true, Watchdog: watchdog}
}

func (t *seedTarget) Run(seed uint64) (*shard.Outcome, error) {
	out, err := raft.RunBounded(t.bounds, t.parent, t.wasm, seed, t.o)
	if err != nil {
		return nil, err
	}
	o := raft.Outcome(out)
	o.Inconclusive = inconclusiveOf(out)
	if len(o.Inconclusive) > 0 {
		o.Trace = out.Result.Trace // kept, as for a failing seed
	}
	return o, nil
}

// Artifacts adds violations.txt (one violation per line) to the trace and
// fault plan, so the signature of a failing seed is known without replaying.
func (t *seedTarget) Artifacts(seed uint64, o *shard.Outcome) map[string][]byte {
	a := t.Target.Artifacts(seed, o)
	a["violations.txt"] = []byte(strings.Join(checker.Texts(o.Violations), "\n") + "\n")
	return a
}

// testSeedTimeout, when set by a test, replaces the config's seed_timeout for
// the seed budget only (the controls keep theirs), so a test can time out
// seeds without invalidating the night. Always zero outside tests.
var testSeedTimeout time.Duration

func (n *nightlyRun) runSeeds(ctx context.Context, deadline time.Time) {
	cfg, rep := n.cfg, n.rep
	// The scenario options: the night's registry target's flag set, the
	// config's raftsim args on top of its defaults.
	rt := n.rt
	fs := flag.NewFlagSet("scenario", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	o, resolve := rt.Flags(fs)
	if err := fs.Parse(cfg.Scenario.Args); err != nil {
		n.alarm("scenario.args: %v", err)
		rep.Seeds.Skipped = "bad scenario.args"
		return
	}
	if err := resolve(); err != nil {
		n.alarm("scenario.args: %v", err)
		rep.Seeds.Skipped = "bad scenario.args"
		return
	}
	n.seedOpts = *o
	n.seedOpts.Fast = true
	n.seedOpts.Compiler = n.comp
	seedTimeout := cfg.SeedTimeout
	if testSeedTimeout > 0 {
		seedTimeout = testSeedTimeout
	}
	tgt := &seedTarget{parent: ctx, Target: rt.Seed(sim.SeedSpec{Wasm: n.wasm, O: n.seedOpts}), wasm: n.wasm, o: n.seedOpts, bounds: nightBounds(seedTimeout, cfg.Watchdog)}

	from := n.state.NextSeed
	if from == 0 {
		from = cfg.Seeds.From
	}
	to := from + uint64(cfg.Seeds.Budget) - 1
	if to < from { // the budget runs past MaxUint64: stop there, the loop needs from <= to
		to = math.MaxUint64
	}
	if n.seedRange != nil {
		from, to = n.seedRange.A, n.seedRange.B
	}
	st := &rep.Seeds
	st.From, st.To, st.Planned, st.Jobs = from, to, plannedSeeds(from, to), n.jobs
	t0 := time.Now()
	next := from
	for a := from; ; a = next {
		b := shardEnd(a, to, uint64(cfg.Seeds.ShardSize))
		if time.Now().After(deadline) {
			st.Skipped = fmt.Sprintf("window: stopped at seed %d of %d..%d (%v of the %v window left for replays)", a, from, to, cfg.Window/5, cfg.Window)
			break
		}
		spec := shard.Spec{Target: tgt, Identity: n.identity, A: a, B: b, Jobs: n.jobs}
		meta, err := shard.Run(ctx, spec, n.be)
		if err != nil {
			st.Skipped = fmt.Sprintf("shard %d:%d did not complete: %v", a, b, err)
			break
		}
		st.Shards++
		st.Run += meta.Runs
		st.Bad += len(meta.Bad)
		st.Inconclusive += len(meta.Inconclusive)
		st.Errors += len(meta.Errors)
		next = b + 1
		n.collectQuarantine(spec, meta)
		n.logf("shard %d:%d: %d bad, %d inconclusive, %d errored (%.2f seeds/s so far)", a, b, len(meta.Bad), len(meta.Inconclusive), len(meta.Errors), float64(st.Run)/time.Since(t0).Seconds())
		if b == to { // not `a <= to`: a:MaxUint64 would never end, and a+size wraps
			break
		}
	}
	st.WallSecs = time.Since(t0).Seconds()
	if st.WallSecs > 0 {
		st.SeedsPerSec = float64(st.Run) / st.WallSecs
	}
	st.Clean = st.Run - st.Bad - st.Inconclusive - st.Errors
	if n.seedRange == nil {
		n.state.NextSeed = next
	}
	if st.Run > 0 && st.Clean == 0 && st.Bad == 0 {
		n.alarm("FAILED NIGHT: none of the %d seeds that ran was clean or a violation (%d inconclusive, %d errored or timed out); the night proves nothing", st.Run, st.Inconclusive, st.Errors)
	}
	if st.Skipped != "" {
		n.alarm("the seed budget was not spent in full: %s", st.Skipped)
	}
	sort.Slice(rep.Quarantine, func(i, j int) bool { return rep.Quarantine[i].Seed < rep.Quarantine[j].Seed })
}

// plannedSeeds is the number of seeds in [from, to], saturating at MaxInt
// (to-from+1 is 0 for the whole uint64 range and negative as an int past MaxInt).
func plannedSeeds(from, to uint64) int {
	if n := to - from + 1; n != 0 && n <= math.MaxInt {
		return int(n)
	}
	return math.MaxInt
}

// shardEnd is the last seed of the shard that starts at a, within [a, to] and
// at most size seeds long. It cannot wrap, whatever to is (a+size-1 can).
func shardEnd(a, to, size uint64) uint64 {
	if size == 0 || to-a < size {
		return to
	}
	return a + size - 1
}

// collectQuarantine lists the shard's seeds that are neither clean nor
// violating: a check that could not decide, a timeout, an error.
func (n *nightlyRun) collectQuarantine(spec shard.Spec, meta *shard.Meta) {
	if len(meta.Inconclusive)+len(meta.Errors) == 0 {
		return
	}
	data, err := n.be.Get(context.Background(), spec.Prefix()+"summary.jsonl")
	if err != nil {
		n.alarm("cannot read %s summary: %v", spec.ShardID(), err)
		return
	}
	recs, err := shard.ReadSummary(data)
	if err != nil {
		n.alarm("cannot parse %s summary: %v", spec.ShardID(), err)
		return
	}
	n.quarantineRecords(recs)
}

// quarantineRecords files the records that are neither clean nor violating:
// a check that could not decide, a timeout, a watchdog stop, an error. A
// filed record is never a hit. Forks (mangosim replay -branch records) are not
// seeds: they are skipped, so they can neither pad nor quarantine a night's
// seeds.
func (n *nightlyRun) quarantineRecords(recs []shard.Record) {
	recs, _ = shard.SeedRecords(recs)
	for _, r := range recs {
		switch {
		case r.Error != "":
			kind := nightly.QError
			switch {
			case strings.HasPrefix(r.Error, "watchdog:"):
				// A D4 watchdog stop (raft.RunBounded's prefix), not a timeout:
				// the run was stopped inside its limit, by one step that
				// held the CPU without yielding.
				kind = nightly.QWatchdog
			case strings.HasPrefix(r.Error, "timeout:"):
				kind = nightly.QTimeout
			}
			n.rep.Quarantine = append(n.rep.Quarantine, nightly.Quarantined{Seed: r.Seed, Kind: kind, Reason: r.Error})
		case !r.OK && r.Violations == 0 && len(r.Inconclusive) > 0:
			n.rep.Quarantine = append(n.rep.Quarantine, nightly.Quarantined{Seed: r.Seed, Kind: nightly.QInconclusive, Reason: strings.Join(r.Inconclusive, "; ")})
		}
	}
}

// ---------------------------------------------------------------------
// Hits.

type failingSeed struct {
	seed       uint64   // the failing run's seed
	dir        string   // fail/<seed>/ in the shard
	violations []string // the shard's violations.txt lines, one violation per line; never empty (failingSeeds skips a shard without any)
}

// Per night, at most maxPerGroup seeds of one violation shape are replayed,
// shrunk and filed (each under its own signature, which includes the fault
// kinds of its minimal plan, so two bugs of one shape are told apart), and at
// most maxHitSeeds seeds in all. The rest of a group is listed with the
// first hit of the group and not replayed.
const (
	maxPerGroup = 3
	maxHitSeeds = 24
)

// fileHits turns the night's failing seeds into hits. Seeds are grouped by
// the shape of their violations (class and location, no fault kinds); the
// lowest seeds of a group are replayed twice, and only a seed that replays
// twice to the trace it wrote is a hit. A hit is shrunk (when shrink_budget is
// set), signed with the fault kinds of its minimal plan, and filed under
// every distinct signature among ALL its violations.
func (n *nightlyRun) fileHits(ctx context.Context, db *nightly.DB) {
	rep, cfg := n.rep, n.cfg
	groups := map[string][]failingSeed{}
	var order []string
	for _, f := range n.failingSeeds() {
		var ids []string
		for _, v := range f.violations {
			ids = append(ids, nightly.SignatureOf(v, nil).ID)
		}
		sort.Strings(ids)
		key := strings.Join(slicesCompact(ids), ",")
		if _, ok := groups[key]; !ok {
			order = append(order, key)
		}
		groups[key] = append(groups[key], f)
	}
	slots := cfg.MaxNewClasses
	processed := 0
	for gi, key := range order {
		g := groups[key]
		var grouped []uint64
		for _, f := range g[min(len(g), maxPerGroup):] {
			grouped = append(grouped, f.seed)
		}
		first := true
		for i := 0; i < len(g) && i < maxPerGroup; i++ {
			if time.Now().After(n.hitDeadline) || ctx.Err() != nil || processed >= maxHitSeeds {
				n.alarm("failing seeds were not replayed (window or the cap of %d replayed seeds per night): groups from %d of %d on; they are in the shard directories, not hits yet", maxHitSeeds, gi+1, len(order))
				rep.Queue = db.Queue()
				return
			}
			processed++
			f := g[i]
			ok, viol, traceSHA, detail, confirmed := n.confirmOutcome(filepath.Join(f.dir, "trace.txt"))
			if !ok {
				rep.NonDeterministic = append(rep.NonDeterministic, nightly.NonDeterministic{Seed: f.seed, Detail: detail})
				n.alarm("determinism break (a top-priority simulator bug, not a finding): seed %d failed in the sweep but did not replay twice to the same trace: %s", f.seed, detail)
				continue
			}
			h := nightly.Hit{Run: n.runID, Commit: rep.Upstream.Commit, GuestSHA: rep.Build.GuestSHA, Seed: f.seed, TraceSHA: traceSHA, Violations: checker.Texts(viol)}
			if first {
				h.Seeds = grouped
			}
			first = false
			rec := nightly.HitRecord{Hit: h, Dir: filepath.ToSlash(filepath.Join("hits", fmt.Sprintf("seed-%d", f.seed))),
				DiskModel: confirmed.Result.DiskModel, StrictTags: confirmed.Result.StrictTags}
			if err := n.storeHit(&rec, f); err != nil {
				n.alarm("storing hit for seed %d: %v", f.seed, err)
				continue
			}
			var shrinker hitShrinker
			if n.cfg.ShrinkBudget > 0 {
				shrinker = n.shrinkClass
			}
			plans := signHit(&rec, shrinker, n.planKinds)
			for _, fl := range fileHit(db, &rec, plans, n.runID, &slots) {
				disp := ""
				switch {
				case fl.Reopened:
					disp = "REGRESSION: a class marked fixed was hit again; reopened and back at the head of the queue"
					n.alarm("REGRESSION: class %s (%s) was marked fixed and was hit again by seed %d at %.12s", fl.ID, fl.Class, f.seed, rep.Upstream.Commit)
				case fl.New && fl.Queued:
					disp = "new class, queued for verification"
					rep.NewClasses++
				case fl.New:
					disp = fmt.Sprintf("new class, deferred (cap of %d new classes per night)", cfg.MaxNewClasses)
					rep.NewClasses++
					rep.DeferredClasses++
				case fl.Queued:
					disp = "deferred class promoted to the queue"
				default:
					disp = "known class, attached to its existing entry (" + fl.Status + ")"
				}
				rec.Classes = append(rec.Classes, nightly.FilingRecord{Signature: fl.Signature, Disposition: disp, Shrunk: plans[fl.Class]})
				n.logf("hit seed %d %s: %s", f.seed, fl.ID, disp)
			}
			n.saveHitJSON(rec)
			rep.Hits = append(rep.Hits, rec)
		}
	}
	rep.Queue = db.Queue()
}

// slicesCompact drops adjacent duplicates of a sorted slice.
func slicesCompact(s []string) []string {
	var out []string
	for i, x := range s {
		if i == 0 || x != s[i-1] {
			out = append(out, x)
		}
	}
	return out
}

// failingSeeds reads the failing seeds of every shard of the night, by seed.
func (n *nightlyRun) failingSeeds() []failingSeed {
	var out []failingSeed
	keys, err := n.be.List(context.Background(), "")
	if err != nil {
		n.alarm("listing the night's shards: %v", err)
		return nil
	}
	for _, k := range keys {
		if !strings.HasSuffix(k, "/violations.txt") {
			continue
		}
		b, err := n.be.Get(context.Background(), k)
		if err != nil {
			continue
		}
		var lines []string
		for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			if l != "" {
				lines = append(lines, l)
			}
		}
		if len(lines) == 0 {
			continue
		}
		dir := filepath.Join(n.be.Root, filepath.FromSlash(strings.TrimSuffix(k, "violations.txt")))
		var seed uint64
		fmt.Sscan(filepath.Base(filepath.Dir(k)), &seed)
		out = append(out, failingSeed{seed: seed, dir: dir, violations: lines})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].seed < out[j].seed })
	return out
}

// confirm replays a trace twice (mangosim replay's code) and reports whether both
// replays reproduced it byte for byte, so they agree with each other on the
// trace hash, and the run violates. Only replay's "identical and violating"
// outcome (exit 1 with violations) confirms; a refusal (2), a difference (3),
// or a clean replay are not confirmations. It returns the violations of the
// replay and the hash.
func (n *nightlyRun) confirm(trace string) (ok bool, violations []checker.Violation, traceSHA, detail string) {
	ok, violations, traceSHA, detail, _ = n.confirmOutcome(trace)
	return
}

// confirmOutcome is confirm, also returning the first replay's outcome when
// ok (nil otherwise), for the hit's D9 labels.
func (n *nightlyRun) confirmOutcome(trace string) (ok bool, violations []checker.Violation, traceSHA, detail string, first *scenario.Outcome) {
	for i := 1; i <= 2; i++ {
		var so, se bytes.Buffer
		rc, out := replayFile(trace, n.wasmPath, n.cache, &so, &se)
		switch {
		case rc == int(sim.ReplayDiffers):
			return false, nil, "", fmt.Sprintf("replay %d: the trace DIFFERS (not deterministic): %s", i, lastLine(so.String())), nil
		case rc != int(sim.ReplayViolates) || out == nil:
			return false, nil, "", fmt.Sprintf("replay %d: exit %d: %s", i, rc, lastLine(so.String()+se.String())), nil
		case len(out.Report.Violations) == 0:
			return false, nil, "", fmt.Sprintf("replay %d reproduced the trace but the checker found no violation (inconclusive?)", i), nil
		}
		if first == nil {
			first = out
		} else if first.Result.TraceHash != out.Result.TraceHash {
			return false, nil, "", fmt.Sprintf("the two replays disagree: %s vs %s", first.Result.TraceHash, out.Result.TraceHash), nil
		}
	}
	return true, first.Report.Violations, first.Result.TraceHash, "", first
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}

// storeHit copies the hit's artifacts to hits/seed-<n>/ in the run
// directory, where `mangosim replay hits/seed-<n>/trace.txt` finds raft.wasm.
func (n *nightlyRun) storeHit(rec *nightly.HitRecord, f failingSeed) error {
	dir := filepath.Join(n.runDir, filepath.FromSlash(rec.Dir))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, name := range []string{"trace.txt", "faults.json", "violations.txt"} {
		b, err := os.ReadFile(filepath.Join(f.dir, name))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func (n *nightlyRun) saveHitJSON(rec nightly.HitRecord) {
	j, _ := json.MarshalIndent(rec, "", "  ")
	os.WriteFile(filepath.Join(n.runDir, filepath.FromSlash(rec.Dir), "hit.json"), append(j, '\n'), 0o644)
}

// hitShrinker shrinks a confirmed hit's plan keeping one violation class
// (`mangosim shrink -class`) and writes the minimal plan to out, a path under
// the run directory. ok: the plan was written. note: why it was not, or what
// to note about the shrink ("" = nothing).
type hitShrinker func(rec *nightly.HitRecord, class, out string) (ok bool, note string)

// violationsOf converts violation lines read from a hit record (JSON) into
// Violations, re-deriving each class; nil stays nil.
func violationsOf(lines []string) []checker.Violation {
	var vs []checker.Violation
	for _, l := range lines {
		vs = append(vs, checker.NewViolation(l))
	}
	return vs
}

// signHit shrinks a confirmed hit once per violation class its replay shows
// (shrink nil: shrinking is off) and signs each class with the fault kinds
// of its own minimal plan, or of the seed's own plan when the class was not
// shrunk (planKinds reads a plan by its path under the run directory). One
// shrink per class, not one for the hit: a shrink keeps one class, and its
// minimal plan may not show the others, so it can neither sign them nor be
// their minimal plan; the same bug seen alone on another night would get
// another signature. It returns the path of each shrunk class's minimal plan
// under the run directory, by checker.Class.
//
// The first class's plan is rec.Shrunk (shrunk.json) and its kinds are
// rec.FaultKinds; a hit with more classes also gets rec.ClassKinds, and the
// later classes' plans are shrunk.<k>.json (k = 2, 3, ...).
func signHit(rec *nightly.HitRecord, shrink hitShrinker, planKinds func(rel string) []string) map[string]string {
	classes := (&checker.Report{Violations: violationsOf(rec.Violations)}).Classes()
	seedKinds := planKinds(path.Join(rec.Dir, "faults.json"))
	plans := map[string]string{}
	var notes []string
	rec.Shrunk, rec.ShrinkNote, rec.FaultKinds, rec.ClassKinds = "", "", seedKinds, nil
	for i, c := range classes {
		kinds := seedKinds
		if shrink != nil {
			name := "shrunk.json"
			if i > 0 {
				name = fmt.Sprintf("shrunk.%d.json", i+1)
			}
			out := path.Join(rec.Dir, name)
			ok, note := shrink(rec, c, out)
			if ok {
				plans[c] = out
				kinds = planKinds(out)
			}
			if note != "" && len(classes) > 1 {
				note = c + ": " + note
			}
			if note != "" {
				notes = append(notes, note)
			}
		}
		if i == 0 {
			rec.Shrunk, rec.FaultKinds = plans[c], kinds
		}
		if len(classes) > 1 {
			if rec.ClassKinds == nil {
				rec.ClassKinds = map[string][]string{}
			}
			rec.ClassKinds[c] = kinds
		}
	}
	rec.ShrinkNote = strings.Join(notes, "; ")
	return plans
}

// fileHit files a signed hit (signHit) in the class database, once per
// distinct signature among its violations, and points each class at its own
// minimal plan (plans, by class, paths under the run directory runID); a
// class that was not shrunk keeps the minimal plan it has.
func fileHit(db *nightly.DB, rec *nightly.HitRecord, plans map[string]string, runID string, slots *int) []nightly.Filing {
	fl := db.File(rec.Hit, slots)
	for _, f := range fl {
		if p := plans[f.Class]; p != "" {
			db.SetShrunk(f.ID, path.Join(runID, p))
		}
	}
	return fl
}

// shrinkClass is the nightly's hitShrinker: `mangosim shrink -class` (Q1) on a
// confirmed hit, within the night's window. Its log goes next to the plan
// (shrunk.json: shrink.log; shrunk.<k>.json: shrink.<k>.log).
func (n *nightlyRun) shrinkClass(rec *nightly.HitRecord, class, out string) (bool, string) {
	if time.Now().After(n.hitDeadline) {
		return false, "not shrunk: window exhausted"
	}
	shrunk := filepath.Join(n.runDir, filepath.FromSlash(out))
	logPath := filepath.Join(filepath.Dir(shrunk), "shrink"+strings.TrimPrefix(strings.TrimSuffix(filepath.Base(shrunk), ".json"), "shrunk")+".log")
	var log bytes.Buffer
	// Every candidate run gets the seed timeout and the night's deadline; a
	// candidate that hits either counts as "not reproduced".
	rc, timedOut := shrinkRun([]string{"-wasm", n.wasmPath, "-plan", filepath.Join(n.runDir, filepath.FromSlash(rec.Dir), "faults.json"), "-class", class,
		"-budget", fmt.Sprint(n.cfg.ShrinkBudget), "-o", shrunk, "-q", "-cache", n.cache}, &log, &log, shrinkLimits{Ctx: n.ctx, PerRun: n.cfg.SeedTimeout})
	os.WriteFile(logPath, log.Bytes(), 0o644)
	note := ""
	if timedOut > 0 {
		note = fmt.Sprintf("%d shrink run(s) timed out (counted as not reproduced)", timedOut)
	}
	if rc != 0 {
		note = fmt.Sprintf("shrink exited %d (see %s): %s", rc, filepath.Base(logPath), lastLine(log.String()))
		if timedOut > 0 {
			note += fmt.Sprintf(" [%d run(s) timed out]", timedOut)
		}
		return false, note
	}
	return true, note
}

// planKinds are the fault kinds of a plan, by its path under the run
// directory (nil if it does not read). The plan is listed, not run, but its
// note is logged as at every reader, so no ParsePlan caller drops it.
func (n *nightlyRun) planKinds(rel string) []string {
	b, err := os.ReadFile(filepath.Join(n.runDir, filepath.FromSlash(rel)))
	if err != nil {
		return nil
	}
	p, note, err := host.ParsePlan(b)
	if err != nil {
		return nil
	}
	if note != "" {
		n.logf("%s: %s", rel, note)
	}
	var kinds []string
	for _, f := range p.Faults {
		kinds = append(kinds, f.Kind)
	}
	return kinds
}

// ---------------------------------------------------------------------

// finish writes run.json, the class database, state.json and the dashboards,
// and returns the exit code. db is nil when nothing ran.
func (n *nightlyRun) finish(db *nightly.DB) int {
	rep := n.rep
	rep.WallSecs = time.Since(n.start).Seconds()
	if db == nil {
		var err error
		if db, err = nightly.LoadDB(n.targetDir, n.cfg.Target, n.cfg.HarnessVersion); err != nil {
			fmt.Fprintln(n.stderr, "mangosim nightly:", err)
			return 2
		}
		rep.Queue = db.Queue()
	}
	write := func(what string, err error) bool {
		if err != nil {
			fmt.Fprintf(n.stderr, "mangosim nightly: writing %s: %v\n", what, err)
		}
		return err == nil
	}
	ok := write("run.json", rep.Save(n.runDir))
	ok = write("classes.json", db.Save(n.targetDir)) && ok
	ok = write("state.json", n.state.Save(n.targetDir)) && ok
	hist, err := nightly.History(n.targetDir)
	ok = write("history", err) && ok
	for _, p := range []struct {
		path, base string // path: the dashboard file to write; base: the links' prefix, "" beside the shards, "<runID>/" from the target's index
	}{
		{filepath.Join(n.runDir, "dashboard.html"), ""},
		{filepath.Join(n.targetDir, "index.html"), n.runID + "/"},
	} {
		page, err := nightly.Dashboard(rep, db, hist, p.base)
		if err == nil {
			err = os.WriteFile(p.path, page, 0o644)
		}
		ok = write(p.path, err) && ok
	}
	if !ok {
		return 2
	}
	s := rep.Seeds
	fmt.Fprintf(n.stdout, "nightly %s run %s commit=%.12s build=%s guest=%.12s\n", rep.Target, rep.RunID, rep.Upstream.Commit, rep.Build.Status, rep.Build.GuestSHA)
	for _, c := range append(append([]nightly.CaseResult{}, rep.Controls...), rep.Regression...) {
		fmt.Fprintf(n.stdout, "  %s %s: %s\n", c.Role, c.Name, c.Status)
	}
	fmt.Fprintf(n.stdout, "  seeds %d..%d: run=%d clean=%d bad=%d inconclusive=%d errors=%d wall=%v seeds/s=%.2f (j=%d)\n",
		s.From, s.To, s.Run, s.Clean, s.Bad, s.Inconclusive, s.Errors, time.Duration(s.WallSecs*float64(time.Second)).Round(time.Second), s.SeedsPerSec, s.Jobs)
	fmt.Fprintf(n.stdout, "  hits=%d new classes=%d deferred=%d queue=%d quarantined=%d nondeterministic=%d\n",
		len(rep.Hits), rep.NewClasses, rep.DeferredClasses, rep.Queue, len(rep.Quarantine), len(rep.NonDeterministic))
	fmt.Fprintf(n.stdout, "  wall %v of a %s window -> %s\n  dashboard %s\n", time.Since(n.start).Round(time.Second), rep.Window, n.runDir, filepath.Join(n.runDir, "dashboard.html"))
	for _, a := range rep.Alarms {
		fmt.Fprintln(n.stdout, "  ALARM:", a)
	}
	if len(rep.Alarms) > 0 {
		return 1
	}
	return 0
}
