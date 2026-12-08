// Package keepdisk is the fixture of mangosim replay's disk capture
// (TestKeepDiskGoTestExec, TestKeepDiskExecNoErrorLine): each test does what
// a database test does, writing test.db into t.TempDir() and syncing it, and
// then ends in one way. Testing's cleanup removes the directory, so the file
// is there only at the failing line. Built for wasip1 only.
package keepdisk

import (
	"os"
	"path/filepath"
	"testing"
)

// Known is test.db's content.
const Known = "keepdisk-known-bytes-0123456789\n"

// writeDB writes test.db under t.TempDir() with Known, syncs and closes it.
func writeDB(t *testing.T) {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(Known); err != nil {
		t.Fatal(err)
	}
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestPass writes the file and passes.
func TestPass(t *testing.T) { writeDB(t) }

// TestFatal writes the file and fails with a t.Fatalf line.
func TestFatal(t *testing.T) {
	writeDB(t)
	t.Fatalf("db is corrupt")
}

// TestPanic writes the file and panics: no error line.
func TestPanic(t *testing.T) {
	writeDB(t)
	panic("db is corrupt")
}

// TestFailNow writes the file and fails with no message.
func TestFailNow(t *testing.T) {
	writeDB(t)
	t.FailNow()
}

// TestRawMark writes the file, logs a raw ^V byte (testing escapes it, so
// the line may hide a failure mark) and panics.
func TestRawMark(t *testing.T) {
	writeDB(t)
	t.Log("raw \x16 byte")
	panic("db is corrupt")
}

// TestBig writes a 2 MiB big.db under t.TempDir() and fails: a tree over a
// 1 MiB bound.
func TestBig(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "big.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(make([]byte, 2<<20)); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	t.Fatalf("db is too big")
}
