package driver

import (
	"io"
	"slices"
	"testing"

	"go.escoza.com/mangosim/sim"
)

// Parse starts from sim.Defaults(): with no target defaults and no command
// line, the parsed options write the same Args as Defaults(). The opts helper
// of TestMainLineFormats reads Parse itself, so it cannot see Parse starting
// from a zero RaftOptions.
func TestParseStartsFromDefaults(t *testing.T) {
	tg := fakeTarget(false, false)
	tg.Defaults = nil
	c, err := Parse(tg, nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	got, want := sim.Args(c.O), sim.Args(sim.Defaults())
	if !slices.Equal(got, want) {
		t.Fatalf("Parse with no defaults and no args: Args %q, want Defaults()'s %q", got, want)
	}
}
