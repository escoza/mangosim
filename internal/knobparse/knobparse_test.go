package knobparse

import (
	"slices"
	"testing"
)

// TestParse: Parse accepts every well-formed MANGOSIM_KNOBS value (empty,
// off, draw, a pin list in list order, a leading draw over pins, a pin with
// a leading-zero value, which Atoi reads as its int) and refuses every
// malformed or look-alike one with the exact whole message: a separator-only
// or empty token, a trailing comma, draw anywhere but first, a token without
// "=", a name that is empty or carries whitespace, a value that is not an
// int or overflows, a name pinned twice, and the case look-alikes off, draw
// and OFF, none of which is a token of the grammar.
func TestParse(t *testing.T) {
	for _, tc := range []struct {
		v       string // MANGOSIM_KNOBS value passed to Parse
		draw    bool   // want Mode.Draw
		pins    []Pin  // want Mode.Pins, in list order; nil when there are none
		wantErr string // whole error string, or "" when accepted
	}{
		{"", false, nil, ""},
		{"off", false, nil, ""},
		{"draw", true, nil, ""},
		{"a=1", false, []Pin{{Name: "a", Value: 1}}, ""},
		{"b=20,a=1", false, []Pin{{Name: "b", Value: 20}, {Name: "a", Value: 1}}, ""},
		{"draw,a=1,b=-3", true, []Pin{{Name: "a", Value: 1}, {Name: "b", Value: -3}}, ""},
		{"a=01", false, []Pin{{Name: "a", Value: 1}}, ""},

		{",", false, nil, `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: ","`},
		{"a=1,,b=2", false, nil, `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "a=1,,b=2"`},
		{"a=1,", false, nil, `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "a=1,"`},
		{"draw,", false, nil, `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "draw,"`},
		{"a=1,draw", false, nil, `knob: MANGOSIM_KNOBS: draw comes first, before the pins: "a=1,draw"`},
		{"draw,draw", false, nil, `knob: MANGOSIM_KNOBS: draw comes first, before the pins: "draw,draw"`},
		{"off,a=1", false, nil, `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "off,a=1"`},
		{"=1", false, nil, `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "=1"`},
		{"a", false, nil, `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "a"`},
		{"a=x", false, nil, `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "a=x"`},
		{"a=99999999999999999999", false, nil, `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "a=99999999999999999999"`},
		{"a=1,a=2", false, nil, `knob: MANGOSIM_KNOBS: a pinned twice, to 1 and 2`},
		{"a=1,a=1", false, nil, `knob: MANGOSIM_KNOBS: a pinned twice, to 1 and 1`},
		{"a=1,b=2,a=1", false, nil, `knob: MANGOSIM_KNOBS: a pinned twice, to 1 and 1`},
		{" a=1", false, nil, `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: " a=1"`},
		{"a=1 ", false, nil, `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "a=1 "`},
		{"\ta=1", false, nil, `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "\ta=1"`},
		{"a=1\t", false, nil, `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "a=1\t"`},
		{"off ", false, nil, `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "off "`},
		{"draw ", false, nil, `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "draw "`},
		{"OFF", false, nil, `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "OFF"`},
		{"Draw", false, nil, `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "Draw"`},
	} {
		m, err := Parse(tc.v)
		gotErr := ""
		if err != nil {
			gotErr = err.Error()
		}
		if gotErr != tc.wantErr {
			t.Errorf("Parse(%q) error = %q, want %q", tc.v, gotErr, tc.wantErr)
		}
		if m.Draw != tc.draw || !slices.Equal(m.Pins, tc.pins) {
			t.Errorf("Parse(%q) = draw %v, pins %v; want draw %v, pins %v", tc.v, m.Draw, m.Pins, tc.draw, tc.pins)
		}
		if tc.pins == nil && m.Pins != nil {
			t.Errorf("Parse(%q) pins = %v, want nil when there are none", tc.v, m.Pins)
		}
	}
}
