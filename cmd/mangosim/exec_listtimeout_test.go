package main

import (
	"testing"
	"time"
)

// TestListTimeout: the run that lists the tests is bounded by execListTimeout,
// or by MANGOSIM_TIMEOUT when that is larger, never by a shorter MANGOSIM_TIMEOUT.
func TestListTimeout(t *testing.T) {
	for _, c := range []struct{ env, want time.Duration }{
		{time.Millisecond, execListTimeout},
		{3 * time.Second, execListTimeout},
		{execListTimeout, execListTimeout},
		{time.Hour, time.Hour},
	} {
		o, err := execOptions(func(k string) string {
			if k == "MANGOSIM_TIMEOUT" {
				return c.env.String()
			}
			return ""
		})
		if err != nil {
			t.Fatal(err)
		}
		if o.timeout != c.env {
			t.Errorf("MANGOSIM_TIMEOUT=%v: per-test budget %v", c.env, o.timeout)
		}
		if got := o.listTimeout(); got != c.want {
			t.Errorf("MANGOSIM_TIMEOUT=%v: listing budget %v, want %v", c.env, got, c.want)
		}
	}
	o, _ := execOptions(func(string) string { return "" })
	if o.timeout != 60*time.Second || o.listTimeout() != execListTimeout {
		t.Errorf("defaults: per-test %v, listing %v", o.timeout, o.listTimeout())
	}
}

// TestExecListNotBoundByTimeout: MANGOSIM_TIMEOUT is a per-(test, seed) budget.
// With one no run can meet (1ns: the wall limit has passed by the run's first
// scheduler step), the run that lists the tests must still finish, so every
// test is reported (as a timeout), instead of
// "listing tests: ... context deadline exceeded" and no report (the load flake
// of TestExecClassify: a 3s budget, and listing took 3.3s).
func TestExecListNotBoundByTimeout(t *testing.T) {
	wasm := buildTestWasm(t, classifyDir)
	rc, out, rep := runExec(t, classifyDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_TIMEOUT": "1ns", "MANGOSIM_J": "4"})
	if rc != 1 || len(rep.Tests) == 0 {
		t.Fatalf("exit %d, %d tests in the report, want exit 1 and the listed tests\n%s", rc, len(rep.Tests), out)
	}
	for _, tt := range rep.Tests {
		if tt.Rollup != rollTimeout {
			t.Errorf("%s: rollup %s, want %s (1ns budget)", tt.Name, tt.Rollup, rollTimeout)
		}
	}
}
