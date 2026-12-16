package compat_test

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/compat"
)

// x7Pkg is the package of a module the X7 test builds. The census repos
// import the modules' root packages, except goleveldb, whose storage package
// is the one the entry patches.
func x7Pkg(m *compat.Module) string {
	switch m.Path {
	case "github.com/syndtr/goleveldb":
		return m.Path + "/leveldb/storage"
	case "github.com/go-kit/log":
		return m.Path + "/term"
	case "go.etcd.io/etcd/client/pkg/v3":
		if strings.HasPrefix(m.Version, "v3.5.") {
			return m.Path + "/transport" // the reach fix C entries: the sockopt retag and add
		}
		return m.Path + "/fileutil"
	case "github.com/cheggaaa/pb/v3":
		// The entry adds termutil/term_wasip1.go, and termutil is the package
		// tidb's error names. The root imports fatih/color, whose go-isatty
		// v0.0.12 (pb's own go.mod) has no wasip1 file, so a probe module of
		// pb alone cannot build the root; tidb's build list holds a newer one.
		return m.Path + "/termutil"
	case "github.com/coreos/go-systemd/v22":
		return m.Path + "/journal"
	case "github.com/dgraph-io/ristretto/v2":
		return m.Path + "/z"
	case "github.com/dgraph-io/ristretto":
		// z is the package the entry patches: badger v3.2011.0 imports it 30
		// times, and z/simd, the package the entry's retags and add are in, is
		// z's own dependency. Without the overlay z does not build: its
		// mmap_unix.go matches wasip1 and its x/sys has no wasip1 files.
		return m.Path + "/z"
	case "github.com/prometheus/prometheus":
		return m.Path + "/tsdb/fileutil"
	case "github.com/prometheus/client_golang":
		// The reach fix F entry patches the prometheus package, whose
		// process_collector.go the overlay's file completes.
		return m.Path + "/prometheus"
	}
	return m.Path
}

// x7ExtraRequires are extra requirements of the probe module of an entry, for
// a dependency whose version the module pins and this test's Go cannot build:
// pebble/v2 v2.1.4 pins github.com/cockroachdb/swiss v0.0.0-20251224182025-b0f6560f979b,
// whose fastrand64 and hashFn exist only below go1.27 (its runtime_go1.20.go:
// "(go1.20 && !go1.27) || untested_go_version"); inngest pins the later swiss
// over it too.
var x7ExtraRequires = map[string][]string{
	"github.com/cockroachdb/pebble/v2@v2.1.4": {"github.com/cockroachdb/swiss v0.0.0-20260820225851-333444432258"},
}

// x7Module writes a throwaway module that requires path@version (and
// x7ExtraRequires for it) and imports pkg, with go.mod and go.sum resolved
// (this needs the module proxy or a warm module cache, like the bbolt tests).
func x7Module(t *testing.T, path, version, pkg string) string {
	t.Helper()
	if testing.Short() {
		t.Skip("downloads and builds third-party modules for wasip1")
	}
	dir := t.TempDir()
	src := fmt.Sprintf("package main\n\nimport _ %q\n\nfunc main() {}\n", pkg)
	gomod := fmt.Sprintf("module x7probe\n\ngo 1.24\n\nrequire %s %s\n", path, version)
	for _, r := range x7ExtraRequires[path+"@"+version] {
		gomod += "\nrequire " + r + "\n"
	}
	for name, body := range map[string]string{
		"go.mod":  gomod,
		"main.go": src,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	goRun(t, dir, "mod", "tidy")
	return dir
}

// pinned drops the any-version entries (golang.org/x/sys, which the build
// lists of logrus and goleveldb hold too) from an applied list.
func pinned(ms []*compat.Module) []*compat.Module {
	var out []*compat.Module
	for _, m := range ms {
		if !m.AnyVersion {
			out = append(out, m)
		}
	}
	return out
}

// skippedFor counts p's skipped entries for path. The build list of a probe
// module often holds other known modules at versions without an entry (pebble
// reaches prometheus/procfs through client_golang, prometheus go-systemd):
// Prepare reports those in Skipped, and they are not the entry's.
func skippedFor(p compat.Prep, path string) int {
	n := 0
	for _, s := range p.Skipped {
		if s.Path == path {
			n++
		}
	}
	return n
}

func goRun(t *testing.T, dir string, args ...string) []byte {
	t.Helper()
	out, err := goTry(dir, nil, args...)
	if err != nil {
		t.Fatalf("go %v: %v\n%s", args, err, out)
	}
	return out
}

func goTry(dir string, env []string, args ...string) ([]byte, error) {
	cmd := exec.Command(goCmd, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), append([]string{"GOSUMDB=off"}, env...)...)
	// exec sets PWD to Dir only when Env is nil. With the inherited PWD stale,
	// the go command falls back to the kernel's directory, the real path, and
	// where the temp dir is a link (macOS: /var is /private/var) an overlay
	// keyed by the unresolved path (Prepare's filepath.Abs) matches no file
	// ("build constraints exclude all Go files" in a vendor tree). PWD=dir
	// is what a shell in dir gives the go command.
	if abs, err := filepath.Abs(dir); err == nil {
		cmd.Env = append(cmd.Env, "PWD="+abs)
	}
	return cmd.CombinedOutput()
}

func wasip1(dir string, flags []string, pkg string) ([]byte, error) {
	args := append(append([]string{"build", "-o", os.DevNull}, flags...), pkg)
	return goTry(dir, []string{"GOOS=wasip1", "GOARCH=wasm"}, args...)
}

// upstreamBuilds are the X7 entries whose module builds for wasip1 as upstream
// ships it and fails at run time instead: ristretto's z answers ENOSYS from
// mmap, which TestRistrettoBadgerUnderHost shows; mmap-go's mmap_wasm.go answers
// ENOTSUP, which TestReachMmapGo shows.
var upstreamBuilds = map[string]bool{
	"github.com/dgraph-io/ristretto/v2@v2.2.0":                       true,
	"github.com/blevesearch/mmap-go@v1.2.0":                          true, // mmap_wasm.go builds and answers ENOTSUP
	"github.com/edsrzf/mmap-go@v1.2.0":                               true, // the same file
	"github.com/edsrzf/mmap-go@v1.2.1-0.20241212181136-fad1cd13edbd": true, // the same file
}

// studyEntries are the entries added from the ten-session debugging study
// rather than from a census.csv row: no census repo's build list carries
// atotto/clipboard, so their entries name no row and their Note says where
// they come from. Every other entry must name at least one census row.
var studyEntries = map[string]bool{
	"github.com/atotto/clipboard@v0.1.4": true,
	"github.com/atotto/clipboard@v0.1.3": true,
	"github.com/atotto/clipboard@v0.1.2": true,
}

// Every X7 entry: the module version does not build for wasip1 as upstream
// ships it (except upstreamBuilds, which must), compat.Prepare applies the entry (and only that one) to it
// without touching the module's go.mod or go.sum, and with the overlay the
// package builds, in both layouts.
func TestX7EntriesBuild(t *testing.T) {
	n := 0
	for i := range compat.Modules {
		m := &compat.Modules[i]
		if m.Kind == "" || m.AnyVersion {
			continue // an X2 entry, tested by the bbolt and raft tests; an any-version one, by xsys_test.go
		}
		n++
		t.Run(m.Path+"@"+m.Version, func(t *testing.T) {
			if (len(m.Census) == 0 && !studyEntries[m.Path+"@"+m.Version]) || m.Note == "" {
				t.Errorf("entry names no census rows or has no note")
			}
			switch m.Kind {
			case "stub", "route", "retag", "add":
			default:
				t.Errorf("Kind %q is not a scope rule", m.Kind)
			}
			dir := x7Module(t, m.Path, m.Version, x7Pkg(m))
			pkg := x7Pkg(m)
			out, err := wasip1(dir, nil, pkg)
			switch builds := upstreamBuilds[m.Path+"@"+m.Version]; {
			case builds && err != nil:
				t.Fatalf("listed in upstreamBuilds but does not build for wasip1 without the overlay: %v\n%s", err, out)
			case !builds && err == nil:
				t.Fatalf("builds for wasip1 without the overlay, so the entry is unneeded:\n%s", out)
			}
			goModBefore, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
			goSumBefore, _ := os.ReadFile(filepath.Join(dir, "go.sum"))
			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			// Other entries may apply too: go-sockaddr v1.0.7's build list
			// holds speakeasy v0.1.0, which has its own entry.
			var ap []*compat.Module
			for _, a := range pinned(p.Applied) {
				if a.Path == m.Path {
					ap = append(ap, a)
				}
			}
			if p.Note != "" || len(ap) != 1 || ap[0] != m || skippedFor(p, m.Path) != 0 {
				t.Fatalf("Prepare: note %q, applied %d, skipped %v", p.Note, len(p.Applied), p.Skipped)
			}
			if out, err := wasip1(dir, p.Flags(), pkg); err != nil {
				t.Fatalf("does not build with the overlay: %v\n%s", err, out)
			}
			// mangosim build -o uses the VirtualRoot layout, where the package
			// directory is not on disk: a package with an assembly file for
			// wasip1 fails there (asm runs in it) and builds with copies.
			if g := compat.PrepareGuest(goCmd, dir, "", t.TempDir()); g.Note != "" {
				t.Fatalf("PrepareGuest: note %q", g.Note)
			} else if out, err := wasip1(dir, g.Flags(), pkg); err != nil {
				t.Fatalf("does not build with the guest overlay (VirtualRoot): %v\n%s", err, out)
			}
			goModAfter, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
			goSumAfter, _ := os.ReadFile(filepath.Join(dir, "go.sum"))
			if !bytes.Equal(goModBefore, goModAfter) || !bytes.Equal(goSumBefore, goSumAfter) {
				t.Error("Prepare changed go.mod or go.sum")
			}
		})
	}
	if n != 67 {
		t.Errorf("only %d X7 entries; want 67: sockaddr 2, logrus 5, goleveldb 4, speakeasy 2, go-kit/log 1, etcd fileutil 2, etcd transport 3, go-systemd journal 2, ristretto 2, bbolt 7, pebble 4, procfs 1, prometheus 1, pb 1, mmap-go 9, moby/sys/user 2, azblob 4, mlock 1, xdg 1, client_golang 1, gosigar 1, theine-go 1, gofrs/flock 1, clipboard 3, termenv 3, bubbletea 3", n)
	}
}

// A version of a module compat has an entry for, but not at that version, is
// refused: Prepare (mangosim build) applies nothing and reports the version and
// the supported ones for Explain, and the build fails as upstream's does.
func TestX7UnpinnedVersionRefused(t *testing.T) {
	const path, ver = "github.com/sirupsen/logrus", "v1.7.0"
	dir := x7Module(t, path, ver, path)
	// X2's strict Resolve does not fail on an X7 module at an unknown version
	// (raft's build list holds logrus v1.6.0), it applies nothing for it.
	found, err := compat.Resolve(goCmd, dir, "")
	nfound := 0
	for m := range found {
		if !m.AnyVersion {
			nfound++
		}
	}
	if err != nil || nfound != 0 {
		t.Errorf("Resolve: %v, %d found", err, nfound)
	}
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if len(pinned(p.Applied)) != 0 {
		t.Errorf("Prepare applied %d entries to an unpinned version", len(p.Applied))
	}
	if len(p.Skipped) != 1 || p.Skipped[0].Version != ver {
		t.Fatalf("skipped %v", p.Skipped)
	}
	msg := p.Explain(path)
	if !strings.Contains(msg, ver) || !strings.Contains(msg, "v1.9.3") || !strings.Contains(msg, "not for") {
		t.Errorf("Explain: %q", msg)
	}
	if out, err := wasip1(dir, p.Flags(), path); err == nil {
		t.Errorf("the unpinned version builds with no overlay?\n%s", out)
	}
}

// An upstream file that no longer matches the entry's pin is refused: no
// overlay, and Explain says the entry was not applied and why.
func TestX7PinMismatchRefused(t *testing.T) {
	const path, ver = "github.com/sirupsen/logrus", "v1.9.3"
	dir := x7Module(t, path, ver, path)
	i := -1
	for j := range compat.Modules {
		if compat.Modules[j].Path == path && compat.Modules[j].Version == ver {
			i = j
		}
	}
	if i < 0 {
		t.Fatal("no entry")
	}
	saved := compat.Modules[i]
	t.Cleanup(func() { compat.Modules[i] = saved })
	bad := saved
	bad.Pin = map[string]string{"terminal_check_no_terminal.go": strings.Repeat("0", 64)}
	compat.Modules[i] = bad
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if len(p.Applied) != 0 || p.Flags() != nil || !strings.Contains(p.Note, "upstream sha256") {
		t.Fatalf("Prepare: applied %d, note %q", len(p.Applied), p.Note)
	}
	if msg := p.Explain(path); !strings.Contains(msg, "not applied") || !strings.Contains(msg, "upstream sha256") {
		t.Errorf("Explain: %q", msg)
	}
}

// A vendored build: the go command ignores -modfile there but lets an overlay
// edit the vendored files, so Prepare pins against the vendored bytes and
// edits them in place.
func TestX7Vendor(t *testing.T) {
	const path, ver = "github.com/sirupsen/logrus", "v1.9.3"
	dir := x7Module(t, path, ver, path)
	goRun(t, dir, "mod", "vendor")
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if p.Note != "" || len(pinned(p.Applied)) != 1 || p.Build.Modfile != "" || p.Build.Overlay == "" {
		t.Fatalf("Prepare: %+v", p)
	}
	if out, err := wasip1(dir, p.Flags(), path); err != nil {
		t.Fatalf("vendored build with the overlay: %v\n%s", err, out)
	}
	if _, err := wasip1(dir, nil, path); err == nil {
		t.Error("the vendored module builds without the overlay")
	}
}

// Explain needs no module: an applied entry, a skipped version, and a
// package compat knows nothing about.
func TestExplain(t *testing.T) {
	m := &compat.Modules[len(compat.Modules)-1]
	p := compat.Prep{Applied: []*compat.Module{m}, Skipped: []compat.Skipped{{Path: "github.com/sirupsen/logrus", Version: "v1.7.0", Supported: "v1.9.3"}}}
	if s := p.Explain(m.Path + "/sub"); !strings.Contains(s, "is applied") || !strings.Contains(s, m.Kind) {
		t.Errorf("applied: %q", s)
	}
	if s := p.Explain("github.com/sirupsen/logrus/hooks/test"); !strings.Contains(s, "v1.7.0") {
		t.Errorf("skipped: %q", s)
	}
	p.Skipped = append(p.Skipped, compat.Skipped{Path: "example.com/main", Supported: "v1.0.0", Main: true})
	if s := p.Explain("example.com/main/pkg"); !strings.Contains(s, "module being built") || strings.Contains(s, "this build uses") {
		t.Errorf("main module: %q", s)
	}
	// the module under test whose entry's structural check refused the tree
	p.Skipped[len(p.Skipped)-1].Note = "v1.0.0: pin a.go sha256 mismatch (have x, want y)"
	if s, want := p.Explain("example.com/main/pkg"), "compat: example.com/main is the module being built; its overlay entries (v1.0.0) did not match: v1.0.0: pin a.go sha256 mismatch (have x, want y)"; s != want {
		t.Errorf("main module, refused: %q, want %q", s, want)
	}
	if s := p.Explain("example.com/other"); s != "" {
		t.Errorf("unknown package: %q", s)
	}
	if s := p.Explain("github.com/sirupsen/logrusx"); s != "" {
		t.Errorf("prefix that is not a subpackage: %q", s)
	}
}

func TestMergeOverlays(t *testing.T) {
	d := t.TempDir()
	w := func(name, body string) string {
		p := filepath.Join(d, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a := w("a.json", `{"Replace":{"/x":"/a","/shared":"/s"}}`)
	b := w("b.json", `{"Replace":{"/y":"/b","/shared":"/s"}}`)
	c := w("c.json", `{"Replace":{"/x":"/other"}}`)
	out := filepath.Join(d, "m.json")
	if err := compat.MergeOverlays(out, a, b); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(out)
	for _, want := range []string{`"/x": "/a"`, `"/y": "/b"`, `"/shared": "/s"`} {
		if !strings.Contains(string(got), want) {
			t.Errorf("merged overlay lacks %s:\n%s", want, got)
		}
	}
	if err := compat.MergeOverlays(out, a, c); err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Errorf("conflicting overlays: %v", err)
	}
}

// goleveldb's own storage tests, including the locking ones (a second opener
// of a locked database in the same node must fail, a read-only one must
// share), pass under the mangosim host on the simulated disk with the entry's
// flock overlay.
func TestX7GoleveldbStorageTests(t *testing.T) { goleveldbStorageTests(t, "v1.0.0") }

// goleveldbStorageTests runs goleveldb's own leveldb/storage tests at ver
// under the host with the entry's flock overlay.
func goleveldbStorageTests(t *testing.T, ver string) {
	t.Helper()
	const path = "github.com/syndtr/goleveldb"
	pkg := path + "/leveldb/storage"
	dir := x7Module(t, path, ver, pkg)
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if p.Note != "" || len(pinned(p.Applied)) != 1 {
		t.Fatalf("Prepare: %+v", p)
	}
	out := filepath.Join(t.TempDir(), "storage.test")
	args := append(append([]string{"test", "-c", "-o", out}, p.Flags()...), pkg)
	if b, err := goTry(dir, []string{"GOOS=wasip1", "GOARCH=wasm"}, args...); err != nil {
		t.Fatalf("go %v: %v\n%s", args, err, b)
	}
	wasm, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	tr := runTests(t, wasm, `^(TestFileStorage_.*|TestMemStorage.*)$`)
	for _, want := range []string{"TestFileStorage_Locking", "TestFileStorage_ReadOnlyLocking", "TestFileStorage_Meta"} {
		if !bytes.Contains(tr, []byte("--- PASS: "+want)) {
			t.Errorf("%s did not pass:\n%s", want, tail(tr, 30))
		}
	}
}

// TestGoTryPWD pins goTry's PWD: in a directory reached through a link, the
// go command sees the link's path, as it does from a shell there, not the
// real one. The vendor tests depend on it on macOS, where the temp dir is a
// link and the overlay's keys are unresolved (see goTry).
func TestGoTryPWD(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("no symlinks: %v", err)
	}
	writeFiles(t, real, map[string]string{"go.mod": "module pwdprobe\n\ngo 1.24\n", "main.go": "package main\n\nfunc main() {}\n"})
	t.Setenv("PWD", t.TempDir()) // a stale PWD: what a test process has
	out, err := goTry(link, nil, "list", "-f", "{{.Dir}}", ".")
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != link {
		t.Errorf("the go command's directory = %q, want %q (the link, not the real %q)", got, link, real)
	}
}
