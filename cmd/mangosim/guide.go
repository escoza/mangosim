package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/coverage"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/guide"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"
)

// guideMeta is <out>/guide.json: everything a replay or a resume needs to
// rebuild the search (its config and the raft options), written first.
type guideMeta struct {
	Format      string   `json:"format"`               // "mangosim-guide"
	Mode        string   `json:"mode"`                 // guide.ModeGuided or guide.ModeRandom
	GuideSeed   uint64   `json:"guide_seed"`           // seed of the search's own choices
	First       uint64   `json:"first_seed"`           // first fresh seed
	Batch       int      `json:"batch"`                // runs per batch
	Warmup      int      `json:"warmup"`               // fresh runs before the first mutant
	PFresh      int      `json:"pfresh"`               // percent fresh seeds after warmup
	MaxFaults   int      `json:"max_faults"`           // most faults OpAdd grows a plan to
	Runs        int      `json:"runs,omitempty"`       // run budget; 0 = none
	CPU         string   `json:"cpu_budget,omitempty"` // CPU budget as a duration; "" = none
	Args        []string `json:"args"`                 // raft option flags (sim.Args)
	GuestSHA256 string   `json:"guest_sha256"`         // sha256 of the guest the search ran
}

// guideClass is a violation class's first hit.
type guideClass struct {
	FirstRun int     `json:"first_run"`   // index of the first run with the class
	FirstCPU float64 `json:"first_cpu_s"` // search CPU seconds when that run's batch ended
	Runs     int     `json:"runs"`        // runs with the class
}

// guideSummary is <out>/summary.json.
type guideSummary struct {
	Mode      string                 `json:"mode"`                      // guided or random
	Runs      int                    `json:"runs"`                      // runs made
	Mutants   int                    `json:"mutants"`                   // runs of mutated plans
	Corpus    int                    `json:"corpus"`                    // runs that reached a new key
	CPU       float64                `json:"cpu_s"`                     // search CPU seconds (user+sys)
	Wall      float64                `json:"wall_s"`                    // wall seconds of this invocation
	Coverage  coverage.Counts        `json:"coverage"`                  // distinct keys over all runs
	BadRuns   int                    `json:"bad_runs"`                  // runs with a violation
	FirstBad  int                    `json:"first_bad_run"`             // index of the first bad run; -1: none
	FirstCPU  float64                `json:"first_bad_cpu_s,omitempty"` // CPU seconds at the first bad run's batch end
	Classes   map[string]*guideClass `json:"classes"`                   // violation class -> its first hit
	Curve     [][2]int               `json:"curve"`                     // [runs, distinct keys] every 100 runs and at the end
	CoverKeys []string               `json:"coverage_keys"`             // the distinct keys, sorted
}

// guideFlags are the mangosim guide flags registerGuide put on a flag set.
type guideFlags struct {
	// wasmPath is -wasm (default the target's WASM); cacheDir is -cache.
	wasmPath, cacheDir *string
	// mode is -mode; out is -out; resume and replay name earlier log dirs;
	// only is -only's run indices (with -replay).
	mode, out, resume, replay, only *string
	// runs is -runs; batch, warmup, pfresh and maxFaults are the search's
	// shape; jobs is -j.
	runs, batch, warmup, pfresh, maxFaults, jobs *int
	// cpu is -cpu, the equal-cost budget (0 = none).
	cpu *time.Duration
	// first is -first (the first fresh seed); gseed is -guide-seed.
	first, gseed *uint64
	// o is the target's scenario options (sim.Target.Flags), set by Parse.
	o *sim.RaftOptions
	// resolve finishes o after Parse (sim.Target.Flags); its error fails the
	// command.
	resolve func() error
	// lookupTarget resolves -target after Parse (targetFlag).
	lookupTarget func() (sim.Target, error)
}

// registerGuide registers every mangosim guide flag on fs, the scenario flags
// with rt's defaults. guideCmd and the -target pre-parse (targetPre) both
// call it, so the pre-parse reads args with the same flags as the real parse.
func registerGuide(fs *flag.FlagSet, rt sim.Target) guideFlags {
	var v guideFlags
	v.wasmPath = fs.String("wasm", rt.WASM, "guest module")
	v.mode = fs.String("mode", guide.ModeGuided, "guided (mutate plans that reached new coverage) or random (fresh seeds only: a sweep)")
	v.runs = fs.Int("runs", 0, "stop after this many runs")
	v.cpu = fs.Duration("cpu", 0, "stop at the first batch boundary after this much process CPU (user+sys), e.g. 3h; the equal-cost budget")
	v.first = fs.Uint64("first", 1, "first fresh seed")
	v.gseed = fs.Uint64("guide-seed", 1, "seed of the search's own choices")
	v.batch = fs.Int("batch", 24, "runs per batch (part of the search: the log does not depend on -j)")
	v.warmup = fs.Int("warmup", 0, "fresh runs before the first mutant (0 = -batch)")
	v.pfresh = fs.Int("pfresh", 20, "percent of fresh seeds among a guided batch after warmup")
	v.maxFaults = fs.Int("max-faults", 10, "most faults a mutant gets by adding")
	v.jobs = fs.Int("j", runtime.NumCPU(), "parallel runs")
	v.cacheDir = fs.String("cache", "", "persistent wazero compilation cache dir")
	v.out = fs.String("out", "", "output dir: guide.json, log.jsonl, summary.json, fail/<run>/faults.json")
	v.resume = fs.String("resume", "", "continue the search in this earlier -out dir (its guide.json and log.jsonl); writes the whole log to -out")
	v.replay = fs.String("replay", "", "re-run the runs of this -out dir from their recorded choices and compare trace hashes (exit 1 on a mismatch)")
	v.only = fs.String("only", "", "with -replay: run indices to re-run, comma-separated (default all)")
	v.o, v.resolve = rt.Flags(fs)
	v.lookupTarget = targetFlag(fs)
	return v
}

// guideCmd is `mangosim guide`: coverage-guided search over raft fault plans
// (Q2), or a random sweep through the same driver (-mode random) for an
// equal-cost comparison. See package guide.
func guideCmd(args []string, stdout, stderr io.Writer) int {
	fail := func(a ...any) int { fmt.Fprintln(stderr, append([]any{"mangosim guide:"}, a...)...); return 2 }
	// The named target's fields, read before the flags parse (targetPre):
	// the -wasm default and the scenario flags come from the registry entry,
	// not from literals here. The run path below (raftGuide, its runs, the
	// coverage read of their traces) is the default target's scenario, so a
	// known target other than it is refused naming it (defaultOnlyTarget).
	rt, err := targetPre("guide", args, func(fs *flag.FlagSet, def sim.Target) func() (sim.Target, error) {
		return registerGuide(fs, def).lookupTarget
	})
	if err != nil {
		return fail(err)
	}
	if err := defaultOnlyTarget("guide", "-target", rt); err != nil {
		return fail(err)
	}
	fs := flag.NewFlagSet("guide", flag.ContinueOnError)
	fs.SetOutput(stderr)
	v := registerGuide(fs, rt)
	wasmPath, mode := v.wasmPath, v.mode
	runs, cpu, first, gseed := v.runs, v.cpu, v.first, v.gseed
	batch, warmup, pfresh, maxFaults, jobs := v.batch, v.warmup, v.pfresh, v.maxFaults, v.jobs
	cacheDir, out, resume, replay, only := v.cacheDir, v.out, v.resume, v.replay, v.only
	o, resolve := v.o, v.resolve
	if err := fs.Parse(args); err != nil {
		return 2
	}
	// A -target behind a non-flag word (`-- -target memberlist`) was never
	// read: the parser stops at the first non-flag word. Refuse the leftover
	// words instead of silently running the default target's scenario
	// (noLeftoverArgs).
	if err := noLeftoverArgs("guide", fs); err != nil {
		return fail(err)
	}
	// No re-resolution of the parsed -target here, unlike shrink: guide has
	// no -plan path, the throwaway parse (targetPre) and this one parse the
	// same args with the same flag names (every registry target registers
	// the same names, TestTargetsRegisterTheSameFlags), so a parse that
	// consumed every word read the same -target the flags were registered
	// for, and defaultOnlyTarget above refused every other known one.
	// Shrink keeps its check because a plan's args are parsed into its
	// FlagSet before the command line.
	from := *replay
	if from == "" {
		from = *resume
	}
	var prior []guide.Record
	var meta guideMeta
	if from != "" {
		var err error
		if meta, prior, o, resolve, err = guideLoad(from, rt); err != nil {
			return fail(err)
		}
	}
	if err := resolve(); err != nil {
		return fail(err)
	}
	if o.Swarm || o.Branch != nil || o.Plan != nil {
		return fail("-swarm, -branch and -plan do not combine with guide (it makes its own plans)")
	}
	comp, err := compilerFor(*cacheDir)
	if err != nil {
		return fail(err)
	}
	o.Compiler, o.Fast = comp, true
	wasm, err := os.ReadFile(*wasmPath)
	if err != nil {
		return fail(err)
	}
	hdr := host.NewHeader(wasm, 0, nil, disk.Strict) // build identity only
	if from != "" && meta.GuestSHA256 != hdr.GuestSHA256 {
		return fail("guest differs from the log's:", hdr.GuestSHA256, "vs", meta.GuestSHA256)
	}
	tgt := &raftGuide{wasm: wasm, o: *o, g: scenario.GuestOf(wasm)}
	if *replay != "" {
		code, err := guideReplay(tgt, prior, *only, *jobs, *replay, stdout)
		if err != nil {
			return fail(err)
		}
		return code
	}
	if *out == "" {
		return fail("usage: mangosim guide -out DIR [-mode guided|random] [-runs N] [-cpu D] [-wasm raft.wasm] [-j N] [raft options]; mangosim guide -replay DIR [-only i,j]; mangosim guide -resume DIR -out DIR2")
	}
	cfg := guide.Config{Mode: *mode, Seed: *gseed, First: *first, Runs: *runs, CPU: *cpu, Batch: *batch, Jobs: *jobs,
		Warmup: *warmup, PFresh: *pfresh, MaxFaults: *maxFaults}
	if *resume != "" {
		// The search is the log's; only the budget may change.
		cfg.Mode, cfg.Seed, cfg.First, cfg.Batch, cfg.Warmup, cfg.PFresh, cfg.MaxFaults =
			meta.Mode, meta.GuideSeed, meta.First, meta.Batch, meta.Warmup, meta.PFresh, meta.MaxFaults
		if abs(*out) == abs(*resume) {
			return fail("-out must differ from -resume (the resumed log is rewritten to -out)")
		}
	}
	meta = guideMeta{Format: "mangosim-guide", Mode: cfg.Mode, GuideSeed: cfg.Seed, First: cfg.First, Batch: cfg.Batch, Warmup: cfg.Warmup,
		PFresh: cfg.PFresh, MaxFaults: cfg.MaxFaults, Runs: cfg.Runs, Args: sim.Args(*o), GuestSHA256: hdr.GuestSHA256}
	if cfg.CPU > 0 {
		meta.CPU = cfg.CPU.String()
	}
	if err := guideSearch(tgt, cfg, prior, meta, comp, wasm, *out, stdout); err != nil {
		return fail(err)
	}
	return 0
}

// guideLoad reads an earlier -out dir (for -replay or -resume) and returns
// its meta and records, with the options its recorded args give (the
// command's registry target rt's flag set, the same one guideCmd parses).
func guideLoad(dir string, rt sim.Target) (guideMeta, []guide.Record, *sim.RaftOptions, func() error, error) {
	meta, prior, err := readGuide(dir)
	if err != nil {
		return meta, nil, nil, nil, err
	}
	pf := flag.NewFlagSet("guide.json", flag.ContinueOnError)
	pf.SetOutput(io.Discard)
	o, resolve := rt.Flags(pf)
	if err := pf.Parse(meta.Args); err != nil {
		return meta, nil, nil, nil, fmt.Errorf("guide.json args: %w", err)
	}
	return meta, prior, o, resolve, nil
}

// guideReplay re-runs the runs of a log (only: comma-separated indices, ""
// for all) from their recorded choices and reports the ones whose trace
// differs. The code is 1 on any difference.
func guideReplay(tgt *raftGuide, prior []guide.Record, only string, jobs int, dir string, stdout io.Writer) (int, error) {
	var sel []int
	if only != "" {
		for _, f := range strings.Split(only, ",") {
			i, err := strconv.Atoi(strings.TrimSpace(f))
			if err != nil {
				return 0, fmt.Errorf("bad -only: %s", only)
			}
			sel = append(sel, i)
		}
	}
	t0 := time.Now()
	ms, err := guide.Replay(context.Background(), tgt, prior, sel, jobs)
	if err != nil {
		return 0, err
	}
	n := len(sel)
	if sel == nil {
		n = len(prior)
	}
	for _, m := range ms {
		fmt.Fprintf(stdout, "run %d: trace DIFFERS (log %s, replay %s)\n", m.I, m.Want, m.Got)
	}
	fmt.Fprintf(stdout, "replay %s: %d runs, %d differ, wall=%v\n", dir, n, len(ms), time.Since(t0).Round(time.Millisecond))
	if len(ms) > 0 {
		return 1, nil
	}
	return 0, nil
}

// guideSearch runs the search of cfg (continuing prior) and writes guide.json,
// log.jsonl, fail/<run>/ and summary.json into out.
func guideSearch(tgt *raftGuide, cfg guide.Config, prior []guide.Record, meta guideMeta, comp *host.Compiler, wasm []byte, out string, stdout io.Writer) error {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	mj, _ := json.MarshalIndent(meta, "", "  ")
	if err := os.WriteFile(filepath.Join(out, "guide.json"), append(mj, '\n'), 0o644); err != nil {
		return err
	}
	lf, err := os.Create(filepath.Join(out, "log.jsonl"))
	if err != nil {
		return err
	}
	defer lf.Close()
	// Compile once before the workers start.
	if err := host.Warm(wasm, true, comp); err != nil {
		return err
	}
	t0 := time.Now()
	enc := json.NewEncoder(lf)
	recs, err := guide.Search(context.Background(), tgt, cfg, prior, func(r guide.Record, p *host.Plan) error {
		if r.Bad {
			if err := saveFail(out, r, p); err != nil {
				return err
			}
		}
		return enc.Encode(r)
	})
	if err != nil {
		return err
	}
	sum := guideSummarize(cfg.Mode, recs, time.Since(t0))
	sj, _ := json.MarshalIndent(sum, "", "  ")
	if err := os.WriteFile(filepath.Join(out, "summary.json"), append(sj, '\n'), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "guide %s runs=%d mutants=%d corpus=%d cpu=%.0fs wall=%v bad=%d first_bad=%d classes=%d coverage %s -> %s\n",
		sum.Mode, sum.Runs, sum.Mutants, sum.Corpus, sum.CPU, time.Since(t0).Round(time.Second), sum.BadRuns, sum.FirstBad, len(sum.Classes), sum.Coverage, out)
	return nil
}

func abs(p string) string { a, _ := filepath.Abs(p); return filepath.Clean(a) }

// guideSummarize computes summary.json from a log.
func guideSummarize(mode string, recs []guide.Record, wall time.Duration) *guideSummary {
	s := &guideSummary{Mode: mode, Runs: len(recs), FirstBad: -1, Classes: map[string]*guideClass{}, Wall: wall.Seconds()}
	all := coverage.Set{}
	for _, r := range recs {
		all.AddKeys(r.NewKeys)
		if r.Kind == guide.Mutate {
			s.Mutants++
		}
		if len(r.NewKeys) > 0 {
			s.Corpus++
		}
		if r.Bad {
			s.BadRuns++
			if s.FirstBad < 0 {
				s.FirstBad, s.FirstCPU = r.I, r.CPU
			}
		}
		for _, c := range r.Classes {
			if s.Classes[c] == nil {
				s.Classes[c] = &guideClass{FirstRun: r.I, FirstCPU: r.CPU}
			}
			s.Classes[c].Runs++
		}
		if (r.I+1)%100 == 0 || r.I == len(recs)-1 {
			s.Curve = append(s.Curve, [2]int{r.I + 1, len(all)})
		}
		s.CPU = r.CPU
	}
	s.Coverage, s.CoverKeys = all.Counts(), all.Keys()
	return s
}

// readGuide reads an -out dir's guide.json and log.jsonl.
func readGuide(dir string) (guideMeta, []guide.Record, error) {
	var m guideMeta
	b, err := os.ReadFile(filepath.Join(dir, "guide.json"))
	if err != nil {
		return m, nil, err
	}
	if err := json.Unmarshal(b, &m); err != nil || m.Format != "mangosim-guide" {
		return m, nil, fmt.Errorf("%s/guide.json: not a guide log (%v)", dir, err)
	}
	f, err := os.Open(filepath.Join(dir, "log.jsonl"))
	if err != nil {
		return m, nil, err
	}
	defer f.Close()
	var recs []guide.Record
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<24)
	for sc.Scan() {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		var r guide.Record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			break // a torn last line: the search re-runs its batch
		}
		if r.I != len(recs) {
			return m, nil, fmt.Errorf("%s/log.jsonl: record %d has index %d", dir, len(recs), r.I)
		}
		recs = append(recs, r)
	}
	if err := sc.Err(); err != nil && !errors.Is(err, io.EOF) {
		return m, nil, err
	}
	return m, recs, nil
}

// raftGuide is the raft scenario as a guide.Target.
type raftGuide struct {
	wasm []byte          // guest module
	o    sim.RaftOptions // raft options every run uses (Plan set per run)
	g    scenario.Guest  // what plan generation needs to know of the guest
}

func (t *raftGuide) Servers() int {
	if t.o.Servers == 0 {
		return 3
	}
	return t.o.Servers
}

func (t *raftGuide) Plan(seed uint64) (*host.Plan, error) { return scenario.PlanFor(seed, t.o, t.g) }

func (t *raftGuide) Run(p *host.Plan) (*guide.Result, error) {
	o := t.o
	o.Plan = p
	out, err := scenario.Run(t.wasm, p.Seed, o)
	if err != nil {
		return nil, err
	}
	return &guide.Result{TraceSHA256: out.Result.TraceHash, Cover: coverage.Analyze(out.Result.Trace), Bad: out.Bad(), Classes: out.Report.Classes()}, nil
}

// saveFail writes a bad run's plan to <out>/fail/<run>/faults.json, which
// `raftsim -plan` (and `mangosim shrink -plan`) replays.
func saveFail(out string, r guide.Record, p *host.Plan) error {
	dir := filepath.Join(out, "fail", strconv.Itoa(r.I))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "faults.json"), p.Marshal(), 0o644)
}
