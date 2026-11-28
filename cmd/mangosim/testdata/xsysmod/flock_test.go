// Package xsysmod is the fixture of mangosim env's compat tests: its test
// imports golang.org/x/sys/unix, which has no file for wasip1 without the
// compat overlay (go test then ends "[setup failed]": build constraints
// exclude all Go files), and calls unix.Flock, which the overlay routes to
// the simulated host. The tests set the x/sys version in go.mod to one in
// the module cache.
package xsysmod

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestFlock(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fd := int(f.Fd())
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatalf("Flock(LOCK_EX|LOCK_NB): %v", err)
	}
	if err := unix.Flock(fd, unix.LOCK_UN); err != nil {
		t.Fatalf("Flock(LOCK_UN): %v", err)
	}
	t.Log("locked and unlocked")
}

// The guest's disk is the package directory, here the module root, without
// mangosim env's .mangosim (its module copies).
func TestNoMangosimDir(t *testing.T) {
	if _, err := os.Stat("go.mod"); err != nil {
		t.Fatalf("the module root is not the working directory: %v", err)
	}
	if _, err := os.Stat(".mangosim"); !os.IsNotExist(err) {
		t.Fatalf("guest sees .mangosim: %v", err)
	}
}
