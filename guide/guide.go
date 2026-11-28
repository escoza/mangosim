// Package guide is coverage-guided search over fault plans.
//
// A random sweep runs seed after seed. Guided search runs a few seeds, keeps
// every run that reached a coverage key no earlier run reached (the corpus),
// and spends the rest of its budget on mutants of corpus plans: faults moved
// in time, lengthened or shortened, moved to another node, swapped for a
// fault of another seed's draw, added, dropped, or the plan re-seeded. It is
// a cheap coverage-guided fuzzer over D2 plans, which every target already
// runs and replays.
//
// Every choice is recorded with its concrete values (a fresh seed, or a parent
// run and the exact mutation ops), so a run's plan is rebuilt from the log
// without the search's random generator (Rebuild), and Replay re-runs any run
// and compares its trace hash. The search itself is deterministic too: runs go
// in batches of a fixed size, a batch's choices are drawn from the corpus as it
// was when the batch began, and results are merged in choice order, so the log
// is the same for any number of workers. Resume continues a log (a chunked or
// interrupted search) by re-drawing its choices against its recorded results.
package guide

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"

	"go.escoza.com/mangosim/coverage"
	"go.escoza.com/mangosim/host"
)

// Modes.
const (
	ModeGuided = "guided"
	ModeRandom = "random" // fresh seeds only: a plain sweep through the same driver
)

// Choice kinds.
const (
	Fresh  = "fresh"  // the seed's own plan (what a sweep runs)
	Mutate = "mutate" // Parent's plan with Ops applied
)

// Op is one mutation, with every value concrete (no randomness on rebuild).
type Op struct {
	Op         string   `json:"op"`                    // OpShift ... OpReseed
	Fault      int      `json:"fault"`                 // index into the plan's faults (sorted by time)
	At         host.Dur `json:"at,omitempty"`          // OpShift: new time
	Dur        host.Dur `json:"dur,omitempty"`         // OpDur: new duration
	Node       int      `json:"node,omitempty"`        // OpRetarget: new node
	Donor      uint64   `json:"donor,omitempty"`       // OpSplice, OpAdd: the seed whose plan gives the fault
	DonorFault int      `json:"donor_fault,omitempty"` // OpSplice, OpAdd: index into the donor plan's faults
	Seed       uint64   `json:"seed,omitempty"`        // OpReseed: new plan seed
}

// Mutation ops.
const (
	OpShift    = "shift"    // move the fault to At
	OpDur      = "dur"      // set the fault's duration
	OpRetarget = "retarget" // move a one-node fault to Node
	OpSplice   = "splice"   // replace the fault with the donor's
	OpAdd      = "add"      // append the donor's fault
	OpDrop     = "drop"     // remove the fault
	OpReseed   = "reseed"   // run the plan under another seed (scheduling, network)
)

// Choice is what one run ran.
type Choice struct {
	Kind   string `json:"kind"`             // Fresh or Mutate
	Seed   uint64 `json:"seed,omitempty"`   // Fresh: the seed
	Parent int    `json:"parent,omitempty"` // Mutate: index of the parent run
	Ops    []Op   `json:"ops,omitempty"`    // Mutate: applied in order
}

// Record is one line of the search log.
type Record struct {
	I int `json:"i"` // run index, from 0
	Choice
	TraceSHA256 string          `json:"trace_sha256"`       // sha256 of the run's trace body
	Bad         bool            `json:"bad,omitempty"`      // a violation (or an inconclusive check)
	Classes     []string        `json:"classes,omitempty"`  // violation classes (checker.Class)
	Counts      coverage.Counts `json:"counts"`             // this run's coverage
	NewKeys     []string        `json:"new_keys,omitempty"` // keys no earlier run reached
	Total       int             `json:"total"`              // distinct keys after this run
	CPU         float64         `json:"cpu_s"`              // process CPU seconds when its batch ended
}

// Result is what a target reports for one run.
type Result struct {
	TraceSHA256 string       // sha256 of the trace body (run identity)
	Cover       coverage.Set // the run's coverage keys
	Bad         bool         // a violation, or a check that could not decide
	Classes     []string     // violation classes (checker.Class); nil = none
}

// Target runs plans. Run must be safe to call from several goroutines.
type Target interface {
	Servers() int
	// Plan is seed's own plan (the faults a sweep of seed runs).
	Plan(seed uint64) (*host.Plan, error)
	// Run runs a plan (under p.Seed).
	Run(p *host.Plan) (*Result, error)
}

// Config is a search.
type Config struct {
	Mode  string // ModeGuided or ModeRandom
	Seed  uint64 // the search's own random generator
	First uint64 // first fresh seed; fresh seeds go First, First+1, ...
	Runs  int    // stop after this many runs (0: no limit; then CPU must be set)
	// CPU stops the search at the first batch boundary where the process has
	// used this much CPU (user+system) since the search began; 0: no limit.
	// The cost measure of an equal-cost comparison.
	CPU   time.Duration
	Batch int // runs per batch (fixed, so the log does not depend on Jobs); 0 = 24
	Jobs  int // parallel runs; < 1 = 1
	// Warmup is the number of fresh runs before the first mutant; 0 = Batch.
	Warmup int
	// PFresh is the share of fresh seeds among a guided batch's choices
	// after warmup, in percent; 0 = 20.
	PFresh int
	// From and To bound the times OpShift draws; zero = 2s..13s (the raft
	// scenario's fault window).
	From, To time.Duration
	// MaxFaults caps OpAdd; 0 = 10.
	MaxFaults int
	// Clock returns the process CPU time so far; nil = the real process CPU
	// (user+system). Tests inject a fake one.
	Clock func() time.Duration
}

func (c *Config) defaults() {
	if c.Batch <= 0 {
		c.Batch = 24
	}
	if c.Jobs < 1 {
		c.Jobs = 1
	}
	if c.Warmup <= 0 {
		c.Warmup = c.Batch
	}
	if c.PFresh <= 0 {
		c.PFresh = 20
	}
	if c.To <= c.From {
		c.From, c.To = 2*time.Second, 13*time.Second
	}
	if c.MaxFaults <= 0 {
		c.MaxFaults = 10
	}
	if c.Mode == "" {
		c.Mode = ModeGuided
	}
	if c.Clock == nil {
		c.Clock = processCPU
	}
}

// state is the search between batches.
type state struct {
	cfg    Config                // the search's config, defaults applied
	t      Target                // the system the plans run on
	rng    *rand.Rand            // the search's own choices
	next   uint64                // next fresh seed
	plans  []*host.Plan          // plan of every run so far
	corpus []int                 // runs that added keys, in order
	cover  coverage.Set          // union so far
	donors map[uint64]*host.Plan // donor seed -> its plan (memoized Target.Plan)
}

func newState(t Target, cfg Config) *state {
	cfg.defaults()
	return &state{cfg: cfg, t: t, rng: rand.New(rand.NewPCG(cfg.Seed, 0x9e3779b97f4a7c15)), next: cfg.First,
		cover: coverage.Set{}, donors: map[uint64]*host.Plan{}}
}

// Search runs a search and calls emit with each record and its run's plan,
// in order, once its batch is done (emit may write a log; an error from it
// stops the search). prior are the records of an earlier search with the
// same Config (resume): their choices are re-drawn and checked, their
// results are taken as recorded (and emitted again, so the new log is
// whole), and the search continues after them. A torn last batch of prior
// is dropped and re-run. It returns every record.
func Search(ctx context.Context, t Target, cfg Config, prior []Record, emit func(Record, *host.Plan) error) ([]Record, error) {
	s := newState(t, cfg)
	cfg = s.cfg
	if cfg.Mode != ModeGuided && cfg.Mode != ModeRandom {
		return nil, fmt.Errorf("guide: unknown mode %q", cfg.Mode)
	}
	if cfg.Runs <= 0 && cfg.CPU <= 0 {
		return nil, errors.New("guide: no budget (set Runs or CPU)")
	}
	if len(prior)%cfg.Batch != 0 && (cfg.Runs == 0 || len(prior) < cfg.Runs) {
		prior = prior[:len(prior)-len(prior)%cfg.Batch] // a torn last batch is re-run
	}
	var recs []Record
	cpu0 := cfg.Clock()
	if len(prior) > 0 {
		cpu0 -= time.Duration(prior[len(prior)-1].CPU * float64(time.Second))
	}
	for cfg.Runs <= 0 || len(recs) < cfg.Runs {
		if err := ctx.Err(); err != nil {
			return recs, err
		}
		if len(recs) >= len(prior) && cfg.CPU > 0 && cfg.Clock()-cpu0 >= cfg.CPU {
			break
		}
		n := cfg.Batch
		if cfg.Runs > 0 {
			n = min(n, cfg.Runs-len(recs))
		}
		chs, plans, err := s.draw(n)
		if err != nil {
			return recs, err
		}
		var res []*Result
		if len(recs)+n <= len(prior) {
			for i := range chs {
				p := prior[len(recs)+i]
				if !sameChoice(p.Choice, chs[i]) {
					return recs, fmt.Errorf("guide: resume: run %d: the log chose %+v, the search draws %+v (different options or a different build?)", p.I, p.Choice, chs[i])
				}
				res = append(res, nil)
			}
		} else {
			res, err = runAll(ctx, t, plans, cfg.Jobs)
			if err != nil {
				return recs, err
			}
		}
		cpu := (cfg.Clock() - cpu0).Seconds()
		for i, ch := range chs {
			var r Record
			if res[i] == nil {
				r = prior[len(recs)]
				s.cover.AddKeys(r.NewKeys)
			} else {
				r = Record{I: len(recs), Choice: ch, TraceSHA256: res[i].TraceSHA256, Bad: res[i].Bad, Classes: res[i].Classes,
					Counts: res[i].Cover.Counts(), CPU: cpu}
				r.NewKeys = s.cover.Add(res[i].Cover)
				r.Total = len(s.cover)
			}
			s.plans = append(s.plans, plans[i])
			if len(r.NewKeys) > 0 {
				s.corpus = append(s.corpus, r.I)
			}
			recs = append(recs, r)
			if emit != nil {
				if err := emit(r, plans[i]); err != nil {
					return recs, err
				}
			}
		}
	}
	return recs, nil
}

func sameChoice(a, b Choice) bool {
	if a.Kind != b.Kind || a.Seed != b.Seed || a.Parent != b.Parent || len(a.Ops) != len(b.Ops) {
		return false
	}
	for i := range a.Ops {
		if a.Ops[i] != b.Ops[i] {
			return false
		}
	}
	return true
}

// runAll runs plans on jobs workers; results in plan order.
func runAll(ctx context.Context, t Target, plans []*host.Plan, jobs int) ([]*Result, error) {
	res := make([]*Result, len(plans))
	errs := make([]error, len(plans))
	var wg sync.WaitGroup
	ch := make(chan int)
	for w := 0; w < min(jobs, len(plans)); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range ch {
				res[i], errs[i] = t.Run(plans[i].Clone())
			}
		}()
	}
	for i := range plans {
		if ctx.Err() != nil {
			break
		}
		ch <- i
	}
	close(ch)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for i, err := range errs {
		if err != nil {
			return nil, fmt.Errorf("guide: run of plan %d (seed %d): %w", i, plans[i].Seed, err)
		}
	}
	return res, nil
}

// draw draws a batch's choices against the current corpus and builds their plans.
func (s *state) draw(n int) ([]Choice, []*host.Plan, error) {
	chs := make([]Choice, n)
	plans := make([]*host.Plan, n)
	for i := range chs {
		idx := len(s.plans) + i
		var ch Choice
		if s.cfg.Mode == ModeRandom || idx < s.cfg.Warmup || len(s.corpus) == 0 || s.rng.IntN(100) < s.cfg.PFresh {
			ch = Choice{Kind: Fresh, Seed: s.next}
			s.next++
		} else {
			parent := s.pickParent()
			ops, err := s.drawOps(s.plans[parent])
			if err != nil {
				return nil, nil, err
			}
			ch = Choice{Kind: Mutate, Parent: parent, Ops: ops}
		}
		p, err := s.build(ch)
		if err != nil {
			return nil, nil, err
		}
		chs[i], plans[i] = ch, p
	}
	return chs, plans, nil
}

// pickParent picks a corpus run: half the time among the newest 16 entries
// (where the search is making progress), else uniformly.
func (s *state) pickParent() int {
	c := s.corpus
	if len(c) > 16 && s.rng.IntN(2) == 0 {
		c = c[len(c)-16:]
	}
	return c[s.rng.IntN(len(c))]
}

func (s *state) donor(seed uint64) (*host.Plan, error) {
	if p, ok := s.donors[seed]; ok {
		return p, nil
	}
	p, err := s.t.Plan(seed)
	if err != nil {
		return nil, err
	}
	s.donors[seed] = p
	return p, nil
}

// mutable reports whether a fault is a timed fault the ops may edit: a
// fault-kind row (host.IsTimed), not a per-op fault or a disk pick (those
// fire at an op index, not a time).
func mutable(e host.FaultEvent) bool { return host.IsTimed(e.Kind) }

// drawOps draws 1 to 3 ops that apply to p, in order.
func (s *state) drawOps(p *host.Plan) ([]Op, error) {
	q := p.Clone()
	k := 1 + s.rng.IntN(3)
	var ops []Op
	for tries := 0; len(ops) < k && tries < 20; tries++ {
		var faults []int
		for i, e := range q.Faults {
			if mutable(e) {
				faults = append(faults, i)
			}
		}
		op := Op{}
		f := -1
		if len(faults) > 0 {
			f = faults[s.rng.IntN(len(faults))]
		}
		switch w := s.rng.IntN(12); {
		case w < 3: // shift
			if f < 0 {
				continue
			}
			op = Op{Op: OpShift, Fault: f, At: host.Dur(s.cfg.From + time.Duration(s.rng.Int64N(int64(s.cfg.To-s.cfg.From))))}
		case w < 5: // dur: x1/4 .. x4
			if f < 0 || q.Faults[f].Dur <= 0 {
				continue
			}
			d := q.Faults[f].Dur.D() << s.rng.IntN(5) >> 2
			op = Op{Op: OpDur, Fault: f, Dur: host.Dur(max(d, time.Millisecond))}
		case w < 7: // retarget
			if f < 0 || len(q.Faults[f].Nodes) != 1 || s.t.Servers() < 2 || q.Faults[f].Kind == host.FPowerLossAll {
				continue
			}
			op = Op{Op: OpRetarget, Fault: f, Node: (q.Faults[f].Nodes[0] + 1 + s.rng.IntN(s.t.Servers()-1)) % s.t.Servers()}
		case w < 10: // splice or add
			donor := s.rng.Uint64N(1 << 32)
			dp, err := s.donor(donor)
			if err != nil {
				return nil, err
			}
			var df []int
			for i, e := range dp.Faults {
				if mutable(e) {
					df = append(df, i)
				}
			}
			if len(df) == 0 {
				continue
			}
			d := df[s.rng.IntN(len(df))]
			if w < 9 && f >= 0 {
				op = Op{Op: OpSplice, Fault: f, Donor: donor, DonorFault: d}
			} else if len(q.Faults) < s.cfg.MaxFaults {
				op = Op{Op: OpAdd, Donor: donor, DonorFault: d}
			} else {
				continue
			}
		case w < 11: // drop
			if f < 0 || len(faults) < 2 {
				continue
			}
			op = Op{Op: OpDrop, Fault: f}
		default:
			op = Op{Op: OpReseed, Seed: s.rng.Uint64N(1 << 32)}
		}
		if err := s.apply(q, op); err != nil {
			return nil, err
		}
		ops = append(ops, op)
	}
	return ops, nil
}

// build makes a choice's plan from the plans run so far.
func (s *state) build(ch Choice) (*host.Plan, error) {
	switch ch.Kind {
	case Fresh:
		p, err := s.t.Plan(ch.Seed)
		if err != nil {
			return nil, err
		}
		return p.Clone(), nil
	case Mutate:
		if ch.Parent < 0 || ch.Parent >= len(s.plans) {
			return nil, fmt.Errorf("guide: parent %d is not an earlier run", ch.Parent)
		}
		q := s.plans[ch.Parent].Clone()
		for _, op := range ch.Ops {
			if err := s.apply(q, op); err != nil {
				return nil, err
			}
		}
		q.Derived = true
		q.Note = fmt.Sprintf("guide: mutant of run %d", ch.Parent)
		return q, nil
	}
	return nil, fmt.Errorf("guide: unknown choice kind %q", ch.Kind)
}

// apply applies op to q in place; q stays sorted by time, ids renumbered.
func (s *state) apply(q *host.Plan, op Op) error {
	bad := func() error {
		return fmt.Errorf("guide: op %+v does not apply to a plan with %d faults", op, len(q.Faults))
	}
	in := op.Fault >= 0 && op.Fault < len(q.Faults)
	switch op.Op {
	case OpShift:
		if !in {
			return bad()
		}
		q.Faults[op.Fault].At = op.At
	case OpDur:
		if !in {
			return bad()
		}
		q.Faults[op.Fault].Dur = op.Dur
	case OpRetarget:
		if !in || len(q.Faults[op.Fault].Nodes) != 1 {
			return bad()
		}
		q.Faults[op.Fault].Nodes = []int{op.Node}
	case OpSplice, OpAdd:
		dp, err := s.donor(op.Donor)
		if err != nil {
			return err
		}
		if op.DonorFault < 0 || op.DonorFault >= len(dp.Faults) {
			return bad()
		}
		e := dp.Clone().Faults[op.DonorFault]
		if op.Op == OpAdd {
			e.ID = len(q.Faults)
			q.Faults = append(q.Faults, e)
		} else {
			if !in {
				return bad()
			}
			e.ID = q.Faults[op.Fault].ID
			q.Faults[op.Fault] = e
		}
	case OpDrop:
		if !in {
			return bad()
		}
		q.Faults = append(q.Faults[:op.Fault], q.Faults[op.Fault+1:]...)
	case OpReseed:
		q.Seed = op.Seed
	default:
		return fmt.Errorf("guide: unknown op %q", op.Op)
	}
	q.Sort()
	for i := range q.Faults {
		q.Faults[i].ID = i
	}
	return q.Validate(s.t.Servers())
}

// Rebuild returns the plan of every recorded run from the choices alone (no
// random generator): fresh runs from their seeds, mutants from their
// parents' plans and their ops.
func Rebuild(t Target, recs []Record) ([]*host.Plan, error) {
	s := newState(t, Config{})
	for i, r := range recs {
		if r.I != i {
			return nil, fmt.Errorf("guide: record %d has index %d", i, r.I)
		}
		p, err := s.build(r.Choice)
		if err != nil {
			return nil, fmt.Errorf("guide: run %d: %w", i, err)
		}
		s.plans = append(s.plans, p)
	}
	return s.plans, nil
}

// Mismatch is a replayed run whose trace differs from the log.
type Mismatch struct {
	I    int    // run index
	Want string // the log's trace hash
	Got  string // the replay's trace hash
}

// Replay rebuilds the plans of recs and re-runs the runs in only (every run
// if only is nil), comparing each trace hash with the log's.
func Replay(ctx context.Context, t Target, recs []Record, only []int, jobs int) ([]Mismatch, error) {
	plans, err := Rebuild(t, recs)
	if err != nil {
		return nil, err
	}
	if only == nil {
		for i := range recs {
			only = append(only, i)
		}
	}
	var sel []*host.Plan
	for _, i := range only {
		if i < 0 || i >= len(plans) {
			return nil, fmt.Errorf("guide: no run %d in the log", i)
		}
		sel = append(sel, plans[i])
	}
	res, err := runAll(ctx, t, sel, jobs)
	if err != nil {
		return nil, err
	}
	var ms []Mismatch
	for k, i := range only {
		if res[k].TraceSHA256 != recs[i].TraceSHA256 {
			ms = append(ms, Mismatch{i, recs[i].TraceSHA256, res[k].TraceSHA256})
		}
	}
	return ms, nil
}
