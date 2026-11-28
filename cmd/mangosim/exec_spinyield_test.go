package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestExecSpinYieldOptions: MANGOSIM_SPIN_YIELD is a duration from 0 to 1s;
// unset and 0 are off.
func TestExecSpinYieldOptions(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == "MANGOSIM_SPIN_YIELD" {
				return v
			}
			return ""
		}
	}
	for v, want := range map[string]time.Duration{"": 0, "0": 0, "1ms": time.Millisecond, "1s": time.Second} {
		if o, err := execOptions(env(v)); err != nil || o.spinYield != want {
			t.Errorf("%q: %v, %v; want %v", v, o.spinYield, err, want)
		}
	}
	for _, v := range []string{"-1ms", "fast", "5", "2s"} {
		if _, err := execOptions(env(v)); err == nil || !strings.Contains(err.Error(), "MANGOSIM_SPIN_YIELD") {
			t.Errorf("%q: %v, want a MANGOSIM_SPIN_YIELD error", v, err)
		}
	}
}

const spinwriteDir = "testdata/exec/spinwrite"

// TestExecSpinYieldReachesEnd: a test that spins on fd_write until 5ms of
// virtual time pass finishes with MANGOSIM_SPIN_YIELD=1ms and is a timeout
// without it.
func TestExecSpinYieldReachesEnd(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, spinwriteDir))
	for _, tc := range []struct {
		y, rollup string
		rc        int
	}{{"1ms", rollStablePass, 0}, {"", rollTimeout, 1}} {
		env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_SPIN_YIELD": tc.y, "MANGOSIM_TIMEOUT": "3s"}
		rc, out, rep := runExec(t, spinwriteDir, wasm, env, "-test.run=^TestSpinUntil$")
		if tt := testByName(rep, "TestSpinUntil"); rc != tc.rc || tt == nil || tt.Rollup != tc.rollup {
			t.Fatalf("MANGOSIM_SPIN_YIELD=%q: rc=%d %+v, want rc=%d %s\n%s", tc.y, rc, tt, tc.rc, tc.rollup, out)
		}
	}
}

// TestExecSpinYieldHeader: the trace header records spinyield only when it
// is set, and a replay reads it back: TestSpin's trace depends on whether
// the spin waits moved the clock, so a replay that ignored the header would
// not be the identical trace.
func TestExecSpinYieldHeader(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, spinwriteDir))
	for _, y := range []string{"", "1ms"} {
		env := map[string]string{"MANGOSIM_SEEDS": "1:2", "MANGOSIM_J": "2", "MANGOSIM_SPIN_YIELD": y}
		_, out, rep := runExec(t, spinwriteDir, wasm, env, "-test.run=^TestSpin$")
		tt := testByName(rep, "TestSpin")
		if tt == nil || tt.Rollup != rollStableFail || tt.Seeds[0].Trace == "" {
			t.Fatalf("spinyield %q: %+v\n%s", y, tt, out)
		}
		rec := tt.Seeds[0]
		b, err := os.ReadFile(rec.Trace)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(b), `"spinyield"`); got != (y != "") {
			t.Fatalf("spinyield %q: header mentions spinyield = %v", y, got)
		}
		if got := bytes.Contains(b, []byte(" spinyield 1ms")); got != (y != "") {
			t.Fatalf("spinyield %q: trace has spin waits = %v", y, got)
		}
		var so, se bytes.Buffer
		if _, _ = replayFile(rec.Trace, "", "", &so, &se); !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
			t.Fatalf("spinyield %q: replay is not the identical trace:\n%s%s", y, so.String(), se.String())
		}
	}
}
