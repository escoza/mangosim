package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tidy runs go mod tidy in dir, failing the test on error.
func tidy(t *testing.T, dir string) {
	t.Helper()
	if out, err := goIn(dir, "mod", "tidy"); err != nil {
		t.Fatalf("go mod tidy: %v\n%s", err, out)
	}
}

// A go.mod replace of logrus by itself at a version with an entry gets that
// entry (the guest builds, nothing warned); a replace by a version without
// one builds without it and warns with the module and both versions
// (cosmos-sdk's goleveldb, recensus-1105).
func TestBuildCompatReplacedVersion(t *testing.T) {
	for _, c := range []struct {
		require, to string
		rc          int
		warn        string
	}{
		{"v1.9.1", "v1.9.3", 0, ""},
		{"v1.9.3", "v1.9.1", 1, "mangosim build: compat: WARNING: " + logrusPath + "@v1.9.3 is replaced by " + logrusPath + "@v1.9.1 in go.mod and its overlay is not applied: compat has an overlay for "},
	} {
		t.Run(c.require+"=>"+c.to, func(t *testing.T) {
			x7Module(t, logrusPath, c.require, nil)
			b, _ := os.ReadFile("go.mod")
			b = append(b, "\nreplace "+logrusPath+" => "+logrusPath+" "+c.to+"\n"...)
			if err := os.WriteFile("go.mod", b, 0o644); err != nil {
				t.Fatal(err)
			}
			tidy(t, ".")
			rc, so, se := runBuild(t, "-o", filepath.Join(t.TempDir(), "g.wasm"), ".")
			if rc != c.rc || c.warn == "" && strings.Contains(se, "WARNING") || !strings.Contains(se, c.warn) {
				t.Fatalf("rc=%d, want %d, warning %q\n%s%s", rc, c.rc, c.warn, so, se)
			}
		})
	}
}

// A module in a go.work workspace (etcd's server/, recensus-1105) whose
// build list is the same without the workspace gets its overlays with
// GOWORK=off, and mangosim build says so in one line; with -compat=false (the
// workspace build, which is what mangosim did before) it fails.
func TestBuildCompatWorkspace(t *testing.T) {
	x7Module(t, logrusPath, "v1.9.3", nil)
	app, _ := os.Getwd()
	root := filepath.Dir(app)
	for name, body := range map[string]string{
		filepath.Base(app) + "/main.go": "package main\n\nimport (\n\t_ \"example.com/lib\"\n\t_ \"" + logrusPath + "\"\n)\n\nfunc main() {}\n",
		"go.work":                       "go 1.24\n\nuse (\n\t./" + filepath.Base(app) + "\n\t./lib\n)\n",
		"lib/go.mod":                    "module example.com/lib\n\ngo 1.24\n",
		"lib/lib.go":                    "package lib\n",
	} {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := os.ReadFile("go.mod")
	b = append(b, "\nrequire example.com/lib v0.0.0\n\nreplace example.com/lib => ../lib\n"...)
	if err := os.WriteFile("go.mod", b, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORK", "off")
	tidy(t, ".")
	t.Setenv("GOWORK", "")
	note := "mangosim build: compat: " + filepath.Join(root, "go.work") + " set aside (GOWORK=off) to apply the overlays"
	wasm := filepath.Join(t.TempDir(), "g.wasm")
	for _, args := range [][]string{{"-o", wasm, "."}, {"."}} {
		if rc, so, se := runBuild(t, args...); rc != 0 || strings.Count(se, note) != 1 {
			t.Fatalf("%v: rc=%d, want 0 and the note once\n%s%s", args, rc, so, se)
		}
	}
	if rc, so, se := runBuild(t, "-compat=false", "-o", wasm, "."); rc != 1 {
		t.Fatalf("-compat=false: rc=%d, want 1\n%s%s", rc, so, se)
	}
	// The check lists the build's own -tags and packages (compat.Scope):
	// under -tags foo the app imports a workspace module that its go.mod
	// does not require, and example.com/wsonly is one, so without the
	// workspace either build would take it from elsewhere (the proxy). Both
	// are refused with a warning; the default build is not.
	for name, body := range map[string]string{
		"go.work":                        "go 1.24\n\nuse (\n\t./" + filepath.Base(app) + "\n\t./lib\n\t./wsonly\n)\n",
		"wsonly/go.mod":                  "module example.com/wsonly\n\ngo 1.24\n",
		"wsonly/w.go":                    "package wsonly\n",
		filepath.Base(app) + "/foo.go":   "//go:build foo\n\npackage main\n\nimport _ \"example.com/wsonly\"\n",
		filepath.Base(app) + "/sub/s.go": "package sub\n\nimport _ \"example.com/wsonly\"\n",
	} {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	refused := "mangosim build: compat: WARNING: overlays not applied: workspace mode (" + filepath.Join(root, "go.work") + ")"
	for _, c := range []struct {
		args    []string
		refused bool
	}{{[]string{"."}, false}, {[]string{"-tags", "foo", "."}, true}, {[]string{".", "example.com/wsonly"}, true}} {
		rc, so, se := runBuild(t, c.args...)
		if c.refused != strings.Contains(se, refused) || c.refused == strings.Contains(se, note) || !c.refused && rc != 0 {
			t.Errorf("%v: rc=%d, want refused=%v\n%s%s", c.args, rc, c.refused, so, se)
		}
		// a refused build fails (logrus needs its overlay), and stdout,
		// which the census logs keep, says why, not stderr alone
		if c.refused != (rc == 1 && strings.Contains(so, "\ncompat: no overlay was applied: workspace mode ("+filepath.Join(root, "go.work")+")")) {
			t.Errorf("%v: rc=%d, want the no-overlay line on stdout=%v\n%s", c.args, rc, c.refused, so)
		}
	}
	// From a subdirectory the check lists that directory's package, which
	// imports the workspace-only module (its patterns are moved to the module
	// root, where compat runs the go command): refused, as from the root.
	t.Chdir("sub")
	if rc, so, se := runBuild(t, "."); !strings.Contains(se, refused) {
		t.Errorf("from sub/: rc=%d, want refused\n%s%s", rc, so, se)
	}
}
