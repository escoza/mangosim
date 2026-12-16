package setuphold

// The crashtest.Setup fixture (exec_setuphold_test.go): a setup whose writes
// must each succeed, then work that tolerates an injected error, in the two
// orders — held (TestSetupWork) and not held (TestNoSetupWork) — plus the
// endings a hold can end a seed with (die, skip, panic, timeout), nested and
// parallel holds, and a CrashRecover on both sides of a hold. Kept out of the
// shared faults fixture (testdata/exec/faults): any change to a fixture
// package's files moves its pinned mount hash.
//
// Every test here calls crashtest.Setup and nothing else from the host's
// test-facing surface: the binary imports none of the crash scope's
// functions, so the exec runs keep the posix disk (execCrashFSDefault keys
// on crash_arm). The crash-order tests live in testdata/exec/setupcrash,
// whose binary does import crash_arm.

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

// setupWrites is how many files the setups write, each a create, a write and
// a sync (three fault-eligible ops): about 900 ops, so the unheld setups of
// TestNoSetupWork draw an injected error on most seeds of 1:20 (EIO 1%: one
// minus 0.99^300, about 95%).
const setupWrites = 300

// workWrites is how many files the work after the setup writes, retrying
// each until it succeeds: about 1,200 fault-eligible ops, so at the profile's
// rates nearly every seed sees at least one fault after the hold lifts.
const workWrites = 400

// writeStep makes one fault-eligible file: a create, a write and a sync.
func writeStep(dir string, i int) error {
	f, err := os.Create(filepath.Join(dir, fmt.Sprintf("f%d", i)))
	if err != nil {
		return err
	}
	_, err = f.WriteString(fmt.Sprintf("data-%d", i))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// tolerateWork writes n files, retrying each until it succeeds: a fault
// during the work is the work's to absorb, so the test passes whatever the
// profile injects after the setup.
func tolerateWork(t *testing.T, dir string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		for try := 0; ; try++ {
			err := writeStep(dir, 10000+i)
			if err == nil {
				break
			}
			if try >= 500 {
				t.Fatalf("work write %d: %v after %d tries", i, err, try)
			}
		}
	}
}

// workDir is a directory the test's framework never removes: t.TempDir's
// own RemoveAll cleanup runs inside the window, and an injected error there
// fails the test from the outside, after every write succeeded. The guest's
// /tmp dies with the run, so what the test leaves there is nobody's.
func workDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "setuphold")
	if err != nil {
		t.Fatalf("work dir: %v", err)
	}
	return dir
}

// TestSetupWork: the setup writes setupWrites files that must each succeed,
// under crashtest.Setup, then the work tolerates the profile's faults.
func TestSetupWork(t *testing.T) {
	dir := workDir(t)
	crashtest.Setup(t, func() {
		for i := 0; i < setupWrites; i++ {
			if err := writeStep(dir, i); err != nil {
				t.Fatalf("setup write %d: %v", i, err)
			}
		}
	})
	tolerateWork(t, dir, workWrites)
}

// TestNoSetupWork: the same shape with no Setup: without the hold most
// seeds' setup takes an injected error and the test's own check fails on it.
func TestNoSetupWork(t *testing.T) {
	dir := workDir(t)
	for i := 0; i < setupWrites; i++ {
		if err := writeStep(dir, i); err != nil {
			t.Fatalf("setup write %d: %v", i, err)
		}
	}
	tolerateWork(t, dir, workWrites)
}

// TestSetupDie: the setup fails the test (t.Fatal, a Goexit out of the
// Setup): the seed fails inside it, with no faults on.
func TestSetupDie(t *testing.T) {
	crashtest.Setup(t, func() {
		if err := writeStep(workDir(t), 0); err != nil {
			t.Fatalf("setup write 0: %v", err)
		}
		t.Fatal("setup died: the test never got past it")
	})
	if err := writeStep(workDir(t), 1); err != nil { // never reached
		t.Errorf("work write 1: %v", err)
	}
}

// TestSetupSkip: the setup skips the test.
func TestSetupSkip(t *testing.T) {
	crashtest.Setup(t, func() {
		if err := writeStep(workDir(t), 0); err != nil {
			t.Fatalf("setup write 0: %v", err)
		}
		t.Skip("skip in setup")
	})
}

// TestSetupPanic: the setup panics; the failure reads as it would without
// Setup (the same panic line, nothing recovered).
func TestSetupPanic(t *testing.T) {
	crashtest.Setup(t, func() {
		panic("boom in setup")
	})
}

// TestPanicNoSetup: the same panic with no Setup, for TestExecSetupHoldEndings
// to hold the two runs' panic lines against each other.
func TestPanicNoSetup(t *testing.T) {
	panic("boom in setup")
}

// TestSetupTimeout: the setup never returns (the guest's own -test.timeout,
// virtual, fires inside the hold): the run ends with the hold open.
func TestSetupTimeout(t *testing.T) {
	crashtest.Setup(t, func() {
		time.Sleep(time.Hour)
	})
}

// TestSetupNested: a Setup inside a Setup; the window is held until the
// outer one leaves.
func TestSetupNested(t *testing.T) {
	crashtest.Setup(t, func() {
		crashtest.Setup(t, func() {
			if err := writeStep(workDir(t), 0); err != nil {
				t.Fatalf("inner write 0: %v", err)
			}
		})
		if err := writeStep(workDir(t), 1); err != nil {
			t.Fatalf("outer write 1: %v", err)
		}
	})
	if err := writeStep(workDir(t), 2); err != nil {
		t.Fatalf("work write 2: %v", err)
	}
}

// TestSetupParallel: two parallel subtests each hold; the window is held
// while at least one is open, so one's hold also holds the other's writes.
func TestSetupParallel(t *testing.T) {
	for i := 0; i < 2; i++ {
		t.Run(fmt.Sprintf("sub%d", i), func(t *testing.T) {
			t.Parallel()
			crashtest.Setup(t, func() {
				if err := writeStep(workDir(t), i); err != nil {
					t.Fatalf("setup write %d: %v", i, err)
				}
			})
			if err := writeStep(workDir(t), 100+i); err != nil {
				t.Errorf("work write %d: %v", 100+i, err)
			}
		})
	}
}
