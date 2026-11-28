package main

import (
	"strings"
	"testing"

	"github.com/hashicorp/memberlist"
)

// wrapper reads the Incarnation and State after the embedded Node, not Node.State, and
// stateWord accepts only what memberlist v0.7.0 sets before each callback.
// The behaviour guard for the real library layout is TestLeaveState in the
// adapter package (scenario runs); this pins the mirror's own arithmetic.
func TestStateWord(t *testing.T) {
	for _, st := range []memberlist.NodeStateType{memberlist.StateAlive, memberlist.StateSuspect, memberlist.StateDead, memberlist.StateLeft, 7} {
		m := nodeStateMirror{Node: memberlist.Node{Name: "node4", State: memberlist.StateAlive}, Incarnation: 5, State: st}
		if got := wrapper(&m.Node); got.State != st || got.Incarnation != 5 {
			t.Fatalf("wrapper = %v inc %d, want the wrapper's %v inc 5 (Node.State is alive)", got.State, got.Incarnation, st)
		}
	}
	for _, c := range []struct {
		kind string
		st   memberlist.NodeStateType
		want string // "" = refused
	}{
		{"leave", memberlist.StateLeft, "left"},
		{"leave", memberlist.StateDead, "dead"},
		{"leave", memberlist.StateAlive, ""},
		{"leave", memberlist.StateSuspect, ""},
		{"leave", 7, ""},
		{"join", memberlist.StateAlive, "alive"},
		{"join", memberlist.StateDead, ""},
		{"update", memberlist.StateAlive, "alive"},
		{"update", memberlist.StateLeft, ""},
		{"update", -1, ""},
	} {
		got, err := stateWord(c.kind, c.st)
		if got != c.want || (c.want == "") != (err != nil) {
			t.Fatalf("stateWord(%s, %d) = %q, %v; want %q", c.kind, int(c.st), got, err, c.want)
		}
		if err != nil && !strings.Contains(err.Error(), "mirror does not match") {
			t.Fatalf("stateWord(%s, %d) error %q does not name the mirror", c.kind, int(c.st), err)
		}
	}
}

// TestParseScenarioFlags pins that parse accepts every flag raftguest/scenario
// passes to each node (-getput, -read, -client-stop, -dump) and ignores it, so
// `mangosim sweep -target memberlist -getput` does not fail every node at start.
func TestParseScenarioFlags(t *testing.T) {
	for _, args := range [][]string{
		{"-getput"},
		{"-getput", "-read", "lease", "-client-stop", "5s", "-dump", "x"},
		{"-id", "2", "-role", "client", "-getput"},
	} {
		if _, err := parse(args); err != nil {
			t.Fatalf("parse(%q) = %v; want the scenario flags accepted and ignored", args, err)
		}
	}
	if _, err := parse([]string{"-getput=maybe"}); err == nil {
		t.Fatal("parse(-getput=maybe) = nil error; want a bool parse error")
	}
	if _, err := parse([]string{"-nosuchflag"}); err == nil {
		t.Fatal("parse(-nosuchflag) = nil error; unknown flags must still fail")
	}
}
