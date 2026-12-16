package main

// The ignored-setting warning: what mangosim exec says for a MANGOSIM_ name
// in its environment that it does not use (execIgnoredEnv), and that the
// saying changes no verdict, exit code or trace.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// yieldLine is the warning for the setting that named the problem
// (docs/concepts.md, "The yield set"): the yield percent is -yield of
// mangosim and mangosim sweep, never exec's, and the sched set is what works
// here.
var yieldLine = `mangosim exec: warning: MANGOSIM_YIELD has no effect under mangosim exec (build the guest with the sched standard-library set and set MANGOSIM_SCHED instead; see "Schedule exploration" in docs/concepts.md)`

// seedLine is the unknown-name warning the plan's misspelling gives:
// MANGOSIM_SEED is the lab probe's name, one edit from the seed range.
var seedLine = "mangosim exec: warning: unknown setting MANGOSIM_SEED (did you mean MANGOSIM_SEEDS?)"

// envVarNames is every envSettings row's name whose exec use is use.
func envVarNames(use execUse) []string {
	var names []string
	for i := range envSettings {
		if envSettings[i].exec == use {
			names = append(names, envSettings[i].name)
		}
	}
	return names
}

// TestExecIgnoredEnvLines: one row per class of name and shape the warning
// must tell apart, over the environment as NAME=VALUE strings.
func TestExecIgnoredEnvLines(t *testing.T) {
	rows := []struct {
		name    string
		environ []string
		want    []string
	}{
		{"no environment", nil, nil},
		{"no MANGOSIM_ name", []string{"PATH=/bin", "GOFLAGS=-trimpath"}, nil},
		{"the yield setting", []string{"MANGOSIM_YIELD=50"}, []string{yieldLine}},
		{"another command's setting", []string{"MANGOSIM_STRICT_HOST=1"}, []string{"mangosim exec: warning: MANGOSIM_STRICT_HOST has no effect under mangosim exec"}},
		{"a setting read here, empty value", []string{"MANGOSIM_OUT="}, nil},
		{"an unused name set empty still warns", []string{"MANGOSIM_ALLOW_UDP="}, []string{"mangosim exec: warning: MANGOSIM_ALLOW_UDP has no effect under mangosim exec"}},
		{"a misspelling with one near match", []string{"MANGOSIM_SEED=1:200"}, []string{seedLine}},
		{"a misspelling with no near match", []string{"MANGOSIM_WEATHER=1"}, []string{"mangosim exec: warning: unknown setting MANGOSIM_WEATHER"}},
		{"a misspelling with two equally near matches", []string{"MANGOSIM_FJ=1"}, []string{"mangosim exec: warning: unknown setting MANGOSIM_FJ"}},
		{"a slip of the letter case", []string{"MANGOSIM_sched=fifo"}, []string{"mangosim exec: warning: unknown setting MANGOSIM_sched (did you mean MANGOSIM_SCHED?)"}},
		{"the lab probe's name", []string{"MANGOSIM_FD=3"}, []string{"mangosim exec: warning: unknown setting MANGOSIM_FD (did you mean MANGOSIM_FS?)"}},
		{"a repeated name warns once", []string{"MANGOSIM_YIELD=50", "PATH=/bin", "MANGOSIM_YIELD=80"}, []string{yieldLine}},
		{"six unknown names: five lines and the count", []string{
			"MANGOSIM_XQZ=1", "MANGOSIM_XQW=1", "MANGOSIM_XQQ=1", "MANGOSIM_XQE=1", "MANGOSIM_XQR=1", "MANGOSIM_XQY=1",
		}, []string{
			"mangosim exec: warning: unknown setting MANGOSIM_XQE",
			"mangosim exec: warning: unknown setting MANGOSIM_XQQ",
			"mangosim exec: warning: unknown setting MANGOSIM_XQR",
			"mangosim exec: warning: unknown setting MANGOSIM_XQW",
			"mangosim exec: warning: unknown setting MANGOSIM_XQY",
			"mangosim exec: warning: 1 further unused MANGOSIM_ names",
		}},
	}
	for _, q := range envVarNames(execQuiet) {
		rows = append(rows, struct {
			name    string
			environ []string
			want    []string
		}{"quiet, set: " + q, []string{q + "=1"}, nil})
	}
	var quietAll []string
	for _, q := range envVarNames(execQuiet) {
		quietAll = append(quietAll, q+"=")
	}
	quietAll = append(quietAll, "MANGOSIM_ENV_GOFLAGS=-p=2 -trimpath")
	rows = append(rows, struct {
		name    string
		environ []string
		want    []string
	}{"every quiet name at once", quietAll, nil})
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			got := execIgnoredEnv(r.environ)
			if !slices.Equal(got, r.want) {
				t.Fatalf("execIgnoredEnv(%q) =\n%s\nwant\n%s", r.environ, strings.Join(got, "\n"), strings.Join(r.want, "\n"))
			}
		})
	}
}

// TestExecIgnoredEnvReadAndWarnSettings: every setting exec reads warns about
// nothing, at any value, and every setting of another command warns exactly
// once, naming itself; the one with a working spelling here names it.
func TestExecIgnoredEnvReadAndWarnSettings(t *testing.T) {
	var environ []string
	for _, name := range envVarNames(execReads) {
		environ = append(environ, name+"=1")
	}
	environ = append(environ, "MANGOSIM_SEEDS=1:200", "MANGOSIM_OUT=", "MANGOSIM_CACHE=off", "MANGOSIM_FS=posix", "MANGOSIM_SCHED=random")
	if got := execIgnoredEnv(environ); len(got) != 0 {
		t.Fatalf("every setting exec reads, set: %d lines\n%s", len(got), strings.Join(got, "\n"))
	}
	for _, name := range envVarNames(execWarns) {
		lines := execIgnoredEnv([]string{name + "=1"})
		if len(lines) != 1 || !strings.Contains(lines[0], name+" has no effect under mangosim exec") {
			t.Fatalf("%s=1: %q, want one \"has no effect under mangosim exec\" line naming it", name, lines)
		}
	}
	if lines := execIgnoredEnv([]string{"MANGOSIM_YIELD=50"}); len(lines) != 1 || !strings.Contains(lines[0], "MANGOSIM_SCHED") {
		t.Fatalf("MANGOSIM_YIELD=1: %q, want the line that names MANGOSIM_SCHED as the way to order goroutines here", lines)
	}
}

// TestExecIgnoredEnvSuggests: the suggestion comes only from the settings
// exec reads, only within edit distance 2, and only when the nearest one
// stands strictly nearer than every other; no setting that near, or two
// equally near, says nothing.
func TestExecIgnoredEnvSuggests(t *testing.T) {
	rows := []struct {
		name string
		in   string
		want string
	}{
		{"the seed range", "MANGOSIM_SEED", "MANGOSIM_SEEDS"},
		{"a case slip", "MANGOSIM_seeds", "MANGOSIM_SEEDS"},
		{"one letter off", "MANGOSIM_SCHEDX", "MANGOSIM_SCHED"},
		{"far from everything", "MANGOSIM_WEATHER", ""},
		{"two settings equally near", "MANGOSIM_FJ", ""},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			if got := execIgnoredSuggest(r.in); got != r.want {
				t.Fatalf("execIgnoredSuggest(%q) = %q, want %q", r.in, got, r.want)
			}
		})
	}
	for i := range envSettings {
		if d := execEnvDistance(envSettings[i].name, envSettings[i].name); d != 0 {
			t.Errorf("execEnvDistance(%q, itself) = %d", envSettings[i].name, d)
		}
	}
	if d := execEnvDistance("MANGOSIM_TIMEOUT", "MANGOSIM_OUT"); d <= execIgnoredDistance {
		t.Errorf("execEnvDistance(MANGOSIM_TIMEOUT, MANGOSIM_OUT) = %d, want past %d", d, execIgnoredDistance)
	}
}

// execMainEnv runs mangosim exec on wasm in dir with env as its whole
// environment, through the process edge with that same environment as the
// process's environ (execEdge.environ), the way execCmd hands os.Environ
// over: the ignored-setting warning enumerates it. exe stays empty, so the
// process never supervises (newExecSup) and every run is checked.
func execMainEnv(t *testing.T, dir, wasm string, env map[string]string, args ...string) (int, string, *execReport) {
	t.Helper()
	if env == nil {
		env = map[string]string{}
	}
	if env["MANGOSIM_OUT"] == "" {
		env["MANGOSIM_OUT"] = t.TempDir()
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(testWd, dir)
	}
	t.Chdir(dir)
	var kvs []string
	for k, v := range env {
		kvs = append(kvs, k+"="+v)
	}
	slices.Sort(kvs)
	var so, se bytes.Buffer
	rc := execMainEdge(&execEdge{environ: func() []string { return kvs }}, append([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s"}, args...), func(k string) string { return env[k] }, &so, &se)
	var rep execReport
	if b, err := os.ReadFile(filepath.Join(execPkgOut(t, env["MANGOSIM_OUT"], dir), "report.json")); err == nil {
		if err := json.Unmarshal(b, &rep); err != nil {
			t.Fatal(err)
		}
	}
	return rc, se.String(), &rep
}

// baseExecEnv is the environment of the run without MANGOSIM_YIELD: the same
// settings the run with it hands exec, minus that one name.
func baseExecEnv() map[string]string {
	return map[string]string{"MANGOSIM_CACHE": "off", "MANGOSIM_SEEDS": "1:2"}
}

// TestExecIgnoredEnvRun: MANGOSIM_YIELD set under mangosim exec says itself
// once, ahead of the run's own stderr, and changes no exit code and no trace
// hash against the same run without it (docs/concepts.md: the yield set does
// not apply to mangosim exec). A misspelt seed range says the near match.
func TestExecIgnoredEnvRun(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a test binary and runs a guest")
	}
	wasm := buildTestWasm(t, classifyDir, "-trimpath")
	rc, se, rep := execMainEnv(t, classifyDir, wasm, baseExecEnv(), "-test.run=^TestPass$")
	if rc != 0 {
		t.Fatalf("without MANGOSIM_YIELD: exit %d\n%s", rc, se)
	}
	if strings.Contains(se, "has no effect under mangosim exec") || strings.Contains(se, "unknown setting") {
		t.Fatalf("without MANGOSIM_YIELD: the run warned about its environment anyway\n%s", se)
	}
	rc2, se2, rep2 := execMainEnv(t, classifyDir, wasm, map[string]string{"MANGOSIM_YIELD": "50", "MANGOSIM_CACHE": "off", "MANGOSIM_SEEDS": "1:2"}, "-test.run=^TestPass$")
	if rc2 != rc {
		t.Fatalf("with MANGOSIM_YIELD: exit %d, want the same %d\n%s", rc2, rc, se2)
	}
	if n := strings.Count(se2, "has no effect under mangosim exec"); n != 1 {
		t.Fatalf("MANGOSIM_YIELD: the warning says itself %d times over 2 seeds, want once:\n%s", n, se2)
	}
	if !strings.HasPrefix(se2, yieldLine+"\n") {
		t.Fatalf("the warning is not the run's first stderr line:\n%s", se2)
	}
	for i := range rep.Tests {
		for j := range rep.Tests[i].Seeds {
			a, b := rep.Tests[i].Seeds[j], rep2.Tests[i].Seeds[j]
			if a.Class != b.Class || a.TraceSHA256 != b.TraceSHA256 {
				t.Fatalf("%s seed %d: without MANGOSIM_YIELD %s (trace %s), with it %s (trace %s): the warning changed the run", rep.Tests[i].Name, a.Seed, a.Class, a.TraceSHA256, b.Class, b.TraceSHA256)
			}
		}
	}
	rc3, se3, _ := execMainEnv(t, classifyDir, wasm, map[string]string{"MANGOSIM_SEED": "1:200", "MANGOSIM_CACHE": "off", "MANGOSIM_SEEDS": "1:2"}, "-test.run=^TestPass$")
	if rc3 != rc || !strings.Contains(se3, seedLine) {
		t.Fatalf("MANGOSIM_SEED=1:200: exit %d, stderr\n%s\nwant exit %d and\n%s", rc3, se3, rc, seedLine)
	}
}

// TestExecIgnoredEnvQuietForms: the forms that run no test say nothing about
// the environment. The help answers, an argument-less run prints the help,
// and the MANGOSIM_REPLAY form is mangosim replay — whose settings the trace
// carries, MANGOSIM_STRICT_HOST among them — so a warning there would lie.
// Each row's environment holds three names this command does not use.
func TestExecIgnoredEnvQuietForms(t *testing.T) {
	kvs := []string{"MANGOSIM_SEED=7", "MANGOSIM_STRICT_HOST=1", "MANGOSIM_YIELD=50"}
	slices.Sort(kvs)
	getenv := func(k string) string {
		if k == "MANGOSIM_REPLAY" {
			return filepath.Join(t.TempDir(), "missing-trace")
		}
		return ""
	}
	var so, se bytes.Buffer
	if rc := execMainEdge(&execEdge{environ: func() []string { return kvs }}, []string{"-h"}, getenv, &so, &se); rc != 0 || so.Len() == 0 || se.Len() != 0 {
		t.Fatalf("-h: exit %d, stdout %d bytes, stderr %q; want the help on stdout and nothing on stderr", rc, so.Len(), se.String())
	}
	so.Reset()
	se.Reset()
	if rc := execMainEdge(&execEdge{environ: func() []string { return kvs }}, nil, getenv, &so, &se); rc != 2 || se.Len() == 0 || so.Len() != 0 {
		t.Fatalf("no arguments: exit %d, stdout %d bytes, stderr %d bytes; want the help refused on stderr alone", rc, so.Len(), se.Len())
	}
	so.Reset()
	se.Reset()
	rc := execMainEdge(&execEdge{environ: func() []string { return kvs }}, []string{"missing/pkg.test.wasm"}, getenv, &so, &se)
	if rc != 2 || !strings.Contains(se.String(), "no such file") {
		t.Fatalf("MANGOSIM_REPLAY of a missing trace: exit %d, stderr %q; want replay's refusal", rc, se.String())
	}
	if got := se.String(); strings.Contains(got, "unknown setting") || strings.Contains(got, "has no effect under mangosim exec") {
		t.Fatalf("the replay form warned about the environment:\n%s", got)
	}
}

// TestExecIgnoredEnvWorkerSilent: a worker whose control pipe is bogus ends
// at the dial (exit 2) and says nothing about the environment: the supervisor
// that started it printed the warning already, and no run was made.
func TestExecIgnoredEnvWorkerSilent(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a test binary")
	}
	wasm := buildTestWasm(t, classifyDir, "-trimpath")
	env := map[string]string{execWorkerEnv: filepath.Join(t.TempDir(), "missing"), "MANGOSIM_YIELD": "50", "MANGOSIM_OUT": t.TempDir()}
	t.Chdir(filepath.Join(testWd, classifyDir))
	var kvs []string
	for k, v := range env {
		kvs = append(kvs, k+"="+v)
	}
	slices.Sort(kvs)
	var so, se bytes.Buffer
	rc := execMainEdge(&execEdge{environ: func() []string { return kvs }}, []string{wasm, "-test.run=^TestPass$"}, func(k string) string { return env[k] }, &so, &se)
	if rc != 2 {
		t.Fatalf("exit %d, want 2 (a bogus control pipe)\n%s", rc, se.String())
	}
	if got := se.String(); strings.Contains(got, "has no effect under mangosim exec") || strings.Contains(got, "unknown setting") {
		t.Fatalf("the worker warned about the environment before its dial failed:\n%s", got)
	}
}
