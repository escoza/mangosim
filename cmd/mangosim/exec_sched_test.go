package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

const (
	wmreproDir  = "testdata/wmrepro"
	wmreproSeed = 25 // fails with the sched set (random mode), found on go1.27.3
	wmreproMsg  = "expected [1 2 3], actual [2 3 1]"
	// wmreproPCTSeed fails under MANGOSIM_SCHED=pct:2 and passes under the
	// default random mode. PCT keys priorities on goroutine ids, so the seed
	// is tied to this fixture and -test.run (plan section 8). Found on
	// go1.27.3 with
	//	MANGOSIM_SCHED=pct:2 MANGOSIM_SEEDS=1:200 mangosim exec wm.wasm -test.run '^TestHandlerOrder$'
	// (48 of 200 seeds fail under pct:2, 16 under random).
	wmreproPCTSeed = 7
)

// execSched runs the wmrepro fixture binary wasm with env (MANGOSIM_SEEDS,
// MANGOSIM_SCHED) and returns the exit code, report, report.md and stdout.
func execSched(t *testing.T, wasm string, env map[string]string) (int, *execReport, string, string) {
	t.Helper()
	outDir := t.TempDir()
	env["MANGOSIM_J"], env["MANGOSIM_OUT"] = "2", outDir
	rc, out, rep := runExec(t, wmreproDir, wasm, env)
	md, _ := os.ReadFile(filepath.Join(execPkgOut(t, outDir, wmreproDir), "report.md"))
	return rc, rep, string(md), out
}

// schedSeed is the record of seed in rep's TestHandlerOrder, which must be
// a failure with the order-assertion message in its trace; it returns the
// trace's header and bytes.
func schedSeed(t *testing.T, rep *execReport, seed uint64, out string) (*execRecord, host.Header, []byte) {
	t.Helper()
	tt := testByName(rep, "TestHandlerOrder")
	if tt == nil {
		t.Fatalf("no TestHandlerOrder\n%s", out)
	}
	var rec *execRecord
	for i := range tt.Seeds {
		if s := &tt.Seeds[i]; s.Seed == seed {
			rec = s
		}
	}
	if rec == nil || rec.Class != clsFail {
		t.Fatalf("seed %d: %+v, want fail\n%s", seed, rec, out)
	}
	tr, err := os.ReadFile(rec.Trace)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(tr, []byte(wmreproMsg)) {
		t.Errorf("seed %d trace has no %q", seed, wmreproMsg)
	}
	h, _, err := host.ReadTraceFile(tr, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	return rec, h, tr
}

// TestExecSchedWmrepro pins the sched overlay set on a real bug shape
// (watermill TestEventProcessor_handler_group): goroutines started by a
// receive loop must run in order, which Go's FIFO wasm run queue always
// does, so the test passes at every seed without the set and fails at some
// seeds with it. Seed 25 is one of them. The report and the trace header
// say which variant ran ("sched: none" in the report without the set; the
// header has no sched key then, see host.TestHeaderSched). MANGOSIM_SCHED
// picks the mode at run time: fifo gives back Go's order on the same
// binary, pct:2 fails its own pinned seed, and a non-default mode is
// recorded in the header so that the replay needs no MANGOSIM_SCHED.
func TestExecSchedWmrepro(t *testing.T) {
	dir := filepath.Join(testWd, wmreproDir)
	off := buildTestWasm(t, dir)
	on := buildStdWasm(t, dir, "sched")
	t.Run("off", func(t *testing.T) {
		rc, rep, md, out := execSched(t, off, map[string]string{"MANGOSIM_SEEDS": "1:200"})
		if rc != 0 {
			t.Fatalf("exit %d, want 0 (FIFO order passes every seed)\n%s", rc, out)
		}
		tt := testByName(rep, "TestHandlerOrder")
		if tt == nil || tt.Rollup != rollStablePass {
			t.Fatalf("TestHandlerOrder: %+v, want stable-pass\n%s", tt, out)
		}
		if rep.Sched != "none" || !strings.Contains(md, "sched: none") {
			t.Errorf("report sched %q, report.md:\n%s", rep.Sched, md)
		}
	})
	t.Run("on", func(t *testing.T) {
		rc, rep, md, out := execSched(t, on, map[string]string{"MANGOSIM_SEEDS": "1:200"})
		if rc != 1 {
			t.Fatalf("exit %d, want 1 (random order fails some seeds)\n%s", rc, out)
		}
		if tt := testByName(rep, "TestHandlerOrder"); tt == nil || tt.Rollup != rollFlaky {
			t.Fatalf("TestHandlerOrder: %+v, want flaky\n%s", tt, out)
		}
		if rep.Sched != host.SchedRandom || !strings.Contains(md, "sched: random") {
			t.Errorf("report sched %q, report.md:\n%s", rep.Sched, md)
		}
		rec, h, tr := schedSeed(t, rep, wmreproSeed, out)
		if h.Sched != host.SchedRandom || !bytes.Contains(tr[:bytes.IndexByte(tr, '\n')], []byte(`"sched":"random"`)) {
			t.Errorf("trace header sched %q", h.Sched)
		}
		if _, ok := h.Exec["sched"]; ok {
			t.Errorf("default mode recorded in the header: Exec[sched] = %q", h.Exec["sched"])
		}
		// The trace replays to the identical failing trace.
		var so, se bytes.Buffer
		if rc, _ := replayFile(rec.Trace, "", "", &so, &se); rc != 1 || !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
			t.Errorf("mangosim replay %s: rc %d\n%s%s", rec.Trace, rc, so.String(), se.String())
		}
	})
	t.Run("fifo", func(t *testing.T) {
		rc, rep, md, out := execSched(t, on, map[string]string{"MANGOSIM_SEEDS": "1:200", "MANGOSIM_SCHED": "fifo"})
		if rc != 0 {
			t.Fatalf("exit %d, want 0 (fifo is Go's order: every seed passes)\n%s", rc, out)
		}
		if tt := testByName(rep, "TestHandlerOrder"); tt == nil || tt.Rollup != rollStablePass {
			t.Fatalf("TestHandlerOrder: %+v, want stable-pass\n%s", tt, out)
		}
		if rep.Sched != "fifo" || !strings.Contains(md, "sched: fifo") {
			t.Errorf("report sched %q, report.md:\n%s", rep.Sched, md)
		}
	})
	t.Run("pct", func(t *testing.T) {
		seeds := map[string]string{"MANGOSIM_SEEDS": "7:7"}
		if rc, _, _, out := execSched(t, on, seeds); rc != 0 {
			t.Fatalf("seed %d random: exit %d, want 0 (it passes in random mode)\n%s", wmreproPCTSeed, rc, out)
		}
		seeds["MANGOSIM_SCHED"] = "pct:2"
		rc, rep, md, out := execSched(t, on, seeds)
		if rc != 1 {
			t.Fatalf("seed %d pct:2: exit %d, want 1\n%s", wmreproPCTSeed, rc, out)
		}
		if rep.Sched != "pct:2" || !strings.Contains(md, "sched: pct:2") {
			t.Errorf("report sched %q, report.md:\n%s", rep.Sched, md)
		}
		rec, h, _ := schedSeed(t, rep, wmreproPCTSeed, out)
		if h.Sched != "pct:2" || h.Exec["sched"] != "pct:2" {
			t.Errorf("trace header sched %q, exec sched %q; want pct:2 both", h.Sched, h.Exec["sched"])
		}
		// The replay takes the mode from the header: no MANGOSIM_SCHED.
		var so, se bytes.Buffer
		if rc, _ := replayFile(rec.Trace, "", "", &so, &se); rc != 1 || !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
			t.Errorf("mangosim replay %s: rc %d\n%s%s", rec.Trace, rc, so.String(), se.String())
		}
	})
	t.Run("refused", func(t *testing.T) {
		for _, c := range []struct{ wasm, sched, want string }{
			{off, "pct:2", "built without the sched set"},
			{off, "fifo", "built without the sched set"},
			{on, "pct:17", `MANGOSIM_SCHED: sched "pct:17": want fifo, random or pct:<d>`},
			{on, "lifo", "want fifo, random or pct:<d>"},
		} {
			env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_SCHED": c.sched, "MANGOSIM_OUT": t.TempDir()}
			t.Chdir(dir)
			var so, se bytes.Buffer
			if rc := execMain([]string{c.wasm}, func(k string) string { return env[k] }, &so, &se); rc != 2 || !strings.Contains(se.String(), c.want) {
				t.Errorf("MANGOSIM_SCHED=%s on %s: exit %d, want 2 with %q\n%s", c.sched, c.wasm, rc, c.want, se.String())
			}
		}
	})
}

// TestExecSchedPingPong: under pct a goroutine demoted at a change point
// must not stay demoted for the rest of the run. In the fixture, A and B
// ping-pong (so one of them is always runnable) until C, which A wakes,
// has run 5000 times. Before demotions were cleared at each 4096-pick
// refresh, C starved whenever it was the demoted one and the run hung until
// the wall timeout. How often is seed-dependent: the #133 review saw about
// 1 seed in 30 over seeds 1:30 (not "about half", as an earlier comment
// said), while with the fix removed a 150-seed pct sweep ran past 9 minutes
// (15s per hung seed). So each pct mode sweeps 60 seeds, which hits it
// several times, and random sweeps 30. With the fix all of it takes
// seconds. A hang is a timeout class, never a pass.
func TestExecSchedPingPong(t *testing.T) {
	dir := filepath.Join(testWd, "testdata/pingpong")
	on := buildStdWasm(t, dir, "sched")
	for _, c := range []struct {
		mode  string
		seeds int
	}{{"pct:16", 60}, {"pct:4", 60}, {"random", 30}} {
		mode := c.mode
		t.Run(mode, func(t *testing.T) {
			outDir := t.TempDir()
			env := map[string]string{"MANGOSIM_SEEDS": fmt.Sprintf("1:%d", c.seeds), "MANGOSIM_SCHED": mode, "MANGOSIM_J": "2", "MANGOSIM_OUT": outDir, "MANGOSIM_TIMEOUT": "15s"}
			start := time.Now()
			rc, out, rep := runExec(t, "testdata/pingpong", on, env)
			if rc != 0 {
				t.Fatalf("exit %d, want 0 (C must run at every seed)\n%s", rc, out)
			}
			if tt := testByName(rep, "TestPingPong"); tt == nil || tt.Rollup != rollStablePass {
				t.Fatalf("TestPingPong: %+v, want stable-pass\n%s", tt, out)
			}
			t.Logf("%d seeds in %s", c.seeds, time.Since(start).Round(time.Millisecond))
		})
	}
}

// TestExecSchedPlanArgs: a non-default MANGOSIM_SCHED is part of a fault
// plan's args, a MANGOSIM_PLAN run takes it from there, and the environment
// may only repeat it.
func TestExecSchedPlanArgs(t *testing.T) {
	o := &execOpts{faults: "disk", sched: "pct:4"}
	if a := o.schedArgs(); len(a) != 1 || a[0] != "MANGOSIM_SCHED=pct:4" {
		t.Errorf("schedArgs: %q", a)
	}
	for _, s := range []string{"", "random"} {
		if a := (&execOpts{sched: s}).schedArgs(); a != nil {
			t.Errorf("schedArgs for %q: %q, want none", s, a)
		}
	}
	p := opPlan(o, "TestX", 3, &host.Result{})
	if got := strings.Join(p.Args, " "); got != "MANGOSIM_FAULTS=disk MANGOSIM_SCHED=pct:4" {
		t.Errorf("plan args %q", got)
	}
	for _, c := range []struct {
		planArgs []string
		env      string
		want     string // o.sched, or the error's text
	}{
		{[]string{"MANGOSIM_FAULTS=disk", "MANGOSIM_SCHED=pct:4"}, "", "pct:4"},
		{[]string{"MANGOSIM_FAULTS=disk", "MANGOSIM_SCHED=pct:4"}, "pct:4", "pct:4"},
		{[]string{"MANGOSIM_FAULTS=disk", "MANGOSIM_SCHED=pct:4"}, "random", "differs from the plan"},
		{[]string{"MANGOSIM_FAULTS=disk"}, "random", "random"},
		{[]string{"MANGOSIM_FAULTS=disk"}, "fifo", "differs from the plan"},
		{[]string{"MANGOSIM_FAULTS=disk", "MANGOSIM_SCHED=pct:99"}, "", "MANGOSIM_SCHED in its args"},
	} {
		o := &execOpts{fullPlan: &host.Plan{Args: c.planArgs}, planFile: "p.json"}
		err := o.setSched(c.env)
		got := o.sched
		if err != nil {
			got = err.Error()
		}
		if !strings.Contains(got, c.want) {
			t.Errorf("plan %q, MANGOSIM_SCHED=%q: got %q, want %q", c.planArgs, c.env, got, c.want)
		}
	}
	if err := (&execOpts{}).setSched("pct:x"); err == nil {
		t.Error("MANGOSIM_SCHED=pct:x accepted")
	}
}
