package main

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/knobparse"
	"go.escoza.com/mangosim/mangosim/knob"
	"go.escoza.com/mangosim/shrink"
)

// knobsEnv is the variable package knob reads (mangosim/knob): unset or off
// draws nothing, draw draws every tunable, and a comma list pins names.
// exec passes it to the guest (planGuest), records it in the trace header's
// environment, and turns the values a run resolved into a fault plan's pins
// (opPlan) and into report.json's knobs.
const knobsEnv = knobparse.Var

// knobsOf parses the guest's "EV knob name=<n> value=<v> from=<draw|pin>"
// lines out of a trace body with checker.ParseEvents, the one parser of an
// EV line, so a name mangosim.Format quoted (one with a space, a quote or a
// backslash, or an empty one) comes back whole. It keeps the first value of
// each name, names in no order. A knob line whose name field is absent or
// whose value is not an int is skipped; a line of another kind (an
// "EV knobs" line, say) is not a knob line. It returns nil when the trace
// has no knob line.
func knobsOf(trace []byte) map[string]int {
	evs, _ := checker.ParseEvents(trace)
	var k map[string]int
	for _, e := range evs {
		if e.Kind != "knob" {
			continue
		}
		name, ok := e.Fields["name"]
		if !ok {
			continue
		}
		n, err := strconv.Atoi(e.Fields["value"])
		if err != nil {
			continue
		}
		if k == nil {
			k = make(map[string]int)
		}
		if _, ok := k[name]; !ok {
			k[name] = n
		}
	}
	return k
}

// knobList prints k's names sorted, each as name=value, joined by sep.
func knobList(k map[string]int, sep string) string {
	names := slices.Sorted(maps.Keys(k))
	parts := make([]string, len(names))
	for i, n := range names {
		parts[i] = n + "=" + strconv.Itoa(k[n])
	}
	return strings.Join(parts, sep)
}

// pinnable reports whether every name of k can be pinned in a plan's
// MANGOSIM_KNOBS argument: a name that is empty, or holds a comma (the pins'
// separator), an equals sign or whitespace, would not parse back.
func pinnable(k map[string]int) bool {
	for name := range k {
		if name == "" || strings.ContainsAny(name, ",=") || strings.ContainsFunc(name, unicode.IsSpace) {
			return false
		}
	}
	return true
}

// planKnobsArg returns the MANGOSIM_KNOBS value p's args carry, and whether
// they carry one. The last such argument wins, as setSched's reader does.
func planKnobsArg(p *host.Plan) (string, bool) {
	if p == nil {
		return "", false
	}
	v, ok := "", false
	for _, a := range p.Args {
		if s, found := strings.CutPrefix(a, knobsEnv+"="); found {
			v, ok = s, true
		}
	}
	return v, ok
}

// setKnobs resolves MANGOSIM_KNOBS (env) into o.knobs, after setSched: a
// MANGOSIM_PLAN whose args carry a MANGOSIM_KNOBS argument runs under those
// pins, and the environment may only repeat them byte for byte. A plan
// written before the pins (no such argument) keeps the environment's value,
// so K1's plan replay lines, which repeat the header's value, still run.
// The resolved value is validated once with knob.Validate before the guest
// runs.
func (o *execOpts) setKnobs(env string) error {
	v := env
	if ps, ok := planKnobsArg(o.fullPlan); ok {
		if env == "" {
			v = ps
		} else if env != ps {
			return fmt.Errorf("%s=%s differs from the plan %s (%s); drop it", knobsEnv, env, o.planFile, ps)
		}
	}
	if err := knob.Validate(v); err != nil {
		return err
	}
	o.knobs = v
	return nil
}

// withPlanKnobs returns env with MANGOSIM_KNOBS set to the value p's args
// pin: the variable is replaced where env has it and appended otherwise. It
// returns env unchanged when p is nil or carries no pins. shrink -exec uses
// it, so every re-run of a plan runs under the plan's pins whatever the
// recorded run's environment said.
func withPlanKnobs(env []string, p *host.Plan) []string {
	ps, ok := planKnobsArg(p)
	if !ok {
		return env
	}
	out := slices.Clone(env)
	for i, kv := range out {
		if k, _, _ := strings.Cut(kv, "="); k == knobsEnv {
			out[i] = knobsEnv + "=" + ps
			return out
		}
	}
	return append(out, knobsEnv+"="+ps)
}

// parseKnobPins parses a plan's MANGOSIM_KNOBS value with knobparse.Parse
// (internal/knobparse), the one grammar parser this command and package knob
// share, into the knobs shrink -exec resets: one shrink.Knob per pinned
// name, in the list's order, with Value the pinned int and Default "" (an
// absent pin: draw off, so the knob is its default). "off" is the empty
// form: no knobs. ok is false for the empty value, anything the parser
// refuses, and any draw form: a bare "draw" (draws every knob, pins none)
// and "draw" anywhere (under draw a name that is not pinned is drawn, so a
// reset that dropped the prefix would silently move those knobs to their
// defaults). The caller prints a note for it and runs as before.
func parseKnobPins(v string) (knobs []shrink.Knob, ok bool) {
	if v == "" {
		return nil, false
	}
	pm, err := knobparse.Parse(v)
	if err != nil || pm.Draw {
		return nil, false
	}
	if len(pm.Pins) == 0 {
		return nil, true
	}
	for _, p := range pm.Pins {
		knobs = append(knobs, shrink.Knob{Flag: p.Name, Value: strconv.Itoa(p.Value), Default: "", Draw: false})
	}
	return knobs, true
}

// knobPlan is the plan a shrink candidate runs with: c.Plan itself when the
// candidate carries no knobs, else a clone whose MANGOSIM_KNOBS argument is
// rewritten from c.Knobs. A knob at its default is left out: draw off makes
// an absent knob its default, which is the reset. When no knob is reset the
// argument keeps the recorded run's pins. With every knob reset it writes
// "off". The caller's plan is not modified.
func knobPlan(c shrink.Candidate) *host.Plan {
	if c.Knobs == nil {
		return c.Plan
	}
	p := c.Plan.Clone()
	args := make([]string, 0, len(p.Args)+1)
	for _, a := range p.Args {
		if !strings.HasPrefix(a, knobsEnv+"=") {
			args = append(args, a)
		}
	}
	var pins []string
	for _, k := range c.Knobs {
		if k.AtDefault() {
			continue
		}
		pins = append(pins, k.Flag+"="+k.Value)
	}
	v := strings.Join(pins, ",")
	if v == "" {
		v = "off"
	}
	p.Args = append(args, knobsEnv+"="+v)
	return p
}

// stripKnobPlanArg returns a clone of p without its MANGOSIM_KNOBS argument, so
// a shrink candidate's knobPlan can write the argument it ran with. Every
// such argument goes, as setKnobs reads the last.
func stripKnobPlanArg(p *host.Plan) *host.Plan {
	out := p.Clone()
	args := make([]string, 0, len(out.Args))
	for _, a := range out.Args {
		if !strings.HasPrefix(a, knobsEnv+"=") {
			args = append(args, a)
		}
	}
	out.Args = args
	return out
}
