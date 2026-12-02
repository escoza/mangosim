package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// The plan replay lines name the time zone database the run mounted, whenever
// it mounted one (replayZoneinfo, the one helper both printers call): the
// line is pasted in a shell the printer cannot see, and a `mangosim exec`
// there picks that shell's database. TestExecReplayLineZoneinfo covers the
// helper; TestExecReplayLineZoneinfoExec runs the line mangosim exec prints
// for its own run, recorded, printed and pasted;
// TestExecReplayLineZoneinfoProcess does it as a user does, one mangosim
// process with one environment. Shrink's line is TestExecZoneinfoShrink's
// (exec_test.go; a run with a database) and TestExecZoneinfoShrinkNone's
// (none mounted).

// TestExecReplayLineZoneinfo: replayZoneinfo is " ZONEINFO=<path>" for the
// database the run mounted and "" when it mounted none, and the shell reads
// the path back exactly, whatever characters it holds.
func TestExecReplayLineZoneinfo(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	for _, c := range []struct {
		name, mounted, want string // mounted: the run's exec.zoneinfo_src
	}{
		{"mounted none", "", ""},
		{"an absolute path", "/data/zones/short.zip", " ZONEINFO=/data/zones/short.zip"},
		{"GOROOT's default", "/usr/local/go/lib/time/zoneinfo.zip", " ZONEINFO=/usr/local/go/lib/time/zoneinfo.zip"},
		{"a space, a quote and a dollar", "/a b'$c/short.zip", " ZONEINFO=" + shellQuote("/a b'$c/short.zip")},
	} {
		got := replayZoneinfo(c.mounted)
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		if c.mounted == "" {
			continue
		}
		// The prefix of a command, as the plan replay line uses it: the
		// shell sets ZONEINFO to exactly the mounted path.
		out, err := exec.Command(sh, "-c", got+" printenv ZONEINFO").Output()
		if err != nil || string(out) != c.mounted+"\n" {
			t.Errorf("%s: sh -c %q printed %q (%v), want %q", c.name, got+" printenv ZONEINFO", out, err, c.mounted+"\n")
		}
	}
}

// TestExecReplayLineZoneinfoExec: the plan replay line mangosim exec prints
// for its own run names the database the run mounted (the header's
// zoneinfo_src), whatever the pasting shell has: an absolute $ZONEINFO, a
// relative one (named by its absolute path), GOROOT's default, a path the
// shell must quote, and none mounted (no ZONEINFO in the line). The
// fixture's TestZoneThenFail loads Europe/Berlin, which short, a stored
// database with CET and America/New_York only (testZoneZip), has not, where
// $GOROOT's has it ("loaded CET"). Pasted into a shell with no ZONEINFO, a
// line that names short runs the recorded trace again; with the assignment
// cut out it mounts the shell's $GOROOT database and runs another, so the
// pastes' pass is not the fixture's indifference.
func TestExecReplayLineZoneinfoExec(t *testing.T) {
	wasm := buildTestWasm(t, tzDir)
	goroot, _, _ := gorootZones(t)
	short := filepath.Join(t.TempDir(), "short.zip")
	// A directory name the shell must quote: a space, a quote, a dollar.
	hostile := filepath.Join(t.TempDir(), "a b'$c", "short.zip")
	for _, p := range []string{short, hostile} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, testZoneZip(t), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// A relative $ZONEINFO, resolved by the run against the package
	// directory, where mangosim exec runs (runExec's cd).
	rel, err := filepath.Rel(filepath.Join(testWd, tzDir), short)
	if err != nil {
		t.Fatal(err)
	}
	record := func(t *testing.T, env map[string]string) (rec *execRecord, src, out string) {
		t.Helper()
		env["MANGOSIM_SEEDS"], env["MANGOSIM_FAULTS"] = "1:1", "disk"
		rc, stdout, rep := runExec(t, tzDir, wasm, env, "-test.run=^TestZoneThenFail$")
		tt := testByName(rep, "TestZoneThenFail")
		if rc != 1 || tt == nil || len(tt.Seeds) != 1 || tt.Seeds[0].PlanReplay == "" {
			t.Fatalf("exit %d: no single TestZoneThenFail record with a plan replay line\n%s", rc, stdout)
		}
		b, err := os.ReadFile(tt.Seeds[0].Trace)
		if err != nil {
			t.Fatal(err)
		}
		h, _, err := host.ReadTraceFile(b, host.TraceForRerun)
		if err != nil {
			t.Fatal(err)
		}
		return &tt.Seeds[0], h.Exec["zoneinfo_src"], stdout
	}
	t.Setenv("GOROOT", goroot)
	zip := filepath.Join(goroot, "lib", "time", "zoneinfo.zip")
	// The guest's output under each database: short has no Europe/Berlin.
	const (
		noZone    = "unknown time zone Europe/Berlin"
		loadedCET = "loaded CET"
	)
	for _, c := range []struct {
		name, zone string // zone: the run's $ZONEINFO
		src, guest string // what the run records and prints: its zoneinfo_src, the guest's output
		paste      bool   // paste the line, wanting the recorded trace again
	}{
		{"an absolute ZONEINFO", short, short, noZone, true},
		{"a relative ZONEINFO", rel, short, noZone, true},
		{"GOROOT's database", "", zip, loadedCET, false},
		{"a path the shell must quote", hostile, hostile, noZone, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			// The pasting shell has no ZONEINFO: the line alone must name it.
			t.Setenv("ZONEINFO", "")
			rec, src, out := record(t, map[string]string{"GOROOT": goroot, "ZONEINFO": c.zone})
			if src != c.src {
				t.Fatalf("the run's zoneinfo_src is %q, want %q:\n%s", src, c.src, out)
			}
			if !strings.Contains(out, c.guest) {
				t.Fatalf("the guest's output does not show %q:\n%s", c.guest, out)
			}
			want := " ZONEINFO=" + shellQuote(c.src)
			checkZoneAssignment(t, rec, want)
			if c.paste {
				checkExecPaste(t, goldenBuildMangosim(t), rec, want)
			}
		})
	}
	t.Run("the run mounted none", func(t *testing.T) {
		t.Setenv("ZONEINFO", "")
		// A GOROOT without a database and no $ZONEINFO: the run mounts none,
		// though the pasting shell's $GOROOT has one.
		rec, src, out := record(t, map[string]string{"GOROOT": t.TempDir()})
		if src != "" || !strings.Contains(out, noZone) {
			t.Fatalf("the run mounted a database (zoneinfo_src %q):\n%s", src, out)
		}
		checkZoneAssignment(t, rec, "")
	})

	// The paste without the assignment mounts the shell's $GOROOT database:
	// the guest loads CET and another trace runs. If it ran the recorded
	// trace, this fixture could not tell the databases apart and the pastes
	// above would prove nothing.
	t.Run("pasted without the assignment", func(t *testing.T) {
		t.Setenv("ZONEINFO", "")
		rec, _, _ := record(t, map[string]string{"GOROOT": goroot, "ZONEINFO": short})
		assignment := " ZONEINFO=" + shellQuote(short)
		line := strings.Replace(rec.PlanReplay, assignment, "", 1)
		if line == rec.PlanReplay {
			t.Fatalf("the line does not hold %q:\n%s", assignment, rec.PlanReplay)
		}
		rc, pout, prep := pastedReplayLine(t, goldenBuildMangosim(t), line)
		got := oneRecord(prep)
		if rc != 1 || got == nil {
			t.Fatalf("the pasted line without ZONEINFO: exit %d, %d tests in its report, want exit 1 and one record\n%s", rc, len(prep.Tests), pout)
		}
		if got.TraceSHA256 == rec.TraceSHA256 || !strings.Contains(pout, loadedCET) {
			t.Errorf("the pasted line without ZONEINFO ran the recorded trace %s (recorded %s) or did not load CET: the fixture does not tell the two databases apart\n%s", got.TraceSHA256, rec.TraceSHA256, pout)
		}
	})
}

// TestExecReplayLineZoneinfoProcess is the user's path: `ZONEINFO=<abs>
// mangosim exec <wasm> ...` (what go test -exec 'mangosim exec' runs), one
// process and one environment for the run and its printed line, then the
// line pasted in a shell with no ZONEINFO. The printed line names the
// database the run mounted, though nothing in the printing process's
// environment differs from the recording's, and the paste runs the recorded
// trace again.
func TestExecReplayLineZoneinfoProcess(t *testing.T) {
	wasm := buildTestWasm(t, tzDir)
	bin := goldenBuildMangosim(t)
	goroot, _, _ := gorootZones(t)
	short := filepath.Join(t.TempDir(), "short.zip")
	if err := os.WriteFile(short, testZoneZip(t), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOROOT", goroot)
	t.Setenv("ZONEINFO", short) // the run's, in this one process environment
	c := exec.Command(bin, "exec", wasm, "-test.paniconexit0", "-test.timeout=10m0s", "-test.run=^TestZoneThenFail$")
	c.Dir = filepath.Join(testWd, tzDir)
	out := t.TempDir()
	c.Env = append(pasteEnv(bin), "MANGOSIM_SEEDS=1:1", "MANGOSIM_FAULTS=disk", "MANGOSIM_OUT="+out)
	var so, se bytes.Buffer
	c.Stdout, c.Stderr = &so, &se
	if err := c.Run(); err == nil {
		t.Fatalf("mangosim exec passed, want the fault failure\n%s%s", so.String(), se.String())
	}
	// The line the process recorded (its report.json) and printed.
	b, err := os.ReadFile(filepath.Join(execPkgOut(t, out, tzDir), "report.json"))
	if err != nil {
		t.Fatalf("%v\n%s%s", err, so.String(), se.String())
	}
	var prep execReport
	if err := json.Unmarshal(b, &prep); err != nil {
		t.Fatal(err)
	}
	tt := testByName(&prep, "TestZoneThenFail")
	if tt == nil || len(tt.Seeds) != 1 || tt.Seeds[0].PlanReplay == "" {
		t.Fatalf("no single TestZoneThenFail record with a plan replay line\n%s%s", so.String(), se.String())
	}
	line := tt.Seeds[0].PlanReplay
	if !strings.Contains(line, " ZONEINFO="+shellQuote(short)+" mangosim exec ") {
		t.Fatalf("the plan replay line does not name %s before mangosim exec:\n%s", short, line)
	}
	// When the process prints the line, it prints this one.
	for _, l := range strings.Split(so.String()+se.String(), "\n") {
		if _, rest, ok := strings.Cut(l, "plan replay: "); ok && rest != line {
			t.Errorf("the printed plan replay line %q differs from the recorded %q", rest, line)
		}
	}
	// The pasting shell: no ZONEINFO.
	t.Setenv("ZONEINFO", "")
	rc, pout, rep := pastedReplayLine(t, bin, line)
	got := oneRecord(rep)
	if rc != 1 || got == nil || !strings.Contains(pout, "unknown time zone Europe/Berlin") {
		t.Fatalf("the pasted line: exit %d, record %v; want the recorded failure under short.zip\n%s", rc, got, pout)
	}
}

// TestExecZoneinfoShrinkNone is shrink's row for a run that mounted no time
// zone database, the case TestExecZoneinfoShrink (exec_test.go) has no row
// for: a trace recorded as the exec side's "the run mounted none" row is (a
// GOROOT without a database and no $ZONEINFO: the guest fails on
// Europe/Berlin, which leaves a failing seed to shrink) shrinks, and the
// replay line it prints names none: no ZONEINFO= before mangosim exec,
// though the environment shrink runs in has a database
// ($GOROOT/lib/time/zoneinfo.zip), the one a pasted mangosim exec picks and
// the line must not pass off as the run's. -budget 2 is the smallest shrink
// that reaches the line: the original run and the final replay check, no
// candidate (TestShrinkExecBudgetNote's cut case), so the row costs one
// recording and two guest runs.
func TestExecZoneinfoShrinkNone(t *testing.T) {
	wasm := buildTestWasm(t, tzDir)
	// Skips without a database: the environment would have none for the
	// line to fall back to.
	goroot, _, _ := gorootZones(t)
	rc, so, rep := runExec(t, tzDir, wasm, map[string]string{"GOROOT": t.TempDir(), "MANGOSIM_SEEDS": "1:1", "MANGOSIM_FAULTS": "disk"}, "-test.run=^TestZoneThenFail$")
	tt := testByName(rep, "TestZoneThenFail")
	if rc != 1 || tt == nil || len(tt.Seeds) != 1 || tt.Seeds[0].Trace == "" {
		t.Fatalf("exit %d: no single TestZoneThenFail trace\n%s", rc, so)
	}
	// The run mounted none: its header records no database and its guest
	// could not load the zone.
	raw, err := os.ReadFile(tt.Seeds[0].Trace)
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := host.ReadTraceFile(raw, host.TraceForRerun)
	if err != nil {
		t.Fatal(err)
	}
	if src, sha := h.Exec["zoneinfo_src"], h.Exec["zoneinfo_sha256"]; src != "" || sha != "" || !strings.Contains(so, "unknown time zone Europe/Berlin") {
		t.Fatalf("the run mounted a database (zoneinfo_src %q, sha256 %q):\n%s", src, sha, so)
	}
	// The environment has a database; the run mounted none.
	t.Setenv("GOROOT", goroot)
	t.Setenv("ZONEINFO", "")
	var sout, serr bytes.Buffer
	if rc := shrinkCmd([]string{"-exec", tt.Seeds[0].Trace, "-o", filepath.Join(t.TempDir(), "shrunk.json"), "-budget", "2", "-q"}, &sout, &serr); rc != 0 {
		t.Fatalf("mangosim shrink -exec on a trace without a zoneinfo mount: rc %d\n%s%s", rc, sout.String(), serr.String())
	}
	var lines []string
	for _, l := range strings.Split(sout.String(), "\n") {
		if strings.HasPrefix(l, "mangosim shrink: replay: cd ") {
			lines = append(lines, l)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("%d replay lines in shrink's stdout, want 1:\n%s%s", len(lines), sout.String(), serr.String())
	}
	checkZoneLine(t, lines[0], "")
}

// checkZoneAssignment wants rec's plan replay line to set want, the whole
// " ZONEINFO=<path>" assignment, as the last thing before mangosim exec
// (where shrink's line sets it), and nothing of ZONEINFO when want is "".
func checkZoneAssignment(t *testing.T, rec *execRecord, want string) {
	t.Helper()
	checkZoneLine(t, rec.PlanReplay, want)
}

// checkZoneLine is checkZoneAssignment for one printed replay line: the one
// mangosim shrink -exec prints (TestExecZoneinfoShrinkNone).
func checkZoneLine(t *testing.T, line, want string) {
	t.Helper()
	head, _, ok := strings.Cut(line, " mangosim exec ")
	if !ok {
		t.Fatalf("no mangosim exec in the replay line:\n%s", line)
	}
	switch {
	case want == "" && strings.Contains(head, "ZONEINFO="):
		t.Errorf("the line names a ZONEINFO though the run mounted none:\n%s", line)
	case want != "" && !strings.HasSuffix(head, want):
		t.Errorf("the line does not end in %q before mangosim exec:\n%s", want, line)
	}
}
