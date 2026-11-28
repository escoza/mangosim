package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestBuildStdExec: mangosim build -o applies the exec set by default (the
// guest imports mangosim.proc_spawn), -std fastpath and -std none leave it out,
// and the summary says which.
func TestBuildStdExec(t *testing.T) {
	if testing.Short() {
		t.Skip("builds guests")
	}
	t.Chdir("../..")
	dir := t.TempDir()
	for _, c := range []struct {
		args         []string
		exec, fast   bool
		wantInOutput string
	}{
		{nil, true, true, "os/exec runs child guests"},
		{[]string{"-std", "fastpath"}, false, true, "host fast paths"},
		{[]string{"-std", "exec"}, true, false, "os/exec runs child guests"},
		{[]string{"-std", "none"}, false, false, "without the host fast paths"},
		{[]string{"-fastpath=false"}, true, false, "os/exec runs child guests"},
	} {
		out := filepath.Join(dir, "g.wasm")
		args := append([]string{"-o", out}, c.args...)
		rc, so, se := runBuild(t, append(args, "./host/testdata/exectest")...)
		if rc != 0 || !strings.Contains(so, c.wantInOutput) {
			t.Fatalf("%v: rc=%d\n%s%s", c.args, rc, so, se)
		}
		wasm, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		imp, err := fastImportNames(wasm)
		if err != nil {
			t.Fatal(err)
		}
		if hasExecSet(imp) != c.exec || imp["mangosim.sha256_block"] != c.fast {
			t.Errorf("%v: exec %v fastpath %v, want %v %v", c.args, hasExecSet(imp), imp["mangosim.sha256_block"], c.exec, c.fast)
		}
		if got := strings.Join(wasmStdSets(imp), ","); (c.exec && !strings.Contains(got, "exec")) || (!c.exec && strings.Contains(got, "exec")) {
			t.Errorf("%v: wasmStdSets %q", c.args, got)
		}
	}
	if rc, _, se := runBuild(t, "-o", filepath.Join(dir, "x.wasm"), "-std", "nope", "./host/testdata/exectest"); rc != 2 || !strings.Contains(se, `unknown set "nope"`) {
		t.Errorf("-std nope: rc=%d %s", rc, se)
	}
}

// TestWasmStdSetsFlock: mangosim.flock alone does not claim the syscall set,
// since mangosim/mmap and compat overlays (bbolt, boltdb, goleveldb, etcd
// fileutil) import it too; the set's marker does.
func TestWasmStdSetsFlock(t *testing.T) {
	for _, c := range []struct {
		imp  []string
		want string
	}{
		{nil, ""},
		{[]string{"mangosim.flock"}, ""},
		{[]string{"mangosim.flock", "mangosim.mmap", "mangosim.munmap"}, ""},
		{[]string{"mangosim.statfs"}, ""},
		{[]string{"mangosim.flock", "mangosim.syscall_set"}, "syscall"},
		{[]string{"mangosim.sha256_block", "mangosim.syscall_set", "mangosim.proc_spawn"}, "fastpath,exec,syscall"},
		{[]string{"mangosim.flock", "mangosim.sha256_block"}, "fastpath"},
	} {
		imp := map[string]bool{}
		for _, n := range c.imp {
			imp[n] = true
		}
		got := strings.Join(wasmStdSets(imp), ",")
		if got != c.want {
			t.Errorf("%v: wasmStdSets %q, want %q", c.imp, got, c.want)
		}
	}
}

// TestBuildStdSyscall: a guest that imports mangosim.flock without the syscall
// set (mangosim/mmap's probeguest) is not reported as built with it; one built
// with the set is, even when it calls only Flock (flockonly) or no set name
// at all (probeguest).
func TestBuildStdSyscall(t *testing.T) {
	if testing.Short() {
		t.Skip("builds guests")
	}
	t.Chdir("../..")
	dir := t.TempDir()
	for _, c := range []struct {
		pkg, std string
		want     bool
	}{
		{"./mangosim/mmap/probeguest", "fastpath,net,exec", false},
		{"./mangosim/mmap/probeguest", "fastpath,net,exec,syscall", true},
		{"./cmd/mangosim/testdata/flockonly", "syscall", true},
		{"./cmd/mangosim/testdata/flockonly", "fastpath,net,exec,syscall", true},
	} {
		out := filepath.Join(dir, "g.wasm")
		rc, so, se := runBuild(t, "-o", out, "-std", c.std, c.pkg)
		if rc != 0 {
			t.Fatalf("%s -std %s: rc=%d\n%s%s", c.pkg, c.std, rc, so, se)
		}
		wasm, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		imp, err := fastImportNames(wasm)
		if err != nil {
			t.Fatal(err)
		}
		if c.pkg == "./mangosim/mmap/probeguest" && !imp["mangosim.flock"] {
			t.Errorf("%s: no mangosim.flock import; the test no longer covers mangosim/mmap", c.pkg)
		}
		got := slices.Contains(wasmStdSets(imp), "syscall")
		if got != c.want {
			t.Errorf("%s -std %s: wasmStdSets %v has syscall %v, want %v", c.pkg, c.std, wasmStdSets(imp), got, c.want)
		}
	}
}
