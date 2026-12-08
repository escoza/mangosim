package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// A plan of a sim.Run scenario (target sim:<name>, what a MANGOSIM_SHRINK
// shrink writes) in MANGOSIM_PLAN is refused by mangosim exec, naming the way
// to run it, instead of running its kill against an exec test; the same plan
// with an exec target still loads.
func TestExecRefusesSimPlan(t *testing.T) {
	dir := t.TempDir()
	write := func(target string) string {
		p := &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Target: target, Seed: 3, Faults: []host.FaultEvent{}}
		f := filepath.Join(dir, strings.ReplaceAll(target, ":", "_")+".json")
		if err := os.WriteFile(f, p.Marshal(), 0o644); err != nil {
			t.Fatal(err)
		}
		return f
	}
	sim := write("sim:kv-buggy")
	_, err := execOptions(func(k string) string { return map[string]string{"MANGOSIM_PLAN": sim}[k] })
	if err == nil || !strings.Contains(err.Error(), `the plan of the sim.Run scenario "kv-buggy"`) || !strings.Contains(err.Error(), "go test") {
		t.Fatalf("sim plan under exec: err %v, want the sim.Run refusal", err)
	}
	ex := write("exec:TestX")
	if _, err := execOptions(func(k string) string { return map[string]string{"MANGOSIM_PLAN": ex}[k] }); err != nil {
		t.Fatalf("exec plan: %v", err)
	}
}
