package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestModuleCompatDirGitignore: mangosim env's .mangosim in the module root
// holds a .gitignore of the single line "*" once moduleCompatDir has run,
// whether it made the directory or found it without one (a checkout from
// before the file existed); a .gitignore that is there already is kept.
func TestModuleCompatDirGitignore(t *testing.T) {
	for _, c := range []struct {
		name   string
		exists bool   // .mangosim is there before the call
		before string // the .gitignore it holds before the call ("" with exists: none)
		made   bool   // whether the call reports that it made .mangosim
		want   string // the .gitignore it holds after the call
	}{
		{"made", false, "", true, "*\n"},
		{"found without a .gitignore", true, "", false, "*\n"},
		{"found with the user's .gitignore", true, "keep/\n", false, "keep/\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			mod := t.TempDir()
			gdir := filepath.Join(mod, compatSubdir)
			gi := filepath.Join(gdir, ".gitignore")
			if c.exists {
				if err := os.Mkdir(gdir, 0o755); err != nil {
					t.Fatal(err)
				}
				if c.before != "" {
					if err := os.WriteFile(gi, []byte(c.before), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			got, made, err := moduleCompatDir(mod)
			if err != nil || got != gdir || made != c.made {
				t.Fatalf("moduleCompatDir = %q, %v, %v; want %q, %v", got, made, err, gdir, c.made)
			}
			if b, err := os.ReadFile(gi); err != nil || string(b) != c.want {
				t.Errorf(".gitignore = %q, %v; want %q", b, err, c.want)
			}
		})
	}
}

// TestExecWritesGitignore: after a run that goes ahead, the package's report
// directory (<MANGOSIM_OUT>/<package import path>, under the module's
// mangosim-out/exec by default) holds a .gitignore of the single line "*", so
// the run stays out of git status; one that is there already is kept. The
// MANGOSIM_OUT root gets none (the user named it), and a refused run writes
// nothing at all (TestExecRefusalLeavesNoOutput).
func TestExecWritesGitignore(t *testing.T) {
	wasm := buildTestWasm(t, classifyDir)
	for _, c := range []struct {
		name, before, want string
	}{
		{"written", "", "*\n"},
		{"kept", "keep/\n", "keep/\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := t.TempDir()
			pkg := execPkgOut(t, out, classifyDir)
			gi := filepath.Join(pkg, ".gitignore")
			if c.before != "" {
				if err := os.MkdirAll(pkg, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(gi, []byte(c.before), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			rc, so, _ := runExec(t, classifyDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": out}, "-test.run=^TestPass$")
			if rc != 0 {
				t.Fatalf("exit %d, want 0:\n%s", rc, so)
			}
			if b, err := os.ReadFile(gi); err != nil || string(b) != c.want {
				t.Errorf("%s = %q, %v; want %q", gi, b, err, c.want)
			}
			if _, err := os.Lstat(filepath.Join(out, ".gitignore")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the MANGOSIM_OUT root has a .gitignore of its own (err %v)", err)
			}
		})
	}
}
