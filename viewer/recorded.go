package viewer

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/trace"
)

// beforeFaults is how many faults Hit.Before lists.
const beforeFaults = 5

// Recorded is what the run itself said about the trace it wrote: the
// violations and inconclusive notes of the faults.json beside it. The viewer
// shows them as the verdict and decides nothing; the zero Recorded says the
// trace came with no record. cmd/mangosim's readRecorded builds it.
type Recorded struct {
	Hits         []RecordedHit // the run's violations, in the run's order
	Inconclusive []string      // the run's inconclusive notes, verbatim
	Source       string        // the file the record came from, for the page; "" = no record
	Seed         uint64        // the run's seed; read only when HasSeed
	HasSeed      bool          // the record names a seed, which must equal the trace header's
	Plan         bool          // Source is a fault plan, not a record of a run: no verdict
	// NoPlan is why the sweep that wrote Source could not generate the run's
	// fault plan (its faults.json holds that error and nothing else): a record
	// of no verdict. "" = no such note. It stands alone: with a hit, an
	// inconclusive note or a seed it is an error (ParseRecorded).
	NoPlan string
}

// RecordedHit is one violation of the run.
type RecordedHit struct {
	Text  string // the violation text, verbatim
	Lines []int  // 0-based trace lines it is about; nil = the viewer localizes the text
}

// RunRecord is the page's account of the Recorded input.
type RunRecord struct {
	State        string   `json:"state"`                 // none, plan, noplan, failed, inconclusive or clean
	Source       string   `json:"source,omitempty"`      // the file the record came from
	Seed         uint64   `json:"seed,omitempty"`        // the record's seed; read only when HasSeed
	HasSeed      bool     `json:"hasSeed,omitempty"`     // the record names a seed
	SeedChecked  bool     `json:"seedChecked,omitempty"` // the seed was compared with the trace header's and equal
	Violations   int      `json:"violations"`            // the violations the run recorded
	Inconclusive []string `json:"inconclusive"`          // the run's inconclusive notes, verbatim
	NoPlan       string   `json:"noplan,omitempty"`      // why the sweep could not generate the run's plan (Recorded.NoPlan); state noplan
}

// recordState names what the record says: no record, a fault plan (which
// carries no verdict), a sweep that could not generate the plan (no verdict
// either), failed, inconclusive, or a record with neither. It is
// a function, not a method: Recorded is a plain data record (the one
// cmd/mangosim builds and Render takes), with no behaviour of its own.
func recordState(r Recorded) string {
	switch {
	case r.Plan:
		return "plan"
	case r.NoPlan != "":
		return "noplan"
	case len(r.Hits) > 0:
		return "failed"
	case len(r.Inconclusive) > 0:
		return "inconclusive"
	case r.Source != "":
		return "clean"
	}
	return "none"
}

// ParseRecorded is Parse with the run's own record: every recorded violation
// becomes a Hit with Src "run", in recorded order and none dropped or merged;
// a checker.Check hit of equal text is folded into it, and the others stay
// Src "view". It fails closed: a record that names a seed other than the
// trace header's, a plan that carries violations, a no-plan note that carries
// a verdict or a seed, or a line outside the trace is an error and no model.
func ParseRecorded(tr []byte, title string, rec Recorded) (*Model, error) {
	if rec.Plan && (len(rec.Hits) > 0 || len(rec.Inconclusive) > 0) {
		return nil, fmt.Errorf("viewer: %s is a fault plan but carries a verdict", rec.Source)
	}
	if rec.NoPlan != "" && (rec.Plan || len(rec.Hits) > 0 || len(rec.Inconclusive) > 0 || rec.HasSeed) {
		return nil, fmt.Errorf("viewer: %s records no plan but carries a verdict or a seed", rec.Source)
	}
	m, loc := parseLoc(tr, title)
	run := RunRecord{State: recordState(rec), Source: rec.Source, Seed: rec.Seed, HasSeed: rec.HasSeed, NoPlan: rec.NoPlan,
		Violations: len(rec.Hits), Inconclusive: append([]string{}, rec.Inconclusive...)}
	if rec.HasSeed && m.Header != nil {
		if m.Header.Seed != rec.Seed {
			return nil, fmt.Errorf("viewer: %s records seed %d but the trace header says seed %d", rec.Source, rec.Seed, m.Header.Seed)
		}
		run.SeedChecked = true
	}
	m.Run = run
	hits, err := m.runHits(loc, rec.Hits)
	if err != nil {
		return nil, err
	}
	m.Hits = append(hits, m.unfolded(hits)...)
	m.setBefore()
	m.finishHits()
	return m, nil
}

// runHits localizes the recorded violations: the caller's lines when it gave
// them, else the rules table, the kit's at-most-once rule and the token
// fallback, in that order. A hit with no line keeps Line -1 and T 0; Before
// counts it from the end of the run.
func (m *Model) runHits(loc localizer, in []RecordedHit) ([]Hit, error) {
	hits := make([]Hit, 0, len(in))
	var ix *tokenIndex
	for _, rh := range in {
		h := loc.hit(rh.Text)
		h.Src = "run"
		if len(rh.Lines) > 0 {
			ls := append([]int{}, rh.Lines...)
			sort.Ints(ls)
			ls = dedup(ls)
			if ls[0] < 0 || ls[len(ls)-1] >= len(m.Lines) {
				return nil, fmt.Errorf("viewer: recorded violation %q names trace line %d, but the trace has %d lines", rh.Text, ls[len(ls)-1], len(m.Lines))
			}
			h.Lines = ls
		}
		if len(h.Lines) == 0 {
			if ix == nil {
				ix = newTokenIndex(m)
			}
			h.Lines = ix.lines(rh.Text)
		}
		if len(h.Lines) > 0 {
			h.Line, h.T = h.Lines[0], m.lineTime(h.Lines[0])
		} else {
			h.Line, h.T = -1, 0
		}
		hits = append(hits, h)
	}
	return hits, nil
}

// unfolded returns the checker.Check hits that the run did not record: each
// recorded hit absorbs at most one view hit of equal text.
func (m *Model) unfolded(run []Hit) []Hit {
	taken := map[string]int{}
	for _, h := range run {
		taken[h.Msg]++
	}
	var out []Hit
	for _, h := range m.Hits {
		if taken[h.Msg] > 0 {
			taken[h.Msg]--
			continue
		}
		out = append(out, h)
	}
	return out
}

// setBefore fills Hit.Before: the lines of the last beforeFaults faults at or
// before the hit's time. A fault is a mark of kind fault, or a band, which
// begins at its From with the line that planned or caused it. A hit with no
// line counts from the end of the run.
func (m *Model) setBefore() {
	type fault struct {
		t    int64 // virtual time of the fault, ns
		line int   // 0-based trace line that planned or caused it
	}
	var fs []fault
	for _, k := range m.Marks {
		if k.Kind == "fault" {
			fs = append(fs, fault{k.T, k.Line})
		}
	}
	for _, b := range m.Bands {
		if b.Line >= 0 && b.Line < len(m.Lines) {
			fs = append(fs, fault{b.From, b.Line})
		}
	}
	sort.SliceStable(fs, func(i, j int) bool {
		if fs[i].t != fs[j].t {
			return fs[i].t < fs[j].t
		}
		return fs[i].line < fs[j].line
	})
	for i := range m.Hits {
		h := &m.Hits[i]
		at := m.End
		if h.Line >= 0 {
			at = h.T
		}
		n := sort.Search(len(fs), func(k int) bool { return fs[k].t > at }) // fs[:n] began at or before at
		h.Before = []int{}
		seen := map[int]bool{}
		for k := n - 1; k >= 0 && len(h.Before) < beforeFaults; k-- {
			if !seen[fs[k].line] {
				seen[fs[k].line] = true
				h.Before = append(h.Before, fs[k].line)
			}
		}
		for a, b := 0, len(h.Before)-1; a < b; a, b = a+1, b-1 {
			h.Before[a], h.Before[b] = h.Before[b], h.Before[a]
		}
	}
}

// finishHits derives everything that depends on the final hit list: the hit
// flag of the marks, the groups, and the empty (never null) lists the page
// iterates. It is the same for any list, so Parse and ParseRecorded share it.
func (m *Model) finishHits() {
	hot := map[int]bool{}
	for _, h := range m.Hits {
		for _, l := range h.Lines {
			hot[l] = true
		}
	}
	for i := range m.Marks {
		m.Marks[i].Hit = hot[m.Marks[i].Line]
	}
	m.Groups = group(m.Hits)
	for gi := range m.Groups {
		g := &m.Groups[gi]
		if len(g.Lines) > 0 {
			g.T0, g.T1 = m.lineTime(g.Lines[0]), m.lineTime(g.Lines[len(g.Lines)-1])
		}
	}
	if m.Hits == nil {
		m.Hits = []Hit{}
	}
	if m.Groups == nil {
		m.Groups = []Group{}
	}
}

// reAtMostOnce reads the kit's at-most-once violation (checker/kit.go,
// reqKey.String): the quoted id, and the quoted scope when there is one.
var reAtMostOnce = regexp.MustCompile(`^at-most-once: effect ("(?:[^"\\]|\\.)*")(?: \(scope ("(?:[^"\\]|\\.)*")\))? applied `)

// reToken reads a "n<node>[.<inc>]@<duration>" pointer in a violation text,
// the form the kit prints for where an event happened (KitEvent.Who, the
// duration of Duration.String).
var reToken = regexp.MustCompile(`(?:^|[^A-Za-z0-9_])n(\d+)(?:\.(\d+))?@((?:[0-9]+(?:\.[0-9]+)?(?:ns|us|µs|ms|s|m|h))+)`)

// tokenIndex finds trace lines for a violation text the rules table does not
// know: the kit's effect lines of an at-most-once violation, and the guest
// lines of a node at a pointer's exact virtual time.
type tokenIndex struct {
	m     *Model                 // the model whose lines are indexed
	at    map[tokenKey][]incLine // guest lines by node and time
	kit   []checker.KitEvent     // the EV events, Line made 0-based
	built bool                   // build has run; it runs once, on the first lookup
}

type tokenKey struct {
	node int   // node index
	t    int64 // virtual time, ns
}

type incLine struct {
	inc  int // incarnation of the node
	line int // 0-based trace line
}

func newTokenIndex(m *Model) *tokenIndex { return &tokenIndex{m: m, at: map[tokenKey][]incLine{}} }

// build reads the model's lines once.
func (x *tokenIndex) build() {
	if x.built {
		return
	}
	x.built = true
	m := x.m
	for i, l := range m.Lines {
		t, who, ok := timedPrefix(l)
		if !ok {
			continue
		}
		node, inc, ok := trace.ParseWho(who)
		if !ok || trace.Parse(l).Kind != trace.Guest {
			continue
		}
		k := tokenKey{node, t}
		x.at[k] = append(x.at[k], incLine{inc, i})
	}
	evs, _ := checker.ParseEvents([]byte(strings.Join(m.Lines, "\n")))
	for _, e := range evs {
		e.Line-- // ParseEvents counts from 1, the model from 0; Lines holds the header too
		x.kit = append(x.kit, e)
	}
}

// lines returns the sorted trace lines the violation text points to.
func (x *tokenIndex) lines(text string) []int {
	x.build()
	var out []int
	if g := reAtMostOnce.FindStringSubmatch(text); g != nil {
		id, err := strconv.Unquote(g[1])
		scope := ""
		if err == nil && g[2] != "" {
			scope, err = strconv.Unquote(g[2])
		}
		if err == nil {
			for _, e := range x.kit {
				if e.Kind == "effect" && e.Get("id") == id && e.Get("scope") == scope {
					out = append(out, e.Line)
				}
			}
		}
		if len(out) > 0 {
			sort.Ints(out)
			return dedup(out)
		}
	}
	for _, g := range reToken.FindAllStringSubmatch(text, -1) {
		d, err := time.ParseDuration(g[3])
		if err != nil {
			continue
		}
		node, _ := strconv.Atoi(g[1])
		inc := -1 // any incarnation
		if g[2] != "" {
			inc, _ = strconv.Atoi(g[2])
		}
		for _, il := range x.at[tokenKey{node, int64(d)}] {
			if inc < 0 || il.inc == inc {
				out = append(out, il.line)
			}
		}
	}
	sort.Ints(out)
	return dedup(out)
}
