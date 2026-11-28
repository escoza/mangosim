package raftcmd

import (
	"strings"
	"testing"

	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"
)

// A -swarm run on a guest that is not known (the zero Guest) must fail with an
// operation-prefixed error, not print an empty swarm line.
func TestSwarmLineUnknownGuest(t *testing.T) {
	o := sim.Defaults()
	o.Swarm = true
	line, err := swarmLine(7, o, scenario.Guest{})
	if err == nil || line != "" {
		t.Fatalf("zero Guest: line=%q err=%v, want an error", line, err)
	}
	if !strings.HasPrefix(err.Error(), "raftsim: resolve swarm draw for seed 7: ") || !strings.Contains(err.Error(), "needs the guest") {
		t.Fatalf("error %q lacks the operation prefix or the cause", err)
	}
}

func TestSwarmLine(t *testing.T) {
	o := sim.Defaults()
	if line, err := swarmLine(7, o, scenario.Guest{}); line != "" || err != nil {
		t.Fatalf("no -swarm: line=%q err=%v, want neither", line, err)
	}
	o.Swarm = true
	g := scenario.GuestWithSched(false)
	line, err := swarmLine(7, o, g)
	if err != nil {
		t.Fatalf("known guest: line=%q err=%v", line, err)
	}
	// The line is the seed's draw, not the base options a user passed.
	ro, _, err := scenario.Resolve(7, o, g)
	if err != nil {
		t.Fatal(err)
	}
	if want := "swarm: " + strings.Join(sim.Args(ro), " "); line != want {
		t.Fatalf("known guest: line=%q, want the draw %q", line, want)
	}
	if base := "swarm: " + strings.Join(sim.Args(o), " "); line == base {
		t.Fatalf("seed 7's draw prints the base options %q: the test cannot tell them apart", base)
	}
}

// The sweep line shows liveness-inconclusive runs (no verdict) without
// RAFTSIM_WARN, and stays unchanged for a sweep without -liveness.
func TestLivenessSummary(t *testing.T) {
	for _, tc := range []struct {
		on    bool
		seeds []uint64
		want  string
	}{
		{false, nil, ""},
		{true, nil, " liveness_inconclusive=0 []"},
		{true, []uint64{3, 9}, " liveness_inconclusive=2 [3 9]"},
		{false, []uint64{3}, " liveness_inconclusive=1 [3]"},
	} {
		if got := livenessSummary(tc.on, tc.seeds); got != tc.want {
			t.Errorf("livenessSummary(%v, %v) = %q, want %q", tc.on, tc.seeds, got, tc.want)
		}
	}
}

// parseSweep reads -sweep: strict "a:b" (still no order check). Trailing text
// after the second number (an Sscanf leftover that used to be ignored, e.g.
// "5:7x") is a typo and is refused.
func TestParseSweep(t *testing.T) {
	for _, tc := range []struct {
		in   string // the -sweep flag value as written
		a, b uint64 // the parsed first and last seed when want is ""
		want string // exact error; "" = ok
	}{
		{in: "5:7", a: 5, b: 7},
		{in: "05:07", a: 5, b: 7},
		{in: "5", want: `bad -sweep: bad seed range "5" (want a:b)`},
		{in: "5:7x", want: `bad -sweep: bad seed range "5:7x" (want a:b)`},
	} {
		a, b, err := parseSweep(tc.in)
		if tc.want == "" {
			if err != nil || a != tc.a || b != tc.b {
				t.Errorf("parseSweep(%q) = %d, %d, %v; want %d, %d, nil", tc.in, a, b, err, tc.a, tc.b)
			}
			continue
		}
		if err == nil || err.Error() != tc.want {
			t.Errorf("parseSweep(%q) err = %v; want %q", tc.in, err, tc.want)
		}
	}
}
