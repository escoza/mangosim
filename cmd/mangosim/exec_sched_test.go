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
	// wmreproPCTSeed fails under MANGOSIM_SCHED=pct:2 and passes under
	// MANGOSIM_SCHED=random. PCT keys priorities on goroutine ids, so the seed
	// is tied to this fixture and -test.run (plan section 8). Found on
	// go1.27.3 with
	//	MANGOSIM_SCHED=pct:2 MANGOSIM_SEEDS=1:200 mangosim exec wm.wasm -test.run '^TestHandlerOrder$'
	// (48 of 200 seeds fail under pct:2, 16 under random).
	wmreproPCTSeed = 7
	// wmreproRandOnlySeed fails under MANGOSIM_SCHED=random and passes under
	// pct:3: the plan-no-sched row's plan and TestExecSchedDefault's fresh run
	// name no sched mode, so their rc checks pin the order that ran (random)
	// rather than a failure both orders give.
	// Seeds 1:200 fail 16 under random and 45 under pct:3, and 26 is the
	// lowest of the 13 that fail only under random. Measured on go1.27.3 with
	//	MANGOSIM_SCHED=random MANGOSIM_SEEDS=1:200 mangosim exec wm.wasm -test.run '^TestHandlerOrder$'
	// and the same with MANGOSIM_SCHED=pct:3.
	wmreproRandOnlySeed = 26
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
		// An explicit random is the old-format row: no Exec["sched"], and the
		// replay identical, so a recording with no sched entry still means
		// random.
		rc, rep, md, out := execSched(t, on, map[string]string{"MANGOSIM_SEEDS": "1:200", "MANGOSIM_SCHED": "random"})
		if rc != 1 {
			t.Fatalf("exit %d, want 1 (random order fails some seeds)\n%s", rc, out)
		}
		if tt := testByName(rep, "TestHandlerOrder"); tt == nil || tt.Rollup != rollFlaky {
			t.Fatalf("TestHandlerOrder: %+v, want flaky\n%s", tt, out)
		}
		if rep.Sched != host.SchedRandom || !strings.Contains(md, "sched: random") {
			t.Errorf("report sched %q, report.md:\n%s", rep.Sched, md)
		}
		_, h, tr := schedSeed(t, rep, wmreproSeed, out)
		if h.Sched != host.SchedRandom || !bytes.Contains(tr[:bytes.IndexByte(tr, '\n')], []byte(`"sched":"random"`)) {
			t.Errorf("trace header sched %q", h.Sched)
		}
		if _, ok := h.Exec["sched"]; ok {
			t.Errorf("default mode recorded in the header: Exec[sched] = %q", h.Exec["sched"])
		}
		// Every failing seed replays to its identical failing trace with no
		// MANGOSIM_SCHED: an absent header sched means random, for ever. Seed
		// 25 alone does not pin this: its trace is byte-identical under pct:3
		// too, and 13 of the 16 failing seeds replay rc 3 ("not identical")
		// under a reader that defaults an absent sched to pct:3 (or to any
		// fresh-run default other than random).
		tt := testByName(rep, "TestHandlerOrder")
		replayed := 0
		for i := range tt.Seeds {
			s := &tt.Seeds[i]
			if s.Class != clsFail {
				continue
			}
			var so, se bytes.Buffer
			if rc, _ := replayFile(s.Trace, "", "", &so, &se); rc != 1 || !strings.Contains(so.String(), "identical trace "+s.TraceSHA256) {
				t.Errorf("mangosim replay seed %d %s: rc %d\n%s%s", s.Seed, s.Trace, rc, so.String(), se.String())
			}
			replayed++
		}
		if replayed == 0 {
			t.Fatal("no failing seed to replay")
		}
	})
	t.Run("plan-no-sched", func(t *testing.T) {
		// A plan recorded with no MANGOSIM_SCHED entry was recorded under
		// random (resolveSched), even on a sched-set binary: the report says
		// random and the trace header has no sched key, so the plan replays
		// as random end to end, whatever the fresh-run default is.
		// The seed fails only under random, so the rc check pins the order
		// that ran, not merely a failure both orders give.
		plan := filepath.Join(t.TempDir(), "plan.json")
		p := &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: wmreproRandOnlySeed, Faults: []host.FaultEvent{}}
		if err := os.WriteFile(plan, p.Marshal(), 0o644); err != nil {
			t.Fatal(err)
		}
		rc, rep, md, out := execSched(t, on, map[string]string{"MANGOSIM_PLAN": plan})
		if rc != 1 {
			t.Fatalf("exit %d, want 1 (random order fails seed %d)\n%s", rc, wmreproRandOnlySeed, out)
		}
		if rep.Sched != host.SchedRandom || !strings.Contains(md, "sched: random") {
			t.Errorf("report sched %q, report.md:\n%s", rep.Sched, md)
		}
		_, h, _ := schedSeed(t, rep, wmreproRandOnlySeed, out)
		if h.Sched != host.SchedRandom {
			t.Errorf("trace header sched %q, want %q", h.Sched, host.SchedRandom)
		}
		if _, ok := h.Exec["sched"]; ok {
			t.Errorf("plan with no sched entry recorded one: Exec[sched] = %q", h.Exec["sched"])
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
		seeds := map[string]string{"MANGOSIM_SEEDS": "7:7", "MANGOSIM_SCHED": "random"}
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
			{on, "pct:17", `MANGOSIM_SCHED: sched "pct:17": want fifo, random, pct:<d>`},
			{on, "lifo", "want fifo, random, pct:<d>"},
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

// TestExecSchedDefault: a fresh run of a binary with the sched set and no
// MANGOSIM_SCHED runs random (execSchedDefault): the report says random, the
// trace header has no exec sched entry (the format of every random
// recording), the replay is identical with no MANGOSIM_SCHED, and a run that
// names random makes the same trace. Seed wmreproRandOnlySeed fails under
// random and passes under pct:3, so the rc and the failing seed pin the order
// that ran, not only the label: a pct:3 default fails here.
func TestExecSchedDefault(t *testing.T) {
	on := buildStdWasm(t, filepath.Join(testWd, wmreproDir), "sched")
	seeds := fmt.Sprintf("%d:%d", wmreproRandOnlySeed, wmreproRandOnlySeed)
	rc, rep, md, out := execSched(t, on, map[string]string{"MANGOSIM_SEEDS": seeds})
	if rc != 1 {
		t.Fatalf("seed %s, no MANGOSIM_SCHED: exit %d, want 1 (random fails it, pct:3 passes it)\n%s", seeds, rc, out)
	}
	if rep.Sched != host.SchedRandom || !strings.Contains(md, "sched: random") {
		t.Errorf("report sched %q, report.md:\n%s", rep.Sched, md)
	}
	rec, h, _ := schedSeed(t, rep, wmreproRandOnlySeed, out)
	if h.Sched != host.SchedRandom {
		t.Errorf("trace header sched %q, want %q", h.Sched, host.SchedRandom)
	}
	if v, ok := h.Exec["sched"]; ok {
		t.Errorf("default run recorded exec sched %q; random records none", v)
	}
	// The replay reads an absent entry as random: no MANGOSIM_SCHED.
	var so, se bytes.Buffer
	if rc, _ := replayFile(rec.Trace, "", "", &so, &se); rc != 1 || !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
		t.Errorf("mangosim replay %s: rc %d\n%s%s", rec.Trace, rc, so.String(), se.String())
	}
	// Naming the default gives the same trace as leaving it unset.
	rc, rep, _, out = execSched(t, on, map[string]string{"MANGOSIM_SEEDS": seeds, "MANGOSIM_SCHED": host.SchedRandom})
	if rc != 1 {
		t.Fatalf("seed %s random: exit %d, want 1\n%s", seeds, rc, out)
	}
	rec2, _, _ := schedSeed(t, rep, wmreproRandOnlySeed, out)
	if rec2.TraceSHA256 != rec.TraceSHA256 {
		t.Errorf("MANGOSIM_SCHED=random seed %d: trace %s, want %s (the default's)", wmreproRandOnlySeed, rec2.TraceSHA256, rec.TraceSHA256)
	}
}

// TestResolveSched: one resolution site, after setSched. A plan with no
// MANGOSIM_SCHED entry was recorded under random; a fresh run gets the
// default, random, which no plan records; an explicit mode is kept.
func TestResolveSched(t *testing.T) {
	for _, c := range []struct {
		name     string
		planArgs []string
		env      string
		want     string
		wantArgs []string
		wantErr  string
	}{
		{"plan-no-sched", []string{"MANGOSIM_FAULTS=disk"}, "", host.SchedRandom, nil, ""},
		{"plan-sched", []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_SCHED=pct:3"}, "", "pct:3", []string{"MANGOSIM_SCHED=pct:3"}, ""},
		{"fresh", nil, "", host.SchedRandom, nil, ""},
		{"random", nil, "random", "random", nil, ""},
		{"plan-env-differs", []string{"MANGOSIM_FAULTS=disk"}, "pct:3", "", nil, "differs from the plan"},
		{"fifo", nil, "fifo", "fifo", []string{"MANGOSIM_SCHED=fifo"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := &execOpts{}
			if c.planArgs != nil {
				o.fullPlan = &host.Plan{Args: c.planArgs}
				o.planFile = "p.json"
			}
			err := o.setSched(c.env)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("MANGOSIM_SCHED=%q plan %q: err %v, want %q", c.env, c.planArgs, err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			o.resolveSched()
			if o.sched != c.want {
				t.Errorf("sched %q, want %q", o.sched, c.want)
			}
			if got := strings.Join(o.schedArgs(), " "); got != strings.Join(c.wantArgs, " ") {
				t.Errorf("schedArgs %q, want %q", got, c.wantArgs)
			}
		})
	}
}

// TestHeaderSched pins the one reader of Header.Exec["sched"]: absent and ""
// are random (the mode of every recording without an entry), an explicit mode
// is kept exactly as written, and anything host.ParseSched refuses is refused
// with its error, unwrapped. writeExecTrace records no sched entry for random,
// so an explicit "random" comes only from a hand-edited header or a future
// writer; it must still replay as random, not as the fresh-run default.
func TestHeaderSched(t *testing.T) {
	parseErr := func(s string) string {
		_, err := host.ParseSched(s)
		if err == nil {
			return ""
		}
		return err.Error()
	}
	for _, c := range []struct {
		name string
		exec map[string]string
		want string // the mode, when ParseSched accepts it
	}{
		{"absent", nil, ""},
		{"empty", map[string]string{"sched": ""}, ""},
		{"random", map[string]string{"sched": host.SchedRandom}, host.SchedRandom},
		{"pct", map[string]string{"sched": "pct:3"}, "pct:3"},
		{"fifo", map[string]string{"sched": "fifo"}, "fifo"},
		{"bogus", map[string]string{"sched": "bogus"}, ""},
		{"pct-no-depth", map[string]string{"sched": "pct:"}, ""},
		{"random-trailing-space", map[string]string{"sched": "random "}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := c.exec["sched"] // "" when absent, which is what the reader sees
			wantErr := parseErr(s)
			got, err := headerSched(host.Header{Exec: c.exec})
			if wantErr != "" {
				if err == nil || err.Error() != wantErr {
					t.Fatalf("headerSched(%q) = %q, %v; want ParseSched's error %q", s, got, err, wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("headerSched(%q): %v", s, err)
			}
			if got != c.want {
				t.Errorf("headerSched(%q) = %q, want %q", s, got, c.want)
			}
		})
	}
}

// TestExecSchedDefaultSaid: execSchedDefault is random, and the exec help,
// docs/exec.md and the Action's README name it as the default and call no
// other mode the default.
func TestExecSchedDefaultSaid(t *testing.T) {
	if execSchedDefault != host.SchedRandom {
		t.Errorf("execSchedDefault = %q, want %q (Andrey, 2026-12-11)", execSchedDefault, host.SchedRandom)
	}
	i := strings.Index(execHelpFmt, "MANGOSIM_SCHED=MODE")
	if i < 0 {
		t.Fatal("exec help has no MANGOSIM_SCHED entry")
	}
	help := execHelpFmt[i:]
	if j := strings.Index(help, "error for a binary without the set."); j >= 0 {
		help = help[:j]
	}
	// Allowlist: the entry's one "(default" is the one right after random.
	if n := strings.Count(help, "(default"); n != 1 || !strings.Contains(help, execSchedDefault+" (default") {
		t.Errorf("exec help MANGOSIM_SCHED entry has %d \"(default\" and must have one, after %s:\n%s", n, execSchedDefault, help)
	}
	for _, c := range []struct{ file, row, want string }{
		{"docs/exec.md", "| `MANGOSIM_SCHED` |", "| `" + execSchedDefault + "` |"},
		{"action/README.md", "| `schedmode` |", "| `schedmode` | mangosim's `" + execSchedDefault + "` |"},
	} {
		doc, err := os.ReadFile(filepath.Join(moduleRoot(), c.file))
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, line := range strings.Split(string(doc), "\n") {
			if strings.HasPrefix(line, c.row) {
				found = true
				if !strings.Contains(line, c.want) {
					t.Errorf("%s %s row does not name %s as the default:\n%s", c.file, c.row, execSchedDefault, line)
				}
			}
		}
		if !found {
			t.Errorf("%s has no %s row", c.file, c.row)
		}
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
	// The plan's last argument is the recorded profile (opPlan): a hand-built
	// execOpts has the zero fs, posix. Seed 1 draws rate 1
	// (TestExecFaultRateDrawTable), so the plan carries no MANGOSIM_FAULT_RATE
	// argument and the pinned layout is the rateless one a drew-1 seed writes.
	p := opPlan(o, "TestX", 1, &host.Result{})
	if got := strings.Join(p.Args, " "); got != "MANGOSIM_FAULTS=disk MANGOSIM_SCHED=pct:4 "+execFSEnv+"=posix" {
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
