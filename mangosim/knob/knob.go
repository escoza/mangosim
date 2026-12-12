// Package knob draws a library's own tunables from the run's seed, so that
// the seeds of one mangosim exec run differ in the sizes and thresholds the
// library opens with. A harness names each tunable (Int, Choice);
// MANGOSIM_KNOBS turns the draws on and pins values, and every drawn or
// pinned value is one event line of the trace.
package knob

import (
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"os"
	"slices"
	"sync"

	"go.escoza.com/mangosim/internal/knobparse"
	"go.escoza.com/mangosim/mangosim"
)

// knobStream is the PCG stream of every knob: the source of the name n is
// PCG(seed^fnv64a(n), knobStream), a trace contract like the crash kit's
// kvClientStream. A name's value depends on no other name, so a harness
// that adds, removes or reorders a knob moves none of the rest, and a rerun
// of a recorded seed draws the same values only while this stays.
const knobStream = 0x6b6e6f62 // "knob"

// The two ways of asking for a knob.
const (
	kindInt    = "int"
	kindChoice = "choice"
)

// Int returns the value of the tunable name for this process: def while its
// draws are off, otherwise a draw from lo to hi inclusive, or the value
// MANGOSIM_KNOBS pins it to. lo above hi panics.
//
// MANGOSIM_KNOBS unset, empty or off leaves every tunable at its default,
// and nothing is drawn or written. draw draws every tunable. A comma list
// of name=<int> pins those names and leaves the rest at their defaults, and
// draw, before the list pins those and draws the rest. Any other value
// panics, as does a pin outside the range.
//
// A drawn or pinned value is written once, as the event line
// "EV knob name=<n> value=<v> from=draw" (or from=pin), and kept for the
// process: the reopen after a crash and a second call get the same value,
// and a name asked for again with another range panics.
//
// Experimental: may change in any 0.x release.
func Int(name string, lo, hi, def int) int {
	return process.intOf(name, lo, hi, def)
}

// Choice is Int over listed values: it returns def while the tunable
// name's draws are off, otherwise one of choices, or the value
// MANGOSIM_KNOBS pins it to. No choice panics.
//
// Experimental: may change in any 0.x release.
func Choice(name string, def int, choices ...int) int {
	return process.choiceOf(name, def, choices...)
}

// Validate reports whether v is a well-formed MANGOSIM_KNOBS value: empty,
// off, draw, or a comma list of name=<int> pins with an optional draw, in
// front and no name pinned twice. It does not check any knob's range or
// choices.
//
// Experimental: may change in any 0.x release.
func Validate(v string) error {
	_, err := knobparse.Parse(v)
	return err
}

// intOf is Int on s.
func (s *state) intOf(name string, lo, hi, def int) int {
	return s.resolve(name, spec{kind: kindInt, lo: lo, hi: hi}, def)
}

// choiceOf is Choice on s.
func (s *state) choiceOf(name string, def int, choices ...int) int {
	return s.resolve(name, spec{kind: kindChoice, choices: slices.Clone(choices)}, def)
}

// state is what a knob resolution needs from its process. Int and Choice
// use process, the one of the guest; a test builds its own and leaves that
// alone (as a crashtest test passes its own kitHost).
type state struct {
	// getenv answers MANGOSIM_KNOBS as the process holds it; called once,
	// at the first resolution.
	getenv func(string) string
	// seed is the knob seed's source; called once, at the first resolution
	// under draw, and never otherwise.
	seed func() uint64
	// emit writes one event line (mangosim.Event); called once per drawn
	// or pinned name.
	emit func(kind string, kv ...any)

	// mu holds the fields below together: a name is resolved once, whoever
	// asks for it at the same time.
	mu sync.Mutex
	// mode is getenv's answer parsed (parseMode); read says it was.
	mode mode
	// read is true once getenv was called and its answer parsed; false
	// until the first resolution.
	read bool
	// seedV is the seed the source gave; 0 until drawn.
	seedV uint64
	// drawn is true once seed was called; false under off and under pins
	// alone.
	drawn bool
	// memo holds each drawn or pinned name, by name; nil until the first.
	memo map[string]resolution
}

// process is the state of Int and Choice: one per guest process, holding
// the process's MANGOSIM_KNOBS, the platform's seed source and
// mangosim.Event. Its memo lasts for the process.
var process = &state{getenv: os.Getenv, seed: knobSeed, emit: mangosim.Event}

// mode is MANGOSIM_KNOBS parsed once (parseMode).
type mode struct {
	// draw is true under draw, when a name that is not pinned is drawn;
	// false, when an unpinned name is its default.
	draw bool
	// pins holds the pinned names and their values; nil when there are none.
	pins map[string]int
}

// parseMode parses the value of MANGOSIM_KNOBS with knobparse.Parse
// (internal/knobparse), the one grammar parser this package and cmd/mangosim
// share, into the mode resolve reads, and passes its error
// "knob: MANGOSIM_KNOBS: ..." through unchanged.
func parseMode(v string) (mode, error) {
	pm, err := knobparse.Parse(v)
	if err != nil {
		return mode{}, err
	}
	var m mode
	m.draw = pm.Draw
	for _, p := range pm.Pins {
		if m.pins == nil {
			m.pins = make(map[string]int, len(pm.Pins))
		}
		m.pins[p.Name] = p.Value
	}
	return m, nil
}

// spec is how a knob is asked for: which function, and its range or its
// choices. It is kept with the name, so a name asked for again is known to
// be asked the same way.
type spec struct {
	// kind is kindInt or kindChoice.
	kind string
	// lo and hi are the inclusive range under kindInt; both 0 under
	// kindChoice.
	lo, hi int
	// choices are the values under kindChoice, as given and in order; nil
	// under kindInt.
	choices []int
}

// check panics on a spec no draw can answer: an empty range, or no choice.
func (s spec) check(name string) {
	if s.kind == kindInt {
		if s.lo > s.hi {
			panic(fmt.Sprintf("knob: Int(%q): low %d above high %d", name, s.lo, s.hi))
		}
		return
	}
	if len(s.choices) == 0 {
		panic(fmt.Sprintf("knob: Choice(%q): no choice", name))
	}
}

// draw returns the value r picks for the knob.
func (s spec) draw(r *rand.Rand) int {
	if s.kind == kindInt {
		return s.lo + r.IntN(s.hi-s.lo+1)
	}
	return s.choices[r.IntN(len(s.choices))]
}

// checkPin panics when v, the value MANGOSIM_KNOBS pins the name to, is no
// value of this spec.
func (s spec) checkPin(name string, v int) {
	if s.kind == kindInt {
		if v < s.lo || v > s.hi {
			panic(fmt.Sprintf("knob: %s: %s pinned to %d, outside its range [%d, %d]", knobparse.Var, name, v, s.lo, s.hi))
		}
		return
	}
	if !slices.Contains(s.choices, v) {
		panic(fmt.Sprintf("knob: %s: %s pinned to %d, not one of its choices %v", knobparse.Var, name, v, s.choices))
	}
}

// same reports whether o asks for the knob as s does.
func (s spec) same(o spec) bool {
	return s.kind == o.kind && s.lo == o.lo && s.hi == o.hi && slices.Equal(s.choices, o.choices)
}

// resolution is a name's first draw or pin: how it was asked, and what it
// came to.
type resolution struct {
	// spec is how the name was asked; a later call must ask the same way.
	spec spec
	// value is what every later call returns.
	value int
}

// resolve returns name's value for a knob asked for as sp, with def its
// default. With draws off for the name it is def, and nothing is kept.
func (s *state) resolve(name string, sp spec, def int) int {
	sp.check(name)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.read {
		m, err := parseMode(s.getenv(knobparse.Var))
		if err != nil {
			panic(err.Error())
		}
		s.mode, s.read = m, true
	}
	if r, ok := s.memo[name]; ok {
		if !r.spec.same(sp) {
			panic(fmt.Sprintf("knob: %q asked again with another range", name))
		}
		return r.value
	}
	if s.mode.draw && !s.drawn {
		s.seedV, s.drawn = s.seed(), true
	}
	v, from := def, ""
	if p, ok := s.mode.pins[name]; ok {
		sp.checkPin(name, p)
		v, from = p, "pin"
	} else if s.mode.draw {
		v, from = sp.draw(rand.New(rand.NewPCG(s.seedV^fnv64a(name), knobStream))), "draw"
	} else {
		return def // draws are off for this name
	}
	if s.memo == nil {
		s.memo = make(map[string]resolution)
	}
	s.memo[name] = resolution{spec: sp, value: v}
	s.emit("knob", "name", name, "value", v, "from", from)
	return v
}

// fnv64a is the 64-bit FNV-1a hash of s.
func fnv64a(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return h.Sum64()
}
