package scenario

import (
	"slices"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"
)

// -restart-delay, -restart-max and -restart-interval are refused without
// -restart-on-exit and below 0, like the -liveness-at/-liveness-bound pair.
func TestRestartFlagsRequireEnable(t *testing.T) {
	for _, args := range [][]string{
		{"-restart-delay", "1s"},
		{"-restart-max", "2"},
		{"-restart-interval", "2s"},
		{"-restart-on-exit", "-restart-delay", "-1s"},
		{"-restart-on-exit", "-restart-max", "-1"},
		{"-restart-on-exit", "-restart-interval", "-1s"},
	} {
		if _, err := parseLive(args...); err == nil {
			t.Errorf("%v: no error", args)
		}
	}
	if _, err := parseLive("-restart-on-exit", "-restart-delay", "1s", "-restart-max", "2", "-restart-interval", "2s"); err != nil {
		t.Fatal(err)
	}
}

// The restart flags round-trip through sim.Args and ReplayCommand and are
// absent when off — including sub-second intervals, so ReplayCommand's
// guard is > 0, not > 1s, and Args' own guard needs -restart-on-exit;
// Config carries the policy with the defaults applied, nil when off, and a
// plan's policy wins.
func TestOptionArgsRestart(t *testing.T) {
	if a := strings.Join(sim.Args(sim.Defaults()), " ") + ReplayCommand(1, sim.Defaults(), GuestWithSched(false)); strings.Contains(a, "restart") {
		t.Fatalf("default args carry the supervisor: %s", a)
	}
	if c := Config(1, sim.Defaults()); c.Supervisor != nil {
		t.Fatalf("off: supervisor %+v", c.Supervisor)
	}
	for _, tc := range []struct {
		args []string
		want host.SupervisorSpec
	}{
		{[]string{"-restart-on-exit"}, host.SupervisorSpec{Delay: host.Dur(500 * time.Millisecond), Max: 1}},
		{[]string{"-restart-on-exit", "-restart-delay", "2s", "-restart-max", "3"}, host.SupervisorSpec{Delay: host.Dur(2 * time.Second), Max: 3}},
		{[]string{"-restart-on-exit", "-restart-interval", "2s"}, host.SupervisorSpec{Delay: host.Dur(500 * time.Millisecond), Max: 1, Interval: host.Dur(2 * time.Second)}},
		{[]string{"-restart-on-exit", "-restart-interval", "500ms"}, host.SupervisorSpec{Delay: host.Dur(500 * time.Millisecond), Max: 1, Interval: host.Dur(500 * time.Millisecond)}},
		{[]string{"-restart-on-exit", "-restart-delay", "2s", "-restart-max", "3", "-restart-interval", "1ns"}, host.SupervisorSpec{Delay: host.Dur(2 * time.Second), Max: 3, Interval: host.Dur(1)}},
		{[]string{"-restart-on-exit", "-restart-delay", "2s", "-restart-max", "3", "-restart-interval", "4s"}, host.SupervisorSpec{Delay: host.Dur(2 * time.Second), Max: 3, Interval: host.Dur(4 * time.Second)}},
	} {
		o, err := parseLive(tc.args...)
		if err != nil {
			t.Fatal(err)
		}
		a := sim.Args(o)
		back, err := parseLive(a...)
		if err != nil {
			t.Fatal(err)
		}
		if back.RestartOnExit != o.RestartOnExit || back.RestartDelay != o.RestartDelay || back.RestartMax != o.RestartMax || back.RestartInterval != o.RestartInterval {
			t.Errorf("%v: round trip %v gave %v %v %v %v", tc.args, a, back.RestartOnExit, back.RestartDelay, back.RestartMax, back.RestartInterval)
		}
		if rc := ReplayCommand(1, o, GuestWithSched(false)); !strings.Contains(rc, " "+strings.Join(tc.args, " ")) {
			t.Errorf("replay command %q lacks %v", rc, tc.args)
		}
		if c := Config(1, o); c.Supervisor == nil || *c.Supervisor != tc.want {
			t.Errorf("%v: Config supervisor %+v, want %+v", tc.args, c.Supervisor, tc.want)
		}
	}
	o := sim.Defaults()
	o.Plan = &host.Plan{Supervisor: &host.SupervisorSpec{Delay: host.Dur(time.Second), Max: 2, Interval: host.Dur(3 * time.Second)}}
	if c := Config(1, o); c.Supervisor == nil || *c.Supervisor != (host.SupervisorSpec{Delay: host.Dur(time.Second), Max: 2, Interval: host.Dur(3 * time.Second)}) {
		t.Errorf("plan policy: %+v", c.Supervisor)
	}
	if !slices.Contains(sim.Args(sim.RaftOptions{RestartOnExit: true}), "-restart-on-exit") {
		t.Error("sim.Args drops -restart-on-exit")
	}
	// The sub-flags need their enabler: an options struct built by hand
	// (not by parseLive, whose validate refuses these) must not carry them.
	if a := sim.Args(sim.RaftOptions{RestartInterval: 2 * time.Second}); slices.Contains(a, "-restart-interval") {
		t.Errorf("sim.Args carries -restart-interval without -restart-on-exit: %v", a)
	}
	if a := sim.Args(sim.RaftOptions{RestartMax: 2}); slices.Contains(a, "-restart-max") {
		t.Errorf("sim.Args carries -restart-max without -restart-on-exit: %v", a)
	}
}
