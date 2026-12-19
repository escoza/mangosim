package main

// MANGOSIM_CLOCK_EPOCH (host.Config.Epoch): the knob, the header key
// exec.clock_epoch, and the replay and shrink read-back. The fixture is
// testdata/exec/clockepoch: TestCertNotBefore verifies a certificate whose
// validity starts on 2026-07-16, which fails at the simulated clock's default
// start of 2026-01-01T00:00:00Z and passes with the knob; TestEpochTrace
// always fails and sleeps by the wall-clock second, so a replay at another
// epoch is not the identical trace.

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

const (
	clockepochDir = "testdata/exec/clockepoch"
	// clockEpochDec is the knob's value the tests record with: after the
	// fixture certificate's notBefore, and not congruent to the constant
	// epoch (Unix 1767225600, 0 mod 7) or to clockEpochOther (1798761600,
	// 6 mod 7) modulo 7 (1796083200, 2 mod 7), so TestEpochTrace sleeps its
	// own time under each of the three and their traces differ.
	clockEpochDec   = "2026-12-01T00:00:00Z"
	clockEpochOther = "2027-01-01T00:00:00Z"
)

// TestExecClockEpochOptions: MANGOSIM_CLOCK_EPOCH is RFC3339 with whole
// seconds in [2000-01-01T00:00:00Z, 2100-01-01T00:00:00Z), any offset, read as
// that instant and returned in UTC; unset is the zero time (the constant
// epoch); anything else is refused at the edge, naming the variable (R3). The
// one builder (R1) carries it into host.Config.Epoch, and the plan's spec
// carries the option into that builder.
func TestExecClockEpochOptions(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == "MANGOSIM_CLOCK_EPOCH" {
				return v
			}
			return ""
		}
	}
	dec := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for v, want := range map[string]time.Time{
		"":                          {},
		clockEpochDec:               dec,
		"2026-12-01T02:00:00+02:00": dec,
		"2026-11-30T19:00:00-05:00": dec,
		"2000-01-01T00:00:00Z":      host.EpochMin,
		"2099-12-31T23:59:59Z":      host.EpochMax.Add(-time.Second),
	} {
		o, err := execOptions(env(v))
		if err != nil {
			t.Errorf("%q: %v, want accepted as %v", v, err, want)
			continue
		}
		if !o.epoch.Equal(want) {
			t.Errorf("%q: %v, want %v", v, o.epoch, want)
			continue
		}
		if !o.epoch.IsZero() && o.epoch.Location() != time.UTC {
			t.Errorf("%q: epoch in %v, want UTC", v, o.epoch.Location())
		}
	}
	for _, v := range []string{
		"2026-12-01T00:00:00.5Z", // a fractional second
		"2026-12-01T00:00:00.000000001Z",
		"2026-12-01T00:00:00.000Z", // a zero fraction: a second spelling of a whole second (Go's parse takes it)
		"2026-12-01T00:00:00.0Z",
		"2026-12-01T00:00:00,000Z",
		"2026-12-01T00:00:00,5Z",
		"2026-12-01",           // a date
		"2026-12-01T00:00:00",  // no offset
		"2026-12-01 00:00:00Z", // a space for the T
		"1767225600",           // Unix seconds
		"now",
		"1999-12-31T23:59:59Z", // before the window
		"2100-01-01T00:00:00Z", // the window's end
		"0001-01-01T00:00:00Z",
		"2026-13-01T00:00:00Z", // no such month
		" " + clockEpochDec, clockEpochDec + " ",
	} {
		if _, err := execOptions(env(v)); err == nil || !strings.Contains(err.Error(), "MANGOSIM_CLOCK_EPOCH") {
			t.Errorf("%q: %v, want a MANGOSIM_CLOCK_EPOCH error", v, err)
		}
	}
	// the one builder (R1) carries the epoch into host.Config, and the plan's
	// spec (what the checked and the worker's config are built from) carries
	// the option into it
	for _, ep := range []time.Time{{}, dec} {
		if cfg := execHostConfig(context.Background(), host.DefaultCompiler(), false, execHostSpec{epoch: ep, crash: host.CrashSeeded}, 1, nil, "", nil, nil, nil, nil); !cfg.Epoch.Equal(ep) {
			t.Errorf("execHostConfig: Epoch %v, want %v", cfg.Epoch, ep)
		}
	}
	if sp := (&execPlan{o: &execOpts{epoch: dec}}).spec(host.CrashSeeded); !sp.epoch.Equal(dec) {
		t.Errorf("execPlan.spec: epoch %v, want %v", sp.epoch, dec)
	}
}

// TestExecClockEpochCert: TestCertNotBefore fails at the simulated clock's
// default start with the x509 not-yet-valid text (the fixture is sensitive
// to the clock: the positive control) and emits the MANGOSIM_CLOCK_EPOCH hint
// in rep.Hint, stdout and report.md; re-running on seeds 1:3 with the hint's
// suggested value passes with no hint on the path go test -exec takes on Linux
// (the supervisor and its worker, which gets the knob through the inherited
// environment and the plan's spec), and passes on the checked in-process path
// with MANGOSIM_CLOCK_EPOCH=2026-12-01T00:00:00Z. A run at 2099-12-31 shows
// time.Now returns the epoch: TestEpochTrace prints the wall clock it read.
func TestExecClockEpochCert(t *testing.T) {
	supWorkerExit(t)
	if testing.Short() {
		t.Skip("builds a test binary")
	}
	wasm := buildTestWasm(t, clockepochDir)
	// certTest runs TestCertNotBefore on seeds 1:3 at epoch ("" = the
	// default) on path "worker" (supExec: the supervisor and its worker) or
	// "checked" (runExec: in one process), and checks the exit code follows
	// the clock.
	certTest := func(t *testing.T, path, epoch string) (string, string, *execReport, *execTest) {
		t.Helper()
		outDir := t.TempDir()
		env := map[string]string{"MANGOSIM_SEEDS": "1:3", "MANGOSIM_J": "2", "MANGOSIM_CLOCK_EPOCH": epoch, "MANGOSIM_OUT": outDir}
		var rc int
		var out string
		var rep *execReport
		if path == "worker" {
			rc, out, _, rep = supExec(t, clockepochDir, wasm, env, "-test.run=^TestCertNotBefore$")
		} else {
			rc, out, rep = runExec(t, clockepochDir, wasm, env, "-test.run=^TestCertNotBefore$")
		}
		tt := testByName(rep, "TestCertNotBefore")
		if tt == nil || len(tt.Seeds) != 3 {
			t.Fatalf("%s epoch %q: exit %d, %+v\n%s", path, epoch, rc, tt, out)
		}
		if want := map[bool]int{true: 0, false: 1}[epoch != ""]; rc != want {
			t.Errorf("%s epoch %q: exit %d, want %d\n%s", path, epoch, rc, want, out)
		}
		return outDir, out, rep, tt
	}
	t.Run("worker", func(t *testing.T) {
		if !execSupervised {
			t.Skip("the worker runs on Linux only")
		}
		defEpoch := host.DefaultEpoch().Format(clockEpochForm)
		wantHint := "the simulated clock starts at " + defEpoch + ", before this certificate's notBefore 2026-07-16T04:09:00Z; set MANGOSIM_CLOCK_EPOCH=2026-07-17T00:00:00Z"
		workers := execWorkers.Load()
		outDir, stdout, rep, tt := certTest(t, "worker", "")
		if tt.Rollup != rollStableFail {
			t.Errorf("default epoch: %s, want %s (the certificate is not yet valid on %s)\n%+v", tt.Rollup, rollStableFail, defEpoch, tt)
		}
		for _, s := range tt.Seeds {
			if s.Class != clsFail {
				t.Errorf("default epoch: seed %d class %q, want %q", s.Seed, s.Class, clsFail)
			}
		}
		if out := traceText(t, &tt.Seeds[0]); !strings.Contains(out, "certificate has expired or is not yet valid") || !strings.Contains(out, "verify at "+defEpoch) {
			t.Errorf("default epoch: the guest's output does not show the certificate refused at the simulated %s:\n%s", defEpoch, out)
		}
		if rep.Hint != wantHint {
			t.Fatalf("default epoch: rep.Hint = %q\nwant %q\n%s", rep.Hint, wantHint, stdout)
		}
		if !strings.Contains(stdout, "mangosim exec: hint: "+wantHint) {
			t.Errorf("default epoch: stdout lacks the hint line:\n%s", stdout)
		}
		if md, err := os.ReadFile(filepath.Join(execPkgOut(t, outDir, clockepochDir), "report.md")); err != nil || !strings.Contains(string(md), "hint: "+wantHint) {
			t.Errorf("default epoch: report.md lacks the hint line (err=%v):\n%s", err, md)
		}
		_, suggested, ok := strings.Cut(rep.Hint, "MANGOSIM_CLOCK_EPOCH=")
		if !ok || suggested == "" {
			t.Fatalf("hint lacks MANGOSIM_CLOCK_EPOCH= value: %q", rep.Hint)
		}
		sugTime, err := parseClockEpoch(suggested)
		if err != nil {
			t.Fatalf("suggested epoch %q is not a valid MANGOSIM_CLOCK_EPOCH: %v", suggested, err)
		}
		if notBefore := time.Date(2026, 7, 16, 4, 9, 0, 0, time.UTC); !sugTime.After(notBefore) {
			t.Errorf("suggested epoch %s is not after notBefore %s", sugTime.Format(time.RFC3339), notBefore.Format(time.RFC3339))
		}
		_, stdout2, rep2, tt := certTest(t, "worker", suggested)
		if tt.Rollup != rollStablePass || execWorkers.Load() != workers+2 {
			t.Errorf("%s: %s, want %s; workers %d -> %d, want +2 (one per run)\n%+v", suggested, tt.Rollup, rollStablePass, workers, execWorkers.Load(), tt)
		}
		if rep2.Hint != "" || strings.Contains(stdout2, "mangosim exec: hint:") {
			t.Errorf("passing run emitted a hint %q:\n%s", rep2.Hint, stdout2)
		}
	})
	t.Run("checked", func(t *testing.T) {
		_, stdout, rep, tt := certTest(t, "checked", clockEpochDec)
		if tt.Rollup != rollStablePass {
			t.Errorf("%s: %s, want %s\n%+v", clockEpochDec, tt.Rollup, rollStablePass, tt)
		}
		if rep.Hint != "" || strings.Contains(stdout, "mangosim exec: hint:") {
			t.Errorf("passing run emitted a hint %q:\n%s", rep.Hint, stdout)
		}
	})
	// time.Now returns the epoch, far from 2026 too: TestEpochTrace prints the
	// wall clock it read, in Unix ns
	rc, out, rep := runExec(t, clockepochDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_CLOCK_EPOCH": "2099-12-31T00:00:00Z"}, "-test.run=^TestEpochTrace$")
	tt := testByName(rep, "TestEpochTrace")
	if rc != 1 || tt == nil || len(tt.Seeds) != 1 {
		t.Fatalf("2099: exit %d, %+v\n%s", rc, tt, out)
	}
	now := wallClockOf(t, &tt.Seeds[0])
	if lo, hi := time.Date(2099, 12, 31, 0, 0, 0, 0, time.UTC).UnixNano(), time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano(); now < lo || now >= hi {
		t.Errorf("MANGOSIM_CLOCK_EPOCH=2099-12-31T00:00:00Z: the guest read time.Now() = %d, want a time on 2099-12-31", now)
	}
}

// traceText is the trace file of a failing record: the guest's output is in
// it (a record's own output is not in report.json, which the tests read).
func traceText(t *testing.T, rec *execRecord) string {
	t.Helper()
	if rec.Trace == "" {
		t.Fatalf("%s seed %d: no trace (class %s)", rec.Test, rec.Seed, rec.Class)
	}
	b, err := os.ReadFile(rec.Trace)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// wallClockOf is the "now=<Unix ns>" TestEpochTrace printed in its failure,
// read from the record's trace.
func wallClockOf(t *testing.T, rec *execRecord) int64 {
	t.Helper()
	tr := traceText(t, rec)
	if _, v, ok := strings.Cut(tr, "now="); ok {
		if i := strings.IndexFunc(v, func(r rune) bool { return r < '0' || r > '9' }); i > 0 {
			v = v[:i]
		}
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n
		}
	}
	t.Fatalf("no now=<Unix ns> in the record's trace:\n%s", tailLines([]byte(tr), 15))
	return 0
}

// TestExecClockEpochHeader: the trace header records
// clock_epoch=2026-12-01T00:00:00Z exactly, and only when the knob is set,
// and a replay reads it back: the fixture sleeps by the wall-clock second, so
// a replay that ignored the header, or preferred the environment's value to
// it, would run at another epoch and not be the identical trace. A header
// edited to another date replays, and differs. A header whose value is not
// the writer's one spelling (another offset, a fractional second, outside the
// window, empty, garbage) is refused. In both cases the file's mtime is in
// the second of the time.Now before the write. mangosim shrink -exec on the
// trace keeps the failure and its replay line sets the knob.
func TestExecClockEpochHeader(t *testing.T) {
	wasm := buildTestWasm(t, clockepochDir)
	for _, ep := range []string{"", clockEpochDec} {
		env := map[string]string{"MANGOSIM_SEEDS": "1:3", "MANGOSIM_J": "2", "MANGOSIM_CLOCK_EPOCH": ep}
		_, out, rep := runExec(t, clockepochDir, wasm, env, "-test.run=^TestEpochTrace$")
		tt := testByName(rep, "TestEpochTrace")
		if tt == nil || tt.Rollup != rollStableFail || tt.Seeds[0].Trace == "" {
			t.Fatalf("epoch %q: %+v\n%s", ep, tt, out)
		}
		rec := tt.Seeds[0]
		b, err := os.ReadFile(rec.Trace)
		if err != nil {
			t.Fatal(err)
		}
		hdr, _, _ := bytes.Cut(b, []byte("\n"))
		if got := strings.Contains(string(hdr), `"clock_epoch":"`+clockEpochDec+`"`); got != (ep != "") {
			t.Fatalf("epoch %q: header has clock_epoch=%s = %v:\n%s", ep, clockEpochDec, got, hdr)
		}
		if strings.Contains(string(hdr), "clock_epoch") != (ep != "") {
			t.Fatalf("epoch %q: the header names clock_epoch = %v, want %v:\n%s", ep, strings.Contains(string(hdr), "clock_epoch"), ep != "", hdr)
		}
		if !bytes.Contains(b, []byte("consistent=true")) {
			t.Fatalf("epoch %q: the guest saw a file time out of step with time.Now:\n%s", ep, tailLines(b, 15))
		}
		if n := wallClockOf(t, &rec); (ep == "" && (n < 1767225600e9 || n >= 1767225601e9)) || (ep != "" && (n < 1796083200e9 || n >= 1796083201e9)) {
			t.Errorf("epoch %q: the guest read time.Now() = %d, want the second of the run's epoch", ep, n)
		}
		// the replay, with the knob absent from the replaying environment, is
		// the identical trace; the header's value wins over the environment's
		var so, se bytes.Buffer
		if _, _ = replayFile(rec.Trace, "", "", &so, &se); !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
			t.Fatalf("epoch %q: replay is not the identical trace:\n%s%s", ep, so.String(), se.String())
		}
		t.Setenv("MANGOSIM_CLOCK_EPOCH", clockEpochOther)
		so.Reset()
		se.Reset()
		if rc, _ := replayFile(rec.Trace, "", "", &so, &se); rc != 1 || !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
			t.Fatalf("epoch %q: replay with MANGOSIM_CLOCK_EPOCH=%s in the environment is not the recorded run (the header's value must win):\n%s%s", ep, clockEpochOther, so.String(), se.String())
		}
		t.Setenv("MANGOSIM_CLOCK_EPOCH", "")
		if ep == "" {
			continue
		}
		// a header edited to another date replays at that date, and differs
		edited := filepath.Join(t.TempDir(), "edited.trace")
		if err := os.WriteFile(edited, bytes.Replace(b, []byte(`"clock_epoch":"`+clockEpochDec+`"`), []byte(`"clock_epoch":"`+clockEpochOther+`"`), 1), 0o644); err != nil {
			t.Fatal(err)
		}
		so.Reset()
		se.Reset()
		if rc, _ := replayFile(edited, "", "", &so, &se); rc != 3 || !strings.Contains(so.String(), "trace differs") {
			t.Errorf("a header edited to %s: replay rc %d, want 3 and a differing trace:\n%s%s", clockEpochOther, rc, so.String(), se.String())
		}
		// the reader takes the writer's one spelling only: another offset for
		// the same instant, a fractional second, outside the window, empty, garbage
		for _, v := range []string{"2026-12-01T02:00:00+02:00", "2026-12-01T00:00:00.5Z", "2026-12-01T00:00:00.000Z", "2026-12-01T00:00:00,000Z", "1999-12-31T23:59:59Z", "2100-01-01T00:00:00Z", "", "soon", "1767225600"} {
			bad := filepath.Join(t.TempDir(), "bad.trace")
			if err := os.WriteFile(bad, bytes.Replace(b, []byte(`"clock_epoch":"`+clockEpochDec+`"`), []byte(`"clock_epoch":"`+v+`"`), 1), 0o644); err != nil {
				t.Fatal(err)
			}
			so.Reset()
			se.Reset()
			if rc, _ := replayFile(bad, "", "", &so, &se); rc != 2 || !strings.Contains(so.String()+se.String(), "clock_epoch") {
				t.Errorf("a clock_epoch=%q header was not refused (rc %d):\n%s%s", v, rc, so.String(), se.String())
			}
		}
	}
	// shrink -exec: the re-runs carry the header's epoch and the replay line
	// sets the knob
	_, out, rep := runExec(t, clockepochDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:2", "MANGOSIM_FAULTS": "disk", "MANGOSIM_CLOCK_EPOCH": clockEpochDec}, "-test.run=^TestEpochTrace$")
	tt := testByName(rep, "TestEpochTrace")
	if tt == nil || tt.Seeds[0].Trace == "" {
		t.Fatalf("faults disk: %+v\n%s", tt, out)
	}
	rec := tt.Seeds[0]
	var so, se bytes.Buffer
	if rc := shrinkCmd([]string{"-exec", rec.Trace, "-o", filepath.Join(t.TempDir(), "s.json"), "-budget", "8", "-q"}, &so, &se); rc != 0 {
		t.Fatalf("shrink -exec: rc %d\n%s%s", rc, so.String(), se.String())
	}
	if line := so.String(); !strings.Contains(line, "replay: ") || !strings.Contains(line, " MANGOSIM_CLOCK_EPOCH="+clockEpochDec+" ") {
		t.Errorf("the shrink's replay line does not set the recorded epoch:\n%s", line)
	}
}

// TestExecClockEpochHeaderReader: headerClockEpoch's split, without a run:
// absent is the zero time (unset), the writer's spelling parses to the
// instant in UTC, and every other present value is refused.
func TestExecClockEpochHeaderReader(t *testing.T) {
	if t0, err := headerClockEpoch(host.Header{}); err != nil || !t0.IsZero() {
		t.Errorf("absent: %v, %v; want the zero time", t0, err)
	}
	dec := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if t0, err := headerClockEpoch(host.Header{Exec: map[string]string{"clock_epoch": clockEpochDec}}); err != nil || !t0.Equal(dec) || t0.Location() != time.UTC {
		t.Errorf("clock_epoch=%s: %v, %v; want %v in UTC", clockEpochDec, t0, err, dec)
	}
	for _, v := range []string{"2026-12-01T02:00:00+02:00", "2026-12-01T00:00:00.000Z", "2026-12-01T00:00:00z", " 2026-12-01T00:00:00Z", "2026-12-01T00:00:00Z ", "", "soon", "2100-01-01T00:00:00Z"} {
		if _, err := headerClockEpoch(host.Header{Exec: map[string]string{"clock_epoch": v}}); err == nil || !strings.Contains(err.Error(), "clock_epoch") {
			t.Errorf("clock_epoch=%q: %v, want a refusal naming the key", v, err)
		}
	}
	// an unrelated key is not the knob's
	if t0, err := headerClockEpoch(host.Header{Exec: map[string]string{"clock_phase": "seed"}}); err != nil || !t0.IsZero() {
		t.Errorf("clock_phase only: %v, %v; want the zero time", t0, err)
	}
}

// TestExecHeaderKnobSplit is the mutant-class sweep over the readers of
// Header.Exec in loadExecRunZone (the plan's "every other reader, the same
// absent-versus-bad split"): on one real recorded trace, whose header holds
// only the two latency keys the defaults themselves record (write_lat,
// op_lat), a replay is the identical trace (each recorded value read back,
// an absent key read as the recorded off), and a header that adds one of
// them with a value the writer never records is refused, naming the knob:
// the net-close mode, the clock charge, the three disk-call latencies, the
// clock phase (a mode other than seed), the clock epoch (another spelling
// of an instant), the spin yield, the watchdog, the scheduler and the fault
// profile.
func TestExecHeaderKnobSplit(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a test binary")
	}
	wasm := buildTestWasm(t, clockepochDir)
	_, out, rep := runExec(t, clockepochDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1"}, "-test.run=^TestEpochTrace$")
	tt := testByName(rep, "TestEpochTrace")
	if tt == nil || tt.Rollup != rollStableFail || tt.Seeds[0].Trace == "" {
		t.Fatalf("no knobs: %+v\n%s", tt, out)
	}
	rec := tt.Seeds[0]
	b, err := os.ReadFile(rec.Trace)
	if err != nil {
		t.Fatal(err)
	}
	hdr, _, _ := bytes.Cut(b, []byte("\n"))
	for _, key := range []string{"net_close", "clock_charge", "read_lat", "clock_phase", "clock_epoch", "spinyield", "sched"} {
		if strings.Contains(string(hdr), `"`+key+`":`) {
			t.Errorf("a run with no knob records %s in its header:\n%s", key, hdr)
		}
	}
	// The two latencies with a default are what the run records without
	// being asked (execWriteLatDefault, execOpLatDefault): with them on,
	// "no knob" records them. Their absent case — a trace recorded before
	// the default, or with the variable at 0 — is
	// TestExecCallLatHeaderReadback's, not this run's.
	for _, key := range []string{"write_lat", "op_lat"} {
		if !strings.Contains(string(hdr), `"`+key+`":`) {
			t.Errorf("a run with no knob does not record %s in its header:\n%s", key, hdr)
		}
	}
	var so, se bytes.Buffer
	if _, _ = replayFile(rec.Trace, "", "", &so, &se); !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
		t.Fatalf("absent: the replay of a trace without the knob keys is not the identical trace:\n%s%s", so.String(), se.String())
	}
	if !bytes.Contains(b, []byte(`"exec":{`)) {
		t.Fatalf("no exec section to add a knob to:\n%s", hdr)
	}
	// watchdog is the one knob key every run records unconditionally (here
	// "0s"); the clock step records too, by its default (1ns), and its absent
	// case is a trace recorded before the default, which the step test
	// covers (the two latencies' absent case is TestExecCallLatHeaderReadback's).
	// The absent watchdog replays as the identical trace
	noWd := filepath.Join(t.TempDir(), "nowatchdog.trace")
	if err := os.WriteFile(noWd, setExecKey(t, b, "watchdog", ""), 0o644); err != nil {
		t.Fatal(err)
	}
	so.Reset()
	se.Reset()
	if _, _ = replayFile(noWd, "", "", &so, &se); !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
		t.Fatalf("absent watchdog: the replay is not the identical trace:\n%s%s", so.String(), se.String())
	}
	for _, row := range []struct{ key, bad, want string }{
		{"net_close", "bogus", "MANGOSIM_NETCLOSE"},
		{"clock_charge", "0s", "clock_charge"}, // a duration, not a positive one
		{"clock_step", "0s", "clock_step"},     // present and 0: the writer records the key only when the step is on
		{"clock_step", "-1ns", "clock_step"},
		{"clock_step", "bogus", "clock_step"},
		{"read_lat", "0s", "read_lat"},
		{"write_lat", "-1s", "write_lat"},
		{"op_lat", "bogus", "op_lat"},
		{"clock_phase", "none", "clock_phase"}, // a mode the writer never records
		{"clock_epoch", "2026-12-01T02:00:00+02:00", "clock_epoch"},
		{"spinyield", "0s", "spinyield"},
		{"watchdog", "-1s", "watchdog"},
		{"sched", "bogus", `sched "bogus"`},
		{"faults", "no-such-profile", "unknown fault profile"},
	} {
		bad := filepath.Join(t.TempDir(), "bad.trace")
		if err := os.WriteFile(bad, setExecKey(t, b, row.key, row.bad), 0o644); err != nil {
			t.Fatal(err)
		}
		so.Reset()
		se.Reset()
		if rc, _ := replayFile(bad, "", "", &so, &se); rc != 2 || !strings.Contains(so.String()+se.String(), row.want) {
			t.Errorf("%s=%q in a header: replay rc %d, want 2 and a refusal naming %q:\n%s%s", row.key, row.bad, rc, row.want, so.String(), se.String())
		}
	}
}

// setExecKey is trace b with its header's Header.Exec[key] set to val (""
// removes the key): a key the header has gets the new value in place, so the
// JSON never holds it twice; a new one goes first in the exec section. The
// body is unchanged.
func setExecKey(t *testing.T, b []byte, key, val string) []byte {
	t.Helper()
	hdr, body, _ := bytes.Cut(b, []byte("\n"))
	re := regexp.MustCompile(`"` + regexp.QuoteMeta(key) + `":"(?:[^"\\]|\\.)*"`)
	var out []byte
	switch {
	case val == "":
		out = re.ReplaceAllLiteral(hdr, nil)
		out = bytes.ReplaceAll(bytes.ReplaceAll(out, []byte(",,"), []byte(",")), []byte("{,"), []byte("{"))
		out = bytes.ReplaceAll(out, []byte(",}"), []byte("}"))
	case re.Match(hdr):
		out = re.ReplaceAllLiteral(hdr, []byte(`"`+key+`":`+strconv.Quote(val)))
	default:
		out = bytes.Replace(hdr, []byte(`"exec":{`), []byte(`"exec":{"`+key+`":`+strconv.Quote(val)+`,`), 1)
	}
	if bytes.Equal(out, hdr) {
		t.Fatalf("setExecKey %s=%q: the header did not change:\n%s", key, val, hdr)
	}
	return append(append(out, '\n'), body...)
}

// crashclockDir is the fixture of TestExecClockEpochCrashHelper: a
// crash-helper test whose recover step fails only on 2026-12-01.
const crashclockDir = "testdata/exec/crashclock"

// TestExecClockEpochCrashHelper (merge of the epoch with the crash helper
// under exec, #1868). The unit half: a run in each crash mode carries the
// epoch, in the plan's spec, the plan's config and a re-run's config. The
// end-to-end half uses testdata/exec/crashclock, whose recover fails exactly
// when time.Now() is on 2026-12-01 (a clock-sensitive guest, so the verdict
// of every run depends on the epoch it ran at): it passes at the default
// epoch and at clockEpochOther (the positive controls), fails under
// MANGOSIM_CLOCK_EPOCH=clockEpochDec with a crash-point injected, and then
// (1) its trace header records the epoch; (2) a replay is the identical
// failing trace whatever epoch the replaying environment names; (3) a replay
// of the header edited to clockEpochOther is another trace (a pass); (4)
// mangosim shrink -exec of the failing trace starts from a failing run,
// shrinks to 0 faults and ends on the same failure, and its replay line sets
// the epoch. The fixture fails on 2026-12-01 with or without the crash and
// keys the same either way (its recover's one t.Errorf is its one failure
// location, and under a plan with no crash-point the helper logs nothing,
// #1887), so the 0-fault candidate fails the recorded way only when it runs
// at the recorded epoch: at any other epoch
// it passes and the shrink keeps the crash. Reaching 0 faults therefore pins
// that the candidate runs (exec_shrink.go's tf) use the recorded epoch, as
// the start run (rc 0) and the final check (rc 0, not 1) do; (5) shrink of
// the header edited to
// clockEpochOther is refused as not a failure. It does not pin the replay
// line's text beyond (4), nor the epoch of a worker process.
func TestExecClockEpochCrashHelper(t *testing.T) {
	dec, err := parseClockEpoch(clockEpochDec)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []host.CrashMode{host.CrashOff, host.CrashSeeded, host.CrashPlan} {
		if sp := (&execPlan{o: &execOpts{epoch: dec}}).spec(m); !sp.epoch.Equal(dec) || sp.crash != m {
			t.Errorf("execPlan.spec(%v): epoch %v crash %v, want %v and %v", m, sp.epoch, sp.crash, dec, m)
		}
		if c := (&execPlan{o: &execOpts{epoch: dec}, comp: host.DefaultCompiler()}).hostConfig(context.Background(), m, 1, nil, nil, nil); !c.Epoch.Equal(dec) || c.Crash != m {
			t.Errorf("execPlan.hostConfig(%v): Epoch %v Crash %v, want %v and %v", m, c.Epoch, c.Crash, dec, m)
		}
		if c := (&execRun{epoch: dec, comp: host.DefaultCompiler(), h: host.Header{}}).hostConfig(context.Background(), m, nil, nil, nil); !c.Epoch.Equal(dec) || c.Crash != m {
			t.Errorf("execRun.hostConfig(%v): Epoch %v Crash %v, want %v and %v", m, c.Epoch, c.Crash, dec, m)
		}
	}
	if testing.Short() {
		t.Skip("builds a test binary")
	}
	wasm := buildTestWasm(t, crashclockDir)
	const run = "-test.run=^TestClockAtEpoch$"
	record := func(t *testing.T, epoch string) (int, string, *execTest) {
		t.Helper()
		env := map[string]string{"MANGOSIM_SEEDS": "1:3", "MANGOSIM_J": "2", "MANGOSIM_CLOCK_EPOCH": epoch}
		rc, out, rep := runExec(t, crashclockDir, wasm, env, run)
		tt := testByName(rep, "TestClockAtEpoch")
		if tt == nil || len(tt.Seeds) != 3 {
			t.Fatalf("epoch %q: exit %d, %+v\n%s", epoch, rc, tt, out)
		}
		return rc, out, tt
	}
	// the positive controls: the guest's verdict follows the epoch
	for _, ep := range []string{"", clockEpochOther} {
		if rc, out, tt := record(t, ep); rc != 0 || tt.Rollup != rollStablePass {
			t.Fatalf("epoch %q: exit %d, %s, want a stable pass (the fixture fails on 2026-12-01 only)\n%s", ep, rc, tt.Rollup, out)
		}
	}
	rc, out, tt := record(t, clockEpochDec)
	if rc != 1 || tt.Rollup != rollStableFail {
		t.Fatalf("epoch %s: exit %d, %s, want a stable fail\n%s", clockEpochDec, rc, tt.Rollup, out)
	}
	rec := tt.Seeds[0]
	if rec.Class != clsFail || !strings.Contains(rec.FaultKinds, host.FCrashPoint) {
		t.Fatalf("seed %d: class %s, faults %q, want fail with a crash-point injected\n%s", rec.Seed, rec.Class, rec.FaultKinds, out)
	}
	// the guest read the recorded epoch's day
	if n := wallClockOf(t, &rec); n < 1796083200e9 || n >= 1796169600e9 {
		t.Errorf("the guest read time.Now() = %d, want a time on %s", n, clockEpochDec)
	}
	b := mustRead(t, rec.Trace)
	hdr, _, _ := strings.Cut(b, "\n")
	if !strings.Contains(hdr, `"clock_epoch":"`+clockEpochDec+`"`) {
		t.Fatalf("a crash-helper run's header lacks clock_epoch=%s:\n%s", clockEpochDec, hdr)
	}
	// (2) the replay is the identical failing trace, with the knob absent and
	// with another epoch in the replaying environment: the header's wins
	for _, env := range []string{"", clockEpochOther} {
		t.Setenv("MANGOSIM_CLOCK_EPOCH", env)
		var so, se bytes.Buffer
		if rc, _ := replayFile(rec.Trace, "", "", &so, &se); rc != 1 || !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
			t.Fatalf("replay with MANGOSIM_CLOCK_EPOCH=%q in the environment: rc %d, want 1 and the identical trace\n%s%s", env, rc, so.String(), se.String())
		}
	}
	t.Setenv("MANGOSIM_CLOCK_EPOCH", "")
	// (3) the header edited to another epoch: the run passes there, so the
	// trace is not the recorded one
	edit := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "edited.trace"), []byte(strings.Replace(b, `"clock_epoch":"`+clockEpochDec+`"`, `"clock_epoch":"`+clockEpochOther+`"`, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		if f, err := os.ReadFile(filepath.Join(filepath.Dir(rec.Trace), "faults.json")); err == nil {
			if err := os.WriteFile(filepath.Join(dir, "faults.json"), f, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return filepath.Join(dir, "edited.trace")
	}
	var so, se bytes.Buffer
	if rc, _ := replayFile(edit(t), "", "", &so, &se); rc != 3 || !strings.Contains(so.String(), "trace differs") {
		t.Errorf("replay of a header edited to %s: rc %d, want 3 and a differing trace\n%s%s", clockEpochOther, rc, so.String(), se.String())
	}
	// (4) shrink of the failing trace
	so.Reset()
	se.Reset()
	if rc := shrinkCmd([]string{"-exec", rec.Trace, "-o", filepath.Join(t.TempDir(), "s.json"), "-budget", "12", "-q"}, &so, &se); rc != 0 {
		t.Fatalf("shrink -exec of the failing trace: rc %d, want 0 (a start that fails at the recorded epoch, a final run that fails the same way)\n%s%s", rc, so.String(), se.String())
	}
	if line := so.String(); !strings.Contains(line, " MANGOSIM_CLOCK_EPOCH="+clockEpochDec+" ") {
		t.Errorf("the crash-helper shrink's replay line does not set the recorded epoch:\n%s", line)
	}
	if line := so.String(); !strings.Contains(line, " -> 0 faults in ") {
		t.Errorf("the crash-helper shrink did not reach 0 faults: its 0-fault candidate did not fail the recorded way (a candidate run at another epoch passes):\n%s", line)
	}
	// (5) shrink of the edited header starts from a run that passes
	so.Reset()
	se.Reset()
	if rc := shrinkCmd([]string{"-exec", edit(t), "-o", filepath.Join(t.TempDir(), "s.json"), "-budget", "12", "-q"}, &so, &se); rc != 2 || !strings.Contains(se.String(), "not a failure") {
		t.Errorf("shrink of a header edited to %s: rc %d, want 2 and %q\n%s%s", clockEpochOther, rc, "not a failure", so.String(), se.String())
	}
}
