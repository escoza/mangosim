// Package knobparse parses the MANGOSIM_KNOBS value: the one grammar (off,
// draw, and name=<int> pins with an optional leading draw) that package
// mangosim/knob resolves its tunables by and cmd/mangosim reads a plan's
// pins with. It imports only the standard library, so the guest side of
// mangosim/knob and the host side of cmd/mangosim build it alike.
package knobparse

import (
	"fmt"
	"strconv"
	"strings"
)

// Var is the environment variable whose value Parse reads: MANGOSIM_KNOBS.
// Package knob and cmd/mangosim name it in every error text and guest
// panic, so they share this one declaration.
const Var = "MANGOSIM_KNOBS"

// Pin is one name=<int> entry from MANGOSIM_KNOBS.
type Pin struct {
	Name  string // tunable name; non-empty and trimmed of surrounding whitespace
	Value int    // the pinned int; name=0 pins to 0, so 0 is a real pin, not "unset"
}

// Mode is a parsed MANGOSIM_KNOBS value.
type Mode struct {
	Draw bool  // true when a leading "draw" token draws every unpinned tunable; false = defaults
	Pins []Pin // pinned entries in list order, unique by Name; nil when there are none
}

// Parse parses v, the value of MANGOSIM_KNOBS, or returns an error
// "knob: MANGOSIM_KNOBS: ..." naming what it refused. "" and off draw and
// pin nothing; a first token draw draws every knob the rest does not pin;
// every other token is a pin, name=<int>.
func Parse(v string) (Mode, error) {
	var m Mode
	if v == "" || v == "off" {
		return m, nil
	}
	seen := make(map[string]int)
	for i, tok := range strings.Split(v, ",") {
		if tok == "draw" {
			if i != 0 {
				return Mode{}, fmt.Errorf("knob: %s: draw comes first, before the pins: %q", Var, v)
			}
			m.Draw = true
			continue
		}
		name, val, ok := strings.Cut(tok, "=")
		n, err := strconv.Atoi(val)
		if !ok || err != nil || name == "" || name != strings.TrimSpace(name) {
			return Mode{}, fmt.Errorf("knob: %s: want off, draw or name=<int>: %q", Var, v)
		}
		if old, ok := seen[name]; ok {
			return Mode{}, fmt.Errorf("knob: %s: %s pinned twice, to %d and %d", Var, name, old, n)
		}
		seen[name] = n
		m.Pins = append(m.Pins, Pin{Name: name, Value: n})
	}
	return m, nil
}
