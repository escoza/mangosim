package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// snapshotOut is a directory name the package snapshot skips (snapshotSkips).
const snapshotOut = "mangosim-out"

// copyClassifyModule makes root a copy of the classify fixture's module that
// holds go.mod and the fixture package only (what moduleAt and the mount
// sha256 read), replacing any earlier copy of the package, and returns the
// package directory in it. A test that writes into the package directory
// writes into such a copy, never into the tracked fixture, which other test
// processes on the same tree replay from at the same time.
func copyClassifyModule(t *testing.T, root string) string {
	t.Helper()
	src := filepath.Join(testWd, classifyDir)
	mod, _, ok := moduleAt(src)
	if !ok {
		t.Fatalf("no module around %s", src)
	}
	rel, err := filepath.Rel(mod, src)
	if err != nil {
		t.Fatal(err)
	}
	gomod, err := os.ReadFile(filepath.Join(mod, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), gomod, 0o644); err != nil {
		t.Fatal(err)
	}
	pkg := filepath.Join(root, rel)
	if err := os.RemoveAll(pkg); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(pkg, os.DirFS(src)); err != nil {
		t.Fatal(err)
	}
	return pkg
}

// TestReplayTraceInsidePackageDir (BH1, the replay text): the state matrix of
// a bundle or trace inside the package directory it replays from. Inside
// (also through a symlink, and from a working directory reached through
// one): exit 2 with the move text. Under mangosim-out or outside: replays
// (exit 1), and when the package changed the refusal is "changed since the
// run", never the move text. A plain trace inside the package directory it
// was recorded in, replayed from a second, clean copy of the module: the
// clean copy matches and the trace replays. The run is recorded in a copy of
// the fixture's module (copyClassifyModule) and every row starts from a
// fresh copy of the package there, so the test never writes into the
// tracked fixture.
func TestReplayTraceInsidePackageDir(t *testing.T) {
	reportFixture(t) // builds the fixture binary
	root := t.TempDir()
	pkg := copyClassifyModule(t, root)
	trace, err := recordClassify(t, filepath.Join(reportFix.dir, "classify.test.wasm"), pkg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Bundled from the copy's package: the bundle's scrubbed trace.txt has
	// no recorded directory, so report resolves its mount from the working
	// directory, and that must be the copy's module, not the checkout's.
	bundle := reportBundleIn(t, pkg, trace)
	if !snapshotSkips(snapshotOut, false) {
		t.Fatalf("%s is not skipped by the snapshot", snapshotOut)
	}
	// The traces are module-scope recordings (mount=module), so the
	// inside-the-mount refusal names the module root the mount covered.
	const move, changed = "is inside the module root", "changed since the run"
	place := func(t *testing.T, rel string) string {
		p := filepath.Join(pkg, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.CopyFS(p, os.DirFS(bundle)); err != nil {
			t.Fatal(err)
		}
		return p
	}
	link := func(t *testing.T, target string) string {
		l := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(target, l); err != nil {
			t.Fatal(err)
		}
		return l
	}
	editPkg := func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(pkg, "bh-inside-edit.txt"), []byte("edited\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	file := func(dir string) []string {
		return []string{"-wasm", filepath.Join(dir, bundleName(roleWasm)), filepath.Join(dir, bundleName(roleTrace))}
	}
	rel, err := filepath.Rel(root, pkg)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct {
		name    string
		args    func(t *testing.T) []string // set up the row; the replay's arguments
		rc      int
		want    string // in stderr; "" = none
		notWant string // never in stderr
	}{
		{"a: in the package, unchanged", func(t *testing.T) []string { return []string{place(t, "bh-inside")} }, 2, move, changed},
		{"a': in the package, the working directory through a symlink", func(t *testing.T) []string {
			place(t, "bh-inside")
			lp := filepath.Join(link(t, root), rel)
			t.Chdir(lp)
			return []string{filepath.Join(lp, "bh-inside")}
		}, 2, move, changed},
		{"b: under mangosim-out, unchanged", func(t *testing.T) []string {
			return []string{place(t, filepath.Join(snapshotOut, "bh-inside"))}
		}, 1, "", move},
		{"c: outside, through a symlink", func(t *testing.T) []string { return []string{link(t, bundle)} }, 1, "", move},
		{"d: in the package, named through a symlink outside it", func(t *testing.T) []string {
			return []string{link(t, place(t, "bh-inside"))}
		}, 2, move, changed},
		{"e: outside, the package changed", func(t *testing.T) []string { editPkg(t); return []string{bundle} }, 2, changed, move},
		{"f: under mangosim-out, the package changed", func(t *testing.T) []string {
			p := place(t, filepath.Join(snapshotOut, "bh-inside"))
			editPkg(t)
			return []string{p}
		}, 2, changed, move},
		{"g: in the package, the file form", func(t *testing.T) []string { return file(place(t, "bh-inside")) }, 2, move, changed},
		{"h: a plain trace in its own package, from a clean copy of the module", func(t *testing.T) []string {
			h, _ := readTrace(t, trace)
			if h.Exec["dir"] != pkg {
				t.Fatalf("the recorded dir is %q, want %q (the first candidate)", h.Exec["dir"], pkg)
			}
			clean := copyClassifyModule(t, t.TempDir())
			b, err := os.ReadFile(trace)
			if err != nil {
				t.Fatal(err)
			}
			in := filepath.Join(pkg, "bh-inside-trace.txt")
			if err := os.WriteFile(in, b, 0o644); err != nil {
				t.Fatal(err)
			}
			t.Chdir(clean)
			return []string{"-wasm", h.Exec["wasm"], in}
		}, 1, "", move},
	} {
		t.Run(r.name, func(t *testing.T) {
			copyClassifyModule(t, root) // a fresh copy: no earlier row's files
			t.Chdir(pkg)
			rc, so, se := runReplay(r.args(t)...)
			if rc != r.rc || (r.want != "" && !strings.Contains(se, r.want)) || strings.Contains(se, r.notWant) {
				t.Errorf("exit %d, want %d; stderr wants %q, not %q\nstdout %q\nstderr %q", rc, r.rc, r.want, r.notWant, so, se)
			}
			if r.rc == 1 && !strings.Contains(so, "identical trace") {
				t.Errorf("stdout %q: want the identical trace line", so)
			}
		})
	}
}
