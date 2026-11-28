package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestExecClockChargeOptions: MANGOSIM_CLOCK_CHARGE is a duration >= 0; unset
// and 0 are off.
func TestExecClockChargeOptions(t *testing.T) {
	for v, want := range map[string]time.Duration{"": 0, "0": 0, "1us": time.Microsecond, "250ns": 250 * time.Nanosecond} {
		o, err := execOptions(func(k string) string {
			if k == "MANGOSIM_CLOCK_CHARGE" {
				return v
			}
			return ""
		})
		if err != nil || o.clockCharge != want {
			t.Errorf("%q: %v, %v; want %v", v, o.clockCharge, err, want)
		}
	}
	for _, v := range []string{"-1us", "fast", "5"} {
		_, err := execOptions(func(k string) string {
			if k == "MANGOSIM_CLOCK_CHARGE" {
				return v
			}
			return ""
		})
		if err == nil || !strings.Contains(err.Error(), "MANGOSIM_CLOCK_CHARGE") {
			t.Errorf("%q: %v, want a MANGOSIM_CLOCK_CHARGE error", v, err)
		}
	}
}

const clockspinDir = "testdata/exec/clockspin"

// TestExecClockChargeHeader: the trace header records the charge only when
// it is set, and a replay reads it back: the clockspin guest spins on the
// clock, so a replay that ignored the header would run it with the charge
// off, take the other branch and not be the identical trace.
func TestExecClockChargeHeader(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, clockspinDir))
	for _, cc := range []string{"", "1us"} {
		env := map[string]string{"MANGOSIM_SEEDS": "1:3", "MANGOSIM_J": "2", "MANGOSIM_CLOCK_CHARGE": cc}
		_, out, rep := runExec(t, clockspinDir, wasm, env)
		tt := testByName(rep, "TestSpin")
		if tt == nil || tt.Rollup != rollStableFail || tt.Seeds[0].Trace == "" {
			t.Fatalf("charge %q: %+v\n%s", cc, tt, out)
		}
		rec := tt.Seeds[0]
		b, err := os.ReadFile(rec.Trace)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(b), "clock_charge"); got != (cc != "") {
			t.Fatalf("charge %q: header mentions clock_charge = %v", cc, got)
		}
		var so, se bytes.Buffer
		if _, _ = replayFile(rec.Trace, "", "", &so, &se); !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
			t.Fatalf("charge %q: replay is not the identical trace:\n%s%s", cc, so.String(), se.String())
		}
	}
}
