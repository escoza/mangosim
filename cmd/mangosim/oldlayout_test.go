package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// layout1Msg is the part of host.Header.CheckStreams' refusal every rerun
// path prints for a 0.1.x trace (stream layout 1, no streams key).
const layout1Msg = "recorded with random-stream layout 1 (mangosim 0.1.x)"

// copyLayout1 copies the committed 0.1.x fixtures (testdata/layout1) into a
// fresh directory and returns it, so a test can see that a refused rerun
// writes nothing next to the trace.
func copyLayout1(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, n := range []string{"raft.txt", "exec.txt", "faults-v1.json"} {
		b, err := os.ReadFile(filepath.Join("testdata", "layout1", n))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, n), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// dirList lists dir's entries, for the "nothing written" check.
func dirList(t *testing.T, dir string) string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var n []string
	for _, e := range es {
		n = append(n, e.Name())
	}
	return strings.Join(n, " ")
}

// A trace recorded by mangosim 0.1.x (stream layout 1: the header has no
// streams key) is refused by every path that reruns its seed, before a run
// starts: mangosim replay of a raft and of an exec trace, replay -from (the
// fork path), MANGOSIM_REPLAY under mangosim exec, mangosim shrink -exec and
// mangosim report each exit 2 with the layout message on stderr, print nothing on stdout and
// write no file. mangosim view, which only shows the trace, still reads it:
// the positive control that the fixture itself is a readable trace. The
// fixtures are committed 0.1.x recordings (testdata/layout1), not headers
// edited here, so a writer that started omitting the key again would not
// make this test pass on its own output.
func TestReplayRefusesOldLayout(t *testing.T) {
	dir := copyLayout1(t)
	raft, execT := filepath.Join(dir, "raft.txt"), filepath.Join(dir, "exec.txt")
	before := dirList(t, dir)
	cases := []struct {
		name string
		run  func(so, se *bytes.Buffer) int
	}{
		{"replay raft", func(so, se *bytes.Buffer) int {
			return replayCmd([]string{"-wasm", filepath.Join(dir, "none.wasm"), raft}, so, se)
		}},
		{"replay exec", func(so, se *bytes.Buffer) int { return replayCmd([]string{execT}, so, se) }},
		{"replay -from", func(so, se *bytes.Buffer) int {
			return replayCmd([]string{"-wasm", filepath.Join(dir, "none.wasm"), "-from", raft, "-at", "1s"}, so, se)
		}},
		{"MANGOSIM_REPLAY exec", func(so, se *bytes.Buffer) int {
			return execMain(nil, func(k string) string {
				if k == "MANGOSIM_REPLAY" {
					return execT
				}
				return ""
			}, so, se)
		}},
		{"shrink -exec", func(so, se *bytes.Buffer) int {
			return shrinkExecCmd([]string{execT, "-o", filepath.Join(dir, "shrunk.json")}, so, se)
		}},
		{"report", func(so, se *bytes.Buffer) int {
			return reportCmd([]string{"-o", filepath.Join(dir, "report"), execT}, so, se)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var so, se bytes.Buffer
			if rc := c.run(&so, &se); rc != 2 || !strings.Contains(se.String(), layout1Msg) || so.Len() != 0 {
				t.Fatalf("rc=%d, want 2 with %q on stderr and nothing on stdout\nstdout:\n%s\nstderr:\n%s", rc, layout1Msg, so.String(), se.String())
			}
			if got := dirList(t, dir); got != before {
				t.Fatalf("a refused rerun wrote files: %q, was %q", got, before)
			}
		})
	}
	// mangosim shrink of a raft run takes -seed or -plan, never a trace: a
	// raft trace given to it is a leftover word, refused before any run
	// (noLeftoverArgs), so the layout check is not reachable there.
	t.Run("shrink raft trace", func(t *testing.T) {
		var so, se bytes.Buffer
		want := "unexpected argument(s) after the flags: " + raft
		if rc := shrinkCmd([]string{"-wasm", filepath.Join(dir, "none.wasm"), "-o", filepath.Join(dir, "shrunk.json"), raft}, &so, &se); rc != 2 || !strings.Contains(se.String(), want) || so.Len() != 0 {
			t.Fatalf("rc=%d, want 2 with %q on stderr and nothing on stdout\nstdout:\n%s\nstderr:\n%s", rc, want, so.String(), se.String())
		}
		if got := dirList(t, dir); got != before {
			t.Fatalf("a refused shrink wrote files: %q, was %q", got, before)
		}
	})
	var so, se bytes.Buffer
	if rc := viewCmd([]string{"-o", filepath.Join(t.TempDir(), "v.html"), execT}, &so, &se); rc != 0 {
		t.Fatalf("view of a layout 1 trace: rc=%d, stdout %q, stderr %q", rc, so.String(), se.String())
	}
}

// Every mangosim entry point that reads a fault plan the user gives it
// prints host.PlanNoteV1 for a version 1 plan (mangosim 0.1.x) and no note
// for a version 2 plan: MANGOSIM_PLAN under mangosim exec (execPrepare) and
// mangosim shrink -plan. Under exec the note comes once the guest is accepted
// (readWasm, execEnvModule), so the run there stops at the refusal after it,
// a relative MANGOSIM_OUT (a refused guest prints its refusal alone:
// TestExecRefusesNonWasm); what is checked is the warning line.
// raftsim -plan is covered in internal/raftcmd (TestRaftsimPlanV1Note);
// nightly and natsim print the same note through the ParsePlan callers that
// TestParsePlanNoteHandled holds to it (shrink prints it once from the start
// plan, skipping a duplicate on read-back).
func TestPlanV1Note(t *testing.T) {
	dir := copyLayout1(t)
	v1 := filepath.Join(dir, "faults-v1.json")
	b, err := os.ReadFile(v1)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(`"version":1,`)) {
		t.Fatalf("fixture is not a version 1 plan: %s", b)
	}
	v2 := filepath.Join(dir, "faults-v2.json")
	if err := os.WriteFile(v2, bytes.Replace(b, []byte(`"version":1,`), []byte(`"version":2,`), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	raftV1 := filepath.Join(dir, "raft-v1.json")
	raftV2 := filepath.Join(dir, "raft-v2.json")
	for p, v := range map[string]int{raftV1: 1, raftV2: 2} {
		plan := `{"format":"mangosim-fault-plan","version":` + string(rune('0'+v)) + `,"seed":1,"faults":[]}`
		if err := os.WriteFile(p, []byte(plan), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	none := filepath.Join(dir, "none.wasm") // missing: the shrink's run stops at it
	// magic.wasm passes readWasm (the 4-byte magic) and execEnvModule (no
	// mangosim env in the environment): accepted, as far as the note needs.
	magic := filepath.Join(dir, "magic.wasm")
	if err := os.WriteFile(magic, []byte("\x00asm"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		run  func(plan string, se *bytes.Buffer)
		v1   string // the plan file of version 1 (v2 is its version 2 copy)
		v2   string
		want string // the warning line's prefix
	}{
		{"exec MANGOSIM_PLAN", func(plan string, se *bytes.Buffer) {
			env := map[string]string{"MANGOSIM_PLAN": plan, "MANGOSIM_OUT": "relative"}
			if _, err := execPrepare([]string{magic}, func(k string) string { return env[k] }, &heldWarn{w: se}, host.DefaultCompiler()); err == nil {
				t.Fatal("execPrepare with a relative MANGOSIM_OUT: no error")
			}
		}, v1, v2, "mangosim exec: warning: "},
		{"shrink -plan", func(plan string, se *bytes.Buffer) {
			var so bytes.Buffer
			shrinkCmd([]string{"-plan", plan, "-wasm", none, "-cache", t.TempDir()}, &so, se)
		}, raftV1, raftV2, "mangosim shrink: warning: "},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			want := c.want + string(host.PlanNoteV1)
			var se bytes.Buffer
			c.run(c.v1, &se)
			if !strings.Contains(se.String(), want) {
				t.Fatalf("version 1 plan: no %q on stderr:\n%s", want, se.String())
			}
			se.Reset()
			c.run(c.v2, &se)
			if strings.Contains(se.String(), string(host.PlanNoteV1)) {
				t.Fatalf("version 2 plan printed the version 1 note:\n%s", se.String())
			}
		})
	}
}

// A report bundle whose trace.txt has no streams key (a 0.1.x recording) is
// refused by mangosim replay <bundle> and by report's own bundle check
// (reproduceBundle, through loadBundle with host.TraceForRerun) with the
// layout message, before a run. The same bundle with its key is the positive
// control: it replays and reproduces (exit 1), so the refusal is the key's.
func TestBundleRefusesOldLayout(t *testing.T) {
	dir, _ := rrBundle(t)
	old := copyDir(t, dir)
	forgeBundle(t, old, setHeader(t, func(h *host.Header) { h.Streams = 0 }), nil)
	if rc, so, se := runReplay(old); rc != 2 || so != "" || !strings.Contains(se, layout1Msg) {
		t.Fatalf("replay of a layout 1 bundle: exit %d, stdout %q, stderr %q; want 2, nothing, %q", rc, so, se, layout1Msg)
	}
	var so, se bytes.Buffer
	if rc, _ := reproduceBundle(old, &so, &se); rc != 2 || so.Len() != 0 || !strings.Contains(se.String(), layout1Msg) {
		t.Fatalf("report's bundle check of a layout 1 bundle: exit %d, stdout %q, stderr %q; want 2, nothing, %q", rc, so.String(), se.String(), layout1Msg)
	}
	if rc, so, se := runReplay(dir); rc != 1 {
		t.Fatalf("the bundle with its streams key: exit %d\n%s%s; want 1 (reproduced)", rc, so, se)
	}
}
