package host

import (
	"reflect"
	"testing"
)

// simGroups names Sim's nine value-struct groups (the plan document,
// PR-2): the field on Sim and the value struct
// type it must have.
var simGroups = map[string]string{
	"clk":   "simClock",
	"dfw":   "simFaultWins",
	"prof":  "simProf",
	"sup":   "simSup",
	"br":    "simBranch",
	"fp":    "simFast",
	"procs": "simProcs",
	"mem":   "simMem",
	"wch":   "simWatch",
}

// simFlat allowlists Sim's flat engine-core fields (the field map of the
// step 13 plan): cfg is judged on its own, every group field through
// simGroups, and anything else must be listed here or the regrouping has
// drifted.
var simFlat = map[string]bool{
	"now": true, "seq": true, "evq": true, "nodes": true, "byName": true,
	"lis": true, "udps": true, "udpLast": true, "connID": true, "trace": true,
	"schedRng": true, "netRng": true, "planRng": true, "legacyPlanRng": true, "netSched": true, "parts": true,
	"netDropRng": true, "netLossRng": true, "netResetRng": true, "udpLossRng": true, "udpReorderRng": true, "udpDupRng": true,
	"rt": true, "mod": true, "info": true, "comp": true, "ctx": true,
	"steps": true, "wall0": true, "events": true, "disks": true,
	"diskFaults": true, "leader": true, "pcg": true, "done": true,
	"unsup": true, "emul": true, "arm": true, "stopped": true, "wk": true,
	"powerLoss": true, "schedChaosRng": true, "yieldRng": true, "live": true,
	"crash": true, // the crash scope (crashscope.go): nil until a crash_arm; a run that opened one refuses a snapshot (crashSnapshotErr), so no clone copies it
}

// TestSimStateShape pins the grouping of Sim's fields: every field is cfg,
// one of the nine group fields of simGroups (a value struct of exactly the
// named type), or on the simFlat allowlist. It fails both ways: a field
// nothing lists (added flat, or moved out of a group without a new home),
// and a listed field or group that no longer exists.
func TestSimStateShape(t *testing.T) {
	typ := reflect.TypeOf(Sim{})
	have := map[string]bool{}
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		have[f.Name] = true
		if f.Name == "cfg" {
			continue
		}
		if want, ok := simGroups[f.Name]; ok {
			if f.Type.Kind() != reflect.Struct || f.Type.Name() != want {
				t.Errorf("Sim.%s has type %s, want the value struct %s", f.Name, f.Type, want)
			}
			continue
		}
		if simFlat[f.Name] {
			continue
		}
		t.Errorf("Sim.%s is neither cfg, a group of simGroups nor on the simFlat allowlist; put it in a group (and keep simCloneShared's claims true) or allowlist it here", f.Name)
	}
	for name := range simFlat {
		if !have[name] {
			t.Errorf("simFlat lists %q, which is not a Sim field; remove the stale entry", name)
		}
	}
	for name := range simGroups {
		if !have[name] {
			t.Errorf("simGroups lists %q, which is not a Sim field; remove the stale entry", name)
		}
	}
	if len(simGroups) != 9 {
		t.Errorf("simGroups has %d entries, want the nine groups of the step 13 field map", len(simGroups))
	}
}
