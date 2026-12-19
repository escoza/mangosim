package main

// The exec disk-call latency defaults (execWriteLatDefault 8us and
// execOpLatDefault 2us; MANGOSIM_READ_LAT keeps no default): the
// option rows, the one builder, the plan replay line, and the fixture they
// fix — examples/usname, a store that names files by the microsecond, whose
// two tests fail at their second file when the latencies are off and pass
// with them. The parse's off and malformed rows for all three variables are
// TestExecCallLatOptions; the header's write path is TestExecCallLatHeader.

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

// usnameDir is the fixture of the microsecond-name shape, examples/usname:
// each test names 100 files by the microsecond of a clock read, creates
// each with O_EXCL, and fails at the first name that is taken.
var usnameDir = filepath.Join(testWd, "..", "..", "examples", "usname")

// TestExecUsLatDefaults: unset, the two defaults are on (2us each, READ_LAT
// 0); 0 and 0s turn each off; a value replaces the default; the one builder
// (R1) carries them into host.Config.Disk and leaves ReadLat 0; and a spec
// built without execOptions carries none of them, so nothing but the exec
// option parse injects the defaults (raftsim, sweep and bench keep
// host.Config.Disk zero; the end-to-end half is scripts/pingate.sh and
// scripts/targethash.sh, quoted in the PR body).
func TestExecUsLatDefaults(t *testing.T) {
	o, err := execOptions(func(string) string { return "" })
	if err != nil {
		t.Fatalf("unset: %v", err)
	}
	if o.writeLat != execWriteLatDefault || o.opLat != execOpLatDefault || o.readLat != 0 {
		t.Fatalf("unset: write %v op %v read %v; want write %v, op %v, read 0", o.writeLat, o.opLat, o.readLat, execWriteLatDefault, execOpLatDefault)
	}
	if execWriteLatDefault != 8*time.Microsecond {
		t.Fatalf("execWriteLatDefault is %v, want 8us: the bench's write p50, which the clock-fidelity plan's 7.4 raises the default to when it is above the 2us least value", execWriteLatDefault)
	}
	if execOpLatDefault != 2*time.Microsecond {
		t.Fatalf("execOpLatDefault is %v, want 2us: the least value whose lowest draw is one microsecond (a latency draw is uniform in [x/2, 3x/2) of the value, so a lower one can leave two names of the shape in one microsecond); the bench's pooled metadata p50 stayed under it", execOpLatDefault)
	}
	for env, cases := range map[string][]struct {
		v    string
		want time.Duration
	}{
		// every value row spells a value, which replaces the default; the
		// unset row above is what asserts the defaults themselves
		"MANGOSIM_WRITE_LAT": {{"0", 0}, {"0s", 0}, {"2us", 2 * time.Microsecond}, {"5us", 5 * time.Microsecond}},
		"MANGOSIM_OP_LAT":    {{"0", 0}, {"0s", 0}, {"8us", 8 * time.Microsecond}, {"5us", 5 * time.Microsecond}},
		"MANGOSIM_READ_LAT":  {{"", 0}, {"0", 0}, {"2us", 2 * time.Microsecond}},
	} {
		for _, c := range cases {
			o, err := execOptions(func(k string) string {
				if k == env {
					return c.v
				}
				return ""
			})
			if err != nil {
				t.Fatalf("%s=%q: %v", env, c.v, err)
			}
			if got := o.callLat(env); got != c.want {
				t.Errorf("%s=%q: %v, want %v", env, c.v, got, c.want)
			}
		}
	}
	// the one builder (R1): the defaults reach host.Config.Disk through the
	// plan's spec, and READ_LAT does not
	spec := (&execPlan{o: o}).spec(host.CrashSeeded)
	cfg := execHostConfig(context.Background(), host.DefaultCompiler(), false, spec, 1, nil, "", nil, nil, nil, nil)
	if cfg.Disk.WriteLat != execWriteLatDefault || cfg.Disk.OpLat != execOpLatDefault || cfg.Disk.ReadLat != 0 {
		t.Fatalf("execHostConfig: disk write %v op %v read %v; want write %v, op %v, read 0", cfg.Disk.WriteLat, cfg.Disk.OpLat, cfg.Disk.ReadLat, execWriteLatDefault, execOpLatDefault)
	}
	// a spec of zeros builds a config of zeros: the builder injects no
	// default of its own
	zero := execHostConfig(context.Background(), host.DefaultCompiler(), false, execHostSpec{crash: host.CrashSeeded}, 1, nil, "", nil, nil, nil, nil)
	if zero.Disk.WriteLat != 0 || zero.Disk.OpLat != 0 || zero.Disk.ReadLat != 0 {
		t.Fatalf("execHostConfig of a zero spec: disk write %v op %v read %v; want all 0", zero.Disk.WriteLat, zero.Disk.OpLat, zero.Disk.ReadLat)
	}
}

// TestExecUsLatReplayLine: the plan replay line names a latency only when
// the recorded value differs from its default, which a pasted command runs
// anyway: a trace recorded at the defaults omits both, a trace recorded
// before the default or with both off (no header keys) names 0s for each,
// and a trace recorded with a custom value names it. The clock step's own
// rows are TestExecClockStepReplayLine.
func TestExecUsLatReplayLine(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a test binary and shrinks three traces")
	}
	wasm := buildTestWasm(t, filepath.Join(testWd, faultsDir))
	for _, row := range []struct {
		name string
		env  map[string]string
		want string // the line's latency settings, or "" for none
	}{
		{"defaults", nil, ""},
		{"off", map[string]string{"MANGOSIM_WRITE_LAT": "0", "MANGOSIM_OP_LAT": "0"}, " MANGOSIM_WRITE_LAT=0s MANGOSIM_OP_LAT=0s "},
		{"custom", map[string]string{"MANGOSIM_WRITE_LAT": "5us", "MANGOSIM_OP_LAT": "0"}, " MANGOSIM_WRITE_LAT=5us MANGOSIM_OP_LAT=0s "},
	} {
		env := map[string]string{"MANGOSIM_SEEDS": "1:6", "MANGOSIM_J": "2", "MANGOSIM_FAULTS": "net", "MANGOSIM_FAULT_RATE": "1"}
		for k, v := range row.env {
			env[k] = v
		}
		_, out, rep := runExec(t, faultsDir, wasm, env, "-test.run=^TestTCPEcho$")
		tt := testByName(rep, "TestTCPEcho")
		if tt == nil {
			t.Fatalf("%s: no TestTCPEcho:\n%s", row.name, out)
		}
		var rec *execRecord
		for i := range tt.Seeds {
			if s := &tt.Seeds[i]; s.Class == clsFaultFail && s.FaultsInjected >= 2 && s.FaultPlan != "" {
				rec = s
				break
			}
		}
		if rec == nil {
			t.Fatalf("%s: no fault-fail seed with 2+ faults:\n%s", row.name, out)
		}
		var so, se bytes.Buffer
		if rc := shrinkCmd([]string{"-exec", rec.Trace, "-o", filepath.Join(t.TempDir(), "s.json"), "-budget", "40", "-q"}, &so, &se); rc != 0 {
			t.Fatalf("%s: shrink -exec: rc %d\n%s%s", row.name, rc, so.String(), se.String())
		}
		line := so.String()
		// Both keys are checked: the defaults row wants neither named (each
		// recorded value is its own default, execReplayDefaultOn), so a
		// swapped or dropped default there names the value of one key under
		// the other's default.
		for _, key := range []string{"MANGOSIM_WRITE_LAT", "MANGOSIM_OP_LAT"} {
			got := strings.Contains(line, key+"=")
			if got != (row.want != "") || (row.want != "" && !strings.Contains(line, row.want)) {
				t.Errorf("%s: the replay line sets %s = %v, want %q:\n%s", row.name, key, got, row.want, line)
			}
		}
	}
}

// TestUsNamesUnderExec: the defaults fix the fixture, and each latency value
// the docs name does what the measured table says (examples/usname/README.md,
// job clockus-m2). With them (unset) both tests stable-pass on every seed;
// with both off they stable-fail at the second file, as every release before
// the defaults ran; with a 1us write alone the 16-write test passes (sixteen
// draws of at least half a microsecond always cross) and the one-write test
// fails (one draw can stay in the same microsecond); 2us of one kind alone
// passes both (one draw of at least a microsecond never stays).
func TestUsNamesUnderExec(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the fixture's test binary and runs it under exec")
	}
	wasm := buildTestWasm(t, usnameDir)
	for _, row := range []struct {
		name string
		env  map[string]string
		pass map[string]bool // the tests the row wants stable-pass; the others stable-fail at file 2
	}{
		{"defaults", nil, map[string]bool{"TestUsNamesBuffered": true, "TestUsNamesOneWrite": true}},
		{"off", map[string]string{"MANGOSIM_WRITE_LAT": "0", "MANGOSIM_OP_LAT": "0"}, nil},
		{"write1us", map[string]string{"MANGOSIM_WRITE_LAT": "1us", "MANGOSIM_OP_LAT": "0"}, map[string]bool{"TestUsNamesBuffered": true}},
		{"write2us", map[string]string{"MANGOSIM_WRITE_LAT": "2us", "MANGOSIM_OP_LAT": "0"}, map[string]bool{"TestUsNamesBuffered": true, "TestUsNamesOneWrite": true}},
		{"op2us", map[string]string{"MANGOSIM_WRITE_LAT": "0", "MANGOSIM_OP_LAT": "2us"}, map[string]bool{"TestUsNamesBuffered": true, "TestUsNamesOneWrite": true}},
	} {
		env := map[string]string{"MANGOSIM_SEEDS": "1:5", "MANGOSIM_J": "2"}
		for k, v := range row.env {
			env[k] = v
		}
		rc, out, rep := runExec(t, usnameDir, wasm, env)
		// the package exits 0 only when every test passes; a row with a
		// wanted-failing test exits 1 however the others come out
		wantRC := 1
		if len(row.pass) == 2 {
			wantRC = 0
		}
		if rc != wantRC {
			t.Fatalf("%s: exit %d, want %d:\n%s", row.name, rc, wantRC, out)
		}
		for _, name := range []string{"TestUsNamesBuffered", "TestUsNamesOneWrite"} {
			tt := testByName(rep, name)
			if tt == nil {
				t.Fatalf("%s: no %s:\n%s", row.name, name, out)
			}
			if row.pass[name] {
				if tt.Rollup != rollStablePass || len(tt.Failing) != 0 || len(tt.Seeds) != 5 {
					t.Fatalf("%s: %s: rollup %s, failing %v over %d seeds; want stable-pass over 5\n%s", row.name, name, tt.Rollup, tt.Failing, len(tt.Seeds), out)
				}
				continue
			}
			if tt.Rollup != rollStableFail || len(tt.Failing) != 5 {
				t.Fatalf("%s: %s: rollup %s, failing %v; want stable-fail on every seed\n%s", row.name, name, tt.Rollup, tt.Failing, out)
			}
			// the taken name is the second file's: the two reads fell in one
			// microsecond (the guest's failure line is in the failing seed's
			// trace; a record keeps no output of its own; wasip1 spells EEXIST
			// "File exists")
			b, err := os.ReadFile(tt.Seeds[0].Trace)
			if err != nil {
				t.Fatal(err)
			}
			lb := strings.ToLower(string(b))
			if !strings.Contains(lb, "file 2: create") || !strings.Contains(lb, "file exists") {
				t.Fatalf("%s: %s does not fail at its second file's O_EXCL create:\n%s", row.name, name, tailLines(b, 20))
			}
		}
	}
}

// TestUsNamesDupCaught: the defaults never excuse a real collision. The
// fixture's TestUsNamesDup (behind MANGOSIM_DEMO_BUG, the examples' bug
// switch) chooses the same microsecond twice on purpose; under exec with
// the defaults on, O_EXCL refuses the second create and the run fails
// naming it. Without the switch the test skips and the run passes.
func TestUsNamesDupCaught(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the fixture's test binary")
	}
	wasm := buildTestWasm(t, usnameDir)
	rc, out, rep := runExec(t, usnameDir, wasm, map[string]string{"MANGOSIM_DEMO_BUG": "1", "MANGOSIM_SEEDS": "1:2"}, "-test.run=^TestUsNamesDup$")
	tt := testByName(rep, "TestUsNamesDup")
	if rc != 1 || tt == nil || tt.Rollup != rollStableFail || len(tt.Failing) != 2 {
		t.Fatalf("dup with MANGOSIM_DEMO_BUG=1: exit %d, %+v; want exit 1 and a stable-fail\n%s", rc, tt, out)
	}
	b, err := os.ReadFile(tt.Seeds[0].Trace)
	if err != nil {
		t.Fatal(err)
	}
	// the guest's failure line names the refusal (wasip1 spells EEXIST "File
	// exists") and the fixture's own mark, which only the caught path prints
	lb := strings.ToLower(string(b))
	if !strings.Contains(lb, "file exists") || !strings.Contains(lb, "a real collision, not the clock") {
		t.Fatalf("dup with MANGOSIM_DEMO_BUG=1: the failure does not name the O_EXCL refusal:\n%s", tailLines(b, 20))
	}
	rc, out, rep = runExec(t, usnameDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:2"}, "-test.run=^TestUsNamesDup$")
	if rc != 0 {
		t.Fatalf("dup without the switch: exit %d, want 0 (the test is its control):\n%s", rc, out)
	}
	if tt := testByName(rep, "TestUsNamesDup"); tt != nil && len(tt.Failing) != 0 {
		t.Fatalf("dup without the switch: %s failing %v, want none", tt.Rollup, tt.Failing)
	}
}
