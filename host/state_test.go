package host

import (
	"maps"
	"reflect"
	"slices"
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
	// the crashtest.Setup holds (arm.go): four plain values, and the open holds, which clone copies
	"setupHolds": true, "setupNext": true, "setupHeld": true, "setupCalls": true, "setupBreak": true,
	// the TempDir-cleanup holds (arm.go): the open holds, which clone copies, and the id counter
	"cleanupHolds": true, "cleanupNext": true,
	// the fake's no-socket send record (udpnomatch.go): the run's count and last address, which result() reads
	"udpMissN": true, "udpMissLast": true,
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

// simGroupMembers lists, per value struct of simGroups, the names of the
// struct's fields: the members of each of Sim's nine group structs. Where
// simGroups pins only a group field's type name (TestSimStateShape), this
// pins what each group holds, checked both ways by TestSimGroupMembers, so
// a field cannot move between groups (memPeak out of simMem into simWatch)
// without its name moving in the golden row of the group it now belongs
// to. When a field is added, moved or dropped in state.go, edit the row of
// the group it belongs to in the same commit; the set of names is pinned,
// not their order.
var simGroupMembers = map[string][]string{
	"simClock":     {"monoOff", "realOff", "compSkew", "clockRng", "realEpoch", "realPhase"},
	"simFaultWins": {"slowEnd", "slowIOEnd", "dfOpen", "dfIno", "dfPath"},
	"simProf":      {"pacc", "pcat", "plast", "pcalls"},
	"simSup":       {"sup", "supervised", "supBegin"},
	"simBranch":    {"brDone", "capture", "pendingSeed", "waitFrom", "waitNode", "waitTag"},
	"simFast":      {"sha", "fastCalls", "fastBytes"},
	"simProcs":     {"procs", "childMods"},
	"simMem":       {"memCapHit", "memPeak"},
	"simWatch":     {"wallEnd", "wallHit", "wd", "sw"},
}

// TestSimGroupMembers pins the members of each of the nine group structs
// TestSimStateShape names: for every Sim field simGroups lists, the struct
// of that name holds exactly the fields its simGroupMembers row lists,
// both ways, so a field cannot move between groups without its golden row
// moving with it. The order of fields is not pinned, and neither is what
// TestSimStateShape already judges (a group field's presence on Sim and
// its type name); every drift is listed, not only the first.
func TestSimGroupMembers(t *testing.T) {
	typ := reflect.TypeOf(Sim{})
	for _, fname := range slices.Sorted(maps.Keys(simGroups)) {
		want := simGroups[fname]
		sf, ok := typ.FieldByName(fname)
		if !ok {
			continue // a group field Sim does not have: TestSimStateShape reports it
		}
		fields, ok := simGroupMembers[want]
		if !ok {
			t.Errorf("simGroups gives Sim.%s the type %s, which has no simGroupMembers row; add one listing the struct's fields", fname, want)
			continue
		}
		if sf.Type.Kind() != reflect.Struct || sf.Type.Name() != want {
			t.Errorf("Sim.%s has type %s, want the value struct %s", fname, sf.Type, want)
			continue
		}
		listed := map[string]bool{}
		for _, n := range fields {
			listed[n] = true
		}
		have := map[string]bool{}
		for i := 0; i < sf.Type.NumField(); i++ {
			n := sf.Type.Field(i).Name
			have[n] = true
			if !listed[n] {
				t.Errorf("%s.%s is not in simGroupMembers: list it under the group it belongs to", want, n)
			}
		}
		for _, n := range fields {
			if !have[n] {
				t.Errorf("simGroupMembers lists %s.%s, which the struct does not have: remove the stale entry or move it to its new group", want, n)
			}
		}
	}
	known := map[string]bool{}
	for _, want := range simGroups {
		known[want] = true
	}
	for _, name := range slices.Sorted(maps.Keys(simGroupMembers)) {
		if !known[name] {
			t.Errorf("simGroupMembers has a row for %s, which no simGroups value names; remove it", name)
		}
	}
}
