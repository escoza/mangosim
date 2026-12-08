package surfaced

// Fixtures for the fault-surfaced summary and excuse of mangosim exec
// (exec_surfaced_test.go). Built for wasip1 only. Run under
// MANGOSIM_FAULTS=disk MANGOSIM_FAULTS_MIN=1: the first faultable disk op of
// each test gets exactly one forced fault (host.Arm.MinDisk), EIO or ENOSPC
// as the seed picks where the op can take both, so each test fails the same
// way at every seed of a kind.

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// want is what every fixture writes: 10000 bytes in 2000-byte writes.
var want = bytes.Repeat([]byte("mango"), 2000)

// TestMain lays out the file TestSurfacedMixed writes into, before any
// test's fault window opens (it opens at the test's "=== RUN " line), so the
// first faultable op of that test is its write and not a create.
func TestMain(m *testing.M) {
	if err := os.WriteFile(filepath.Join(os.TempDir(), "surfaced-mixed"), nil, 0o644); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

// TestSurfacedWrite reports every error: under the forced fault it fails by
// naming the injected error (a fault-fail tagged fault-surfaced).
func TestSurfacedWrite(t *testing.T) {
	p := filepath.Join(os.TempDir(), "surfaced-write")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if _, err := f.Write(want); err != nil {
		t.Fatalf("err: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("err: %v", err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("read back %d bytes, want %d", len(got), len(want))
	}
}

// TestSurfacedPanic drops the errors and trusts the data: under the forced
// fault the file is missing or the write fell short, and the test panics (a
// fault-fail that is not fault-surfaced).
func TestSurfacedPanic(t *testing.T) {
	p := filepath.Join(os.TempDir(), "surfaced-panic")
	f, _ := os.Create(p)
	if f != nil {
		f.Write(want)
		f.Close()
	}
	got, _ := os.ReadFile(p)
	if !bytes.Equal(got, want) {
		panic("surfaced: the data read back is not the data written")
	}
}

// TestSurfacedNoIO does no I/O: no fault reaches it.
func TestSurfacedNoIO(t *testing.T) {
	if len(want) != 10000 {
		t.Fatal("arithmetic")
	}
}

// TestSurfacedMixed writes into the empty file TestMain laid out, so the
// forced fault lands on the write, which takes both kinds: the seed picks
// EIO or ENOSPC. It reports EIO by its own check (fault-surfaced) and
// handles ENOSPC as a short write, then fails on the data that is not all
// there (fault-fail, untagged). One test, both kinds of seed: its roll-up
// carries no tag.
func TestSurfacedMixed(t *testing.T) {
	p := filepath.Join(os.TempDir(), "surfaced-mixed")
	f, err := os.OpenFile(p, os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	n, err := f.Write(want)
	if err != nil && !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("err: %v", err)
	}
	f.Close()
	got, _ := os.ReadFile(p)
	if !bytes.Equal(got, want) {
		t.Fatalf("contents differ: %d bytes (the write returned %d), want %d", len(got), n, len(want))
	}
}
