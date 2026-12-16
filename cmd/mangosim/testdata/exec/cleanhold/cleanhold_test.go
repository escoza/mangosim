package cleanhold

// The TempDir-cleanup fixture (exec_cleanuphold_test.go): tests whose
// t.TempDir makes the testing package run its RemoveAll cleanup inside the
// fault window, beside tests that hold or that never make a TempDir, so the
// cleanup overlay's hold can be told from the unheld run and from a no-op.
// Kept out of the shared fixtures (testdata/exec/faults, setuphold): any
// change to a fixture package's files moves its pinned mount hash, so every
// new fixture here is its own directory.
//
// The op layout of the writers is shared and fixed, for the plan comparison
// the A/B test makes: workDirs-1 subdirectory creates first (op 0 up), then
// workFiles files, each a create, a write and a sync. Body ops therefore end
// at lastBodyOp; the testing package's cleanup removes the files and the
// directories after that.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

const (
	workFiles = 200 // files under t.TempDir, a create, a write and a sync each
	workDirs  = 8   // subdirectories the files spread over, the TempDir itself first
)

// workTree makes the fixture's layout under root: workDirs-1 subdirectories,
// each mkdir retried like a write, so an injected error there is absorbed.
func workTree(t *testing.T, root string) []string {
	t.Helper()
	dirs := []string{root}
	for d := 1; d < workDirs; d++ {
		dir := filepath.Join(root, fmt.Sprintf("d%d", d))
		for try := 0; ; try++ {
			err := os.Mkdir(dir, 0o777)
			if err == nil {
				break
			}
			if try >= 500 {
				t.Fatalf("mkdir %s: %v after %d tries", dir, err, try)
			}
		}
		dirs = append(dirs, dir)
	}
	return dirs
}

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

// writeAll writes workFiles files over dirs, retrying each until it succeeds
// (or failing the test past the cap: a fault is the work's to absorb, an
// unbudgeted error is not). It returns how many writes an injected error
// delayed.
func writeAll(t *testing.T, dirs []string, strict bool) int {
	t.Helper()
	faults := 0
	for i := 0; i < workFiles; i++ {
		dir := dirs[i%len(dirs)]
		for try := 0; ; try++ {
			err := writeStep(dir, i)
			if err == nil {
				break
			}
			faults++
			if strict {
				t.Fatalf("write %d: %v (a fault reached a held span)", i, err)
			}
			if try >= 500 {
				t.Fatalf("write %d: %v after %d tries", i, err, try)
			}
		}
	}
	return faults
}

// TestTempDirWork: the fixture's main test — workFiles files under
// t.TempDir, each retried, all succeeding. On a binary without the cleanup
// overlay the testing package's RemoveAll takes an injected error on most
// seeds and fails the test after every write succeeded; with the overlay the
// hold keeps the removal unfaulted and every seed passes.
func TestTempDirWork(t *testing.T) {
	dirs := workTree(t, t.TempDir())
	writeAll(t, dirs, false)
}

// TestTempDirFaultFail: the same work, failing exactly when a fault was
// injected: the faults-off baseline passes, so a faulted seed is a
// fault-fail with a trace and a fault plan, and its plan holds the body's
// faults at the ops they hit — the A/B test compares them with the same run
// on a binary without the overlay, where the removal's own faults join them.
func TestTempDirFaultFail(t *testing.T) {
	dirs := workTree(t, t.TempDir())
	if n := writeAll(t, dirs, false); n > 0 {
		t.Errorf("expected failure: %d injected errors the work absorbed", n)
	}
}

// TestTempDirOwnRemoves: the test removes its own files in its body and in a
// t.Cleanup, so its own removes are window ops beside the hold. The files
// are created under crashtest.Setup (held: the creates draw nothing), so
// with MANGOSIM_FAULTS_MIN=1 the forced fault falls on this body's first op,
// the first remove: a fault reaches the test's own remove, and the test
// fails here if it does not.
func TestTempDirOwnRemoves(t *testing.T) {
	var dirs []string
	crashtest.Setup(t, func() {
		dirs = workTree(t, t.TempDir()) // held: the TempDir's own creation draws nothing
		writeAll(t, dirs, true)         // held: the creates must all succeed
	})
	removeStep := func(i int) error {
		return os.Remove(filepath.Join(dirs[i%len(dirs)], fmt.Sprintf("f%d", i)))
	}
	err := removeStep(0)
	if err == nil {
		t.Fatal("the first remove succeeded: the forced fault did not fall on the test's own remove")
	}
	if !errors.Is(err, syscall.EIO) {
		t.Errorf("the first remove: %v, want the injected EIO", err)
	}
	for i := 1; i < workFiles/2; i++ { // the body removes the first half
		for try := 0; ; try++ {
			if err := removeStep(i); err == nil {
				break
			} else if try >= 500 {
				t.Fatalf("remove %d: %v after %d tries", i, err, try)
			}
		}
	}
	t.Cleanup(func() { // the rest, before the TempDir's own held removal
		for i := workFiles / 2; i < workFiles; i++ {
			for try := 0; ; try++ {
				if err := removeStep(i); err == nil {
					break
				} else if try >= 500 {
					return // the held TempDir removal takes what is left
				}
			}
		}
	})
}

// TestTempDirParallel: two parallel subtests, each with its own t.TempDir:
// two clean-up holds, whose spans may overlap in either order.
func TestTempDirParallel(t *testing.T) {
	for i := 0; i < 2; i++ {
		t.Run(fmt.Sprintf("sub%d", i), func(t *testing.T) {
			t.Parallel()
			writeAll(t, workTree(t, t.TempDir()), false)
		})
	}
}

// TestCleanupDuringSetup: a clean-up hold while a crashtest.Setup is open in
// another goroutine, in a fixed order. On wasip1 GOMAXPROCS is 1, so
// -test.parallel is 1 and a t.Parallel subtest parked mid-way would deadlock
// a sibling in testing's parallel-slot wait; a plain goroutine holds without
// that limit. The goroutine enters Setup (hold open) and parks; the test
// body, resumed by that, makes its t.TempDir and writes — all held — and
// returns; the TempDir's clean-up hold then opens and releases while the
// setup hold is still open; the last registered cleanup (it runs after the
// TempDir's) lets the goroutine go on, and its strict writes prove the
// window stayed held the whole way: a hold released mid-span that reopened
// the window would fault them. The run injects nothing: every op of its body
// and cleanups runs under one hold or the other.
func TestCleanupDuringSetup(t *testing.T) {
	started := make(chan struct{})
	goOn := make(chan struct{})
	done := make(chan struct{})
	t.Cleanup(func() { close(goOn); <-done })
	go func() {
		defer close(done)
		crashtest.Setup(t, func() {
			close(started)
			<-goOn
			writeAll(t, workTree(t, t.TempDir()), true)
		})
	}()
	<-started // the setup hold is open from here to the goroutine's release
	writeAll(t, workTree(t, t.TempDir()), false)
}

// TestNoTempDirFail: the control — a test that never calls t.TempDir, so its
// binary makes no cleanup_hold call whatever it was built with. It fails
// deterministically, so every seed writes a trace and the A/B test can
// compare trace bodies byte for byte (a passing run writes none).
func TestNoTempDirFail(t *testing.T) {
	var root string
	for try := 0; ; try++ { // not t.TempDir (no TempDir cleanup), retried like the writes
		var err error
		root, err = os.MkdirTemp("", "cleanhold")
		if err == nil {
			break
		}
		if try >= 500 {
			t.Fatalf("mkdir temp: %v after %d tries", err, try)
		}
	}
	writeAll(t, []string{root, root, root, root}, false)
	t.Errorf("expected failure: the fixture's no-TempDir control")
}
