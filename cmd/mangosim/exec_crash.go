package main

import (
	"bufio"
	"bytes"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/trace"
)

// The crash helper under mangosim exec (docs/exec.md "Crash and recover"):
// a test that calls crashtest.CrashRecover runs its write under a crash
// scope, and the host crashes the scope's directory at a disk op the seed
// picks (execCrashMode). The crash-point is an injected fault under every
// profile, none included, so a failing run that has one gets the faults-off
// baseline (run CrashOff) and is fault-fail when that passes (runOne), and
// its plan file holds the point (writeExecTrace).

// execGuestEnv is every variable of the caller's environment that reaches
// the guest when it is set (planGuest), and that a plan replay line repeats
// from the recorded environment (replayEnvPrefix): the examples' demo
// switch, and package knob's, which turns the per-seed draws of a library's
// tunables on and pins values. The guest's environment is otherwise exactly
// PWD, TMPDIR, HOME and ZONEINFO (docs/exec.md "The guest's disk and environment").
var execGuestEnv = []string{"MANGOSIM_DEMO_BUG", "MANGOSIM_KNOBS"}

// crashPowerLoss is the text of a crash scope's power-loss trace line
// before its op numbers (trace.FmtCrashScopePowerLoss).
var crashPowerLoss, _, _ = strings.Cut(trace.FmtCrashScopePowerLoss, "%d")

// crashNote is the crash helper's power loss in run r, "power loss after
// disk op 17 of 212" (several scopes: joined by ", "), or "" when r
// injected no crash-point. The op is the injected event's (r.OpFaults, the
// record the plan file holds); the count after "of" is read from the
// trace's power-loss line for that op, and left out when no line has it.
func crashNote(r *host.Result) string {
	_, verb, _ := strings.Cut(crashPowerLoss, "crash scope: ")
	var notes []string
	for _, f := range r.OpFaults {
		if f.Kind != host.FCrashPoint {
			continue
		}
		k := strconv.Itoa(f.Op)
		note := verb + k
		sc := bufio.NewScanner(bytes.NewReader(r.Trace))
		sc.Buffer(nil, 1<<24)
		for sc.Scan() {
			if _, rest, ok := strings.Cut(sc.Text(), crashPowerLoss+k+" of "); ok {
				note += " of " + rest
				break
			}
		}
		notes = append(notes, note)
	}
	return strings.Join(notes, ", ")
}

// crashArmed is the text of a crash scope's armed trace line before its
// directory (trace.FmtCrashScopeArmed).
var crashArmed, _, _ = strings.Cut(trace.FmtCrashScopeArmed, "%s")

// unreachedPoints is what a MANGOSIM_PLAN run r never reached of its plan:
// each crash-point event of the plan (o.fullPlan) that the run injected no
// crash-point at (r.OpFaults holds none at its op on its node), as "plan
// event 1 (crash-point at disk op 17)", in plan order. The op is a candidate
// number over the run's crash scopes, so a scope that counts fewer
// candidates than when the plan was recorded (the store changed its writes)
// ends before the point: "crash scope: no crash" in the trace, and nothing
// else said so before this. nil when the run is no plan replay, injected
// every crash-point of its plan, or opened no crash scope (a test that does
// not call the helper reaches no plan's point, which says nothing about the
// plan). It changes no class: the verdict is the run's.
func unreachedPoints(o *execOpts, r *host.Result) []string {
	if o.fullPlan == nil || r == nil || !bytes.Contains(r.Trace, []byte(crashArmed)) {
		return nil
	}
	var miss []string
	for _, e := range o.fullPlan.Faults {
		if e.Kind == host.FCrashPoint && !crashInjected(r.OpFaults, e) {
			miss = append(miss, fmt.Sprintf("plan event %d (%s at disk op %d)", e.ID, e.Kind, e.Op))
		}
	}
	return miss
}

// crashInjected reports whether ops, a run's injected op faults, holds a
// crash-point at e's op on e's node: the match the host's crashPlanned
// makes when it takes the scope's image.
func crashInjected(ops []host.FaultEvent, e host.FaultEvent) bool {
	for _, f := range ops {
		if f.Kind == host.FCrashPoint && f.Op == e.Op && slices.Equal(f.Nodes, e.Nodes) {
			return true
		}
	}
	return false
}
