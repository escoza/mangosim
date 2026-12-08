package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"
)

// TestShrinkPlanV1NoteOnce: completed `mangosim shrink -exec` and
// `mangosim shrink -plan` runs on a version 1 plan print host.PlanNoteV1
// exactly once on stderr (from the start plan, never a second time on the
// shrunk plan's read-back), keep it off stdout, leave every other output
// byte-identical, and keep version 1 in the written shrunk plan.
func TestShrinkPlanV1NoteOnce(t *testing.T) {
	want := "mangosim shrink: warning: " + string(host.PlanNoteV1) + "\n"
	readPlan := func(t *testing.T, path string) *host.Plan {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		p, _, err := host.ParsePlan(b)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	writeVer := func(t *testing.T, path string, p *host.Plan, v int) {
		t.Helper()
		q := p.Clone()
		q.Version = v
		if err := os.WriteFile(path, q.Marshal(), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("shrink -exec", func(t *testing.T) {
		rec := crashTraceUnder(t, map[string]string{})
		p := readPlan(t, rec.FaultPlan)
		shrunk := filepath.Join(t.TempDir(), "shrunk.json")
		run := func(v int) (string, string, int) {
			t.Helper()
			writeVer(t, rec.FaultPlan, p, v)
			var so, se bytes.Buffer
			if rc := shrinkCmd([]string{"-exec", rec.Trace, "-budget", "2", "-o", shrunk}, &so, &se); rc != 0 {
				t.Fatalf("v%d: shrink -exec rc=%d\nstdout:\n%s\nstderr:\n%s", v, rc, so.String(), se.String())
			}
			return so.String(), se.String(), readPlan(t, shrunk).Version
		}
		so1, se1, ver1 := run(1)
		so2, se2, ver2 := run(2)
		if got := strings.Count(se1, want); got != 1 {
			t.Errorf("v1 stderr has %d PlanNoteV1 line(s), want 1\nstderr:\n%s", got, se1)
		}
		if strings.Contains(so1, string(host.PlanNoteV1)) || strings.Contains(se2, string(host.PlanNoteV1)) {
			t.Errorf("unexpected PlanNoteV1 in v1 stdout or v2 stderr\nso1:\n%s\nse2:\n%s", so1, se2)
		}
		if ver1 != 1 || ver2 != 2 {
			t.Errorf("shrunk plan versions = (%d, %d), want (1, 2)", ver1, ver2)
		}
		if se1 != want+se2 {
			t.Errorf("v1 stderr != want + v2 stderr\nv1:\n%s\nv2:\n%s", se1, se2)
		}
		if so1 != so2 {
			t.Errorf("v1 stdout != v2 stdout\nv1:\n%s\nv2:\n%s", so1, so2)
		}
	})

	t.Run("shrink -plan", func(t *testing.T) {
		wasmPath, wasm := buildRaft(t)
		base := sim.Defaults()
		base.Swarm, base.Bugs = true, "nosync"
		start, err := scenario.PlanFor(2, base, scenario.GuestOf(wasm))
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		in, out := filepath.Join(dir, "faults.json"), filepath.Join(dir, "shrunk.json")
		wallRE := regexp.MustCompile(`wall \S+,`)
		run := func(v int) (string, string, int) {
			t.Helper()
			writeVer(t, in, start, v)
			var so, se bytes.Buffer
			args := []string{"-wasm", wasmPath, "-plan", in, "-budget", "2", "-q", "-unrandomise=false", "-merge=false", "-o", out}
			if rc := shrinkCmd(args, &so, &se); rc != 0 {
				t.Fatalf("v%d: shrink -plan rc=%d\nstdout:\n%s\nstderr:\n%s", v, rc, so.String(), se.String())
			}
			return so.String(), se.String(), readPlan(t, out).Version
		}
		so1, se1, ver1 := run(1)
		so2, se2, ver2 := run(2)
		if got := strings.Count(se1, want); got != 1 {
			t.Errorf("v1 stderr has %d PlanNoteV1 line(s), want 1\nstderr:\n%s", got, se1)
		}
		if strings.Contains(so1, string(host.PlanNoteV1)) || se2 != "" {
			t.Errorf("unexpected note in v1 stdout or v2 stderr\nso1:\n%s\nse2:%q", so1, se2)
		}
		if ver1 != 1 || ver2 != 2 {
			t.Errorf("shrunk plan versions = (%d, %d), want (1, 2)", ver1, ver2)
		}
		if se1 != want {
			t.Errorf("v1 stderr = %q, want %q", se1, want)
		}
		if wallRE.ReplaceAllString(so1, "wall X,") != wallRE.ReplaceAllString(so2, "wall X,") {
			t.Errorf("v1 stdout != v2 stdout (modulo wall)\nv1:\n%s\nv2:\n%s", so1, so2)
		}
		// Start-plan check: missing wasm refuses before any run, so the note
		// still appears once from the start plan (not only on read-back).
		writeVer(t, in, start, 1)
		var soEarly, seEarly bytes.Buffer
		rc := shrinkCmd([]string{"-wasm", filepath.Join(dir, "absent.wasm"), "-plan", in, "-o", out}, &soEarly, &seEarly)
		if rc != 2 || strings.Count(seEarly.String(), want) != 1 {
			t.Errorf("early refusal: rc=%d, stderr=%q; want rc=2 and PlanNoteV1 once", rc, seEarly.String())
		}
	})
}
