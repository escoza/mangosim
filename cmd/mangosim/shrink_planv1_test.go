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
// byte-identical, and keep version 1 in the written shrunk plan. The same
// -exec run on versions 2 and 3 (no note) shrinks and keeps its version; none
// of the written plans carries MANGOSIM_FS, which versions 1 to 3 must not
// (host.checkPlanFS).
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
		// An old-version plan never carries MANGOSIM_FS (planAtVersion), so
		// this writes a plan an old release could have written.
		if err := os.WriteFile(path, planAtVersion(t, p, v).Marshal(), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("shrink -exec", func(t *testing.T) {
		rec := crashTraceUnder(t, map[string]string{})
		p := readPlan(t, rec.FaultPlan)
		shrunk := filepath.Join(t.TempDir(), "shrunk.json")
		run := func(v int) (string, string, *host.Plan) {
			t.Helper()
			writeVer(t, rec.FaultPlan, p, v)
			var so, se bytes.Buffer
			if rc := shrinkCmd([]string{"-exec", rec.Trace, "-budget", "2", "-o", shrunk}, &so, &se); rc != 0 {
				t.Fatalf("v%d: shrink -exec rc=%d\nstdout:\n%s\nstderr:\n%s", v, rc, so.String(), se.String())
			}
			return so.String(), se.String(), readPlan(t, shrunk)
		}
		so1, se1, q1 := run(1)
		so2, se2, q2 := run(2)
		so3, se3, q3 := run(3)
		if got := strings.Count(se1, want); got != 1 {
			t.Errorf("v1 stderr has %d PlanNoteV1 line(s), want 1\nstderr:\n%s", got, se1)
		}
		if strings.Contains(so1, string(host.PlanNoteV1)) || strings.Contains(se2, string(host.PlanNoteV1)) || strings.Contains(se3, string(host.PlanNoteV1)) {
			t.Errorf("unexpected PlanNoteV1 in v1 stdout or v2/v3 stderr\nso1:\n%s\nse2:\n%s\nse3:\n%s", so1, se2, se3)
		}
		if q1.Version != 1 || q2.Version != 2 || q3.Version != 3 {
			t.Errorf("shrunk plan versions = (%d, %d, %d), want (1, 2, 3)", q1.Version, q2.Version, q3.Version)
		}
		for _, q := range []*host.Plan{q1, q2, q3} {
			if n := fsEntries(q.Args); n != 0 {
				t.Errorf("shrunk v%d plan carries %d %s entries (%q); versions 1 to 3 must carry none", q.Version, n, host.PlanFSEnv, q.Args)
			}
		}
		if se1 != want+se2 || se3 != se2 {
			t.Errorf("v1 stderr != want + v2 stderr, or v3 stderr != v2 stderr\nv1:\n%s\nv2:\n%s\nv3:\n%s", se1, se2, se3)
		}
		if so1 != so2 || so3 != so2 {
			t.Errorf("v1 stdout != v2 stdout, or v3 stdout != v2 stdout\nv1:\n%s\nv2:\n%s\nv3:\n%s", so1, so2, so3)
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

// TestShrinkPlanOldVersionReplays: a trace recorded under the posix default,
// the disk an older release wrote, shrinks from a version 3 plan (no
// MANGOSIM_FS entry, host.checkPlanFS), keeps version 3 in the shrunk plan
// with no entry, and the shrunk plan is accepted by mangosim exec and
// reproduces the fault-fail on posix. A version 1 to 3 plan that carried the
// entry a current exec plan has would be refused before the first run, so the
// old plan must not gain it.
func TestShrinkPlanOldVersionReplays(t *testing.T) {
	wasm := buildTestWasm(t, crashstoreDir)
	_, out, rep := runExec(t, crashstoreDir, wasm, map[string]string{"MANGOSIM_DEMO_BUG": "1", "MANGOSIM_FS": "posix", "MANGOSIM_SEEDS": "1:12", "MANGOSIM_J": "4"}, crashRun)
	tt := testByName(rep, "TestStoreSurvivesPowerLoss")
	if tt == nil {
		t.Fatalf("no record\n%s", out)
	}
	var rec *execRecord
	for i := range tt.Seeds {
		if s := &tt.Seeds[i]; s.Class == clsFaultFail && strings.Contains(s.FaultKinds, host.FCrashPoint) {
			rec = s
			break
		}
	}
	if rec == nil || rec.FaultPlan == "" {
		t.Fatalf("no fault-fail seed with a crash-point and a plan\n%s", out)
	}
	b, err := os.ReadFile(rec.FaultPlan)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(b)
	if err != nil {
		t.Fatal(err)
	}
	// The plan an older release wrote for this run: version 3, no profile
	// entry. A trace with such a plan still shrinks.
	if err := os.WriteFile(rec.FaultPlan, planAtVersion(t, p, host.PlanVersion).Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	shrunk := filepath.Join(t.TempDir(), "shrunk.json")
	var so, se bytes.Buffer
	if rc := shrinkCmd([]string{"-exec", rec.Trace, "-o", shrunk, "-budget", "2", "-q"}, &so, &se); rc != 0 {
		t.Fatalf("mangosim shrink -exec of a version %d plan: rc %d\n%s%s", host.PlanVersion, rc, so.String(), se.String())
	}
	q, _, err := host.ParsePlan(readTraceBytes(t, shrunk))
	if err != nil {
		t.Fatal(err)
	}
	if q.Version != host.PlanVersion || fsEntries(q.Args) != 0 {
		t.Fatalf("shrunk plan version %d args %q; want version %d and no %s entry", q.Version, q.Args, host.PlanVersion, host.PlanFSEnv)
	}
	rc, pout, prep := runExec(t, crashstoreDir, wasm, map[string]string{"MANGOSIM_DEMO_BUG": "1", "MANGOSIM_PLAN": shrunk}, crashRun)
	if pt := testByName(prep, "TestStoreSurvivesPowerLoss"); rc != 1 || pt == nil || len(pt.Seeds) != 1 || pt.Seeds[0].Class != clsFaultFail {
		t.Errorf("shrunk version %d plan replay: exit %d, %+v\n%s", q.Version, rc, pt, pout)
	}
}
