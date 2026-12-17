package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.escoza.com/mangosim/compat"
)

// A dependency that a replace directive swaps for a local directory whose
// files are a version an entry covers (etcd's server/ builds client/pkg/v3
// from ../client/pkg): mangosim build and mangosim env overlay it in place and
// say so; a directory that is not a covered version is refused by name, with
// the replace line and the way around it; and an edit of a pinned file there
// is another env key, as it is for the module under test.

const (
	// logrus v1.8.3..v1.9.3 share the same upstream files and overlay; treeMatch names the first matching entry.
	dirApplied = "overlay on github.com/sirupsen/logrus, replaced by ./logrus (matched v1.8.3; disk unchanged): add terminal_check_wasip1.go, retag terminal_check_notappengine.go"
	dirRefused = "WARNING: github.com/sirupsen/logrus@v1.9.3 is replaced by ./logrus in go.mod and its overlay is not applied: the replacement is a directory whose files are those of no covered version (v1.8.3: pin terminal_check_no_terminal.go sha256 mismatch (have "
)

// dirReplaceModule is x7Module's probe of logrus at ver with the module
// replaced by ./logrus: a writable copy of upstream at ver from the module
// cache. It returns the probe's directory and the file the entry pins.
func dirReplaceModule(t *testing.T, ver string) (string, string) {
	t.Helper()
	x7Module(t, logrusPath, ver, nil)
	dir, _ := os.Getwd()
	out, err := goIn(dir, "list", "-m", "-f", "{{.Dir}}", logrusPath)
	if err != nil {
		t.Fatalf("go list -m: %v\n%s", err, out)
	}
	src, dst := strings.TrimSpace(string(out)), filepath.Join(dir, "logrus")
	err = filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		to := filepath.Join(dst, rel)
		if d.IsDir() {
			if err := os.MkdirAll(to, 0o755); err != nil {
				return err
			}
			return os.Chmod(to, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(to, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile("go.mod")
	if err := os.WriteFile("go.mod", append(b, "\nreplace "+logrusPath+" => ./logrus\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	tidy(t, ".")
	return dir, filepath.Join(dst, "terminal_check_no_terminal.go")
}

// mangosim build: the guest (-o) builds with the overlay on the replaced
// directory, and says so; with the pinned file edited there, the build fails
// as without compat and the refusal names the module, the replace line and
// the way around it.
func TestBuildCompatDirReplace(t *testing.T) {
	dir, pinned := dirReplaceModule(t, "v1.9.3")
	rc, so, se := runBuild(t, "-o", filepath.Join(t.TempDir(), "g.wasm"), ".")
	if rc != 0 || !strings.Contains(se, "mangosim build: compat: "+dirApplied) || strings.Contains(se, "WARNING") {
		t.Fatalf("rc=%d\n%s%s", rc, so, se)
	}
	if _, err := os.Stat(filepath.Join(dir, "logrus", "terminal_check_wasip1.go")); err == nil {
		t.Error("the overlay's file was written into the replaced directory")
	}
	appendToFile(t, pinned, "// x\n")
	rc, so, se = runBuild(t, "-o", filepath.Join(t.TempDir(), "g.wasm"), ".")
	if rc != 1 || !strings.Contains(se, "mangosim build: compat: "+dirRefused) {
		t.Fatalf("after the edit: rc=%d\n%s%s", rc, so, se)
	}
	for _, must := range []string{
		"compat: github.com/sirupsen/logrus is replaced by ./logrus in go.mod; overlay not applied: the replacement is a directory whose files are those of no covered version (",
		"remove the replace directive (replace github.com/sirupsen/logrus => ./logrus) to build the upstream github.com/sirupsen/logrus@v1.9.3, or make the directory's files those of a covered version (v1.4.0, v1.8.3, ",
	} {
		if !strings.Contains(so, must) {
			t.Errorf("stdout does not name %q:\n%s", must, so)
		}
	}
}

// envCompatKey is the name of the compat directory mangosim env's GOFLAGS name
// (compat-<key>).
func envCompatKey(t *testing.T, so string) string {
	t.Helper()
	m := regexp.MustCompile(`(?:-modfile|-overlay)=(\S*/(compat-[^/\s]+)/\S+)`).FindStringSubmatch(envVars(t, so)["GOFLAGS"])
	if m == nil {
		t.Fatalf("GOFLAGS names no compat directory:\n%s", so)
	}
	return m[2]
}

// mangosim env says on every run what it overlays on the replaced directory;
// an edit of the pinned file there is another key (the old overlay would
// otherwise be reused over the user's edit), and restoring the file is the
// first overlay again.
func TestEnvDirOverlayCacheInvalidation(t *testing.T) {
	offlineEnv(t)
	dir, pinned := dirReplaceModule(t, "v1.9.3")
	orig, _ := os.ReadFile(pinned)
	rc, so1, se1 := runEnv(t, dir, "-std", "none")
	if rc != 0 || !strings.Contains(se1, "# mangosim env: compat "+dirApplied) {
		t.Fatalf("rc=%d\n%s%s", rc, so1, se1)
	}
	key1 := envCompatKey(t, so1)
	appendToFile(t, pinned, "// x\n")
	rc, so2, se2 := runEnv(t, dir, "-std", "none")
	if key2 := envCompatKey(t, so2); rc != 0 || strings.Contains(se2, dirApplied) || key2 == key1 {
		t.Errorf("after the edit: rc=%d, key %q (was %q)\n%s%s", rc, key2, key1, so2, se2)
	}
	if err := os.WriteFile(pinned, orig, 0o644); err != nil {
		t.Fatal(err)
	}
	rc, so3, se3 := runEnv(t, dir, "-std", "none")
	if rc != 0 || !strings.Contains(se3, "# mangosim env: compat "+dirApplied) || envCompatKey(t, so3) != key1 {
		t.Errorf("restored: rc=%d, key %q, want %q\n%s%s", rc, envCompatKey(t, so3), key1, so3, se3)
	}
}

// The compat key covers what the structural check reads in a replaced
// directory compat has an entry for (replacedDir.fp), and nothing else of it:
// a directory without an entry keeps its key.
func TestCompatKeyReplacedFiles(t *testing.T) {
	key := func(r ...replacedDir) string {
		return compatKey("go1.27.3", "go.mod", []byte("module m\n"), []byte("sum\n"), compat.Settings{}, nil, r, "", nil, nil)
	}
	lib := replacedDir{Path: "../lib", Dir: "/a/lib", ModSHA256: "m1"}
	if key(lib) != key(lib) || key(replacedDir{Path: "../lib", ModSHA256: "m1", fp: "x"}) == key(lib) {
		t.Fatal("the key does not change with what the structural check reads in the replaced directory")
	}
	two := replacedDir{Path: "../two", ModSHA256: "m2", fp: "y"}
	if key(lib, two) == key(lib) || key(lib, two) == key(lib, replacedDir{Path: "../two", ModSHA256: "m2"}) {
		t.Fatal("the key does not cover the files of every replaced directory")
	}
	// delimited: the fingerprint of one directory cannot be split with another's
	if key(replacedDir{Path: "a", fp: "bc"}) == key(replacedDir{Path: "ab", fp: "c"}) {
		t.Error("key: replaced path and fingerprint not delimited")
	}
}

// replacedFingerprints: a replaced directory of a module compat has an entry
// for gets what the structural check reads in it (compat.MainFingerprint); a
// module without an entry gets nothing, so its key stays.
func TestReplacedFingerprints(t *testing.T) {
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "terminal_check_no_terminal.go"), []byte("package logrus\n"), 0o644)
	repl := []replacedDir{{Path: "../logrus", Module: logrusPath, Dir: d}, {Path: "../other", Module: "example.com/unknown", Dir: d}}
	replacedFingerprints(repl, compat.Settings{})
	if repl[0].fp == "" || repl[0].fp != compat.MainFingerprint(d, logrusPath, compat.Settings{}) {
		t.Errorf("known module: fp %q", repl[0].fp)
	}
	if repl[1].fp != "" {
		t.Errorf("module without an entry: fp %q, want none", repl[1].fp)
	}
	before := repl[0].fp
	appendToFile(t, filepath.Join(d, "terminal_check_no_terminal.go"), "// x\n")
	replacedFingerprints(repl, compat.Settings{})
	if repl[0].fp == before {
		t.Error("the pinned file edited: the fingerprint did not change")
	}
}

// staleChanges names a pinned file of a replaced directory that was overlaid
// in place when it was edited since the env (compatSource.DirOverlays), by
// the module's path and the file's.
func TestStaleChangesDirOverlay(t *testing.T) {
	d, m := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(m, "go.mod"), []byte("module m\n"), 0o644) // the base modfile, as it was
	modSum, _ := fileSHA256(filepath.Join(m, "go.mod"))
	p := filepath.Join(d, "lock.go")
	os.WriteFile(p, []byte("package x\n"), 0o644)
	sum, _ := fileSHA256(p)
	src := compatSource{Modfile: filepath.Join(m, "go.mod"), ModfileSHA256: modSum,
		DirOverlays: []compat.DirOverlay{{Path: "example.com/lib", Dir: d, Pins: map[string]string{"lock.go": sum}}}}
	if changed := staleChanges(src); len(changed) != 0 {
		t.Fatalf("unchanged: %v", changed)
	}
	appendToFile(t, p, "// x\n")
	if changed := staleChanges(src); len(changed) != 1 || changed[0] != "example.com/lib/lock.go" {
		t.Fatalf("edited: %v, want [example.com/lib/lock.go]", changed)
	}
	os.Remove(p)
	if changed := staleChanges(src); len(changed) != 1 {
		t.Fatalf("removed: %v, want the file named", changed)
	}
}
