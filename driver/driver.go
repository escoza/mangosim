// Package driver is the shared sweep driver of the adapter judge hosts
// (paxisim, ...): it parses the command line, runs a seed range of
// one guest under the host, judges each seed with the target's own checker,
// prints one block per seed and the closing TOTAL / KNOWN / CLASS / WCLASS
// lines, writes failing seeds under -out and the -hashes rows. A target is a
// Target[R] literal: R is the target's own checker report, which the driver
// never reads; the target's functions do. SPEC.md is the contract.
package driver

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/knownbug"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
)

// Verdicts of a seed.
const (
	Clean        = "clean"
	Violating    = "violating"
	Known        = "known"      // every violation is a knownbug row (Judge)
	KnownWarn    = "known-warn" // known, and Known.Warn holds (targets with Warn only)
	Inconclusive = "inconclusive"
	Errored      = "errored"
)

// Target is one judge host: its names and defaults, and the functions that
// read its checker report R.
type Target[R any] struct {
	Prog        string                                                                                                  // flag-set name and the "<prog>:" error prefix ("paxisim")
	Name        string                                                                                                  // plan.Target and knownbug target name ("nsq")
	DefaultWASM string                                                                                                  // -wasm default
	Defaults    [][2]string                                                                                             // flag/value pairs set over sim.Defaults(), in order, before the command line
	Timeout     time.Duration                                                                                           // -timeout default: wall-clock limit of one seed
	TimeoutHelp string                                                                                                  // -timeout's help text (each target keeps the wording it had before the driver)
	Cache       bool                                                                                                    // the -cache flag exists: Parse registers it and Main uses the value as host.NewCompiler's cache dir
	Check       func(trace []byte, seed uint64, o sim.RaftOptions) (*R, error)                                          // the target's checker on a run's trace, seed and resolved options; nil when RunSeed is set
	RunSeed     func(wasm []byte, seed uint64, o sim.RaftOptions, timeout time.Duration) (*scenario.Outcome, *R, error) // set: runs the seed itself (paxiadapter.RunCut: wall-bound run, stop-at-panic re-run) and returns the outcome and report; it replaces the default scenario.Run + Check, and the report may carry data the trace alone does not give
	Verdict     func(rep *R) string                                                                                     // Clean, Violating, Inconclusive or Errored
	Classes     func(rep *R) []string                                                                                   // hard classes: CLASS lines and the -hashes row's classes
	WarnClasses func(rep *R) []string                                                                                   // warning classes: WCLASS lines of inconclusive and known-warn seeds
	Lines       func(r SeedResult[R]) string                                                                            // the seed's stdout block (seed line and detail lines), newline-terminated
	Known       *KnownRule[R]                                                                                           // nil: no known verdict, no " known=" suffix, no KNOWN lines, out/fail only
	Ops         func(rep *R) int                                                                                        // the run's workload count (natsim: publish attempts, paxisim: client ops), every record's client_ops; 0 on a clean or inconclusive seed makes it Errored (no workload ran); nil: no guard, no count
	TotalSuffix func(rs []SeedResult[R]) string                                                                         // appended to TOTAL after the known suffix, over the seeds without Err (Trace cleared; Rep is kept until TOTAL, so an R that carries run data drops it in Hook.Write); nil = ""
	Extra       *Hook[R]                                                                                                // the target's own command line and run; nil: the driver's Parse, setup, Run, writeSeed and ExitCode
}

// Hook is the extension point Target.Extra holds: the sweep steps a target
// whose command line and run the driver's own do not fit replaces (natsim:
// its own flags, the settle re-run and the -plan replay). Parse and Run are
// required (Validate); the other fields are optional and nil keeps the
// driver's step.
type Hook[R any] struct {
	// Parse parses the command line into the Config: the target's own
	// flags, since the driver's scenario flags belong to another guest.
	// Flag errors go to stderr through the target's flag set; flag.ErrHelp
	// comes back as is.
	Parse func(args []string, stderr io.Writer) (*Config, error)
	// Setup runs once before the seeds, after the wasm is read, and makes
	// ready whatever its runs need (natsim: the guest's mask and mutant
	// gates and host.Warm). Set: the driver makes no compiler and does not
	// Warm. An error exits 2.
	Setup func(c *Config) error
	// Run runs one seed, the place a seed runs when the driver's Run does
	// not fit. On a run error it returns the result with Verdict Errored
	// and Err set, and the error, as Run does.
	Run func(t Target[R], c *Config, s uint64, reg knownbug.Registry) (SeedResult[R], error)
	// Write writes a seed's files after its lines are printed, for every
	// seed without a run error; the hook decides what (the driver's
	// writeSeed writes only non-clean seeds under -out). An error stops the
	// sweep: exit 2 without TOTAL.
	Write func(c *Config, r SeedResult[R]) error
	// Exit computes the sweep's exit status from the verdict counts
	// (ExitCode otherwise).
	Exit func(c *Config, verdicts map[string]int) int
}

// KnownRule is the known-bug part of a Target (named apart from the Known verdict const).
type KnownRule[R any] struct {
	Run  func(rep *R, plan *host.Plan, o sim.RaftOptions) knownbug.Run // the run as knownbug.Judge sees it
	Warn func(rep *R) bool                                             // non-nil: a known seed for which it holds is KnownWarn; nil: stays Known
}

// SeedResult is one seed's outcome.
type SeedResult[R any] struct {
	Seed    uint64          // the seed that was run
	SHA     string          // the trace's sha256 (host.Result.TraceHash)
	Virt    time.Duration   // virtual time the run ended (host.Result.VirtEnd)
	End     time.Duration   // virtual time printed after end= (host.Result.VirtEnd)
	Trace   []byte          // the run's trace, written to -out for a non-clean seed
	Faults  string          // Kinds joined by ","
	Kinds   []string        // fault kinds the plan drew, sorted; empty without faults
	Plan    *host.Plan      // the seed's fault plan (Target = Target.Name); nil when scenario.PlanFor fails
	Options sim.RaftOptions // the options the run used (scenario.Outcome.Options)
	Rep     *R              // the checker's report; nil when Err is set
	Verdict string          // one of the verdict consts
	Known   []string        // knownbug row IDs that explain every violation; nil unless Verdict is Known or KnownWarn
	Ops     int             // Target.Ops of Rep (guardOps); 0 without Target.Ops or with Err
	Err     error           // the run's error; non-nil means errored with no report
}

// Config is the parsed command line, plus the guest Main reads.
type Config struct {
	O        sim.RaftOptions // scenario flags; Main sets O.Compiler
	WasmPath string          // -wasm: guest module path
	Seeds    string          // -seeds a:b as given
	Range    shard.SeedRange // -seeds parsed, First <= Last
	Out      string          // -out: directory for non-clean seeds; "" = none
	Hashes   string          // -hashes: file for the per-seed hash rows; "" = none
	Cache    string          // -cache (Target.Cache only): wazero compilation cache dir; "" = in-memory
	Jobs     int             // -j: parallel runs
	Timeout  time.Duration   // -timeout: wall-clock limit of one seed (a seed over it errors)
	OptArgs  []string        // the option args the TOTAL line prints as options=; nil = sim.Args(O) (a target whose Parse is the driver's)
	Wasm     []byte          // the guest read from WasmPath (Main); nil after Parse
}

// Validate reports the first required Target field that is not set.
func Validate[R any](t Target[R]) error {
	switch {
	case t.Prog == "":
		return errors.New("driver: Target.Prog not set")
	case t.Name == "":
		return errors.New("driver: Target.Name not set")
	case t.DefaultWASM == "":
		return errors.New("driver: Target.DefaultWASM not set")
	case t.Timeout <= 0:
		return errors.New("driver: Target.Timeout not set")
	case t.TimeoutHelp == "":
		return errors.New("driver: Target.TimeoutHelp not set")
	case t.Check == nil && t.RunSeed == nil && (t.Extra == nil || t.Extra.Run == nil):
		return errors.New("driver: Target.Check or Target.RunSeed not set")
	case t.Check != nil && t.RunSeed != nil:
		return errors.New("driver: Target.Check and Target.RunSeed both set (RunSeed replaces Check)")
	case t.Verdict == nil:
		return errors.New("driver: Target.Verdict not set")
	case t.Classes == nil:
		return errors.New("driver: Target.Classes not set")
	case t.WarnClasses == nil:
		return errors.New("driver: Target.WarnClasses not set")
	case t.Lines == nil:
		return errors.New("driver: Target.Lines not set")
	case t.Known != nil && t.Known.Run == nil:
		return errors.New("driver: Target.Known.Run not set")
	case t.Extra != nil && t.Extra.Parse == nil:
		return errors.New("driver: Target.Extra.Parse not set")
	case t.Extra != nil && t.Extra.Run == nil:
		return errors.New("driver: Target.Extra.Run not set")
	}
	return nil
}

// Parse parses the command line over the target's defaults. Flag errors go
// to stderr through the flag set; flag.ErrHelp is returned as is.
func Parse[R any](t Target[R], args []string, stderr io.Writer) (*Config, error) {
	c := &Config{}
	fs := flag.NewFlagSet(t.Prog, flag.ContinueOnError)
	fs.SetOutput(stderr)
	c.O = sim.Defaults()
	resolve := sim.Register(fs, &c.O)
	for _, d := range t.Defaults {
		f := fs.Lookup(d[0])
		if err := f.Value.Set(d[1]); err != nil {
			return nil, fmt.Errorf("default -%s %s: %w", d[0], d[1], err)
		}
		f.DefValue = f.Value.String() // -h shows the value a run uses, not sim.Defaults()'s
	}
	fs.StringVar(&c.WasmPath, "wasm", t.DefaultWASM, "guest module")
	fs.StringVar(&c.Seeds, "seeds", "1:1", "seed range a:b")
	fs.IntVar(&c.Jobs, "j", 1, "parallel runs")
	fs.StringVar(&c.Out, "out", "", "directory for failing seeds' traces and plans")
	fs.StringVar(&c.Hashes, "hashes", "", "sweep: write 'seed trace_sha256 verdict classes' lines (sorted by seed) here")
	if t.Cache {
		fs.StringVar(&c.Cache, "cache", "", "wazero compilation cache dir")
	}
	fs.DurationVar(&c.Timeout, "timeout", t.Timeout, t.TimeoutHelp)
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	if err := resolve(); err != nil {
		return nil, err
	}
	r, err := shard.ParseSeedRange(c.Seeds)
	if err != nil || r.Last < r.First {
		return nil, fmt.Errorf("bad -seeds %q (want a:b with a <= b)", c.Seeds)
	}
	c.Range = r
	return c, nil
}

// Run runs, checks and judges one seed: the one place a seed runs. A target
// with RunSeed has it run the seed; otherwise scenario.Run does, with the
// seed's own wall-clock limit, and t.Check judges the trace. On a run error
// it returns the result with Verdict Errored and Err set, and the error.
func Run[R any](t Target[R], c *Config, g scenario.Guest, s uint64, reg knownbug.Registry) (SeedResult[R], error) {
	r := SeedResult[R]{Seed: s}
	o := c.O
	var out *scenario.Outcome
	var rep *R
	var err error
	if t.RunSeed != nil {
		out, rep, err = t.RunSeed(c.Wasm, s, c.O, c.Timeout)
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), c.Timeout)
		defer cancel()
		o.Ctx = ctx
		out, err = scenario.Run(c.Wasm, s, o)
		if err == nil {
			rep, err = t.Check(out.Result.Trace, s, out.Options)
		}
	}
	if err != nil {
		r.Verdict, r.Err = Errored, err
		return r, err
	}
	r.Rep = rep
	r.SHA, r.Virt, r.End, r.Trace, r.Options = out.Result.TraceHash, out.Result.VirtEnd, out.Result.VirtEnd, out.Result.Trace, out.Options
	r.Verdict = t.Verdict(r.Rep)
	if p, err := scenario.PlanFor(s, o, g); err == nil {
		p.Target = t.Name
		r.Plan = p
		ks := map[string]bool{}
		for _, f := range p.Faults {
			ks[f.Kind] = true
		}
		for k := range ks {
			r.Kinds = append(r.Kinds, k)
		}
		sort.Strings(r.Kinds)
	}
	r.Faults = strings.Join(r.Kinds, ",")
	Judge(t, reg, &r)
	return r, nil
}

// Judge turns a violating seed known when the registry explains every
// violation (knownbug.Judge), and known-warn when the target's Known.Warn
// holds too. Without t.Known, or for any other verdict, r is unchanged.
func Judge[R any](t Target[R], reg knownbug.Registry, r *SeedResult[R]) {
	if t.Known == nil || r.Verdict != Violating {
		return
	}
	ids, ok := knownbug.Judge(reg, t.Name, t.Known.Run(r.Rep, r.Plan, r.Options))
	if !ok {
		return
	}
	r.Verdict, r.Known = Known, ids
	if t.Known.Warn != nil && t.Known.Warn(r.Rep) {
		r.Verdict = KnownWarn
	}
}

// FirstFault is the virtual time of the run's first fault: the earliest event
// of the plan, -1 for a run without faults, and 0 ("from the start": no
// PreFault row matches, so the seed stays violating) whenever the plan cannot
// vouch for it: no plan, faults asked for but none planned, or a fault source
// the plan does not list (per-op disk errors, lost fsyncs, drops, torn
// writes, disk picks).
func FirstFault(plan *host.Plan, o sim.RaftOptions) time.Duration {
	if plan == nil || o.EIO > 0 || o.ENOSPC > 0 || o.LostFsync > 0 || o.Drop > 0 || o.Torn || o.TornProfile != 0 || len(o.Picks) > 0 {
		return 0
	}
	if len(plan.Faults) == 0 {
		if o.Faults > 0 {
			return 0
		}
		return -1
	}
	first := time.Duration(plan.Faults[0].At)
	for _, f := range plan.Faults[1:] {
		first = min(first, time.Duration(f.At))
	}
	return first
}

// ExitCode is the sweep's exit status for the seeds' verdict counts: 0 when
// every verdict with a count above 0 is Clean or Known (known seeds do not
// fail the sweep), else 1. An allowlist, so it fails closed: a seed that
// violates, is inconclusive, errored or known-warn (a knownbug row explains
// violations, never a warning) fails the sweep, and so does a verdict
// outside the constants (record files it as an error).
func ExitCode(verdicts map[string]int) int {
	for v, n := range verdicts {
		if n > 0 && v != Clean && v != Known {
			return 1
		}
	}
	return 0
}

// OutSub is the -out sub-directory of a non-clean seed's verdict.
func OutSub(v string) string {
	if v == Known || v == KnownWarn {
		return "known"
	}
	return "fail"
}

// classLines are `"class" xN [seeds]` lines (the first 10 seeds), sorted.
func classLines(m map[string][]uint64) []string {
	var cl []string
	for c, ss := range m {
		ss = append([]uint64(nil), ss...)
		slices.Sort(ss) // workers finish in any order
		if len(ss) > 10 {
			cl = append(cl, fmt.Sprintf("%q x%d (first %v)", c, len(ss), ss[:10]))
		} else {
			cl = append(cl, fmt.Sprintf("%q x%d %v", c, len(ss), ss))
		}
	}
	sort.Strings(cl)
	return cl
}

// Tally sums a sweep's seeds for its closing lines and -hashes rows. Not
// safe for concurrent use: Main calls Add under its print lock.
type Tally[R any] struct {
	t        Target[R]           // the target whose Classes/WarnClasses are tallied
	start    time.Time           // NewTally's time: wall= is measured from it
	verdicts map[string]int      // verdict -> seeds
	kinds    map[string]int      // fault kind -> seeds that drew it
	hard     map[string][]uint64 // violation class -> violating seeds
	warns    map[string][]uint64 // warning class -> inconclusive and known-warn seeds
	known    map[string][]uint64 // knownbug row ID -> known and known-warn seeds
	rows     []shard.HashRow     // -hashes: every seed's row, whatever its verdict
	results  []SeedResult[R]     // the seeds without Err, Trace cleared, Rep kept as the target left it; kept only for TotalSuffix
}

// NewTally starts a tally; the wall clock of TOTAL starts here.
func NewTally[R any](t Target[R]) *Tally[R] {
	return &Tally[R]{t: t, start: time.Now(), verdicts: map[string]int{}, kinds: map[string]int{},
		hard: map[string][]uint64{}, warns: map[string][]uint64{}, known: map[string][]uint64{}}
}

// Add counts one seed.
func (y *Tally[R]) Add(r SeedResult[R]) {
	if r.Err != nil {
		y.verdicts[Errored]++
		y.rows = append(y.rows, shard.HashRow{Seed: r.Seed, Verdict: Errored})
		return
	}
	if y.t.TotalSuffix != nil {
		k := r
		k.Trace = nil
		y.results = append(y.results, k)
	}
	y.verdicts[r.Verdict]++
	y.rows = append(y.rows, shard.HashRow{Seed: r.Seed, SHA: r.SHA, Verdict: shard.RowVerdict(r.Verdict), Classes: y.t.Classes(r.Rep)})
	for _, k := range r.Kinds {
		y.kinds[k]++
	}
	// Known and known-warn both list their rows; a known-warn seed's warnings
	// also stand (the WCLASS map, like an inconclusive seed's).
	switch {
	case r.Verdict == Known || r.Verdict == KnownWarn:
		for _, id := range r.Known {
			y.known[id] = append(y.known[id], r.Seed)
		}
	case r.Verdict == Violating:
		for _, cl := range y.t.Classes(r.Rep) {
			y.hard[cl] = append(y.hard[cl], r.Seed)
		}
	}
	if r.Verdict == Inconclusive || r.Verdict == KnownWarn {
		for _, cl := range y.t.WarnClasses(r.Rep) {
			y.warns[cl] = append(y.warns[cl], r.Seed)
		}
	}
}

// Report writes the closing lines: TOTAL (with " known=N", N the known and
// known-warn seeds, when the target has Known; then TotalSuffix), one KNOWN
// line per row, then CLASS and WCLASS lines (WCLASS also for a known-warn
// seed: its warnings stand beside the rows that explain its violations).
func (y *Tally[R]) Report(w io.Writer, c *Config) {
	opts := sim.Args(c.O)
	if c.OptArgs != nil {
		opts = c.OptArgs
	}
	fmt.Fprintf(w, "TOTAL seeds=%d:%d %v kinds=%v wall=%v (j=%d) options=%v",
		c.Range.First, c.Range.Last, y.verdicts, y.kinds, time.Since(y.start).Round(time.Second), c.Jobs, opts)
	if y.t.Known != nil {
		fmt.Fprintf(w, " known=%d", y.verdicts[Known]+y.verdicts[KnownWarn])
	}
	if y.t.TotalSuffix != nil {
		io.WriteString(w, y.t.TotalSuffix(y.results))
	}
	io.WriteString(w, "\n")
	for _, cl := range classLines(y.known) {
		fmt.Fprintln(w, "KNOWN "+cl)
	}
	for _, cl := range classLines(y.hard) {
		fmt.Fprintln(w, "CLASS", cl)
	}
	for _, cl := range classLines(y.warns) {
		fmt.Fprintln(w, "WCLASS", cl)
	}
}

// writeSeed writes a non-clean seed's trace (with its replay header) and
// fault plan to <c.Out>/<OutSub>/<seed>/{trace.txt,faults.json}. The header
// names the target t (its registry-side name, Target.Name), so a reader
// (mangosim replay) can tell whose trace it is instead of judging it with the
// default target's checker.
func writeSeed[R any](t Target[R], c *Config, r SeedResult[R]) error {
	d := filepath.Join(c.Out, OutSub(r.Verdict), fmt.Sprint(r.Seed))
	if err := os.MkdirAll(d, 0o755); err != nil {
		return err
	}
	args := append([]string{"-seed", fmt.Sprint(r.Seed)}, sim.Args(r.Options)...)
	h := host.NewHeader(c.Wasm, r.Seed, args, r.Options.Model())
	h.Target = t.Name
	if err := os.WriteFile(filepath.Join(d, "trace.txt"), h.Marshal(r.Trace), 0o644); err != nil {
		return err
	}
	if r.Plan != nil {
		return os.WriteFile(filepath.Join(d, "faults.json"), r.Plan.Marshal(), 0o644)
	}
	return nil
}

// guardOps sets r.Ops from Target.Ops and turns a clean or inconclusive seed
// whose count is 0 (or negative: fails closed) Errored: no workload ran, so the run decided nothing (the
// empty-workload guard the scripts read from the log before refactor step 15
// PR-3). A violation still wins. Without Ops, or for a run error, r is unchanged.
func guardOps[R any](t Target[R], r *SeedResult[R]) {
	if t.Ops == nil || r.Err != nil {
		return
	}
	r.Ops = t.Ops(r.Rep)
	if r.Ops <= 0 && (r.Verdict == Clean || r.Verdict == Inconclusive) {
		r.Verdict = Errored
	}
}

// record is seed r's summary.jsonl line, built only from what Main owns: the
// verdict, the target's Classes, WarnClasses and Ops, the plan's kinds, the
// known rows and t.Name. Violations is the number of distinct hard classes,
// at least 1 for a violating, known or known-warn seed (the driver never sees
// the checker's lines). Inconclusive is the warning classes of an
// inconclusive or known-warn seed, the verdict itself when the target names
// none. An Errored verdict without a run error is a "vacuous: ..." error. An
// unknown verdict is an error too (fails closed: never ok).
func record[R any](t Target[R], r SeedResult[R]) shard.Record {
	rec := shard.Record{Seed: r.Seed, Target: t.Name}
	if r.Err != nil {
		rec.Error = r.Err.Error()
		return rec
	}
	rec.TraceSHA256, rec.VirtEnd, rec.Faults, rec.ClientOps, rec.Known = r.SHA, r.Virt.String(), r.Kinds, r.Ops, r.Known
	warns := func() []string {
		if w := t.WarnClasses(r.Rep); len(w) > 0 {
			return w
		}
		return []string{r.Verdict}
	}
	switch r.Verdict {
	case Clean:
		rec.OK = true
	case Inconclusive:
		rec.Inconclusive = warns()
	case Violating, Known, KnownWarn:
		rec.Classes = slices.Compact(slices.Sorted(slices.Values(t.Classes(r.Rep))))
		rec.Violations = max(len(rec.Classes), 1)
		if r.Verdict == KnownWarn {
			rec.Inconclusive = warns()
		}
	case Errored:
		rec.Error = fmt.Sprintf("vacuous: %s judged the run errored (client_ops=%d)", t.Name, r.Ops)
	default:
		rec.Error = fmt.Sprintf("unknown verdict %q", r.Verdict)
	}
	return rec
}

// Main runs the sweep the command line asks for and returns the exit status:
// 0 every seed clean or known; 1 a seed violating, inconclusive or errored
// (the sweep ran and printed TOTAL); 2 a usage, setup or write error.
func Main[R any](t Target[R], args []string, stdout, stderr io.Writer) int {
	return mainWith(t, args, stdout, stderr, knownbug.Load)
}

// mainWith is Main with the registry loader passed in (tests: a synthetic
// registry).
func mainWith[R any](t Target[R], args []string, stdout, stderr io.Writer, load func() (knownbug.Registry, error)) int {
	fail := func(err error) int {
		fmt.Fprintln(stderr, t.Prog+":", err)
		return 2
	}
	if err := Validate(t); err != nil {
		return fail(err)
	}
	var h Hook[R]
	var c *Config
	var err error
	if t.Extra != nil {
		h = *t.Extra
		c, err = h.Parse(args, stderr)
	} else {
		c, err = Parse(t, args, stderr)
	}
	if err == flag.ErrHelp {
		return 0
	}
	if err != nil {
		return fail(err)
	}
	if c.Wasm, err = os.ReadFile(c.WasmPath); err != nil {
		return fail(err)
	}
	var g scenario.Guest
	if h.Setup != nil {
		if err := h.Setup(c); err != nil {
			return fail(err)
		}
	} else {
		g = scenario.GuestOf(c.Wasm)
		// One in-memory compile for every seed, as `mangosim sweep` does (compilerFor):
		// without it each seed compiles the guest again. Traces do not depend on it.
		cc, err := host.NewCompiler(c.Cache) // -cache: the dir is the wazero cache ("" = in-memory)
		if err != nil {
			return fail(err)
		}
		c.O.Compiler = cc
		if err := host.Warm(c.Wasm, c.O.Fast, cc); err != nil {
			return fail(err)
		}
	}
	var reg knownbug.Registry
	if t.Known != nil {
		if reg, err = load(); err != nil { // once, before the pool (R6)
			return fail(err)
		}
	}
	run := func(s uint64) (SeedResult[R], error) { return Run(t, c, g, s, reg) }
	if h.Run != nil {
		run = func(s uint64) (SeedResult[R], error) { return h.Run(t, c, s, reg) }
	}
	var recs *os.File // -out: <Out>/summary.jsonl, one shard.Record line per seed
	if c.Out != "" {
		if err := os.MkdirAll(c.Out, 0o755); err != nil {
			return fail(err)
		}
		if recs, err = os.Create(filepath.Join(c.Out, "summary.jsonl")); err != nil {
			return fail(err)
		}
		defer recs.Close()
	}
	var mu sync.Mutex
	var writeErr error // the first -out write error; stops the sweep
	y := NewTally(t)
	shard.ForEachSeed(c.Jobs, c.Range, func(s uint64) bool {
		r, err := run(s)
		guardOps(t, &r)
		mu.Lock()
		y.Add(r)
		if err != nil {
			fmt.Fprintf(stdout, "seed=%d ERROR %s\n", s, strings.ReplaceAll(err.Error(), "\n", " "))
		} else {
			io.WriteString(stdout, t.Lines(r))
		}
		if recs != nil {
			b, _ := json.Marshal(record(t, r)) // a Record always marshals
			if _, werr := recs.Write(append(b, '\n')); werr != nil {
				if writeErr == nil {
					writeErr = werr
				}
				mu.Unlock()
				return false
			}
		}
		mu.Unlock()
		if err != nil {
			return true
		}
		if h.Write != nil {
			if err := h.Write(c, r); err != nil {
				mu.Lock()
				if writeErr == nil {
					writeErr = err
				}
				mu.Unlock()
				return false
			}
			return true
		}
		if c.Out != "" && r.Verdict != Clean {
			if err := writeSeed(t, c, r); err != nil {
				mu.Lock()
				if writeErr == nil {
					writeErr = err
				}
				mu.Unlock()
				return false
			}
		}
		return true
	})
	if writeErr != nil {
		return fail(writeErr)
	}
	if recs != nil {
		// summary.jsonl is an unbuffered *os.File (no bufio.Writer), so a lost write already fails at
		// Write above (writeErr); this Close check is a second line of defence, not the first report.
		if err := recs.Close(); err != nil {
			return fail(err)
		}
	}
	y.Report(stdout, c)
	if c.Hashes != "" {
		if err := os.WriteFile(c.Hashes, []byte(shard.HashRows(y.rows)), 0o644); err != nil {
			return fail(err)
		}
	}
	if h.Exit != nil {
		return h.Exit(c, y.verdicts)
	}
	return ExitCode(y.verdicts)
}
