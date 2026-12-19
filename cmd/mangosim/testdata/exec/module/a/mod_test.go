// Package a is the fixture of TestExecModuleMount, TestResolveExecModuleScope
// and TestExecMountScopeLimit (cmd/mangosim/exec_module_test.go): a module
// whose root is mounted around the package, so the test reads a file in the
// module root's testdata (../testdata/shared.txt) and one in the sibling
// package b (../b/file.txt), the gap-B shape (a fixture beside the source, a
// file outside the package directory). Both reads pass natively and under a
// module mount; on a package-only snapshot both miss.
//
// The module holds its own go.mod, so the module root the test reads from is
// this directory (execPackage's nearest go.mod): the run's mount is these
// five files, not the checkout's whole module.
package a

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// readFixtures reads both files the package directory alone does not hold
// and returns what they hold.
func readFixtures(t *testing.T) (string, string) {
	t.Helper()
	shared, err := os.ReadFile("../testdata/shared.txt")
	if err != nil {
		t.Fatalf("../testdata/shared.txt: %v", err)
	}
	bfile, err := os.ReadFile("../b/file.txt")
	if err != nil {
		t.Fatalf("../b/file.txt: %v", err)
	}
	return string(shared), string(bfile)
}

// TestModuleReads passes when both reads work: the guest's disk holds more
// than the package directory. It prints the guest's view of its caller and
// working directory for the test to assert.
func TestModuleReads(t *testing.T) {
	shared, bfile := readFixtures(t)
	t.Logf("shared %q", shared)
	t.Logf("bfile %q", bfile)
	wd, _ := os.Getwd()
	_, file, _, _ := runtime.Caller(0)
	rel, rerr := filepath.Rel(wd, file)
	t.Logf("pwd %q caller %s rel %q err %v", wd, file, rel, rerr)
	if p := os.Getenv("PWD"); p != "" && p != wd {
		t.Errorf("PWD %q is not the working directory %q", p, wd)
	}
}

// TestModuleFails reads both fixtures first (so reaching the t.Errorf shows
// the reads worked) and then fails, so the run writes a trace for the
// replay tests to record.
func TestModuleFails(t *testing.T) {
	readFixtures(t)
	t.Errorf("fails on purpose, so the run writes a trace")
}
