package host

import (
	"reflect"
	"testing"
)

// configFieldHome is the golden map of every Config field's half: RunSpec, the
// identity (a setting that can change the trace of a run that finishes), or
// Harness, bounds, observation and engine speed — the criterion runspec.go's and
// harness.go's docs state once. TestConfigSplit fails on a dropped, stale,
// top-level or misclassified field, in both directions.
var configFieldHome = map[string]string{
	"Seed": "RunSpec", "Nodes": "RunSpec", "Args": "RunSpec", "StopAt": "RunSpec",
	"Net": "RunSpec", "Kills": "RunSpec", "RandKills": "RunSpec", "RandKillWindow": "RunSpec",
	"Pauses": "RunSpec", "ClockSteps": "RunSpec", "SlowDisks": "RunSpec", "DiskFaults": "RunSpec",
	"SlowIOs": "RunSpec", "Disk": "RunSpec", "DiskPicks": "RunSpec", "Servers": "RunSpec",
	"RandFaults": "RunSpec", "FaultFrom": "RunSpec", "FaultTo": "RunSpec", "FaultMix": "RunSpec",
	"Plan": "RunSpec", "TraceSched": "RunSpec", "Sched": "RunSpec", "NetSched": "RunSpec",
	"Yield": "RunSpec", "ClockCharge": "RunSpec", "ClockStep": "RunSpec", "ClockPhase": "RunSpec", "Epoch": "RunSpec", "SpinYield": "RunSpec",
	"Liveness": "RunSpec", "Supervisor": "RunSpec", "Branch": "RunSpec", "Env": "RunSpec",
	"MemPages": "RunSpec", "Files": "RunSpec", "StrictUnsupported": "RunSpec", "Arm": "RunSpec",
	"Argv0": "RunSpec", "Crash": "RunSpec",
	"WallClockLeak": "Harness", "Interpreter": "Harness", "Prof": "Harness",
	"Fast": "Harness", "GuestProf": "Harness", "Wakes": "Harness",
	"Ctx": "Harness", "WallLimit": "Harness", "WallLimitCalls": "Harness", "Watchdog": "Harness",
	"watchdogCPU": "Harness", "Compiler": "Harness", "DiskTap": "Harness", "leakHook": "Harness",
}

// TestConfigSplit pins Config's shape — exactly the two embedded value
// structs RunSpec and Harness, no top-level field — and every field's half against
// configFieldHome, both directions: a field the map lacks, a map entry no
// field backs, and a field sitting in the other half all fail.
func TestConfigSplit(t *testing.T) {
	rt := reflect.TypeOf(Config{})
	if rt.NumField() != 2 {
		t.Fatalf("Config has %d fields, want exactly the two embedded halves "+
			"RunSpec and Harness and no top-level field", rt.NumField())
	}
	homes := map[string]string{}
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		if !f.Anonymous || f.Type.Kind() != reflect.Struct {
			t.Errorf("Config.%s is a named or non-struct field; Config holds "+
				"only the embedded value halves", f.Name)
			continue
		}
		for j := 0; j < f.Type.NumField(); j++ {
			name := f.Type.Field(j).Name
			if half, ok := homes[name]; ok {
				t.Errorf("Config.%s is a field of both %s and %s", name, half, f.Name)
				continue
			}
			homes[name] = f.Name
		}
	}
	for name, want := range configFieldHome {
		got, ok := homes[name]
		if !ok {
			t.Errorf("configFieldHome lists %q, which is no field of RunSpec or "+
				"Harness; remove the stale entry", name)
			continue
		}
		if got != want {
			t.Errorf("Config.%s sits in %s, want %s (configFieldHome)", name, got, want)
		}
	}
	for name, got := range homes {
		if _, ok := configFieldHome[name]; !ok {
			t.Errorf("Config.%s (in %s) is missing from configFieldHome; "+
				"classify it", name, got)
		}
	}
	if len(homes) != 54 {
		t.Errorf("RunSpec and Harness hold %d fields together, want 54", len(homes))
	}
}
