package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// cancelOnLog is a log writer that cancels a context at its first write. The
// shrinker's first log line ("original") comes right after the original run,
// so every candidate run after it starts with the deadline already passed.
type cancelOnLog struct {
	bytes.Buffer
	cancel func()
}

func (c *cancelOnLog) Write(p []byte) (int, error) {
	c.cancel()
	return c.Buffer.Write(p)
}

// A shrink candidate that runs out of time (here: the night's deadline passes
// after the original run) is stopped inside the host and counts as "not
// reproduced"; the shrink does not hang and reports the timeouts. Without a
// limit the same command shrinks normally.
func TestShrinkCandidateTimeoutCountsAsNotReproduced(t *testing.T) {
	wasmPath, _ := buildRaft(t)
	args := func(out string) []string {
		return []string{"-wasm", wasmPath, "-seed", "1", "-faults", "3", "-bug", "nosync", "-mix", "powerall=1", "-args", "-precheck",
			"-budget", "6", "-o", out, "-cache", nightlyCache()}
	}
	// Per-run limit generous: nothing times out.
	var so, se bytes.Buffer
	rc, timedOut := shrinkRun(args(filepath.Join(t.TempDir(), "s.json")), &so, &se, shrinkLimits{PerRun: 5 * time.Minute})
	if rc != 0 || timedOut != 0 {
		t.Fatalf("generous limit: rc=%d timedOut=%d\n%s\n%s", rc, timedOut, so.String(), se.String())
	}
	// The night's deadline passes after the original run.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	log := &cancelOnLog{cancel: cancel}
	se.Reset()
	t0 := time.Now()
	rc, timedOut = shrinkRun(args(filepath.Join(t.TempDir(), "s.json")), log, &se, shrinkLimits{Ctx: ctx, PerRun: 5 * time.Minute})
	if timedOut < 2 {
		t.Fatalf("rc=%d timedOut=%d, want every candidate and the replay check stopped\n%s\n%s", rc, timedOut, log.String(), se.String())
	}
	if rc == 0 {
		t.Fatalf("a shrink whose replay check was stopped must not succeed\n%s", log.String())
	}
	if d := time.Since(t0); d > time.Minute {
		t.Fatalf("a cancelled shrink took %v", d)
	}
	// A candidate that times out is not a kept candidate.
	if strings.Contains(log.String(), "KEPT") {
		t.Fatalf("a stopped candidate was kept:\n%s", log.String())
	}
}

// A per-run limit that is too short stops the original run itself: the shrink
// fails fast with a timeout and reports it (the nightly notes it on the hit).
func TestShrinkPerRunLimitStopsTheOriginal(t *testing.T) {
	wasmPath, _ := buildRaft(t)
	var so, se bytes.Buffer
	rc, timedOut := shrinkRun([]string{"-wasm", wasmPath, "-seed", "1", "-faults", "3", "-bug", "nosync", "-mix", "powerall=1",
		"-budget", "6", "-o", filepath.Join(t.TempDir(), "s.json"), "-cache", nightlyCache()}, &so, &se, shrinkLimits{PerRun: time.Millisecond})
	if rc != 2 || timedOut != 1 || !strings.Contains(se.String(), "timeout") {
		t.Fatalf("rc=%d timedOut=%d\n%s\n%s", rc, timedOut, so.String(), se.String())
	}
}

// A second nightly on the same output directory refuses to start while the
// first holds the lock, leaves no run directory, and runs again once the
// first is gone.
func TestNightlyRefusesASecondProcessOnTheSameOutputDirectory(t *testing.T) {
	wasmPath, _ := buildRaft(t)
	dir, out := t.TempDir(), t.TempDir()
	cfg := nightlyConfig(t, dir, goodCases)
	target := filepath.Join(out, "demo")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	unlock, err := lockDir(target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err2 := lockDir(target); err2 == nil || !strings.Contains(err2.Error(), "another mangosim nightly") {
		t.Fatalf("second lock: %v", err2)
	}
	rc, _, se := runNightly("-config", cfg, "-root", "../..", "-out", out, "-wasm", wasmPath, "-cache", nightlyCache(), "-run-id", "n1", "-seeds", "1:3")
	if rc != 2 || !strings.Contains(se, "another mangosim nightly") {
		t.Fatalf("rc=%d (want 2)\n%s", rc, se)
	}
	if _, err := os.Stat(filepath.Join(target, "n1")); err == nil {
		t.Fatal("the refused night left a run directory")
	}
	unlock()
	rc, so, se := runNightly("-config", cfg, "-root", "../..", "-out", out, "-wasm", wasmPath, "-cache", nightlyCache(), "-run-id", "n2", "-seeds", "1:3")
	if rc == 2 {
		t.Fatalf("after the lock was released the night must run: rc=%d\n%s\n%s", rc, so, se)
	}
	// And the lock is released when that night ends.
	unlock, err = lockDir(target)
	if err != nil {
		t.Fatalf("lock not released after the night: %v", err)
	}
	unlock()
}
