package codecheck

// Cross-vet: the module must type-check for darwin/arm64 too, because the
// release CI runs a macOS job (CircleCI, on release tags). A symbol used from an untagged file but defined
// only in a _linux.go file builds on Linux and fails on every other platform.
// TestDarwinVet runs go vet ./... at the module root for darwin/arm64 and reads
// the result through darwinVetCheck, the one reading of the verdict.
// TestDarwinVetCatchesLinuxOnly plants that fault in throwaway modules (both
// shapes go vet reports it, one in a package only ./... reaches) and a clean
// run that still prints output, and requires darwinVetCheck, on the same run,
// to call each what it is, so the real check and the planted checks cannot
// drift.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// crossVet runs go vet ./... in dir with GOOS=darwin GOARCH=arm64 (GOFLAGS as
// inherited) and returns its combined output and the command's error. A
// failed run is never read as a clean one: err is what go vet exited with.
func crossVet(t *testing.T, dir string) (string, error) {
	t.Helper()
	cmd := exec.Command("go", "vet", "./...")
	cmd.Dir = dir
	// os/exec lets the last duplicate win, so these override an inherited GOOS or GOARCH.
	cmd.Env = append(os.Environ(), "GOOS=darwin", "GOARCH=arm64")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// darwinVetFails is the one verdict on a crossVet run; TestDarwinVet and every
// planted row read it, so it is under test from both sides. Any failed run is
// a broken darwin build, whatever go vet printed: "undefined: f" for a symbol
// defined only in a _linux.go file, "build constraints exclude all Go files"
// for an imported package with no file but _linux.go ones, or other wording.
// out is deliberately not read: no wording of a failed run makes it clean,
// and output alone (go vet -x lists its commands) does not make a run failed.
func darwinVetFails(out string, err error) bool {
	return err != nil
}

// darwinVetCheck is the real check's report on one crossVet run: "" when the
// module vets clean, else the message TestDarwinVet prints. TestDarwinVet reads
// it on this module and every planted row reads it on its own run, so the real
// check's reading of the verdict is under test from both sides.
func darwinVetCheck(out string, err error) string {
	if !darwinVetFails(out, err) {
		return ""
	}
	return fmt.Sprintf("go vet ./... (GOOS=darwin GOARCH=arm64): %v\n%s\n"+
		"this module must type-check for darwin/arm64 (the macOS release CI job); a symbol used from an untagged file is defined only in a _linux.go file: "+
		"add a !linux stub (see probes/linux/disk/d2/fill_other.go) or drop the accidental _linux suffix", err, out)
}

// TestDarwinVet requires the module to vet clean for darwin/arm64.
func TestDarwinVet(t *testing.T) {
	if msg := darwinVetCheck(crossVet(t, filepath.Join("..", ".."))); msg != "" {
		t.Fatal(msg)
	}
}

// crossVetModule writes the module crossvet into a new temporary directory,
// go.mod first and then files as path, content pairs (a path may name a
// sub-package directory), and returns the directory.
func crossVetModule(t *testing.T, files ...[2]string) string {
	t.Helper()
	dir := t.TempDir()
	for _, file := range append([][2]string{{"go.mod", "module crossvet\n\ngo 1.21\n"}}, files...) {
		path := filepath.Join(dir, file[0])
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(file[0]), err)
		}
		if err := os.WriteFile(path, []byte(file[1]), 0o644); err != nil {
			t.Fatalf("write %s: %v", file[0], err)
		}
	}
	return dir
}

// TestDarwinVetCatchesLinuxOnly plants the faults TestDarwinVet looks for and
// requires darwinVetFails, the verdict TestDarwinVet reads, to call each a
// failure, and darwinVetCheck, the real check, to report each; the portable
// module is clean. A failing row also names a line go vet prints for its shape
// and one it must not print, so a row cannot pass as another row's shape: the
// second shape is planted because a verdict narrowed to "undefined" passes the
// first. The sub-package shape is planted because the root does not import it:
// only ./... reaches it, so a vet of the root alone is clean. The verbose row
// is a clean run that prints (go vet -x lists its commands): output alone is
// not a failure.
func TestDarwinVetCatchesLinuxOnly(t *testing.T) {
	for _, c := range []struct {
		name    string
		fails   bool
		want    string // a line go vet prints for this shape ("" for the plain clean row)
		wantNot string // a line go vet must not print for this shape
		goflags string // GOFLAGS added to the inherited ones for this row ("" for none)
		files   [][2]string
	}{
		{
			name:  "linux-only",
			fails: true,
			want:  "undefined: f",
			files: [][2]string{{"main.go", "package main\n\nfunc main() {\n\tf()\n}\n"}, {"f_linux.go", "package main\n\nfunc f() {}\n"}},
		},
		{
			name:    "linux-only-package",
			fails:   true,
			want:    "build constraints exclude all Go files",
			wantNot: "undefined",
			files: [][2]string{
				{"main.go", "package main\n\nimport \"crossvet/zzlin\"\n\nfunc main() {\n\tzzlin.F()\n}\n"},
				{"zzlin/f_linux.go", "package zzlin\n\nfunc F() {}\n"},
			},
		},
		{
			name:    "linux-only-subpackage",
			fails:   true,
			want:    "undefined: f",
			wantNot: "build constraints exclude",
			files: [][2]string{
				{"main.go", "package main\n\nfunc main() {}\n"},
				{"sub/main.go", "package sub\n\nfunc G() {\n\tf()\n}\n"},
				{"sub/f_linux.go", "package sub\n\nfunc f() {}\n"},
			},
		},
		{
			name:  "portable",
			fails: false,
			files: [][2]string{{"main.go", "package main\n\nfunc main() {\n\tf()\n}\n"}, {"f.go", "package main\n\nfunc f() {}\n"}},
		},
		{
			name:    "portable-verbose",
			fails:   false,
			goflags: "-x",
			want:    "pkg/tool/",
			files:   [][2]string{{"main.go", "package main\n\nfunc main() {\n\tf()\n}\n"}, {"f.go", "package main\n\nfunc f() {}\n"}},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.goflags != "" {
				t.Setenv("GOFLAGS", strings.TrimSpace(os.Getenv("GOFLAGS")+" "+c.goflags))
			}
			out, err := crossVet(t, crossVetModule(t, c.files...))
			if got := darwinVetFails(out, err); got != c.fails {
				t.Fatalf("darwinVetFails = %v, want %v: err=%v\n%s", got, c.fails, err, out)
			}
			if got := darwinVetCheck(out, err) != ""; got != c.fails {
				t.Fatalf("darwinVetCheck = %v, want %v: err=%v\n%s", got, c.fails, err, out)
			}
			if c.want != "" && !strings.Contains(out, c.want) {
				t.Fatalf("go vet did not print %q, so this row is not the shape it claims: err=%v\n%s", c.want, err, out)
			}
			if c.wantNot != "" && strings.Contains(out, c.wantNot) {
				t.Fatalf("go vet printed %q, so this row is not the shape it claims: err=%v\n%s", c.wantNot, err, out)
			}
		})
	}
}
