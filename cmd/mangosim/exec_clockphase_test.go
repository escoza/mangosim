package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// TestExecClockPhaseOptions: MANGOSIM_CLOCK_PHASE is none or seed; unset is
// none; anything else is refused at the edge (R3).
func TestExecClockPhaseOptions(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == "MANGOSIM_CLOCK_PHASE" {
				return v
			}
			return ""
		}
	}
	for v, want := range map[string]host.ClockPhaseMode{"": host.ClockPhaseNone, "none": host.ClockPhaseNone, "seed": host.ClockPhaseSeed} {
		o, err := execOptions(env(v))
		if err != nil || o.clockPhase != want {
			t.Errorf("%q: %v, %v; want %v", v, o.clockPhase, err, want)
		}
	}
	for _, v := range []string{"on", "1", "Seed", " seed"} {
		if _, err := execOptions(env(v)); err == nil || !strings.Contains(err.Error(), "MANGOSIM_CLOCK_PHASE") {
			t.Errorf("%q: %v, want a MANGOSIM_CLOCK_PHASE error", v, err)
		}
	}
	// the one builder (R1) carries the mode into host.Config
	for _, m := range []host.ClockPhaseMode{host.ClockPhaseNone, host.ClockPhaseSeed} {
		if cfg := execHostConfig(context.Background(), host.DefaultCompiler(), false, execHostSpec{clockPhase: m, crash: host.CrashSeeded}, 1, nil, "", nil, nil, nil, nil); cfg.ClockPhase != m {
			t.Errorf("execHostConfig: ClockPhase %v, want %v", cfg.ClockPhase, m)
		}
	}
}

const clockphaseDir = "testdata/exec/clockphase"

// TestExecClockPhaseHeader: the trace header records clock_phase=seed only
// when the phase is on, and a replay reads it back: the fixture sleeps by a
// wall-clock branch, so a replay that ignored the header would run with the
// phase off, take the other branch and not be the identical trace. A header
// without the key replays as none (the off run's own replay), and a header
// with a bad value is refused. In both modes the file's mtime is in the
// second of the time.Now before the write.
func TestExecClockPhaseHeader(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, clockphaseDir))
	for _, cp := range []string{"", "seed"} {
		env := map[string]string{"MANGOSIM_SEEDS": "1:3", "MANGOSIM_J": "2", "MANGOSIM_CLOCK_PHASE": cp}
		_, out, rep := runExec(t, clockphaseDir, wasm, env)
		tt := testByName(rep, "TestPhase")
		if tt == nil || tt.Rollup != rollStableFail || tt.Seeds[0].Trace == "" {
			t.Fatalf("phase %q: %+v\n%s", cp, tt, out)
		}
		rec := tt.Seeds[0]
		b, err := os.ReadFile(rec.Trace)
		if err != nil {
			t.Fatal(err)
		}
		hdr, _, _ := bytes.Cut(b, []byte("\n"))
		if got := strings.Contains(string(hdr), `"clock_phase":"seed"`); got != (cp == "seed") {
			t.Fatalf("phase %q: header has clock_phase=seed = %v:\n%s", cp, got, hdr)
		}
		if !bytes.Contains(b, []byte("consistent=true off="+map[string]string{"": "true", "seed": "false"}[cp])) {
			t.Fatalf("phase %q: the guest saw a file time out of step with time.Now, or the wrong base:\n%s", cp, tailLines(b, 15))
		}
		var so, se bytes.Buffer
		if _, _ = replayFile(rec.Trace, "", "", &so, &se); !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
			t.Fatalf("phase %q: replay is not the identical trace:\n%s%s", cp, so.String(), se.String())
		}
		if cp == "seed" {
			bad := filepath.Join(t.TempDir(), "bad.trace")
			if err := os.WriteFile(bad, bytes.Replace(b, []byte(`"clock_phase":"seed"`), []byte(`"clock_phase":"none"`), 1), 0o644); err != nil {
				t.Fatal(err)
			}
			so.Reset()
			se.Reset()
			if _, _ = replayFile(bad, "", "", &so, &se); !strings.Contains(so.String()+se.String(), "clock_phase") {
				t.Fatalf("a clock_phase=none header was not refused:\n%s%s", so.String(), se.String())
			}
		}
	}
}

// tailLines is the last n lines of b.
func tailLines(b []byte, n int) string {
	l := strings.Split(string(b), "\n")
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return strings.Join(l, "\n")
}
