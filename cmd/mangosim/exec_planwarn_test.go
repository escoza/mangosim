package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// unreachedLine is how the summary ends its warning that a plan replay
// never reached a crash-point of its plan.
const unreachedLine = " not reached: the plan no longer matches this test\n"

// editPlan writes plan file f with edit applied to its parsed plan into a
// new directory and returns that file's path.
func editPlan(t *testing.T, f string, edit func(p *host.Plan)) string {
	t.Helper()
	p, _, err := host.ParsePlan([]byte(mustRead(t, f)))
	if err != nil {
		t.Fatal(err)
	}
	edit(p)
	out := filepath.Join(t.TempDir(), "faults.json")
	if err := os.WriteFile(out, p.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestExecPlanCrashPointNotReached (follow-up of #1887): a plan replay whose
// plan holds a crash-point the run never reached prints one summary line
// naming that event, and the verdict is the run's own. The fixture is
// TestTwoScopes: two scopes, so two crash-points in its plan under profile
// none. For each of the plan's two events, a copy whose op lies past every
// scope's last op injects no crash-point there: the summary prints exactly
// that event; the other point stays the run's one injected fault (its scope
// still crashes, and a run that writes a trace, a non-pass, shows the
// event's scope ending with "crash scope: no crash"); and the run's class,
// exit code and baseline are those of the replay of the plan with the event
// dropped, which prints no such line. The plan as recorded reaches both
// points and prints no line, and neither does the seeded run the plan came
// from. One case's run is a stable pass, which has no row and writes no
// trace: the line prints for it too. Before this change the trace's "crash
// scope: no crash" line was the only note, so on main the line is missing.
func TestExecPlanCrashPointNotReached(t *testing.T) {
	wasm := buildTestWasm(t, crashHelperDir)
	rc, out, rep := runExec(t, crashHelperDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:16", "MANGOSIM_J": "4"}, "-test.run=^TestTwoScopes$")
	tt := testByName(rep, "TestTwoScopes")
	if rc != 1 || tt == nil {
		t.Fatalf("exit %d, %+v, want a failing run\n%s", rc, tt, out)
	}
	var rec *execRecord
	for i := range tt.Seeds {
		s := &tt.Seeds[i]
		if s.Class != clsFaultFail {
			continue
		}
		if _, cps := crashPoints(t, s.FaultPlan); len(cps) == 2 {
			rec = s
			break
		}
	}
	if rec == nil {
		t.Fatalf("no fault-fail seed with two crash-points:\n%s", out)
	}
	if strings.Contains(out, unreachedLine) {
		t.Errorf("the seeded run, which replays no plan, printed a warning:\n%s", out)
	}
	_, cps := crashPoints(t, rec.FaultPlan)
	replay := func(t *testing.T, plan string) (int, string, *execRecord) {
		t.Helper()
		rc, out, rep := runExec(t, crashHelperDir, wasm, map[string]string{"MANGOSIM_PLAN": plan}, "-test.run=^TestTwoScopes$")
		pt := testByName(rep, "TestTwoScopes")
		if pt == nil || len(pt.Seeds) != 1 {
			t.Fatalf("replay of %s: exit %d, %+v, want the plan's one seed\n%s", plan, rc, pt, out)
		}
		return rc, out, &pt.Seeds[0]
	}
	// The plan as recorded: both points reached, both scopes crash, no line.
	if rc, out, r := replay(t, rec.FaultPlan); rc != 1 || r.Class != clsFaultFail || r.FaultsInjected != 2 || strings.Contains(out, unreachedLine) {
		t.Errorf("the plan as recorded: exit %d, class %s, %d faults injected, want 1, fault-fail, 2 and no warning:\n%s", rc, r.Class, r.FaultsInjected, out)
	}
	for i := range cps {
		ev, other := cps[i], cps[1-i]
		t.Run(fmt.Sprintf("event %d (op %d)", ev.ID, ev.Op), func(t *testing.T) {
			// The point lies past the scope's last op: never reached.
			edited := editPlan(t, rec.FaultPlan, func(p *host.Plan) {
				for j := range p.Faults {
					if p.Faults[j].ID == ev.ID {
						p.Faults[j].Op += 1000
					}
				}
			})
			// The same run without the point: the verdict to compare with.
			dropped := editPlan(t, rec.FaultPlan, func(p *host.Plan) {
				p.Faults = slices.DeleteFunc(p.Faults, func(e host.FaultEvent) bool { return e.ID == ev.ID })
			})
			erc, eout, er := replay(t, edited)
			drc, dout, dr := replay(t, dropped)
			want := fmt.Sprintf("mangosim exec:   TestTwoScopes seed %d: plan event %d (crash-point at disk op %d)", rec.Seed, ev.ID, ev.Op+1000)
			if n := strings.Count(eout, want+unreachedLine); n != 1 {
				t.Errorf("%d lines %q, want 1:\n%s", n, want+unreachedLine, eout)
			}
			if n := strings.Count(eout, " not reached:"); n != 1 {
				t.Errorf("%d warning lines, want the one:\n%s", n, eout)
			}
			if strings.Contains(dout, " not reached:") {
				t.Errorf("the replay of the plan without the event printed a warning:\n%s", dout)
			}
			// The verdict is the run's: what the same run without the point has.
			if erc != drc || er.Class != dr.Class || er.Baseline != dr.Baseline {
				t.Errorf("exit %d, class %s, baseline %q; the run without the point: exit %d, class %s, baseline %q\n%s", erc, er.Class, er.Baseline, drc, dr.Class, dr.Baseline, eout)
			}
			// The other point was reached (the run's one injected fault), and,
			// where the run wrote a trace (a pass writes none), this scope
			// ended with no crash.
			if er.FaultsInjected != 1 {
				t.Errorf("the edited plan's run injected %d faults, want 1, the other point's:\n%s", er.FaultsInjected, eout)
			}
			if er.Trace != "" {
				tr := mustRead(t, er.Trace)
				if !strings.Contains(tr, fmt.Sprintf("%s%d of ", crashPowerLoss, other.Op)) {
					t.Errorf("the trace lacks the other point's power loss at op %d:\n%s", other.Op, tr)
				}
				if n := strings.Count(tr, "crash scope: no crash ("); n != 1 {
					t.Errorf("%d \"crash scope: no crash\" lines in the trace, want 1:\n%s", n, tr)
				}
			}
		})
	}
}
