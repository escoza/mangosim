// Package shrink minimises a failing fault plan (Q1): un-randomising the
// run's configuration knobs toward their defaults (Q6), delta debugging over
// the plan's faults, then shorter fault windows, then a smaller client
// workload, re-running after each step. A step is kept only if the run still
// shows the SAME violation class as the original failure; a run that fails
// some other way is a rejected step, not progress.
package shrink

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
)

// Workload is the client workload knobs the shrinker may reduce. Zero means
// the guest's default.
type Workload struct {
	Clients    int           // concurrent clients
	ClientStop time.Duration // when clients stop issuing
}

// Knob is one configuration flag of the run that differs from its default
// (Q6: a swarm run draws several). Value is the candidate's value, Default
// the value un-randomising resets it to; both are flag spellings, "" when
// the flag is absent. The shrinker only ever sets Value to Default; the
// Test maps a knob at its default to the default option.
type Knob struct {
	Flag    string // flag name, e.g. "-servers"
	Value   string // candidate's flag spelling; "" = flag absent
	Default string // spelling that un-randomising resets Value to; "" = flag absent
	// Draw marks a knob that shapes the seeded fault draw (the plan's
	// generator: -servers, -mix, -faults). Resetting it changes the run's
	// random streams, so it is tried last, only once the plan has no
	// faults left or is already derived, and an accepted reset makes the
	// plan derived (Result.Derived).
	Draw bool
}

// AtDefault reports whether k is at its default.
func (k Knob) AtDefault() bool { return k.Value == k.Default }

// Candidate is one thing to run: a plan, a workload and the knobs.
type Candidate struct {
	Plan     *host.Plan // fault plan to run; Shrink never modifies the caller's plan
	Workload Workload   // client workload of the run
	Knobs    []Knob     // in un-randomise order; nil for a run with no knobs
}

// Test runs a candidate and returns the violation classes it shows
// (checker.Class) plus an id for the run (its trace hash).
type Test func(c Candidate) (classes []string, id string, err error)

type Options struct {
	// Class is the violation class to keep (checker.ClassIs, or == with
	// Exact). Empty: the first class of the original run.
	Class string
	// Exact keeps only a run that shows Class itself: classes compare
	// with ==, not checker.ClassIs, so "fail" does not keep a run that
	// shows "fail (x_test.go:9)". false = ClassIs (a sub-class counts).
	Exact  bool
	Budget int // max runs, the original's included (default 50)
	// Clients and ClientStart/ClientStop are the guest's defaults, the
	// starting point of workload shrinking (0: skip that knob).
	Clients     int           // guest's default client count
	ClientStart time.Duration // guest's default client start time, virtual ns; 0 = skip ClientStop shrinking
	ClientStop  time.Duration // guest's default client stop time, virtual ns; 0 = skip ClientStop shrinking
	// Halvings caps how often one fault's window is halved (default 3).
	Halvings int
	// NoMerge turns off step 1b (merging faults, retiming the others). Its
	// plans are not subsets of the original run (Result.Derived).
	NoMerge bool
	Log     io.Writer // one line per run and accepted step; nil = silent
}

type Result struct {
	Best    Candidate // smallest candidate that still shows Class
	Class   string    // the class kept
	Classes []string  // all classes of the best candidate's run
	ID      string    // trace hash of the best candidate's run
	Runs    int       // runs made, the original's included
	Start   int       // faults in the original plan
	Steps   []string  // every accepted step
	// Derived lists the accepted merges and retimes: with any, the plan is
	// not a subset of the original run's faults.
	Derived []string
	// Untried lists the knobs left at a non-default value whose reset
	// judged nothing: never run (out of budget, or a draw knob while a
	// fault is needed), or its run returned an error; every other
	// non-default knob of Best was tried on Best itself and the class
	// needed it.
	Untried []string
	// Exhausted: the budget refused a candidate some step still had to
	// try, so Best may not be minimal. false = every step ran to its end.
	Exhausted bool
}

// Shrink minimises start within o.Budget runs. Running out of budget is not
// an error: the result is the smallest candidate found so far, with
// Result.Exhausted set. The budget is checked in one place, tryAs on a
// cache miss: a refused candidate counts as not kept, so every step's loop
// still ends (each candidate is strictly smaller than Best, so no cache hit
// after the budget is a kept one), and a step whose candidates are all
// cached or none needs no run and so does not set Exhausted.
func Shrink(start Candidate, test Test, o Options) (*Result, error) {
	if o.Budget <= 0 {
		o.Budget = 50
	}
	if o.Halvings <= 0 {
		o.Halvings = 3
	}
	logf := func(f string, a ...any) {
		if o.Log != nil {
			fmt.Fprintf(o.Log, f+"\n", a...)
		}
	}
	res := &Result{Start: len(start.Plan.Faults)}
	cache := map[string]bool{}
	// errored holds the candidate keys whose run returned an error: cached
	// as not kept, but judged nothing (S2).
	errored := map[string]bool{}
	match := checker.ClassIs
	if o.Exact {
		match = func(class, want string) bool { return class == want }
	}
	// try runs c (unless seen) and reports whether it keeps the class. A
	// kept derived step (a merge, a draw knob reset) goes to res.Derived.
	var tryAs func(c Candidate, what string, derived bool) bool
	try := func(c Candidate, what string) bool { return tryAs(c, what, strings.HasPrefix(what, "merge ")) }
	tryAs = func(c Candidate, what string, derived bool) bool {
		key := c.key()
		if v, ok := cache[key]; ok {
			return v
		}
		if res.Runs >= o.Budget {
			res.Exhausted = true
			return false
		}
		res.Runs++
		cls, id, err := test(c)
		keep := false
		if err != nil {
			errored[key] = true
			logf("run %2d  %-44s error: %v", res.Runs, what, err)
		} else {
			for _, k := range cls {
				if match(k, res.Class) {
					keep = true
				}
			}
			verdict := "rejected"
			if keep {
				verdict = "KEPT"
				res.Best, res.Classes, res.ID = c.clone(), cls, id
				res.Steps = append(res.Steps, what)
				if derived {
					res.Derived = append(res.Derived, what)
				}
			}
			logf("run %2d  %-44s %-8s faults=%d classes=%v", res.Runs, what, verdict, len(c.Plan.Faults), cls)
		}
		cache[key] = keep
		return keep
	}

	// 0. The original must fail with the class.
	res.Runs++
	cls, id, err := test(start)
	if err != nil {
		return nil, err
	}
	if o.Class == "" {
		if len(cls) == 0 {
			return nil, fmt.Errorf("the original plan shows no violation")
		}
		o.Class = cls[0]
	}
	res.Class = o.Class
	ok := false
	for _, k := range cls {
		ok = ok || match(k, o.Class)
	}
	if !ok {
		return nil, fmt.Errorf("the original plan does not show %q (it shows %v)", o.Class, cls)
	}
	res.Best, res.Classes, res.ID = start.clone(), cls, id
	cache[start.key()] = true
	logf("run %2d  %-44s faults=%d classes=%v; keeping %q", res.Runs, "original", len(start.Plan.Faults), cls, o.Class)

	// 0. Un-randomise (Q6): reset each knob that does not shape the seeded
	// draw (modes, rates) to its default, in order, keeping each reset
	// that keeps the class. It is first because it is cheap and usually
	// accepted: a swarm run carries several knobs, most irrelevant.
	// tried holds the knobs whose reset of Best has a verdict: a run (or
	// its cached result) that returned without error. A reset the budget
	// refused, or whose run errored, stays untried, never "needed".
	tried := map[string]bool{}
	// unrandomise reports whether it kept a reset.
	unrandomise := func(draw bool) bool {
		kept := false
		for i := range res.Best.Knobs {
			k := res.Best.Knobs[i]
			if k.Draw != draw || k.AtDefault() {
				continue
			}
			c := res.Best.clone()
			c.Knobs[i].Value = k.Default
			key := c.key()
			if tryAs(c, fmt.Sprintf("un-randomised: %s %s -> %s", k.Flag, k.Value, ShowDefault(k.Default)), draw) {
				kept = true
			}
			if _, ran := cache[key]; ran && !errored[key] {
				tried[k.Flag] = true
			}
		}
		return kept
	}
	unrandomise(false)

	// 1. Remove faults: ddmin, testing complements (drop one chunk).
	ddmin := func() {
		n := 2
		for len(res.Best.Plan.Faults) > 0 {
			fs := res.Best.Plan.Faults
			if n > len(fs) {
				n = len(fs)
			}
			reduced := false
			for i := 0; i < n && !reduced; i++ {
				lo, hi := i*len(fs)/n, (i+1)*len(fs)/n
				c := res.Best.clone()
				c.Plan.Faults = append(append([]host.FaultEvent(nil), fs[:lo]...), fs[hi:]...)
				reduced = try(c, fmt.Sprintf("drop faults %v", ids(fs[lo:hi])))
			}
			if reduced {
				if n > 2 {
					n--
				}
				continue
			}
			if n >= len(fs) {
				break
			}
			n = min(2*n, len(fs))
		}
	}
	ddmin()

	// 1b. The plan is now 1-minimal: no single fault can go. Merge two
	// faults of the same kind on the same target into one covering both
	// windows. A merge changes the timing the bug depends on, so if the
	// merged plan alone loses the class, retry it with each other fault
	// moved by a few small offsets. Any accepted merge removes one fault;
	// then try removing again.
	for merged := !o.NoMerge; merged && len(res.Best.Plan.Faults) > 1; {
		merged = false
		fs := res.Best.Plan.Faults
		for i := 0; i < len(fs) && !merged; i++ {
			for j := i + 1; j < len(fs) && !merged; j++ {
				m, ok := merge(fs[i], fs[j])
				if !ok {
					continue
				}
				c := res.Best.clone()
				var rest []host.FaultEvent
				for k, e := range c.Plan.Faults {
					if k != i && k != j {
						rest = append(rest, e)
					}
				}
				c.Plan.Faults = append([]host.FaultEvent{m}, rest...)
				c.Plan.Sort()
				what := fmt.Sprintf("merge faults %d+%d (%s) into id %d at %v for %v", fs[i].ID, fs[j].ID, m.Kind, m.ID, m.At, m.Dur)
				if merged = try(c, what); merged {
					break
				}
				for k := 0; k < len(c.Plan.Faults) && !merged; k++ {
					if c.Plan.Faults[k].ID == m.ID {
						continue
					}
					for _, off := range retimes {
						r := c.clone()
						e := &r.Plan.Faults[k]
						if e.At.D()+off < 0 {
							continue
						}
						e.At += host.Dur(off)
						if merged = try(r, fmt.Sprintf("%s, fault %d moved %+v", what, e.ID, off)); merged {
							break
						}
					}
				}
			}
		}
		if merged {
			ddmin()
		}
	}

	// 2. Shorten windows: halve each remaining fault's duration while the
	// class persists.
	for i := range res.Best.Plan.Faults {
		for h := 0; h < o.Halvings; h++ {
			c := res.Best.clone()
			e := &c.Plan.Faults[i]
			if !halve(e) || !try(c, fmt.Sprintf("halve fault %d (%s) window", e.ID, e.Kind)) {
				break
			}
		}
	}

	// 3. Shrink the client workload: fewer clients, then an earlier stop.
	if o.Clients > 1 {
		for k := 1; k < o.Clients; k++ {
			c := res.Best.clone()
			c.Workload.Clients = k
			if try(c, fmt.Sprintf("clients %d", k)) {
				break
			}
		}
	}
	if o.ClientStop > o.ClientStart && o.ClientStart > 0 {
		// Binary search for the earliest stop that keeps the class, but
		// never before the last fault ends.
		lo, hi := o.ClientStart, o.ClientStop
		if last := lastFault(res.Best.Plan); last > lo {
			lo = last
		}
		for hi-lo > 500*time.Millisecond {
			mid := (lo + hi) / 2
			mid = mid.Round(100 * time.Millisecond)
			c := res.Best.clone()
			c.Workload.ClientStop = mid
			if try(c, fmt.Sprintf("client stop %v", mid)) {
				hi = mid
			} else {
				lo = mid
			}
		}
	}

	// 3b and 4. Un-randomise again, to a fixpoint (R4): a knob the class
	// needed with every fault may not be needed by the reduced plan, and a
	// knob judged with another knob still on may not be needed once that
	// one is reset. Each pass forgets what was tried, then tries every
	// knob still on: the non-draw knobs, then the knobs that shape the
	// seeded draw (-servers, -mix, -faults). A draw reset changes the
	// run's random streams, so the plan is no longer a subset of the
	// original run: those are tried only when that costs nothing, i.e. no
	// fault is left (the draw then only feeds the streams) or the plan is
	// derived already. A pass that keeps no reset judged every knob on
	// Best itself, so "needed" is a fact of the final plan; a knob the
	// budget does not reach is untried, never "needed". Every pass but
	// the last keeps a reset, which moves one knob to its default for
	// good (no step sets a knob), so the knobs on at the start bound the
	// passes: after that many, every knob is at its default.
	on := 0
	for _, k := range res.Best.Knobs {
		if !k.AtDefault() {
			on++
		}
	}
	for pass := 0; pass < on; pass++ {
		clear(tried)
		kept := unrandomise(false)
		if len(res.Best.Plan.Faults) == 0 || len(res.Derived) > 0 || start.Plan.Derived {
			kept = unrandomise(true) || kept
		}
		if !kept {
			break
		}
	}
	for _, k := range res.Best.Knobs {
		if !k.AtDefault() && !tried[k.Flag] {
			res.Untried = append(res.Untried, k.Flag)
		}
	}
	return res, nil
}

// ShowDefault is how a knob's default prints: "" (the flag absent) is
// "default".
func ShowDefault(v string) string {
	if v == "" {
		return "default"
	}
	return v
}

// retimes are the offsets tried on the other faults after a merge.
var retimes = []time.Duration{-150 * time.Millisecond, 150 * time.Millisecond, -300 * time.Millisecond, 300 * time.Millisecond}

// merge joins two faults of the same kind into one whose window covers both
// (from the earlier start to the later end). Windows (host.IsWindow:
// partitions, one-way cuts, pauses, slow disks, slow io) must name the same
// nodes. Leader isolations always merge (they name no nodes): their
// target is resolved at run time, so two isolations may have cut off
// different leaders; the merged plan is re-run like any other candidate,
// so this only costs runs, never soundness. Point faults
// (kills, power losses, clock steps) do not merge. A merged cut is one-way
// only if both were.
func merge(a, b host.FaultEvent) (host.FaultEvent, bool) {
	if a.Kind != b.Kind {
		return a, false
	}
	if host.IsDiskState(a.Kind) {
		// Persistent disk states (the faultKinds disk rows, host.IsDiskState)
		// merge like windows, on the same disks (and range); Dur 0 (until
		// the end) does not, it has no end.
		if fmt.Sprint(sorted(a.Nodes)) != fmt.Sprint(sorted(b.Nodes)) || a.Dur == 0 || b.Dur == 0 ||
			a.Path != b.Path || a.From != b.From || a.To != b.To {
			return a, false
		}
	} else if !host.IsWindow(a.Kind) || fmt.Sprint(sorted(a.Nodes)) != fmt.Sprint(sorted(b.Nodes)) {
		// Windows (the faultKinds rows flagged window, host.IsWindow) merge
		// on the same nodes; isolate-leader's are always empty.
		return a, false
	}
	m := a
	m.Nodes = append([]int(nil), a.Nodes...)
	m.ID = min(a.ID, b.ID)
	m.At = min(a.At, b.At)
	m.Dur = max(a.At+a.Dur, b.At+b.Dur) - m.At
	m.OneWay = a.OneWay && b.OneWay
	m.Factor = max(a.Factor, b.Factor)
	return m, true
}

func sorted(a []int) []int {
	b := append([]int(nil), a...)
	sort.Ints(b)
	return b
}

// halve halves e's window; false if it has none left to halve.
func halve(e *host.FaultEvent) bool {
	const floor = host.Dur(10 * time.Millisecond)
	changed := false
	h := func(d *host.Dur) {
		if *d >= 2*floor || *d <= -2*floor {
			*d /= 2
			changed = true
		}
	}
	switch e.Kind {
	case host.FClockStep:
		h(&e.Mono)
		h(&e.Real)
	case host.FPowerLossAll:
		for i := range e.Durs {
			h(&e.Durs[i])
		}
	default:
		h(&e.Dur) // kill/power-loss: an earlier restart; 0 (stay dead) stays
	}
	return changed
}

func lastFault(p *host.Plan) time.Duration {
	var t time.Duration
	for _, e := range p.Faults {
		end := e.At.D() + e.Dur.D()
		for _, d := range e.Durs {
			end = max(end, e.At.D()+d.D())
		}
		t = max(t, end)
	}
	return t
}

func ids(evs []host.FaultEvent) []int {
	var o []int
	for _, e := range evs {
		o = append(o, e.ID)
	}
	return o
}

func (c Candidate) clone() Candidate {
	return Candidate{Plan: c.Plan.Clone(), Workload: c.Workload, Knobs: append([]Knob(nil), c.Knobs...)}
}

// key identifies a candidate for the memo of tried runs. A run with no
// knobs keys as before knobs existed.
func (c Candidate) key() string {
	j, _ := json.Marshal(struct {
		F []host.FaultEvent // the plan's faults
		W Workload          // the workload
		K []Knob            `json:",omitempty"` // the knobs; omitted when none
	}{c.Plan.Faults, c.Workload, c.Knobs})
	return string(j)
}
